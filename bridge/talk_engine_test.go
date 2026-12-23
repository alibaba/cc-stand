package bridge

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestTalkEngineApprovalThenOriginalAppDelivery(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	if status.ListenStatus != "opening" || status.SendStatus != "pending_approval" || f.transport.sent() != 0 {
		t.Fatalf("start bypassed approval: status=%+v sends=%d", status, f.transport.sent())
	}
	item := f.startItem(t, status.TalkID)
	if item.ActionPlan == nil || item.Status != StatusDraft || len(item.ActionAttempts) != 1 {
		t.Fatalf("missing ordinary draft/attempt: %+v", item)
	}
	f.approve(t, item.ID)
	if f.transport.sent() != 1 {
		t.Fatalf("approved start sent %d messages", f.transport.sent())
	}
	f.transport.add(f.peerMessage("reply-1", "合成答复：需要兼容调用方甲。"))
	f.poll(t)
	talk := f.engine.store.Talk(status.TalkID)
	calls := f.app.deliveries()
	if talk.State != "active" || len(talk.Pending) != 0 || talk.Delivery == nil || talk.Delivery.State != "accepted" || len(calls) != 1 {
		t.Fatalf("reply was not delivered exactly once: talk=%+v calls=%+v", talk, calls)
	}
	if calls[0].SessionID != f.origin.SessionID || !strings.Contains(calls[0].Prompt, "reply-1") || !strings.Contains(calls[0].Prompt, "合成答复") || !strings.Contains(calls[0].Prompt, "--after "+talk.EventID) {
		t.Fatalf("wrong origin or incomplete trigger: %+v", calls[0])
	}
	f.poll(t)
	if len(f.app.deliveries()) != 1 || f.transport.sent() != 1 || f.app.backgroundStarts() != 0 {
		t.Fatal("duplicate poll created a second App turn, external reply, or background session")
	}
}

func TestTalkEngineBusyQueuesThenIdleDeliversOnce(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	f.app.setState("busy")
	status := f.start(t) // Registration must succeed while the caller turn runs.
	f.approve(t, f.startItem(t, status.TalkID).ID)
	f.transport.add(f.peerMessage("busy-reply", "原聊天忙时到达的合成答复"))
	f.poll(t)
	talk := f.engine.store.Talk(status.TalkID)
	if len(talk.Pending) != 1 || len(f.app.deliveries()) != 0 || talk.OriginStatus != "busy" {
		t.Fatalf("busy origin was started or message was lost: %+v", talk)
	}
	f.app.setState("idle")
	f.poll(t)
	f.poll(t)
	calls := f.app.deliveries()
	if len(calls) != 1 || calls[0].SessionID != f.origin.SessionID || len(f.engine.store.Talk(status.TalkID).Pending) != 0 {
		t.Fatalf("idle continuation must use one original thread turn: %+v", calls)
	}
}

func TestTalkEngineStartTurnBusyDoesNotAdvanceCloseWatermark(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	f.app.mu.Lock()
	f.app.deliverBusy = true // The owner became busy after its idle snapshot.
	f.app.mu.Unlock()
	f.transport.add(f.peerMessage("owner-became-busy", "空闲检查之后到达的合成答复"))
	f.poll(t)
	talk := f.engine.store.Talk(status.TalkID)
	if talk.EventID != status.EventID || talk.Delivery != nil || len(talk.Pending) != 1 {
		t.Fatalf("busy rejection advanced the processed event or lost the queue: %+v", talk)
	}
	_, err := f.engine.CloseTalk(context.Background(), status.TalkID, f.closeRequest("busy-close", status.EventID))
	requireTalkEngineError(t, err, "pending_messages")
	f.app.mu.Lock()
	f.app.deliverBusy = false
	f.app.mu.Unlock()
	f.poll(t)
	talk = f.engine.store.Talk(status.TalkID)
	if talk.EventID == status.EventID || talk.Delivery == nil || talk.Delivery.State != "accepted" || len(talk.Pending) != 0 {
		t.Fatalf("idle retry did not accept the queued message: %+v", talk)
	}
	f.app.mu.Lock()
	defer f.app.mu.Unlock()
	if len(f.app.receipts) != 1 {
		t.Fatalf("busy receipt created a provider turn: %d accepted receipts", len(f.app.receipts))
	}
}

func TestTalkEngineAcceptedWithoutTurnIDRemainsUnknown(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	f.app.mu.Lock()
	f.app.emptyTurnID = true
	f.app.mu.Unlock()
	f.transport.add(f.peerMessage("receipt-without-turn", "缺少精确轮次回执的合成答复"))
	f.poll(t)
	talk := f.engine.store.Talk(status.TalkID)
	if talk.Delivery == nil || talk.Delivery.State != "unknown" || len(talk.Pending) != 1 {
		t.Fatalf("empty turn id incorrectly consumed the delivery: %+v", talk)
	}
	_, err := f.engine.CloseTalk(context.Background(), status.TalkID, f.closeRequest("empty-turn-close", talk.EventID))
	if err == nil {
		t.Fatal("unproven App receipt allowed completion close")
	}
	f.poll(t) // A malformed positive Find receipt is not proof either.
	if got := f.engine.store.Talk(status.TalkID); got.Delivery.State != "unknown" || len(got.Pending) != 1 || len(f.app.deliveries()) != 1 {
		t.Fatalf("empty-turn lookup consumed or replayed the unknown delivery: %+v", got)
	}
}

