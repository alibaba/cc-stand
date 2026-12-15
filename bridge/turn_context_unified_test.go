package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestOldTurnCapabilityCannotAdoptPendingBeforeAuthorization(t *testing.T) {
	for _, operation := range []string{"reply", "ignore", "execute"} {
		t.Run(operation, func(t *testing.T) {
			engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			item := engine.store.ItemSnapshot(itemID)
			worker := engine.workerFor(sub)
			worker.setActiveProxy(itemID, item.CurrentRevision(), len(item.AllMessages()), 0, 0)
			defer worker.clearActiveProxy(itemID)
			installTestProxyTurnCapability(t, engine, sub.ID, itemID)
			worker.mu.Lock()
			worker.pendingMsgs = append(worker.pendingMsgs, testMessage("pending-capability", "must remain pending"))
			worker.hasTrigger = true
			beforePending := len(worker.pendingMsgs)
			beforeRevision := worker.activeRevision
			beforeMsgEnd := worker.activeMsgEnd
			worker.mu.Unlock()
			beforeItem, _ := json.Marshal(engine.store.ItemSnapshot(itemID))

			auth := ActionPlanAuthorization{DeferStaleInterrupt: true, TurnCapability: "old-capability"}
			var err error
			switch operation {
			case "reply":
				_, err = engine.CommitTurn(context.Background(), itemID, TurnCommit{
					Revision: item.CurrentRevision(), Outcome: TurnOutcomeComplete,
					Actions: []ActionRequest{{Type: ActionTypeReply, Content: "must not commit"}},
				}, auth)
			case "ignore":
				_, err = engine.CommitTurn(context.Background(), itemID, TurnCommit{
					Revision: item.CurrentRevision(), Outcome: TurnOutcomeIgnore, Reason: "must not commit",
				}, auth)
			case "execute":
				_, err = engine.BeginExternalExecute(itemID, "must not start", ExecutionStartOptions{
					ExpectedRevision: item.CurrentRevision(), ImplicitTurn: true, TurnCapability: "old-capability",
				})
			}
			if err == nil || !strings.Contains(err.Error(), "stale_turn") {
				t.Fatalf("%s error = %v, want stale_turn", operation, err)
			}
			afterItem, _ := json.Marshal(engine.store.ItemSnapshot(itemID))
			if string(afterItem) != string(beforeItem) {
				t.Fatalf("%s changed item before capability authorization:\nbefore=%s\nafter=%s", operation, beforeItem, afterItem)
			}
			worker.mu.Lock()
			defer worker.mu.Unlock()
			if len(worker.pendingMsgs) != beforePending || worker.activeRevision != beforeRevision || worker.activeMsgEnd != beforeMsgEnd {
				t.Fatalf("%s changed pending/cursor: pending=%d revision=%d cursor=%d", operation, len(worker.pendingMsgs), worker.activeRevision, worker.activeMsgEnd)
			}
		})
	}
}

