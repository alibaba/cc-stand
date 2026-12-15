package bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestInternalReactApprovalCreatesActionPlanWithoutAddingEmoji(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})

	status, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "赞", false)
	if err != nil {
		t.Fatal(err)
	}
	if status != "draft_created" {
		t.Fatalf("status = %q, want draft_created", status)
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "add-emoji") {
		t.Fatalf("approval reaction wrote DWS: %s", data)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusDraft || item.ActionPlan == nil || item.ActionPlan.Actions[0].Type != ActionTypeReact {
		t.Fatalf("item = %#v", item)
	}
}

func TestLegacyReactionThenReplyApprovalStaysInOneActionPlan(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	if status, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "赞", false); err != nil || status != "draft_created" {
		t.Fatalf("react = %q, %v", status, err)
	}
	if status, err := engine.InternalReply(context.Background(), itemID, "收到", false, nil); err != nil || status != "draft_updated" {
		t.Fatalf("reply = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.ActionPlan == nil || len(item.ActionPlan.Actions) != 2 || item.ActionPlan.Actions[1].Type != ActionTypeReply || item.ActionPlan.ContinueTurn {
		t.Fatalf("grouped plan = %#v", item.ActionPlan)
	}
	if len(item.ActionPlanHistory) != 1 || item.ActionPlanHistory[0].Plan == nil || len(item.ActionPlanHistory[0].Plan.Actions) != 1 || item.ActionPlanHistory[0].Plan.PlanID == item.ActionPlan.PlanID {
		t.Fatalf("immutable plan history = %#v", item.ActionPlanHistory)
	}
	if err := engine.Approve(context.Background(), itemID); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(callsPath)
	if !strings.Contains(string(data), "chat message add-emoji") || !strings.Contains(string(data), "chat message send") {
		t.Fatalf("approval did not execute both actions:\n%s", data)
	}
}