func TestTalkEngineFastReplyBeforeSendReceiptIsNotLost(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	var observedBeforeReceipt bool
	f.transport.mu.Lock()
	f.transport.onDeliver = func(ctx context.Context, _ platformapi.Outbound) error {
		before := f.engine.store.Talk(status.TalkID)
		if before.SendStartedAt == 0 {
			return errors.New("send start boundary was not persisted before platform write")
		}
		f.transport.add(f.peerMessage("fast-reply", "在发送回执之前到达的合成答复"))
		if _, err := f.engine.scanTalkMessages(ctx, status.TalkID); err != nil {
			return err
		}
		pending := f.engine.store.Talk(status.TalkID)
		observedBeforeReceipt = len(pending.Pending) == 1 && len(f.app.deliveries()) == 0
		return nil
	}
	f.transport.mu.Unlock()
	f.approve(t, f.startItem(t, status.TalkID).ID)
	if !observedBeforeReceipt {
		t.Fatal("fast reply was not buffered before platform receipt")
	}
	f.poll(t)
	calls := f.app.deliveries()
	if len(calls) != 1 || !strings.Contains(calls[0].Prompt, "fast-reply") {
		t.Fatalf("fast reply missing from original App delivery: %+v", calls)
	}
}

func TestTalkEngineApprovalWaitAndOutboundEchoDoNotTriggerApp(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.transport.add(f.peerMessage("before-approval", "提问实际发出之前的合成闲聊"))
	f.poll(t)
	if len(f.app.deliveries()) != 0 || len(f.engine.store.Talk(status.TalkID).Pending) != 0 {
		t.Fatal("approval-wait context was presented as a reply to an unsent question")
	}
	f.approve(t, f.startItem(t, status.TalkID).ID)
	self := f.peerMessage("owner-typed", "本人已回答的合成消息")
	self.SenderOpenID = "owner-open"
	agentEcho := f.peerMessage("agent-marked", "另一条带平台 AgentSent 标记的合成消息")
	agentEcho.AgentSent = platformapi.AgentSentYes
	f.transport.add(self)
	f.transport.add(agentEcho)
	f.transport.add(f.peerMessage("actual-reply", "批准发出后对方的新合成答复"))
	f.poll(t)
	calls := f.app.deliveries()
	if len(calls) != 1 || !strings.Contains(calls[0].Prompt, "actual-reply") || strings.Contains(calls[0].Prompt, "before-approval") || strings.Contains(calls[0].Prompt, "owner-typed") || strings.Contains(calls[0].Prompt, "agent-marked") {
		t.Fatalf("App trigger included unrelated context or self/AI echoes: %+v", calls)
	}
}

func TestTalkEngineSendDedupeConflictAndPendingClose(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	replay, err := f.engine.StartTalk(context.Background(), f.startRequest())
	if err != nil || replay.TalkID != status.TalkID || len(f.engine.store.Talks()) != 1 || f.transport.sent() != 0 {
		t.Fatalf("start retry duplicated the binding or write: %+v, %v", replay, err)
	}
	changedStart := f.startRequest()
	changedStart.Body += "不同正文"
	_, err = f.engine.StartTalk(context.Background(), changedStart)
	requireTalkEngineError(t, err, "conflict")
	f.approve(t, f.startItem(t, status.TalkID).ID)
	req := TalkSendRequest{RequestID: "send-stable", Body: "合成追问：请再确认版本。", Origin: f.origin}
	sent, err := f.engine.SendTalk(context.Background(), status.TalkID, req)
	if err != nil || sent.SendStatus != "pending_approval" {
		t.Fatalf("send intent = %+v, %v", sent, err)
	}
	_, err = f.engine.SendTalk(context.Background(), status.TalkID, req)
	if err != nil || len(f.engine.store.Talk(status.TalkID).SendRequests) != 2 || f.transport.sent() != 1 {
		t.Fatalf("duplicate send created another action: %v", err)
	}
	changed := req
	changed.Body += "不同正文"
	_, err = f.engine.SendTalk(context.Background(), status.TalkID, changed)
	requireTalkEngineError(t, err, "conflict")
	_, err = f.engine.CloseTalk(context.Background(), status.TalkID, f.closeRequest("close-pending", status.EventID))
	requireTalkEngineError(t, err, "unresolved_send")
	itemID := f.engine.store.Talk(status.TalkID).SendRequests[req.RequestID].ItemID
	f.approve(t, itemID)
	if f.transport.sent() != 2 {
		t.Fatalf("approved distinct send count = %d", f.transport.sent())
	}
	_, err = f.engine.SendTalk(context.Background(), status.TalkID, req)
	if err != nil || f.transport.sent() != 2 {
		t.Fatalf("accepted request replay sent again: %v", err)
	}
	for _, out := range f.transport.outbounds() {
		if out.Source.Profile != talkEngineProfile || out.Source.TargetOpenID != talkEnginePeer || out.OperationID == "" {
			t.Fatalf("send lost its frozen target or durable operation identity: %+v", out)
		}
	}
}

func TestTalkEngineInheritsExistingPolicyAndChecksLivePermission(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		t.Run(policy, func(t *testing.T) {
			f := newTalkEngineFixture(t, policy)
			status := f.start(t)
			if status.SendStatus != "accepted" || f.transport.sent() != 1 {
				t.Fatalf("existing %s policy did not govern first action: %+v sends=%d", policy, status, f.transport.sent())
			}
			f.engine.pollMu.Lock()
			f.engine.cfg.Subscriptions[0].AllowExtendedSend = false
			f.engine.pollMu.Unlock()
			_, err := f.engine.SendTalk(context.Background(), status.TalkID, TalkSendRequest{RequestID: "after-revocation", Body: "权限收紧后不应发送", Origin: f.origin})
			requireTalkEngineError(t, err, "not_authorized")
			if f.transport.sent() != 1 || len(f.engine.store.Talk(status.TalkID).SendRequests) != 1 {
				t.Fatal("frozen talk authority bypassed live permission revocation")
			}
		})
	}
}

