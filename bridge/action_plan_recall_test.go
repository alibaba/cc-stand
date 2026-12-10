package bridge

import (
	"bytes"
	platformapi "github.com/alibaba/cc-stand/platform"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestReplyBindingAndConsoleRecallLifecycle(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	dwsBin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"chat message send"*) echo '{"success":true,"result":{"openTaskId":"task-1"}}' ;;
  *"chat message recall"*) echo '{"success":true,"result":{}}' ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, callsPath)
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": dwsBin, "discover_profiles": false})
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Message.ConversationID = "cid-recall"
		item.Messages[0].ConversationID = "cid-recall"
	})
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "需要撤回的正式回复",
	}}}, ActionPlanAuthorization{})
	if err != nil || result.Status != "sent" {
		t.Fatalf("submit = %#v, %v", result, err)
	}
	sent := engine.store.ItemSnapshot(itemID)
	attempt := sent.ActionAttempts[0]
	if attempt.RemoteTaskID != "task-1" || attempt.DeliveryUUID == "" || attempt.OutboundContentHash == "" || attempt.RemoteMessageID != "" {
		t.Fatalf("unbound attempt = %#v", attempt)
	}

	echoAt := attempt.SentAt.Add(time.Second)
	outbound := formatOutboundContent(sub, sent.Message, "需要撤回的正式回复", nil, engine.aiDisclosureFor(sub).text)
	engine.bindOutboundMessage(sub, platformapi.Message{
		ID: "remote-message-1", OpenMessageID: "remote-message-1", ConversationID: attempt.RemoteConversationID,
		Content: outbound, IsSelf: true, CreateTimeUnixMilli: echoAt.UnixMilli(),
	})
	bound := engine.store.ItemSnapshot(itemID)
	if bound.ActionAttempts[0].RemoteMessageID != "remote-message-1" {
		t.Fatalf("binding = %#v", bound.ActionAttempts[0])
	}

	if _, err := engine.RecallSentAction(context.Background(), RecallTargetRequest{ItemID: itemID, PlanID: bound.ActionPlan.PlanID, ActionID: bound.ActionPlan.Actions[0].ActionID}); err != nil {
		t.Fatal(err)
	}
	recalled := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if recalled.RecallStatus != ActionDeliveryRecalled || recalled.RecalledAt == nil || recalled.SentAt == nil {
		t.Fatalf("recalled attempt = %#v", recalled)
	}
	calls, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "chat message recall --conversation-id "+attempt.RemoteConversationID+" --msg-id remote-message-1") {
		t.Fatalf("recall call missing:\n%s", calls)
	}
}

func TestBindOutboundMessageRefusesAmbiguousCandidates(t *testing.T) {
	engine, sub, firstID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	first := engine.store.ItemSnapshot(firstID)
	now := time.Now()
	plan := &ActionPlan{PlanID: "plan", Actions: []Action{{ActionID: "action-1", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "same"}}}}
	for index, id := range []string{first.ID, first.ID + "-duplicate"} {
		item := first
		if index > 0 {
			item = newRoundItem(sub, []platformapi.Message{{ID: "m-2", ConversationID: first.Message.ConversationID}}, nil)
			item.ID = id
		}
		item.ActionPlan = plan
		item.ActionAttempts = []ActionAttempt{{PlanID: plan.PlanID, ActionID: "action-1", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteConversationID: first.Message.ConversationID, OutboundContentHash: outboundContentHash("same")}}
		item.Status = StatusSent
		if err := engine.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}
	engine.bindOutboundMessage(sub, platformapi.Message{OpenMessageID: "remote", ConversationID: first.Message.ConversationID, Content: "same", IsSelf: true, CreateTimeUnixMilli: now.UnixMilli()})
	for _, id := range []string{first.ID, first.ID + "-duplicate"} {
		if got := engine.store.ItemSnapshot(id).ActionAttempts[0].RemoteMessageID; got != "" {
			t.Fatalf("ambiguous candidate %s was bound to %q", id, got)
		}
	}
}

func TestBindOutboundMessagePreservesEchoWhileReplyIsSending(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Message.ConversationID = "cid-binding"
		item.Messages[0].ConversationID = "cid-binding"
		item.ActionPlan = &ActionPlan{PlanID: "plan", Actions: []Action{{ActionID: "action-1", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "same"}}}}
		item.ActionAttempts = []ActionAttempt{{
			PlanID: "plan", ActionID: "action-1", Type: ActionTypeReply,
			Status: ActionDeliverySending, StartedAt: &now,
			RemoteConversationID: "cid-binding",
			OutboundContentHash:  outboundContentHash("same"),
		}}
	})

	engine.bindOutboundMessage(sub, platformapi.Message{
		OpenMessageID: "remote-while-sending", ConversationID: "cid-binding",
		Content: "same", IsSelf: true, CreateTimeUnixMilli: now.Add(time.Second).UnixMilli(),
	})

	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.RemoteMessageID != "remote-while-sending" || attempt.Status != ActionDeliverySending {
		t.Fatalf("sending echo was not preserved: %#v", attempt)
	}
}

