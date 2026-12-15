package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// newInternalTestEngine 创建一个用于 Internal API 测试的 engine，
// 带一个预置的 inbox item。返回 engine、subscription 和 item ID。
func newInternalTestEngine(t *testing.T, sendPolicy string) (*Engine, dingconfig.SubscriptionConfig, string) {
	t.Helper()
	var engine *Engine
	agentType := fmt.Sprintf("stub-internal-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return &stubAgent{behaviors: []stubBehavior{{
			respond: func(prompt string) string {
				if itemID := extractTestItemID(prompt, engine); itemID != "" && engine != nil {
					_ = engine.InternalIgnore(itemID, "测试忽略")
				}
				return "ignored"
			},
		}}}, nil
	})

	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentType},
			"execution":          {Type: agentType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:         "sub_internal",
			Name:       "内部API测试",
			Platform:   "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			Mode:       dingconfig.ModeTranslatePrivate,
			SendPolicy: sendPolicy,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	engine = NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	t.Cleanup(func() { drainEngine(engine) })

	sub := cfg.Subscriptions[0]
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "你好")}, nil)
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	return engine, sub, item.ID
}

func TestStoreFixturesCloseAfterCleanup(t *testing.T) {
	cases := []struct {
		name string
		new  func(*testing.T) *Store
	}{
		{"store", newTestStore},
		{"internal engine", func(t *testing.T) *Store {
			engine, _, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			return engine.store
		}},
		{"round engine", func(t *testing.T) *Store {
			engine, _ := newRoundTestEngine(t, &stubAgent{})
			return engine.store
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var store *Store
			t.Run("fixture", func(t *testing.T) { store = tc.new(t) })
			if err := store.Save(); !errors.Is(err, ErrStoreClosed) {
				t.Fatalf("Save after fixture cleanup = %v, want ErrStoreClosed", err)
			}
		})
	}
}

// ── InternalReply ──

func TestInternalReplyApprovalCreatesDraft(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	status, err := engine.InternalReply(context.Background(), itemID, "这是回复", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "draft_created" {
		t.Fatalf("expected status 'draft_created', got %q", status)
	}

	item := engine.store.Item(itemID)
	if item.Status != StatusDraft {
		t.Fatalf("expected item status %q, got %q", StatusDraft, item.Status)
	}
	if item.ReplyDraft != "这是回复" {
		t.Fatalf("expected ReplyDraft %q, got %q", "这是回复", item.ReplyDraft)
	}
}

func TestInternalReplyAutoRemovesPersistedTriggerReactionAfterSend(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
		i.Message.OpenMessageID = "open-msg-trigger"
		i.Message.ConversationID = "cid-trigger"
		i.TriggerReactions = []TriggerReaction{{
			MessageID:      i.Message.ID,
			OpenMessageID:  i.Message.OpenMessageID,
			ConversationID: i.Message.ConversationID,
			Emoji:          "收到",
			AddedAt:        time.Now(),
		}}
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}

	status, err := engine.InternalReply(context.Background(), itemID, "已处理", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	sendIndex := strings.Index(string(data), "chat message send")
	removeIndex := strings.Index(string(data), "chat message remove-emoji")
	if sendIndex < 0 || removeIndex <= sendIndex {
		t.Fatalf("DWS calls =\n%s", data)
	}
	got := engine.store.ItemSnapshot(itemID).TriggerReactions
	if len(got) != 1 || got[0].RemovedAt == nil || got[0].LastError != "" || got[0].RemoveAttempts != 1 {
		t.Fatalf("trigger reactions after send = %#v", got)
	}
}

func TestApprovalDraftKeepsTriggerReactionUntilApproveSends(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = engine.cfg.Subscriptions[0].Source
		i.Message.OpenMessageID = "open-msg-trigger"
		i.Message.ConversationID = "cid-trigger"
		i.TriggerReactions = []TriggerReaction{{
			MessageID: i.Message.ID, OpenMessageID: i.Message.OpenMessageID,
			ConversationID: i.Message.ConversationID, Emoji: "收到", AddedAt: time.Now(),
		}}
	})

	status, err := engine.InternalReply(context.Background(), itemID, "待审批", false, nil)
	if err != nil || status != "draft_created" {
		t.Fatalf("InternalReply = %q, %v", status, err)
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "remove-emoji") {
		t.Fatalf("draft creation removed trigger reaction:\n%s", data)
	}
	if got := engine.store.ItemSnapshot(itemID).TriggerReactions[0]; got.RemovedAt != nil || got.RemoveAttempts != 0 {
		t.Fatalf("reaction changed before approval: %#v", got)
	}

	if err := engine.Approve(context.Background(), itemID); err != nil {
		t.Fatalf("Approve failed: %v", err)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil || !strings.Contains(string(data), "remove-emoji") {
		t.Fatalf("approved send did not remove trigger reaction: data=%q err=%v", data, err)
	}
	if got := engine.store.ItemSnapshot(itemID).TriggerReactions[0]; got.RemovedAt == nil || got.RemoveAttempts != 1 {
		t.Fatalf("reaction after approval: %#v", got)
	}
}

func TestSendFailureKeepsTriggerReaction(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncase \"$*\" in *'chat message send'*) exit 1;; esac\necho '{\"result\":{}}'\n", callsPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = engine.cfg.Subscriptions[0].Source
		i.Message.OpenMessageID = "open-msg-trigger"
		i.Message.ConversationID = "cid-trigger"
		i.TriggerReactions = []TriggerReaction{{
			MessageID: i.Message.ID, OpenMessageID: i.Message.OpenMessageID,
			ConversationID: i.Message.ConversationID, Emoji: "收到", AddedAt: time.Now(),
		}}
	})

	if _, err := engine.InternalReply(context.Background(), itemID, "发送失败", false, nil); err == nil {
		t.Fatal("InternalReply unexpectedly succeeded")
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status == StatusSent {
		t.Fatalf("failed send marked sent: %#v", item)
	}
	if got := item.TriggerReactions[0]; got.RemovedAt != nil || got.RemoveAttempts != 0 {
		t.Fatalf("failed send changed trigger reaction: %#v", got)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Contains(string(data), "remove-emoji") {
		t.Fatalf("failed send removed trigger reaction:\n%s", data)
	}
}

func TestRemoveTriggerReactionFailureKeepsReplySentAndRetryable(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncase \"$*\" in *remove-emoji*) echo remove-failed >&2; exit 1;; esac\necho '{\"result\":{}}'\n", callsPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = engine.cfg.Subscriptions[0].Source
		i.Message.OpenMessageID = "open-msg-trigger"
		i.Message.ConversationID = "cid-trigger"
		i.TriggerReactions = []TriggerReaction{{
			MessageID: i.Message.ID, OpenMessageID: i.Message.OpenMessageID,
			ConversationID: i.Message.ConversationID, Emoji: "收到", AddedAt: time.Now(),
		}}
	})

	status, err := engine.InternalReply(context.Background(), itemID, "回复已发", false, nil)
	if err != nil || status != "sent" {
		t.Fatalf("InternalReply = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent {
		t.Fatalf("item status = %q, want sent", item.Status)
	}
	got := item.TriggerReactions[0]
	if got.RemovedAt != nil || got.RemoveAttempts != 1 || !strings.Contains(got.LastError, "remove-failed") {
		t.Fatalf("retryable reaction state = %#v", got)
	}

	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.RecoverStaleRounds(context.Background())
	got = engine.store.ItemSnapshot(itemID).TriggerReactions[0]
	if got.RemovedAt == nil || got.RemoveAttempts != 2 || got.LastError != "" {
		t.Fatalf("reaction state after startup recovery = %#v", got)
	}
}

func TestExecutionResultReplyCleansOriginalTriggerReaction(t *testing.T) {
	engine, sub, sourceItemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
	engine.updateItem(sourceItemID, func(i *InboxItem) {
		i.Status = StatusSuperseded
		i.Source = engine.cfg.Subscriptions[0].Source
		i.Message.OpenMessageID = "open-msg-trigger"
		i.Message.ConversationID = "cid-trigger"
		i.TriggerReactions = []TriggerReaction{{
			MessageID: i.Message.ID, OpenMessageID: i.Message.OpenMessageID,
			ConversationID: i.Message.ConversationID, Emoji: "收到", AddedAt: time.Now(),
		}}
	})
	callback := newRoundItem(engine.cfg.Subscriptions[0], []platformapi.Message{{
		ID: "callback", OpenMessageID: "callback", ConversationID: "cid-trigger", Content: "执行完成",
	}}, nil)
	callback.ExecResults = []ExecResultEvent{{ExecID: "exec-1", ItemID: sourceItemID, Result: "完成"}}
	if err := engine.store.UpsertItem(callback); err != nil {
		t.Fatal(err)
	}

	if err := engine.Reply(context.Background(), callback.ID, "执行结果已回复"); err != nil {
		t.Fatalf("Reply failed: %v", err)
	}
	got := engine.store.ItemSnapshot(sourceItemID).TriggerReactions[0]
	if got.RemovedAt == nil || got.RemoveAttempts != 1 {
		t.Fatalf("original trigger reaction after execution-result reply = %#v", got)
	}
}

func TestExecuteOnlyDoesNotRemoveTriggerReaction(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.updateItem(itemID, func(i *InboxItem) {
		i.TriggerReactions = []TriggerReaction{{
			MessageID: i.Message.ID, OpenMessageID: "open-trigger", ConversationID: "cid-trigger",
			Emoji: "收到", AddedAt: time.Now(),
		}}
	})

	if _, err := engine.BeginExternalExecute(itemID, "只执行，不回复", ExecutionStartOptions{}); err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	got := engine.store.ItemSnapshot(itemID).TriggerReactions[0]
	if got.RemovedAt != nil || got.RemoveAttempts != 0 {
		t.Fatalf("execute-only changed trigger reaction: %#v", got)
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "remove-emoji") {
		t.Fatalf("execute-only removed trigger reaction:\n%s", data)
	}
}

func TestInternalReplyEmptyContentFails(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	_, err := engine.InternalReply(context.Background(), itemID, "  ", false, nil)
	if err == nil {
		t.Fatal("expected error for empty content")
	}
	if !strings.Contains(err.Error(), "empty") {
		t.Fatalf("expected 'empty' in error, got %q", err.Error())
	}
}

func TestInternalReplyRejectsProactiveSendWhenExtendedSendDisabled(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.cfg.Subscriptions[0].SetAllowExtendedSend(false)
	engine.skipProactiveProcessingForTest = true

	item, err := engine.StartProactive(context.Background(), sub.ID, "每天十点发群提醒")
	if err != nil {
		t.Fatalf("StartProactive failed: %v", err)
	}
	_, err = engine.InternalReply(context.Background(), item.ID, "提醒内容", false, nil)
	if err == nil || !strings.Contains(err.Error(), "allow_extended_send") {
		t.Fatalf("InternalReply error = %v, want allow_extended_send rejection", err)
	}
	if got := engine.store.Item(item.ID); got.Status == StatusDraft || got.Status == StatusSent {
		t.Fatalf("blocked proactive reply changed status to %q", got.Status)
	}
}

func TestInternalReplyAllowsProactiveSendWhenExtendedSendEnabled(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.cfg.Subscriptions[0].AllowExtendedSend = true
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-proactive"}
	engine.skipProactiveProcessingForTest = true
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})

	item, err := engine.StartProactive(context.Background(), sub.ID, "每天十点发群提醒")
	if err != nil {
		t.Fatalf("StartProactive failed: %v", err)
	}
	status, err := engine.InternalReply(context.Background(), item.ID, "提醒内容", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
}