func TestUnifiedTurnCommitAcrossSourcePolicyOutcomeMatrix(t *testing.T) {
	for _, sourceType := range []string{"user", "group"} {
		for _, policy := range []string{dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
			for _, outcome := range []string{"reply", "act", "ignore"} {
				sourceType, policy, outcome := sourceType, policy, outcome
				t.Run(sourceType+"_"+policy+"_"+outcome, func(t *testing.T) {
					engine, sub, itemID := newInternalTestEngine(t, policy)
					sub.Source.Type = sourceType
					if sourceType == "group" {
						sub.Source.Target = "stable-group"
						sub.Source.TargetOpenID = ""
					}
					engine.cfg.Subscriptions[0] = sub
					engine.updateItem(itemID, func(item *InboxItem) {
						item.Source = sub.Source
						item.SendPolicy = policy
						item.Message.ConversationID = "recent-message-route"
						item.Messages = []platformapi.Message{item.Message}
					})
					callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
					engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
						"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
					})

					item := engine.store.ItemSnapshot(itemID)
					worker := engine.workerFor(sub)
					worker.setActiveProxy(itemID, item.CurrentRevision(), len(item.AllMessages()), 0, 0)
					defer worker.clearActiveProxy(itemID)
					installTestProxyTurnCapability(t, engine, sub.ID, itemID)
					turn, err := engine.ResolveProxyTurnContext(sub.ID)
					if err != nil || turn.ItemID != itemID || turn.Revision != item.CurrentRevision() {
						t.Fatalf("ResolveProxyTurnContext() = %#v, %v", turn, err)
					}

					systemPrompt := buildSystemMessage(sub, t.TempDir(), "订阅者")
					userPrompt := buildIncomingUserMessage(sub, item)
					visible := strings.ToLower(systemPrompt + "\n" + userPrompt)
					for _, forbidden := range []string{strings.ToLower(itemID), "recall list --item", "act -stdin <", "reply --item", "revision", "respond", "response_plan_enabled"} {
						if strings.Contains(visible, forbidden) {
							t.Fatalf("prompt leaked forbidden turn protocol token %q:\n%s", forbidden, visible)
						}
					}
					if sourceType == "group" {
						turnInput := mustParseProxyTurnInputForTest(t, userPrompt)
						if len(turnInput.ConversationMessages.Messages) != 1 || turnInput.ConversationMessages.Messages[0].MessageID != item.Message.ID {
							t.Fatalf("group prompt lost episode context: %#v", turnInput.ConversationMessages.Messages)
						}
					}

					commit := TurnCommit{Revision: item.CurrentRevision()}
					switch outcome {
					case "reply":
						commit.Outcome = TurnOutcomeComplete
						commit.Actions = []ActionRequest{{Ref: "answer", Type: ActionTypeReply, Content: "收到"}}
					case "act":
						commit.Outcome = TurnOutcomeComplete
						commit.Actions = []ActionRequest{{Ref: "ack", Type: ActionTypeReact, AnchorMessageID: item.Message.ID, Emoji: "赞"}}
					case "ignore":
						commit.Outcome = TurnOutcomeIgnore
						commit.Reason = "无需处理"
					}
					result, err := engine.CommitTurn(context.Background(), itemID, commit, ActionPlanAuthorization{})
					if err != nil {
						t.Fatalf("CommitTurn() error = %v", err)
					}

					snapshot := engine.store.ItemSnapshot(itemID)
					expectedResult := "sent"
					expectedStatus := StatusSent
					expectedDWS := 1
					if outcome == "ignore" {
						expectedResult = "ignored"
						expectedStatus = StatusIgnored
						expectedDWS = 0
					} else if policy == dingconfig.SendPolicyApproval {
						expectedResult = "draft_created"
						expectedStatus = StatusDraft
						expectedDWS = 0
					}
					if result.Status != expectedResult || snapshot.Status != expectedStatus {
						t.Fatalf("result/status = %q/%q, want %q/%q; item=%#v", result.Status, snapshot.Status, expectedResult, expectedStatus, snapshot)
					}
					data, readErr := os.ReadFile(callsPath)
					if readErr != nil && !os.IsNotExist(readErr) {
						t.Fatal(readErr)
					}
					dwsWrites := strings.Count(string(data), "chat message send") + strings.Count(string(data), "chat message add-emoji")
					if dwsWrites != expectedDWS {
						t.Fatalf("DWS writes = %d, want %d:\n%s", dwsWrites, expectedDWS, data)
					}

					if outcome == "ignore" {
						if snapshot.ActionPlan != nil || snapshot.Decision == nil || snapshot.Decision.Action != "ignore" {
							t.Fatalf("ignore created action state: %#v", snapshot)
						}
						return
					}
					if snapshot.ActionPlan == nil || len(snapshot.ActionPlan.Actions) != 1 {
						t.Fatalf("missing committed action: %#v", snapshot.ActionPlan)
					}
					action := snapshot.ActionPlan.Actions[0]
					if len(snapshot.ActionAttempts) != 1 {
						t.Fatalf("action attempts = %#v, want one", snapshot.ActionAttempts)
					}
					expectedDelivery := ActionDeliverySent
					if policy == dingconfig.SendPolicyApproval {
						expectedDelivery = ActionDeliveryPending
					}
					if snapshot.ActionAttempts[0].Status != expectedDelivery {
						t.Fatalf("delivery status = %q, want %q", snapshot.ActionAttempts[0].Status, expectedDelivery)
					}
					if outcome == "reply" && policy == dingconfig.SendPolicyApproval && snapshot.ReplyDraft != "收到" {
						t.Fatalf("approval reply draft = %q, want 收到", snapshot.ReplyDraft)
					}
					actionWire, err := json.Marshal(action.ActionRequest)
					if err != nil {
						t.Fatal(err)
					}
					var fields map[string]any
					if err := json.Unmarshal(actionWire, &fields); err != nil {
						t.Fatal(err)
					}
					if _, leaked := fields["message_id"]; leaked || strings.Contains(strings.ToLower(string(actionWire)), "response_plan") {
						t.Fatalf("action leaked retired wire fields: %s", actionWire)
					}
					if outcome == "reply" && action.AnchorMessageID != "" {
						t.Fatalf("ordinary reply acquired message anchor %q", action.AnchorMessageID)
					}
					if outcome == "act" && action.AnchorMessageID != item.Message.ID {
						t.Fatalf("explicit message action anchor = %q, want %q", action.AnchorMessageID, item.Message.ID)
					}
				})
			}
		}
	}

	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	item := engine.store.ItemSnapshot(itemID)
	worker := engine.workerFor(sub)
	worker.setActiveProxy(itemID, item.CurrentRevision(), len(item.AllMessages()), 0, 0)
	defer worker.clearActiveProxy(itemID)
	installTestProxyTurnCapability(t, engine, sub.ID, itemID)
	engine.updateItem(itemID, func(item *InboxItem) { item.ControlOnly = true })
	if _, err := engine.ResolveProxyTurnContext(sub.ID); err == nil || !strings.Contains(err.Error(), "turn_context_forbidden") {
		t.Fatalf("control-only resolver error = %v", err)
	}
	if _, err := engine.ResolveProxyTurnContext(sub.ID); err == nil || !strings.Contains(err.Error(), "turn_context_forbidden") {
		t.Fatalf("unlinked control-only Mission resolver error = %v", err)
	}

	outsideEngine, _, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	if _, err := outsideEngine.ResolveProxyTurnContext(""); err == nil || !strings.Contains(err.Error(), "turn_context_unavailable") {
		t.Fatalf("execution/outside-proxy resolver error = %v", err)
	}
}