func TestBindOutboundMessageRejectsMissingTimestamp(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Message.ConversationID = "cid-binding"
		item.Messages[0].ConversationID = "cid-binding"
		item.ActionPlan = &ActionPlan{PlanID: "plan", Actions: []Action{{ActionID: "action-1", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "same"}}}}
		item.ActionAttempts = []ActionAttempt{{
			PlanID: "plan", ActionID: "action-1", Type: ActionTypeReply,
			Status: ActionDeliverySent, SentAt: &now,
			RemoteConversationID: "cid-binding",
			OutboundContentHash:  outboundContentHash("same"),
		}}
	})

	engine.bindOutboundMessage(sub, platformapi.Message{
		OpenMessageID: "remote-without-time", ConversationID: "cid-binding",
		Content: "same", IsSelf: true,
	})

	if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0].RemoteMessageID; got != "" {
		t.Fatalf("timestamp-less echo was bound to %q", got)
	}
}

func TestBindOutboundMessageRejectsDifferentProfile(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.ActionPlan = &ActionPlan{PlanID: "plan", Actions: []Action{{ActionID: "action-1", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "same"}}}}
		item.ActionAttempts = []ActionAttempt{{PlanID: "plan", ActionID: "action-1", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteConversationID: "cid-binding", RemoteProfileTag: "corp-a", OutboundContentHash: outboundContentHash("same")}}
	})
	engine.bindOutboundMessage(sub, platformapi.Message{OpenMessageID: "wrong-profile", ConversationID: "cid-binding", Profile: "corp-b", Content: "same", IsSelf: true, CreateTimeUnixMilli: now.UnixMilli()})
	if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0].RemoteMessageID; got != "" {
		t.Fatalf("cross-profile echo was bound to %q", got)
	}
}

func TestReplyPersistsCanonicalProfileBeforeDWSResult(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	sub.Source.Profile = "corp-secondary"
	engine.cfg.Subscriptions[0] = sub
	engine.updateItem(itemID, func(item *InboxItem) { item.Source = sub.Source })
	dwsBin := filepath.Join(t.TempDir(), "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho 'transport closed' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": dwsBin, "discover_profiles": false})
	item := engine.store.ItemSnapshot(itemID)
	_, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "发送失败也要保留 profile",
	}}}, ActionPlanAuthorization{})
	if err == nil {
		t.Fatal("SubmitActionPlan() unexpectedly succeeded")
	}
	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.RemoteProfile != "corp-secondary" || attempt.RemoteTaskID != "" {
		t.Fatalf("pre-send binding intent = %#v", attempt)
	}
}

func TestReconcileRecallRejectsChangedTargetAtomically(t *testing.T) {
	engine, _, targetID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	target := engine.store.ItemSnapshot(targetID)
	target.Status = StatusSent
	target.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "different-action", ActionRequest: ActionRequest{Type: ActionTypeReply}}}}
	target.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "different-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RecallStatus: ActionDeliveryUnknown}}
	if err := engine.store.UpsertItem(target); err != nil {
		t.Fatal(err)
	}
	recallID := targetID + "-recall"
	recall := newRoundItem(engine.cfg.Subscriptions[0], []platformapi.Message{{ID: "m-recall"}}, nil)
	recall.ID = recallID
	recall.Status = StatusFailed
	recall.ActionPlan = &ActionPlan{PlanID: "recall-plan", Actions: []Action{{ActionID: "recall-action", ActionRequest: ActionRequest{Type: ActionTypeRecall, RecallTarget: &RecallTargetRequest{ItemID: targetID, PlanID: "sent-plan", ActionID: "missing-action"}}}}}
	recall.ActionAttempts = []ActionAttempt{{PlanID: "recall-plan", ActionID: "recall-action", Type: ActionTypeRecall, Status: ActionDeliveryUnknown}}
	if err := engine.store.UpsertItem(recall); err != nil {
		t.Fatal(err)
	}

	if err := engine.ReconcileActionPlan(context.Background(), recallID, true); err == nil {
		t.Fatal("ReconcileActionPlan() unexpectedly accepted a changed target")
	}
	gotRecall := engine.store.ItemSnapshot(recallID)
	gotTarget := engine.store.ItemSnapshot(targetID)
	if gotRecall.ActionAttempts[0].Status != ActionDeliveryUnknown || gotTarget.ActionAttempts[0].RecallStatus != ActionDeliveryUnknown {
		t.Fatalf("non-atomic reconciliation changed state: recall=%#v target=%#v", gotRecall.ActionAttempts[0], gotTarget.ActionAttempts[0])
	}
}