func TestStartConsoleInstructionMarksOperatorOrigin(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.skipProactiveProcessingForTest = true

	item, err := engine.StartConsoleInstruction(context.Background(), sub.ID, "分析这次失败原因")
	if err != nil {
		t.Fatal(err)
	}
	if !item.ConsoleOrigin || item.ControlOnly || len(item.AllMessages()) != 0 || len(item.Instructions) != 1 || !item.Instructions[0].OwnerAuthored {
		t.Fatalf("console instruction item = %#v", item)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status == StatusSent || got.ActionPlan != nil {
		t.Fatalf("creating console instruction produced outbound state: %#v", got)
	}
}

func TestExecutionSessionCommandCreatesProxyConsoleRound(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.skipProactiveProcessingForTest = true
	now := time.Now()
	workspace := executionWorkspaceForSubscription(engine.cfg.Runtime.DataDir, sub)
	sessionID := "managed-session-a1b2c3"
	rec := newExecutionSessionRecord(
		sessionID,
		"修复登录超时",
		workspace,
		ExecutionSessionWorkDir(workspace, sessionID),
		sub.ID,
		"origin-item",
		"",
		"old-exec",
		"旧任务",
		now,
	)
	rec.Status = "idle"
	rec.CurrentTask = ""
	rec.Runs[0].Status = "idle"
	rec.Runs[0].FinishedAt = now
	reg := &ExecutionRegistry{Version: 1, Workspace: workspace, Sessions: map[string]*ExecutionSessionRecord{sessionID: rec}}
	if err := saveExecutionRegistry(reg); err != nil {
		t.Fatal(err)
	}

	server := mustNewServer(t, "", engine.cfg, engine)
	listed := engine.ListExecutionSessions()
	if len(listed) != 1 {
		t.Fatalf("execution sessions = %#v, want one", listed)
	}
	pathKey := url.PathEscape(listed[0].Key)
	body := fmt.Sprintf(`{"content":%q,"subscription_id":%q}`, "继续补回归测试", sub.ID)
	req := httptest.NewRequest(http.MethodPost, "/api/execution-sessions/"+pathKey+"/command", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("command status = %d, body = %s", response.Code, response.Body.String())
	}
	var result struct {
		Status string `json:"status"`
		ItemID string `json:"item_id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "accepted" || result.ItemID == "" {
		t.Fatalf("command response = %#v", result)
	}
	item := engine.Store().Item(result.ItemID)
	if item == nil || !item.ConsoleOrigin || len(item.Instructions) != 1 {
		t.Fatalf("console item = %#v", item)
	}
	instruction := item.Instructions[0].Content
	if !strings.Contains(instruction, "--id "+quoteExecutionCommandArg(sessionID)) || !strings.Contains(instruction, "继续补回归测试") {
		t.Fatalf("continuation instruction = %q", instruction)
	}
	status, err := engine.ExecutionSessionStatus(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "idle" || len(status.Runs) != 1 {
		t.Fatalf("command bypassed Proxy and mutated execution: %#v", status)
	}
}

func TestExecutionNewAndForkCommandsCreateProxyRounds(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.skipProactiveProcessingForTest = true
	server := mustNewServer(t, "", engine.cfg, engine)
	post := func(path, body string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", path, response.Code, response.Body.String())
		}
		var accepted struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &accepted); err != nil {
			t.Fatal(err)
		}
		item := engine.store.Item(accepted.ItemID)
		if item == nil || !item.ConsoleOrigin || len(item.Instructions) != 1 {
			t.Fatalf("console-origin item = %#v", item)
		}
		return item.Instructions[0].Content
	}
	newInstruction := post("/api/execution-sessions", fmt.Sprintf(`{"content":"新任务","subscription_id":%q,"agent":"execution","name":"全新任务"}`, sub.ID))
	if !strings.Contains(newInstruction, "--new --agent "+quoteExecutionCommandArg("execution")+" --name "+quoteExecutionCommandArg("全新任务")) {
		t.Fatalf("new instruction = %q", newInstruction)
	}
	workspace := executionWorkspaceForSubscription(engine.cfg.Runtime.DataDir, sub)
	id := "fork-source-a1b2c3"
	rec := newExecutionSessionRecord(id, "来源", workspace, ExecutionSessionWorkDir(workspace, id), sub.ID, "origin", "", "old-run", "旧任务", time.Now())
	rec.Status = "idle"
	rec.AgentType = engine.cfg.Agents["execution"].Type
	rec.AgentSessionID = "provider-source"
	rec.AgentWorkDir = t.TempDir()
	if err := saveExecutionRegistry(&ExecutionRegistry{Version: 1, Workspace: workspace, Sessions: map[string]*ExecutionSessionRecord{id: rec}}); err != nil {
		t.Fatal(err)
	}
	key := executionSessionKey(rec.WorkDir)
	forkInstruction := post("/api/execution-sessions/"+url.PathEscape(key)+"/command", fmt.Sprintf(`{"content":"另一条路径","subscription_id":%q,"mode":"fork","name":"分叉任务"}`, sub.ID))
	if !strings.Contains(forkInstruction, "--fork "+quoteExecutionCommandArg(id)+" --name "+quoteExecutionCommandArg("分叉任务")) || !strings.Contains(forkInstruction, "不要创建 Git worktree") {
		t.Fatalf("fork instruction = %q", forkInstruction)
	}
}

func TestRecordExternalExecuteEventAddsBridgeExecutionIdentity(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	if err := engine.RecordExternalExecuteEvent(itemID, agentruntime.Event{
		Type:      agentruntime.EventToolUse,
		ToolName:  "Bash",
		ToolInput: "go test ./bridge",
		SessionID: "provider-session-7",
	}, ExternalExecuteCompleteOptions{
		SessionID: "managed-session-7",
		ExecID:    "exec-7",
	}); err != nil {
		t.Fatal(err)
	}
	item := engine.Store().Item(itemID)
	if item == nil || len(item.Events) == 0 {
		t.Fatalf("item events = %#v", item)
	}
	got := item.Events[len(item.Events)-1]
	if got.ExecutionSessionID != "managed-session-7" || got.ExecID != "exec-7" || got.SessionID != "provider-session-7" {
		t.Fatalf("event identity = %#v", got)
	}
}

func TestControlOnlyStillRejectsAgentReply(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	item := newRoundItem(sub, nil, []UserInstruction{{Content: "内部诊断"}})
	item.ControlOnly = true
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.InternalReply(context.Background(), item.ID, "不该发出", false, nil); err == nil || !strings.Contains(err.Error(), "control_only") {
		t.Fatalf("InternalReply() error = %v, want control_only rejection", err)
	}
}

func TestInternalReplyExplicitMentionsRequireExtendedSend(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.cfg.Subscriptions[0].SetAllowExtendedSend(false)
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.Sender = "用户A"
		i.Message.SenderOpenID = "open-a"
	})

	_, err := engine.InternalReplyWithMentions(context.Background(), itemID, "整理结果", false, false, []string{"open-b"})
	if err == nil || !strings.Contains(err.Error(), "allow_extended_send") {
		t.Fatalf("InternalReplyWithMentions error = %v, want allow_extended_send rejection", err)
	}

	status, err := engine.InternalReplyWithMentions(context.Background(), itemID, "回复 A", false, true, nil)
	if err != nil {
		t.Fatalf("@sender should remain allowed: %v", err)
	}
	if status != "draft_created" {
		t.Fatalf("status = %q, want draft_created", status)
	}
	item := engine.store.Item(itemID)
	if len(item.ReplyAtOpenIDs) != 1 || item.ReplyAtOpenIDs[0] != "open-a" {
		t.Fatalf("ReplyAtOpenIDs = %#v, want original sender", item.ReplyAtOpenIDs)
	}
	if item.ReplyExplicitAt {
		t.Fatal("@sender should not be recorded as an explicit mention")
	}
}

func TestInternalReplyAllowsMultipleExplicitMentionsWhenExtendedSendEnabled(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.cfg.Subscriptions[0].AllowExtendedSend = true
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})

	status, err := engine.InternalReplyWithMentions(context.Background(), itemID, "整理结果", false, false, []string{"open-b", "open-c", "open-b"})
	if err != nil {
		t.Fatalf("InternalReplyWithMentions failed: %v", err)
	}
	if status != "draft_created" {
		t.Fatalf("status = %q, want draft_created", status)
	}
	item := engine.store.Item(itemID)
	if !item.ReplyExplicitAt {
		t.Fatal("explicit mentions should be recorded on the draft")
	}
	if got := strings.Join(item.ReplyAtOpenIDs, ","); got != "open-b,open-c" {
		t.Fatalf("ReplyAtOpenIDs = %q, want deduplicated open-b,open-c", got)
	}
	if err := engine.Approve(context.Background(), itemID); err != nil {
		t.Fatalf("Approve failed: %v", err)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if line := strings.TrimSpace(string(data)); !strings.Contains(line, "--at-open-dingtalk-ids open-b,open-c") {
		t.Fatalf("approve did not preserve multiple mentions, got:\n%s", line)
	}
}

func TestApproveExtendedDraftRechecksCapability(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.cfg.Subscriptions[0].AllowExtendedSend = true
	engine.skipProactiveProcessingForTest = true

	item, err := engine.StartProactive(context.Background(), sub.ID, "准备主动发送")
	if err != nil {
		t.Fatalf("StartProactive failed: %v", err)
	}
	status, err := engine.InternalReply(context.Background(), item.ID, "待审批内容", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "draft_created" {
		t.Fatalf("status = %q, want draft_created", status)
	}

	engine.cfg.Subscriptions[0].AllowExtendedSend = false
	err = engine.Approve(context.Background(), item.ID)
	if err == nil || !strings.Contains(err.Error(), "allow_extended_send") {
		t.Fatalf("Approve error = %v, want capability recheck", err)
	}
	if got := engine.store.Item(item.ID).Status; got == StatusSent {
		t.Fatal("draft was sent after allow_extended_send was disabled")
	}
}

func TestDismissAllLeavesNonDismissibleItems(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	now := time.Now()
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Status = StatusDraft
		i.ReplyDraft = "待审批草稿"
		i.UpdatedAt = now
	})
	pending := &InboxItem{
		ID:             "pending-reply",
		SubscriptionID: sub.ID,
		Subscription:   sub.Name,
		Status:         StatusPendingReply,
		CreatedAt:      now,
		UpdatedAt:      now,
		ReplyDraft:     "仅对用户可见",
	}
	if err := engine.store.UpsertItem(pending); err != nil {
		t.Fatalf("UpsertItem pending reply: %v", err)
	}
	queued := &InboxItem{
		ID:             "queued",
		SubscriptionID: sub.ID,
		Subscription:   sub.Name,
		Status:         StatusQueued,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := engine.store.UpsertItem(queued); err != nil {
		t.Fatalf("UpsertItem queued: %v", err)
	}
	processing := &InboxItem{
		ID:             "processing",
		SubscriptionID: sub.ID,
		Subscription:   sub.Name,
		Status:         StatusProcessing,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := engine.store.UpsertItem(processing); err != nil {
		t.Fatalf("UpsertItem processing: %v", err)
	}

	dismissed := engine.DismissAll("")

	if dismissed != 1 {
		t.Fatalf("DismissAll dismissed = %d, want 1", dismissed)
	}
	if got := engine.store.Item(itemID); got.Status != StatusIgnored {
		t.Fatalf("draft status = %s, want ignored", got.Status)
	}
	gotPending := engine.store.Item("pending-reply")
	if gotPending.Status != StatusPendingReply {
		t.Fatalf("pending reply status = %s, want pending_reply", gotPending.Status)
	}
	if gotQueued := engine.store.Item("queued"); gotQueued.Status != StatusQueued {
		t.Fatalf("queued status = %s, want queued", gotQueued.Status)
	}
	if gotProcessing := engine.store.Item("processing"); gotProcessing.Status != StatusProcessing {
		t.Fatalf("processing status = %s, want processing", gotProcessing.Status)
	}
}

func TestInternalReplyNotFoundFails(t *testing.T) {
	engine, _, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	_, err := engine.InternalReply(context.Background(), "nonexistent-id", "内容", false, nil)
	if err == nil {
		t.Fatal("expected error for nonexistent item")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected 'not found' in error, got %q", err.Error())
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// ── InternalIgnore ──

func TestInternalIgnoreMarksItemAndRecordsReason(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	err := engine.InternalIgnore(itemID, "不需要处理")
	if err != nil {
		t.Fatalf("InternalIgnore failed: %v", err)
	}

	item := engine.store.Item(itemID)
	if item.Status != StatusIgnored {
		t.Fatalf("expected status %q, got %q", StatusIgnored, item.Status)
	}
	if item.Decision == nil || item.Decision.Reasoning != "不需要处理" {
		t.Fatalf("expected reasoning '不需要处理', got %+v", item.Decision)
	}
}

func TestInternalIgnoreRemovesPersistedTriggerReaction(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = engine.cfg.Subscriptions[0].Source
		i.Message.OpenMessageID = "open-msg-trigger"
		i.Message.ConversationID = "cid-trigger"
		i.TriggerReactions = []TriggerReaction{{
			MessageID: i.Message.ID, OpenMessageID: i.Message.OpenMessageID,
			ConversationID: i.Message.ConversationID, Emoji: "收到", AddedAt: time.Now(),
		}}
	})

	if err := engine.InternalIgnore(itemID, "无需回复"); err != nil {
		t.Fatalf("InternalIgnore failed: %v", err)
	}

	data, err := os.ReadFile(callsPath)
	if err != nil || !strings.Contains(string(data), "chat message remove-emoji --group cid-trigger --msg-id open-msg-trigger --emoji 收到") {
		t.Fatalf("ignored reaction cleanup missing: data=%q err=%v", data, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusIgnored {
		t.Fatalf("item status = %q, want ignored", item.Status)
	}
	if got := item.TriggerReactions[0]; got.RemovedAt == nil || got.RemoveAttempts != 1 || got.LastError != "" {
		t.Fatalf("trigger reaction after ignore = %#v", got)
	}
}

func TestInternalIgnoreReactionCleanupFailureKeepsIgnored(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncase \"$*\" in *remove-emoji*) echo remove-failed >&2; exit 1;; esac\necho '{\"result\":{}}'\n", callsPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": bin, "discover_profiles": false,
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = engine.cfg.Subscriptions[0].Source
		i.Message.OpenMessageID = "open-msg-trigger"
		i.Message.ConversationID = "cid-trigger"
		i.TriggerReactions = []TriggerReaction{{
			MessageID: i.Message.ID, OpenMessageID: i.Message.OpenMessageID,
			ConversationID: i.Message.ConversationID, Emoji: "收到", AddedAt: time.Now(),
		}}
	})

	if err := engine.InternalIgnore(itemID, "无需回复"); err != nil {
		t.Fatalf("InternalIgnore failed: %v", err)
	}

	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusIgnored {
		t.Fatalf("cleanup failure changed item status to %q", item.Status)
	}
	if got := item.TriggerReactions[0]; got.RemovedAt != nil || got.RemoveAttempts != 1 || !strings.Contains(got.LastError, "remove-failed") {
		t.Fatalf("failed trigger reaction cleanup = %#v", got)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil || !strings.Contains(string(data), "chat message remove-emoji") || strings.Contains(string(data), "chat message send") {
		t.Fatalf("unexpected DWS calls: data=%q err=%v", data, err)
	}
}

func TestInternalIgnoreCancellationStopsReactionCleanup(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = engine.cfg.Subscriptions[0].Source
		i.Message.OpenMessageID = "open-msg-trigger"
		i.Message.ConversationID = "cid-trigger"
		i.TriggerReactions = []TriggerReaction{{
			MessageID: i.Message.ID, OpenMessageID: i.Message.OpenMessageID,
			ConversationID: i.Message.ConversationID, Emoji: "收到", AddedAt: time.Now(),
		}}
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := engine.InternalIgnoreContext(ctx, itemID, "无需回复"); err != nil {
		t.Fatalf("InternalIgnoreContext failed: %v", err)
	}

	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusIgnored {
		t.Fatalf("item status = %q, want ignored", item.Status)
	}
	if got := item.TriggerReactions[0]; got.RemovedAt != nil || got.RemoveAttempts != 0 || got.LastError != "" {
		t.Fatalf("canceled cleanup changed trigger reaction = %#v", got)
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "remove-emoji") {
		t.Fatalf("canceled cleanup reached DWS:\n%s", data)
	}
}

func TestInternalIgnoreWithoutReasonWorks(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	err := engine.InternalIgnore(itemID, "")
	if err != nil {
		t.Fatalf("InternalIgnore failed: %v", err)
	}

	item := engine.store.Item(itemID)
	if item.Status != StatusIgnored {
		t.Fatalf("expected status %q, got %q", StatusIgnored, item.Status)
	}
	if item.Decision == nil || item.Decision.Action != "ignore" || item.Decision.Reasoning != "" {
		t.Fatalf("expected empty-reason ignore Decision, got %+v", item.Decision)
	}
}

func TestInternalReplyForceDraftOverridesAutoPolicy(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)

	status, err := engine.InternalReply(context.Background(), itemID, "需要人工确认的回复", true, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "draft_created" {
		t.Fatalf("expected 'draft_created' with forceDraft, got %q", status)
	}

	item := engine.store.Item(itemID)
	if item.Status != StatusDraft {
		t.Fatalf("expected StatusDraft with forceDraft, got %q", item.Status)
	}
	if item.ReplyDraft != "需要人工确认的回复" {
		t.Fatalf("expected ReplyDraft to be set, got %q", item.ReplyDraft)
	}
}

func TestInternalReplyAlwaysPolicySendsForceDraft(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAlways)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})

	status, err := engine.InternalReply(context.Background(), itemID, "直接发送的回复", true, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}

	item := engine.store.Item(itemID)
	if item.Status != StatusSent {
		t.Fatalf("item.Status = %q, want sent", item.Status)
	}
	if item.ReplyDraft != "直接发送的回复" {
		t.Fatalf("ReplyDraft = %q, want sent content recorded", item.ReplyDraft)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message send"); got != 1 {
		t.Fatalf("dws send calls = %d, want 1; calls:\n%s", got, string(data))
	}
}

func TestInternalReplyAlreadySentIsIdempotent(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})

	status, err := engine.InternalReply(context.Background(), itemID, "第一条回复", false, nil)
	if err != nil {
		t.Fatalf("first InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("first status = %q, want sent", status)
	}

	status, err = engine.InternalReply(context.Background(), itemID, "第二条回复", false, nil)
	if err != nil {
		t.Fatalf("second InternalReply failed: %v", err)
	}
	if status != "already_sent" {
		t.Fatalf("second status = %q, want already_sent", status)
	}

	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message send"); got != 1 {
		t.Fatalf("dws send calls = %d, want 1; calls:\n%s", got, string(data))
	}

	item := engine.store.Item(itemID)
	if item.Status != StatusSent {
		t.Fatalf("item status = %s, want sent", item.Status)
	}
	if item.ReplyDraft != "第一条回复" {
		t.Fatalf("ReplyDraft = %q, want first reply preserved", item.ReplyDraft)
	}

	if err := engine.InternalIgnore(itemID, "late ignore"); err != nil {
		t.Fatalf("InternalIgnore after sent failed: %v", err)
	}
	item = engine.store.Item(itemID)
	if item.Status != StatusSent {
		t.Fatalf("late ignore changed status to %s, want sent", item.Status)
	}
}

func TestInternalQuotedReplyRepeatedDraftUpdatesParentItem(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.ConversationID = "cid-1"
		i.Message.SenderOpenID = "open-sender"
	})

	s1, err := engine.InternalQuotedReply(context.Background(), itemID, "草稿一", true)
	if err != nil {
		t.Fatalf("first InternalQuotedReply failed: %v", err)
	}
	if s1 != "draft_created" {
		t.Fatalf("first status = %q, want draft_created", s1)
	}

	parent := engine.store.Item(itemID)
	if parent.ReplyDraft != "草稿一" {
		t.Fatalf("parent ReplyDraft = %q, want 草稿一", parent.ReplyDraft)
	}
	if !parent.ReplyQuote {
		t.Fatal("parent ReplyQuote = false, want true")
	}

	s2, err := engine.InternalQuotedReply(context.Background(), itemID, "草稿二", true)
	if err != nil {
		t.Fatalf("second InternalQuotedReply failed: %v", err)
	}
	if s2 != "draft_updated" {
		t.Fatalf("second status = %q, want draft_updated", s2)
	}

	parent = engine.store.Item(itemID)
	if parent.ReplyDraft != "草稿一\n\n草稿二" {
		t.Fatalf("parent ReplyDraft after second reply = %q, want appended draft", parent.ReplyDraft)
	}
	if parent.Status != StatusDraft {
		t.Fatalf("parent Status = %s, want draft", parent.Status)
	}
	if !parent.ReplyQuote {
		t.Fatal("parent ReplyQuote after second reply = false, want true")
	}
	if child := engine.store.Item(itemID + "-d1"); child != nil {
		t.Fatalf("unexpected child draft item %q", child.ID)
	}
}

func TestInternalReplyWhitespaceDraftCreatesDraft(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ReplyDraft = " \n\t"
	})

	status, err := engine.InternalReply(context.Background(), itemID, "新草稿", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "draft_created" {
		t.Fatalf("status = %q, want draft_created", status)
	}
	if got := engine.store.Item(itemID).ReplyDraft; got != "新草稿" {
		t.Fatalf("ReplyDraft = %q, want 新草稿", got)
	}
}

func fakeDWSBinRecordingCalls(t *testing.T, callsPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nif [ \"$1 $2\" = \"profile list\" ]; then echo '{\"success\":true,\"primaryProfile\":\"corp-test\",\"currentProfile\":\"corp-test\",\"profiles\":[{\"corpId\":\"corp-test\",\"status\":\"active\"}]}'; exit 0; fi\necho '{\"result\":{}}'\n", callsPath)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeDWSBinCapturingText(t *testing.T, textPath string) string {
	return fakeDWSBinCapturingTextAndArgs(t, textPath, "")
}

func fakeDWSBinCapturingTextAndArgs(t *testing.T, textPath, argsPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
if [ -n %q ]; then
  printf '%%s\n' "$*" >> %q
fi
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--text" ]; then
    shift
    printf '%%s' "$1" > %q
    break
  fi
  shift
done
echo '{"result":{}}'
`, argsPath, argsPath, textPath)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSendUsesSubscriptionReplyDisclaimerOverride(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	textPath := filepath.Join(t.TempDir(), "sent-text.txt")
	argsPath := filepath.Join(t.TempDir(), "sent-args.txt")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinCapturingTextAndArgs(t, textPath, argsPath),
	})
	engine.cfg.Runtime.ReplyDisclaimer = true
	engine.cfg.Runtime.ReplyDisclaimerText = "全局后缀"
	enabled := true
	engine.cfg.Subscriptions[0].ReplyDisclaimer = &enabled
	engine.cfg.Subscriptions[0].ReplyDisclaimerText = "订阅后缀"

	status, err := engine.InternalReply(context.Background(), itemID, "正文", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, err := os.ReadFile(textPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if got != "正文\n\n订阅后缀" {
		t.Fatalf("sent text = %q, want subscription suffix", got)
	}
	if strings.Contains(got, "全局后缀") {
		t.Fatalf("sent text should not include global suffix when subscription overrides it: %q", got)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), "--ai-tag=false") {
		t.Fatalf("enabled AI disclosure should not disable DWS AI tag: %q", string(args))
	}
}

func TestSendAITagEnabledWithoutTextDoesNotAppendDefaultSuffix(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	textPath := filepath.Join(t.TempDir(), "sent-text.txt")
	argsPath := filepath.Join(t.TempDir(), "sent-args.txt")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinCapturingTextAndArgs(t, textPath, argsPath),
	})
	engine.cfg.Runtime.ReplyDisclaimer = true
	engine.cfg.Runtime.ReplyDisclaimerText = ""

	status, err := engine.InternalReply(context.Background(), itemID, "正文", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, err := os.ReadFile(textPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != "正文" {
		t.Fatalf("sent text = %q, want no suffix", got)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), "--ai-tag=false") {
		t.Fatalf("enabled AI disclosure should not disable DWS AI tag: %q", string(args))
	}
}