func TestLegacyReactionThenReplyAutoUsesReplacementWithoutReplayingReaction(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	if status, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "赞", false); err != nil || status != "reacted" {
		t.Fatalf("react = %q, %v", status, err)
	}
	if status, err := engine.InternalReply(context.Background(), itemID, "收到", false, nil); err != nil || status != "sent" {
		t.Fatalf("reply = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.ActionPlan == nil || len(item.ActionPlan.Actions) != 2 || item.ActionPlan.Actions[0].Type != ActionTypeReact || item.ActionPlan.Actions[1].Type != ActionTypeReply || len(item.ActionPlanHistory) != 1 ||
		item.ActionPlanHistory[0].Plan == nil || len(item.ActionPlanHistory[0].Plan.Actions) != 1 || item.ActionPlanHistory[0].Plan.Actions[0].Type != ActionTypeReact || item.Status != StatusSent {
		t.Fatalf("replacement item = %#v", item)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "chat message add-emoji") != 1 || strings.Count(string(data), "chat message send") != 1 {
		t.Fatalf("legacy replacement replayed or lost an action:\n%s", data)
	}
}

func TestLegacyReconciliationPreservesConcurrentIgnored(t *testing.T) {
	testLegacyConcurrentTerminal(t, StatusIgnored, ActionDeliverySkipped)
}

func TestLegacyReconciliationPreservesConcurrentSent(t *testing.T) {
	testLegacyConcurrentTerminal(t, StatusSent, ActionDeliverySent)
}

func testLegacyConcurrentTerminal(t *testing.T, terminal InboxStatus, attemptStatus ActionDeliveryStatus) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	if _, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "赞", false); err != nil {
		t.Fatal(err)
	}
	if err := engine.withConfigMutation(func() error { engine.cfg.Subscriptions[0].SendPolicy = dingconfig.SendPolicyApproval; return nil }); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	engine.afterLegacyCommit = func() { close(entered); <-release }
	result := make(chan error, 1)
	go func() {
		_, err := engine.InternalReply(context.Background(), itemID, "收到", false, nil)
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("legacy commit hook not reached")
	}
	if _, err := engine.store.MutateItem(itemID, func(item *InboxItem) {
		item.Status = terminal
		for i := range item.ActionAttempts {
			if item.ActionAttempts[i].Type == ActionTypeReply {
				item.ActionAttempts[i].Status = attemptStatus
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != terminal {
		t.Fatalf("status=%s want %s", item.Status, terminal)
	}
	for _, attempt := range item.ActionAttempts {
		if attempt.Type == ActionTypeReply && attempt.Status != attemptStatus {
			t.Fatalf("attempt=%s want %s", attempt.Status, attemptStatus)
		}
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "chat message send") != 0 {
		t.Fatalf("unexpected send calls: %s", data)
	}
}

func TestLegacyReplacementQueuedPolicyCutoverAllPolicies(t *testing.T) {
	for _, target := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyApproval, dingconfig.SendPolicyAlways} {
		t.Run(target, func(t *testing.T) {
			engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
			callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
			if _, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "赞", false); err != nil {
				t.Fatal(err)
			}
			if _, err := engine.store.MutateItem(itemID, func(item *InboxItem) { item.ActionPlanApproved = false }); err != nil {
				t.Fatal(err)
			}
			if err := engine.withConfigMutation(func() error { engine.cfg.Subscriptions[0].SendPolicy = dingconfig.SendPolicyApproval; return nil }); err != nil {
				t.Fatal(err)
			}
			writerDone := make(chan error, 1)
			hookEntered := make(chan struct{})
			engine.afterLegacyCommit = func() {
				close(hookEntered)
				go func() {
					writerDone <- engine.withConfigMutation(func() error { engine.cfg.Subscriptions[0].SendPolicy = target; return nil })
				}()
				select {
				case err := <-writerDone:
					if err != nil {
						t.Errorf("writer: %v", err)
					}
				case <-time.After(time.Second):
					t.Errorf("writer blocked")
				}
			}
			result := make(chan error, 1)
			go func() {
				_, err := engine.InternalReply(context.Background(), itemID, "收到", false, nil)
				result <- err
			}()
			select {
			case err := <-result:
				if err != nil {
					t.Errorf("reply: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("deadlock")
			}
			select {
			case <-hookEntered:
			default:
				t.Fatal("legacy replacement hook was not reached")
			}
			item := engine.store.ItemSnapshot(itemID)
			data, _ := os.ReadFile(callsPath)
			t.Logf("status=%s attempts=%#v calls=%s", item.Status, item.ActionAttempts, data)
			if target == dingconfig.SendPolicyApproval && item.Status != StatusDraft {
				t.Fatalf("status=%s, want draft", item.Status)
			}
			if target != dingconfig.SendPolicyApproval && item.Status != StatusSent {
				t.Fatalf("status=%s, want sent", item.Status)
			}
			sends := strings.Count(string(data), "chat message send")
			if target == dingconfig.SendPolicyApproval && sends != 0 {
				t.Fatalf("approval sends=%d, calls=%s", sends, data)
			}
			if target != dingconfig.SendPolicyApproval && sends != 1 {
				t.Fatalf("%s sends=%d, calls=%s", target, sends, data)
			}
		})
	}
}

func TestLegacyReactionSequenceStillReplacesDeliveredReaction(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	if status, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "赞", false); err != nil || status != "reacted" {
		t.Fatalf("first react = %q, %v", status, err)
	}
	if status, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "收到", false); err != nil || status != "reacted" {
		t.Fatalf("second react = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.ActionPlan == nil || len(item.ActionPlan.Actions) != 1 || item.ActionPlan.Actions[0].Emoji != "收到" {
		t.Fatalf("current reaction plan = %#v", item.ActionPlan)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "chat message add-emoji") != 2 {
		t.Fatalf("reaction sequence calls:\n%s", data)
	}
}

func TestSubmitActionPlanWaitsForPendingTriggerReaction(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	item := engine.store.ItemSnapshot(itemID)
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingReactionAdds = 1
	w.reactionAddsDone = make(chan struct{})
	w.mu.Unlock()
	done := make(chan ActionPlanResult, 1)
	go func() {
		result, _ := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
			Ref: "react", Type: ActionTypeReact, AnchorMessageID: item.Message.ID, Emoji: "赞",
		}}}, ActionPlanAuthorization{})
		done <- result
	}()
	select {
	case result := <-done:
		t.Fatalf("action plan bypassed pending reaction: %#v", result)
	case <-time.After(50 * time.Millisecond):
	}
	w.mu.Lock()
	w.pendingReactions = append(w.pendingReactions, TriggerReaction{MessageID: item.Message.ID, OpenMessageID: item.Message.OpenMessageID, ConversationID: item.Message.ConversationID, Emoji: "收到"})
	w.pendingReactionAdds = 0
	close(w.reactionAddsDone)
	w.reactionAddsDone = nil
	w.mu.Unlock()
	result := <-done
	if result.Status != "draft_created" {
		t.Fatalf("result = %#v", result)
	}
	if got := engine.store.ItemSnapshot(itemID); len(got.TriggerReactions) != 1 || got.TriggerReactions[0].MessageID != item.Message.ID {
		t.Fatalf("pending reaction was not adopted: %#v", got)
	}
}

func TestApproveLegacyReactionDraftExecutesAndFinishes(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})

	if status, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "赞", false); err != nil {
		t.Fatal(err)
	} else if status != "draft_created" {
		t.Fatalf("status = %q, want draft_created", status)
	}
	if err := engine.Approve(context.Background(), itemID); err != nil {
		t.Fatal(err)
	}

	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.SentAt == nil || item.ReactionSentAt == nil || !item.ActionPlanApproved || !item.ActionPlan.ContinueTurn {
		t.Fatalf("approved reaction item = %#v, want sent with timestamps", item)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "chat message add-emoji") {
		t.Fatalf("approved reaction did not reach DWS: %s", data)
	}
}
