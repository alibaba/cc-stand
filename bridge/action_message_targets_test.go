package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

const historicalReactionInstruction = "请先使用 history 查询当前群的历史消息，找到测试成员甲说的‘谢谢，材料收到了’，只给那条消息贴一次‘比心’表情。使用 react，不发文字回复。"

func historicalActionMessages(conversationID string) []platformapi.Message {
	// history now has an explicit recent window; keep shared L1/L2 messages inside it.
	stamp := time.Now().Add(-time.Hour).UnixMilli()
	return []platformapi.Message{
		{ID: "history-thanks", OpenMessageID: "remote-thanks", ConversationID: conversationID,
			Sender: "测试成员甲", SenderOpenID: "open-history-a", SenderUserID: "user-history-a",
			Content: "谢谢，材料收到了", CreateTimeUnixMilli: stamp},
		{ID: "history-followup", OpenMessageID: "remote-followup", ConversationID: conversationID,
			Sender: "测试成员乙", SenderOpenID: "open-history-b", SenderUserID: "user-history-b",
			Content: "明天提醒我确认材料", CreateTimeUnixMilli: stamp + 1},
	}
}

func newHistoricalActionFixture(t *testing.T, policy string) (*Engine, dingconfig.SubscriptionConfig, string, string) {
	t.Helper()
	engine, sub, itemID := newActionPlanEngineFixture(t, policy)
	sub.AllowExtendedSend = true
	engine.cfg.Subscriptions[0] = sub
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Message = platformapi.Message{}
		item.Messages = nil
		item.ConsoleOrigin = true
		item.Instructions = []UserInstruction{{At: time.Now(), Content: historicalReactionInstruction}}
	})
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, historicalActionMessages(sub.Source.Target)); err != nil {
		t.Fatal(err)
	}
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	return engine, sub, itemID, callsPath
}

func TestHistoricalMessageActionsFromConsole(t *testing.T) {
	for _, operation := range []string{"react", "react-text", "unreact", "quote-mention", "todo"} {
		t.Run(operation, func(t *testing.T) {
			engine, sub, itemID, callsPath := newHistoricalActionFixture(t, dingconfig.SendPolicyAuto)
			var err error
			var want string
			switch operation {
			case "react", "unreact":
				_, err = engine.InternalReactAtMessage(context.Background(), itemID, "history-thanks", "比心", operation == "unreact")
				want = "--msg-id remote-thanks"
			case "react-text":
				engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeTextEmotionDWS(t, callsPath)})
				_, err = engine.InternalReactTextAtMessage(context.Background(), itemID, "history-thanks", "收到啦👌")
				want = "--msg-id remote-thanks"
			case "quote-mention":
				var result ActionPlanResult
				result, err = engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
					Ref: "quote", Type: ActionTypeReply, AnchorMessageID: "history-thanks", Quote: true,
					MentionSenderMessageIDs: []string{"history-followup"}, Content: "帮忙确认这份材料",
				}}}, ActionPlanAuthorization{})
				if err == nil && result.Status != "sent" {
					t.Fatalf("SubmitActionPlan = %#v", result)
				}
				want = "--at-open-dingtalk-ids open-history-b"
			case "todo":
				var result ActionPlanResult
				result, err = engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
					Ref: "todo", Type: ActionTypeTodoCreate, Title: "确认材料", Background: "对方明确要求提醒确认材料",
					Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeMessageSender, MessageID: "history-followup"},
				}}}, ActionPlanAuthorization{})
				if err == nil && result.Status != "sent" {
					t.Fatalf("SubmitActionPlan = %#v", result)
				}
				want = "user-history-b"
			}
			if err != nil {
				t.Fatal(err)
			}
			calls, err := os.ReadFile(callsPath)
			if err != nil || !strings.Contains(string(calls), want) {
				t.Fatalf("delivery did not target historical message: %v\n%s", err, calls)
			}
			if item := engine.store.ItemSnapshot(itemID); len(item.AllMessages()) != 0 {
				t.Fatal("action target was added to round inputs")
			}
			if engine.store.MessageInInbox(sub.ID, "history-thanks") || engine.store.MessageInInbox(sub.ID, "history-followup") {
				t.Fatal("action target was marked as a consumed trigger")
			}
		})
	}
}