func TestActiveUnifiedTurnPersistsOrdinaryRepliesAnchorlessAcrossMatrix(t *testing.T) {
	for _, sourceType := range []string{"user", "group"} {
		for _, policy := range []string{dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
			for _, operation := range []string{"reply", "act"} {
				sourceType, policy, operation := sourceType, policy, operation
				t.Run(sourceType+"_"+policy+"_"+operation, func(t *testing.T) {
					engine, _, itemID, turnCtx, revision, _ := prepareActiveUnifiedTurnTest(t, sourceType, policy)

					wantStatus := "sent"
					if policy == dingconfig.SendPolicyApproval {
						wantStatus = "draft_created"
					}
					switch operation {
					case "reply":
						status, err := engine.InternalTurnReplyAtRevision(turnCtx, itemID, "普通回复", false, false, nil, false, "", false, revision, "")
						if err != nil || status != wantStatus {
							t.Fatalf("InternalTurnReplyAtRevision() = %q, %v; want %q", status, err, wantStatus)
						}
					case "act":
						result, err := engine.SubmitActionPlan(turnCtx, itemID, ActionPlanRequest{
							Revision: revision,
							Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "普通回复"}},
						}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
						if err != nil || result.Status != wantStatus {
							t.Fatalf("SubmitActionPlan() = %#v, %v; want %q", result, err, wantStatus)
						}
					}

					item := engine.store.ItemSnapshot(itemID)
					if item == nil || item.ActionPlan == nil || len(item.ActionPlan.Actions) != 1 {
						t.Fatalf("persisted action plan = %#v", item)
					}
					action := item.ActionPlan.Actions[0]
					if action.Type != ActionTypeReply || action.AnchorMessageID != "" || action.Quote || len(action.MentionSenderMessageIDs) != 0 {
						t.Fatalf("ordinary unified reply was materialized as message-addressed: %#v", action)
					}
				})
			}
		}
	}
}