func TestTalkEngineStatusReportsMostSevereUnresolvedSend(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	for _, id := range []string{"ambiguous-send", "pending-send"} {
		_, err := f.engine.SendTalk(context.Background(), status.TalkID, TalkSendRequest{RequestID: id, Body: "合成正文 " + id, Origin: f.origin})
		if err != nil {
			t.Fatal(err)
		}
	}
	f.transport.mu.Lock()
	f.transport.deliveryError = context.DeadlineExceeded
	f.transport.mu.Unlock()
	itemID := f.engine.store.Talk(status.TalkID).SendRequests["ambiguous-send"].ItemID
	item := f.engine.store.ItemSnapshot(itemID)
	if err := f.engine.ApproveExpected(context.Background(), itemID, item.ActionPlan.PlanID); err == nil {
		t.Fatal("fixture did not reach ambiguous external write")
	}
	// The snapshot's SendRequests is a map. Its iteration order must not make
	// a pending approval hide a more severe unknown external write.
	for i := 0; i < 32; i++ {
		got, err := f.engine.TalkStatus(context.Background(), status.TalkID)
		if err != nil || got.SendStatus != "unknown" {
			t.Fatalf("status hid unknown send behind map iteration order: %+v, %v", got, err)
		}
	}
}

func TestTalkEngineNewSameSourceRestrictionFencesOldApproval(t *testing.T) {
	for _, restriction := range []string{"disabled", "read-only", "no-extended-send"} {
		t.Run(restriction, func(t *testing.T) {
			f := newTalkEngineFixture(t, "")
			status := f.start(t)
			item := f.startItem(t, status.TalkID)
			sub := dingconfig.SubscriptionConfig{
				ID: "new-restricted-source", Name: "后加入的同源权限约束", Platform: "dingtalkdws", Mode: "agent",
				Source:     dingconfig.SourceConfig{Type: "user", Target: talkEnginePeer, TargetOpenID: talkEnginePeer, Profile: talkEngineProfile},
				SendPolicy: dingconfig.SendPolicyApproval, TriggerScope: "others", AllowExtendedSend: true,
			}
			switch restriction {
			case "disabled":
				disabled := false
				sub.Enabled = &disabled
			case "read-only":
				sub.TriggerScope = "none"
			case "no-extended-send":
				sub.AllowExtendedSend = false
			}
			f.engine.pollMu.Lock()
			f.engine.cfg.Subscriptions = append(f.engine.cfg.Subscriptions, sub)
			f.engine.pollMu.Unlock()
			if err := f.engine.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err == nil {
				t.Fatal("old standalone approval ignored new same-source permission restriction")
			}
			if f.transport.sent() != 0 {
				t.Fatal("newly restricted source still performed an external write")
			}
		})
	}
}

func TestTalkEngineAccountSwitchBlocksFrozenTalk(t *testing.T) {
	t.Run("before initial approval", func(t *testing.T) {
		f := newTalkEngineFixture(t, "")
		status := f.start(t)
		f.transport.switchAccount()
		item := f.startItem(t, status.TalkID)
		if err := f.engine.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err == nil {
			t.Fatal("different platform identity used the original account's approval")
		}
		if f.transport.sent() != 0 || len(f.app.deliveries()) != 0 {
			t.Fatal("account switch produced a write or App trigger")
		}
	})
	t.Run("after first accepted send", func(t *testing.T) {
		f := newTalkEngineFixture(t, dingconfig.SendPolicyAlways)
		status := f.start(t)
		subID := f.cfg.Subscriptions[0].ID
		oldPoll, oldSync := f.engine.store.PollCursor(subID), f.engine.store.SyncCursor(subID)
		oldScan, oldTalkScan := f.engine.store.ConversationScanCursor(subID), f.engine.store.Talk(status.TalkID).ScanCursor
		f.transport.switchAccount()
		_, err := f.engine.SendTalk(context.Background(), status.TalkID, TalkSendRequest{RequestID: "different-account", Body: "换账号后不应发送", Origin: f.origin})
		if err == nil {
			t.Fatal("frozen talk automatically sent under a different account")
		}
		msg := f.peerMessage("account-changed-reply", "另一个账号下的合成消息")
		f.transport.add(msg)
		_, err = f.engine.PollOnce(context.Background())
		requireTalkEngineError(t, err, "not_authorized")
		if f.transport.sent() != 1 || len(f.app.deliveries()) != 0 {
			t.Fatal("changed account reused old send authority or routed its messages into original App")
		}
		if f.engine.store.Seen(subID, msg.ID) || f.engine.store.PollCursor(subID) != oldPoll || f.engine.store.SyncCursor(subID) != oldSync || f.engine.store.ConversationScanCursor(subID) != oldScan || f.engine.store.Talk(status.TalkID).ScanCursor != oldTalkScan {
			t.Fatal("changed account consumed input or advanced the frozen replay boundary")
		}
	})
}

func TestTalkEngineCloseCASPendingAndLateCallbacks(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	f.app.setState("busy")
	f.transport.add(f.peerMessage("pending-close", "关闭前到达的合成答复"))
	f.poll(t)
	oldClose := f.closeRequest("old-pending-close", status.EventID)
	_, err := f.engine.CloseTalk(context.Background(), status.TalkID, oldClose)
	requireTalkEngineError(t, err, "pending_messages")
	f.app.setState("idle")
	f.poll(t)
	talk := f.engine.store.Talk(status.TalkID)
	if talk.EventID == status.EventID || talk.Delivery == nil || len(talk.Pending) != 0 {
		t.Fatalf("no newer delivered event: %+v", talk)
	}
	_, err = f.engine.CloseTalk(context.Background(), status.TalkID, f.closeRequest("stale-watermark", status.EventID))
	requireTalkEngineError(t, err, "stale_close")
	// A rejected request stays rejected after its original precondition changes.
	_, err = f.engine.CloseTalk(context.Background(), status.TalkID, oldClose)
	requireTalkEngineError(t, err, "pending_messages")
	closeReq := f.closeRequest("complete-current", talk.EventID)
	closed, err := f.engine.CloseTalk(context.Background(), status.TalkID, closeReq)
	if err != nil || closed.ListenStatus != "closed" {
		t.Fatalf("current-event close = %+v, %v", closed, err)
	}
	again, err := f.engine.CloseTalk(context.Background(), status.TalkID, closeReq)
	if err != nil || again.ListenStatus != "closed" {
		t.Fatalf("idempotent close = %+v, %v", again, err)
	}
	changed := closeReq
	changed.After = status.EventID
	_, err = f.engine.CloseTalk(context.Background(), status.TalkID, changed)
	requireTalkEngineError(t, err, "conflict")
	if err := f.engine.finishTalkDelivery(status.TalkID, talk.Delivery, agentruntime.AppTurnReceipt{State: "accepted", TurnID: "late-turn"}); err != nil {
		t.Fatal(err)
	}
	f.transport.add(f.peerMessage("after-close", "关闭之后的合成消息"))
	f.poll(t)
	if len(f.app.deliveries()) != 1 || f.engine.store.Talk(status.TalkID).State != "closed" {
		t.Fatal("late callback or post-close message reactivated the trigger")
	}
}