func TestSendSubscriptionReplyDisclaimerCanDisableGlobal(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	textPath := filepath.Join(t.TempDir(), "sent-text.txt")
	argsPath := filepath.Join(t.TempDir(), "sent-args.txt")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinCapturingTextAndArgs(t, textPath, argsPath),
	})
	engine.cfg.Runtime.ReplyDisclaimer = true
	engine.cfg.Runtime.ReplyDisclaimerText = "全局后缀"
	disabled := false
	engine.cfg.Subscriptions[0].ReplyDisclaimer = &disabled

	status, err := engine.InternalReply(context.Background(), itemID, "正文", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, err := os.ReadFile(textPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != "正文" {
		t.Fatalf("sent text = %q, want no suffix", got)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "--ai-tag=false") {
		t.Fatalf("disabled AI disclosure should pass --ai-tag=false, got args %q", string(args))
	}
}

func TestDirectSendPassesDisabledAITag(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	disabled := false
	engine.cfg.Subscriptions[0].ReplyDisclaimer = &disabled
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingMsgs = []platformapi.Message{testMessage("pending-message", "稍后仍需处理")}
	w.mu.Unlock()

	item, err := engine.DirectSend(context.Background(), sub.ID, "直发内容")
	if err != nil {
		t.Fatalf("DirectSend failed: %v", err)
	}
	if item.Status != StatusSent || !item.Direct || item.ActionPlan == nil || len(item.ActionAttempts) != 1 || item.ActionAttempts[0].Status != ActionDeliverySent {
		t.Fatalf("direct send item wrong: direct=%v status=%s", item.Direct, item.Status)
	}
	w.mu.Lock()
	pendingCount := len(w.pendingMsgs)
	w.mu.Unlock()
	if pendingCount != 1 {
		t.Fatalf("direct send adopted unrelated pending episode inputs: %d", pendingCount)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "chat message send") {
		t.Fatalf("expected send command, got:\n%s", line)
	}
	if !strings.Contains(line, "--ai-tag=false") {
		t.Fatalf("disabled AI disclosure should pass --ai-tag=false for direct send, got:\n%s", line)
	}
}

func TestInternalQuotedReplyUsesDWSReply(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-1"
		i.Message.ConversationID = "cid-1"
		i.Message.SenderOpenID = "open-sender"
	})

	status, err := engine.InternalQuotedReply(context.Background(), itemID, "引用回复", false)
	if err != nil {
		t.Fatalf("InternalQuotedReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	for _, want := range []string{
		"chat message reply",
		"--conversation-id cid-fallback",
		"--ref-msg-id msg-1",
		"--ref-sender open-sender",
		"--text 引用回复",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("expected %q in call, got:\n%s", want, line)
		}
	}
}

func TestApprovalQuotedReplyKeepsLegacyAnchorWithMultipleMessages(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Message.OpenMessageID = "open-m1"
		item.Message.ConversationID = "cid-1"
		item.Message.SenderOpenID = "open-sender"
		item.Messages[0] = item.Message
		item.Messages = append(item.Messages, testMessage("m2", "补充信息"))
	})

	status, err := engine.InternalQuotedReply(context.Background(), itemID, "引用草稿", false)
	if err != nil || status != "draft_created" {
		t.Fatalf("approval quoted reply = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.ActionPlan == nil || len(item.ActionPlan.Actions) != 1 || item.ActionPlan.Actions[0].AnchorMessageID != "m1" || !item.ActionPlan.Actions[0].Quote {
		t.Fatalf("legacy quoted draft = %#v", item.ActionPlan)
	}
}

// 方案 B 回归：item 有 6+ 条 messages（5 条间隔）时，InternalReply（quote=false）
// 自动强制 quote，走 dws chat message reply 而不是普通 send。
func TestSendAutoQuoteOn5PlusMessageGap(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-orig"
		i.Message.ConversationID = "cid-1"
		i.Message.SenderOpenID = "open-sender"
		msgs := make([]platformapi.Message, 0, 6)
		for k := 0; k < 6; k++ {
			msgs = append(msgs, platformapi.Message{ID: fmt.Sprintf("m%d", k), OpenMessageID: fmt.Sprintf("msg%d", k)})
		}
		i.Messages = msgs
	})
	status, err := engine.InternalReply(context.Background(), itemID, "结果", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, _ := os.ReadFile(callsPath)
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "chat message reply") {
		t.Fatalf("expected auto quote (chat message reply) for 5+ message gap, got:\n%s", line)
	}
}

// 方案 B 回归：item 只有 2 条 messages + 1 execresult，不满足自动 quote 条件，
// 走普通 dws chat message send。
func TestSendNoAutoQuoteOnSingleMessage(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-orig"
		i.Message.ConversationID = "cid-1"
		i.Message.SenderOpenID = "open-sender"
		i.Messages = []platformapi.Message{
			{ID: "m0", OpenMessageID: "msg0"},
			{ID: "m1", OpenMessageID: "msg1"},
		}
		i.ExecResults = []ExecResultEvent{{ExecID: "exec-1", ItemID: itemID, Result: "ok"}}
	})
	status, err := engine.InternalReply(context.Background(), itemID, "结果", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, _ := os.ReadFile(callsPath)
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "chat message send") {
		t.Fatalf("expected plain send (no auto quote) for single task + 1 gap, got:\n%s", line)
	}
}

// 方案 B 回归：同一触发消息的多 execution（ItemID 全相同）不强制 quote。
// 场景：一句话触发两个并行查，回复都对应那一条，没歧义，走普通 send。
func TestSendNoAutoQuoteOnSameTriggerMultiExec(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-orig"
		i.Message.ConversationID = "cid-1"
		i.Message.SenderOpenID = "open-sender"
		i.Messages = []platformapi.Message{
			{ID: "m0", OpenMessageID: "msg0"},
			{ID: "m1", OpenMessageID: "msg1"},
		}
		// 两个 execution 结果，都来自同一触发 item（ItemID 相同 = itemID）
		i.ExecResults = []ExecResultEvent{
			{ExecID: "exec-a", ItemID: itemID, Result: "结果A"},
			{ExecID: "exec-b", ItemID: itemID, Result: "结果B"},
		}
	})
	status, err := engine.InternalReply(context.Background(), itemID, "结果", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, _ := os.ReadFile(callsPath)
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "chat message send") {
		t.Fatalf("expected plain send (no auto quote) for same-trigger multi-exec, got:\n%s", line)
	}
}

// 方案 B 回归：不同触发消息的多 execution（ItemID 不同）强制 quote。
// 场景：订阅者发多个问题，每个触发一个 execution，回复要锚定对应哪个。
func TestSendAutoQuoteOnDistinctTriggerMultiExec(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-orig"
		i.Message.ConversationID = "cid-1"
		i.Message.SenderOpenID = "open-sender"
		i.Messages = []platformapi.Message{
			{ID: "m0", OpenMessageID: "msg0"},
			{ID: "m1", OpenMessageID: "msg1"},
		}
		// 两个 execution 结果，来自不同触发 item（ItemID 不同）
		i.ExecResults = []ExecResultEvent{
			{ExecID: "exec-a", ItemID: itemID, Result: "结果A"},
			{ExecID: "exec-b", ItemID: "other-item-id", Result: "结果B"},
		}
	})
	status, err := engine.InternalReply(context.Background(), itemID, "结果", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, _ := os.ReadFile(callsPath)
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "chat message reply") {
		t.Fatalf("expected auto quote (chat message reply) for distinct-trigger multi-exec, got:\n%s", line)
	}
}

func TestInternalQuotedReplyPassesDisabledAITag(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Runtime.ReplyDisclaimer = true
	disabled := false
	engine.cfg.Subscriptions[0].ReplyDisclaimer = &disabled
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-1"
		i.Message.ConversationID = "cid-1"
		i.Message.SenderOpenID = "open-sender"
	})

	status, err := engine.InternalQuotedReply(context.Background(), itemID, "引用回复", false)
	if err != nil {
		t.Fatalf("InternalQuotedReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "chat message reply") || !strings.Contains(line, "--ref-msg-id msg-1") {
		t.Fatalf("expected quoted reply command, got:\n%s", line)
	}
	if !strings.Contains(line, "--ai-tag=false") {
		t.Fatalf("disabled AI disclosure should pass --ai-tag=false for quoted reply, got:\n%s", line)
	}
}

func TestApproveQuotedDraftUsesDWSReply(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-1"
		i.Message.ConversationID = "cid-1"
		i.Message.SenderOpenID = "open-sender"
	})

	status, err := engine.InternalQuotedReply(context.Background(), itemID, "引用草稿", false)
	if err != nil {
		t.Fatalf("InternalQuotedReply failed: %v", err)
	}
	if status != "draft_created" {
		t.Fatalf("status = %q, want draft_created", status)
	}
	if err := engine.Approve(context.Background(), itemID); err != nil {
		t.Fatalf("Approve failed: %v", err)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "chat message reply") || !strings.Contains(line, "--ref-msg-id msg-1") {
		t.Fatalf("approve did not preserve quoted reply, got:\n%s", line)
	}
}

func TestApproveAtSenderDraftPreservesAtOpenID(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.ConversationID = "cid-1"
		i.Message.Sender = "张三"
		i.Message.SenderOpenID = "open-sender"
	})

	status, err := engine.InternalReplyWithMentions(context.Background(), itemID, "带 @ 草稿", false, true, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "draft_created" {
		t.Fatalf("status = %q, want draft_created", status)
	}
	if err := engine.Approve(context.Background(), itemID); err != nil {
		t.Fatalf("Approve failed: %v", err)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "--at-open-dingtalk-ids open-sender") || !strings.Contains(line, "--text <@open-sender> 带 @ 草稿") {
		t.Fatalf("approve did not preserve @ sender, got:\n%s", line)
	}
}

func TestInternalReactAddsEmoji(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-1"
		i.Message.ConversationID = "cid-1"
		i.Messages = []platformapi.Message{i.Message}
	})

	status, err := engine.InternalReact(context.Background(), itemID, "赞", false)
	if err != nil {
		t.Fatalf("InternalReact failed: %v", err)
	}
	if status != "reacted" {
		t.Fatalf("status = %q, want reacted", status)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	for _, want := range []string{
		"chat message add-emoji",
		"--group cid-fallback",
		"--msg-id msg-1",
		"--emoji 赞",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("expected %q in call, got:\n%s", want, line)
		}
	}
	if got := engine.store.ItemSnapshot(itemID).TriggerReactions; len(got) != 0 {
		t.Fatalf("manual react was recorded as automatic: %#v", got)
	}
	if status, err := engine.InternalReply(context.Background(), itemID, "正常回复", false, nil); err != nil || status != "sent" {
		t.Fatalf("InternalReply = %q, %v", status, err)
	}
	data, err = os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "remove-emoji") {
		t.Fatalf("reply removed a manual reaction:\n%s", data)
	}
}

func TestInternalReactTargetsExplicitMessageInMultiMessageItem(t *testing.T) {
	for _, tc := range []struct {
		name    string
		remove  bool
		command string
	}{
		{name: "react", command: "add-emoji"},
		{name: "unreact", remove: true, command: "remove-emoji"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
			callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
			engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
				"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
			})
			engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
			engine.updateItem(itemID, func(i *InboxItem) {
				i.Source = engine.cfg.Subscriptions[0].Source
				i.Message = platformapi.Message{ID: "m-1", OpenMessageID: "open-m-1", ConversationID: "cid-reaction"}
				i.Messages = []platformapi.Message{
					i.Message,
					{ID: "m-2", OpenMessageID: "open-m-2", ConversationID: "cid-reaction"},
				}
			})

			if _, err := engine.InternalReactAtMessage(context.Background(), itemID, "m-2", "赞", tc.remove); err != nil {
				t.Fatalf("InternalReactAtMessage failed: %v", err)
			}
			data, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			call := string(data)
			if !strings.Contains(call, "chat message "+tc.command) || !strings.Contains(call, "--msg-id open-m-2") {
				t.Fatalf("reaction did not target m-2:\n%s", call)
			}
			if strings.Contains(call, "--msg-id open-m-1") {
				t.Fatalf("reaction fell back to first message:\n%s", call)
			}
		})
	}
}

func TestInternalReactRejectsAmbiguousOrUnknownMessage(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message = platformapi.Message{ID: "m-1", OpenMessageID: "open-m-1"}
		i.Messages = []platformapi.Message{
			i.Message,
			{ID: "m-2", OpenMessageID: "open-m-2"},
		}
	})

	if _, err := engine.InternalReact(context.Background(), itemID, "赞", false); err == nil || !strings.Contains(err.Error(), "message_id is required") {
		t.Fatalf("ambiguous InternalReact error = %v", err)
	}
	if _, err := engine.InternalReactAtMessage(context.Background(), itemID, "m-unknown", "赞", false); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown InternalReactAtMessage error = %v", err)
	}
}