func TestActiveUnifiedTurnContinuationPolicySwitchKeepsPlansAnchorless(t *testing.T) {
	engine, _, itemID, turnCtx, revision, callsPath := prepareActiveUnifiedTurnTest(t, "user", dingconfig.SendPolicyAuto)

	status, err := engine.InternalTurnReplyAtRevision(turnCtx, itemID, "我先确认一下", false, false, nil, false, "", true, revision, "")
	if err != nil || status != "sent" {
		t.Fatalf("continuation reply = %q, %v", status, err)
	}
	continued := engine.store.ItemSnapshot(itemID)
	if continued == nil || continued.ActionPlan == nil || !continued.ActionPlan.ContinueTurn ||
		len(continued.ActionPlan.Actions) != 1 || continued.ActionPlan.Actions[0].AnchorMessageID != "" {
		t.Fatalf("continued plan was not persisted anchorless: %#v", continued)
	}

	if err := engine.withConfigMutation(func() error {
		engine.cfg.Subscriptions[0].SendPolicy = dingconfig.SendPolicyApproval
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	status, err = engine.InternalTurnReplyAtRevision(turnCtx, itemID, "最终结论", false, false, nil, false, "", false, revision, "")
	if err != nil || status != "draft_created" {
		t.Fatalf("final reply after policy switch = %q, %v", status, err)
	}
	final := engine.store.ItemSnapshot(itemID)
	if final == nil || final.Status != StatusDraft || final.ActionPlan == nil || final.ActionPlan.ContinueTurn ||
		len(final.ActionPlan.Actions) != 1 || final.ActionPlan.Actions[0].AnchorMessageID != "" ||
		len(final.ActionPlanHistory) != 1 || final.ActionPlanHistory[0].Plan == nil ||
		len(final.ActionPlanHistory[0].Plan.Actions) != 1 || final.ActionPlanHistory[0].Plan.Actions[0].AnchorMessageID != "" {
		t.Fatalf("policy-switched final/history plans were not anchorless: %#v", final)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("policy switch send count = %d, want only the continuation", got)
	}
}

func TestActiveUnifiedTurnExplicitQuoteKeepsMessageAnchor(t *testing.T) {
	engine, _, itemID, turnCtx, revision, _ := prepareActiveUnifiedTurnTest(t, "group", dingconfig.SendPolicyAuto)
	item := engine.store.ItemSnapshot(itemID)

	status, err := engine.InternalTurnReplyAtRevision(turnCtx, itemID, "引用回复", false, false, nil, true, item.Message.ID, false, revision, "")
	if err != nil || status != "sent" {
		t.Fatalf("quoted reply = %q, %v", status, err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got == nil || got.ActionPlan == nil || len(got.ActionPlan.Actions) != 1 {
		t.Fatalf("quoted action plan = %#v", got)
	}
	action := got.ActionPlan.Actions[0]
	if !action.Quote || action.AnchorMessageID != item.Message.ID {
		t.Fatalf("explicit quote lost its message anchor: %#v", action)
	}
}

func prepareActiveUnifiedTurnTest(t *testing.T, sourceType, policy string) (*Engine, dingconfig.SubscriptionConfig, string, context.Context, int64, string) {
	t.Helper()
	engine, sub, itemID := newInternalTestEngine(t, policy)
	if sourceType == "group" {
		sub.Source = dingconfig.SourceConfig{Type: "group", Target: "stable-group"}
		engine.cfg.Subscriptions[0] = sub
		engine.updateItem(itemID, func(item *InboxItem) {
			item.Source = sub.Source
			item.Message.ConversationID = sub.Source.Target
			item.Message.OpenMessageID = item.Message.ID
			item.Message.SenderOpenID = "open-sender"
			item.Messages = []platformapi.Message{item.Message}
		})
	}
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin":           fakeDWSBinRecordingCalls(t, callsPath),
		"discover_profiles": false,
	})

	item := engine.store.ItemSnapshot(itemID)
	worker := engine.workerFor(sub)
	worker.setActiveProxy(itemID, item.CurrentRevision(), len(item.AllMessages()), len(item.Instructions), len(item.ExecResults))
	t.Cleanup(func() { worker.clearActiveProxy(itemID) })
	installTestProxyTurnCapability(t, engine, sub.ID, itemID)
	turn, err := engine.ResolveProxyTurnContext(sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withProxyTurnCapability(withStaleToolResultAudit(context.Background()), turn.Capability)
	return engine, sub, itemID, ctx, turn.Revision, callsPath
}

func TestGroupTurnAnchorlessMultiReplyUsesStableSubscriptionTarget(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	engine.updateItem(itemID, func(item *InboxItem) {
		for index := range item.Messages {
			item.Messages[index].ConversationID = "recent-message-route"
		}
		item.Message.ConversationID = "recent-message-route"
	})

	result, err := engine.CommitTurn(context.Background(), itemID, TurnCommit{
		Revision: engine.store.ItemSnapshot(itemID).CurrentRevision(),
		Outcome:  TurnOutcomeComplete,
		Actions: []ActionRequest{
			{Ref: "first", Type: ActionTypeReply, MentionSenderMessageIDs: []string{"m-a"}, Content: "先回答 A"},
			{Ref: "second", Type: ActionTypeReply, MentionSenderMessageIDs: []string{"m-b"}, Content: "再回答 B"},
		},
	}, ActionPlanAuthorization{})
	if err != nil || result.Status != "sent" {
		t.Fatalf("CommitTurn() = %#v, %v", result, err)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message send"); got != 2 {
		t.Fatalf("send count = %d, want 2:\n%s", got, data)
	}
	if strings.Count(string(data), "--group "+sub.Source.Target) != 2 || strings.Contains(string(data), "--group recent-message-route") {
		t.Fatalf("group reply escaped the stable subscription target:\n%s", data)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.ActionPlan == nil || len(item.ActionPlan.Actions) != 2 {
		t.Fatalf("turn did not persist the action plan: %#v", item)
	}
}

func TestGroupTurnApprovalWritesOnlyAfterOneApproval(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})

	result, err := engine.CommitTurn(context.Background(), itemID, TurnCommit{
		Revision: engine.store.ItemSnapshot(itemID).CurrentRevision(),
		Outcome:  TurnOutcomeComplete,
		Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "待审批群回复"}},
	}, ActionPlanAuthorization{})
	if err != nil || result.Status != "draft_created" {
		t.Fatalf("approval CommitTurn() = %#v, %v", result, err)
	}
	if got := sentMessageCount(t, callsPath); got != 0 {
		t.Fatalf("approval draft wrote DWS %d times", got)
	}
	if err := engine.Approve(context.Background(), itemID); err != nil {
		t.Fatal(err)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("approved send count = %d, want 1", got)
	}
	if err := engine.Approve(context.Background(), itemID); err == nil {
		t.Fatal("second approval unexpectedly succeeded")
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("second approval resent reply: %d", got)
	}
}