func TestTalkEngineUnknownOutgoingPreventsCloseAndRetry(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.transport.mu.Lock()
	f.transport.deliveryError = context.DeadlineExceeded
	f.transport.mu.Unlock()
	item := f.startItem(t, status.TalkID)
	err := f.engine.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID)
	if err == nil || f.transport.sent() != 1 {
		t.Fatalf("ambiguous platform write = %v, count=%d", err, f.transport.sent())
	}
	_, err = f.engine.CloseTalk(context.Background(), status.TalkID, f.closeRequest("unknown-send-close", status.EventID))
	requireTalkEngineError(t, err, "unresolved_send")
	f.poll(t)
	if f.transport.sent() != 1 || len(f.app.deliveries()) != 0 {
		t.Fatal("unknown send was retried or prematurely enabled App delivery")
	}
}

func TestTalkEngineRestartReconcilesUnknownAppDelivery(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	f.app.mu.Lock()
	f.app.deliverUnknown = true
	f.app.findKnown = false
	f.app.mu.Unlock()
	f.transport.add(f.peerMessage("restart-reply", "在重启前到达的合成答复"))
	f.poll(t)
	talk := f.engine.store.Talk(status.TalkID)
	if talk.Delivery == nil || talk.Delivery.State != "unknown" || len(talk.Pending) != 1 {
		t.Fatalf("ambiguous App start was not persisted: %+v", talk)
	}
	_, err := f.engine.CloseTalk(context.Background(), status.TalkID, f.closeRequest("unknown-app-close", talk.EventID))
	if err == nil {
		t.Fatal("unknown App delivery allowed close")
	}
	f.restart(t)
	f.poll(t) // No authoritative positive evidence yet; must not start again.
	if len(f.app.deliveries()) != 1 || f.engine.store.Talk(status.TalkID).Delivery.State != "unknown" {
		t.Fatal("restart replayed an unknown App start")
	}
	f.app.mu.Lock()
	f.app.findKnown = true
	f.app.mu.Unlock()
	f.poll(t)
	talk = f.engine.store.Talk(status.TalkID)
	if talk.Delivery.State != "accepted" || talk.Delivery.EventID == "" || len(talk.Pending) != 0 || len(f.app.deliveries()) != 1 {
		t.Fatalf("restart did not reconcile original turn: %+v", talk)
	}
	if f.transport.sent() != 1 {
		t.Fatal("restart resent the original platform message")
	}
}