func TestRecallValidationRejectsCrossSubscriptionAndUnboundReply(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	target := engine.store.ItemSnapshot(itemID)
	target.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "sent-action", ActionRequest: ActionRequest{Type: ActionTypeReply}}}}
	target.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "sent-action", Type: ActionTypeReply, Status: ActionDeliverySent}}
	if err := engine.store.UpsertItem(target); err != nil {
		t.Fatal(err)
	}
	plan := &ActionPlan{Actions: []Action{{ActionID: "recall-action", ActionRequest: ActionRequest{Type: ActionTypeRecall, RecallTarget: &RecallTargetRequest{ItemID: itemID, PlanID: "sent-plan", ActionID: "sent-action"}}}}}
	problems := engine.prepareRecallActions(sub, plan)
	if len(problems) != 1 || problems[0].Reason != "remote_message_not_bound" {
		t.Fatalf("problems = %#v", problems)
	}
}

func TestRejectedConsoleRecallDoesNotCreateSyntheticItem(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Status = StatusSent
		item.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "sent-action", ActionRequest: ActionRequest{Type: ActionTypeReply}}}}
		item.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "sent-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "remote", RemoteConversationID: "cid", RecallStatus: ActionDeliveryRecalled}}
	})
	before := len(engine.store.ListInbox())
	if _, err := engine.RecallSentAction(context.Background(), RecallTargetRequest{ItemID: itemID, PlanID: "sent-plan", ActionID: "sent-action"}); err == nil {
		t.Fatal("stale recall unexpectedly succeeded")
	}
	if after := len(engine.store.ListInbox()); after != before {
		t.Fatalf("rejected recall created %d synthetic items", after-before)
	}
}

func TestRecallOutcomePersistsOwnerAndTargetAtomically(t *testing.T) {
	engine, sub, targetID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "calls")), "discover_profiles": false})
	now := time.Now()
	engine.updateItem(targetID, func(item *InboxItem) {
		item.Status = StatusSent
		item.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "sent-action", ActionRequest: ActionRequest{Type: ActionTypeReply}}}}
		item.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "sent-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "remote", RemoteConversationID: "cid"}}
	})
	owner := newRoundItem(sub, nil, []UserInstruction{{At: now, Content: "recall"}})
	owner.ID = targetID + "-owner"
	owner.ActionPlan = &ActionPlan{PlanID: "recall-plan", Actions: []Action{{ActionID: "recall-action", ActionRequest: ActionRequest{Type: ActionTypeRecall}}}}
	owner.ActionAttempts = []ActionAttempt{{PlanID: "recall-plan", ActionID: "recall-action", Type: ActionTypeRecall, Status: ActionDeliverySending}}
	if err := engine.store.UpsertItem(owner); err != nil {
		t.Fatal(err)
	}
	action := Action{ActionID: "recall-action", ActionRequest: ActionRequest{Type: ActionTypeRecall, RecallTarget: &RecallTargetRequest{ItemID: targetID, PlanID: "sent-plan", ActionID: "sent-action"}}, ResolvedRecallMessageID: "remote", ResolvedRecallConversationID: "cid"}
	if err := engine.sendRecallAction(context.Background(), sub, owner, action); err != nil {
		t.Fatal(err)
	}
	if got := engine.store.ItemSnapshot(owner.ID).ActionAttempts[0].Status; got != ActionDeliverySent {
		t.Fatalf("owner status = %q", got)
	}
	if got := engine.store.ItemSnapshot(targetID).ActionAttempts[0].RecallStatus; got != ActionDeliveryRecalled {
		t.Fatalf("target status = %q", got)
	}
}