func TestInternalReactEndpointForwardsExplicitMessageID(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-reaction"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = engine.cfg.Subscriptions[0].Source
		i.Message = platformapi.Message{ID: "m-1", OpenMessageID: "open-m-1", ConversationID: "cid-reaction"}
		i.Messages = []platformapi.Message{
			i.Message,
			{ID: "m-2", OpenMessageID: "open-m-2", ConversationID: "cid-reaction"},
		}
	})
	server := &Server{engine: engine, config: engine.cfg, clients: map[chan sseMessage]bool{}}
	body := strings.NewReader(`{"item_id":"` + itemID + `","message_id":"m-2","emoji":"赞"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/internal/react", body)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"reacted"`) {
		t.Fatalf("react endpoint = %d %s", rec.Code, rec.Body.String())
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "--msg-id open-m-2") {
		t.Fatalf("react endpoint targeted wrong message:\n%s", data)
	}
}

func TestManualReactAdoptsMatchingAutomaticReaction(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-1"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = engine.cfg.Subscriptions[0].Source
		i.Message.OpenMessageID = "msg-1"
		i.Message.ConversationID = "cid-1"
		i.Messages = []platformapi.Message{i.Message}
		i.TriggerReactions = []TriggerReaction{{
			MessageID: i.Message.ID, OpenMessageID: "msg-1", ConversationID: "cid-1",
			Emoji: "收到", AddedAt: time.Now(),
		}}
	})

	if _, err := engine.InternalReact(context.Background(), itemID, "收到", false); err != nil {
		t.Fatalf("InternalReact failed: %v", err)
	}
	if status, err := engine.InternalReply(context.Background(), itemID, "正常回复", false, nil); err != nil || status != "sent" {
		t.Fatalf("InternalReply = %q, %v", status, err)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "remove-emoji") {
		t.Fatalf("reply removed a manually adopted reaction:\n%s", data)
	}
}

func TestManualReactionOwnershipFallsBackToMessageIDWhenPersistedOpenMessageIDMissing(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.ID = "message-without-open-id"
		i.Message.OpenMessageID = "current-open-message-id"
		i.TriggerReactions = []TriggerReaction{
			{MessageID: i.Message.ID, Emoji: "收到", AddedAt: time.Now()},
			{MessageID: "another-message", Emoji: "收到", AddedAt: time.Now()},
		}
	})

	item := engine.store.ItemSnapshot(itemID)
	if err := engine.recordExplicitReactionOutcome(itemID, item.Message, "收到", false); err != nil {
		t.Fatal(err)
	}

	got := engine.store.ItemSnapshot(itemID).TriggerReactions
	if !got[0].ManualOverride {
		t.Fatalf("matching reaction was not adopted: %#v", got[0])
	}
	if got[1].ManualOverride {
		t.Fatalf("unrelated reaction was adopted: %#v", got[1])
	}
}

func TestInternalReactTextAddsTextEmotion(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
if [ "$1 $2 $3" = "chat message create-text-emotion" ]; then
  echo '{"success":true,"result":{"emotionId":"emotion-1","backgroundId":"im_bg_1"}}'
  exit 0
fi
echo '{"success":true,"result":{}}'
`, callsPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": bin})
	engine.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-fallback"}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-1"
		i.Message.ConversationID = "cid-1"
		i.Messages = []platformapi.Message{i.Message}
	})

	status, err := engine.InternalReactText(context.Background(), itemID, "这是秘密🤭")
	if err != nil {
		t.Fatalf("InternalReactText failed: %v", err)
	}
	if status != "text_reacted" {
		t.Fatalf("status = %q, want text_reacted", status)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	for _, want := range []string{
		"chat message create-text-emotion",
		"chat message add-text-emotion",
		"--conversation-id cid-fallback",
		"--msg-id msg-1",
		"--text 这是秘密🤭",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("expected %q in calls, got:\n%s", want, log)
		}
	}
}

// TestInternalReactTextWaitsForTriggerReactionLock guards against text
// emotions racing the automatic trigger-reaction lifecycle (add-on-trigger /
// remove-after-reply) on the same message. InternalReactText must serialize
// through the same per-message triggerReactionLock as InternalReact; before
// this fix it never acquired that lock and would proceed concurrently.
func TestInternalReactTextWaitsForTriggerReactionLock(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
if [ "$1 $2 $3" = "chat message create-text-emotion" ]; then
  echo '{"success":true,"result":{"emotionId":"emotion-1","backgroundId":"im_bg_1"}}'
  exit 0
fi
echo '{"success":true,"result":{}}'
`, callsPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": bin})
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-1"
		i.Message.ConversationID = "cid-1"
		i.Messages = []platformapi.Message{i.Message}
	})
	message := engine.store.Item(itemID).Message

	releaseReaction, ok := engine.acquireTriggerReaction(context.Background(), message)
	if !ok {
		t.Fatal("trigger reaction lock was not acquired")
	}
	done := make(chan error, 1)
	go func() {
		_, err := engine.InternalReactText(context.Background(), itemID, "锁测试🔒")
		done <- err
	}()

	select {
	case err := <-done:
		releaseReaction()
		t.Fatalf("InternalReactText completed while the trigger reaction lock for this message was held (err=%v); it must serialize against the automatic trigger-reaction lifecycle", err)
	case <-time.After(100 * time.Millisecond):
	}

	releaseReaction()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("InternalReactText after lock release failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("InternalReactText did not proceed after the trigger reaction lock was released")
	}
}