func TestTalkEngineExpiredLeaseFencesOldApprovalAfterRestart(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	item := f.startItem(t, status.TalkID)
	_, err := f.engine.store.MutateTalk(status.TalkID, func(talk *TalkRecord) error {
		talk.ExpiresAt = time.Now().Add(-time.Second)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	f.poll(t)
	if got := f.engine.store.Talk(status.TalkID); got.State != "expired" || got.Generation != 2 {
		t.Fatalf("expired binding was not recovered/fenced: %+v", got)
	}
	if err := f.engine.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err == nil {
		t.Fatal("expired approval unexpectedly remained executable")
	}
	if f.transport.sent() != 0 || len(f.app.deliveries()) != 0 || f.engine.store.ItemSnapshot(item.ID).ActionPlan == nil {
		t.Fatal("expiry sent old approval, woke App, or discarded approval audit")
	}
}

func TestTalkEngineExistingRouteConflictAndLeaseBlocksSecondReply(t *testing.T) {
	t.Run("existing queued work", func(t *testing.T) {
		f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
		sub := f.cfg.Subscriptions[0]
		item := newRoundItem(sub, []platformapi.Message{f.peerMessage("older-work", "已有合成待办")}, nil)
		if err := f.engine.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
		_, err := f.engine.StartTalk(context.Background(), f.startRequest())
		requireTalkEngineError(t, err, "route_conflict")
		if f.transport.sent() != 0 || len(f.engine.store.Talks()) != 0 {
			t.Fatal("route conflict performed an external write or stole the route")
		}
	})
	t.Run("lease admitted first", func(t *testing.T) {
		f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
		status := f.start(t)
		sub := f.cfg.Subscriptions[0]
		msg := f.peerMessage("leased-reply", "仅应进入原 App 的合成消息")
		f.engine.EnqueueMessage(sub, msg)
		worker := f.engine.workerFor(sub)
		worker.mu.Lock()
		pending := len(worker.pendingMsgs)
		worker.mu.Unlock()
		if pending != 0 {
			t.Fatal("active talk also admitted the message to subscription proxy")
		}
		// Simulate a previously prepared Proxy attempting its commit after the
		// route lease wins. The ordinary action owner must reject it.
		old := newRoundItem(sub, []platformapi.Message{msg}, nil)
		if err := f.engine.store.UpsertItem(old); err != nil {
			t.Fatal(err)
		}
		_, err := f.engine.SubmitActionPlan(context.Background(), old.ID, ActionPlanRequest{
			Revision: old.CurrentRevision(), Actions: []ActionRequest{{Ref: "obsolete-proxy", Type: ActionTypeReply, Content: "不应发送的第二份合成答复"}},
		}, ActionPlanAuthorization{IndependentItem: true})
		if err == nil {
			t.Fatal("ordinary Proxy committed a second reply through the leased source")
		}
		f.approve(t, f.startItem(t, status.TalkID).ID)
		// The earlier synthetic message proved admission/commit fencing while
		// the first question still awaited approval. A task reply must arrive
		// after that question's actual sending boundary.
		f.transport.add(f.peerMessage("leased-after-send", "提问发出后仅应回流原 App 的合成答复"))
		f.poll(t)
		if f.transport.sent() != 1 || len(f.app.deliveries()) != 1 {
			t.Fatalf("lease created duplicate owners: sends=%d app=%d talk=%+v", f.transport.sent(), len(f.app.deliveries()), f.engine.store.Talk(status.TalkID))
		}
	})
}

func TestTalkEngineFailedStartReturnsBufferedInputOnceUnderOriginalRules(t *testing.T) {
	for _, matches := range []bool{true, false} {
		t.Run(fmt.Sprintf("keyword_match=%v", matches), func(t *testing.T) {
			f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
			f.cfg.Subscriptions[0].Mode = "manual"
			f.cfg.Subscriptions[0].TriggerKeywords = []string{"请处理"}
			processed := make(chan struct{}, 1)
			f.proxy = &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
				select {
				case processed <- struct{}{}:
				default:
				}
				return "NO_REPLY"
			}}}}
			status := f.start(t)
			f.transport.add(f.peerMessage("buffered-context", "审批等待期间的合成上下文"))
			body := "又一条审批期间的合成上下文"
			if matches {
				body = "请处理 这条原订阅应接回的合成请求"
			}
			f.transport.add(f.peerMessage("buffered-candidate", body))
			f.poll(t)
			buffered := f.engine.store.Talk(status.TalkID)
			if len(buffered.Buffered) != 2 || len(buffered.Pending) != 0 || len(f.app.deliveries()) != 0 {
				t.Fatalf("opening messages were not buffered separately: %+v", buffered)
			}
			f.transport.mu.Lock()
			f.transport.reject = true
			f.transport.mu.Unlock()
			item := f.startItem(t, status.TalkID)
			if err := f.engine.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err == nil {
				t.Fatal("fixture did not reject the first platform write")
			}
			f.poll(t)
			talk := f.engine.store.Talk(status.TalkID)
			if talk.State != "failed" || talk.Generation != 2 || len(f.app.deliveries()) != 0 {
				t.Fatalf("failed first send retained owner or woke App: %+v", talk)
			}
			if matches {
				select {
				case <-processed:
				case <-time.After(roundTestTimeout):
					t.Fatal("returned subscription input never reached its fake proxy")
				}
				returned := f.engine.store.ItemSnapshot(talk.HandbackItemID)
				if returned == nil || returned.ID != "talkreturn_"+talkHash(talk.ID)[:32] || returned.TalkReturnID != talk.ID || len(returned.Messages) != 2 || len(returned.TriggeredMessageIDs) != 1 || returned.TriggeredMessageIDs[0] != "buffered-candidate" || returned.Mode != "manual" {
					t.Fatalf("handback lost deterministic identity, context, or original keyword/mode rules: %+v", returned)
				}
			} else if talk.HandbackItemID != "" || len(f.engine.store.ListInboxForSubscription(f.cfg.Subscriptions[0].ID)) != 0 {
				t.Fatal("nonmatching context became a new subscription task on handback")
			}
			f.restart(t)
			f.poll(t)
			restored := f.engine.store.Talk(status.TalkID)
			items := f.engine.store.ListInboxForSubscription(f.cfg.Subscriptions[0].ID)
			want := 0
			if matches {
				want = 1
			}
			if restored.HandbackItemID != talk.HandbackItemID || len(items) != want || f.transport.sent() != 1 {
				t.Fatalf("restart recreated a handback or repeated the rejected platform write: talk=%+v items=%d sends=%d", restored, len(items), f.transport.sent())
			}
		})
	}
}

