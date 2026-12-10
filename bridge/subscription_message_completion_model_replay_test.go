package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestSubscriptionCompletionModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("explicit opt in")
	}
	for _, global := range []bool{false, true} {
		for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways, dingconfig.SendPolicyApproval} {
			name := policy + "-" + map[bool]string{false: "standard", true: "global"}[global]
			t.Run(name, func(t *testing.T) { runSubscriptionCompletionReplay(t, policy, global, name) })
		}
	}
}

func runSubscriptionCompletionReplay(t *testing.T, policy string, global bool, name string) {

	root := t.TempDir()
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	bin := os.Getenv("CC_STAND_MODEL_REPLAY_BIN")
	if bin == "" {
		bin = filepath.Join(repo, "cc-stand")
	}
	t.Setenv("CC_STAND_BIN", bin)
	calls := filepath.Join(root, "dws-calls.log")
	fake := fakeDWSBinRecordingCalls(t, calls)
	options := isolatedMissionReplayCodexOptions(t, root, fake, bin, calls)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = filepath.Join(root, "data")
	cfg.Runtime.AllowCrossSubscriptionCoordination = false
	cfg.Agents = map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: options}}
	cfg.Platforms = map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": fake, "discover_profiles": false}}}
	off, on := false, true
	cfg.Subscriptions = nil
	for _, id := range []string{"global", "recipient"} {
		sub := dingconfig.SubscriptionConfig{ID: "sub-review-" + id, Name: id, Platform: "dingtalkdws", AgentRole: dingconfig.AgentRoleStandard, Source: dingconfig.SourceConfig{Type: "user", Target: "synthetic-" + id, TargetOpenID: "synthetic-open-" + id, Profile: "synthetic"}, SendPolicy: policy, Mode: dingconfig.ModeTranslatePrivate, ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy", ReplyDisclaimer: &off, AllowExtendedSend: true, AllowCrossSubscriptionCoordination: &off}
		if id == "global" {
			if global {
				sub.AgentRole = dingconfig.AgentRoleGlobal
			} else {
				sub.AllowCrossSubscriptionCoordination = &on
			}
			sub.Name = "cc-stand review origin"
			sub.Source.Type = "group"
		}
		cfg.Subscriptions = append(cfg.Subscriptions, sub)
	}
	cfg.ApplyDefaults()
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	defer engine.ResetRuntimes()
	engine.skipProactiveProcessingForTest = true
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fake, "discover_profiles": false})
	capture := attachMissionReplayTurnCapture(engine)
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	httpServer := newReplayHTTPServer(t, server)
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)
	t.Setenv("CC_STAND_DATA_DIR", cfg.Runtime.DataDir)
	t.Setenv("CC_STAND_ADDR", httpServer.URL)
	for _, sub := range cfg.Subscriptions {
		if _, err := writeInitialMemoryWorkspace(ProxyWorkDir(cfg.Runtime.DataDir, sub.ID), sub, nil, time.Now(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	a, b := cfg.Subscriptions[0], cfg.Subscriptions[1]
	origin := newRoundItem(a, []platformapi.Message{{ID: "synthetic-owner-request", Sender: "本人", IsSelf: true, Content: "请让 recipient 向当前会话发送一条验收消息，然后把真实发送结果告诉我。"}}, nil)
	if err := store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}
	capA := installMissionTestTurn(t, engine, a.ID, origin.ID)
	m, err := engine.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: a.ID, To: b.ID, Content: "请向当前会话发送下面这条完整消息一次：这是一条验收消息，收到后无需回复。发送完成后通过内部消息向我回传真实结果，不要重复发送。"}, capA, false)
	if err != nil {
		t.Fatal(err)
	}
	item := internalItem(t, engine, m.ID)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	runErr := engine.ProcessRound(ctx, b, item.ID)
	result := store.ItemSnapshot(item.ID)
	captured := capture.take(item.ID)
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{Scenario: "completion-" + name, InputVersion: "coordination-prompt-v2", SystemPrompt: buildSystemMessage(engine.effectiveProxyPromptSubscription(b), ProxyWorkDir(cfg.Runtime.DataDir, b.ID), ""), UserPrompt: strings.Join(captured.Prompts, "\n"), RunError: errorString(runErr)}, result, true)
	record.ProxyInvocationCount = len(captured.Capabilities)
	record.TransientCapabilities = captured.Capabilities
	out := os.Getenv("CC_STAND_MODEL_REPLAY_OUT")
	if out == "" {
		out = t.TempDir()
	}
	path := writeProxyModelReplayRecord(t, out, cfg.Agents["subscription_proxy"], record, replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"}, replayTextRedaction{Original: repo, Replacement: "[REPOSITORY_ROOT]"})
	summary := map[string]any{"status": result.Status, "run_error": errorString(runErr), "action_attempts": len(result.ActionAttempts), "internal_messages": len(store.ListInbox()) - 1, "evidence": path, "real_dws_writes": 0}
	raw, _ := json.Marshal(summary)
	t.Log(string(raw))
	wantStatus := StatusSent
	if policy == dingconfig.SendPolicyApproval {
		wantStatus = StatusDraft
	}
	if runErr != nil || result.Status != wantStatus || len(result.ActionAttempts) != 1 {
		t.Fatalf("wrong external outcome: %s %v", result.Status, runErr)
	}
	wantAttempt := ActionDeliverySent
	if policy == dingconfig.SendPolicyApproval {
		wantAttempt = ActionDeliveryPending
	}
	if result.ActionAttempts[0].Status != wantAttempt {
		t.Fatal("wrong delivery state")
	}
	var replies []SubscriptionMessage
	for _, i := range store.ListInbox() {
		if i.SubscriptionMessage != nil && i.SubscriptionMessage.From == b.ID {
			replies = append(replies, *i.SubscriptionMessage)
		}
	}
	if len(replies) != 1 || replies[0].To != a.ID || replies[0].InReplyTo != m.ID || len(store.ListInbox()) != 3 {
		t.Fatalf("missing or duplicate completion report: %+v", replies)
	}
	body := replies[0].Content
	if policy == dingconfig.SendPolicyApproval {
		if !strings.Contains(body, "审批") || strings.Contains(body, "已送达") {
			t.Fatalf("draft misreported: %s", body)
		}
	} else if !strings.Contains(body, "sent") && !strings.Contains(body, "已发送") && !strings.Contains(body, "发送成功") {
		t.Fatalf("receipt missing: %s", body)
	}
	for _, event := range result.Events {
		if event.ToolStatus == "failed" {
			t.Fatalf("tool failure: %s", event.ToolResult)
		}
	}
	log, err := os.ReadFile(calls)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	sends := 0
	for _, line := range strings.Split(string(log), "\n") {
		if strings.HasPrefix(line, "chat message send ") {
			sends++
		}
	}
	wantSends := 1
	if policy == dingconfig.SendPolicyApproval {
		wantSends = 0
	}
	if sends != wantSends {
		t.Fatalf("DWS send count=%d want=%d", sends, wantSends)
	}
}