func TestHistoricalMessageReplyCommand(t *testing.T) {
	engine, _, itemID, callsPath := newHistoricalActionFixture(t, dingconfig.SendPolicyAuto)
	status, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "引用已收到的材料", false, true, nil, true, "history-thanks", false, 1, "")
	if err != nil || status != "sent" {
		t.Fatalf("reply = %s, %v", status, err)
	}
	calls, _ := os.ReadFile(callsPath)
	if !strings.Contains(string(calls), "remote-thanks") || !strings.Contains(string(calls), "open-history-a") {
		t.Fatalf("wrong quote or mention target: %s", calls)
	}
}

func TestHistoricalMessageTargetsStayWithinSubscription(t *testing.T) {
	engine, _, itemID, callsPath := newHistoricalActionFixture(t, dingconfig.SendPolicyAuto)
	if _, err := engine.store.AppendMessagesPersisted("other-subscription", []platformapi.Message{{ID: "foreign-message", OpenMessageID: "foreign-remote", ConversationID: "foreign-conversation"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"foreign-message", "invented-message"} {
		result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{
			{Ref: "valid", Type: ActionTypeReact, AnchorMessageID: "history-thanks", Emoji: "比心"},
			{Ref: "invalid", Type: ActionTypeReact, AnchorMessageID: id, Emoji: "赞"},
		}}, ActionPlanAuthorization{})
		if err != nil || result.Status != "plan_rejected" || !containsActionProblem(result.Errors, "actions[1].anchor_message_id", "unknown_message_id") {
			t.Fatalf("unverified target accepted: %#v, %v", result, err)
		}
	}
	if item := engine.store.ItemSnapshot(itemID); item.ActionPlan != nil || len(item.ActionAttempts) != 0 {
		t.Fatal("invalid group persisted actions")
	}
	if calls, _ := os.ReadFile(callsPath); strings.Contains(string(calls), "chat message") {
		t.Fatalf("invalid group produced side effects: %s", calls)
	}
}

func TestHistoryExposesStableMessageTargets(t *testing.T) {
	engine, sub, _, _ := newHistoricalActionFixture(t, dingconfig.SendPolicyApproval)
	history := engine.FormatHistory(sub.ID, 0, 0, 20)
	if !strings.Contains(history, "[message_id=history-thanks]") || !strings.Contains(history, "[message_id=history-followup]") {
		t.Fatalf("history lacks action targets: %s", history)
	}
	if strings.Contains(history, "remote-thanks") || strings.Contains(history, "open-history-a") {
		t.Fatalf("history exposed platform routing identities: %s", history)
	}
}