func TestTalkEngineCloseWaitsForArchivedMessageReferences(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	f.app.setState("busy")
	msg := f.peerMessage("archive-reference-race", "已归档但尚未提交引用的合成消息")
	f.transport.add(msg)
	archived := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	f.engine.beforeTalkReferenceCommit = func() {
		close(archived)
		<-release
	}
	scanned := make(chan error, 1)
	go func() { _, err := f.engine.scanTalkMessages(context.Background(), status.TalkID); scanned <- err }()
	select {
	case <-archived:
	case <-time.After(roundTestTimeout):
		t.Fatal("scanner did not reach archive/reference commit boundary")
	}
	talk := f.engine.store.Talk(status.TalkID)
	stored := f.engine.store.StoredMessages(talk.HistorySubscriptionID, []string{msg.ID})
	if stored[msg.ID].Content != msg.Content || len(talk.Pending) != 0 {
		t.Fatal("fixture did not pause between archive and ownership reference commits")
	}
	started := make(chan struct{})
	closed := make(chan error, 1)
	go func() {
		close(started)
		_, err := f.engine.CloseTalk(context.Background(), status.TalkID, f.closeRequest("close-during-reference", status.EventID))
		closed <- err
	}()
	<-started
	// A bounded negative observation while the archive/reference transaction is
	// held. The channels control ordering; this timer only fails early success.
	select {
	case err := <-closed:
		t.Fatalf("close overtook an already archived message: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	select {
	case err := <-scanned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(roundTestTimeout):
		t.Fatal("reference commit did not finish after release")
	}
	select {
	case err := <-closed:
		requireTalkEngineError(t, err, "pending_messages")
	case <-time.After(roundTestTimeout):
		t.Fatal("close did not resolve after reference commit")
	}
}

func TestTalkEngineExpiredUnknownSendStillFencesOriginalSubscription(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyAlways)
	f.transport.mu.Lock()
	f.transport.deliveryError = context.DeadlineExceeded
	f.transport.mu.Unlock()
	if _, err := f.engine.StartTalk(context.Background(), f.startRequest()); err == nil {
		t.Fatal("fixture did not reach an unknown initial platform write")
	}
	talks := f.engine.store.Talks()
	if len(talks) != 1 {
		t.Fatalf("missing persisted unknown talk: %+v", talks)
	}
	talkID := talks[0].ID
	if _, err := f.engine.store.MutateTalk(talkID, func(next *TalkRecord) error { next.ExpiresAt = time.Now().Add(-time.Second); return nil }); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
	if f.engine.store.Talk(talkID).State != "expired" {
		t.Fatal("talk did not expire")
	}
	sub := f.cfg.Subscriptions[0]
	f.engine.SetBatchWindow(time.Hour)
	msg := f.peerMessage("after-expired-unknown", "未决外发期间不应触发第二 owner")
	f.engine.EnqueueMessage(sub, msg)
	w := f.engine.workerFor(sub)
	w.mu.Lock()
	pending := len(w.pendingMsgs)
	w.mu.Unlock()
	if pending != 0 || !f.engine.talkOwnsSource(sub) {
		t.Fatal("expiry released the source despite an unknown external write")
	}
	item := newRoundItem(sub, []platformapi.Message{msg}, nil)
	if err := f.engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	plan := ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{Ref: "original-owner", Type: ActionTypeReply, Content: "原订阅的合成答复"}}}
	if _, err := f.engine.SubmitActionPlan(context.Background(), item.ID, plan, ActionPlanAuthorization{IndependentItem: true}); err == nil {
		t.Fatal("original subscription committed while an expired talk write was unresolved")
	}
	if f.transport.sent() != 1 {
		t.Fatal("source fence allowed a second external write")
	}
	// Reconcile(false) records the operator's authoritative negative result.
	// Retrying the expired talk itself is still forbidden, so an execution error
	// after the successful reconciliation is expected and does not undo it.
	_ = f.engine.ReconcileActionPlan(context.Background(), talks[0].StartItemID, false)
	if actionPlanHasUnknownDelivery(f.engine.store.ItemSnapshot(talks[0].StartItemID)) || f.engine.talkOwnsSource(sub) {
		t.Fatal("confirmed-not-executed reconciliation failed to release the source")
	}
	f.transport.mu.Lock()
	f.transport.deliveryError = nil
	f.transport.mu.Unlock()
	plan.Revision = f.engine.store.ItemSnapshot(item.ID).CurrentRevision()
	result, err := f.engine.SubmitActionPlan(context.Background(), item.ID, plan, ActionPlanAuthorization{IndependentItem: true})
	if err != nil || result.Status != "sent" || f.transport.sent() != 2 {
		t.Fatalf("original subscription did not regain ordinary action ownership: %+v, %v sends=%d", result, err, f.transport.sent())
	}
}

func TestTalkEngineBusyQueuePinsMessagesBeyondNormalHistoryLimit(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	f.app.setState("busy")
	// Rebase only the fixture's scan/send clock so thousands of strictly
	// ordered synthetic messages fit a proved interval without waiting in real time.
	base := time.Now().Add(-10 * time.Second).UnixMilli()
	if _, err := f.engine.store.MutateTalk(status.TalkID, func(next *TalkRecord) error {
		next.SendStartedAt, next.ScanCursor = base, base-1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const count = 5010
	messages := make([]platformapi.Message, count)
	for i := range messages {
		messages[i] = f.peerMessage(fmt.Sprintf("pinned-%04d", i), fmt.Sprintf("合成排队正文 %04d", i))
		messages[i].CreateTimeUnixMilli = base + int64(i)
	}
	f.transport.mu.Lock()
	f.transport.messages = messages
	f.transport.pageSize = 500
	f.transport.mu.Unlock()
	f.poll(t)
	talk := f.engine.store.Talk(status.TalkID)
	first := f.engine.store.StoredMessages(talk.HistorySubscriptionID, []string{messages[0].ID})
	if len(talk.Pending) != count || first[messages[0].ID].Content != messages[0].Content || len(f.app.deliveries()) != 0 {
		t.Fatalf("history trim removed a still-pending App input: pending=%d first=%+v app=%d", len(talk.Pending), first[messages[0].ID], len(f.app.deliveries()))
	}
}

func TestTalkEngineQueuedHandbackRecoveryWaitsForReadyGate(t *testing.T) {
	f := newTalkEngineFixture(t, dingconfig.SendPolicyApproval)
	processed := make(chan struct{}, 1)
	proxy := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		select {
		case processed <- struct{}{}:
		default:
		}
		return "NO_REPLY"
	}}}}
	f.proxy = proxy
	status := f.start(t)
	talk := f.engine.store.Talk(status.TalkID)
	returned := newRoundItem(f.cfg.Subscriptions[0], []platformapi.Message{f.peerMessage("durable-handback", "重启前已持久化的交还请求")}, nil)
	returned.ID = "talkreturn_" + talkHash(talk.ID)[:32]
	returned.TalkReturnID = talk.ID
	returned.TriggeredMessageIDs = []string{"durable-handback"}
	if _, err := f.engine.store.MutateTalk(talk.ID, func(next *TalkRecord) error {
		next.State, next.HandbackItemID = "failed", returned.ID
		next.Generation++
		return nil
	}, returned); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	f.engine.RecoverStaleRounds(context.Background())
	f.engine.mu.Lock()
	_, queued := f.engine.recoveredExecutionResults[returned.ID]
	f.engine.mu.Unlock()
	if !queued || f.engine.store.ItemSnapshot(returned.ID).Status != StatusQueued || f.engine.roundWorkers.Load() != 0 || proxy.promptCount() != 0 {
		t.Fatal("startup executed a recovered handback before the HTTP readiness gate")
	}
	// This is the same gate used after the local HTTP control plane is ready.
	f.engine.activateRecoveredExecutionResultRounds()
	select {
	case <-processed:
	case <-time.After(roundTestTimeout):
		t.Fatal("ready gate did not activate the queued handback")
	}
	if proxy.promptCount() != 1 || f.transport.sent() != 0 {
		t.Fatal("ready-gated handback started twice or sent the obsolete talk intent")
	}
}

