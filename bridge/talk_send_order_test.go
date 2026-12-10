package bridge

import (
	"context"
	"strings"
	"testing"
)

func TestTalkSendRequiresAcceptedFirstMessage(t *testing.T) {
	for _, state := range []string{"pending_approval", "sending", "unknown", "failed"} {
		t.Run(state, func(t *testing.T) {
			f := newTalkEngineFixture(t, "")
			status := f.start(t)
			first := f.startItem(t, status.TalkID)
			if state != "pending_approval" {
				_, err := f.engine.store.MutateItem(first.ID, func(item *InboxItem) {
					switch state {
					case "sending":
						item.ActionAttempts[0].Status = ActionDeliverySending
					case "unknown":
						item.ActionAttempts[0].Status = ActionDeliveryUnknown
					case "failed":
						item.Status = StatusFailed
						item.ActionAttempts[0].Status = ActionDeliveryFailed
					}
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.engine.SendTalk(context.Background(), status.TalkID, TalkSendRequest{
				RequestID: "followup-before-first", Body: "合成补充提问", Origin: f.origin,
			})
			requireTalkEngineError(t, err, "first_send_pending")
			if got := f.engine.store.Talk(status.TalkID); len(got.SendRequests) != 1 || got.SendStartedAt != 0 || f.transport.sent() != 0 {
				t.Fatalf("unconfirmed first send admitted or dispatched a follow-up: %+v", got)
			}
		})
	}
}

func TestTalkSendAcceptedFirstDoesNotWaitForNextPoll(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	if f.engine.store.Talk(status.TalkID).State != "opening" {
		t.Fatal("fixture unexpectedly activated before polling")
	}
	_, err := f.engine.SendTalk(context.Background(), status.TalkID, TalkSendRequest{
		RequestID: "followup-after-first", Body: "合成补充提问", Origin: f.origin,
	})
	if err != nil || len(f.engine.store.Talk(status.TalkID).SendRequests) != 2 || f.transport.sent() != 1 {
		t.Fatalf("accepted first send must permit a normal approval draft immediately: %v", err)
	}
}

func TestTalkLegacyFollowupCannotApproveOrClaimBeforeFirstSend(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	req := TalkSendRequest{RequestID: "legacy-followup", Body: "合成旧版补充提问", Origin: f.origin}
	talk := f.engine.store.Talk(status.TalkID)
	item := newTalkItem(talk, req.RequestID, req.Body)
	_, err := f.engine.store.MutateTalk(talk.ID, func(next *TalkRecord) error {
		next.SendRequests[req.RequestID] = TalkSendRecord{RequestID: req.RequestID, BodyHash: talkHash(req.Body), ItemID: item.ID}
		return nil
	}, item)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.engine.submitTalkItem(context.Background(), item.ID); err != nil {
		t.Fatal(err)
	}
	// An existing request retains its idempotent receipt even after admission
	// becomes stricter; it must not create a replacement outbound request.
	if _, err := f.engine.SendTalk(context.Background(), talk.ID, req); err != nil {
		t.Fatalf("legacy request replay lost its original receipt: %v", err)
	}
	item = f.engine.store.ItemSnapshot(item.ID)
	err = f.engine.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID)
	requireTalkEngineError(t, err, "first_send_pending")
	_, _, _, err = f.engine.claimActionForDelivery(item.ID, item.ActionPlan.Actions[0].ActionID)
	requireTalkEngineError(t, err, "first_send_pending")
	item = f.engine.store.ItemSnapshot(item.ID)
	if item.ActionPlanApproved || item.ActionAttempts[0].Status != ActionDeliveryPending || f.transport.sent() != 0 || f.engine.store.Talk(talk.ID).SendStartedAt != 0 {
		t.Fatalf("out-of-order approval or claim changed sending authority: %+v", item)
	}
	f.approve(t, f.startItem(t, talk.ID).ID)
	f.approve(t, item.ID)
	f.transport.add(f.peerMessage("legacy-followup-reply", "对补充提问的合成回复"))
	f.poll(t)
	calls := f.app.deliveries()
	if f.transport.sent() != 2 || len(calls) != 1 || !strings.Contains(calls[0].Prompt, "legacy-followup-reply") {
		t.Fatalf("first accepted receipt did not unlock the original follow-up and its reply: %+v", calls)
	}
}