func TestGroupTurnContinuationPolicyAndIgnoreClosure(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		policy := policy
		t.Run(policy, func(t *testing.T) {
			engine, sub, itemID := newActionPlanEngineFixture(t, policy)
			callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
			status, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "正在确认", false, false, nil, false, "", true, 1, "")
			if err != nil || status != "sent" {
				t.Fatalf("continuation = %q, %v", status, err)
			}
			if item := engine.store.ItemSnapshot(itemID); item.Status != StatusProcessing || !continuedReplyPlan(item) {
				t.Fatalf("continued group item = %#v", item)
			}
			if err := engine.InternalTurnIgnoreContext(context.Background(), itemID, "无需再补充", 1); err != nil {
				t.Fatal(err)
			}
			item := engine.store.ItemSnapshot(itemID)
			if item.Status != StatusSent || item.SentAt == nil || item.Decision == nil || item.Decision.Action != "ignore" {
				t.Fatalf("continued ignore closure = %#v", item)
			}
			if got := sentMessageCount(t, callsPath); got != 1 {
				t.Fatalf("continuation closure send count = %d", got)
			}
		})
	}

	engine, _, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	if _, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "进度", false, false, nil, false, "", true, 1, ""); err == nil {
		t.Fatal("approval continuation unexpectedly succeeded")
	}
	engine, _, itemID = newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	if _, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "进度", true, false, nil, false, "", true, 1, ""); err == nil {
		t.Fatal("draft continuation unexpectedly succeeded")
	}
	engine.updateItem(itemID, func(item *InboxItem) { item.ControlOnly = true })
	if _, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "进度", false, false, nil, false, "", true, 1, ""); err == nil {
		t.Fatal("control-only continuation unexpectedly succeeded")
	}
}

func TestExplicitItemDebugContinuationRemainsCompatible(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})

	status, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "显式调试进度", false, false, nil, false, "", true, 0, "")
	if err != nil || status != "sent" {
		t.Fatalf("explicit debug continuation = %q, %v", status, err)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("explicit debug continuation send count = %d", got)
	}
}