// TestInternalReactTextRecordsManualOverrideForMatchingAutomaticReaction
// verifies InternalReactText calls recordExplicitReactionOutcome like
// InternalReact does: an automatic trigger reaction on the same message,
// carrying the exact same content, must be marked ManualOverride so a later
// automatic cleanup (after the reply is delivered) does not fight the manual
// text emotion for ownership of that reaction slot.
func TestInternalReactTextRecordsManualOverrideForMatchingAutomaticReaction(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
if [ "$1 $2 $3" = "chat message create-text-emotion" ]; then
  echo '{"success":true,"result":{"emotionId":"emotion-1","backgroundId":"im_bg_1"}}'
  exit 0
fi
echo '{"success":true,"result":{}}'
`, callsPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": bin})
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.OpenMessageID = "msg-1"
		i.Message.ConversationID = "cid-1"
		i.Messages = []platformapi.Message{i.Message}
		i.TriggerReactions = []TriggerReaction{{
			MessageID:      i.Message.ID,
			OpenMessageID:  "msg-1",
			ConversationID: "cid-1",
			Emoji:          "这是秘密🤭",
			AddedAt:        time.Now(),
		}}
	})

	if _, err := engine.InternalReactText(context.Background(), itemID, "这是秘密🤭"); err != nil {
		t.Fatalf("InternalReactText failed: %v", err)
	}

	reactions := engine.store.ItemSnapshot(itemID).TriggerReactions
	if len(reactions) != 1 || !reactions[0].ManualOverride {
		t.Fatalf("automatic trigger reaction was not marked as manually overridden by the text emotion: %#v", reactions)
	}

	// A subsequent reply's automatic cleanup must not fight the manual text
	// emotion for the same message: no remove-emoji call should be issued.
	if status, err := engine.InternalReply(context.Background(), itemID, "正常回复", false, nil); err != nil || status != "sent" {
		t.Fatalf("InternalReply = %q, %v", status, err)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "remove-emoji") {
		t.Fatalf("reply's automatic cleanup conflicted with the manually overridden text emotion:\n%s", data)
	}
}

// ── Ignore → Reply race guard ──

func TestInternalReplyAfterIgnoreIsRejected(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})

	if err := engine.InternalIgnore(itemID, "不需要代回"); err != nil {
		t.Fatalf("InternalIgnore failed: %v", err)
	}

	status, err := engine.InternalReply(context.Background(), itemID, "不该发送的内容", false, nil)
	if err != nil {
		t.Fatalf("InternalReply returned error: %v", err)
	}
	if status != "already_ignored" {
		t.Fatalf("status = %q, want already_ignored", status)
	}

	item := engine.store.Item(itemID)
	if item.Status != StatusIgnored {
		t.Fatalf("item.Status = %q, want %q (reply must not override ignore)", item.Status, StatusIgnored)
	}
	if item.ReplyDraft != "" {
		t.Fatalf("ReplyDraft = %q, want empty (ignore should prevent draft)", item.ReplyDraft)
	}

	if data, err := os.ReadFile(callsPath); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		t.Fatalf("DWS send was called despite item being ignored: %s", string(data))
	}
}

func TestInternalReplyRaceDoesNotSetDraftOnIgnoredItem(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	if err := engine.InternalIgnore(itemID, "先忽略"); err != nil {
		t.Fatalf("InternalIgnore failed: %v", err)
	}

	_, _ = engine.InternalReply(context.Background(), itemID, "不该写入的草稿", false, nil)

	item := engine.store.Item(itemID)
	if item.ReplyDraft != "" {
		t.Fatalf("ReplyDraft = %q on ignored item, want empty", item.ReplyDraft)
	}
}

// ── External execution callbacks ──

func TestExternalExecutionLifecycleStoresEventsAndResult(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if start.Prompt == "" {
		t.Fatal("expected execution prompt")
	}
	if start.Agent.Type == "" {
		t.Fatal("expected execution agent config")
	}

	if err := engine.RecordExternalExecuteEvent(itemID, agentruntime.Event{
		Type:      agentruntime.EventToolUse,
		ToolName:  "Bash",
		ToolInput: "go test ./bridge",
	}); err != nil {
		t.Fatalf("RecordExternalExecuteEvent failed: %v", err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "bridge 测试通过", ""); err != nil {
		t.Fatalf("CompleteExternalExecute failed: %v", err)
	}
	// 新设计：执行结果注入为新事件，由 flush 创建新 round
	waitFor(t, 2*time.Second, func() bool {
		items := engine.store.ListInbox()
		for _, it := range items {
			if len(it.ExecResults) > 0 && it.ExecResults[0].Result == "bridge 测试通过" {
				return true
			}
		}
		return false
	}, "new round created with execution result")

	var resultItem *InboxItem
	for _, it := range engine.store.ListInbox() {
		if len(it.ExecResults) > 0 && it.ExecResults[0].Result == "bridge 测试通过" {
			resultItem = it
			break
		}
	}
	if resultItem == nil {
		t.Fatal("expected new round with execution result")
	}
	if resultItem.ReplyDraft != "" {
		t.Fatalf("execution must not set ReplyDraft; got %q", resultItem.ReplyDraft)
	}
	// Events 记录在原 item 上
	item := engine.store.Item(itemID)
	if item.Status != StatusSuperseded {
		t.Fatalf("original item status = %s, want superseded after execution handoff", item.Status)
	}
	if len(item.Events) == 0 || item.Events[0].Role != "execution" || item.Events[0].ToolName != "Bash" {
		t.Fatalf("expected execution event stored, got %+v", item.Events)
	}
}

func TestBeginExternalExecutePromptLoadsBoundedSubscriptionHistory(t *testing.T) {
	t.Setenv("CC_STAND_BIN", "cc-stand")
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID: "history-before-execute", Sender: "历史发送者", Content: "此前已经完成基础查询", CreateTimeUnixMilli: 1,
	}}); err != nil {
		t.Fatal(err)
	}

	start, err := engine.BeginExternalExecute(itemID, "只继续核验剩余事项")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	for _, want := range []string{"只继续核验剩余事项", "此前已经完成基础查询", "你好", "history 'sub_internal' --limit 20"} {
		if !strings.Contains(start.Prompt, want) {
			t.Fatalf("execution prompt missing %q:\n%s", want, start.Prompt)
		}
	}
	if strings.Contains(start.Prompt, `"task":`) {
		t.Fatalf("execution prompt still wraps the task as JSON:\n%s", start.Prompt)
	}
}

func TestExternalExecutionCompletionPersistsOriginAndResultAtomically(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.running["test-blocker"] = true
	w.mu.Unlock()
	t.Cleanup(func() {
		w.mu.Lock()
		delete(w.running, "test-blocker")
		w.waiting = nil
		w.mu.Unlock()
	})

	start, err := engine.BeginExternalExecute(itemID, "完成后立即崩溃也不能丢结果")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "持久化结果", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
		AgentWorkDir: start.AgentWorkDir,
	}); err != nil {
		t.Fatal(err)
	}

	state, _, err := engine.store.db.loadState(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	origin := state.Inbox[itemID]
	resultRound := state.Inbox[executionResultRoundID(sub.ID, start.ExecID)]
	if origin == nil || origin.AsyncExec || len(origin.ActiveExecIDs) != 0 {
		t.Fatalf("persisted origin did not close execution: %+v", origin)
	}
	if resultRound == nil || len(resultRound.ExecResults) != 1 || resultRound.ExecResults[0].Result != "持久化结果" {
		t.Fatalf("persisted result round = %+v", resultRound)
	}
}

func TestExternalExecutionResultRoundDeduplicatesAfterInMemoryCASLoss(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.running["test-blocker"] = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.running, "test-blocker")
		w.waiting = nil
		w.mu.Unlock()
	}()

	start, err := engine.BeginExternalExecute(itemID, "重复 callback 只能产生一个结果 round")
	if err != nil {
		t.Fatal(err)
	}
	complete := ExternalExecuteCompleteOptions{
		Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
		AgentWorkDir: start.AgentWorkDir,
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "第一次结果", "", complete); err != nil {
		t.Fatal(err)
	}
	// Simulate a daemon restart losing the in-memory terminal CAS while keeping
	// state.json and the execution registry.
	engine.mu.Lock()
	delete(engine.completedExternalExecs, start.ExecID)
	engine.mu.Unlock()
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "迟到重复结果", "", complete); err != nil {
		t.Fatal(err)
	}
	resultRound := engine.store.ItemSnapshot(executionResultRoundID(sub.ID, start.ExecID))
	if resultRound == nil || len(resultRound.ExecResults) != 1 || resultRound.ExecResults[0].Result != "第一次结果" {
		t.Fatalf("durable result dedupe failed: %+v", resultRound)
	}
	if got := countExecutionResults(engine, start.ExecID); got != 1 {
		t.Fatalf("execution result rounds = %d, want 1", got)
	}
}

func TestInterruptedExternalExecutionIgnoresLaterCallbacks(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if err := engine.RecordExternalExecuteEvent(itemID, agentruntime.Event{
		Type:      agentruntime.EventToolUse,
		ToolName:  "Bash",
		ToolInput: "go test ./bridge",
	}); err != nil {
		t.Fatalf("RecordExternalExecuteEvent before interrupt failed: %v", err)
	}
	if err := engine.InterruptItem(itemID); err != nil {
		t.Fatalf("InterruptItem failed: %v", err)
	}
	interrupted := engine.store.Item(itemID)
	if interrupted.Status != StatusDraft || !interrupted.UserInterrupted || interrupted.AsyncExec {
		t.Fatalf("item after interrupt = %+v, want draft/user_interrupted/non-async", interrupted)
	}
	eventCount := len(interrupted.Events)

	if err := engine.RecordExternalExecuteEvent(itemID, agentruntime.Event{
		Type:    agentruntime.EventText,
		Content: "中断后不应继续显示",
	}); err != nil {
		t.Fatalf("RecordExternalExecuteEvent after interrupt failed: %v", err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "中断后结果", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace,
		SessionID: start.SessionID,
		Name:      start.Name,
	}); err != nil {
		t.Fatalf("CompleteExternalExecute after interrupt failed: %v", err)
	}

	item := engine.store.Item(itemID)
	if len(item.Events) != eventCount {
		t.Fatalf("events changed after interrupt: before=%d after=%d events=%+v", eventCount, len(item.Events), item.Events)
	}
	if item.Status != StatusDraft || !item.UserInterrupted {
		t.Fatalf("interrupted item status changed after callback: %+v", item)
	}
	for _, it := range engine.store.ListInbox() {
		for _, result := range it.ExecResults {
			if result.Result == "中断后结果" {
				t.Fatalf("interrupted execution result should not create a new round: %+v", it)
			}
		}
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatalf("ExecutionSessionStatus failed: %v", err)
	}
	if rec.Status != "failed" || !strings.Contains(rec.LastResultSummary, "中断") {
		t.Fatalf("execution session after interrupted callback = %+v, want failed interrupted summary", rec)
	}
}

func TestSentExternalExecutionIgnoresLaterCallbacks(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	sentAt := time.Now()
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Status = StatusSent
		i.ReplyDraft = "收到，我看下这个 CR，稍后同步意见~"
		i.SentAt = &sentAt
		i.UpdatedAt = sentAt
	})

	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "测试通过", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace,
		SessionID: start.SessionID,
		Name:      start.Name,
	}); err != nil {
		t.Fatalf("CompleteExternalExecute after sent failed: %v", err)
	}
	time.Sleep(3 * engine.batchWindow)

	item := engine.store.Item(itemID)
	if item.Status != StatusSent {
		t.Fatalf("sent item status changed after callback: %+v", item)
	}
	for _, it := range engine.store.ListInbox() {
		if it.ID != itemID && len(it.ExecResults) > 0 {
			t.Fatalf("late execution callback created new approval round: %+v", it)
		}
	}
}

func TestSentExternalExecutionIgnoresLaterEvents(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	if _, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试"); err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	sentAt := time.Now()
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Status = StatusSent
		i.ReplyDraft = "已处理"
		i.SentAt = &sentAt
		i.UpdatedAt = sentAt
	})
	eventCount := len(engine.store.Item(itemID).Events)

	if err := engine.RecordExternalExecuteEvent(itemID, agentruntime.Event{
		Type:      agentruntime.EventToolUse,
		ToolName:  "Bash",
		ToolInput: "go test ./bridge",
	}); err != nil {
		t.Fatalf("RecordExternalExecuteEvent after sent failed: %v", err)
	}

	item := engine.store.Item(itemID)
	if len(item.Events) != eventCount {
		t.Fatalf("sent item events changed after late execution event: before=%d after=%d events=%+v", eventCount, len(item.Events), item.Events)
	}
}

func TestAutoSentExternalExecutionCreatesNextResultRound(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
	})

	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	status, err := engine.InternalReply(context.Background(), itemID, "收到，我看下这个 CR，稍后同步意见~", false, nil)
	if err != nil {
		t.Fatalf("InternalReply failed: %v", err)
	}
	if status != "sent" {
		t.Fatalf("InternalReply status = %q, want sent", status)
	}

	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "测试通过", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace,
		SessionID: start.SessionID,
		Name:      start.Name,
	}); err != nil {
		t.Fatalf("CompleteExternalExecute after auto sent failed: %v", err)
	}
	time.Sleep(3 * engine.batchWindow)

	item := engine.store.Item(itemID)
	if item.Status != StatusSuperseded || item.AsyncExec {
		t.Fatalf("completed execution did not close the acknowledged origin: %+v", item)
	}
	resultRound := engine.store.ItemSnapshot(executionResultRoundID(sub.ID, start.ExecID))
	if resultRound == nil || len(resultRound.ExecResults) != 1 || resultRound.ExecResults[0].Result != "测试通过" {
		t.Fatalf("execution callback did not create the next result round: %+v", resultRound)
	}
}

func TestInterruptExternalExecutionSignalsDetachedProcess(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	signaled := 0
	engine.executionProcessKiller = func(pid int) error {
		signaled = pid
		return nil
	}
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242); err != nil {
		t.Fatalf("RegisterExternalExecuteProcess failed: %v", err)
	}
	if err := engine.InterruptItem(itemID); err != nil {
		t.Fatalf("InterruptItem failed: %v", err)
	}
	if signaled != 4242 {
		t.Fatalf("signaled pid = %d, want 4242", signaled)
	}
	engine.mu.Lock()
	stillRegistered := len(engine.executionProcesses) > 0
	engine.mu.Unlock()
	if stillRegistered {
		t.Fatal("detached process registration should be cleared after interrupt")
	}
}

func TestInterruptExecutionSessionOnlyStopsSelectedRun(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	var signaled []int
	engine.executionProcessKiller = func(pid int) error {
		signaled = append(signaled, pid)
		return nil
	}
	first, err := engine.BeginExternalExecute(itemID, "运行第一条任务", ExecutionStartOptions{
		Mode: ExecutionStartNew, Name: "第一条任务",
	})
	if err != nil {
		t.Fatalf("BeginExternalExecute first: %v", err)
	}
	second, err := engine.BeginExternalExecute(itemID, "运行第二条任务", ExecutionStartOptions{
		Mode: ExecutionStartNew, Name: "第二条任务",
	})
	if err != nil {
		t.Fatalf("BeginExternalExecute second: %v", err)
	}
	for _, tc := range []struct {
		start *ExternalExecuteStart
		pid   int
	}{{first, 4101}, {second, 4102}} {
		if err := engine.RegisterExternalExecuteProcess(itemID, tc.pid, ExternalExecuteProcessOptions{
			ExecID: tc.start.ExecID,
			Complete: ExternalExecuteCompleteOptions{
				Workspace: tc.start.Workspace, SessionID: tc.start.SessionID, Name: tc.start.Name,
				AgentWorkDir: tc.start.AgentWorkDir,
			},
		}); err != nil {
			t.Fatalf("RegisterExternalExecuteProcess(%s): %v", tc.start.ExecID, err)
		}
	}
	if err := engine.recordExecutionAgentSessionID(first.Workspace, first.SessionID, first.ExecID, first.PromptDeliveryContract, "agent-session-first"); err != nil {
		t.Fatalf("record agent session id: %v", err)
	}

	got, err := engine.InterruptExecutionSession("agent-session-first")
	if err != nil {
		t.Fatalf("InterruptExecutionSession: %v", err)
	}
	if got.Status != "interrupted" || got.ExecID != first.ExecID {
		t.Fatalf("interrupt result = %+v", got)
	}
	if !reflect.DeepEqual(signaled, []int{4101}) {
		t.Fatalf("signaled = %#v, want only first process", signaled)
	}
	engine.mu.Lock()
	_, firstRegistered := engine.executionProcesses[first.ExecID]
	_, secondRegistered := engine.executionProcesses[second.ExecID]
	engine.mu.Unlock()
	if firstRegistered || !secondRegistered {
		t.Fatalf("process registry first=%v second=%v, want false/true", firstRegistered, secondRegistered)
	}
	item := engine.Store().Item(itemID)
	if item.UserInterrupted {
		t.Fatal("session-scoped interrupt must not mark the inbox item user-interrupted")
	}
	if !reflect.DeepEqual(item.ActiveExecIDs, []string{second.ExecID}) {
		t.Fatalf("active execs = %#v, want only second", item.ActiveExecIDs)
	}
	firstRec, err := engine.ExecutionSessionStatus(first.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	secondRec, err := engine.ExecutionSessionStatus(second.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if firstRec.Status != "failed" || secondRec.Status != "running" {
		t.Fatalf("session status first=%q second=%q", firstRec.Status, secondRec.Status)
	}
}

func TestCompletedExecutionRejectsLateProcessRegistrationIdempotently(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	start, err := engine.BeginExternalExecute(itemID, "很快完成")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "完成", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
	}); err != nil {
		t.Fatal(err)
	}
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{ExecID: start.ExecID}); !errors.Is(err, errExternalExecuteFinished) {
		t.Fatalf("late registration after terminal CAS = %v, want already finished", err)
	}
	engine.mu.Lock()
	_, registered := engine.executionProcesses[start.ExecID]
	engine.mu.Unlock()
	if registered {
		t.Fatal("late registration must not resurrect a completed execution")
	}
}

func TestExecuteProcessEndpointTellsOrphanedChildLeaseIsFinished(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	start, err := engine.BeginExternalExecute(itemID, "很快完成")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "完成", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
	}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mustNewServer(t, "", engine.cfg, engine).Handler())
	defer srv.Close()
	payload, _ := json.Marshal(map[string]any{
		"item_id": itemID, "exec_id": start.ExecID, "pid": 4242, "action": "register",
	})
	resp, err := http.Post(srv.URL+"/api/internal/execute/process", "application/json", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body["status"] != "already_finished" {
		t.Fatalf("process registration response status=%d body=%#v", resp.StatusCode, body)
	}
}

func TestExternalExecutionCompletionCanRetryAfterStorePersistenceFailure(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	start, err := engine.BeginExternalExecute(itemID, "需要可靠落盘的任务")
	if err != nil {
		t.Fatal(err)
	}
	complete := ExternalExecuteCompleteOptions{
		Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
		AgentWorkDir: start.AgentWorkDir,
	}
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{
		ExecID: start.ExecID, DeadlineAt: time.Now().Add(time.Minute), Complete: complete,
	}); err != nil {
		t.Fatal(err)
	}
	engine.store.SetFaultPersist(func() error { return fmt.Errorf("injected persist failure") })
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "完成", "", complete); err == nil {
		t.Fatal("completion should expose the persistence failure")
	}
	engine.mu.Lock()
	_, stillRegistered := engine.executionProcesses[start.ExecID]
	_, incorrectlyCompleted := engine.completedExternalExecs[start.ExecID]
	engine.mu.Unlock()
	if !stillRegistered || incorrectlyCompleted {
		t.Fatalf("failed completion registry state registered=%v completed=%v, want true/false", stillRegistered, incorrectlyCompleted)
	}
	if resultItem := engine.store.Item(executionResultRoundID(engine.cfg.Subscriptions[0].ID, start.ExecID)); resultItem != nil {
		t.Fatalf("failed atomic completion leaked a result round: %+v", resultItem)
	}

	engine.store.SetFaultPersist(nil)
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "完成", "", complete); err != nil {
		t.Fatalf("completion retry: %v", err)
	}
	item := engine.Store().Item(itemID)
	if item.AsyncExec || len(item.ActiveExecIDs) != 0 {
		t.Fatalf("retried completion did not release active run: %+v", item)
	}
	if resultItem := engine.store.Item(executionResultRoundID(engine.cfg.Subscriptions[0].ID, start.ExecID)); resultItem == nil {
		t.Fatal("retried completion did not durably create the result round")
	}
}

func TestExternalExecuteFinishedWaitsForDurableTerminalCommit(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	start, err := engine.BeginExternalExecute(itemID, "需要先可靠落盘的任务")
	if err != nil {
		t.Fatal(err)
	}
	complete := ExternalExecuteCompleteOptions{
		Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
		AgentWorkDir: start.AgentWorkDir,
	}
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{
		ExecID: start.ExecID, DeadlineAt: start.DeadlineAt, Complete: complete,
	}); err != nil {
		t.Fatal(err)
	}
	proc, claimed := engine.claimExternalExecuteCompletion(start.ExecID)
	if !claimed || proc == nil {
		t.Fatal("could not establish in-flight terminal claim")
	}
	if engine.ExternalExecuteFinished(itemID, start.ExecID) {
		t.Fatal("in-memory terminal claim must not close child lease before durable commit")
	}
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{
		ExecID: start.ExecID, DeadlineAt: start.DeadlineAt, Complete: complete,
	}); err != nil {
		t.Fatalf("lease renewal during terminal commit: %v", err)
	}
	engine.releaseExternalExecuteCompletion(start.ExecID, proc)
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "完成", "", complete); err != nil {
		t.Fatal(err)
	}
	if !engine.ExternalExecuteFinished(itemID, start.ExecID) {
		t.Fatal("durably committed terminal result must close child lease")
	}
}

func TestCompleteExternalExecutionClearsDetachedProcess(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{ExecID: start.ExecID}); err != nil {
		t.Fatalf("RegisterExternalExecuteProcess failed: %v", err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "bridge 测试通过", ""); err != nil {
		t.Fatalf("CompleteExternalExecute failed: %v", err)
	}
	engine.mu.Lock()
	stillRegistered := len(engine.executionProcesses) > 0
	engine.mu.Unlock()
	if stillRegistered {
		t.Fatal("detached process registration should be cleared after completion")
	}
}

func TestExternalExecutionWatchdogCreatesExactlyOneFailureResult(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.executionWatchdogGrace = 0
	killed := make(chan int, 1)
	engine.executionProcessKiller = func(pid int) error {
		killed <- pid
		return nil
	}
	start, err := engine.BeginExternalExecute(itemID, "永不返回的任务")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	deadline := time.Now().Add(40 * time.Millisecond)
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{
		ExecID: start.ExecID, DeadlineAt: deadline,
		Complete: ExternalExecuteCompleteOptions{
			Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
			AgentWorkDir: start.AgentWorkDir, Ephemeral: start.Ephemeral,
		},
	}); err != nil {
		t.Fatalf("RegisterExternalExecuteProcess failed: %v", err)
	}
	select {
	case pid := <-killed:
		if pid != 4242 {
			t.Fatalf("watchdog killed pid %d, want 4242", pid)
		}
	case <-time.After(time.Second):
		t.Fatal("watchdog did not stop the timed out process")
	}
	waitFor(t, 2*time.Second, func() bool {
		return countExecutionResults(engine, start.ExecID) == 1
	}, "one timeout result round")
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "迟到的成功", ""); err != nil {
		t.Fatalf("late CompleteExternalExecute failed: %v", err)
	}
	time.Sleep(3 * engine.batchWindow)
	if got := countExecutionResults(engine, start.ExecID); got != 1 {
		t.Fatalf("result count after late callback = %d, want exactly one", got)
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatalf("ExecutionSessionStatus failed: %v", err)
	}
	if rec.Status != "failed" || len(rec.Runs) == 0 || rec.Runs[len(rec.Runs)-1].Status != "failed" {
		t.Fatalf("watchdog did not close the session lease: %#v", rec)
	}
}

func TestExternalExecutionHeartbeatExpiryClosesRunningSession(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.executionProcessLeaseTimeout = 40 * time.Millisecond
	engine.executionWatchdogGrace = 0
	engine.executionProcessKiller = func(int) error { return nil }
	engine.executionProcessAlive = func(int) bool { return false }

	start, err := engine.BeginExternalExecute(itemID, "续租中断的任务")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{
		ExecID: start.ExecID, DeadlineAt: start.DeadlineAt,
		Complete: ExternalExecuteCompleteOptions{
			Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
			AgentWorkDir: start.AgentWorkDir, Ephemeral: start.Ephemeral,
		},
	}); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 2*time.Second, func() bool {
		return countExecutionResults(engine, start.ExecID) == 1
	}, "heartbeat expiry result round")
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "failed" || len(rec.Runs) == 0 {
		t.Fatalf("execution session did not fail after heartbeat expiry: %#v", rec)
	}
	lastRun := rec.Runs[len(rec.Runs)-1]
	if !strings.Contains(lastRun.Error, "heartbeat expired") {
		t.Fatalf("execution run error = %q, want heartbeat expiry", lastRun.Error)
	}
	if !engine.ExternalExecuteFinished(itemID, start.ExecID) {
		t.Fatal("bridge did not fence late lease renewal after heartbeat expiry")
	}
	// Completion durably creates and asynchronously processes a result Round.
	// Join that worker before TempDir cleanup so its final state write cannot
	// race os.RemoveAll and produce a spurious "directory not empty" failure.
	waitFor(t, 2*time.Second, func() bool {
		_, activeTurns := engine.Health()
		engine.mu.Lock()
		workers := make([]*subWorker, 0, len(engine.workers))
		for _, worker := range engine.workers {
			workers = append(workers, worker)
		}
		engine.mu.Unlock()
		if activeTurns != 0 {
			return false
		}
		for _, worker := range workers {
			worker.mu.Lock()
			busy := len(worker.running) != 0 || len(worker.waiting) != 0
			worker.mu.Unlock()
			if busy {
				return false
			}
		}
		return true
	}, "heartbeat expiry result worker shutdown")
}

func TestStaleExecutionWatchdogCannotClaimRenewedLease(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.executionProcessLeaseTimeout = time.Minute
	agentCfg := engine.cfg.Agents["execution"]
	agentCfg.Options = map[string]any{"timeout_mins": 0.001}
	engine.cfg.Agents["execution"] = agentCfg
	start, err := engine.BeginExternalExecute(itemID, "持续续租的任务")
	if err != nil {
		t.Fatal(err)
	}
	if !start.DeadlineAt.IsZero() {
		t.Fatal("legacy timeout_mins created a task deadline")
	}
	register := func() {
		if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{
			ExecID: start.ExecID, DeadlineAt: start.DeadlineAt,
			Complete: ExternalExecuteCompleteOptions{
				Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
				AgentWorkDir: start.AgentWorkDir, Ephemeral: start.Ephemeral,
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	register()
	engine.mu.Lock()
	staleProc := engine.executionProcesses[start.ExecID]
	staleGeneration := staleProc.watchdogGeneration
	engine.mu.Unlock()
	register()

	engine.timeoutExternalExecute(start.ExecID, staleProc, staleGeneration)
	item := engine.store.Item(itemID)
	if item == nil || !activeExecutionContains(item.ActiveExecIDs, start.ExecID) {
		t.Fatalf("stale watchdog claimed renewed execution: %#v", item)
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range rec.Runs {
		if !run.DeadlineAt.IsZero() {
			t.Fatal("persisted task deadline")
		}
	}
	if rec.Status != "running" {
		t.Fatalf("session status after stale watchdog = %s, want running", rec.Status)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "完成", ""); err != nil {
		t.Fatal(err)
	}
}

func TestExternalExecutionLeaseTimesOutWithoutProcessRegistration(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	w := engine.workerFor(engine.cfg.Subscriptions[0])
	w.mu.Lock()
	w.running["test-blocker"] = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.running, "test-blocker")
		w.waiting = nil
		w.mu.Unlock()
	}()
	engine.executionWatchdogGrace = 0
	engine.executionProcessLeaseTimeout = 60 * time.Millisecond

	start, err := engine.BeginExternalExecute(itemID, "启动后未能注册进程")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		return countExecutionResults(engine, start.ExecID) == 1
	}, "pid-less execution lease to time out")
	resultRoundID := executionResultRoundID(engine.cfg.Subscriptions[0].ID, start.ExecID)
	waitFor(t, time.Second, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, itemID := range w.waiting {
			if itemID == resultRoundID {
				return true
			}
		}
		return false
	}, "pid-less timeout result round activation")
	item := engine.store.Item(itemID)
	if item.AsyncExec || len(item.ActiveExecIDs) != 0 {
		t.Fatalf("timed out lease remains active: %+v", item)
	}
}

func TestExecutionTimeoutRetriesDurableCompletion(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	w := engine.workerFor(engine.cfg.Subscriptions[0])
	w.mu.Lock()
	w.running["test-blocker"] = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.running, "test-blocker")
		w.waiting = nil
		w.mu.Unlock()
	}()
	engine.executionWatchdogGrace = 0
	engine.executionCompletionRetry = 20 * time.Millisecond
	engine.executionProcessLeaseTimeout = 60 * time.Millisecond

	start, err := engine.BeginExternalExecute(itemID, "超时落盘暂时失败")
	if err != nil {
		t.Fatal(err)
	}
	engine.store.SetFaultPersist(func() error { return fmt.Errorf("injected persist failure") })
	time.Sleep(120 * time.Millisecond)
	engine.store.SetFaultPersist(nil)
	waitFor(t, 2*time.Second, func() bool {
		return countExecutionResults(engine, start.ExecID) == 1
	}, "timeout completion retry")
	resultRoundID := executionResultRoundID(engine.cfg.Subscriptions[0].ID, start.ExecID)
	waitFor(t, time.Second, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, itemID := range w.waiting {
			if itemID == resultRoundID {
				return true
			}
		}
		return false
	}, "timeout result round activation")
	if got := countExecutionResults(engine, start.ExecID); got != 1 {
		t.Fatalf("timeout result count = %d, want 1", got)
	}
}

func TestInterruptExecutionSessionEscalatesToForceKill(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	softKilled := make(chan int, 1)
	forceKilled := make(chan int, 1)
	var alive atomic.Bool
	alive.Store(true)
	engine.executionProcessKiller = func(pid int) error {
		softKilled <- pid
		return nil
	}
	engine.executionProcessForceKiller = func(pid int) error {
		forceKilled <- pid
		alive.Store(false)
		return nil
	}
	engine.executionProcessAlive = func(int) bool { return alive.Load() }
	engine.executionForceKillGrace = 10 * time.Millisecond
	start, err := engine.BeginExternalExecute(itemID, "忽略软中断的任务")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{
		ExecID: start.ExecID,
		Complete: ExternalExecuteCompleteOptions{
			Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
			AgentWorkDir: start.AgentWorkDir,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.InterruptExecutionSession(start.SessionID); err != nil {
		t.Fatal(err)
	}
	select {
	case pid := <-softKilled:
		if pid != 4242 {
			t.Fatalf("soft-killed pid = %d", pid)
		}
	case <-time.After(time.Second):
		t.Fatal("soft interrupt was not sent")
	}
	select {
	case pid := <-forceKilled:
		if pid != 4242 {
			t.Fatalf("force-killed pid = %d", pid)
		}
	case <-time.After(time.Second):
		t.Fatal("stubborn execution was not force-killed")
	}
}

func TestInterruptExecutionSessionDoesNotReleaseLeaseWhenProcessSurvives(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.executionProcessKiller = func(int) error { return nil }
	engine.executionProcessForceKiller = func(int) error { return fmt.Errorf("kill denied") }
	engine.executionProcessAlive = func(int) bool { return true }
	engine.executionForceKillGrace = 0
	start, err := engine.BeginExternalExecute(itemID, "无法终止就不能假装已切换")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RegisterExternalExecuteProcess(itemID, 4242, ExternalExecuteProcessOptions{
		ExecID: start.ExecID,
		Complete: ExternalExecuteCompleteOptions{
			Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
			AgentWorkDir: start.AgentWorkDir,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.InterruptExecutionSession(start.SessionID); err == nil || !strings.Contains(err.Error(), "force-kill") {
		t.Fatalf("interrupt error = %v, want force-kill failure", err)
	}
	engine.mu.Lock()
	_, registered := engine.executionProcesses[start.ExecID]
	_, completed := engine.completedExternalExecs[start.ExecID]
	engine.mu.Unlock()
	if !registered || completed {
		t.Fatalf("failed interrupt released execution lease: registered=%v completed=%v", registered, completed)
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "running" {
		t.Fatalf("session status = %q, want running after failed physical stop", rec.Status)
	}
	engine.ClearExternalExecuteProcess(itemID, start.ExecID)
}

func TestExternalExecutionProcessesAreIsolatedByExecID(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.SetBatchWindow(time.Hour)
	first, err := engine.BeginExternalExecute(itemID, "任务 A")
	if err != nil {
		t.Fatalf("BeginExternalExecute A failed: %v", err)
	}
	second, err := engine.BeginExternalExecute(itemID, "任务 B")
	if err != nil {
		t.Fatalf("BeginExternalExecute B failed: %v", err)
	}
	deadline := time.Now().Add(time.Hour)
	for index, start := range []*ExternalExecuteStart{first, second} {
		if err := engine.RegisterExternalExecuteProcess(itemID, 5000+index, ExternalExecuteProcessOptions{
			ExecID: start.ExecID, DeadlineAt: deadline,
		}); err != nil {
			t.Fatalf("register process %d: %v", index, err)
		}
	}
	if err := engine.CompleteExternalExecute(itemID, first.ExecID, "A 完成", ""); err != nil {
		t.Fatalf("complete A: %v", err)
	}
	item := engine.store.Item(itemID)
	if !item.AsyncExec || !reflect.DeepEqual(item.ActiveExecIDs, []string{second.ExecID}) {
		t.Fatalf("A completion disturbed B: async=%v active=%#v", item.AsyncExec, item.ActiveExecIDs)
	}
	engine.mu.Lock()
	_, firstRegistered := engine.executionProcesses[first.ExecID]
	_, secondRegistered := engine.executionProcesses[second.ExecID]
	engine.mu.Unlock()
	if firstRegistered || !secondRegistered {
		t.Fatalf("process registry after A completion: first=%v second=%v", firstRegistered, secondRegistered)
	}
	if err := engine.CompleteExternalExecute(itemID, second.ExecID, "B 完成", ""); err != nil {
		t.Fatalf("complete B: %v", err)
	}
	item = engine.store.Item(itemID)
	if item.AsyncExec || len(item.ActiveExecIDs) != 0 {
		t.Fatalf("all completions should release item: async=%v active=%#v", item.AsyncExec, item.ActiveExecIDs)
	}
}

func TestRecoverStaleExecutionClosesRegistryAndQueuesFailure(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	start, err := engine.BeginExternalExecute(itemID, "重启时仍在运行")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if recovered := engine.RecoverStaleRounds(context.Background()); recovered != 1 {
		t.Fatalf("RecoverStaleRounds = %d, want 1", recovered)
	}
	item := engine.store.Item(itemID)
	if item.AsyncExec || len(item.ActiveExecIDs) != 0 || item.Status != StatusFailed {
		t.Fatalf("recovered item = %#v", item)
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatalf("ExecutionSessionStatus failed: %v", err)
	}
	if rec.Status != "failed" || rec.Runs[len(rec.Runs)-1].Status != "failed" {
		t.Fatalf("recovered execution registry = %#v", rec)
	}
	waitFor(t, 2*time.Second, func() bool {
		return countExecutionResults(engine, start.ExecID) == 1
	}, "restart failure result round")
}

func countExecutionResults(engine *Engine, execID string) int {
	count := 0
	for _, item := range engine.store.ListInbox() {
		for _, result := range item.ExecResults {
			if result.ExecID == execID {
				count++
			}
		}
	}
	return count
}

func TestFailEmitsFailedEventAndNotification(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.cfg.Notifications = dingconfig.NotificationsConfig{
		Enabled: true,
		Failed:  true,
	}
	var events []string
	engine.SetBroadcast(func(event string, payload any) {
		events = append(events, event)
	})

	err := engine.fail(itemID, fmt.Errorf("agent config %q not found", "codex"))
	if err == nil {
		t.Fatal("expected fail to return the original error")
	}
	item := engine.store.Item(itemID)
	if item.Status != StatusFailed {
		t.Fatalf("item status = %s, want failed", item.Status)
	}

	if !containsString(events, "inbox_failed") {
		t.Fatalf("expected inbox_failed event, got %v", events)
	}
	if !containsString(events, "browser_notification") {
		t.Fatalf("expected browser_notification event, got %v", events)
	}
}

func TestCompleteExternalExecuteErrorNotifies(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.cfg.Notifications = dingconfig.NotificationsConfig{
		Enabled: true,
		Failed:  true,
	}
	var events []string
	var eventsMu sync.Mutex
	engine.SetBroadcast(func(event string, payload any) {
		eventsMu.Lock()
		defer eventsMu.Unlock()
		events = append(events, event)
	})

	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "", `agent config "codex" not found`, ExternalExecuteCompleteOptions{
		Workspace: start.Workspace,
		SessionID: start.SessionID,
		Name:      start.Name,
	}); err != nil {
		t.Fatalf("CompleteExternalExecute failed: %v", err)
	}

	eventsMu.Lock()
	gotEvents := append([]string(nil), events...)
	eventsMu.Unlock()
	if !containsString(gotEvents, "execution_completed") {
		t.Fatalf("expected execution_completed event, got %v", gotEvents)
	}
	if !containsString(gotEvents, "browser_notification") {
		t.Fatalf("expected browser_notification event, got %v", gotEvents)
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatalf("ExecutionSessionStatus failed: %v", err)
	}
	if rec.Status != "failed" {
		t.Fatalf("execution session status = %s, want failed", rec.Status)
	}
}

func TestBeginExternalExecuteMissingAgentDoesNotCreateRunningSession(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	sub := engine.cfg.Subscriptions[0]
	// Use a deliberately unregistered type. The opt-in production Codex replay
	// test links the real codex adapter into this test binary, so "codex" is no
	// longer a valid stand-in for a missing agent.
	sub.ExecutionAgent = "missing-test-agent"
	engine.cfg.Subscriptions[0] = sub

	_, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "缺失 agent 配置",
	})
	if err == nil {
		t.Fatal("expected missing agent config error")
	}
	if !strings.Contains(err.Error(), `agent config "missing-test-agent" not found`) {
		t.Fatalf("unexpected error: %v", err)
	}
	if views := engine.listExecutionSessionViews(); len(views) != 0 {
		t.Fatalf("missing agent config should not create registry sessions: %+v", views)
	}
	item := engine.store.Item(itemID)
	if item.AsyncExec {
		t.Fatal("missing agent config should not mark item as async execution")
	}
}

func TestExecutionAgentMayReferenceRegisteredAgentType(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	agentType := engine.cfg.Agents["execution"].Type
	execTemplate := engine.cfg.Agents["execution"]
	execTemplate.PermissionMode = "type-switch-template"
	engine.cfg.Agents["execution"] = execTemplate
	sub := engine.cfg.Subscriptions[0]
	sub.ExecutionAgent = agentType
	engine.cfg.Subscriptions[0] = sub

	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if start.Agent.Type != agentType {
		t.Fatalf("execution agent type = %q, want %q", start.Agent.Type, agentType)
	}
	if start.Agent.PermissionMode != "type-switch-template" {
		t.Fatalf("execution agent did not inherit execution template: %+v", start.Agent)
	}
}

func TestProcessRoundAllowsProxyAgentToReferenceRegisteredAgentType(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	agentType := engine.cfg.Agents["subscription_proxy"].Type
	proxyTemplate := engine.cfg.Agents["subscription_proxy"]
	proxyTemplate.PermissionMode = "proxy-template"
	engine.cfg.Agents["subscription_proxy"] = proxyTemplate
	sub.ProxyAgent = agentType
	engine.cfg.Subscriptions[0] = sub

	if err := engine.ProcessRound(context.Background(), sub, itemID); err != nil {
		t.Fatalf("ProcessRound failed: %v", err)
	}
	item := engine.store.Item(itemID)
	if item == nil {
		t.Fatalf("item %q not found", itemID)
	}
	if item.Status != StatusIgnored {
		t.Fatalf("item status = %s, want ignored", item.Status)
	}
}

func TestProcessRoundAppliesSubscriptionProxyModelOverride(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	agentType := fmt.Sprintf("stub-proxy-model-%d", time.Now().UnixNano())
	capturedModel := ""
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		capturedModel, _ = opts["model"].(string)
		return &stubAgent{behaviors: []stubBehavior{{
			respond: func(prompt string) string {
				if id := extractTestItemID(prompt, engine); id != "" {
					_ = engine.InternalIgnore(id, "测试忽略")
				}
				return "ignored"
			},
		}}}, nil
	})
	engine.cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{
		Type:  agentType,
		Model: "template-model",
	}
	sub.ProxyAgent = "subscription_proxy"
	sub.Proxy = dingconfig.AgentConfig{Model: "subscription-proxy-model"}
	engine.cfg.Subscriptions[0] = sub

	if err := engine.ProcessRound(context.Background(), sub, itemID); err != nil {
		t.Fatalf("ProcessRound failed: %v", err)
	}
	if capturedModel != "subscription-proxy-model" {
		t.Fatalf("proxy model = %q, want subscription override", capturedModel)
	}
}

func TestProcessRoundAppliesSubscriptionProxyWorkDirOverride(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	workspace := t.TempDir()
	agentType := fmt.Sprintf("stub-proxy-workdir-%d", time.Now().UnixNano())
	capturedWorkDir := ""
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		capturedWorkDir, _ = opts["work_dir"].(string)
		return &stubAgent{behaviors: []stubBehavior{{
			respond: func(prompt string) string {
				if id := extractTestItemID(prompt, engine); id != "" {
					_ = engine.InternalIgnore(id, "测试忽略")
				}
				return "ignored"
			},
		}}}, nil
	})
	engine.cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
	sub.ProxyAgent = "subscription_proxy"
	sub.Proxy = dingconfig.AgentConfig{WorkDir: workspace}
	engine.cfg.Subscriptions[0] = sub

	if err := engine.ProcessRound(context.Background(), sub, itemID); err != nil {
		t.Fatalf("ProcessRound failed: %v", err)
	}
	if capturedWorkDir != workspace {
		t.Fatalf("proxy work_dir = %q, want subscription override %q", capturedWorkDir, workspace)
	}
}

func TestProcessRoundUsesDefaultProxyWorkDirWhenNoOverride(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	agentType := fmt.Sprintf("stub-proxy-default-workdir-%d", time.Now().UnixNano())
	capturedWorkDir := ""
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		capturedWorkDir, _ = opts["work_dir"].(string)
		return &stubAgent{behaviors: []stubBehavior{{
			respond: func(prompt string) string {
				if id := extractTestItemID(prompt, engine); id != "" {
					_ = engine.InternalIgnore(id, "测试忽略")
				}
				return "ignored"
			},
		}}}, nil
	})
	engine.cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
	sub.ProxyAgent = "subscription_proxy"
	engine.cfg.Subscriptions[0] = sub

	if err := engine.ProcessRound(context.Background(), sub, itemID); err != nil {
		t.Fatalf("ProcessRound failed: %v", err)
	}
	want := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	if capturedWorkDir != want {
		t.Fatalf("proxy work_dir = %q, want default %q", capturedWorkDir, want)
	}
}

func TestProcessRoundIgnoresGlobalSubscriptionProxyWorkDir(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	globalWorkDir := t.TempDir()
	agentType := fmt.Sprintf("stub-proxy-ignore-global-workdir-%d", time.Now().UnixNano())
	capturedWorkDir := ""
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		capturedWorkDir, _ = opts["work_dir"].(string)
		return &stubAgent{behaviors: []stubBehavior{{
			respond: func(prompt string) string {
				if id := extractTestItemID(prompt, engine); id != "" {
					_ = engine.InternalIgnore(id, "测试忽略")
				}
				return "ignored"
			},
		}}}, nil
	})
	engine.cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{
		Type:    agentType,
		WorkDir: globalWorkDir,
	}
	sub.ProxyAgent = "subscription_proxy"
	engine.cfg.Subscriptions[0] = sub

	if err := engine.ProcessRound(context.Background(), sub, itemID); err != nil {
		t.Fatalf("ProcessRound failed: %v", err)
	}
	want := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	if capturedWorkDir != want {
		t.Fatalf("proxy work_dir = %q, want default %q; global work_dir should be ignored", capturedWorkDir, want)
	}
}

func TestBeginExternalExecuteAppliesPartialSubscriptionExecutionOverride(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	repoDir := filepath.Join(t.TempDir(), "repo")
	execTemplate := engine.cfg.Agents["execution"]
	execTemplate.Model = "template-model"
	execTemplate.PermissionMode = "auto"
	engine.cfg.Agents["execution"] = execTemplate
	sub.Execution = dingconfig.AgentConfig{
		WorkDir: repoDir,
		Model:   "subscription-exec-model",
	}
	engine.cfg.Subscriptions[0] = sub

	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if start.Agent.Type != execTemplate.Type {
		t.Fatalf("execution type = %q, want template type %q", start.Agent.Type, execTemplate.Type)
	}
	if start.Agent.Model != "subscription-exec-model" {
		t.Fatalf("execution model = %q, want subscription override", start.Agent.Model)
	}
	if start.Agent.WorkDir != repoDir {
		t.Fatalf("execution work_dir = %q, want subscription repo %q", start.Agent.WorkDir, repoDir)
	}
	if start.Agent.PermissionMode != "auto" {
		t.Fatalf("execution permission_mode = %q, want inherited template", start.Agent.PermissionMode)
	}
}

func TestCompleteExternalExecuteNeverAutoSends(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)

	start, err := engine.BeginExternalExecute(itemID, "跑测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "测试通过", ""); err != nil {
		t.Fatalf("CompleteExternalExecute failed: %v", err)
	}

	// 新设计：执行结果创建新 round，proxy 处理但不自动发送
	waitFor(t, 2*time.Second, func() bool {
		items := engine.store.ListInbox()
		for _, it := range items {
			if len(it.ExecResults) > 0 && it.ExecResults[0].Result == "测试通过" {
				return true
			}
		}
		return false
	}, "new round with execution result created")

	// 检查新 round 没有被自动发送
	for _, it := range engine.store.ListInbox() {
		if len(it.ExecResults) > 0 && it.ExecResults[0].Result == "测试通过" {
			if it.Status == StatusSent {
				t.Fatalf("execution must never auto-send; got StatusSent on new round")
			}
			if it.ReplyDraft != "" {
				// proxy 可能生成了草稿，但不能自动发送
			}
			return
		}
	}
	t.Fatal("expected new round with execution result")
}

func TestInternalExecuteNeverAutoSends(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)

	status, err := engine.InternalExecute(context.Background(), itemID, "帮我跑个测试")
	if err != nil {
		t.Fatalf("InternalExecute failed: %v", err)
	}
	if status != "executing" {
		t.Fatalf("expected status 'executing', got %q", status)
	}

	// 新设计：InternalExecute 完成后注入为新事件，由 flush 创建新 round
	waitFor(t, 3*time.Second, func() bool {
		items := engine.store.ListInbox()
		for _, it := range items {
			if len(it.ExecResults) > 0 {
				return true
			}
		}
		return false
	}, "execution goroutine to complete and new round created")

	// 检查新 round 没有被自动发送
	for _, it := range engine.store.ListInbox() {
		if len(it.ExecResults) > 0 {
			if it.Status == StatusSent {
				t.Fatal("InternalExecute must never auto-send; got StatusSent on new round")
			}
			return
		}
	}
	t.Fatal("expected new round with execution result")
}

func TestInternalExecuteProviderInterruptionFailsWithoutEmptyDraft(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	agentType := fmt.Sprintf("stub-internal-provider-interrupted-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return &stubAgent{behaviors: []stubBehavior{{
			events: []agentruntime.Event{{
				Type:     agentruntime.EventError,
				Error:    errors.New("provider interrupted turn"),
				Metadata: map[string]any{"turn_status": "interrupted"},
			}},
		}}}, nil
	})
	engine.cfg.Agents["execution"] = dingconfig.AgentConfig{Type: agentType}

	if _, err := engine.InternalExecute(context.Background(), itemID, "帮我跑个测试"); err != nil {
		t.Fatalf("InternalExecute failed: %v", err)
	}

	waitFor(t, 3*time.Second, func() bool {
		return engine.store.Item(itemID).Status == StatusFailed
	}, "provider interruption to fail the legacy execution")

	item := engine.store.Item(itemID)
	if item.ReplyDraft != "" {
		t.Fatalf("ReplyDraft = %q, want empty non-sendable failure", item.ReplyDraft)
	}
	if item.Error == "" {
		t.Fatal("provider interruption failure must include an explanation")
	}
	if item.AsyncExec {
		t.Fatal("AsyncExec remained true after provider interruption")
	}
}

func TestExecutionPolicyDisabledRejectsInternalAndExternalExecute(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.cfg.Subscriptions[0].ExecutionPolicy = dingconfig.ExecutionPolicyDisabled

	if _, err := engine.BeginExternalExecute(itemID, "跑测试"); err == nil || !strings.Contains(err.Error(), "execution_policy") {
		t.Fatalf("BeginExternalExecute() error = %v, want execution_policy rejection", err)
	}
	if _, err := engine.InternalExecute(context.Background(), itemID, "跑测试"); err == nil || !strings.Contains(err.Error(), "execution_policy") {
		t.Fatalf("InternalExecute() error = %v, want execution_policy rejection", err)
	}
}

func TestBeginExternalExecuteUsesSubscriptionExecutionWorkDir(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}

	proxyDir := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	execWorkspace := ExecutionWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	execDir := filepath.Join(execWorkspace, start.SessionID)
	execMemoryDir := filepath.Join(execDir, "memory")

	if start.Agent.WorkDir != execDir {
		t.Fatalf("execution work_dir = %q, want %q", start.Agent.WorkDir, execDir)
	}
	if start.Agent.WorkDir == proxyDir {
		t.Fatalf("execution work_dir should not reuse proxy work_dir %q", proxyDir)
	}
	if filepath.Dir(start.Agent.WorkDir) != execWorkspace {
		t.Fatalf("execution session should be directly under workspace %q, got %q", execWorkspace, start.Agent.WorkDir)
	}
	if _, err := os.Stat(execMemoryDir); os.IsNotExist(err) {
		t.Fatalf("execution memory directory should exist at %s", execMemoryDir)
	}
	if !strings.Contains(start.Agent.SystemPrompt, execMemoryDir) {
		t.Fatalf("execution system prompt missing memory dir %q: %s", execMemoryDir, start.Agent.SystemPrompt)
	}
	if !strings.Contains(start.Prompt, execMemoryDir) {
		t.Fatalf("execution task prompt missing memory dir %q: %s", execMemoryDir, start.Prompt)
	}
	if strings.Contains(start.Agent.SystemPrompt, filepath.Join(proxyDir, "memory")) {
		t.Fatalf("execution system prompt should not mention proxy memory: %s", start.Agent.SystemPrompt)
	}
}

func TestBeginExternalExecutePreservesSubscriptionExecutionOverride(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	repoDir := filepath.Join(t.TempDir(), "repo")
	sub := engine.cfg.Subscriptions[0]
	sub.Execution = dingconfig.AgentConfig{
		Type:           "custom-exec",
		WorkDir:        repoDir,
		PermissionMode: "plan",
		SystemPrompt:   "custom execution base prompt",
		Model:          "exec-model",
		Options:        map[string]any{"effort": "high"},
	}
	engine.cfg.Subscriptions[0] = sub

	start, err := engine.BeginExternalExecute(itemID, "跑 bridge 测试")
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}

	defaultWorkspace := ExecutionWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	wantWorkspace := filepath.Join(engine.cfg.Runtime.DataDir, "execution-workspaces", executionWorkspaceNameForAgentWorkDir(repoDir))
	sessionDir := filepath.Join(wantWorkspace, start.SessionID)
	if start.Agent.Type != "custom-exec" {
		t.Fatalf("execution type = %q, want custom-exec", start.Agent.Type)
	}
	if start.Workspace != wantWorkspace {
		t.Fatalf("execution workspace = %q, want %q", start.Workspace, wantWorkspace)
	}
	if start.AgentWorkDir != repoDir {
		t.Fatalf("agent work_dir metadata = %q, want configured repo %q", start.AgentWorkDir, repoDir)
	}
	if start.Agent.WorkDir != repoDir {
		t.Fatalf("execution agent cwd = %q, want configured repo %q", start.Agent.WorkDir, repoDir)
	}
	if start.Workspace == defaultWorkspace {
		t.Fatalf("configured execution work_dir should not use default %q", defaultWorkspace)
	}
	if start.Agent.PermissionMode != "plan" || start.Agent.Model != "exec-model" {
		t.Fatalf("execution mode/model not preserved: %+v", start.Agent)
	}
	if start.Agent.Options["effort"] != "high" {
		t.Fatalf("execution options not preserved: %+v", start.Agent.Options)
	}
	if !strings.Contains(start.Agent.SystemPrompt, "custom execution base prompt") {
		t.Fatalf("execution system prompt should include custom base prompt: %s", start.Agent.SystemPrompt)
	}
	if !strings.Contains(start.Prompt, filepath.Join(sessionDir, "memory")) {
		t.Fatalf("execution task prompt should mention session memory: %s", start.Prompt)
	}

	sessions := engine.ListExecutionSessions()
	var listed *ExecutionSessionInfo
	for i := range sessions {
		if sessions[i].SessionID == start.SessionID {
			listed = &sessions[i]
			break
		}
	}
	if listed == nil {
		t.Fatalf("ListExecutionSessions missing session %q: %+v", start.SessionID, sessions)
	}
	if listed.AgentWorkDir != repoDir {
		t.Fatalf("listed agent_work_dir = %q, want %q", listed.AgentWorkDir, repoDir)
	}
	if listed.AgentType != "custom-exec" {
		t.Fatalf("listed agent_type = %q, want custom-exec", listed.AgentType)
	}
	if !containsString(listed.Subscriptions, sub.ID) {
		t.Fatalf("listed subscriptions = %v, want %q", listed.Subscriptions, sub.ID)
	}
	if listed.LastEventAt == "" {
		t.Fatalf("listed last_event_at should be set: %+v", listed)
	}
	if listed.LastUsedItemID != itemID {
		t.Fatalf("listed last_used_item_id = %q, want %q", listed.LastUsedItemID, itemID)
	}

	current := engine.ExecutionSessionForSubscription(sub.ID)
	if current == nil {
		t.Fatal("ExecutionSessionForSubscription returned nil")
	}
	if current.AgentWorkDir != repoDir {
		t.Fatalf("current agent_work_dir = %q, want %q", current.AgentWorkDir, repoDir)
	}
	if current.AgentType != "custom-exec" {
		t.Fatalf("current agent_type = %q, want custom-exec", current.AgentType)
	}
}

func TestBeginExternalExecuteCreatesNamedSessionRegistry(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	start, err := engine.BeginExternalExecute(itemID, "查看最近错误日志", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "排查登录超时",
	})
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if start.SessionID == "" {
		t.Fatal("expected generated session id")
	}
	if start.Name != "排查登录超时" {
		t.Fatalf("name = %q", start.Name)
	}
	if filepath.Dir(start.Agent.WorkDir) != start.Workspace {
		t.Fatalf("session workdir should be directly under workspace: workspace=%q workdir=%q", start.Workspace, start.Agent.WorkDir)
	}

	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatalf("ExecutionSessionStatus failed: %v", err)
	}
	if rec.Status != "running" || rec.CurrentTask != "查看最近错误日志" {
		t.Fatalf("unexpected record status/current task: %+v", rec)
	}
	if rec.AgentType != start.Agent.Type {
		t.Fatalf("record agent_type = %q, want %q", rec.AgentType, start.Agent.Type)
	}
	if len(rec.Runs) != 1 || rec.Runs[0].ExecID != start.ExecID {
		t.Fatalf("unexpected runs: %+v", rec.Runs)
	}

	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "发现登录超时来自 upstream 504", "", ExternalExecuteCompleteOptions{
		Workspace:              start.Workspace,
		SessionID:              start.SessionID,
		Name:                   start.Name,
		AgentSessionID:         "claude-session-1",
		PromptDeliveryContract: start.PromptDeliveryContract,
	}); err != nil {
		t.Fatalf("CompleteExternalExecute failed: %v", err)
	}
	rec, err = engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatalf("ExecutionSessionStatus after complete failed: %v", err)
	}
	if rec.Status != "idle" || rec.CurrentTask != "" {
		t.Fatalf("record should be idle after completion: %+v", rec)
	}
	if rec.AgentSessionID != "claude-session-1" {
		t.Fatalf("agent session id not recorded: %+v", rec)
	}
	if !strings.Contains(rec.Summary, "查看最近错误日志") || !strings.Contains(rec.Summary, "upstream 504") {
		t.Fatalf("summary not generated from task/result: %q", rec.Summary)
	}
}

func TestBeginExternalExecuteExistingSessionKeepsBoundAgentType(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.pollMu.Lock()
	cfg := engine.cfg.Agents["execution"]
	cfg.Type = "agent-a"
	engine.cfg.Agents["execution"] = cfg
	engine.pollMu.Unlock()

	start, err := engine.BeginExternalExecute(itemID, "建立上下文", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "绑定 agent 类型",
	})
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "done", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace,
		SessionID: start.SessionID,
		Name:      start.Name,
	}); err != nil {
		t.Fatalf("CompleteExternalExecute failed: %v", err)
	}

	engine.pollMu.Lock()
	cfg = engine.cfg.Agents["execution"]
	cfg.Type = "agent-b"
	cfg.Model = "wrong-model"
	cfg.Options = map[string]any{"provider": "wrong-provider"}
	engine.cfg.Agents["execution"] = cfg
	engine.pollMu.Unlock()

	next := newRoundItem(sub, []platformapi.Message{testMessage("m-next", "继续上下文")}, nil)
	if err := engine.store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}
	resumed, err := engine.BeginExternalExecute(next.ID, "继续上下文", ExecutionStartOptions{
		Mode:      ExecutionStartExisting,
		SessionID: start.SessionID,
	})
	if err != nil {
		t.Fatalf("BeginExternalExecute existing failed: %v", err)
	}
	if resumed.Agent.Type != "agent-a" {
		t.Fatalf("resumed agent type = %q, want bound type agent-a", resumed.Agent.Type)
	}
}

func TestBeginExternalExecuteExistingSessionMustExistAndBeIdle(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	_, err := engine.BeginExternalExecute(itemID, "继续", ExecutionStartOptions{
		Mode:      ExecutionStartExisting,
		SessionID: "missing-session",
	})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected missing session error, got %v", err)
	}

	start, err := engine.BeginExternalExecute(itemID, "先跑一个任务", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "运行中任务",
	})
	if err != nil {
		t.Fatalf("BeginExternalExecute failed: %v", err)
	}
	_, err = engine.BeginExternalExecute(itemID, "复用运行中任务", ExecutionStartOptions{
		Mode:      ExecutionStartExisting,
		SessionID: start.SessionID,
	})
	if err == nil || !strings.Contains(err.Error(), "--fork") {
		t.Fatalf("expected running session error with fork hint, got %v", err)
	}
}

func TestBeginExternalExecuteExistingSessionIsSingleflight(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	start, err := engine.BeginExternalExecute(itemID, "建立上下文", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "并发复用",
	})
	if err != nil {
		t.Fatalf("BeginExternalExecute create failed: %v", err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "done", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace,
		SessionID: start.SessionID,
		Name:      start.Name,
	}); err != nil {
		t.Fatalf("CompleteExternalExecute failed: %v", err)
	}
	next := newRoundItem(sub, []platformapi.Message{testMessage("m-next", "并发继续")}, nil)
	if err := engine.store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}

	const callers = 16
	ready := make(chan struct{})
	results := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ready
			_, err := engine.BeginExternalExecute(next.ID, "并发继续", ExecutionStartOptions{
				Mode:      ExecutionStartExisting,
				SessionID: start.SessionID,
			})
			results <- err
		}()
	}
	close(ready)
	wg.Wait()
	close(results)

	succeeded := 0
	for err := range results {
		if err == nil {
			succeeded++
			continue
		}
		if !strings.Contains(err.Error(), "is running") {
			t.Fatalf("unexpected concurrent start error: %v", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("successful concurrent starts = %d, want exactly 1", succeeded)
	}
}

func TestStaleExecutionCompletionDoesNotReleaseNewRun(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	first, err := engine.BeginExternalExecute(itemID, "第一轮", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "防旧回调",
	})
	if err != nil {
		t.Fatalf("create first run: %v", err)
	}
	firstOpts := ExternalExecuteCompleteOptions{
		Workspace: first.Workspace,
		SessionID: first.SessionID,
		Name:      first.Name,
	}
	if err := engine.CompleteExternalExecute(itemID, first.ExecID, "first done", "", firstOpts); err != nil {
		t.Fatalf("complete first run: %v", err)
	}

	next := newRoundItem(sub, []platformapi.Message{testMessage("m-next", "第二轮")}, nil)
	if err := engine.store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}
	second, err := engine.BeginExternalExecute(next.ID, "第二轮", ExecutionStartOptions{
		Mode:      ExecutionStartExisting,
		SessionID: first.SessionID,
	})
	if err != nil {
		t.Fatalf("start second run: %v", err)
	}
	if err := engine.CompleteExternalExecute(itemID, first.ExecID, "duplicate old callback", "", firstOpts); err != nil {
		t.Fatalf("duplicate first completion: %v", err)
	}

	rec, err := engine.ExecutionSessionStatus(first.SessionID)
	if err != nil {
		t.Fatalf("ExecutionSessionStatus: %v", err)
	}
	if rec.Status != "running" || rec.CurrentTask != "第二轮" {
		t.Fatalf("stale completion released active run: %+v", rec)
	}
	if _, err := engine.BeginExternalExecute(next.ID, "第三轮", ExecutionStartOptions{
		Mode:      ExecutionStartExisting,
		SessionID: first.SessionID,
	}); err == nil || !strings.Contains(err.Error(), "is running") {
		t.Fatalf("third run error = %v, want running conflict for %s", err, second.ExecID)
	}
}

func TestBeginExternalExecuteForkRequiresNameAndUsesSourceAgentSession(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	cfg := engine.cfg.Agents["execution"]
	cfg.Type = "agent-a"
	engine.cfg.Agents["execution"] = cfg

	source, err := engine.BeginExternalExecute(itemID, "建立上下文", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "源任务",
	})
	if err != nil {
		t.Fatalf("BeginExternalExecute source failed: %v", err)
	}
	if source.Agent.Type != "agent-a" {
		t.Fatalf("source agent type = %q, want agent-a", source.Agent.Type)
	}
	if err := engine.recordExecutionAgentSessionID(source.Workspace, source.SessionID, source.ExecID, source.PromptDeliveryContract, "claude-source-session"); err != nil {
		t.Fatalf("recordExecutionAgentSessionID failed: %v", err)
	}
	cfg = engine.cfg.Agents["execution"]
	cfg.Type = "agent-b"
	engine.cfg.Agents["execution"] = cfg

	_, err = engine.BeginExternalExecute(itemID, "分支任务", ExecutionStartOptions{
		Mode:          ExecutionStartFork,
		ForkSessionID: source.SessionID,
	})
	if err == nil || !strings.Contains(err.Error(), "--name") {
		t.Fatalf("expected missing name error, got %v", err)
	}

	forked, err := engine.BeginExternalExecute(itemID, "验证另一条路径", ExecutionStartOptions{
		Mode:          ExecutionStartFork,
		ForkSessionID: source.SessionID,
		Name:          "验证另一条路径",
	})
	if err != nil {
		t.Fatalf("BeginExternalExecute fork failed: %v", err)
	}
	if !forked.ForkSession || forked.ResumeID != "claude-source-session" {
		t.Fatalf("fork did not return source resume info: %+v", forked)
	}
	if forked.Agent.Type != "agent-a" {
		t.Fatalf("forked agent type = %q, want source-bound type agent-a", forked.Agent.Type)
	}
	if forked.Agent.Model != "" || forked.Agent.Options != nil {
		t.Fatalf("fork inherited unrelated current-agent model/options: %#v", forked.Agent)
	}
	if forked.SessionID == source.SessionID {
		t.Fatalf("fork should create a new session id")
	}
	rec, err := engine.ExecutionSessionStatus(forked.SessionID)
	if err != nil {
		t.Fatalf("forked session status failed: %v", err)
	}
	if rec.ForkedFrom != source.SessionID {
		t.Fatalf("ForkedFrom = %q, want %q", rec.ForkedFrom, source.SessionID)
	}
	if rec.AgentType != "agent-a" {
		t.Fatalf("forked record agent_type = %q, want agent-a", rec.AgentType)
	}
}

func TestNewEngineCreatesConfiguredExecutionMemoryDir(t *testing.T) {
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "repo")
	store, err := NewStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: filepath.Join(dir, "data"), ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: "missing-agent-ok-for-dir-init"},
			"execution":          {Type: "missing-agent-ok-for-dir-init"},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:             "sub_internal",
			Name:           "内部API测试",
			Platform:       "dingtalkdws",
			Source:         dingconfig.SourceConfig{Type: "user", Target: "u1"},
			Mode:           dingconfig.ModeTranslatePrivate,
			SendPolicy:     dingconfig.SendPolicyApproval,
			ProxyAgent:     "subscription_proxy",
			ExecutionAgent: "execution",
			Execution:      dingconfig.AgentConfig{WorkDir: repoDir},
		}},
	}
	cfg.ApplyDefaults()

	_ = NewEngine(cfg, store)

	stateDir := executionWorkspaceForSubscription(cfg.Runtime.DataDir, cfg.Subscriptions[0])
	if _, err := os.Stat(stateDir); os.IsNotExist(err) {
		t.Fatalf("configured execution state workspace should exist at %s", stateDir)
	}
	if stateDir == repoDir {
		t.Fatalf("execution state workspace should be separate from configured repo dir %s", repoDir)
	}
}

// ── ProxyWorkDir ──

func TestProxyWorkDirCreatedOnEngineInit(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)

	proxyDir := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	memDir := filepath.Join(proxyDir, "memory")

	if _, err := os.Stat(memDir); os.IsNotExist(err) {
		t.Fatalf("memory directory should exist at %s", memDir)
	}
}

func TestProxyWorkDirPathStructure(t *testing.T) {
	dir := ProxyWorkDir("/data", "my-sub")
	if dir != filepath.Join("/data", "subscriptions", "my-sub") {
		t.Fatalf("unexpected ProxyWorkDir path: %s", dir)
	}
}

func TestExecutionWorkDirPathStructure(t *testing.T) {
	dir := ExecutionWorkDir("/data", "my-sub")
	want := filepath.Join("/data", "execution-workspaces", time.Now().Format("2006-01-02"))
	if dir != want {
		t.Fatalf("unexpected ExecutionWorkDir path: %s", dir)
	}
}

// ── ProcessRound fallback ──

func TestProcessRoundNoToolCallTextOnlyBecomesPendingReply(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(string) string { return "去不了那个网站，你能把 diff 贴给我吗？" },
	}}}
	engine, sub := newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "随便一条消息"))

	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusPendingReply
	}, "item should be pending_reply when proxy outputs text but calls no CLI tool")

	item := soleOpenItem(engine)
	if item.Status != StatusPendingReply {
		t.Fatalf("expected StatusPendingReply, got %s", item.Status)
	}
	if item.ReplyDraft == "" {
		t.Fatal("ReplyDraft should contain agent text for pending_reply")
	}
}

// TestProcessRoundSentItemNotDemotedToDraftAfterExecute 验证 auto 策略下
// proxy 先启动 execute --detach，再提交 reply（SentAt 非空）后，ProcessRound
// 不能把已 Sent 的 item 卡回 Draft——否则待审批页面会出现「AI 已发送但审批
// 条目仍在」的僵死条目。修复点：engine.go ProcessRound「保留草稿」分支加
// SentAt == nil 条件，已发送过的 item 不进入该分支。
func TestProcessRoundSentItemNotDemotedToDraftAfterExecute(t *testing.T) {
	var engine *Engine

	// 第一次 turn：先 BeginExternalExecute（detach），再调 InternalReply（auto 自动发送）。
	// 后续 turn（reprocess）：replied 已置 true，不调任何 CLI，只输出文本——
	// 模拟 execution 未完成时 proxy 重入。behaviors 耗尽后复用最后一个。
	var replied atomic.Bool
	proxyAgent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" && !replied.Load() {
				replied.Store(true)
				_, _ = engine.BeginExternalExecute(itemID, "帮我查")
				_, _ = engine.InternalReply(context.Background(), itemID, "收到，我去查", false, nil)
			}
			return "已回复+已发起 execute"
		}},
	}}

	execAgent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		return "执行完毕"
	}}}}

	proxyType := "stub-sentnotdemoted-" + t.Name()
	execType := "stub-exec-sentnotdemoted-" + t.Name()
	registerTestAgent(t, proxyType, func(opts map[string]any) (agentruntime.Agent, error) { return proxyAgent, nil })
	registerTestAgent(t, execType, func(opts map[string]any) (agentruntime.Agent, error) { return execAgent, nil })

	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: proxyType},
			"execution":          {Type: execType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:         "sub_sentnotdemoted",
			Name:       "Sent兜底测试",
			Platform:   "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			Mode:       dingconfig.ModeTranslatePrivate,
			SendPolicy: dingconfig.SendPolicyAuto,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	engine = NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	t.Cleanup(func() { drainEngine(engine) })

	sub := cfg.Subscriptions[0]
	engine.EnqueueMessage(sub, testMessage("m1", "帮我查下"))

	// 等待第一次 reply 发送 + execute 开始
	waitFor(t, 3*time.Second, func() bool {
		it := soleOpenItem(engine)
		return it != nil && it.SentAt != nil && it.AsyncExec
	}, "first reply sent and execute started")

	// 不调 CompleteExternalExecute（execution 未完成），等待 status 稳定：
	// 修复前 1162 行会把 status 设为 Draft（ReplyDraft 非空）；
	// 修复后 1162 不命中（SentAt 非空），走 1175 return nil 保持 Processing，
	// 或 reprocess 后变 PendingReply——但绝不该卡 Draft。
	waitFor(t, 5*time.Second, func() bool {
		it := soleOpenItem(engine)
		return it != nil && it.Status != StatusDraft
	}, "item not stuck in draft (bug fixed)")

	item := soleOpenItem(engine)
	if item.Status == StatusDraft {
		t.Fatalf("item stuck in draft (bug not fixed): status=%s ReplyDraft=%q",
			item.Status, item.ReplyDraft)
	}

	// DWS 只被调用 1 次（第一次 reply "收到"）；execution 未完成，没有第二次发送
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message send"); got != 1 {
		t.Fatalf("dws send calls = %d, want 1; log:\n%s", got, string(data))
	}
}

// TestProcessRoundAutoReplyThenExecuteCompleteCreatesNewRound 验证 auto 策略下
// proxy 先启动 execute --detach 再提交 reply（已发送），execution 完成后原 item 进入
// StatusSuperseded（terminal，不在待审批），execution 结果以 durable round
// 承接。确保 1162 修复不影响 execution 完成后的正常状态推进。
func TestProcessRoundAutoReplyThenExecuteCompleteCreatesNewRound(t *testing.T) {
	var engine *Engine
	execIDReady := make(chan string, 1)

	var replied atomic.Bool
	proxyAgent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" && !replied.Load() {
				replied.Store(true)
				start, _ := engine.BeginExternalExecute(itemID, "帮我查")
				if start != nil {
					execIDReady <- start.ExecID
				}
				_, _ = engine.InternalReply(context.Background(), itemID, "收到，我去查", false, nil)
			}
			return "已回复+已发起 execute"
		}},
	}}

	execAgent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		return "执行完毕"
	}}}}

	proxyType := "stub-autocomplete-" + t.Name()
	execType := "stub-exec-autocomplete-" + t.Name()
	registerTestAgent(t, proxyType, func(opts map[string]any) (agentruntime.Agent, error) { return proxyAgent, nil })
	registerTestAgent(t, execType, func(opts map[string]any) (agentruntime.Agent, error) { return execAgent, nil })

	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: proxyType},
			"execution":          {Type: execType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:         "sub_autocomplete",
			Name:       "Auto完成测试",
			Platform:   "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			Mode:       dingconfig.ModeTranslatePrivate,
			SendPolicy: dingconfig.SendPolicyAuto,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	engine = NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	t.Cleanup(func() { drainEngine(engine) })

	sub := cfg.Subscriptions[0]
	engine.EnqueueMessage(sub, testMessage("m1", "帮我查下"))

	// 等待第一次 reply 发送 + execute 开始
	waitFor(t, 3*time.Second, func() bool {
		it := soleOpenItem(engine)
		return it != nil && it.SentAt != nil && it.AsyncExec
	}, "first reply sent and execute started")

	item := soleOpenItem(engine)
	origID := item.ID
	var execID string
	select {
	case execID = <-execIDReady:
	case <-time.After(time.Second):
		t.Fatal("execute did not report exec id")
	}
	if err := engine.CompleteExternalExecute(item.ID, execID, "执行结果：测试通过", ""); err != nil {
		t.Fatalf("CompleteExternalExecute failed: %v", err)
	}

	// 等待原 item 进入 Superseded（terminal，不在待审批）
	waitFor(t, 5*time.Second, func() bool {
		it := engine.store.Item(origID)
		return it != nil && it.Status == StatusSuperseded
	}, "original item to be Superseded after execution complete")

	// 等待新 round 创建，承接 execution 结果
	waitFor(t, 5*time.Second, func() bool {
		for _, it := range engine.store.ListInbox() {
			if it.ID != origID && len(it.ExecResults) > 0 && it.ExecResults[0].Result == "执行结果：测试通过" {
				return true
			}
		}
		return false
	}, "new round with execution result created")

	// 原 item 不在待审批（Superseded 是 terminal）
	origItem := engine.store.Item(origID)
	if origItem.Status != StatusSuperseded {
		t.Fatalf("original item status = %s, want Superseded", origItem.Status)
	}

	// DWS 只被调用 1 次（第一次 reply "收到"）；新 round 的 proxy 没调 reply
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message send"); got != 1 {
		t.Fatalf("dws send calls = %d, want 1; log:\n%s", got, string(data))
	}
}