const talkEnginePeer = "synthetic-peer-open-id"
const talkEngineProfile = "synthetic-corp"

type talkEngineFixture struct {
	engine    *Engine
	cfg       *dingconfig.Config
	origin    TalkOrigin
	app       *talkEngineApp
	transport *talkEngineTransport
	agents    *agentruntime.Registry
	platforms *platformapi.Registry
	proxy     agentruntime.Agent
}

func newTalkEngineFixture(t *testing.T, existingPolicy string) *talkEngineFixture {
	t.Helper()
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &talkEngineFixture{
		origin:    TalkOrigin{AgentType: "codex", SessionID: "synthetic-original-app-thread", WorkDir: cwd},
		app:       &talkEngineApp{state: "idle", findKnown: true, receipts: map[string]agentruntime.AppTurnReceipt{}},
		transport: &talkEngineTransport{identity: platformapi.SelfInfo{UserID: "owner-user", OpenID: "owner-open", Name: "合成订阅者"}}, agents: agentruntime.NewRegistry(), platforms: platformapi.NewRegistry(),
	}
	f.agents.MustRegister(agentruntime.Definition{Type: "codex", New: func(opts map[string]any) (agentruntime.Agent, error) {
		workDir, _ := opts["work_dir"].(string)
		if workDir != f.origin.WorkDir {
			if f.proxy != nil {
				return f.proxy, nil
			}
			return nil, fmt.Errorf("unexpected source cwd %q", workDir)
		}
		return f.app, nil
	}})
	f.platforms.MustRegister(platformapi.Definition{Type: "dingtalkdws", New: func(map[string]any) (platformapi.Transport, error) { return f.transport, nil }})
	f.cfg = &dingconfig.Config{
		Runtime:   dingconfig.RuntimeConfig{DataDir: t.TempDir(), ListenInterval: time.Second},
		Agents:    map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: "codex", WorkDir: cwd}, "execution": {Type: "codex", WorkDir: cwd}},
		Platforms: map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
	}
	if existingPolicy != "" {
		f.cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
			ID: "synthetic-long-lived", Name: "合成长期订阅", Platform: "dingtalkdws", Mode: "agent", SendPolicy: existingPolicy,
			Source:       dingconfig.SourceConfig{Type: "user", Target: talkEnginePeer, TargetOpenID: talkEnginePeer, Profile: talkEngineProfile},
			TriggerScope: "others", AllowExtendedSend: true,
		}}
	}
	f.cfg.ApplyDefaults()
	f.open(t)
	t.Cleanup(func() { drainEngine(f.engine); _ = f.engine.store.Close() })
	return f
}

func (f *talkEngineFixture) open(t *testing.T) {
	t.Helper()
	store, err := NewStoreWithSubscriptionCleanup(f.cfg.Runtime.DataDir, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.engine = newEngineWithPlatforms(f.cfg, store, "", f.platforms, map[string]platformapi.Transport{"dingtalkdws": f.transport})
	f.engine.agentRegistry = f.agents
}
func (f *talkEngineFixture) restart(t *testing.T) {
	t.Helper()
	drainEngine(f.engine)
	if err := f.engine.store.Close(); err != nil {
		t.Fatal(err)
	}
	f.open(t)
}
func (f *talkEngineFixture) startRequest() TalkStartRequest {
	return TalkStartRequest{TargetOpenID: talkEnginePeer, Profile: talkEngineProfile, RequestID: "synthetic-start", Body: "合成提问：需要兼容哪些调用方？", Origin: f.origin}
}
func (f *talkEngineFixture) start(t *testing.T) TalkStatus {
	t.Helper()
	status, err := f.engine.StartTalk(context.Background(), f.startRequest())
	if err != nil {
		t.Fatalf("StartTalk: %v", err)
	}
	return status
}
func (f *talkEngineFixture) startItem(t *testing.T, talkID string) *InboxItem {
	t.Helper()
	talk := f.engine.store.Talk(talkID)
	if talk == nil {
		t.Fatal("talk was not persisted")
	}
	item := f.engine.store.ItemSnapshot(talk.StartItemID)
	if item == nil {
		t.Fatal("start intent was not persisted")
	}
	return item
}
func (f *talkEngineFixture) approve(t *testing.T, itemID string) {
	t.Helper()
	item := f.engine.store.ItemSnapshot(itemID)
	if item == nil || item.ActionPlan == nil {
		t.Fatal("approval has no durable Action Plan")
	}
	if err := f.engine.ApproveExpected(context.Background(), itemID, item.ActionPlan.PlanID); err != nil {
		t.Fatalf("ApproveExpected: %v", err)
	}
}
func (f *talkEngineFixture) poll(t *testing.T) {
	t.Helper()
	if _, err := f.engine.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
}
func (f *talkEngineFixture) peerMessage(id, body string) platformapi.Message {
	return platformapi.Message{ID: id, OpenMessageID: "remote-" + id, Platform: "dingtalkdws", ConversationID: "synthetic-direct-chat", Sender: "合成联系人", SenderOpenID: talkEnginePeer, Content: body, Profile: talkEngineProfile, CreateTimeUnixMilli: time.Now().UnixMilli()}
}
func (f *talkEngineFixture) closeRequest(requestID, after string) TalkCloseRequest {
	return TalkCloseRequest{RequestID: requestID, After: after, Reason: "completed", Origin: f.origin}
}
func requireTalkEngineError(t *testing.T, err error, code string) {
	t.Helper()
	var target *TalkError
	if !errors.As(err, &target) || target.Code != code {
		t.Fatalf("error = %v; want TalkError code %s", err, code)
	}
}

type talkEngineAppDelivery struct{ SessionID, EventID, Prompt string }
type talkEngineApp struct {
	mu             sync.Mutex
	state          string
	deliverUnknown bool
	deliverBusy    bool
	emptyTurnID    bool
	findKnown      bool
	calls          []talkEngineAppDelivery
	receipts       map[string]agentruntime.AppTurnReceipt
	starts         int
}

func (a *talkEngineApp) Name() string { return "codex" }
func (a *talkEngineApp) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	a.mu.Lock()
	a.starts++
	a.mu.Unlock()
	return nil, errors.New("background session is forbidden in talk tests")
}
func (a *talkEngineApp) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *talkEngineApp) Stop() error { return nil }
func (a *talkEngineApp) InspectAppSession(_ context.Context, _ string) (agentruntime.AppSessionStatus, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return agentruntime.AppSessionStatus{State: a.state}, nil
}
func (a *talkEngineApp) DeliverAppTurn(_ context.Context, sessionID, eventID, prompt string) (agentruntime.AppTurnReceipt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != "idle" {
		return agentruntime.AppTurnReceipt{State: "busy"}, nil
	}
	a.calls = append(a.calls, talkEngineAppDelivery{sessionID, eventID, prompt})
	if a.deliverBusy {
		return agentruntime.AppTurnReceipt{State: "busy"}, nil
	}
	receipt := agentruntime.AppTurnReceipt{State: "accepted", TurnID: fmt.Sprintf("synthetic-app-turn-%d", len(a.calls))}
	if a.emptyTurnID {
		receipt.TurnID = ""
	}
	a.receipts[talkHash(sessionID, eventID, prompt)] = receipt
	if a.deliverUnknown {
		return agentruntime.AppTurnReceipt{State: "unknown"}, context.DeadlineExceeded
	}
	return receipt, nil
}
func (a *talkEngineApp) FindAppTurn(_ context.Context, sessionID, eventID, prompt string) (agentruntime.AppTurnReceipt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.findKnown {
		if receipt, ok := a.receipts[talkHash(sessionID, eventID, prompt)]; ok {
			return receipt, nil
		}
	}
	return agentruntime.AppTurnReceipt{State: "unknown"}, nil
}
func (a *talkEngineApp) setState(state string) { a.mu.Lock(); a.state = state; a.mu.Unlock() }
func (a *talkEngineApp) deliveries() []talkEngineAppDelivery {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]talkEngineAppDelivery(nil), a.calls...)
}
func (a *talkEngineApp) backgroundStarts() int { a.mu.Lock(); defer a.mu.Unlock(); return a.starts }