func TestGroupContinuationSurvivesDaemonStartupRecovery(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	if status, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "我先核对一下", false, false, nil, false, "", true, 1, ""); err != nil || status != "sent" {
		t.Fatalf("continuation = %q, %v", status, err)
	}
	if err := engine.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(engine.cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted := NewEngine(engine.cfg, reopened)
	restarted.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})

	if recovered := restarted.RecoverStaleRounds(context.Background()); recovered != 1 {
		t.Fatalf("RecoverStaleRounds() = %d, want 1", recovered)
	}
	item := reopened.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || !continuedReplyPlan(item) || len(item.ActionAttempts) != 1 || item.ActionAttempts[0].SentAt == nil {
		t.Fatalf("recovered group continuation = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("startup recovery replayed continuation: send count = %d", got)
	}
}

func TestTurnActionMessageReferencesAreStrict(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	item := engine.store.ItemSnapshot(itemID)
	tests := []struct {
		name   string
		action ActionRequest
		path   string
	}{
		{name: "quote", action: ActionRequest{Ref: "a", Type: ActionTypeReply, AnchorMessageID: "missing", Quote: true, Content: "引用"}, path: "actions[0].anchor_message_id"},
		{name: "reaction", action: ActionRequest{Ref: "a", Type: ActionTypeReact, AnchorMessageID: "missing", Emoji: "赞"}, path: "actions[0].anchor_message_id"},
		{name: "mention", action: ActionRequest{Ref: "a", Type: ActionTypeReply, MentionSenderMessageIDs: []string{"missing"}, Content: "@人"}, path: "actions[0].mention_sender_message_ids[0]"},
		{name: "message_sender_todo", action: ActionRequest{Ref: "a", Type: ActionTypeTodoCreate, Title: "跟进", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeMessageSender, MessageID: "missing"}}, path: "actions[0].assignee.message_id"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{tc.action}})
			if err != nil {
				t.Fatal(err)
			}
			validation := ValidateActionPlan(sub, item, plan)
			if validation == nil || !containsActionProblem(validation.Problems, tc.path, "unknown_message_id") {
				t.Fatalf("validation = %#v", validation)
			}
		})
	}

	missingTarget := sub
	missingTarget.Source.Target = ""
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "不能回退"}}})
	if err != nil {
		t.Fatal(err)
	}
	if validation := ValidateActionPlan(missingTarget, item, plan); validation == nil || !containsActionProblem(validation.Problems, "plan", "group_target_unavailable") {
		t.Fatalf("missing stable group target validation = %#v", validation)
	}
}

