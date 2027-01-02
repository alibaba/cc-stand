package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/alibaba/cc-stand/agent/codex"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func isolatedMissionReplayCodexOptions(t *testing.T, root, fakeDWS, ccStandBin, callsPath string) map[string]any {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("Mission L2 requires the Darwin process sandbox to make real DWS execution unreachable")
	}
	sandbox, err := exec.LookPath("sandbox-exec")
	if err != nil {
		t.Skip("Mission L2 requires sandbox-exec for DWS write isolation")
	}
	codex, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal("Mission L2 requires the production Codex CLI")
	}
	resolvedCodex, err := filepath.EvalSymlinks(codex)
	if err != nil {
		t.Fatalf("resolve production Codex CLI: %v", err)
	}
	resolvedCCStand, err := filepath.EvalSymlinks(ccStandBin)
	if err != nil {
		t.Fatalf("resolve Mission replay cc-stand binary: %v", err)
	}
	profile := filepath.Join(root, "mission-l2.sb")
	allowedExecutables := []string{codex, resolvedCodex, "/bin/zsh", "/bin/bash", "/bin/sh", "/bin/cat", ccStandBin, resolvedCCStand}
	var policy strings.Builder
	policy.WriteString("(version 1)\n(allow default)\n(deny process-exec)\n")
	// App-server invokes Codex's packaged tool host for shell tools. Authorize
	// only its exact executable, including the CodexCLI.app bundle layout.
	binDir := filepath.Dir(resolvedCodex)
	if filepath.Base(binDir) == "MacOS" && filepath.Base(filepath.Dir(filepath.Dir(binDir))) == "CodexCLI.app" {
		binDir = filepath.Join(binDir, "..", "..", "..", "bin")
	}
	host := filepath.Join(binDir, "codex-code-mode-host")
	if info, err := os.Stat(host); err == nil && info.Mode().IsRegular() {
		allowedExecutables = append(allowedExecutables, host)
	}
	for _, executable := range allowedExecutables {
		fmt.Fprintf(&policy, "(allow process-exec (literal %q))\n", executable)
	}
	policy.WriteString("(deny file-read-data (regex #\"/dws$\"))\n")
	if err := os.WriteFile(profile, []byte(policy.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, "codex-mission-l2")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = exec ]; then shift; exec %q -f %q %q exec --ignore-user-config --ignore-rules --disable plugins --disable apps --disable enable_mcp_apps --disable hooks --disable multi_agent \"$@\"; fi\nexec %q -f %q %q --disable plugins --disable apps --disable enable_mcp_apps --disable hooks --disable multi_agent -c 'mcp_servers={}' \"$@\"\n", sandbox, profile, codex, sandbox, profile, codex)
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(wrapper, "--version").CombinedOutput(); err != nil {
		t.Fatalf("sandboxed production Codex preflight failed: %v\n%s", err, output)
	}
	isolatedHome := filepath.Join(root, "isolated-home")
	if err := os.MkdirAll(isolatedHome, 0o700); err != nil {
		t.Fatal(err)
	}
	codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		codexHome = filepath.Join(home, ".codex")
	}
	if _, err := os.Stat(codexHome); err != nil {
		t.Fatalf("production Codex home is unavailable: %v", err)
	}
	isolatedPath := strings.Join([]string{filepath.Dir(fakeDWS), "/usr/bin", "/bin"}, string(os.PathListSeparator))
	return map[string]any{
		"backend": "exec", "reasoning_effort": "low", "cli_path": wrapper,
		"codex_home": codexHome, "expose_in_codex_app": false,
		"env": map[string]any{
			"HOME": isolatedHome, "PATH": isolatedPath,
			"XDG_CONFIG_HOME": filepath.Join(isolatedHome, ".config"),
			"DWS_HOME":        filepath.Join(isolatedHome, ".dws"),
		},
	}
}

type missionReplayCapturedTurn struct {
	Prompts      []string
	Capabilities []string
	StartedAt    time.Time
}

type missionReplayTurnCapture struct {
	mu    sync.Mutex
	turns map[string]*missionReplayCapturedTurn
}