func TestHistoricalMessageTargetsSurviveApprovalRestart(t *testing.T) {
	engine, sub, itemID, callsPath := newHistoricalActionFixture(t, dingconfig.SendPolicyApproval)
	request := ActionPlanRequest{Revision: 1, Actions: []ActionRequest{
		{Ref: "reaction", Type: ActionTypeReact, AnchorMessageID: "history-thanks", Emoji: "比心"},
		{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: "history-thanks", Quote: true,
			MentionSenderMessageIDs: []string{"history-followup"}, Content: "请确认材料"},
	}}
	result, err := engine.SubmitActionPlan(context.Background(), itemID, request, ActionPlanAuthorization{})
	if err != nil || result.Status != "draft_created" {
		t.Fatalf("draft = %#v, %v", result, err)
	}
	plan := engine.store.ItemSnapshot(itemID).ActionPlan
	if len(plan.MessageTargets) != 2 || plan.MessageTargets[0].Content != "" || plan.MessageTargets[0].Raw != nil {
		t.Fatalf("unexpected persisted targets: %#v", plan.MessageTargets)
	}
	if calls, _ := os.ReadFile(callsPath); strings.Contains(string(calls), "chat message") {
		t.Fatalf("approval draft sent early: %s", calls)
	}
	// Replace history with the same local IDs and different routing data. The
	// committed plan must keep its original target across restart and edit.
	changed := historicalActionMessages("changed-conversation")
	for i := range changed {
		changed[i].OpenMessageID = "changed-remote"
		changed[i].SenderOpenID = "changed-sender"
	}
	if err := engine.store.UpdateMessages(sub.ID, changed); err != nil {
		t.Fatal(err)
	}
	adapter := engine.platforms[sub.Platform]
	if err := engine.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(engine.cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted := NewEngine(engine.cfg, reopened)
	restarted.platforms[sub.Platform] = adapter
	if _, err := restarted.ReplacePendingActionPlanReply(context.Background(), itemID, plan.PlanID, "action-2", "请确认这份材料"); err != nil {
		t.Fatal(err)
	}
	// Remove history entirely: approval must use the saved reference alone.
	if _, err := reopened.db.db.Exec("DELETE FROM messages"); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Approve(context.Background(), itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.SubmitActionPlan(context.Background(), itemID, request, ActionPlanAuthorization{}); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(callsPath)
	if strings.Count(string(calls), "chat message add-emoji") != 1 || strings.Count(string(calls), "chat message reply") != 1 ||
		!strings.Contains(string(calls), "remote-thanks") || !strings.Contains(string(calls), "open-history-b") || strings.Contains(string(calls), "changed-") {
		t.Fatalf("retargeted or duplicated delivery: %s", calls)
	}
}

func TestHistoricalMessageReactionThenReply(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		t.Run(policy, func(t *testing.T) {
			engine, sub, itemID, callsPath := newHistoricalActionFixture(t, policy)
			if _, err := engine.InternalReactAtMessage(context.Background(), itemID, "history-thanks", "比心", false); err != nil {
				t.Fatal(err)
			}
			// Repeating the same command is not another reaction.
			if _, err := engine.InternalReactAtMessage(context.Background(), itemID, "history-thanks", "比心", false); err != nil {
				t.Fatal(err)
			}
			// Keep only the second message in history. The reaction reference is
			// already committed; a new quoted reply resolves its own target.
			engine.store.mu.Lock()
			_, err := engine.store.db.db.Exec("DELETE FROM messages WHERE message_id=?", historicalActionMessages(sub.Source.Target)[0].ID)
			engine.store.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "会提醒你确认", false, true, nil, true, "history-followup", false, 0, ""); err != nil {
				t.Fatal(err)
			}
			if policy == dingconfig.SendPolicyApproval {
				if err := engine.Approve(context.Background(), itemID); err != nil {
					t.Fatal(err)
				}
			}
			calls, _ := os.ReadFile(callsPath)
			if strings.Count(string(calls), "chat message add-emoji") != 1 || strings.Count(string(calls), "chat message reply") != 1 ||
				!strings.Contains(string(calls), "remote-followup") || !strings.Contains(string(calls), "open-history-b") {
				t.Fatalf("incorrect legacy replacement delivery: %s", calls)
			}
		})
	}
}