func TestStaleTurnInterruptsAndReentersOnce(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})

	agentType := fmt.Sprintf("stub-turn-context-%d", time.Now().UnixNano())
	stub := &stubAgent{}
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return stub, nil })
	engine.cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
	sub.ProxyAgent = "subscription_proxy"
	engine.cfg.Subscriptions[0] = sub
	staleErrors := make(chan error, 1)
	finalResults := make(chan error, 1)
	stub.behaviors = []stubBehavior{
		{respond: func(string) string {
			turn, err := engine.ResolveProxyTurnContext(sub.ID)
			if err != nil {
				staleErrors <- err
				return "first failed"
			}
			w := engine.workerFor(sub)
			w.mu.Lock()
			w.pendingMsgs = append(w.pendingMsgs, platformapi.Message{
				ID: "m-new", OpenMessageID: "m-new", ConversationID: sub.Source.Target,
				Sender: "B", SenderOpenID: "open-b", Content: "补充：按新条件处理",
			})
			w.pendingTriggerIDs = append(w.pendingTriggerIDs, "m-new")
			w.hasTrigger = true
			w.mu.Unlock()
			_, err = engine.InternalTurnReplyAtRevision(context.Background(), turn.ItemID, "旧结论", false, false, nil, false, "", false, turn.Revision, "")
			staleErrors <- err
			return "stale"
		}},
		{respond: func(string) string {
			turn, err := engine.ResolveProxyTurnContext(sub.ID)
			if err == nil {
				_, err = engine.InternalTurnReplyAtRevision(context.Background(), turn.ItemID, "按补充后的最终结论", false, false, nil, false, "", false, turn.Revision, "")
			}
			finalResults <- err
			return "done"
		}},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := engine.ProcessRound(ctx, sub, itemID); err != nil {
		t.Fatal(err)
	}
	if err := <-staleErrors; err == nil || !strings.Contains(err.Error(), "stale_revision") {
		t.Fatalf("stale commit error = %v", err)
	}
	if err := <-finalResults; err != nil {
		t.Fatalf("re-entered commit error = %v", err)
	}
	if got := stub.promptCount(); got != 2 {
		t.Fatalf("Proxy prompt count = %d, want stale turn + one re-entry", got)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("DWS send count = %d, want only latest reply", got)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.ActionPlan == nil || item.ActionPlan.Actions[0].Content != "按补充后的最终结论" || len(item.AllMessages()) != 3 {
		t.Fatalf("final stale/re-entry item = %#v", item)
	}
	for _, event := range item.Events {
		visible := strings.ToLower(event.ToolInput + event.ToolResult + event.Content + event.Error)
		for _, forbidden := range []string{strings.ToLower(itemID), "current_messages", "current_revision", "item_id"} {
			if strings.Contains(visible, forbidden) {
				t.Fatalf("model-visible event leaked %q: %s", forbidden, visible)
			}
		}
	}
}

func TestImplicitReactionRevisionCASInterruptsAndReentersWithoutDWS(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(*Engine, implicitProxyTurnContextForTest) error
	}{
		{name: "react", call: func(engine *Engine, turn implicitProxyTurnContextForTest) error {
			_, err := engine.InternalReactAtMessageRevision(context.Background(), turn.ItemID, "m-a", "赞", false, turn.Revision)
			return err
		}},
		{name: "unreact", call: func(engine *Engine, turn implicitProxyTurnContextForTest) error {
			_, err := engine.InternalReactAtMessageRevision(context.Background(), turn.ItemID, "m-a", "赞", true, turn.Revision)
			return err
		}},
		{name: "react_text", call: func(engine *Engine, turn implicitProxyTurnContextForTest) error {
			_, err := engine.InternalReactTextAtMessageRevision(context.Background(), turn.ItemID, "m-a", "收到👌", turn.Revision)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
			callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
			agentType := fmt.Sprintf("stub-reaction-cas-%s-%d", tc.name, time.Now().UnixNano())
			stub := &stubAgent{}
			registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return stub, nil })
			engine.cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
			sub.ProxyAgent = "subscription_proxy"
			engine.cfg.Subscriptions[0] = sub
			staleResult := make(chan error, 1)
			finalResult := make(chan error, 1)
			stub.behaviors = []stubBehavior{
				{respond: func(string) string {
					resolved, err := engine.ResolveProxyTurnContext(sub.ID)
					if err != nil {
						staleResult <- err
						return "resolve failed"
					}
					w := engine.workerFor(sub)
					w.mu.Lock()
					w.pendingMsgs = append(w.pendingMsgs, platformapi.Message{
						ID: "m-reaction-new", OpenMessageID: "m-reaction-new", ConversationID: sub.Source.Target,
						Sender: "C", SenderOpenID: "open-c", Content: "新的补充",
					})
					w.pendingTriggerIDs = append(w.pendingTriggerIDs, "m-reaction-new")
					w.hasTrigger = true
					w.mu.Unlock()
					staleResult <- tc.call(engine, implicitProxyTurnContextForTest{ItemID: resolved.ItemID, Revision: resolved.Revision})
					return "stale"
				}},
				{respond: func(string) string {
					resolved, err := engine.ResolveProxyTurnContext(sub.ID)
					if err == nil {
						err = engine.InternalTurnIgnoreContext(context.Background(), resolved.ItemID, "按最新补充无需动作", resolved.Revision)
					}
					finalResult <- err
					return "ignored"
				}},
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := engine.ProcessRound(ctx, sub, itemID); err != nil {
				t.Fatal(err)
			}
			if err := <-staleResult; err == nil || !strings.Contains(err.Error(), "stale_revision") {
				t.Fatalf("stale reaction error = %v", err)
			}
			if err := <-finalResult; err != nil {
				t.Fatalf("reaction re-entry final error = %v", err)
			}
			if stub.promptCount() != 2 {
				t.Fatalf("reaction prompts = %d, want stale + one re-entry", stub.promptCount())
			}
			got := engine.store.ItemSnapshot(itemID)
			if got.Status != StatusIgnored || got.CurrentRevision() != 2 || got.ActionPlan != nil || len(got.ActionAttempts) != 0 {
				t.Fatalf("stale reaction left decision side effects: %#v", got)
			}
			if _, err := os.Stat(callsPath); !os.IsNotExist(err) {
				t.Fatalf("stale reaction reached DWS, stat error = %v", err)
			}
		})
	}
}

type implicitProxyTurnContextForTest struct {
	ItemID   string
	Revision int64
}