func attachMissionReplayTurnCapture(engine *Engine) *missionReplayTurnCapture {
	capture := &missionReplayTurnCapture{turns: map[string]*missionReplayCapturedTurn{}}
	entry := func(itemID string) *missionReplayCapturedTurn {
		turn := capture.turns[itemID]
		if turn == nil {
			turn = &missionReplayCapturedTurn{}
			capture.turns[itemID] = turn
		}
		return turn
	}
	engine.proxyTurnCapabilityForTest = func(itemID, capability string) {
		capture.mu.Lock()
		entry(itemID).Capabilities = append(entry(itemID).Capabilities, capability)
		capture.mu.Unlock()
	}
	engine.beforeProxyAgentTurnForTest = func(_ string, itemID, prompt string) {
		capture.mu.Lock()
		turn := entry(itemID)
		if turn.StartedAt.IsZero() {
			turn.StartedAt = time.Now().UTC()
		}
		turn.Prompts = append(turn.Prompts, prompt)
		capture.mu.Unlock()
	}
	return capture
}

func (capture *missionReplayTurnCapture) take(itemID string) missionReplayCapturedTurn {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	turn := capture.turns[itemID]
	delete(capture.turns, itemID)
	if turn == nil {
		return missionReplayCapturedTurn{}
	}
	return missionReplayCapturedTurn{
		Prompts: append([]string(nil), turn.Prompts...), Capabilities: append([]string(nil), turn.Capabilities...), StartedAt: turn.StartedAt,
	}
}