func TestHistoricalMessageManualReactionSurvivesOldRoundCleanup(t *testing.T) {
	engine, sub, itemID, callsPath := newHistoricalActionFixture(t, dingconfig.SendPolicyAuto)
	message := historicalActionMessages(sub.Source.Target)[0]
	old := newRoundItem(sub, []platformapi.Message{message}, nil)
	old.Status = StatusDraft
	old.TriggerReactions = []TriggerReaction{{MessageID: message.ID, OpenMessageID: message.OpenMessageID, ConversationID: message.ConversationID, Emoji: "比心"}}
	if err := engine.store.UpsertItem(old); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.InternalReactAtMessage(context.Background(), itemID, message.ID, "比心", false); err != nil {
		t.Fatal(err)
	}
	engine.cleanupTriggerReactions(context.Background(), sub, old.ID)
	calls, _ := os.ReadFile(callsPath)
	if strings.Contains(string(calls), "remove-emoji") {
		t.Fatalf("old round removed the requested reaction: %s", calls)
	}
	if !engine.store.ItemSnapshot(old.ID).TriggerReactions[0].ManualOverride {
		t.Fatal("old trigger ownership was not released")
	}
}

func TestHistoricalMessageCleanupWaitsForManualReaction(t *testing.T) {
	engine, sub, _, callsPath := newHistoricalActionFixture(t, dingconfig.SendPolicyAuto)
	message := historicalActionMessages(sub.Source.Target)[0]
	message.Platform, message.Profile = sub.Platform, "synthetic-secondary-account"
	old := newRoundItem(sub, []platformapi.Message{message}, nil)
	old.TriggerReactions = []TriggerReaction{{MessageID: message.ID, OpenMessageID: message.OpenMessageID, ConversationID: message.ConversationID, Emoji: "比心"}}
	if err := engine.store.UpsertItem(old); err != nil {
		t.Fatal(err)
	}
	release, ok := engine.acquireTriggerReaction(context.Background(), message)
	if !ok {
		t.Fatal("manual reaction lock unavailable")
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	engine.cleanupTriggerReactions(ctx, sub, old.ID)
	if ctx.Err() == nil {
		t.Fatal("cleanup did not wait for the same account/message lock")
	}
	if calls, _ := os.ReadFile(callsPath); strings.Contains(string(calls), "remove-emoji") {
		t.Fatalf("cleanup raced the manual reaction: %s", calls)
	}
}

func TestHistoricalMessageImplicitReactionAuthorization(t *testing.T) {
	for _, command := range []string{"react", "unreact", "react-text"} {
		t.Run(command, func(t *testing.T) {
			engine, sub, itemID, callsPath := newHistoricalActionFixture(t, dingconfig.SendPolicyAuto)
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeTextEmotionDWS(t, callsPath)})
			worker := engine.workerFor(sub)
			worker.setActiveProxy(itemID, 1, 0, 1, 0)
			defer worker.clearActiveProxy(itemID)
			installTestProxyTurnCapability(t, engine, sub.ID, itemID)
			turn, err := engine.ResolveProxyTurnContext(sub.ID)
			if err != nil {
				t.Fatal(err)
			}
			server := &Server{engine: engine, config: engine.cfg, clients: map[chan sseMessage]bool{}}
			body := map[string]any{"item_id": itemID, "message_id": "history-thanks", "revision": 1, "implicit_turn": true}
			if command == "react-text" {
				body["text"] = "收到啦👌"
			} else {
				body["emoji"] = "比心"
			}
			payload, _ := json.Marshal(body)
			for _, capability := range []string{"obsolete-capability", turn.Capability} {
				req := httptest.NewRequest(http.MethodPost, "/api/internal/"+command, strings.NewReader(string(payload)))
				req.Header.Set(ProxyTurnCapabilityHeader, capability)
				recorder := httptest.NewRecorder()
				server.Handler().ServeHTTP(recorder, req)
				if capability == turn.Capability {
					if recorder.Code != http.StatusOK {
						t.Fatalf("current invocation rejected: %d %s", recorder.Code, recorder.Body.String())
					}
				} else if recorder.Code == http.StatusOK || !strings.Contains(recorder.Body.String(), "stale_turn") || engine.store.ItemSnapshot(itemID).ActionPlan != nil {
					t.Fatalf("stale invocation was not rejected before commit: %d %s", recorder.Code, recorder.Body.String())
				}
			}
		})
	}
}