func TestManualWebReplyCreatesTrackedActionPlan(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "calls")), "discover_profiles": false})
	if err := engine.Reply(context.Background(), itemID, "人工回复"); err != nil {
		t.Fatal(err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.ActionPlan == nil || len(item.ActionAttempts) != 1 || item.ActionAttempts[0].Status != ActionDeliverySent {
		t.Fatalf("manual reply was not tracked: %#v", item)
	}
}

func TestLegacyWebApproveCreatesTrackedActionPlan(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "calls")), "discover_profiles": false})
	engine.updateItem(itemID, func(item *InboxItem) { item.Status = StatusDraft; item.ReplyDraft = "旧草稿" })
	if err := engine.Approve(context.Background(), itemID); err != nil {
		t.Fatal(err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.ActionPlan == nil || len(item.ActionAttempts) != 1 || item.ActionAttempts[0].Status != ActionDeliverySent {
		t.Fatalf("legacy approval was not tracked: %#v", item)
	}
}

func TestRecoverStaleRoundsMarksTerminalTargetRecallUnknown(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Status = StatusSent
		item.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "sent-action", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "原回复"}}}}
		item.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "sent-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RecallStatus: ActionDeliveryRecalling}}
	})

	engine.RecoverStaleRounds(context.Background())

	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.RecallStatus != ActionDeliveryUnknown || !strings.Contains(attempt.RecallError, "restarted") {
		t.Fatalf("recovered recall = %#v", attempt)
	}
}

func TestRecallDefiniteFailureIsRetryableAndPreservesSentRecord(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	dwsBin := filepath.Join(t.TempDir(), "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho '无权限撤回该消息' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": dwsBin, "discover_profiles": false})
	now := time.Now()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Status = StatusSent
		item.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "sent-action", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "原回复"}}}}
		item.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "sent-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "remote-1", RemoteConversationID: "cid-1"}}
	})
	action := Action{ActionID: "recall-action", ActionRequest: ActionRequest{Type: ActionTypeRecall, RecallTarget: &RecallTargetRequest{ItemID: itemID, PlanID: "sent-plan", ActionID: "sent-action"}}, ResolvedRecallMessageID: "remote-1", ResolvedRecallConversationID: "cid-1"}
	owner := recallOwnerForTest(t, engine, sub, itemID, action.ActionID)

	err := engine.sendRecallAction(context.Background(), sub, owner, action)
	var deliveryErr *actionDeliveryError
	if !errors.As(err, &deliveryErr) || deliveryErr.Status != ActionDeliveryFailed {
		t.Fatalf("error = %#v, want definite failed delivery", err)
	}
	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.Status != ActionDeliverySent || attempt.SentAt == nil || attempt.RecallStatus != ActionDeliveryFailed {
		t.Fatalf("failed recall changed sent audit = %#v", attempt)
	}
}

func TestRecallFailureDoesNotPersistRawDWSError(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	dwsBin := filepath.Join(t.TempDir(), "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho 'permission denied diagnostic=sensitive-fixture-value' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": dwsBin, "discover_profiles": false})
	now := time.Now()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Status = StatusSent
		item.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "sent-action", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "原回复"}}}}
		item.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "sent-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "remote-1", RemoteConversationID: "cid-1"}}
	})
	action := Action{ActionID: "recall-action", ActionRequest: ActionRequest{Type: ActionTypeRecall, RecallTarget: &RecallTargetRequest{ItemID: itemID, PlanID: "sent-plan", ActionID: "sent-action"}}, ResolvedRecallMessageID: "remote-1", ResolvedRecallConversationID: "cid-1"}
	owner := recallOwnerForTest(t, engine, sub, itemID, action.ActionID)

	err := engine.sendRecallAction(context.Background(), sub, owner, action)
	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if err == nil || strings.Contains(err.Error(), "sensitive-fixture-value") || strings.Contains(attempt.RecallError, "sensitive-fixture-value") {
		t.Fatalf("raw DWS error escaped: err=%v attempt=%#v", err, attempt)
	}
}

func TestFormatHistoryMarksRecalledContentWithoutDeletingIt(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	now := time.Now()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "sent-action", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "需要保留的原文"}}}}
		item.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "sent-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "remote-recalled", RecallStatus: ActionDeliveryRecalled}}
	})
	engine.store.AppendMessages(sub.ID, []platformapi.Message{{ID: "remote-recalled", OpenMessageID: "remote-recalled", Sender: "我", Content: "需要保留的原文", CreateTimeUnixMilli: now.UnixMilli()}})

	history := engine.FormatHistory(sub.ID, 0, 0, 10)
	if !strings.Contains(history, "[已撤回] 需要保留的原文") {
		t.Fatalf("history did not retain recalled content:\n%s", history)
	}
}