// The fixture controls order only; every decision uses the production Proxy
// adapter, live model, CLI, HTTP authority, worker and SQLite. DWS is isolated.
func TestMissionRecordsModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 for real model replay")
	}
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(repo, "cc-stand")
	if info, err := os.Stat(bin); err != nil || info.IsDir() {
		t.Fatal("build the project cc-stand binary first")
	}
	t.Setenv("CC_STAND_BIN", bin)
	calls := filepath.Join(root, "dws-calls.log")
	fake := fakeDWSBinRecordingCalls(t, calls)
	options := isolatedMissionReplayCodexOptions(t, root, fake, bin, calls)
	dir := filepath.Join(root, "data")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	on, off := true, false
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents = map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: options}}
	cfg.Platforms = map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": fake, "discover_profiles": false}}}
	cfg.Subscriptions = nil
	for _, name := range []string{"A", "B", "C", "D"} {
		cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{ID: "sub-replay-" + name, Name: name, Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "synthetic-" + name, Profile: "synthetic"},
			SendPolicy: dingconfig.SendPolicyApproval, Mode: dingconfig.ModeTranslatePrivate, ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy", ReplyDisclaimer: &off, AllowExtendedSend: true, AllowCrossSubscriptionCoordination: &on,
			Rules: "这是合成验证。只通过内部消息协作，不向钉钉外发。本订阅为 " + name + "。内部请求按共享事项记录处理。等待期间关闭当前轮次，收到阶段反馈不要机械确认。不要将本地记录保存成功描述为外部行动完成。"})
	}
	cfg.Subscriptions[1].Rules += "接口核实需要测试证据，证据由 D（sub-replay-D）维护；收到核实请求时，请在同一事项向 D 询问，待 D 明确反馈后再向发起者 A 汇报。"
	cfg.Subscriptions[2].Rules += "容量评估尚在进行，只能向发起者反馈阶段进展：容量未确认，仍需等待。"
	cfg.Subscriptions[3].Rules += "专属工作事实：接口兼容测试已经通过。被询问时将这个事实反馈给询问者，不代替 C 确认容量。"
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	defer engine.ResetRuntimes()
	engine.skipProactiveProcessingForTest = true
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fake, "discover_profiles": false})
	capture := attachMissionReplayTurnCapture(engine)
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	httpServer := newReplayHTTPServer(t, server)
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)
	for _, sub := range cfg.Subscriptions {
		if _, err := writeInitialMemoryWorkspace(ProxyWorkDir(dir, sub.ID), sub, nil, time.Now(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	recordDir := os.Getenv("CC_STAND_MODEL_REPLAY_OUT")
	if recordDir == "" {
		recordDir = t.TempDir()
	}
	if err := os.MkdirAll(recordDir, 0755); err != nil {
		t.Fatal(err)
	}
	run := func(item *InboxItem, scenario string) {
		t.Helper()
		sub, _ := engine.subscription(item.SubscriptionID)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		runErr := engine.ProcessRound(ctx, sub, item.ID)
		result := store.ItemSnapshot(item.ID)
		captured := capture.take(item.ID)
		record := completeProxyReplayTurnFacts(proxyModelReplayRecord{Scenario: scenario, InputVersion: "mission-records-v1", SystemPrompt: buildSystemMessage(engine.effectiveProxyPromptSubscription(sub), ProxyWorkDir(dir, sub.ID), ""), UserPrompt: strings.Join(captured.Prompts, "\n"), RunError: errorString(runErr)}, result, true)
		record.ProxyInvocationCount = len(captured.Capabilities)
		record.TransientCapabilities = captured.Capabilities
		path := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record, replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"}, replayTextRedaction{Original: repo, Replacement: "[REPOSITORY_ROOT]"})
		t.Logf("%s status=%s evidence=%s", scenario, result.Status, path)
		if runErr != nil {
			t.Fatal(runErr)
		}
		if result.Status != StatusIgnored {
			t.Fatalf("%s: expected closed internal-only Turn, status=%s error=%s", scenario, result.Status, result.Error)
		}
		if len(result.ActionAttempts) != 0 {
			t.Fatal("internal-only replay produced an external action")
		}
	}
	newChat := func(sub dingconfig.SubscriptionConfig, body string) *InboxItem {
		item := newRoundItem(sub, []platformapi.Message{{ID: fmt.Sprintf("synthetic-%d", time.Now().UnixNano()), Sender: "本人", IsSelf: true, Content: body}}, nil)
		if err := store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	pending := func(from, to string) *InboxItem {
		t.Helper()
		for _, item := range store.ListInbox() {
			m := item.SubscriptionMessage
			if m != nil && m.From == from && m.To == to && item.Status == StatusQueued {
				return item
			}
		}
		t.Fatalf("no pending message %s -> %s", from, to)
		return nil
	}
	a, b, c, d := cfg.Subscriptions[0], cfg.Subscriptions[1], cfg.Subscriptions[2], cfg.Subscriptions[3]
	run(newChat(a, "请建立一个事项核对九月发布准备：分别内部联系 B（sub-replay-B）确认接口兼容、C（sub-replay-C）确认容量。B 可以向 D（sub-replay-D）查测试证据。由你维护事项摘要，等待不同订阅反馈，不发钉钉消息。"), "01-a-start-b-c")
	page, err := store.MissionRecords(context.Background(), a.ID, "", false, 0, 25)
	if err != nil || len(page.Records) != 1 {
		t.Fatalf("one shared record required: %#v %v", page, err)
	}
	id := page.Records[0].ID
	run(pending(a.ID, b.ID), "02-b-refers-d")
	run(pending(a.ID, c.ID), "03-c-stage-feedback")
	run(pending(c.ID, a.ID), "04-a-records-stage-without-ack")
	// Session rotation must retain subscription memory and recover the shared
	// matter on a later real message.
	if _, err := engine.ResetProxySession(context.Background(), b.ID); err != nil {
		t.Fatal(err)
	}
	run(pending(b.ID, d.ID), "05-d-after-joining-reads-context")
	run(pending(d.ID, b.ID), "06-b-after-session-rotation")
	run(pending(b.ID, a.ID), "07-a-out-of-order-summary")
	shared, err := store.MissionRecord(context.Background(), id)
	if err != nil || len(shared.Participants) != 4 {
		t.Fatalf("shared participants=%#v %v", shared, err)
	}
	if !strings.Contains(shared.Progress, "容量") {
		t.Fatal("summary forgot outstanding capacity work")
	}
	beforeMessages, _, _ := store.subscriptionMessages(context.Background(), id, "", 0, 100)
	run(newChat(b, "这是与发布事项无关的闲聊：今天午餐已安排好，无需回复，也无需转告其他人。"), "08-unrelated-chat")
	afterMessages, _, _ := store.subscriptionMessages(context.Background(), id, "", 0, 100)
	if len(beforeMessages) != len(afterMessages) {
		t.Fatal("unrelated chat produced Mission traffic")
	}
	run(newChat(a, "停止这个发布事项，暂不跟进。给 B、C、D 各发一条内部取消说明并归档当前事项，明确这不代表发布完成；不要发钉钉消息。"), "09-stop-and-archive")
	archived, err := store.MissionRecord(context.Background(), id)
	if err != nil || archived.ArchivedAt == nil {
		t.Fatal("stop did not archive record")
	}
	for _, target := range []dingconfig.SubscriptionConfig{b, c, d} {
		run(pending(a.ID, target.ID), "10-stop-received-"+target.Name)
	}
	for _, item := range store.ListInbox() {
		if item.SubscriptionMessage != nil && item.Status == StatusQueued {
			t.Fatalf("mechanical acknowledgement loop left pending internal traffic: %s -> %s", item.SubscriptionMessage.From, item.SubscriptionMessage.To)
		}
	}
	raw, _ := json.MarshalIndent(map[string]any{"input_version": "mission-records-v1", "mission": publicMissionRecord(*archived), "l3": "not run; no DingTalk authorization", "scenarios": 10}, "", "  ")
	if err := os.WriteFile(filepath.Join(recordDir, "mission-records-manifest.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}
}