type talkEngineTransport struct {
	mu            sync.Mutex
	reads         int
	messages      []platformapi.Message
	sends         []platformapi.Outbound
	deliveryError error
	onDeliver     func(context.Context, platformapi.Outbound) error
	identity      platformapi.SelfInfo
	reject        bool
	pageSize      int
}

func (p *talkEngineTransport) Read(ctx context.Context, request platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
	if err := ctx.Err(); err != nil {
		return platformapi.ReadResult{}, err
	}
	p.mu.Lock()
	p.reads++
	var page []platformapi.Message
	for _, message := range p.messages {
		if message.Profile == request.Source.Profile && message.CreateTimeUnixMilli >= request.From.UnixMilli() && message.CreateTimeUnixMilli <= request.Through.UnixMilli() {
			page = append(page, message)
		}
	}
	pageSize := p.pageSize
	p.mu.Unlock()
	if pageSize <= 0 || len(page) == 0 {
		pageSize = len(page) + 1
	}
	for start := 0; start < len(page); start += pageSize {
		end := min(start+pageSize, len(page))
		covered := request.Through
		if end < len(page) {
			covered = time.UnixMilli(page[end-1].CreateTimeUnixMilli)
		}
		if err := consume(platformapi.ReadPage{Messages: page[start:end], CoveredThrough: covered}); err != nil {
			return platformapi.ReadResult{}, err
		}
	}
	if len(page) == 0 {
		if err := consume(platformapi.ReadPage{CoveredThrough: request.Through}); err != nil {
			return platformapi.ReadResult{}, err
		}
	}
	return platformapi.ReadResult{Complete: true}, nil
}
func (p *talkEngineTransport) Prepare(_ context.Context, out platformapi.Outbound) (platformapi.Outbound, error) {
	if out.Source.Profile != talkEngineProfile || out.Source.TargetOpenID != talkEnginePeer {
		return out, errors.New("wrong frozen talk destination")
	}
	return out, nil
}
func (p *talkEngineTransport) Deliver(ctx context.Context, out platformapi.Outbound) (platformapi.Delivery, error) {
	p.mu.Lock()
	p.sends = append(p.sends, out)
	n, callback, failure, reject := len(p.sends), p.onDeliver, p.deliveryError, p.reject
	p.mu.Unlock()
	if callback != nil {
		if err := callback(ctx, out); err != nil {
			return platformapi.Delivery{}, err
		}
	}
	if failure != nil {
		return platformapi.Delivery{}, failure
	}
	if reject {
		return platformapi.Delivery{State: platformapi.DeliveryRejected, Detail: "synthetic send rejected"}, nil
	}
	return platformapi.Delivery{State: platformapi.DeliveryConfirmed, MessageID: fmt.Sprintf("synthetic-send-%d", n), Receipt: platformapi.SendReceipt{UUID: out.OperationID, ConversationID: "synthetic-direct-chat", Profile: out.Source.Profile}}, nil
}
func (p *talkEngineTransport) Identity(context.Context, string) (*platformapi.SelfInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	identity := p.identity
	return &identity, nil
}
func (p *talkEngineTransport) switchAccount() {
	p.mu.Lock()
	p.identity = platformapi.SelfInfo{UserID: "another-owner-user", OpenID: "another-owner-open", Name: "另一个合成账号"}
	p.mu.Unlock()
}
func (p *talkEngineTransport) add(message platformapi.Message) {
	p.mu.Lock()
	p.messages = append(p.messages, message)
	p.mu.Unlock()
}
func (p *talkEngineTransport) sent() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.sends) }
func (p *talkEngineTransport) outbounds() []platformapi.Outbound {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]platformapi.Outbound(nil), p.sends...)
}