func TestRecallHTTPAPIsExposeOnlyLocalTargetsAndExecuteWebAuthorization(t *testing.T) {
	engine, sub, currentID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	dwsBin := filepath.Join(t.TempDir(), "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho '{\"success\":true,\"result\":{}}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": dwsBin, "discover_profiles": false})
	prior := engine.store.ItemSnapshot(currentID)
	prior.ID = "prior-http-recall"
	prior.Status = StatusSent
	now := time.Now()
	prior.ActionPlan = &ActionPlan{PlanID: "prior-plan", Actions: []Action{{ActionID: "prior-action", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "待撤回正文"}}}}
	prior.ActionAttempts = []ActionAttempt{{PlanID: "prior-plan", ActionID: "prior-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "secret-remote-message-id", RemoteConversationID: "cid-http"}}
	if err := engine.store.UpsertItem(prior); err != nil {
		t.Fatal(err)
	}
	server := &Server{engine: engine, config: engine.cfg, clients: map[chan sseMessage]bool{}}
	handler := server.Handler()

	listRequest := httptest.NewRequest(http.MethodPost, "/api/internal/recall/list", bytes.NewBufferString(`{"item_id":"`+currentID+`"}`))
	listResponse := httptest.NewRecorder()
	handler.ServeHTTP(listResponse, listRequest)
	if listResponse.Code != http.StatusOK || !strings.Contains(listResponse.Body.String(), `"item_id":"prior-http-recall"`) || !strings.Contains(listResponse.Body.String(), `"recall_ready":true`) {
		t.Fatalf("recall list response = %d %s", listResponse.Code, listResponse.Body.String())
	}
	if strings.Contains(listResponse.Body.String(), "secret-remote-message-id") || strings.Contains(listResponse.Body.String(), "cid-http") {
		t.Fatalf("recall list leaked remote target: %s", listResponse.Body.String())
	}

	recallRequest := httptest.NewRequest(http.MethodPost, "/api/inbox/prior-http-recall/recall", bytes.NewBufferString(`{"plan_id":"prior-plan","action_id":"prior-action"}`))
	recallResponse := httptest.NewRecorder()
	handler.ServeHTTP(recallResponse, recallRequest)
	if recallResponse.Code != http.StatusOK || !strings.Contains(recallResponse.Body.String(), `"status":"recalled"`) {
		t.Fatalf("web recall response = %d %s", recallResponse.Code, recallResponse.Body.String())
	}
	if got := engine.store.ItemSnapshot(prior.ID).ActionAttempts[0].RecallStatus; got != ActionDeliveryRecalled {
		t.Fatalf("recall status = %q", got)
	}
}

func TestConcurrentRecallClaimsTargetOnlyOnce(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "calls")
	dwsBin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf("#!/bin/sh\nprintf 'recall\\n' >> %q\necho '{\"success\":true,\"result\":{}}'\n", callsPath)
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": dwsBin, "discover_profiles": false})
	now := time.Now()
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Status = StatusSent
		item.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "sent-action", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "原回复"}}}}
		item.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "sent-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "remote-1", RemoteConversationID: "cid-1"}}
	})
	action := Action{ActionID: "recall-action", ActionRequest: ActionRequest{Type: ActionTypeRecall, RecallTarget: &RecallTargetRequest{ItemID: itemID, PlanID: "sent-plan", ActionID: "sent-action"}}, ResolvedRecallMessageID: "remote-1", ResolvedRecallConversationID: "cid-1"}
	owner := recallOwnerForTest(t, engine, sub, itemID, action.ActionID)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_ = engine.sendRecallAction(context.Background(), sub, owner, action)
		}()
	}
	close(start)
	wg.Wait()

	calls, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(calls), "recall"); got != 1 {
		t.Fatalf("DWS recall calls = %d, want 1; calls=%q", got, calls)
	}
	if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0].RecallStatus; got != ActionDeliveryRecalled {
		t.Fatalf("final recall status = %q", got)
	}
}

func recallOwnerForTest(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig, targetID, actionID string) *InboxItem {
	t.Helper()
	now := time.Now()
	owner := newRoundItem(sub, nil, []UserInstruction{{At: now, Content: "recall"}})
	owner.ID = targetID + "-recall-owner"
	owner.ActionPlan = &ActionPlan{PlanID: "recall-plan", Actions: []Action{{ActionID: actionID, ActionRequest: ActionRequest{Type: ActionTypeRecall}}}}
	owner.ActionAttempts = []ActionAttempt{{PlanID: "recall-plan", ActionID: actionID, Type: ActionTypeRecall, Status: ActionDeliverySending}}
	if err := engine.store.UpsertItem(owner); err != nil {
		t.Fatal(err)
	}
	return owner
}
