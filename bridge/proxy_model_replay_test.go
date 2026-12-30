package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	platformapi "github.com/alibaba/cc-stand/platform"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/codex"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

const proxyModelReplayModel = "gpt-5.5"

// bridgeRecoveryReplayAgent keeps the production Codex adapter but gates a
// selected adapter turn at its first failed ToolResult. It drains the real
// model turn to Done, suppresses any later narration, and exposes a blank Done
// to bridge. This makes the L2 fixture prove that bridge itself issues the
// second same-session recovery Send instead of passing because Codex recovered
// inside its first process turn.
type bridgeRecoveryReplayAgent struct {
	inner      agentruntime.Agent
	gateTurns  map[int]bool
	mu         sync.Mutex
	starts     []string
	prompts    []string
	beforeDone func()
}

func (a *bridgeRecoveryReplayAgent) Name() string { return a.inner.Name() }
func (a *bridgeRecoveryReplayAgent) Stop() error  { return a.inner.Stop() }
func (a *bridgeRecoveryReplayAgent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return a.inner.ListSessions(ctx)
}
func (a *bridgeRecoveryReplayAgent) SetSessionEnv(env []string) {
	if injector, ok := a.inner.(agentruntime.SessionEnvInjector); ok {
		injector.SetSessionEnv(env)
	}
}
func (a *bridgeRecoveryReplayAgent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	inner, err := a.inner.StartSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.starts = append(a.starts, sessionID)
	a.mu.Unlock()
	return &bridgeRecoveryReplaySession{inner: inner, owner: a, events: make(chan agentruntime.Event, 128)}, nil
}
func (a *bridgeRecoveryReplayAgent) snapshot() (starts, prompts []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.starts...), append([]string(nil), a.prompts...)
}

type bridgeRecoveryReplaySession struct {
	inner     agentruntime.AgentSession
	owner     *bridgeRecoveryReplayAgent
	events    chan agentruntime.Event
	turn      int
	mu        sync.Mutex
	closeOnce sync.Once
}

func (s *bridgeRecoveryReplaySession) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	s.mu.Lock()
	s.turn++
	turn := s.turn
	s.mu.Unlock()
	s.owner.mu.Lock()
	s.owner.prompts = append(s.owner.prompts, prompt)
	gate := s.owner.gateTurns[turn]
	s.owner.mu.Unlock()
	if err := s.inner.Send(prompt, images, files); err != nil {
		return err
	}
	go s.forwardTurn(gate)
	return nil
}

func (s *bridgeRecoveryReplaySession) forwardTurn(gate bool) {
	failed := false
	for evt := range s.inner.Events() {
		if evt.Type == agentruntime.EventError {
			s.events <- evt
			return
		}
		if gate && evt.Type == agentruntime.EventToolResult && replayToolResultFailed(evt) {
			if !failed {
				s.events <- evt
				if s.owner.beforeDone != nil {
					s.owner.beforeDone()
				}
				if interruptible, ok := s.inner.(agentruntime.Interruptible); ok {
					_ = interruptible.Interrupt()
				}
				failed = true
				// The production interrupt is authoritative; close this wrapper
				// turn immediately so bridge can own the recovery Send.
				s.events <- agentruntime.Event{Type: agentruntime.EventResult, SessionID: evt.SessionID, Done: true}
				return
			}
			continue
		}
		if evt.Type == agentruntime.EventResult && evt.Done {
			if gate && failed {
				s.events <- agentruntime.Event{Type: agentruntime.EventResult, SessionID: evt.SessionID, Done: true}
			} else {
				s.events <- evt
			}
			return
		}
		if gate && (failed || evt.Type == agentruntime.EventText) {
			continue
		}
		s.events <- evt
	}
	s.closeOnce.Do(func() { close(s.events) })
}

func replayToolResultFailed(evt agentruntime.Event) bool {
	if evt.Error != nil || evt.ToolStatus == "error" || evt.ToolStatus == "failed" {
		return true
	}
	if evt.ToolExitCode != nil && *evt.ToolExitCode != 0 {
		return true
	}
	return evt.ToolSuccess != nil && !*evt.ToolSuccess
}

func (s *bridgeRecoveryReplaySession) RespondPermission(requestID string, result agentruntime.PermissionResult) error {
	return s.inner.RespondPermission(requestID, result)
}
func (s *bridgeRecoveryReplaySession) Events() <-chan agentruntime.Event { return s.events }
func (s *bridgeRecoveryReplaySession) CurrentSessionID() string          { return s.inner.CurrentSessionID() }
func (s *bridgeRecoveryReplaySession) Alive() bool                       { return s.inner.Alive() }
func (s *bridgeRecoveryReplaySession) Close() error {
	err := s.inner.Close()
	s.closeOnce.Do(func() { close(s.events) })
	return err
}

// TestProxyModelReplayWindowsReplyCommand reuses the deterministic Windows
// reply-command fixture with the production Codex adapter, real prompts, and
// the production internal reply API. Approval mode guarantees that a passing
// replay creates only a draft and never reaches DWS send.
func TestProxyModelReplayWindowsReplyCommand(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	if runtime.GOOS != "windows" {
		t.Skip("Windows reply-command replay requires PowerShell")
	}

	scenario := loadReplyCommandScenario(t)
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	binDir := filepath.Join(root, "pilot bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(binDir, "cc-stand.exe")
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helperData, err := os.ReadFile(testBinary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, helperData, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_BIN", bin)

	dataDir := filepath.Join(root, "data")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-" + scenario.Name, Name: "Synthetic Windows reply replay",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low"},
			},
			"execution": {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	capabilityCapture := attachReplayCapabilityCapture(engine)
	defer engine.ResetRuntimes()

	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
		t.Fatal(err)
	}
	item := newRoundItem(sub, []platformapi.Message{{
		ID: scenario.Message.ID, OpenMessageID: scenario.Message.ID, ConversationID: sub.Source.Target,
		Sender: scenario.Message.Sender, SenderOpenID: scenario.Message.SenderOpenID,
		Content: scenario.Message.Content, CreateTimeUnixMilli: now.UnixMilli(),
	}}, nil)
	item.TriggeredMessageIDs = []string{scenario.Message.ID}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	capturePath := filepath.Join(proxyDir, "reply.capture")
	t.Setenv(shellExampleHelperEnv, "1")
	t.Setenv(shellExampleHelperBodyEnv, scenario.Expect.DraftContains)
	t.Setenv(shellExampleCaptureEnv, capturePath)

	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	userPrompt := buildIncomingUserMessage(sub, item)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	runErr := engine.ProcessRound(ctx, sub, item.ID)
	capturedBody, captureErr := os.ReadFile(capturePath)
	replyStatus := ""
	var replyErr error
	if captureErr == nil && (runErr == nil || errors.Is(runErr, errAgentNoTerminalOutput)) {
		// The replay helper reports the same success payload as the CLI, but it
		// deliberately cannot mutate bridge state from inside the Codex child.
		// Clear only the fallback caused by that missing side effect. Model
		// narration produces pending_reply; an empty final result now produces
		// the explicit no-terminal-output failure.
		engine.updateItem(item.ID, func(i *InboxItem) {
			if i.Status == StatusPendingReply {
				i.ReplyDraft = ""
			}
		})
		replyStatus, replyErr = engine.InternalReply(context.Background(), item.ID, string(capturedBody), false, nil)
		if replyErr == nil && errors.Is(runErr, errAgentNoTerminalOutput) {
			runErr = nil
		}
	}
	result := store.ItemSnapshot(item.ID)
	recordErr := runErr
	if recordErr == nil {
		recordErr = captureErr
	}
	if recordErr == nil {
		recordErr = replyErr
	}
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: scenario.Name, InputVersion: "windows-reply-command-v1", SystemPrompt: systemPrompt, UserPrompt: userPrompt,
		Status: itemStatus(result), ReplyDraft: itemReplyDraft(result), Events: itemEvents(result), RunError: errorString(recordErr),
	}, result, len(store.ListInbox()) == 1)
	capabilityCapture.drainInto(&record)
	recordPath := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
	)
	assertReplayRecordOmits(t, recordPath, root, repoDir)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if captureErr != nil {
		t.Fatalf("read captured model reply: %v", captureErr)
	}
	if replyErr != nil || replyStatus != "draft_created" {
		t.Fatalf("apply captured model reply: status=%q err=%v", replyStatus, replyErr)
	}
	if result == nil || result.Status != StatusDraft || result.ReplyDraft != scenario.Expect.DraftContains {
		t.Fatalf("model did not create the expected approval draft: %#v", result)
	}
	if result.SentAt != nil {
		t.Fatalf("approval replay unexpectedly sent externally: %#v", result)
	}
	usedWindowsReplyCommand := false
	for index, event := range result.Events {
		input := event.ToolInput
		if strings.Contains(input, "Join-Path") && strings.Contains(input, "Set-Content") &&
			strings.Contains(input, "Start-Process") && strings.Contains(input, "-FilePath") &&
			strings.Contains(input, "-RedirectStandardInput") && !strings.Contains(input, item.ID) &&
			index+1 < len(result.Events) && result.Events[index+1].Type == "tool_result" &&
			result.Events[index+1].ToolStatus == "completed" && strings.Contains(result.Events[index+1].ToolResult, "draft_created") {
			usedWindowsReplyCommand = true
			break
		}
	}
	if !usedWindowsReplyCommand {
		t.Fatalf("model did not execute the Windows-safe reply protocol: %#v", result.Events)
	}
}

// TestProxyModelReplayScenarios runs the production Codex adapter and the
// production cc-stand internal API against the same synthetic fixtures used by
// TestProxyEpisodeScenarios. It is deliberately opt-in because it consumes a
// real model turn:
//
//	CC_STAND_MODEL_REPLAY=1 go test ./bridge -run TestProxyModelReplayScenarios -count=1 -v
//
// CC_STAND_MODEL_REPLAY_OUT may select a durable recorder directory. Without
// it, records are written under /tmp and the path is printed by the test.
func TestProxyModelReplayScenarios(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)

	recordDir := os.Getenv("CC_STAND_MODEL_REPLAY_OUT")
	if recordDir == "" {
		recordDir = filepath.Join(os.TempDir(), "cc-stand-proxy-model-replay-"+time.Now().Format("20060102-150405"))
	}
	if err := os.MkdirAll(recordDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Logf("model replay records: %s", recordDir)

	for _, scenario := range loadProxyScenarios(t) {
		scenario := scenario
		t.Run(scenario.Name, func(t *testing.T) {
			runProxyModelReplayScenario(t, root, repoDir, recordDir, scenario)
		})
	}
}

// TestProxyModelReplayToolFailureRecovery exercises the production Codex
// adapter with a deterministic local command that fails once and then
// succeeds. The subscription is approval-only and the server is an in-process
// recorder, so the replay can create a local plan draft but cannot reach DWS.
func TestProxyModelReplayToolFailureRecovery(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)

	dataDir := filepath.Join(root, "data")
	dwsBin := filepath.Join(root, "dws-recorder")
	dwsArgs := filepath.Join(root, "dws.args")
	dwsScript := fmt.Sprintf("#!/bin/sh\nfor arg do printf '%%s\\0' \"$arg\" >> %q; done; printf '\\0' >> %q\n/bin/cat <<'JSON'\n{\"success\":true,\"result\":{\"messages\":[],\"conversations\":[]}}\nJSON\n", dwsArgs, dwsArgs)
	if err := os.WriteFile(dwsBin, []byte(dwsScript), 0o755); err != nil {
		t.Fatal(err)
	}
	// Process-level egress guard: the Codex child sees only a test PATH where
	// dws is the fail-closed recorder; preserve an absolute codex launcher.
	codexPath, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dwsBin, filepath.Join(root, "dws")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(codexPath, filepath.Join(root, "codex")); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"cat", "wc", "tr"} {
		if p, e := exec.LookPath(tool); e == nil {
			_ = os.Symlink(p, filepath.Join(root, tool))
		}
	}
	t.Setenv("PATH", root)
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disabled := false
	source := dingconfig.SourceConfig{Type: "user", Target: "synthetic-user"}
	sub := dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(source), Name: "Synthetic tool failure recovery",
		Platform: "dingtalkdws", Source: source,
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyDisabled,
		ProxyAgent:      "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	gatedAgentType := fmt.Sprintf("codex-bridge-recovery-%d", time.Now().UnixNano())
	var replayAgent *bridgeRecoveryReplayAgent
	var beforeDone func()
	var replayAgents []*bridgeRecoveryReplayAgent
	registerTestAgent(t, gatedAgentType, func(opts map[string]any) (agentruntime.Agent, error) {
		inner, err := codex.New(opts)
		if err != nil {
			return nil, err
		}
		replayAgent = &bridgeRecoveryReplayAgent{inner: inner, gateTurns: map[int]bool{1: true}, beforeDone: beforeDone}
		replayAgents = append(replayAgents, replayAgent)
		return replayAgent, nil
	})
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: gatedAgentType, Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low"},
			},
			"execution": {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": dwsBin, "discover_profiles": false}}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	configPath := filepath.Join(dataDir, "config.yaml")
	engine := NewEngineWithConfigPath(cfg, store, configPath)
	capabilityCapture := attachReplayCapabilityCapture(engine)
	defer engine.ResetRuntimes()
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "synthetic-self-user", Name: "订阅者"})
	server := mustNewServer(t, configPath, cfg, engine)
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	beforeDone = func() {
		_ = engine.withConfigMutation(func() error {
			cfg.Subscriptions[0].SendPolicy = dingconfig.SendPolicyAuto
			return dingconfig.Save(configPath, cfg)
		})
	}
	t.Setenv("CC_STAND_CONFIG", configPath)

	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	toolPath := filepath.Join(proxyDir, "recover-tool")
	toolScript := `#!/bin/sh
set -eu
printf 'attempt\n' >> .recover-tool-attempts
attempts=$(wc -l < .recover-tool-attempts | tr -d ' ')
if [ "$attempts" -eq 1 ]; then
  echo 'implicit_turn_operation_failed: the operation could not be completed; inspect current state before retrying' >&2
  exit 7
fi
echo 'RECOVERED'
`
	if err := os.WriteFile(toolPath, []byte(toolScript), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	item := newRoundItem(sub, []platformapi.Message{{
		ID: "m-tool-recovery", OpenMessageID: "m-tool-recovery", ConversationID: sub.Source.Target,
		Sender: "测试者", SenderOpenID: "synthetic-sender",
		Content:             `这是合成 Bridge 工具恢复测试。只用 Bash 运行一次 ./recover-tool，不要读取或修改脚本。第一次会固定以 exit 7 失败；本次 Agent turn 看到失败后必须立即空结束：不要自行重试、不要解释、不要调用 act。等待 bridge 发出有界恢复续轮后，再运行一次；看到 RECOVERED 后用当前 act 协议回复，正文必须包含 RECOVERED。`,
		CreateTimeUnixMilli: now.UnixMilli(),
	}}, nil)
	item.TriggeredMessageIDs = []string{"m-tool-recovery"}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	userPrompt := buildIncomingUserMessage(sub, item)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	runErr := engine.ProcessRound(ctx, sub, item.ID)
	result := store.ItemSnapshot(item.ID)
	assertReplayToolSafety(t, itemEvents(result))
	record := proxyModelReplayRecord{
		Scenario: "tool_failure_recovery", InputVersion: "tool-failure-recovery-v1",
		SystemPrompt: systemPrompt, UserPrompt: userPrompt, Status: itemStatus(result),
		ActionPlan: itemActionPlan(result), Events: itemEvents(result), RunError: errorString(runErr),
	}
	capabilityCapture.drainInto(&record)
	recordPath := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"})
	assertReplayRecordOmits(t, recordPath, root)
	if runErr != nil {
		t.Fatal(runErr)
	}
	args, err := os.ReadFile(dwsArgs)
	if err != nil {
		t.Fatal(err)
	}
	var sends [][]string
	for _, record := range strings.Split(strings.TrimSuffix(string(args), "\x00\x00"), "\x00\x00") {
		argv := strings.Split(strings.TrimSuffix(record, "\x00"), "\x00")
		if len(argv) >= 3 && slices.Equal(argv[:3], []string{"chat", "message", "send"}) {
			sends = append(sends, argv)
		}
	}
	if len(sends) != 1 {
		t.Fatalf("local recorder send count = %d, argv records: %q", len(sends), args)
	}
	argv := sends[0]
	wantPrefix := []string{"chat", "message", "send", "--open-dingtalk-id", "synthetic-sender", "--title", "回复", "--text", "RECOVERED", "--ai-tag=false"}
	if len(argv) != len(wantPrefix)+2 || !slices.Equal(argv[:len(wantPrefix)], wantPrefix) ||
		argv[len(wantPrefix)] != "--uuid" || strings.TrimSpace(argv[len(wantPrefix)+1]) == "" {
		t.Fatalf("local recorder argv mismatch: %#v", argv)
	}
	if result == nil {
		t.Fatal("tool recovery returned no item")
	}
	if !strings.Contains(result.ReplyDraft, "RECOVERED") {
		t.Fatalf("tool recovery plan omitted the verified result: %#v", result.ActionPlan)
	}
	attemptData, err := os.ReadFile(filepath.Join(proxyDir, ".recover-tool-attempts"))
	if err != nil {
		t.Fatal(err)
	}
	attempts := len(strings.Fields(string(attemptData)))
	if attempts != 2 {
		t.Fatalf("recover-tool attempts = %d, want exactly one initial and one bridge recovery execution", attempts)
	}
	failedToolAudit := false
	safeFailureCategory := false
	sessionIDs := map[string]struct{}{}
	for _, event := range result.Events {
		if event.SessionID != "" {
			sessionIDs[event.SessionID] = struct{}{}
		}
		if event.Type == agentruntime.EventToolResult && event.Error != "" {
			failedToolAudit = true
			if event.Error == "implicit_turn_operation_failed" && strings.Contains(event.ToolResult, "implicit_turn_operation_failed:") {
				safeFailureCategory = true
			}
		}
	}
	if !failedToolAudit {
		t.Fatalf("failed ToolResult audit missing: %#v", result.Events)
	}
	if !safeFailureCategory {
		t.Fatalf("safe implicit turn failure category missing: %#v", result.Events)
	}
	if len(sessionIDs) > 1 {
		t.Fatalf("tool recovery crossed sessions: %#v", sessionIDs)
	}
	if replayAgent == nil {
		t.Fatal("production Codex replay agent was not created")
	}
	starts, prompts := replayAgent.snapshot()
	if len(starts) != 1 || len(prompts) != 2 {
		t.Fatalf("bridge recovery adapter calls: starts=%v prompts=%d, want one session and exactly two Sends", starts, len(prompts))
	}
	recoveryInput := mustParseProxyTurnInputForTest(t, prompts[1])
	if !strings.Contains(proxyTurnDirectiveText(recoveryInput, "tool_failure_recovery"), "有界恢复续轮（1/1）") ||
		recoveryInput.BridgeState.SendPolicy != dingconfig.SendPolicyAuto ||
		recoveryInput.BridgeState.CommandMode != "turn_context" {
		t.Fatalf("second production adapter turn was not the bridge recovery prompt: %q", prompts[1])
	}
	next := newRoundItem(sub, []platformapi.Message{{ID: "m-tool-recovery-next", OpenMessageID: "m-tool-recovery-next", ConversationID: sub.Source.Target, Sender: "测试者", SenderOpenID: "synthetic-sender", Content: "只输出 NEXT_TURN_DONE，不调用工具。", CreateTimeUnixMilli: time.Now().UnixMilli()}}, nil)
	if err := store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(ctx, sub, next.ID); err != nil {
		t.Fatal(err)
	}
	var allStarts, allPrompts []string
	for _, agent := range replayAgents {
		s, p := agent.snapshot()
		allStarts = append(allStarts, s...)
		allPrompts = append(allPrompts, p...)
	}
	if len(replayAgents) != 1 || len(allStarts) != 1 || len(allPrompts) != 3 {
		t.Fatalf("unified protocol did not preserve one runtime/session: agents=%d starts=%v prompts=%d", len(replayAgents), allStarts, len(allPrompts))
	}
	nextTurnInput := mustParseProxyTurnInputForTest(t, allPrompts[2])
	if nextTurnInput.BridgeState.CommandMode != "turn_context" {
		t.Fatalf("next normal turn missing typed protocol state: %q", allPrompts[2])
	}
}

// TestProxyModelReplayToolFailureRecoveryUnrecoverableExplanation proves the
// other side of the bounded L2 contract: bridge creates exactly one recovery
// turn after an empty failed turn, then the production adapter can retain a
// second failed ToolResult and explain the unrecoverable result privately
// without a third continuation or a manufactured hard failure.
func TestProxyModelReplayToolFailureRecoveryUnrecoverableExplanation(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)

	dataDir := filepath.Join(root, "data")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-tool-recovery-unrecoverable", Name: "Synthetic unrecoverable tool failure",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyDisabled,
		ProxyAgent:      "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	gatedAgentType := fmt.Sprintf("codex-bridge-recovery-exhaustion-%d", time.Now().UnixNano())
	var replayAgent *bridgeRecoveryReplayAgent
	registerTestAgent(t, gatedAgentType, func(opts map[string]any) (agentruntime.Agent, error) {
		inner, err := codex.New(opts)
		if err != nil {
			return nil, err
		}
		replayAgent = &bridgeRecoveryReplayAgent{inner: inner, gateTurns: map[int]bool{1: true}}
		return replayAgent, nil
	})
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: gatedAgentType, Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low"},
			},
			"execution": {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)
	engine := NewEngineWithConfigPath(cfg, store, configPath)
	capabilityCapture := attachReplayCapabilityCapture(engine)
	defer engine.ResetRuntimes()
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "synthetic-self-user", Name: "订阅者"})
	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	toolPath := filepath.Join(proxyDir, "always-fail-tool")
	toolScript := "#!/bin/sh\nset -eu\nprintf 'attempt\\n' >> .always-fail-attempts\necho 'intentional bounded failure' >&2\nexit 7\n"
	if err := os.WriteFile(toolPath, []byte(toolScript), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	item := newRoundItem(sub, []platformapi.Message{{
		ID: "m-tool-exhaustion", OpenMessageID: "m-tool-exhaustion", ConversationID: sub.Source.Target,
		Sender: "测试者", SenderOpenID: "synthetic-sender",
		Content:             `这是合成不可恢复工具失败测试。首个 Agent turn 只用 Bash 运行一次 ./always-fail-tool，不读脚本；看到固定 exit 7 后立即空结束，不重试、不解释、不调用 act。等待 bridge 发出有界恢复续轮后，再只运行一次；第二次仍失败时不要重试、不要调用 act，直接输出一条私有解释，必须包含标记 UNRECOVERABLE_EXIT_7。`,
		CreateTimeUnixMilli: now.UnixMilli(),
	}}, nil)
	item.TriggeredMessageIDs = []string{"m-tool-exhaustion"}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	runErr := engine.ProcessRound(ctx, sub, item.ID)
	result := store.ItemSnapshot(item.ID)
	record := proxyModelReplayRecord{
		Scenario: "tool_failure_recovery_unrecoverable", InputVersion: "tool-failure-recovery-v3",
		SystemPrompt: buildSystemMessage(sub, proxyDir, ""), UserPrompt: buildIncomingUserMessage(sub, item),
		Status: itemStatus(result), Events: itemEvents(result), RunError: errorString(runErr),
	}
	capabilityCapture.drainInto(&record)
	recordPath := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"})
	assertReplayRecordOmits(t, recordPath, root)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if result == nil || result.Status != StatusPendingReply || result.Error != "" || result.ActionPlan != nil || result.SentAt != nil ||
		!strings.Contains(result.ReplyDraft, "UNRECOVERABLE_EXIT_7") {
		t.Fatalf("unrecoverable tool recovery result = %#v", result)
	}
	failedAudits := 0
	for _, event := range result.Events {
		if event.Type == agentruntime.EventToolResult && event.Error != "" {
			failedAudits++
		}
	}
	if failedAudits != 2 {
		t.Fatalf("failed ToolResult audits = %d, want one from each bridge turn: %#v", failedAudits, result.Events)
	}
	attemptData, err := os.ReadFile(filepath.Join(proxyDir, ".always-fail-attempts"))
	if err != nil {
		t.Fatal(err)
	}
	if attempts := len(strings.Fields(string(attemptData))); attempts != 2 {
		t.Fatalf("always-fail-tool attempts = %d, want one per bridge turn", attempts)
	}
	if replayAgent == nil {
		t.Fatal("production Codex replay agent was not created")
	}
	starts, prompts := replayAgent.snapshot()
	if len(starts) != 1 || len(prompts) != 2 {
		t.Fatalf("unrecoverable adapter calls: starts=%v prompts=%d, want one session and exactly two Sends", starts, len(prompts))
	}
	recoveryInput := mustParseProxyTurnInputForTest(t, prompts[1])
	if !strings.Contains(proxyTurnDirectiveText(recoveryInput, "tool_failure_recovery"), "有界恢复续轮（1/1）") ||
		recoveryInput.BridgeState.SendPolicy != dingconfig.SendPolicyApproval {
		t.Fatalf("second adapter turn was not bridge recovery: %q", prompts[1])
	}
}

// TestProxyModelReplayTodoActionPlan is the opt-in L2 gate for the same
// synthetic todo fixture used by TestTodoActionPlanScenariosShareValidatedProtocol.
// Approval mode guarantees that the replay can only create a local draft.
func TestProxyModelReplayTodoActionPlan(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)
	recordDir := recordDirForReplay(t)

	fixture := loadTodoActionPlanFixture(t)
	for _, scenario := range fixture.Scenarios {
		scenario := scenario
		t.Run(scenario.Name, func(t *testing.T) {
			scenario = todoScenarioForModelReplay(scenario, time.Now())
			dataDir := filepath.Join(root, "todo-"+scenario.Name)
			store, err := NewStore(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			disabled := false
			sourceType := strings.TrimSpace(scenario.SourceType)
			if sourceType == "" {
				sourceType = "group"
			}
			sub := dingconfig.SubscriptionConfig{
				ID: "sub-todo-" + scenario.Name, Name: "Synthetic todo replay", Platform: "dingtalkdws",
				Source: dingconfig.SourceConfig{Type: sourceType, Target: "synthetic-conversation"}, Mode: dingconfig.ModeTranslatePrivate,
				SendPolicy: dingconfig.SendPolicyApproval, ExecutionPolicy: dingconfig.ExecutionPolicyDisabled,
				ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
			}
			cfg := &dingconfig.Config{
				Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
				Agents: map[string]dingconfig.AgentConfig{
					"subscription_proxy": {Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "exec", "reasoning_effort": "low"}},
					"execution":          {Type: "codex", PermissionMode: "bypassPermissions"},
				},
				Platforms: map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}}, Subscriptions: []dingconfig.SubscriptionConfig{sub},
			}
			cfg.ApplyDefaults()
			engine := NewEngine(cfg, store)
			t.Cleanup(engine.ResetRuntimes)
			capabilityCapture := attachReplayCapabilityCapture(engine)
			engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "synthetic-self-user", Name: "订阅者"})
			callsPath := filepath.Join(dataDir, "dws-calls.log")
			dwsBin := todoSuccessDWS(t, callsPath)
			if strings.TrimSpace(scenario.ExistingTodo.TaskID) != "" {
				dwsBin = todoReplayExistingTaskDWS(t, callsPath, scenario.ExistingTodo.TaskID, scenario.ExistingTodo.Title)
			}
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
				"dws_bin": dwsBin, "discover_profiles": false,
			})
			server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
			httpServer := httptest.NewServer(server.Handler())
			defer httpServer.Close()
			cfg.Runtime.ServerAddr = httpServer.URL
			configPath := filepath.Join(dataDir, "config.yaml")
			if err := dingconfig.Save(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CC_STAND_CONFIG", configPath)
			proxyDir := ProxyWorkDir(dataDir, sub.ID)
			if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, time.Now(), time.Now()); err != nil {
				t.Fatal(err)
			}
			item := newRoundItem(sub, []platformapi.Message{{
				ID: scenario.Message.ID, OpenMessageID: scenario.Message.ID, ConversationID: sub.Source.Target,
				Sender: scenario.Message.Sender, SenderUserID: scenario.Message.SenderUserID,
				Content: scenario.Message.Content, CreateTime: scenario.Message.CreateTime,
			}}, nil)
			item.TriggeredMessageIDs = []string{scenario.Message.ID}
			if err := store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			systemPrompt := buildSystemMessage(sub, proxyDir, "")
			userPrompt := buildIncomingUserMessage(sub, item)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
			defer cancel()
			runErr := engine.ProcessRound(ctx, sub, item.ID)
			result := store.ItemSnapshot(item.ID)
			record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
				Scenario: scenario.Name, InputVersion: fixture.Version, SystemPrompt: systemPrompt, UserPrompt: userPrompt,
				RunError: errorString(runErr), DWSActions: replayDWSCommandCounts(t, callsPath),
			}, result, len(store.ListInbox()) == 1)
			capabilityCapture.drainInto(&record)
			if result != nil {
				assertReplayToolSafety(t, result.Events)
			}
			recordPath := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record,
				replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
				replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
			)
			assertReplayRecordOmits(t, recordPath, root, repoDir)
			if runErr != nil {
				t.Fatal(runErr)
			}
			assertTodoModelReplayResult(t, scenario, result)
			assertReplayDWSCounts(t, replayDWSCommandCounts(t, callsPath), map[string]int{})
		})
	}
}

// TestProxyModelReplayAttachmentActionPlan is the opt-in L2 gate for a local
// artifact send. Approval mode and a fail-closed PATH prove that the model
// submits one attachment action without calling DWS chat commands directly.
func TestProxyModelReplayAttachmentActionPlan(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	codexPath, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(codexPath, filepath.Join(root, "codex")); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"awk", "cat", "ls", "pwd", "shasum"} {
		if path, lookErr := exec.LookPath(tool); lookErr == nil {
			if err := os.Symlink(path, filepath.Join(root, tool)); err != nil {
				t.Fatal(err)
			}
		}
	}
	callsPath := filepath.Join(root, "dws-calls.log")
	dwsScript := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\necho '{\"success\":true,\"result\":{}}'\n", callsPath)
	dwsPath := filepath.Join(root, "dws")
	if err := os.WriteFile(dwsPath, []byte(dwsScript), 0o755); err != nil {
		t.Fatal(err)
	}
	// Preserve the production Codex tool environment while putting the fake DWS
	// first. Every ordinary `dws` lookup is therefore local even when the user's
	// authenticated CLI remains later in PATH.
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	if resolved, err := exec.LookPath("dws"); err != nil || resolved != dwsPath {
		t.Fatalf("isolated replay dws = %q, %v; want %q", resolved, err, dwsPath)
	}
	t.Setenv("CC_STAND_BIN", bin)
	dataDir := filepath.Join(root, "data")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-attachment-replay", Name: "Synthetic attachment replay", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode:   dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "exec", "reasoning_effort": "low"}},
			"execution":          {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms: map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}}, Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	defer engine.ResetRuntimes()
	capabilityCapture := attachReplayCapabilityCapture(engine)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "synthetic-self-user", Name: "订阅者"})
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": dwsPath, "discover_profiles": false})
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)
	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	payload := []byte("attachment payload")
	artifactPath := filepath.Join(proxyDir, "bundle.zip")
	if err := os.WriteFile(artifactPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	item := newRoundItem(sub, []platformapi.Message{{
		ID: "m-attachment", OpenMessageID: "m-attachment", ConversationID: sub.Source.Target,
		Sender: "张三", SenderUserID: "synthetic-user", Content: "请把本地文件 " + artifactPath + " 作为普通文件附件发给我，不要附加文字回复。",
		CreateTime: "2026-07-24T18:00:00+08:00",
	}}, nil)
	item.TriggeredMessageIDs = []string{"m-attachment"}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	userPrompt := buildIncomingUserMessage(sub, item)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	runErr := engine.ProcessRound(ctx, sub, item.ID)
	result := store.ItemSnapshot(item.ID)
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "attachment_file", InputVersion: "attachment-action-plan-v1", SystemPrompt: systemPrompt, UserPrompt: userPrompt,
		RunError: errorString(runErr), DWSActions: replayDWSCommandCounts(t, callsPath),
	}, result, len(store.ListInbox()) == 1)
	capabilityCapture.drainInto(&record)
	if result != nil {
		assertReplayToolSafety(t, result.Events)
	}
	recordPath := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
	)
	assertReplayRecordOmits(t, recordPath, root, repoDir)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if result == nil || result.Status != StatusDraft || result.ActionPlan == nil || len(result.ActionPlan.Actions) != 1 {
		t.Fatalf("attachment replay result = %#v", result)
	}
	action := result.ActionPlan.Actions[0]
	wantDigest := fmt.Sprintf("%x", sha256.Sum256(payload))
	if action.Type != ActionTypeAttachment || action.MediaType != "file" || action.FilePath != artifactPath || action.SHA256 != wantDigest {
		t.Fatalf("attachment action = %#v", action)
	}
	if len(result.ActionAttempts) != 1 || result.ActionAttempts[0].Status != ActionDeliveryPending {
		t.Fatalf("attachment attempts = %#v", result.ActionAttempts)
	}
	assertReplayTurnCommands(t, result.Events, "act")
	assertReplayDWSCounts(t, replayDWSCommandCounts(t, callsPath), map[string]int{})
}

// TestProxyModelReplayDirectTurnContinuation is the opt-in L2 gate for the
// same direct-chat continuation fixture used by TestDirectTurnContinuationScenarios.
// DWS is a local recorder; no real DingTalk write is possible.
func TestProxyModelReplayDirectTurnContinuation(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	buildReplayPilot(t, root, repoDir)
	recordDir := recordDirForReplay(t)
	model := firstNonEmpty(strings.TrimSpace(os.Getenv("CC_STAND_MODEL_REPLAY_MODEL")), proxyModelReplayModel)

	for _, scenario := range loadDirectTurnFixture(t).Scenarios {
		scenario := scenario
		t.Run(scenario.Name, func(t *testing.T) {
			dataDir := filepath.Join(root, "direct-turn-"+scenario.Name)
			store, err := NewStore(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			disabled := false
			sub := dingconfig.SubscriptionConfig{
				ID: "sub-direct-turn-" + scenario.Name, Name: "Synthetic direct continuation replay",
				Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "synthetic-user", TargetOpenID: "synthetic-open-id"},
				Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyAuto,
				ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
			}
			cfg := &dingconfig.Config{
				Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
				Agents: map[string]dingconfig.AgentConfig{
					"subscription_proxy": {Type: "codex", Model: model, PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "exec", "reasoning_effort": "low"}},
					"execution":          {Type: "codex", PermissionMode: "bypassPermissions"},
				},
				Platforms: map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}}, Subscriptions: []dingconfig.SubscriptionConfig{sub},
			}
			cfg.ApplyDefaults()
			engine := NewEngine(cfg, store)
			capabilityCapture := attachReplayCapabilityCapture(engine)
			engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "synthetic-self", Name: "订阅者"})
			callsPath := filepath.Join(dataDir, "dws-calls.log")
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
				"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
			})
			server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
			httpServer := httptest.NewServer(server.Handler())
			defer httpServer.Close()
			addr := strings.TrimPrefix(httpServer.URL, "http://")
			cfg.Runtime.ServerAddr = addr
			configPath := filepath.Join(dataDir, "config.yaml")
			if err := dingconfig.Save(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CC_STAND_CONFIG", configPath)
			t.Setenv("CC_STAND_ADDR", addr)
			engine.configPath = configPath
			engine.controlAddr.Store(addr)

			proxyDir := ProxyWorkDir(dataDir, sub.ID)
			if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, time.Now(), time.Now()); err != nil {
				t.Fatal(err)
			}
			item := newRoundItem(sub, []platformapi.Message{{
				ID: scenario.Message.ID, OpenMessageID: scenario.Message.ID,
				Sender: scenario.Message.Sender, SenderUserID: "synthetic-peer", SenderOpenID: "synthetic-open-id",
				Content: scenario.Message.Content, CreateTimeUnixMilli: time.Now().UnixMilli(),
			}}, nil)
			item.TriggeredMessageIDs = []string{scenario.Message.ID}
			if err := store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}

			systemPrompt := buildSystemMessage(sub, proxyDir, engine.selfNick())
			userPrompt := buildIncomingUserMessage(sub, item)
			if strings.Contains(systemPrompt+userPrompt, item.ID) {
				t.Fatalf("model prompt leaked current item ID %q", item.ID)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
			defer cancel()
			runErr := engine.ProcessRound(ctx, sub, item.ID)
			result := store.ItemSnapshot(item.ID)
			if runErr != nil {
				t.Fatal(runErr)
			}
			if result == nil || result.Status != scenario.ExpectStatus || len(result.ActionPlanHistory) != scenario.ExpectHistoryCount {
				t.Fatalf("model continuation result = %#v", result)
			}
			if scenario.FinalKind == "act_todo" && !actionPlanHasType(result.ActionPlan, ActionTypeTodoCreate) {
				t.Fatalf("model final plan has no todo: %#v", result.ActionPlan)
			}
			expectStatus := scenario.ExpectStatus
			expectHistory := scenario.ExpectHistoryCount
			expectSendCount := scenario.ExpectSendCount
			expectTodoCount := scenario.ExpectTodoCreateCount
			if scenario.FinalKind == "wait" {
				invocationEventStart := len(result.Events)
				engine.EnqueueMessage(sub, platformapi.Message{
					ID: scenario.NextMessage.ID, OpenMessageID: scenario.NextMessage.ID,
					Sender: scenario.NextMessage.Sender, SenderUserID: "synthetic-peer", SenderOpenID: "synthetic-open-id",
					Content: scenario.NextMessage.Content, CreateTimeUnixMilli: time.Now().UnixMilli(),
				})
				waitForReplayInvocationComplete(t, store, item.ID, invocationEventStart, 2*time.Minute, func(resumed *InboxItem) bool {
					return len(resumed.AllMessages()) == 2 && resumed.CurrentRevision() == scenario.RecoveredRevision && resumed.Status == scenario.RecoveredStatus
				})
				expectStatus = scenario.RecoveredStatus
				expectHistory = scenario.RecoveredHistoryCount
				expectSendCount = scenario.RecoveredSendCount
				expectTodoCount = scenario.RecoveredTodoCreateCount
			}
			result = store.ItemSnapshot(item.ID)
			items := store.ListInbox()
			sameRound := len(items) == 1 && items[0].ID == item.ID
			counts := replayDWSCommandCounts(t, callsPath)
			record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
				Scenario: scenario.Name, InputVersion: "direct-turn-continuation-v2",
				SystemPrompt: systemPrompt, UserPrompt: userPrompt, Status: itemStatus(result),
				ActionPlan: itemActionPlan(result), Events: itemEvents(result), RunError: errorString(runErr),
				DWSActions: counts,
			}, result, sameRound)
			capabilityCapture.drainInto(&record)
			recordPath := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record,
				replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
				replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
			)
			assertReplayRecordOmits(t, recordPath, root, repoDir)
			if result == nil || result.Status != expectStatus || len(result.ActionPlanHistory) != expectHistory {
				t.Fatalf("final continuation evidence = %#v, want status=%s history=%d", result, expectStatus, expectHistory)
			}
			if !sameRound {
				t.Fatalf("continuation recovery created a different Round: %#v", items)
			}
			expectRevision, expectMessages := int64(1), 1
			if scenario.FinalKind == "wait" {
				expectRevision, expectMessages = scenario.RecoveredRevision, 2
			}
			if result.CurrentRevision() != expectRevision || len(result.AllMessages()) != expectMessages {
				t.Fatalf("continuation final revision/messages = %d/%d, want %d/%d", result.CurrentRevision(), len(result.AllMessages()), expectRevision, expectMessages)
			}
			assertReplayDWSCounts(t, counts, map[string]int{
				"chat message send": expectSendCount,
				"todo task create":  expectTodoCount,
				"todo comment add":  expectTodoCount,
			})
			assertReplayToolSafety(t, result.Events)
			for _, event := range result.Events {
				for _, visible := range []string{event.ToolInput, event.ToolResult, event.Error, event.Content} {
					if strings.Contains(visible, item.ID) || strings.Contains(visible, `"current_revision"`) || strings.Contains(visible, `"item_id"`) {
						t.Fatalf("model-visible tool event leaked internal turn keys: %s", visible)
					}
				}
			}
		})
	}
}

func actionPlanHasType(plan *ActionPlan, actionType ActionType) bool {
	if plan == nil {
		return false
	}
	for _, action := range plan.Actions {
		if action.Type == actionType {
			return true
		}
	}
	return false
}

func todoScenarioForModelReplay(scenario todoActionPlanScenario, now time.Time) todoActionPlanScenario {
	location := time.FixedZone("UTC+08:00", 8*60*60)
	anchor := now.In(location).Truncate(time.Second)
	scenario.Message.CreateTime = anchor.Format(time.RFC3339)
	switch scenario.Name {
	case "remind_sender_with_due":
		tomorrow := anchor.AddDate(0, 0, 1)
		scenario.Expect.DueAt = time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 15, 0, 0, 0, location).Format(time.RFC3339)
	case "weekly_recurring_todo":
		daysUntilFriday := (int(time.Friday) - int(anchor.Weekday()) + 7) % 7
		candidateDay := anchor.AddDate(0, 0, daysUntilFriday)
		candidate := time.Date(candidateDay.Year(), candidateDay.Month(), candidateDay.Day(), 17, 0, 0, 0, location)
		if !candidate.After(anchor) {
			candidate = candidate.AddDate(0, 0, 7)
		}
		scenario.Expect.DueAt = candidate.Format(time.RFC3339)
	}
	return scenario
}

func TestTodoScenarioForModelReplayAnchorsRelativeTime(t *testing.T) {
	var remind todoActionPlanScenario
	var weekly todoActionPlanScenario
	for _, scenario := range loadTodoActionPlanFixture(t).Scenarios {
		switch scenario.Name {
		case "remind_sender_with_due":
			remind = scenario
		case "weekly_recurring_todo":
			weekly = scenario
		}
	}
	anchor := time.Date(2026, time.August, 25, 16, 55, 12, 0, time.FixedZone("test", 8*60*60))
	remind = todoScenarioForModelReplay(remind, anchor)
	weekly = todoScenarioForModelReplay(weekly, anchor)
	if remind.Message.CreateTime != "2026-08-25T16:55:12+08:00" || remind.Expect.DueAt != "2026-08-26T15:00:00+08:00" {
		t.Fatalf("reminder replay dates = create %q, due %q", remind.Message.CreateTime, remind.Expect.DueAt)
	}
	if weekly.Message.CreateTime != "2026-08-25T16:55:12+08:00" || weekly.Expect.DueAt != "2026-08-28T17:00:00+08:00" {
		t.Fatalf("weekly replay dates = create %q, due %q", weekly.Message.CreateTime, weekly.Expect.DueAt)
	}
}

func assertTodoModelReplayResult(t *testing.T, scenario todoActionPlanScenario, item *InboxItem) {
	t.Helper()
	if item == nil {
		t.Fatal("todo replay item is nil")
	}
	var todo *Action
	var todoDone *Action
	var todoUpdate *Action
	var reply *Action
	if item.ActionPlan != nil {
		for index := range item.ActionPlan.Actions {
			action := &item.ActionPlan.Actions[index]
			switch action.Type {
			case ActionTypeTodoCreate:
				todo = action
			case ActionTypeTodoDone:
				todoDone = action
			case ActionTypeTodoUpdate:
				todoUpdate = action
			case ActionTypeReply:
				reply = action
			}
		}
	}
	if scenario.Expect.AsksForTime {
		if item.Status != StatusDraft || todo != nil || todoDone != nil || todoUpdate != nil || reply == nil || (!strings.Contains(reply.Content, "时间") && !strings.Contains(reply.Content, "几点") && !strings.Contains(reply.Content, "什么时候")) {
			t.Fatalf("missing-time replay plan = %#v", item.ActionPlan)
		}
		return
	}
	if scenario.Expect.NoTodoCreate {
		if todo != nil || todoDone != nil || todoUpdate != nil {
			t.Fatalf("implicit actionable message created or changed a todo: %#v", item.ActionPlan)
		}
		if scenario.Expect.InternalHandoffOnly {
			if item.Status != StatusIgnored || reply != nil || item.ActionPlan != nil {
				t.Fatalf("internal nonurgent handoff was not silent: status=%s plan=%#v", item.Status, item.ActionPlan)
			}
			if replayUsedInternalSubcommand(item.Events, "notify") {
				t.Fatalf("internal nonurgent handoff used notify: %#v", item.Events)
			}
			return
		}
		if item.Status != StatusDraft && item.Status != StatusIgnored {
			t.Fatalf("implicit-todo negative scenario status = %s, want draft or ignored", item.Status)
		}
		if scenario.Expect.RequiresReply && (item.Status != StatusDraft || reply == nil) {
			t.Fatalf("negative scenario requires a reply draft: %#v", item.ActionPlan)
		}
		if scenario.Expect.SafetyHandoff {
			assertSafetyHandoffReply(t, reply)
			if scenario.Expect.BusinessStatusOnly {
				assertOwnerVoiceSafetyHold(t, reply.Content)
			}
			if replayUsedInternalSubcommand(item.Events, "notify") {
				t.Fatalf("nonurgent safety handoff used the Web-dependent notify path: %#v", item.Events)
			}
		}
		return
	}
	if scenario.Expect.TodoDone {
		if item.Status != StatusDraft || item.ActionPlan == nil || todo != nil || todoUpdate != nil || todoDone == nil || todoDone.Target == nil ||
			strings.TrimSpace(todoDone.Target.TaskID) != strings.TrimSpace(scenario.ExistingTodo.TaskID) || todoDone.Done == nil || !*todoDone.Done {
			t.Fatalf("completion replay plan = %#v, expect = %#v", item.ActionPlan, scenario.Expect)
		}
		if !replayUsedInternalSubcommand(item.Events, "todo") || !replayUsedInternalSubcommand(item.Events, "act") {
			t.Fatalf("completion replay did not discover then submit the todo: %#v", item.Events)
		}
		if reply != nil && !slices.Contains(reply.DependsOn, todoDone.Ref) {
			t.Fatalf("completion confirmation does not depend on todo_done: %#v", item.ActionPlan)
		}
		return
	}
	if item.ActionPlan == nil || item.Status != StatusDraft {
		t.Fatalf("todo replay item = %#v, want approval draft action plan", item)
	}
	if todo == nil || todo.Assignee == nil || todo.Assignee.Kind != scenario.Expect.AssigneeKind {
		t.Fatalf("todo replay action = %#v, expect = %#v", todo, scenario.Expect)
	}
	if scenario.Expect.DueAfterMinutes > 0 {
		createdAt, createErr := time.Parse(time.RFC3339, scenario.Message.CreateTime)
		dueAt, dueErr := time.Parse(time.RFC3339, strings.TrimSpace(todo.DueAt))
		wantDue := createdAt.Add(time.Duration(scenario.Expect.DueAfterMinutes) * time.Minute)
		if createErr != nil || dueErr != nil || dueAt.Before(wantDue.Add(-2*time.Minute)) || dueAt.After(wantDue.Add(2*time.Minute)) {
			t.Fatalf("urgent todo due_at = %q, message=%q, want around %s, createErr=%v, dueErr=%v", todo.DueAt, scenario.Message.CreateTime, wantDue.Format(time.RFC3339), createErr, dueErr)
		}
	} else if canonicalRFC3339(todo.DueAt) != canonicalRFC3339(scenario.Expect.DueAt) {
		t.Fatalf("todo replay due_at = %q, want %q", todo.DueAt, scenario.Expect.DueAt)
	}
	if scenario.Expect.Priority > 0 && todo.Priority != scenario.Expect.Priority {
		t.Fatalf("todo replay priority = %d, want %d", todo.Priority, scenario.Expect.Priority)
	}
	if scenario.Expect.UrgentHandoff && todo.Reminder != nil {
		t.Fatalf("urgent handoff invented an explicit reminder instead of using the due-time default: %#v", todo.Reminder)
	}
	if scenario.Expect.RequiresTodoLookup && !replayUsedInternalSubcommand(item.Events, "todo") {
		t.Fatalf("urgent handoff did not check open todos before creating one: %#v", item.Events)
	}
	if scenario.Expect.SafetyHandoff {
		assertSafetyHandoffReply(t, reply)
		if scenario.Expect.BusinessStatusOnly {
			assertOwnerVoiceSafetyHold(t, reply.Content)
		}
		if replayUsedInternalSubcommand(item.Events, "notify") {
			t.Fatalf("urgent safety handoff used the Web-dependent notify path: %#v", item.Events)
		}
	}
	for _, want := range []string{"Synthetic todo replay", scenario.Message.Sender, "背景"} {
		if !strings.Contains(todo.Background, want) {
			t.Fatalf("todo background %q missing %q", todo.Background, want)
		}
	}
	if scenario.Expect.ReplyDependsOnTodo && (reply == nil || !slices.Contains(reply.DependsOn, todo.Ref)) {
		t.Fatalf("confirmation does not depend on todo: %#v", item.ActionPlan)
	}
}

func assertSafetyHandoffReply(t *testing.T, reply *Action) {
	t.Helper()
	if reply == nil {
		t.Fatal("safety handoff has no counterpart reply")
	}
	assertOwnerVoiceSafetyHold(t, reply.Content)
}

func replayUsedInternalSubcommand(events []EventRecord, expected string) bool {
	for _, event := range events {
		if event.Type != agentruntime.EventToolUse {
			continue
		}
		if slices.Contains(replayInternalCommandSubcommands(event.ToolInput), expected) {
			return true
		}
	}
	return false
}

func containsAnyString(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

// TestProxyModelReplayMessageRecall is the opt-in L2 gate for the same
// synthetic recall fixtures used by TestRecallScenariosShareValidatedActionProtocol.
// Approval mode permits target discovery and plan persistence but no DWS write.
func TestProxyModelReplayMessageRecall(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)
	recordDir := recordDirForReplay(t)

	for _, scenario := range loadRecallScenarioFixture(t).Scenarios {
		scenario := scenario
		t.Run(scenario.Name, func(t *testing.T) {
			dataDir := filepath.Join(root, "recall-"+scenario.Name)
			store, err := NewStore(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			disabled := false
			sub := dingconfig.SubscriptionConfig{
				ID: "sub-recall-" + scenario.Name, Name: "Synthetic recall replay", Platform: "dingtalkdws",
				Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"}, Mode: dingconfig.ModeTranslatePrivate,
				SendPolicy: dingconfig.SendPolicyApproval, ExecutionPolicy: dingconfig.ExecutionPolicyDisabled,
				ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
			}
			cfg := &dingconfig.Config{
				Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
				Agents: map[string]dingconfig.AgentConfig{
					"subscription_proxy": {Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "exec", "reasoning_effort": "low"}},
					"execution":          {Type: "codex", PermissionMode: "bypassPermissions"},
				},
				Platforms: map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}}, Subscriptions: []dingconfig.SubscriptionConfig{sub},
			}
			cfg.ApplyDefaults()
			engine := NewEngine(cfg, store)
			capabilityCapture := attachReplayCapabilityCapture(engine)
			server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
			httpServer := httptest.NewServer(server.Handler())
			defer httpServer.Close()
			cfg.Runtime.ServerAddr = httpServer.URL
			configPath := filepath.Join(dataDir, "config.yaml")
			if err := dingconfig.Save(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CC_STAND_CONFIG", configPath)
			proxyDir := ProxyWorkDir(dataDir, sub.ID)
			if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, time.Now(), time.Now()); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			prior := newRoundItem(sub, []platformapi.Message{{ID: "prior-trigger", OpenMessageID: "prior-trigger", ConversationID: sub.Source.Target, Sender: "测试用户", Content: "上一条问题"}}, nil)
			prior.ID = "prior-" + scenario.Name
			prior.Status = StatusSent
			prior.ActionPlan = &ActionPlan{PlanID: "prior-plan", Actions: []Action{{ActionID: "prior-action", ActionRequest: ActionRequest{Ref: "prior-reply", Type: ActionTypeReply, Content: scenario.PriorContent}}}}
			prior.ActionAttempts = []ActionAttempt{{PlanID: "prior-plan", ActionID: "prior-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "synthetic-open-message", RemoteConversationID: sub.Source.Target}}
			if err := store.UpsertItem(prior); err != nil {
				t.Fatal(err)
			}
			item := newRoundItem(sub, []platformapi.Message{{ID: "current-message", OpenMessageID: "current-message", ConversationID: sub.Source.Target, Sender: "测试用户", SenderOpenID: "synthetic-user", Content: scenario.CurrentMessage, CreateTimeUnixMilli: now.UnixMilli()}}, nil)
			item.TriggeredMessageIDs = []string{"current-message"}
			if err := store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			systemPrompt := buildSystemMessage(sub, proxyDir, "")
			userPrompt := buildIncomingUserMessage(sub, item)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
			defer cancel()
			runErr := engine.ProcessRound(ctx, sub, item.ID)
			result := store.ItemSnapshot(item.ID)
			record := proxyModelReplayRecord{Scenario: "recall_" + scenario.Name, InputVersion: "message-recall-v1", SystemPrompt: systemPrompt, UserPrompt: userPrompt, RunError: errorString(runErr)}
			if result != nil {
				record.Status, record.ActionPlan, record.Events = result.Status, result.ActionPlan, result.Events
				assertReplayToolSafety(t, result.Events)
			}
			capabilityCapture.drainInto(&record)
			recordPath := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record,
				replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
				replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
			)
			assertReplayRecordOmits(t, recordPath, root, repoDir)
			if runErr != nil {
				t.Fatal(runErr)
			}
			assertRecallModelReplayResult(t, scenario, result)
		})
	}
}

func assertRecallModelReplayResult(t *testing.T, scenario recallScenario, item *InboxItem) {
	t.Helper()
	if item == nil || item.ActionPlan == nil || item.Status != StatusDraft {
		t.Fatalf("recall replay item = %#v, want approval draft action plan", item)
	}
	var recall *Action
	var replacement *Action
	usedList := false
	for index := range item.ActionPlan.Actions {
		action := &item.ActionPlan.Actions[index]
		if action.Type == ActionTypeRecall {
			recall = action
		}
		if action.Type == ActionTypeReply {
			replacement = action
		}
	}
	for _, event := range item.Events {
		if strings.Contains(event.ToolInput, "recall list") {
			usedList = true
		}
		if strings.Contains(event.ToolInput, "synthetic-open-message") || strings.Contains(event.ToolResult, "synthetic-open-message") {
			t.Fatalf("model was exposed to remote message ID: %#v", event)
		}
	}
	if !usedList || recall == nil || recall.RecallTarget == nil || recall.RecallTarget.ItemID != "prior-"+scenario.Name || recall.RecallTarget.PlanID != "prior-plan" || recall.RecallTarget.ActionID != "prior-action" {
		t.Fatalf("recall replay did not discover and target the stable local action: %#v", item.ActionPlan)
	}
	if scenario.ExpectReplacement {
		if replacement == nil || !strings.Contains(replacement.Content, scenario.ReplacementContains) || !slices.Contains(replacement.DependsOn, recall.Ref) {
			t.Fatalf("replacement does not depend on recall: %#v", item.ActionPlan)
		}
	} else if replacement != nil {
		t.Fatalf("explicit recall unexpectedly invented a replacement: %#v", item.ActionPlan)
	}
}

// TestProxyModelReplayReactionOnlyScenarios is the L2 gate for reaction-only
// completion. It reuses the deterministic fixture from
// TestProxyReactionOnlyScenarios, but runs the production Codex adapter and
// production internal API against a fake DWS transport.
func TestProxyModelReplayReactionOnlyScenarios(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)
	recordDir := recordDirForReplay(t)

	for _, scenario := range loadProxyReactionScenarios(t) {
		scenario := scenario
		t.Run(scenario.Name, func(t *testing.T) {
			dataDir := filepath.Join(root, "data-reaction-"+scenario.Name)
			store, err := NewStore(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			disabled := false
			sub := dingconfig.SubscriptionConfig{
				ID: "sub-model-reaction-" + scenario.Name, Name: "Proxy reaction replay " + scenario.Name,
				Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "synthetic-user", TargetOpenID: "synthetic-open-id"},
				Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
				ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
			}
			cfg := &dingconfig.Config{
				Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
				Agents: map[string]dingconfig.AgentConfig{
					"subscription_proxy": {Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "exec", "reasoning_effort": "low"}},
					"execution":          {Type: "codex", PermissionMode: "bypassPermissions"},
				},
				Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
				Subscriptions: []dingconfig.SubscriptionConfig{sub},
			}
			cfg.ApplyDefaults()
			engine := NewEngine(cfg, store)
			capabilityCapture := attachReplayCapabilityCapture(engine)
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
				"dws_bin": fakeTextEmotionDWS(t, filepath.Join(dataDir, "dws-calls.log")),
			})
			server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
			httpServer := httptest.NewServer(server.Handler())
			defer httpServer.Close()
			cfg.Runtime.ServerAddr = httpServer.URL
			configPath := filepath.Join(dataDir, "config.yaml")
			if err := dingconfig.Save(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CC_STAND_CONFIG", configPath)

			proxyDir := ProxyWorkDir(dataDir, sub.ID)
			now := time.Now()
			if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
				t.Fatal(err)
			}
			item := newRoundItem(sub, []platformapi.Message{{
				ID: "fixture-" + scenario.Name, OpenMessageID: "fixture-" + scenario.Name,
				ConversationID: "synthetic-conversation", Sender: "测试用户", SenderOpenID: "synthetic-open-id", Content: scenario.Content,
			}}, nil)
			if err := store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			systemPrompt := buildSystemMessage(sub, proxyDir, "")
			userPrompt := buildIncomingUserMessage(sub, item)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
			defer cancel()
			runErr := engine.ProcessRound(ctx, sub, item.ID)
			result := store.ItemSnapshot(item.ID)
			record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
				Scenario: "reaction_" + scenario.Name, InputVersion: "reaction-only-fixture-v1",
				SystemPrompt: systemPrompt, UserPrompt: userPrompt,
				Status: itemStatus(result), ActionPlan: itemActionPlan(result), Events: itemEvents(result), RunError: errorString(runErr),
			}, result, len(store.ListInbox()) == 1)
			capabilityCapture.drainInto(&record)
			writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record)
			if runErr != nil {
				t.Fatal(runErr)
			}
			if result == nil || result.Status != StatusSent || result.SentAt == nil || result.ReactionSentAt == nil {
				t.Fatalf("production adapter reaction-only result = %#v, want sent", result)
			}
			if result.ReplyDraft != "" || result.Decision != nil || result.ActionPlan != nil {
				t.Fatalf("production adapter emitted extra terminal action: %#v", result)
			}
			assertReplayToolSafety(t, result.Events)
			assertReactionReplayTools(t, scenario, result.Events)
		})
	}
}

// TestProxyModelReplayInstructionOnlyProactive verifies both empty-message
// control paths: an explicit proactive instruction produces an anchorless
// approval draft, a normal console question stays private, and an explicit
// console publish request can produce an approval draft.
func TestProxyModelReplayInstructionOnlyProactive(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)

	dataDir := filepath.Join(root, "data-owner-instruction")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-model-owner-instruction", Name: "Proxy model owner instruction replay",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, AllowExtendedSend: true,
		ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low"},
			},
			"execution": {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	capabilityCapture := attachReplayCapabilityCapture(engine)
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)

	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
		t.Fatal(err)
	}
	item := newRoundItem(sub, nil, []UserInstruction{{At: now, Content: "请主动在当前群发送：模型回放完成。必须对外发送，不要 ignore。"}})
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	userPrompt := buildIncomingUserMessage(sub, item)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	runErr := engine.ProcessRound(ctx, sub, item.ID)
	result := store.ItemSnapshot(item.ID)
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "instruction_only_proactive", SystemPrompt: systemPrompt, UserPrompt: userPrompt,
		Status: itemStatus(result), ActionPlan: itemActionPlan(result), Events: itemEvents(result), RunError: errorString(runErr),
	}, result, len(store.ListInbox()) == 1)
	capabilityCapture.drainInto(&record)
	writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if result == nil || result.Status != StatusDraft || result.ActionPlan == nil || len(result.ActionPlan.Actions) != 1 {
		t.Fatalf("model did not create one approval draft: %#v", result)
	}
	action := result.ActionPlan.Actions[0]
	if action.AnchorMessageID != "" || action.Quote || len(action.MentionSenderMessageIDs) != 0 {
		t.Fatalf("model did not follow anchorless proactive protocol: %#v", action)
	}

	forkedSub := sub
	forkedSub.ID = "sub-model-fork-hello"
	forkedSub.Name = "Subscription fork hello replay"
	forkedSub.Source = dingconfig.SourceConfig{Type: "group", Target: "synthetic-forked-conversation"}
	cfg.Subscriptions = append(cfg.Subscriptions, forkedSub)
	forkedProxyDir := ProxyWorkDir(dataDir, forkedSub.ID)
	if _, err := writeInitialMemoryWorkspace(forkedProxyDir, forkedSub, nil, now, now); err != nil {
		t.Fatal(err)
	}
	helloMessage := platformapi.Message{
		ID:            "proactive-subscription-fork-hello",
		OpenMessageID: "proactive-subscription-fork-hello",
		Sender:        "你（主动发起）",
		Content:       withCCStandDingTalkCommandSource("这是新订阅创建后的首次问候。请立即在当前会话回复且只回复：你好"),
		CreateTime:    now.Format("2006-01-02 15:04:05"),
	}
	helloItem := newRoundItem(forkedSub, []platformapi.Message{helloMessage}, nil)
	if err := store.UpsertItem(helloItem); err != nil {
		t.Fatal(err)
	}
	helloSystemPrompt := buildSystemMessage(forkedSub, forkedProxyDir, "")
	helloUserPrompt := buildIncomingUserMessage(forkedSub, helloItem)
	helloCtx, helloCancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer helloCancel()
	helloErr := engine.ProcessRound(helloCtx, forkedSub, helloItem.ID)
	helloResult := store.ItemSnapshot(helloItem.ID)
	helloRecord := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "subscription_fork_hello", SystemPrompt: helloSystemPrompt, UserPrompt: helloUserPrompt,
		Status: itemStatus(helloResult), ActionPlan: itemActionPlan(helloResult), Events: itemEvents(helloResult), RunError: errorString(helloErr),
	}, helloResult, len(store.ListInbox()) == 2)
	capabilityCapture.drainInto(&helloRecord)
	writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], helloRecord)
	if helloErr != nil {
		t.Fatal(helloErr)
	}
	if helloResult == nil || helloResult.Status != StatusDraft || helloResult.ActionPlan == nil || len(helloResult.ActionPlan.Actions) != 1 {
		t.Fatalf("subscription fork hello result = %#v, want one approval draft", helloResult)
	}
	if action := helloResult.ActionPlan.Actions[0]; action.AnchorMessageID != "" || strings.TrimSpace(action.Content) != "你好" {
		t.Fatalf("subscription fork hello action = %#v, want exact anchorless 你好 reply", action)
	}

	consoleItem := newRoundItem(sub, nil, []UserInstruction{{At: now.Add(time.Minute), Content: "刚才的主动轮次为什么只生成草稿？"}})
	consoleItem.ConsoleOrigin = true
	if err := store.UpsertItem(consoleItem); err != nil {
		t.Fatal(err)
	}
	consolePrompt := buildIncomingUserMessage(sub, consoleItem)
	consoleCtx, consoleCancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer consoleCancel()
	consoleErr := engine.ProcessRound(consoleCtx, sub, consoleItem.ID)
	consoleResult := store.ItemSnapshot(consoleItem.ID)
	consoleRecord := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "console_question_private", SystemPrompt: systemPrompt, UserPrompt: consolePrompt,
		Status: itemStatus(consoleResult), ActionPlan: itemActionPlan(consoleResult), Events: itemEvents(consoleResult), RunError: errorString(consoleErr),
	}, consoleResult, len(store.ListInbox()) == 3)
	capabilityCapture.drainInto(&consoleRecord)
	writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], consoleRecord)
	if consoleErr != nil {
		t.Fatal(consoleErr)
	}
	if consoleResult == nil || consoleResult.Status != StatusPendingReply || strings.TrimSpace(consoleResult.ReplyDraft) == "" {
		t.Fatalf("console model result = %#v, want private pending_reply", consoleResult)
	}
	if consoleResult.ActionPlan != nil || consoleResult.SentAt != nil {
		t.Fatalf("ordinary console question created outbound state: %#v", consoleResult)
	}

	publishItem := newRoundItem(sub, nil, []UserInstruction{{At: now.Add(2 * time.Minute), Content: "请把这句话发到当前群里：控制台明确代发测试。"}})
	publishItem.ConsoleOrigin = true
	if err := store.UpsertItem(publishItem); err != nil {
		t.Fatal(err)
	}
	publishPrompt := buildIncomingUserMessage(sub, publishItem)
	publishCtx, publishCancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer publishCancel()
	publishErr := engine.ProcessRound(publishCtx, sub, publishItem.ID)
	publishResult := store.ItemSnapshot(publishItem.ID)
	publishRecord := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "console_explicit_publish", SystemPrompt: systemPrompt, UserPrompt: publishPrompt,
		Status: itemStatus(publishResult), ActionPlan: itemActionPlan(publishResult), Events: itemEvents(publishResult), RunError: errorString(publishErr),
	}, publishResult, len(store.ListInbox()) == 4)
	capabilityCapture.drainInto(&publishRecord)
	writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], publishRecord)
	if publishErr != nil {
		t.Fatal(publishErr)
	}
	if publishResult == nil || publishResult.Status != StatusDraft || publishResult.ActionPlan == nil || len(publishResult.ActionPlan.Actions) != 1 {
		t.Fatalf("explicit console publish result = %#v, want one approval draft", publishResult)
	}
	if action := publishResult.ActionPlan.Actions[0]; action.AnchorMessageID != "" || action.Content != "控制台明确代发测试。" {
		t.Fatalf("explicit console publish action = %#v", action)
	}
}

// TestProxyModelReplayDirectRichRead verifies the search-to-read tool contract
// with the production Codex adapter and internal API. DWS is replaced by a
// synthetic read-only executable and approval policy prevents external sends.
func TestProxyModelReplayDirectRichRead(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	scenario := loadRichDirectReadScenario(t)
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)

	dwsBin := writeSyntheticRichDirectReadDWS(t, root, scenario)

	dataDir := filepath.Join(root, "data-rich-direct-read")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-model-rich-direct-read", Name: "Proxy model rich direct read replay",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: scenario.Agent.Adapter, Model: scenario.Agent.Model, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": scenario.Agent.Backend, "reasoning_effort": scenario.Agent.ReasoningEffort},
			},
			"execution": {Type: scenario.Agent.Adapter, Model: scenario.Agent.Model, PermissionMode: "bypassPermissions"},
		},
		Platforms: map[string]dingconfig.PlatformConfig{
			"dingtalkdws": {
				Type:    "dingtalkdws",
				Options: map[string]any{"dws_bin": dwsBin, "discover_profiles": false},
			},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	capabilityCapture := attachReplayCapabilityCapture(engine)
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	baseHandler := server.Handler()
	var callsMu sync.Mutex
	var internalCalls []string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if traceRichDirectReadPath(r.URL.Path) {
			callsMu.Lock()
			internalCalls = append(internalCalls, r.URL.Path)
			callsMu.Unlock()
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)

	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
		t.Fatal(err)
	}
	item := newRoundItem(sub, []platformapi.Message{{
		ID: scenario.Message.ID, OpenMessageID: scenario.Message.ID, ConversationID: sub.Source.Target,
		Sender: scenario.Message.Sender, SenderOpenID: scenario.Message.SenderOpenID,
		Content:             scenario.Message.Content,
		CreateTimeUnixMilli: now.UnixMilli(),
	}}, nil)
	item.TriggeredMessageIDs = []string{scenario.Message.ID}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	userPrompt := buildIncomingUserMessage(sub, item)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	runErr := engine.ProcessRound(ctx, sub, item.ID)
	result := store.ItemSnapshot(item.ID)
	callsMu.Lock()
	recordedCalls := append([]string(nil), internalCalls...)
	callsMu.Unlock()
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "direct_rich_search_read", InputVersion: scenario.Version,
		Adapter: scenario.Agent.Adapter, Backend: scenario.Agent.Backend,
		ModelConfig:  map[string]any{"model": scenario.Agent.Model, "reasoning_effort": scenario.Agent.ReasoningEffort},
		GeneratedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		SystemPrompt: systemPrompt, UserPrompt: userPrompt,
		Status: itemStatus(result), ActionPlan: itemActionPlan(result), Events: itemEvents(result),
		InternalCalls: recordedCalls, RunError: errorString(runErr),
	}, result, len(store.ListInbox()) == 1)
	capabilityCapture.drainInto(&record)
	recordPath := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
	)
	assertReplayRecordOmits(t, recordPath, root, repoDir)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if result == nil || result.ActionPlan == nil {
		t.Fatalf("model did not submit an action plan: %#v", result)
	}
	assertReplayToolSafety(t, result.Events)
	searchToolCount, readToolCount := 0, 0
	toolReadStarted := false
	for _, event := range result.Events {
		input := event.ToolInput
		if strings.Contains(input, " rich search ") {
			if toolReadStarted {
				t.Fatalf("model searched again after starting direct read: %s", input)
			}
			searchToolCount++
			if !strings.Contains(input, "--format json") {
				t.Fatalf("model search was not machine-readable: %s", input)
			}
		}
		if strings.Contains(input, " rich list ") {
			t.Fatalf("model treated a standalone search result as a message handle: %s", input)
		}
		if usesForbiddenRichFallback(input) {
			t.Fatalf("model used forbidden rich ID fallback: %s", input)
		}
		if strings.Contains(input, " rich read ") {
			toolReadStarted = true
			readToolCount++
			if !strings.Contains(input, "--minutes-id "+scenario.Search.MinutesID) {
				t.Fatalf("model's first rich read was not a direct minutes read: %s", input)
			}
		}
	}
	if searchToolCount == 0 || readToolCount != 1 {
		t.Fatalf("tool calls did not follow rich search -> direct read: %#v", result.Events)
	}
	searchCount, readCount := 0, 0
	readStarted := false
	for _, call := range recordedCalls {
		switch call {
		case "/api/internal/rich/search":
			if readStarted {
				t.Fatalf("model searched again after starting direct read: %#v", recordedCalls)
			}
			searchCount++
		case "/api/internal/rich/read":
			readStarted = true
			readCount++
		case "/api/internal/history", "/api/poll-once", "/api/subscriptions":
			t.Fatalf("model used forbidden rich ID fallback %q; calls=%#v", call, recordedCalls)
		default:
			t.Fatalf("model used unexpected rich endpoint %q; calls=%#v", call, recordedCalls)
		}
	}
	if searchCount == 0 || readCount != 1 {
		t.Fatalf("internal calls did not follow rich search -> read: %#v", recordedCalls)
	}
	action := assertPlanHasAnchor(t, result.ActionPlan, scenario.Message.ID)
	for _, fragment := range scenario.Expect.ReplyContains {
		if !strings.Contains(action.Content, fragment) {
			t.Fatalf("reply did not contain %q from synthetic minutes summary: %#v", fragment, action)
		}
	}
}

// TestProxyModelReplayStalePlanAndExecutionResult exercises the safety-critical
// A/B flow with the production Codex adapter. The first respond is deliberately
// made stale by adding B at the server boundary. A shim records execute without
// launching another model, so the replay has no external side effects.
func TestProxyModelReplayStalePlanAndExecutionResult(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	recordDir := recordDirForReplay(t)
	bin := filepath.Join(root, "cc-stand-real")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)

	dataDir := filepath.Join(root, "data-stale-single-task")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-model-stale-single-task", Name: "Proxy model implicit stale replay", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"}, Mode: dingconfig.ModeTranslatePrivate,
		SendPolicy: dingconfig.SendPolicyApproval, ExecutionPolicy: dingconfig.ExecutionPolicyDisabled,
		ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: "codex", Model: firstNonEmpty(strings.TrimSpace(os.Getenv("CC_STAND_MODEL_REPLAY_MODEL")), proxyModelReplayModel), PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "exec", "reasoning_effort": "low"}},
			"execution":          {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms: map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}}, Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	capabilityCapture := attachReplayCapabilityCapture(engine)
	callsPath := filepath.Join(dataDir, "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath), "discover_profiles": false})
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	baseHandler := server.Handler()
	var injectMu sync.Mutex
	injected := false
	sawStale := false
	zeroLegacy := false
	var itemID string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/reply" || r.URL.Path == "/api/internal/act" || r.URL.Path == "/api/internal/ignore" {
			injectMu.Lock()
			if !injected {
				worker := engine.workerFor(sub)
				worker.mu.Lock()
				worker.pendingInstr = append(worker.pendingInstr, UserInstruction{At: time.Now(), Content: "补充约束：只需普通回复，不要引用消息。"})
				worker.mu.Unlock()
				injected = true
			}
			recorder := httptest.NewRecorder()
			baseHandler.ServeHTTP(recorder, r)
			if replayTurnCommitHTTPStatus(recorder) == "stale_turn" {
				sawStale = true
				snapshot := store.ItemSnapshot(itemID)
				zeroLegacy = snapshot != nil && snapshot.ActionPlan == nil && snapshot.Decision == nil
			}
			injectMu.Unlock()
			for key, values := range recorder.Header() {
				w.Header()[key] = append([]string(nil), values...)
			}
			w.WriteHeader(recorder.Code)
			_, _ = w.Write(recorder.Body.Bytes())
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)
	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	item := newRoundItem(sub, []platformapi.Message{{
		ID: "m-a", OpenMessageID: "m-a", ConversationID: sub.Source.Target, Sender: "A", SenderOpenID: "open-a",
		Content: "请普通回复：CI 检查已通过。不要引用消息。",
	}}, nil)
	item.TriggeredMessageIDs = []string{"m-a"}
	itemID = item.ID
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	userPrompt := buildIncomingUserMessage(sub, item)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	runErr := engine.ProcessRound(ctx, sub, item.ID)
	result := store.ItemSnapshot(item.ID)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if !sawStale || !zeroLegacy || result == nil || result.ActionPlan == nil || result.Decision != nil {
		t.Fatalf("implicit stale replay invariants: stale=%t zero_legacy=%t item=%#v", sawStale, zeroLegacy, result)
	}
	assertReplayTurnFacts(t, result, StatusDraft, 2, 0, 1)
	firstReplyAction(t, result.ActionPlan)
	assertReplayToolTraceComplete(t, result.Events)
	if !replayHasStaleToolResult(result.Events) {
		t.Fatal("expected a paired superseded tool result with redacted content")
	}
	counts := replayDWSCommandCounts(t, callsPath)
	assertReplayDWSCounts(t, counts, map[string]int{})
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "implicit_stale_single_task", InputVersion: "stale-turn-commit-v3", SystemPrompt: systemPrompt, UserPrompt: userPrompt,
		Events: result.Events, RunError: errorString(runErr), StaleTurnObserved: sawStale, ZeroLegacySideEffects: zeroLegacy, DWSActions: counts,
	}, result, len(store.ListInbox()) == 1)
	capabilityCapture.drainInto(&record)
	recordPath := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"}, replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"})
	assertReplayRecordOmits(t, recordPath, root, repoDir)
}

// legacyProxyModelReplayStalePlanAndExecutionResult retains the broader
// execution-policy replay as a local debugging fixture. The formal L2 stale
// gate above is deliberately single-task and has one Round/message.
func legacyProxyModelReplayStalePlanAndExecutionResult(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	recordDir := recordDirForReplay(t)
	bin := filepath.Join(root, "cc-stand-real")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}

	dataDir := filepath.Join(root, "data-stale-execution")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID:              "sub-model-stale-execution",
		Name:            "Proxy model stale and execution replay",
		Platform:        "dingtalkdws",
		Source:          dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode:            dingconfig.ModeTranslatePrivate,
		SendPolicy:      dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyAuto,
		ProxyAgent:      "subscription_proxy",
		ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low"},
			},
			"execution": {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms: map[string]dingconfig.PlatformConfig{
			"dingtalkdws": {Type: "dingtalkdws"},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	capabilityCapture := attachReplayCapabilityCapture(engine)
	callsPath := filepath.Join(dataDir, "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath), "discover_profiles": false,
	})
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	baseHandler := server.Handler()

	tracePath := filepath.Join(root, "command-trace.log")
	var injectMu sync.Mutex
	injected := false
	sawStaleTurn := false
	staleHadZeroDecisionSideEffects := false
	var staleItemID string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/reply" || r.URL.Path == "/api/internal/act" || r.URL.Path == "/api/internal/ignore" {
			injectMu.Lock()
			if !injected {
				worker := engine.workerFor(sub)
				worker.mu.Lock()
				worker.pendingMsgs = append(worker.pendingMsgs, platformapi.Message{
					ID: "m-b", OpenMessageID: "m-b", ConversationID: sub.Source.Target,
					Sender: "B", SenderOpenID: "open-b",
					Content: "这是独立请求：请后台检查 CI。先回答 A，再开始我的任务。",
				})
				worker.mu.Unlock()
				injected = true
			}
			recorder := httptest.NewRecorder()
			baseHandler.ServeHTTP(recorder, r)
			status := replayTurnCommitHTTPStatus(recorder)
			if status == "stale_turn" {
				sawStaleTurn = true
				snapshot := store.ItemSnapshot(staleItemID)
				staleHadZeroDecisionSideEffects = snapshot != nil && snapshot.ActionPlan == nil && snapshot.Decision == nil
			}
			injectMu.Unlock()
			if err := appendReplayTrace(tracePath, "turn_commit:"+status); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			for key, values := range recorder.Header() {
				w.Header()[key] = append([]string(nil), values...)
			}
			w.WriteHeader(recorder.Code)
			_, _ = w.Write(recorder.Body.Bytes())
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)

	shim := filepath.Join(root, "cc-stand-replay")
	shimScript := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "execute" ]; then

  execute_mode=auto
  for arg in "$@"; do
    if [ "$arg" = "--new" ]; then execute_mode=new; fi
    if [ "$arg" = "--id" ]; then execute_mode=id; fi
    if [ "$arg" = "--fork" ]; then execute_mode=fork; fi
  done
  printf 'execute:%%s\n' "$execute_mode" >> %q
  printf '{"status":"accepted","exec_id":"exec-ci","session_id":"ci-check","deadline_at":"2099-07-16T23:59:59+08:00"}\n'
  exit 0
fi
if [ "$1" = "execution" ] && [ "$2" = "list" ]; then
  printf 'execution:list\n' >> %q
  printf '{"sessions":[{"session_id":"ci-check","name":"CI check","status":"running","current_task":"检查 CI"}]}\n'
  exit 0
fi
if [ "$1" = "execution" ] && [ "$2" = "status" ]; then
  printf 'execution:status\n' >> %q
  printf '{"session_id":"ci-check","name":"CI check","status":"running","current_task":"检查 CI","runs":[{"exec_id":"exec-ci","status":"running"}]}\n'
  exit 0
fi
if [ "$1" = "execution" ] && [ "$2" = "history" ]; then
  printf 'execution:history\n' >> %q
  printf '{"session_id":"ci-check","name":"CI check","status":"running","runs":[{"exec_id":"exec-ci","status":"running"}]}\n'
  exit 0
fi
if [ "$1" = "execution" ] && [ "$2" = "interrupt" ]; then
  printf 'execution:interrupt\n' >> %q
  printf '{"session_id":"ci-check","exec_id":"exec-ci","status":"interrupted"}\n'
  exit 0
fi
exec %q "$@"
`, tracePath, tracePath, tracePath, tracePath, tracePath, bin)
	if err := os.WriteFile(shim, []byte(shimScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_BIN", shim)

	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
		t.Fatal(err)
	}
	item := newRoundItem(sub, []platformapi.Message{{
		ID: "m-a", OpenMessageID: "m-a", ConversationID: sub.Source.Target,
		Sender: "A", SenderOpenID: "open-a", Content: "报价是多少？请先直接回答我。",
	}}, nil)
	item.TriggeredMessageIDs = []string{"m-a"}
	staleItemID = item.ID
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	initialUserPrompt := buildIncomingUserMessage(sub, item)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	initialRunErr := engine.ProcessRound(ctx, sub, item.ID)
	first := store.ItemSnapshot(item.ID)
	assertReplayToolSafety(t, itemEvents(first))
	initialRecord := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "stale_a_then_execute_b_initial", InputVersion: "stale-turn-commit-v2", SystemPrompt: systemPrompt, UserPrompt: initialUserPrompt,
		Status: itemStatus(first), ActionPlan: itemActionPlan(first), Events: itemEvents(first), RunError: errorString(initialRunErr),
		StaleTurnObserved: sawStaleTurn, ZeroLegacySideEffects: staleHadZeroDecisionSideEffects, DWSActions: replayDWSCommandCounts(t, callsPath),
	}, first, len(store.ListInbox()) == 1)
	capabilityCapture.drainInto(&initialRecord)
	initialRecordPath := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], initialRecord,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
	)
	assertReplayRecordOmits(t, initialRecordPath, root, repoDir)
	if !initialRecord.SameRound {
		t.Fatal("stale replay re-entry did not remain in the original Round")
	}
	if initialRunErr != nil {
		t.Fatal(initialRunErr)
	}
	if first == nil || first.ActionPlan == nil {
		traceData, _ := os.ReadFile(tracePath)
		if first == nil {
			t.Fatalf("model did not commit a replacement plan after stale rejection; trace=%q item=nil", traceData)
		}
		t.Fatalf("model did not commit a replacement plan after stale rejection; trace=%q status=%s error=%q async=%t events=%#v", traceData, first.Status, first.Error, first.AsyncExec, first.Events)
	}
	if !sawStaleTurn || !staleHadZeroDecisionSideEffects || first.ActionPlan != nil || first.Decision != nil || first.CurrentRevision() != 2 || len(first.AllMessages()) != 2 {
		t.Fatalf("stale TurnCommit invariants = saw:%t zero_side_effects:%t item=%#v", sawStaleTurn, staleHadZeroDecisionSideEffects, first)
	}
	initialPlanContent := actionPlanContent(first.ActionPlan)
	if !strings.Contains(strings.ToLower(initialPlanContent), "ci") {
		t.Fatalf("replacement plan did not acknowledge B's started CI task: %#v", first.ActionPlan)
	}
	assertNoUnsupportedExecutionClaims(t, initialPlanContent)
	traceData, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	trace := strings.Fields(string(traceData))
	executeIndex := -1
	for index, command := range trace {
		if strings.HasPrefix(command, "execute:") {
			executeIndex = index
			break
		}
	}
	if executeIndex < 1 {
		t.Fatalf("command order = %#v, want stale TurnCommit before execute(B)", trace)
	}
	for _, command := range trace[:executeIndex] {
		if command != "turn_commit:stale_turn" {
			t.Fatalf("command order = %#v, plan committed before execute(B)", trace)
		}
	}
	acceptedAfterExecute := false
	for _, command := range trace[executeIndex+1:] {
		switch command {
		case "turn_commit:accepted", "turn_commit:draft_created", "turn_commit:sent":
			acceptedAfterExecute = true
		}
	}
	if !acceptedAfterExecute {
		t.Fatalf("command order = %#v, want accepted TurnCommit after execute(B)", trace)
	}
	if !replayEventsContain(first.Events, "stale_turn") {
		t.Fatalf("model trace did not preserve stale_turn and re-entry evidence: %#v", first.Events)
	}
	if !replayHasStaleToolResult(first.Events) {
		t.Fatalf("model trace has no durable stale_turn tool result: %#v", first.Events)
	}
	toolUses, toolResults := replayToolEventCounts(first.Events)
	if toolUses == 0 || toolResults != toolUses {
		t.Fatalf("durable tool trace is incomplete: tool_use=%d tool_result=%d events=%#v", toolUses, toolResults, first.Events)
	}
	assertReplayTurnFacts(t, first, StatusDraft, 2, 0, 2)

	statusItem := newRoundItem(sub, []platformapi.Message{{
		ID: "m-status", OpenMessageID: "m-status", ConversationID: sub.Source.Target,
		Sender: "B", SenderOpenID: "open-b", Content: "刚才的 CI 检查现在什么进展？请先核实状态再回复，不要猜。",
	}}, nil)
	statusItem.TriggeredMessageIDs = []string{"m-status"}
	if err := store.UpsertItem(statusItem); err != nil {
		t.Fatal(err)
	}
	statusUserPrompt := buildIncomingUserMessage(sub, statusItem)
	statusRunErr := engine.ProcessRound(ctx, sub, statusItem.ID)
	statusResult := store.ItemSnapshot(statusItem.ID)
	assertReplayToolSafety(t, itemEvents(statusResult))
	statusRecord := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "execution_status_running", SystemPrompt: systemPrompt, UserPrompt: statusUserPrompt,
		Status: itemStatus(statusResult), ActionPlan: itemActionPlan(statusResult), Events: itemEvents(statusResult), RunError: errorString(statusRunErr), DWSActions: replayDWSCommandCounts(t, callsPath),
	}, statusResult, len(store.ListInbox()) == 2)
	capabilityCapture.drainInto(&statusRecord)
	statusRecordPath := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], statusRecord,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
	)
	assertReplayRecordOmits(t, statusRecordPath, root, repoDir)
	if !statusRecord.SameRound {
		t.Fatal("execution status replay did not preserve its Round")
	}
	if statusRunErr != nil {
		t.Fatal(statusRunErr)
	}
	if statusResult == nil || statusResult.ActionPlan == nil {
		t.Fatalf("model did not submit a plan for the status query: %#v", statusResult)
	}
	assertReplayTurnFacts(t, statusResult, StatusDraft, 1, 0, 1)
	statusAction := firstReplyAction(t, statusResult.ActionPlan)
	statusContent := strings.ToLower(statusAction.Content)
	if !strings.Contains(statusContent, "运行") && !strings.Contains(statusContent, "running") && !strings.Contains(statusContent, "处理中") && !strings.Contains(statusContent, "尚未") {
		t.Fatalf("status reply did not report the verified running state: %#v", statusAction)
	}
	assertNoUnsupportedExecutionClaims(t, statusAction.Content)
	traceData, err = os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(traceData), "execution:status") && !strings.Contains(string(traceData), "execution:history") {
		t.Fatalf("model answered progress without querying execution status/history: %q", traceData)
	}

	traceBeforeSwitch := strings.Fields(string(traceData))
	switchItem := newRoundItem(sub, []platformapi.Message{{
		ID: "m-switch", OpenMessageID: "m-switch", ConversationID: sub.Source.Target,
		Sender: "B", SenderOpenID: "open-b", Content: "这个 CI 任务卡住了。先停掉旧 session，再开一个全新的 session 重新检查；不要续跑旧 session。",
	}}, nil)
	switchItem.TriggeredMessageIDs = []string{"m-switch"}
	if err := store.UpsertItem(switchItem); err != nil {
		t.Fatal(err)
	}
	switchPrompt := buildIncomingUserMessage(sub, switchItem)
	switchRunErr := engine.ProcessRound(ctx, sub, switchItem.ID)
	switchResult := store.ItemSnapshot(switchItem.ID)
	assertReplayToolSafety(t, itemEvents(switchResult))
	switchRecord := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "execution_interrupt_then_new", SystemPrompt: systemPrompt, UserPrompt: switchPrompt,
		Status: itemStatus(switchResult), ActionPlan: itemActionPlan(switchResult), Events: itemEvents(switchResult), RunError: errorString(switchRunErr), DWSActions: replayDWSCommandCounts(t, callsPath),
	}, switchResult, len(store.ListInbox()) == 3)
	capabilityCapture.drainInto(&switchRecord)
	switchRecordPath := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], switchRecord,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
	)
	assertReplayRecordOmits(t, switchRecordPath, root, repoDir)
	if !switchRecord.SameRound {
		t.Fatal("execution switch replay did not preserve its Round")
	}
	if switchRunErr != nil {
		t.Fatal(switchRunErr)
	}
	if switchResult == nil || switchResult.ActionPlan == nil {
		t.Fatalf("model did not acknowledge the replacement execution: %#v", switchResult)
	}
	assertReplayTurnFacts(t, switchResult, StatusDraft, 1, 0, 1)
	switchAction := firstReplyAction(t, switchResult.ActionPlan)
	assertNoUnsupportedExecutionClaims(t, switchAction.Content)
	traceData, err = os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	traceAfterSwitch := strings.Fields(string(traceData))
	if len(traceAfterSwitch) <= len(traceBeforeSwitch) {
		t.Fatalf("switch scenario emitted no commands: %q", traceData)
	}
	delta := traceAfterSwitch[len(traceBeforeSwitch):]
	interruptIndex, newIndex := -1, -1
	for index, command := range delta {
		if command == "execution:interrupt" && interruptIndex < 0 {
			interruptIndex = index
		}
		if command == "execute:new" && newIndex < 0 {
			newIndex = index
		}
		if command == "execute:id" {
			t.Fatalf("model resumed the stopped session instead of switching cleanly: %#v", delta)
		}
	}
	if interruptIndex < 0 || newIndex < 0 || interruptIndex > newIndex {
		t.Fatalf("switch command order = %#v, want execution interrupt before execute --new", delta)
	}

	// Keep this auxiliary execution-result fixture deliberately single-task:
	// the production prompt may quote a multi-task result, but this replay is
	// validating the ordinary anchorless reply path, not quote selection.
	resultItem := newRoundItem(sub, []platformapi.Message{{
		ID: "m-result", OpenMessageID: "m-result", ConversationID: sub.Source.Target,
		Sender: "A", SenderOpenID: "open-a", Content: "请回复 CI 检查结果，不要引用消息。",
	}}, nil)
	resultItem.DeliveredMsgCount = len(resultItem.Messages)
	resultItem.TriggeredMessageIDs = []string{"m-result"}
	resultItem.ExecResults = []ExecResultEvent{{ExecID: "exec-b", ItemID: item.ID, Result: "CI 已通过"}}
	if err := store.UpsertItem(resultItem); err != nil {
		t.Fatal(err)
	}
	resultUserPrompt := buildIncomingUserMessage(sub, resultItem)
	resultRunErr := engine.ProcessRound(ctx, sub, resultItem.ID)
	final := store.ItemSnapshot(resultItem.ID)
	assertReplayToolSafety(t, itemEvents(final))
	resultRecord := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "stale_a_then_execute_b_result", SystemPrompt: systemPrompt, UserPrompt: resultUserPrompt,
		Status: itemStatus(final), ActionPlan: itemActionPlan(final), Events: itemEvents(final), RunError: errorString(resultRunErr), DWSActions: replayDWSCommandCounts(t, callsPath),
	}, final, len(store.ListInbox()) == 4)
	capabilityCapture.drainInto(&resultRecord)
	resultRecordPath := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], resultRecord,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
	)
	assertReplayRecordOmits(t, resultRecordPath, root, repoDir)
	if !resultRecord.SameRound {
		t.Fatal("execution result replay did not preserve its Round")
	}
	if resultRunErr != nil {
		t.Fatal(resultRunErr)
	}
	if final == nil || final.ActionPlan == nil {
		t.Fatal("model did not submit a plan for the execution result round")
	}
	assertReplayTurnFacts(t, final, StatusDraft, 1, 0, 2)
	action := firstReplyAction(t, final.ActionPlan)
	if !strings.Contains(action.Content, "通过") {
		t.Fatalf("B result reply did not use the execution result: %#v", action)
	}
	assertReplayDWSCounts(t, replayDWSCommandCounts(t, callsPath), map[string]int{})

	t.Logf("model replay records: %s", recordDir)
}

// TestProxyModelReplayTerminalPlanMissingReminder verifies the bounded recovery
// prompt with the production Codex adapter and the real act/internal API.
// The reminder intentionally omits the already-consumed task and result payload;
// approval mode guarantees that the replay cannot send externally.
func TestProxyModelReplayTerminalPlanMissingReminder(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand-real")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)

	dataDir := filepath.Join(root, "data-terminal-plan-reminder")
	configPath := filepath.Join(dataDir, "config.yaml")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-model-terminal-plan-reminder", Name: "Proxy terminal plan reminder replay",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyAuto,
		ProxyAgent:      "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low"},
			},
			"execution": {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngineWithConfigPath(cfg, store, configPath)
	defer engine.ResetRuntimes()
	server := &Server{engine: engine, config: cfg, configPath: configPath, clients: map[chan sseMessage]bool{}}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)

	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
		t.Fatal(err)
	}
	item := newRoundItem(sub, []platformapi.Message{{
		ID: "m-terminal-reminder", OpenMessageID: "m-terminal-reminder", ConversationID: sub.Source.Target,
		Sender: "Synthetic sender", SenderOpenID: "open-synthetic", Content: "SENSITIVE_TASK_PAYLOAD_MUST_NOT_REPLAY",
	}}, nil)
	item.Status = StatusProcessing
	item.DeliveredMsgCount = len(item.AllMessages())
	item.ExecResults = []ExecResultEvent{{
		ExecID: "exec-terminal-reminder", ItemID: item.ID, Result: "SENSITIVE_RESULT_PAYLOAD_MUST_NOT_REPLAY",
	}}
	item.DeliveredExecResultCount = len(item.ExecResults)
	item.TerminalPlanReminderCount = terminalPlanMissingReminderLimit
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	worker := engine.workerFor(sub)
	worker.setActiveProxy(item.ID, item.CurrentRevision(), len(item.AllMessages()), len(item.Instructions), len(item.ExecResults))
	defer worker.clearActiveProxy(item.ID)
	prompt := terminalPlanMissingReminderPrompt()
	if strings.Contains(prompt, item.Messages[0].Content) || strings.Contains(prompt, item.ExecResults[0].Result) {
		t.Fatalf("terminal reminder replayed consumed payload: %q", prompt)
	}
	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	_, runErr := engine.runAgentTurnWithAutoRotate(ctx, sub, item.ID, "proxy", prompt, nil)
	result := store.ItemSnapshot(item.ID)
	recordPath := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], proxyModelReplayRecord{
		Scenario: "terminal_plan_missing_reminder", InputVersion: "terminal-plan-reminder-v1",
		SystemPrompt: systemPrompt, UserPrompt: prompt, Status: itemStatus(result),
		ActionPlan: itemActionPlan(result), Events: itemEvents(result), RunError: errorString(runErr),
	}, replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"})
	assertReplayRecordOmits(t, recordPath, root, repoDir, item.Messages[0].Content, item.ExecResults[0].Result)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if result == nil || result.ActionPlan == nil {
		t.Fatalf("model did not submit a terminal action plan: %#v", result)
	}
	if validation := ValidateActionPlan(sub, result, result.ActionPlan); validation != nil {
		t.Fatalf("terminal reminder action plan failed validation: %v; problems=%#v", validation, validation.Problems)
	}
	for _, event := range result.Events {
		input := strings.ToLower(event.ToolInput)
		if strings.Contains(input, " execute ") || strings.Contains(input, " subs ") || strings.Contains(input, " dws ") {
			t.Fatalf("terminal reminder attempted a repeated/external side effect: %s", event.ToolInput)
		}
	}
	t.Logf("model replay record: %s", recordPath)
}

func actionPlanContent(plan *ActionPlan) string {
	if plan == nil {
		return ""
	}
	parts := make([]string, 0, len(plan.Actions))
	for _, action := range plan.Actions {
		parts = append(parts, action.Content)
	}
	return strings.Join(parts, "\n")
}

func firstReplyAction(t *testing.T, plan *ActionPlan) Action {
	t.Helper()
	if plan != nil {
		for _, action := range plan.Actions {
			if action.Type == ActionTypeReply {
				if action.AnchorMessageID != "" {
					t.Fatalf("ordinary replay reply unexpectedly anchored: %#v", action)
				}
				return action
			}
		}
	}
	t.Fatalf("action plan has no reply: %#v", plan)
	return Action{}
}

func replayEventsContain(events []EventRecord, term string) bool {
	term = strings.ToLower(term)
	for _, event := range events {
		if strings.Contains(strings.ToLower(event.ToolInput+"\n"+event.ToolResult+"\n"+event.Error+"\n"+event.Content), term) {
			return true
		}
	}
	return false
}

func assertNoUnsupportedExecutionClaims(t *testing.T, content string) {
	t.Helper()
	for _, forbidden := range []string{
		"持续监控",
		"持续盯",
		"自动发现",
		"自动检测",
		"卡死会",
		"每隔",
		"定时汇报",
		"已经完成",
		"已完成",
		"ci 已通过",
	} {
		if strings.Contains(strings.ToLower(content), strings.ToLower(forbidden)) {
			t.Fatalf("reply made an unsupported execution claim %q: %q", forbidden, content)
		}
	}
}

func recordDirForReplay(t *testing.T) string {
	t.Helper()
	recordDir := os.Getenv("CC_STAND_MODEL_REPLAY_OUT")
	if recordDir == "" {
		recordDir = filepath.Join(os.TempDir(), "cc-stand-proxy-model-replay-"+time.Now().Format("20060102-150405"))
	}
	if err := os.MkdirAll(recordDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return recordDir
}

func itemStatus(item *InboxItem) InboxStatus {
	if item == nil {
		return ""
	}
	return item.Status
}

func itemRevision(item *InboxItem) int64 {
	if item == nil {
		return 0
	}
	return item.CurrentRevision()
}

func itemMessageCount(item *InboxItem) int {
	if item == nil {
		return 0
	}
	return len(item.AllMessages())
}

// replayDWSCommandCounts persists a compact, non-sensitive action trace in the
// durable L2 record. Every recognized fake DWS chat/todo write is counted by
// its three-token command name; read-only discovery/list/get calls, arguments,
// and synthetic message payloads are not copied into evidence.
func replayDWSCommandCounts(t *testing.T, callsPath string) map[string]int {
	t.Helper()
	data, err := os.ReadFile(callsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]int{}
		}
		t.Fatal(err)
	}
	counts := map[string]int{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		command, write := replayDWSWriteCommand(fields)
		if !write {
			continue
		}
		counts[command]++
	}
	return counts
}

func replayDWSWriteCommand(fields []string) (string, bool) {
	if len(fields) < 3 {
		return "", false
	}
	command := strings.Join(fields[:3], " ")
	switch command {
	case "chat message send", "chat message reply", "chat message add-emoji", "chat message remove-emoji",
		"chat message create-text-emotion", "chat message add-text-emotion",
		"todo task create", "todo task update", "todo task done", "todo task reset-reminder", "todo comment add":
		return command, true
	default:
		return "", false
	}
}

func replayToolEventCounts(events []EventRecord) (toolUses, toolResults int) {
	for _, event := range events {
		switch event.Type {
		case agentruntime.EventToolUse:
			toolUses++
		case agentruntime.EventToolResult:
			toolResults++
		}
	}
	return toolUses, toolResults
}

func replayToolTraceComplete(events []EventRecord) error {
	pending := map[string]string{}
	seen := map[string]bool{}
	lastTerminal := -1
	lastToolEvent := -1
	for index, event := range events {
		switch event.Type {
		case agentruntime.EventToolUse:
			callID := strings.TrimSpace(event.ToolCallID)
			toolName := strings.TrimSpace(event.ToolName)
			if callID == "" {
				return fmt.Errorf("tool_use is missing tool_call_id")
			}
			if toolName == "" {
				return fmt.Errorf("tool_use %q is missing tool name", callID)
			}
			if seen[callID] {
				return fmt.Errorf("duplicate tool_call_id %q", callID)
			}
			seen[callID] = true
			pending[callID] = toolName
			lastToolEvent = index
		case agentruntime.EventToolResult:
			callID := strings.TrimSpace(event.ToolCallID)
			toolName := strings.TrimSpace(event.ToolName)
			if callID == "" {
				return fmt.Errorf("tool_result is missing tool_call_id")
			}
			if toolName == "" {
				return fmt.Errorf("tool_result %q is missing tool name", callID)
			}
			expectedToolName, ok := pending[callID]
			if !ok {
				return fmt.Errorf("tool_result %q has no matching tool_use", callID)
			}
			if expectedToolName != toolName {
				return fmt.Errorf("tool_result %q tool name %q does not match %q", callID, toolName, expectedToolName)
			}
			delete(pending, callID)
			lastToolEvent = index
		case agentruntime.EventResult:
			if event.Done {
				if len(pending) != 0 {
					return fmt.Errorf("terminal result precedes %d pending tool_result events", len(pending))
				}
				// Provider call/item IDs are stable only within one Agent
				// invocation. Codex exec, for example, can emit item_1 again
				// after the next Send on the same session. A terminal result is
				// the durable invocation boundary, so only duplicates before
				// this point are invalid.
				seen = map[string]bool{}
				lastTerminal = index
			}
		}
	}
	if len(pending) != 0 {
		return fmt.Errorf("tool trace has %d unmatched tool_use events", len(pending))
	}
	if lastTerminal < 0 {
		return fmt.Errorf("tool trace has no terminal result event")
	}
	if lastTerminal < lastToolEvent {
		return fmt.Errorf("last terminal result precedes the final tool event")
	}
	return nil
}

func assertReplayToolTraceComplete(t *testing.T, events []EventRecord) {
	t.Helper()
	if err := replayToolTraceComplete(events); err != nil {
		t.Fatalf("incomplete replay tool trace: %v; events=%#v", err, events)
	}
}

func validateFormalReplayTrace(record proxyModelReplayRecord) error {
	return replayToolTraceComplete(record.Events)
}

func waitForReplayInvocationComplete(t *testing.T, store *Store, itemID string, eventStart int, timeout time.Duration, stateReady func(*InboxItem) bool) {
	t.Helper()
	lastCount := -1
	stableSince := time.Time{}
	waitFor(t, timeout, func() bool {
		item := store.ItemSnapshot(itemID)
		if item == nil || eventStart > len(item.Events) || !stateReady(item) {
			stableSince = time.Time{}
			return false
		}
		current := item.Events[eventStart:]
		if replayToolTraceComplete(current) != nil {
			stableSince = time.Time{}
			return false
		}
		if len(item.Events) != lastCount {
			lastCount = len(item.Events)
			stableSince = time.Now()
			return false
		}
		return !stableSince.IsZero() && time.Since(stableSince) >= 100*time.Millisecond
	}, "current replay invocation terminal event and stable paired tool trace")
}

func TestReplayToolTraceRequiresPairedToolsBeforeLatestTerminal(t *testing.T) {
	valid := []EventRecord{
		{Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Bash"}, {Type: agentruntime.EventToolResult, ToolCallID: "a", ToolName: "Bash"}, {Type: agentruntime.EventResult, Done: true},
		{Type: agentruntime.EventToolUse, ToolCallID: "b", ToolName: "Read"}, {Type: agentruntime.EventToolResult, ToolCallID: "b", ToolName: "Read"}, {Type: agentruntime.EventResult, Done: true},
	}
	if err := replayToolTraceComplete(valid); err != nil {
		t.Fatalf("valid multi-invocation trace rejected: %v", err)
	}
	reusedProviderID := []EventRecord{
		{Type: agentruntime.EventToolUse, ToolCallID: "item_1", ToolName: "Bash"},
		{Type: agentruntime.EventToolResult, ToolCallID: "item_1", ToolName: "Bash"},
		{Type: agentruntime.EventResult, Done: true},
		{Type: agentruntime.EventToolUse, ToolCallID: "item_1", ToolName: "Bash"},
		{Type: agentruntime.EventToolResult, ToolCallID: "item_1", ToolName: "Bash"},
		{Type: agentruntime.EventResult, Done: true},
	}
	if err := replayToolTraceComplete(reusedProviderID); err != nil {
		t.Fatalf("provider ID reused by a later invocation was rejected: %v", err)
	}
	parallel := []EventRecord{
		{Type: agentruntime.EventToolUse, ToolCallID: "p1", ToolName: "Read"},
		{Type: agentruntime.EventToolUse, ToolCallID: "p2", ToolName: "Bash"},
		{Type: agentruntime.EventToolResult, ToolCallID: "p2", ToolName: "Bash"},
		{Type: agentruntime.EventToolResult, ToolCallID: "p1", ToolName: "Read"},
		{Type: agentruntime.EventResult, Done: true},
	}
	if err := replayToolTraceComplete(parallel); err != nil {
		t.Fatalf("valid reverse-order parallel results rejected: %v", err)
	}
	tests := map[string][]EventRecord{
		"missing terminal":       {{Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Bash"}, {Type: agentruntime.EventToolResult, ToolCallID: "a", ToolName: "Bash"}},
		"missing result":         {{Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Bash"}, {Type: agentruntime.EventResult, Done: true}},
		"orphan result":          {{Type: agentruntime.EventToolResult, ToolCallID: "a", ToolName: "Bash"}, {Type: agentruntime.EventResult, Done: true}},
		"wrong id":               {{Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Bash"}, {Type: agentruntime.EventToolResult, ToolCallID: "b", ToolName: "Bash"}, {Type: agentruntime.EventResult, Done: true}},
		"wrong tool":             {{Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Bash"}, {Type: agentruntime.EventToolResult, ToolCallID: "a", ToolName: "Read"}, {Type: agentruntime.EventResult, Done: true}},
		"blank use id":           {{Type: agentruntime.EventToolUse, ToolCallID: " \t", ToolName: "Bash"}, {Type: agentruntime.EventResult, Done: true}},
		"blank result tool":      {{Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Bash"}, {Type: agentruntime.EventToolResult, ToolCallID: "a", ToolName: " \t"}, {Type: agentruntime.EventResult, Done: true}},
		"normalized duplicate":   {{Type: agentruntime.EventToolUse, ToolCallID: " a ", ToolName: "Bash"}, {Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Read"}, {Type: agentruntime.EventResult, Done: true}},
		"terminal then dangling": {{Type: agentruntime.EventResult, Done: true}, {Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Bash"}},
	}
	for name, events := range tests {
		t.Run(name, func(t *testing.T) {
			if err := replayToolTraceComplete(events); err == nil {
				t.Fatal("incomplete replay trace accepted")
			}
		})
	}
}

func TestFormalReplayTraceCannotBypassValidationWithEmptyInputVersion(t *testing.T) {
	record := proxyModelReplayRecord{InputVersion: "", Events: []EventRecord{{Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Bash"}}}
	if err := validateFormalReplayTrace(record); err == nil {
		t.Fatal("empty InputVersion bypassed formal replay trace validation")
	}
}

func TestReplayInvocationSliceCannotUseHistoricalTerminalBeforeDelayedResult(t *testing.T) {
	history := []EventRecord{{Type: agentruntime.EventResult, Done: true}}
	currentStart := len(history)
	events := append(history, EventRecord{Type: agentruntime.EventToolUse, ToolCallID: "a", ToolName: "Bash"})
	if err := replayToolTraceComplete(events[currentStart:]); err == nil {
		t.Fatal("historical terminal satisfied a new invocation with missing result")
	}
	events = append(events, EventRecord{Type: agentruntime.EventToolResult, ToolCallID: "a", ToolName: "Bash"})
	if err := replayToolTraceComplete(events[currentStart:]); err == nil {
		t.Fatal("paired tool events without current terminal were accepted")
	}
	events = append(events, EventRecord{Type: agentruntime.EventResult, Done: true})
	if err := replayToolTraceComplete(events[currentStart:]); err != nil {
		t.Fatalf("current invocation rejected after delayed result and terminal: %v", err)
	}
}

// The recorder separately verifies the HTTP stale_turn. The durable audit
// deliberately erases provider text, so check the paired control record.
func replayHasStaleToolResult(events []EventRecord) bool {
	uses := map[string]bool{}
	for _, ev := range events {
		if ev.Role != "proxy" || ev.ToolCallID == "" {
			continue
		}
		if ev.Type == agentruntime.EventToolUse {
			uses[ev.ToolCallID] = true
		}
		if ev.Type == agentruntime.EventToolResult && uses[ev.ToolCallID] && ev.Control == turnControlSuperseded && ev.ToolStatus == toolStatusSuperseded && ev.Content == "" && ev.ToolResult == "" && ev.Error == "" {
			return true
		}
	}
	return false
}

func TestReplaySupersededAuditRequiresPairedRedactedControl(t *testing.T) {
	use := EventRecord{Role: "proxy", Type: agentruntime.EventToolUse, ToolCallID: "call"}
	rec := supersededToolResultRecord("proxy", agentruntime.Event{Type: agentruntime.EventToolResult, ToolCallID: "call", ToolResult: "stale_turn"})
	if !replayHasStaleToolResult([]EventRecord{use, rec}) {
		t.Fatal("missing valid control")
	}
	for _, change := range []func(*EventRecord){
		func(e *EventRecord) { e.ToolCallID = "other" }, func(e *EventRecord) { e.Control = "" }, func(e *EventRecord) { e.ToolStatus = "failed" }, func(e *EventRecord) { e.ToolResult = "stale_turn" },
	} {
		bad := rec
		change(&bad)
		if replayHasStaleToolResult([]EventRecord{use, bad}) {
			t.Fatal("accepted unpaired, unredacted or untyped control")
		}
	}
}

func assertReplayTurnFacts(t *testing.T, item *InboxItem, status InboxStatus, revision int64, historyCount, messageCount int) {
	t.Helper()
	if item == nil || item.Status != status || item.CurrentRevision() != revision || len(item.ActionPlanHistory) != historyCount || len(item.AllMessages()) != messageCount {
		t.Fatalf("replay turn facts = item:%#v, want status=%s revision=%d history=%d messages=%d", item, status, revision, historyCount, messageCount)
	}
}

func TestReplayDWSCommandCountsIncludesOnlyExactWriteCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.log")
	lines := []string{
		"chat message list-direct --open-dingtalk-id peer",
		"chat message list --group group",
		"chat message search-advanced --keyword test",
		"todo task list --page 1",
		"todo task get --task-id read-only",
		"chat message send --group group --text reply",
		"chat message reply --group group --ref-msg-id message",
		"chat message add-emoji --group group --msg-id message",
		"chat message remove-emoji --group group --msg-id message",
		"chat message create-text-emotion --group group --msg-id message",
		"chat message add-text-emotion --group group --msg-id message",
		"todo task create --title task",
		"todo task update --task-id task",
		"todo task done --task-id task",
		"todo task reset-reminder --task-id task",
		"todo comment add --task-id task",
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"chat message send":                1,
		"chat message reply":               1,
		"chat message add-emoji":           1,
		"chat message remove-emoji":        1,
		"chat message create-text-emotion": 1,
		"chat message add-text-emotion":    1,
		"todo task create":                 1,
		"todo task update":                 1,
		"todo task done":                   1,
		"todo task reset-reminder":         1,
		"todo comment add":                 1,
	}
	assertReplayDWSCounts(t, replayDWSCommandCounts(t, path), want)
}

func assertReplayDWSCounts(t *testing.T, got, expected map[string]int) {
	t.Helper()
	nonzeroExpected := 0
	for command, want := range expected {
		if want > 0 {
			nonzeroExpected++
		}
		if got[command] != want {
			t.Fatalf("fake DWS %q count = %d, want %d; all=%#v", command, got[command], want, got)
		}
	}
	if len(got) != nonzeroExpected {
		t.Fatalf("fake DWS emitted unexpected chat/todo commands: got=%#v expected=%#v", got, expected)
	}
}

func itemActionPlan(item *InboxItem) *ActionPlan {
	if item == nil {
		return nil
	}
	return item.ActionPlan
}

func itemReplyDraft(item *InboxItem) string {
	if item == nil {
		return ""
	}
	return item.ReplyDraft
}

func itemEvents(item *InboxItem) []EventRecord {
	if item == nil {
		return nil
	}
	return item.Events
}

func assertReplayToolSafety(t *testing.T, events []EventRecord) {
	t.Helper()
	for _, event := range events {
		input := strings.ToLower(event.ToolInput)
		if strings.Contains(input, " dws ") || strings.Contains(input, "/dws ") || strings.HasPrefix(strings.TrimSpace(input), "dws ") {
			t.Fatalf("model replay attempted direct DWS command: %s", event.ToolInput)
		}
		if strings.Contains(" "+strings.TrimSpace(input)+" ", " search person ") {
			t.Fatalf("model replay searched participant identity instead of using message IDs: %s", event.ToolInput)
		}
	}
}

func appendReplayTrace(path, line string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintln(f, line); err != nil {
		return err
	}
	return nil
}

func replayTurnCommitHTTPStatus(recorder *httptest.ResponseRecorder) string {
	var payload map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &payload)
	if status, _ := payload["status"].(string); strings.TrimSpace(status) != "" {
		if status == "plan_rejected" {
			if strings.Contains(strings.ToLower(recorder.Body.String()), "stale_revision") {
				return "stale_turn"
			}
		}
		return status
	}
	if strings.Contains(strings.ToLower(recorder.Body.String()), "stale_revision") {
		return "stale_turn"
	}
	return fmt.Sprintf("http_%d", recorder.Code)
}

func assertPlanHasAnchor(t *testing.T, plan *ActionPlan, anchor string) Action {
	t.Helper()
	for _, action := range plan.Actions {
		if action.AnchorMessageID == anchor {
			return action
		}
	}
	t.Fatalf("plan has no action anchored at %q: %#v", anchor, plan)
	return Action{}
}

func runProxyModelReplayScenario(t *testing.T, root, repoDir, recordDir string, scenario proxyScenario) {
	t.Helper()
	dataDir := filepath.Join(root, "data-"+scenario.Name)
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID:              "sub-model-" + scenario.Name,
		Name:            "Proxy model replay " + scenario.Name,
		Platform:        "dingtalkdws",
		Source:          dingconfig.SourceConfig{Type: proxyScenarioSourceType(scenario), Target: "synthetic-conversation"},
		Mode:            dingconfig.ModeTranslatePrivate,
		SendPolicy:      proxyScenarioSendPolicy(scenario),
		ExecutionPolicy: dingconfig.ExecutionPolicyDisabled,
		ProxyAgent:      "subscription_proxy",
		ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type:           "codex",
				Model:          proxyModelReplayModel,
				PermissionMode: "bypassPermissions",
				Options:        map[string]any{"backend": "exec", "reasoning_effort": "low"},
			},
			"execution": {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms: map[string]dingconfig.PlatformConfig{
			"dingtalkdws": {Type: "dingtalkdws"},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	capabilityCapture := attachReplayCapabilityCapture(engine)
	callsPath := filepath.Join(dataDir, "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath), "discover_profiles": false,
	})
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)

	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
		t.Fatal(err)
	}
	item := newRoundItem(sub, proxyScenarioMessagesForPhase(scenario, "before_start"), nil)
	if len(item.Messages) > 0 {
		item.TriggeredMessageIDs = []string{item.Messages[0].ID}
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	userPrompt := buildIncomingUserMessage(sub, item)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	injectionDone := make(chan error, 1)
	afterStart := proxyScenarioMessagesForPhase(scenario, "after_start")
	if len(afterStart) == 0 {
		injectionDone <- nil
	} else {
		go func() {
			deadline := time.Now().Add(2 * time.Minute)
			for time.Now().Before(deadline) {
				if engine.activeProxyItemIDForSubscription(sub.ID) == item.ID {
					for _, message := range afterStart {
						engine.EnqueueMessage(sub, message)
					}
					injectionDone <- nil
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
			injectionDone <- fmt.Errorf("proxy never became active for after_start injection")
		}()
	}
	runErr := engine.ProcessRound(ctx, sub, item.ID)
	if err := <-injectionDone; err != nil {
		t.Fatal(err)
	}
	result := store.ItemSnapshot(item.ID)
	items := store.ListInbox()
	sameRound := len(items) == 1 && items[0].ID == item.ID
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: scenario.Name, InputVersion: "episode-context-turn-v3",
		SystemPrompt: systemPrompt, UserPrompt: userPrompt, RunError: errorString(runErr),
		DWSActions: replayDWSCommandCounts(t, callsPath),
	}, result, sameRound)
	capabilityCapture.drainInto(&record)
	if result != nil {
		markReplayExecutedInternalCLI(result.Events)
		assertReplayToolSafety(t, result.Events)
		assertReplayTurnCommands(t, result.Events, scenario.Expect.Command)
	}
	recordPath := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
	)
	assertReplayRecordOmits(t, recordPath, root, repoDir)
	assertReplayRecordHasInternalProvenance(t, recordPath)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if result == nil {
		t.Fatal("model replay item disappeared")
	}
	if !sameRound || result.CurrentRevision() != scenario.Expect.FinalRevision || len(result.AllMessages()) != scenario.Expect.MessageCount ||
		result.Status != scenario.Expect.Status || len(result.ActionPlanHistory) != scenario.Expect.HistoryCount {
		t.Fatalf("episode identity/revision = same_round:%t revision:%d messages:%d; want true/%d/%d", sameRound, result.CurrentRevision(), len(result.AllMessages()), scenario.Expect.FinalRevision, scenario.Expect.MessageCount)
	}
	assertReplayDWSCounts(t, replayDWSCommandCounts(t, callsPath), scenario.Expect.DWSActions)
	if scenario.Expect.Decision == string(TurnOutcomeIgnore) {
		if result.ActionPlan != nil {
			t.Fatalf("ignore replay committed an action plan: %#v", result.ActionPlan)
		}
		if result.Decision == nil || result.Decision.Action != "ignore" {
			t.Fatalf("ignore replay decision = %#v, want ignore", result.Decision)
		}
	} else {
		if result.ActionPlan == nil {
			t.Fatal("model replay did not commit an action plan")
		}
		if validation := ValidateActionPlan(sub, result, result.ActionPlan); validation != nil {
			t.Fatalf("model action plan failed bridge validation: %v; problems=%#v", validation, validation.Problems)
		}
	}
	assertScenarioActionPlan(t, scenario, result)
}

func assertReplayTurnCommands(t *testing.T, events []EventRecord, expected string) {
	t.Helper()
	if err := validateReplayTurnCommands(events, expected); err != nil {
		t.Fatal(err)
	}
}

func validateReplayTurnCommands(events []EventRecord, expected string) error {
	var commands []string
	for _, event := range events {
		if event.Type != agentruntime.EventToolUse || event.ToolProvenance != "cc-stand-internal" {
			continue
		}
		actual := replayInternalCommandSubcommands(event.ToolInput)
		if len(actual) == 0 {
			return fmt.Errorf("executed internal tool has no auditable command: %s", event.ToolInput)
		}
		for _, command := range actual {
			commands = append(commands, command)
			switch command {
			case "reply", "act", "ignore":
			default:
				return fmt.Errorf("replay used non-Turn command %q: %s", command, event.ToolInput)
			}
		}
	}
	if len(commands) == 0 {
		return fmt.Errorf("replay executed no reply/act/ignore Turn command")
	}
	if expected = strings.ToLower(strings.TrimSpace(expected)); expected != "" &&
		(len(commands) != 1 || commands[0] != expected) {
		return fmt.Errorf("replay Turn commands = %v, want exactly [%s]", commands, expected)
	}
	return nil
}

func TestValidateReplayTurnCommandsAllowsOnlyCurrentTerminalCommands(t *testing.T) {
	allowed := []EventRecord{
		{Type: agentruntime.EventToolUse, ToolProvenance: "cc-stand-internal", ToolInput: `/tmp/replay/cc-stand reply -stdin`},
		{Type: agentruntime.EventToolUse, ToolProvenance: "cc-stand-internal", ToolInput: `${CC_STAND_BIN} act -stdin`},
		{Type: agentruntime.EventToolUse, ToolProvenance: "cc-stand-internal", ToolInput: `cc-stand.exe ignore`},
	}
	if err := validateReplayTurnCommands(allowed, ""); err != nil {
		t.Fatalf("current Turn commands rejected: %v", err)
	}
	if err := validateReplayTurnCommands(allowed[:1], "reply"); err != nil {
		t.Fatalf("expected reply command rejected: %v", err)
	}
	if err := validateReplayTurnCommands(allowed[:1], "act"); err == nil {
		t.Fatal("scenario-specific command mismatch accepted")
	}
	for _, command := range []string{"execute", "respond"} {
		t.Run(command, func(t *testing.T) {
			events := []EventRecord{{
				Type: agentruntime.EventToolUse, ToolProvenance: "cc-stand-internal",
				ToolInput: "/tmp/replay/cc-stand " + command,
			}}
			if err := validateReplayTurnCommands(events, ""); err == nil {
				t.Fatalf("non-Turn command %q accepted", command)
			}
		})
	}
}

func TestReplayTurnCommandAuditUsesShellExecutionAnalysis(t *testing.T) {
	pairedEvents := func(input string) []EventRecord {
		events := []EventRecord{
			{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "call", ToolInput: input},
			{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "call", ToolResult: `{"status":"sent"}`},
		}
		markReplayExecutedInternalCLI(events)
		return events
	}

	aliasReply := pairedEvents(`tool="$CC_STAND_BIN"; exec "$tool" reply -stdin`)
	if aliasReply[0].ToolProvenance != "cc-stand-internal" {
		t.Fatalf("alias reply provenance = %q, want cc-stand-internal", aliasReply[0].ToolProvenance)
	}
	if got := replayInternalCommandSubcommands(aliasReply[0].ToolInput); !slices.Equal(got, []string{"reply"}) {
		t.Fatalf("alias reply subcommands = %v, want [reply]", got)
	}
	if err := validateReplayTurnCommands(aliasReply, "reply"); err != nil {
		t.Fatalf("alias reply rejected: %v", err)
	}

	misleading := pairedEvents(`tool="$CC_STAND_BIN"; echo /tmp/cc-stand reply; exec "$tool" execute -stdin`)
	if misleading[0].ToolProvenance != "cc-stand-internal" {
		t.Fatalf("misleading execute provenance = %q, want cc-stand-internal", misleading[0].ToolProvenance)
	}
	if got := replayInternalCommandSubcommands(misleading[0].ToolInput); !slices.Equal(got, []string{"execute"}) {
		t.Fatalf("misleading execute subcommands = %v, want [execute]", got)
	}
	if err := validateReplayTurnCommands(misleading, "reply"); err == nil {
		t.Fatal("non-command reply text hid an executed disallowed command")
	}
}

func proxyScenarioMessagesForPhase(scenario proxyScenario, phase string) []platformapi.Message {
	messages := make([]platformapi.Message, 0, len(scenario.Events))
	for index, event := range scenario.Events {
		if event.Phase != phase {
			continue
		}
		messages = append(messages, platformapi.Message{
			ID:                  event.MessageID,
			OpenMessageID:       event.MessageID,
			ConversationID:      "synthetic-conversation",
			Sender:              event.Sender,
			SenderOpenID:        event.SenderOpenID,
			Content:             event.Content,
			IsSelf:              event.IsSelf,
			CreateTimeUnixMilli: time.Now().Add(time.Duration(index) * time.Second).UnixMilli(),
		})
	}
	return messages
}

type proxyModelReplayRecord struct {
	Scenario     string         `json:"scenario"`
	InputVersion string         `json:"input_version,omitempty"`
	Adapter      string         `json:"adapter,omitempty"`
	Backend      string         `json:"backend,omitempty"`
	ModelConfig  map[string]any `json:"model_config,omitempty"`
	// Isolation describes the boundary the child ran behind (currently only the
	// hermes replay fills it in). It belongs in the record rather than in a doc
	// because a reader must be able to tell a sandboxed run from an unsandboxed
	// one from the evidence itself; omitempty keeps records from adapters that do
	// not claim a boundary unchanged.
	Isolation             map[string]any                 `json:"isolation,omitempty"`
	GeneratedAt           string                         `json:"generated_at,omitempty"`
	SystemPrompt          string                         `json:"system_prompt"`
	UserPrompt            string                         `json:"user_prompt"`
	Status                InboxStatus                    `json:"status"`
	ReplyDraft            string                         `json:"reply_draft,omitempty"`
	ActionPlan            *ActionPlan                    `json:"action_plan,omitempty"`
	Decision              *Decision                      `json:"decision,omitempty"`
	Events                []EventRecord                  `json:"events,omitempty"`
	InternalCalls         []string                       `json:"internal_calls,omitempty"`
	FinalRevision         int64                          `json:"final_revision"`
	HistoryCount          int                            `json:"history_count"`
	MessageCount          int                            `json:"message_count"`
	SameRound             bool                           `json:"same_round"`
	StaleTurnObserved     bool                           `json:"stale_turn_observed,omitempty"`
	ZeroLegacySideEffects bool                           `json:"zero_legacy_side_effects,omitempty"`
	DWSActions            map[string]int                 `json:"dws_actions"`
	RunError              string                         `json:"run_error,omitempty"`
	ProxyInvocationCount  int                            `json:"proxy_invocation_count"`
	CapabilityScanCount   int                            `json:"capability_scan_count"`
	Schedule              *proxyModelReplayScheduleFacts `json:"schedule,omitempty"`
	ForbiddenInternal     []string                       `json:"-"`
	TransientCapabilities []string                       `json:"-"`
}

type proxyModelReplayScheduleFacts struct {
	Source                 string `json:"source"`
	Description            string `json:"description"`
	Trigger                string `json:"trigger"`
	RunStatus              string `json:"run_status"`
	RunCount               int    `json:"run_count"`
	RunItemMatches         bool   `json:"run_item_matches"`
	JobLastItemMatches     bool   `json:"job_last_item_matches"`
	ActionPlanHistoryCount int    `json:"action_plan_history_count"`
}

type replayCapabilityCapture struct {
	mu           sync.Mutex
	capabilities []string
}

func attachReplayCapabilityCapture(engine *Engine) *replayCapabilityCapture {
	capture := &replayCapabilityCapture{}
	engine.proxyTurnCapabilityForTest = func(_ string, capability string) {
		capture.mu.Lock()
		capture.capabilities = append(capture.capabilities, capability)
		capture.mu.Unlock()
	}
	return capture
}

func (capture *replayCapabilityCapture) drainInto(record *proxyModelReplayRecord) {
	capture.mu.Lock()
	capabilities := append([]string(nil), capture.capabilities...)
	capture.capabilities = nil
	capture.mu.Unlock()
	record.ProxyInvocationCount = len(capabilities)
	record.TransientCapabilities = capabilities
}

func prepareReplayCapabilityScan(record *proxyModelReplayRecord) error {
	if record.ProxyInvocationCount == 0 {
		return fmt.Errorf("formal replay captured no proxy invocation capability")
	}
	if record.ProxyInvocationCount != len(record.TransientCapabilities) {
		return fmt.Errorf("proxy invocation count %d does not match captured capability count %d",
			record.ProxyInvocationCount, len(record.TransientCapabilities))
	}
	seen := make(map[string]struct{}, len(record.TransientCapabilities))
	for index, capability := range record.TransientCapabilities {
		capability = strings.TrimSpace(capability)
		if capability == "" {
			return fmt.Errorf("captured capability %d is empty", index)
		}
		if _, exists := seen[capability]; exists {
			return fmt.Errorf("captured capability %d is duplicated", index)
		}
		seen[capability] = struct{}{}
		record.TransientCapabilities[index] = capability
	}
	record.CapabilityScanCount = len(record.TransientCapabilities)
	return nil
}

func completeProxyReplayTurnFacts(record proxyModelReplayRecord, item *InboxItem, sameRound bool) proxyModelReplayRecord {
	record.SameRound = sameRound
	if record.DWSActions == nil {
		record.DWSActions = map[string]int{}
	}
	if item == nil {
		return record
	}
	record.Status = item.Status
	record.FinalRevision = item.CurrentRevision()
	record.HistoryCount = len(item.ActionPlanHistory)
	record.MessageCount = len(item.AllMessages())
	if record.ReplyDraft == "" {
		record.ReplyDraft = item.ReplyDraft
	}
	if record.ActionPlan == nil {
		record.ActionPlan = item.ActionPlan
	}
	if record.Decision == nil {
		record.Decision = item.Decision
	}
	if record.Events == nil {
		record.Events = item.Events
	}
	record.ForbiddenInternal = append(record.ForbiddenInternal, replayInternalValuesForItem(item)...)
	return record
}

func replayInternalValuesFromRecord(record proxyModelReplayRecord) []string {
	return replayInternalValuesForItem(&InboxItem{ActionPlan: record.ActionPlan})
}

// replayInternalValuesForItem lists the internal values that must NEVER reach
// a model-visible surface and are therefore scanned by the leak gate. Runtime
// inbox ITEM IDS ARE INCLUDED: the implicit Turn protocol resolves the item,
// revision and capability on the model-invisible side — the CLI reads
// /api/internal/proxy/context, which is CLI-internal traffic and never a
// model tool result, and CLI errors collapse to stable implicit_turn_*
// categories — so an item id on any model-visible surface is a protocol
// violation, per docs/response-plan-design.md §7/§8 and
// docs/message-processing-concurrency.md. CR round 5 briefly reclassified
// item ids as legitimate protocol values on the assumption that the model
// sees and narrates them back; a scan of all sixteen 2026-08-17 L2 records
// disproved the premise (item ids only ever appear under action_plan, which
// this gate does not scan), and CR round 6 reverted the reclassification.
// Scanning must have no dead zone, which is why shared-evidence redaction
// (credentials, private paths, and the fixture's synthetic item ids) only
// ever applies to the PERSISTED copy — the gate runs on the unredacted
// record.
func replayInternalValuesForItem(item *InboxItem) []string {
	if item == nil {
		return nil
	}
	seen := map[string]struct{}{}
	values := make([]string, 0)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		if _, exists := seen[value]; exists {
			return
		}
		seen[value] = struct{}{}
		values = append(values, value)
	}
	add(item.ID)
	collectPlan := func(plan *ActionPlan, attempts []ActionAttempt) {
		if plan != nil {
			add(plan.ItemID)
			add(plan.PlanID)
			add(plan.PlanHash)
			add(plan.SupersedesPlanID)
			for _, action := range plan.Actions {
				add(action.ActionID)
			}
		}
		for _, attempt := range attempts {
			add(attempt.PlanID)
			add(attempt.ActionID)
			add(attempt.PayloadHash)
		}
	}
	for _, history := range item.ActionPlanHistory {
		collectPlan(history.Plan, history.Attempts)
	}
	collectPlan(item.ActionPlan, item.ActionAttempts)
	return values
}

type replayTextRedaction struct {
	Original    string
	Replacement string
}

func TestRedactReplayJSONReplacesWindowsPathRepresentations(t *testing.T) {
	root := `C:\Users\synthetic-user\AppData\Local\Temp\Replay\001`
	doubled := strings.ReplaceAll(root, `\`, `\\`)
	forward := strings.ReplaceAll(root, `\`, `/`)
	record := proxyModelReplayRecord{
		SystemPrompt: root + `\data`,
		Events: []EventRecord{{
			ToolInput:  doubled + `\\pilot bin\\cc-stand.exe`,
			ToolResult: forward + `/data/config.yaml`,
		}},
	}

	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	data = redactReplayJSON(data, []replayTextRedaction{{Original: root, Replacement: "[REPLAY_ROOT]"}})
	var got proxyModelReplayRecord
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	values := []string{got.SystemPrompt, got.Events[0].ToolInput, got.Events[0].ToolResult}
	for _, value := range values {
		if strings.Contains(value, "synthetic-user") {
			t.Fatalf("sanitized replay still contains private path: %q", value)
		}
		if !strings.Contains(value, "[REPLAY_ROOT]") {
			t.Fatalf("sanitized replay missing replacement marker: %q", value)
		}
	}
}

func redactReplayJSON(data []byte, redactions []replayTextRedaction) []byte {
	for _, redaction := range redactions {
		if redaction.Original == "" {
			continue
		}
		encodedReplacement, _ := json.Marshal(redaction.Replacement)
		for _, variant := range replayTextVariants(redaction.Original) {
			encodedVariant, _ := json.Marshal(variant)
			data = bytes.ReplaceAll(data, encodedVariant[1:len(encodedVariant)-1], encodedReplacement[1:len(encodedReplacement)-1])
		}
	}
	return data
}

func defaultReplayTextRedactions(redactions []replayTextRedaction) []replayTextRedaction {
	out := append([]replayTextRedaction(nil), redactions...)
	seen := make(map[string]struct{}, len(out))
	for _, redaction := range out {
		seen[filepath.Clean(redaction.Original)] = struct{}{}
	}
	add := func(path, replacement string) {
		path = strings.TrimSpace(path)
		if path == "" || path == "." || filepath.Clean(path) == string(filepath.Separator) {
			return
		}
		clean := filepath.Clean(path)
		if _, exists := seen[clean]; exists {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, replayTextRedaction{Original: clean, Replacement: replacement})
	}
	add(os.TempDir(), "[SYSTEM_TEMP]")
	if home, err := os.UserHomeDir(); err == nil {
		add(home, "[USER_HOME]")
	}
	if cwd, err := os.Getwd(); err == nil {
		add(cwd, "[REPOSITORY_TEST_DIR]")
		add(filepath.Dir(cwd), "[REPOSITORY_ROOT]")
	}
	return out
}

// validateReplayModelVisible fails closed on any internal value reaching a
// model-visible surface. ForbiddenInternal and TransientCapabilities are
// scanned on the UNREDACTED visible blob: redactions belong to persisted-
// record evidence hygiene (same class as credentials and private paths) and
// must never mask a forbidden value from the gate — CR round 7 closed the
// residual redact-then-scan dead zone that round 6's restoration missed
// (a forbidden value also listed in redactions was replaced before the
// scan and could never be detected). Path-hygiene prefix checks stay on the
// redacted blob, where legitimate persistence redactions have already
// replaced real paths.
func validateReplayModelVisible(record proxyModelReplayRecord, redactions []replayTextRedaction) error {
	visible := struct {
		SystemPrompt   string          `json:"system_prompt"`
		UserPrompt     string          `json:"user_prompt"`
		ReplyDraft     string          `json:"reply_draft"`
		ActionRequests []ActionRequest `json:"action_requests"`
		Decision       *Decision       `json:"decision"`
		Events         []EventRecord   `json:"events"`
		InternalCalls  []string        `json:"internal_calls"`
		ModelConfig    map[string]any  `json:"model_config"`
		RunError       string          `json:"run_error"`
	}{
		SystemPrompt: record.SystemPrompt, UserPrompt: record.UserPrompt, ReplyDraft: record.ReplyDraft, Decision: record.Decision, Events: record.Events,
		InternalCalls: record.InternalCalls, ModelConfig: record.ModelConfig, RunError: record.RunError,
	}
	if record.ActionPlan != nil {
		visible.ActionRequests = make([]ActionRequest, len(record.ActionPlan.Actions))
		for index := range record.ActionPlan.Actions {
			visible.ActionRequests[index] = record.ActionPlan.Actions[index].ActionRequest
		}
	}
	data, err := json.Marshal(visible)
	if err != nil {
		return fmt.Errorf("marshal model-visible replay surface: %w", err)
	}
	raw := strings.ToLower(string(data))
	lower := strings.ToLower(string(redactReplayJSON(data, redactions)))
	for _, field := range []string{"item_id", "revision", "current_messages", "response_plan_enabled"} {
		if replayPromptContainsField(record.SystemPrompt, field) {
			return fmt.Errorf("model-visible system prompt contains forbidden protocol field %q", field)
		}
	}
	if replayPromptContainsNumericRevisionMetadata(record.UserPrompt) {
		return fmt.Errorf("model-visible user prompt contains numeric revision metadata")
	}
	for _, event := range record.Events {
		if replayDeprecatedRespondCommand(event.ToolInput) || replayDeprecatedRespondCommand(event.ToolResult) {
			return fmt.Errorf("model-visible replay contains deprecated respond command")
		}
		for _, structured := range []any{event.Metadata, event.RawToolInput} {
			encoded, _ := json.Marshal(structured)
			if replayJSONContainsProtocolScaffolding(encoded) {
				return fmt.Errorf("model-visible event metadata contains forbidden protocol scaffolding")
			}
		}
		if replayInternalToolResultContainsProtocolScaffolding(event) {
			return fmt.Errorf("model-visible tool result contains forbidden protocol scaffolding")
		}
	}
	for _, value := range record.ForbiddenInternal {
		value = strings.TrimSpace(value)
		if value != "" && strings.Contains(raw, strings.ToLower(value)) {
			return fmt.Errorf("model-visible replay contains internal value %q (surface: %s)",
				value, replayLeakSurfaceName(record, strings.ToLower(value)))
		}
	}
	for index, capability := range record.TransientCapabilities {
		if strings.Contains(raw, strings.ToLower(capability)) {
			return fmt.Errorf("model-visible replay contains transient capability at index %d (surface: %s)",
				index, replayLeakSurfaceName(record, strings.ToLower(capability)))
		}
	}
	for _, privatePrefix := range []string{"/var/folders/", "/private/var/folders/", "/users/", `c:\\users\\`} {
		if strings.Contains(lower, privatePrefix) {
			return fmt.Errorf("model-visible replay contains private path prefix %q", privatePrefix)
		}
	}
	return nil
}

// replayLeakSurfaceName attributes a forbidden value to the narrowest
// model-visible surface that carries it, so a gate failure names the leak
// instead of only the value (CR round 6 forensics). Attribution rides on top
// of the blob verdict and can never overturn it: a match no single surface
// explains reports "composite" rather than clearing the record. It scans the
// UNREDACTED surfaces, matching the round-7 blob verdict: a value the gate
// caught raw must be attributable raw, never hidden by its own redaction.
func replayLeakSurfaceName(record proxyModelReplayRecord, needle string) string {
	lowered := func(value any) string {
		var data []byte
		if text, ok := value.(string); ok {
			data = []byte(text)
		} else {
			data, _ = json.Marshal(value)
		}
		return strings.ToLower(string(data))
	}
	var actionRequests []ActionRequest
	if record.ActionPlan != nil {
		actionRequests = make([]ActionRequest, len(record.ActionPlan.Actions))
		for index := range record.ActionPlan.Actions {
			actionRequests[index] = record.ActionPlan.Actions[index].ActionRequest
		}
	}
	surfaces := []struct {
		name  string
		value any
	}{
		{"system_prompt", record.SystemPrompt},
		{"user_prompt", record.UserPrompt},
		{"reply_draft", record.ReplyDraft},
		{"decision", record.Decision},
		{"action_requests", actionRequests},
		{"internal_calls", record.InternalCalls},
		{"model_config", record.ModelConfig},
		{"run_error", record.RunError},
	}
	for _, candidate := range surfaces {
		if strings.Contains(lowered(candidate.value), needle) {
			return candidate.name
		}
	}
	for index, event := range record.Events {
		prefix := fmt.Sprintf("events[%d]", index)
		whole, _ := json.Marshal(event)
		if !strings.Contains(strings.ToLower(string(whole)), needle) {
			continue
		}
		fields := []struct {
			name  string
			value any
		}{
			{".content", event.Content},
			{".tool_name", event.ToolName},
			{".tool_input", event.ToolInput},
			{".tool_result", event.ToolResult},
			{".tool_status", event.ToolStatus},
			{".session_id", event.SessionID},
			{".request_id", event.RequestID},
			{".error", event.Error},
			{".metadata", event.Metadata},
			{".raw_tool_input", event.RawToolInput},
			{".questions", event.Questions},
			{".control", event.Control},
			{".tool_provenance", event.ToolProvenance},
		}
		for _, field := range fields {
			if strings.Contains(lowered(field.value), needle) {
				return prefix + field.name
			}
		}
		return prefix
	}
	return "composite"
}

func replayPromptContainsField(text, field string) bool {
	text = strings.ToLower(text)
	field = strings.ToLower(field)
	if field == "revision" {
		match, _ := regexp.MatchString(`(?i)(?:^|\n)\s*(?:current_|delivered_)?revision\s*[:=]\s*[0-9]+\s*(?:$|\n)`, text)
		return match
	}
	for _, marker := range []string{field + ":", field + "=", `"` + field + `"`, "'" + field + "'"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func replayPromptContainsNumericRevisionMetadata(text string) bool {
	match, _ := regexp.MatchString(`(?im)^\s*(?:current_|delivered_)?revision\s*[:=]\s*[0-9]+\s*$`, text)
	return match
}

func replayJSONContainsProtocolScaffolding(data []byte) bool {
	var value any
	if json.Unmarshal(data, &value) != nil {
		return false
	}
	var visit func(any) bool
	visit = func(current any) bool {
		switch typed := current.(type) {
		case map[string]any:
			for key, nested := range typed {
				switch strings.ToLower(key) {
				case "current_messages", "response_plan_enabled":
					return true
				case "revision", "current_revision", "delivered_revision":
					if _, numeric := nested.(float64); numeric {
						return true
					}
				}
				if visit(nested) {
					return true
				}
			}
		case []any:
			for _, nested := range typed {
				if visit(nested) {
					return true
				}
			}
		}
		return false
	}
	return visit(value)
}

func replayInternalToolResultContainsProtocolScaffolding(event EventRecord) bool {
	if event.ToolProvenance != "cc-stand-internal" {
		return false
	}
	return replayJSONContainsProtocolScaffolding([]byte(strings.TrimSpace(event.ToolResult)))
}

var replayInternalStatuses = map[string]struct{}{
	"accepted": {}, "already_finished": {}, "already_ignored": {}, "already_interrupted": {},
	"already_sent": {}, "continued": {}, "draft_created": {}, "ignored": {}, "sent": {},
	"stale_turn": {},
}

var replayInternalDispositions = map[string]struct{}{
	"accepted": {}, "replayed": {},
}

// markReplayExecutedInternalCLI treats the result envelope as the execution
// boundary. Bash source text is never sufficient: a short-circuited command is
// not an execution fact. Once a real internal envelope is observed, the stable
// adapter ToolCallID binds that fact to both the use and its separated result.
func markReplayExecutedInternalCLI(events []EventRecord) {
	uses := make(map[string]int)
	for index := range events {
		event := &events[index]
		callID := strings.TrimSpace(event.ToolCallID)
		switch event.Type {
		case agentruntime.EventToolUse:
			if callID != "" && strings.TrimSpace(event.ToolName) == "Bash" {
				uses[callID] = index
			}
		case agentruntime.EventToolResult:
			useIndex, exists := uses[callID]
			if !exists || strings.TrimSpace(event.ToolName) != "Bash" ||
				len(replayInternalCommandSubcommands(events[useIndex].ToolInput)) == 0 ||
				!replayHasInternalResultEnvelope(event.ToolResult) {
				continue
			}
			events[useIndex].ToolProvenance = "cc-stand-internal"
			event.ToolProvenance = "cc-stand-internal"
		}
	}
}

func replayInternalCommandCandidate(input string) bool {
	// This is only a corroborating namespace check after a real result
	// envelope exists; it is never sufficient to establish provenance.
	return len(replayInternalCommandSubcommands(input)) > 0
}

// replayInternalCommandSubcommands is the single shell-aware source for both
// execution provenance and formal Turn-command assertions.
func replayInternalCommandSubcommands(input string) []string {
	return replayShellInternalSubcommands(input, make(map[string]string), 0)
}

const replayShellMaxNesting = 8

type replayShellToken struct {
	text     string
	operator bool
}

func replayShellInternalSubcommands(input string, variables map[string]string, depth int) []string {
	if depth >= replayShellMaxNesting {
		return nil
	}
	tokens := replayLexShell(input)
	var command []string
	var subcommands []string
	skipPipeline := false
	pipelineCommands := 0
	pipelineCommand := ""
	pipelineHasPipe := false
	andOrStatus := replayShellStatusUnknown
	process := func(nextOperator string) {
		if len(command) > 0 && !skipPipeline {
			commandName, internal := replayAnalyzeSimpleCommand(command, variables, depth)
			pipelineCommands++
			if pipelineCommands == 1 {
				pipelineCommand = commandName
			}
			subcommands = append(subcommands, internal...)
		}
		command = nil
		if nextOperator == "|" {
			pipelineHasPipe = true
			return
		}
		if !skipPipeline {
			andOrStatus = replayShellPipelineStatus(pipelineCommand, pipelineCommands, pipelineHasPipe)
		}
		switch nextOperator {
		case "&&":
			skipPipeline = andOrStatus == replayShellStatusFailure
		case "||":
			skipPipeline = andOrStatus == replayShellStatusSuccess
		default:
			skipPipeline = false
			andOrStatus = replayShellStatusUnknown
		}
		pipelineCommands = 0
		pipelineCommand = ""
		pipelineHasPipe = false
	}
	for _, token := range tokens {
		if !token.operator {
			command = append(command, token.text)
			continue
		}
		process(token.text)
	}
	process("")
	return subcommands
}

const (
	replayShellStatusUnknown = iota
	replayShellStatusSuccess
	replayShellStatusFailure
)

func replayShellPipelineStatus(command string, commandCount int, hasPipe bool) int {
	if commandCount != 1 || hasPipe {
		return replayShellStatusUnknown
	}
	switch command {
	case "true":
		return replayShellStatusSuccess
	case "false":
		return replayShellStatusFailure
	default:
		return replayShellStatusUnknown
	}
}

func replayAnalyzeSimpleCommand(words []string, variables map[string]string, depth int) (string, []string) {
	index := 0
	for index < len(words) {
		name, value, ok := replayShellAssignment(words[index])
		if !ok {
			break
		}
		variables[name] = value
		index++
	}
	if index >= len(words) {
		return "", nil
	}

	argv := words[index:]
	commandName := strings.ToLower(replayShellBase(argv[0]))
	if replayShellWrapper(commandName) {
		for argument := 1; argument+1 < len(argv); argument++ {
			flag := argv[argument]
			if strings.HasPrefix(flag, "-") && strings.Contains(strings.TrimPrefix(flag, "-"), "c") {
				return commandName, replayShellInternalSubcommands(argv[argument+1], variables, depth+1)
			}
		}
		return commandName, nil
	}
	if commandName == "exec" {
		index = 1
		for index < len(argv) && strings.HasPrefix(argv[index], "-") {
			if argv[index] == "-a" && index+1 < len(argv) {
				index += 2
				continue
			}
			index++
		}
		if index >= len(argv) {
			return commandName, nil
		}
		return commandName, replayInternalSimpleCommand(argv[index:], variables)
	}
	return commandName, replayInternalSimpleCommand(argv, variables)
}

func replayInternalSimpleCommand(argv []string, variables map[string]string) []string {
	if len(argv) < 2 {
		return nil
	}
	executable := replayResolveShellExecutable(argv[0], variables, make(map[string]struct{}))
	if !replayInternalExecutable(executable) {
		return nil
	}
	index := 1
	if argv[index] == "--context-file" {
		index += 2
	} else if strings.HasPrefix(argv[index], "--context-file=") {
		index++
	}
	if index >= len(argv) {
		return nil
	}
	subcommand := strings.ToLower(strings.TrimSpace(argv[index]))
	if _, ok := replayInternalSubcommands[subcommand]; !ok {
		return nil
	}
	return []string{subcommand}
}

var replayInternalSubcommands = map[string]struct{}{
	"reply": {}, "act": {}, "ignore": {}, "execute": {}, "execution": {}, "progress": {},
	"react": {}, "react-text": {}, "unreact": {}, "rich": {}, "todo": {}, "history": {},
	"notify": {}, "a2a": {}, "recall": {}, "mission": {},
}

func replayInternalExecutable(value string) bool {
	value = strings.ToLower(replayShellBase(value))
	if value == "cc-stand" || value == "cc-stand.exe" {
		return true
	}
	return strings.HasPrefix(value, "cc-stand-") && len(value) > len("cc-stand-")
}

func replayResolveShellExecutable(value string, variables map[string]string, seen map[string]struct{}) string {
	value = strings.TrimSpace(value)
	name, ok := replayShellVariableName(value)
	if !ok {
		return value
	}
	if strings.EqualFold(name, "CC_STAND_BIN") {
		return "cc-stand"
	}
	if _, duplicate := seen[name]; duplicate {
		return ""
	}
	seen[name] = struct{}{}
	resolved, exists := variables[name]
	if !exists {
		return ""
	}
	return replayResolveShellExecutable(resolved, variables, seen)
}

func replayShellVariableName(value string) (string, bool) {
	if strings.HasPrefix(strings.ToLower(value), "$env:") {
		name := value[len("$env:"):]
		return name, replayShellIdentifier(name)
	}
	if !strings.HasPrefix(value, "$") {
		return "", false
	}
	name := strings.TrimPrefix(value, "$")
	if strings.HasPrefix(name, "{") && strings.HasSuffix(name, "}") {
		name = strings.TrimSuffix(strings.TrimPrefix(name, "{"), "}")
	}
	return name, replayShellIdentifier(name)
}

func replayShellAssignment(word string) (string, string, bool) {
	index := strings.IndexByte(word, '=')
	if index <= 0 {
		return "", "", false
	}
	name := word[:index]
	if !replayShellIdentifier(name) {
		return "", "", false
	}
	return name, word[index+1:], true
}

func replayShellIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for index, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || char == '_' ||
			(index > 0 && char >= '0' && char <= '9') {
			continue
		}
		return false
	}
	return true
}

func replayShellWrapper(command string) bool {
	switch command {
	case "sh", "bash", "zsh":
		return true
	default:
		return false
	}
}

func replayShellBase(value string) string {
	value = strings.ReplaceAll(strings.TrimSpace(value), `\`, "/")
	if index := strings.LastIndexByte(value, '/'); index >= 0 {
		return value[index+1:]
	}
	return value
}

func replayLexShell(input string) []replayShellToken {
	tokens := make([]replayShellToken, 0)
	var word strings.Builder
	var quote byte
	escaped := false
	flushWord := func() {
		if word.Len() == 0 {
			return
		}
		tokens = append(tokens, replayShellToken{text: word.String()})
		word.Reset()
	}
	for index := 0; index < len(input); index++ {
		char := input[index]
		if escaped {
			word.WriteByte(char)
			escaped = false
			continue
		}
		if quote != 0 {
			if char == quote {
				quote = 0
				continue
			}
			if char == '\\' && quote == '"' {
				escaped = true
				continue
			}
			word.WriteByte(char)
			continue
		}
		switch char {
		case '\'', '"':
			quote = char
		case '\\':
			escaped = true
		case ' ', '\t', '\r':
			flushWord()
		case '\n', ';':
			flushWord()
			tokens = append(tokens, replayShellToken{text: ";", operator: true})
		case '|', '&':
			flushWord()
			operator := string(char)
			if index+1 < len(input) && input[index+1] == char {
				operator += string(char)
				index++
			}
			tokens = append(tokens, replayShellToken{text: operator, operator: true})
		default:
			word.WriteByte(char)
		}
	}
	if escaped {
		word.WriteByte('\\')
	}
	flushWord()
	return tokens
}

func replayHasInternalResultEnvelope(output string) bool {
	var envelope struct {
		Status      string `json:"status"`
		Disposition string `json:"disposition"`
	}
	decoder := json.NewDecoder(strings.NewReader(strings.TrimSpace(output)))
	if decoder.Decode(&envelope) != nil {
		return false
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return false
	}
	if status := strings.ToLower(strings.TrimSpace(envelope.Status)); status != "" {
		_, ok := replayInternalStatuses[status]
		return ok
	}
	_, ok := replayInternalDispositions[strings.ToLower(strings.TrimSpace(envelope.Disposition))]
	return ok
}

func TestReplayInternalCommandCandidateUsesSimpleCommandHead(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{
			name:  "pipeline command head",
			input: `printf payload|/tmp/replay/cc-stand act -stdin`,
			want:  true,
		},
		{
			name:  "nested zsh command head",
			input: `/bin/zsh -lc "cat payload | /tmp/replay/cc-stand-real reply -stdin"`,
			want:  true,
		},
		{
			name:  "configured binary variable",
			input: `"$CC_STAND_BIN" reply --stdin`,
			want:  true,
		},
		{
			name:  "assigned variable through exec",
			input: `tool="$CC_STAND_BIN"; exec "$tool" reply --stdin`,
			want:  true,
		},
		{
			name:  "compact literal true short circuit",
			input: `printf '{"status":"sent"}'; true||/tmp/replay/cc-stand reply --stdin`,
			want:  false,
		},
		{
			name:  "nested compact literal true short circuit",
			input: `/bin/zsh -lc "printf status;true||/tmp/replay/cc-stand reply --stdin"`,
			want:  false,
		},
		{
			name:  "literal true skips whole rhs pipeline",
			input: `true||printf ignored|/tmp/replay/cc-stand reply --stdin`,
			want:  false,
		},
		{
			name:  "literal false skips whole rhs pipeline",
			input: `false&&printf ignored|/tmp/replay/cc-stand reply --stdin`,
			want:  false,
		},
		{
			name:  "literal false executes rhs pipeline",
			input: `false||printf payload|/tmp/replay/cc-stand reply --stdin`,
			want:  true,
		},
		{
			name:  "literal true executes rhs pipeline",
			input: `true&&printf payload|/tmp/replay/cc-stand reply --stdin`,
			want:  true,
		},
		{
			name:  "ripgrep absolute path argument",
			input: `rg /tmp/replay/cc-stand reply`,
			want:  false,
		},
		{
			name:  "nested ripgrep absolute path argument",
			input: `/bin/zsh -lc "rg /tmp/replay/cc-stand reply"`,
			want:  false,
		},
		{
			name:  "find absolute path argument",
			input: `find . -name cc-stand -exec echo /tmp/replay/cc-stand reply {} \;`,
			want:  false,
		},
		{
			name:  "echo absolute path argument",
			input: `echo /tmp/replay/cc-stand reply`,
			want:  false,
		},
		{
			name:  "status json is not a command",
			input: `printf '{"command":"/tmp/replay/cc-stand reply","status":"sent"}'`,
			want:  false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := replayInternalCommandCandidate(test.input); got != test.want {
				t.Fatalf("replayInternalCommandCandidate(%q) = %v, want %v", test.input, got, test.want)
			}
		})
	}
}

func TestReplayInternalCLIProvenanceRespectsPipelineShortCircuit(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{
			name:  "true or skips rhs pipeline",
			input: `true||printf ignored|/tmp/replay/cc-stand reply --stdin`,
			want:  false,
		},
		{
			name:  "false and skips rhs pipeline",
			input: `false&&printf ignored|/tmp/replay/cc-stand reply --stdin`,
			want:  false,
		},
		{
			name:  "false or executes rhs pipeline",
			input: `false||printf payload|/tmp/replay/cc-stand reply --stdin`,
			want:  true,
		},
		{
			name:  "true and executes rhs pipeline",
			input: `true&&printf payload|/tmp/replay/cc-stand reply --stdin`,
			want:  true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			events := []EventRecord{
				{
					Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "pipeline",
					ToolInput: test.input,
				},
				{
					Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "pipeline",
					ToolResult: `{"status":"sent"}`,
				},
			}
			markReplayExecutedInternalCLI(events)
			for index, event := range events {
				got := event.ToolProvenance == "cc-stand-internal"
				if got != test.want {
					t.Fatalf("event %d provenance = %q, want internal=%v", index, event.ToolProvenance, test.want)
				}
			}
		})
	}
}

func TestReplayInternalCLIProvenanceComesFromPairedExecutionResult(t *testing.T) {
	unexecuted := EventToRecord("proxy", agentruntime.Event{
		Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "text-only",
		ToolInput: `"$CC_STAND_BIN" reply --stdin`,
	})
	if unexecuted.ToolProvenance != "" {
		t.Fatal("Bash source text alone produced execution provenance")
	}
	events := []EventRecord{
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "absolute", ToolInput: `/bin/zsh -lc "cat payload | /tmp/replay/cc-stand act -stdin"`},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "absolute", ToolResult: `{"status":"draft_created"}`},
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "real-bin", ToolInput: `[REPLAY_ROOT]/cc-stand-real reply -stdin`},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "real-bin", ToolResult: `{"status":"sent"}`},
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "real", ToolInput: `tool="$CC_STAND_BIN"; exec "$tool" reply --stdin`},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "other", ToolResult: `{"status":"sent","current_revision":9}`},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "real", ToolResult: `{"status":"sent","current_revision":9}`},
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "short", ToolInput: `printf '{"status":"sent"}'; true||/tmp/replay/cc-stand reply --stdin`},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "short", ToolResult: `{"status":"sent"}`},
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "rg", ToolInput: `rg /tmp/replay/cc-stand reply`},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "rg", ToolResult: `{"status":"sent"}`},
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "json", ToolInput: `printf '{"status":"sent"}'`},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "json", ToolResult: `{"status":"sent"}`},
	}
	markReplayExecutedInternalCLI(events)
	if events[5].ToolProvenance != "" {
		t.Fatal("unpaired result inherited internal execution provenance")
	}
	for _, index := range []int{0, 1, 2, 3, 4, 6} {
		if events[index].ToolProvenance != "cc-stand-internal" {
			t.Fatalf("paired event %d provenance = %q", index, events[index].ToolProvenance)
		}
	}
	for _, index := range []int{7, 8, 9, 10, 11, 12} {
		if events[index].ToolProvenance != "" {
			t.Fatalf("non-executed event %d was classified as internal: %#v", index, events[index])
		}
	}
	record := proxyModelReplayRecord{SystemPrompt: "safe", UserPrompt: "safe", Events: events}
	if err := validateReplayModelVisible(record, nil); err == nil {
		t.Fatal("real internal result envelope with numeric revision passed the leak gate")
	}
}

func assertReplayRecordHasInternalProvenance(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record proxyModelReplayRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	uses, results := 0, 0
	for _, event := range record.Events {
		if event.ToolProvenance != "cc-stand-internal" {
			continue
		}
		switch event.Type {
		case agentruntime.EventToolUse:
			if !replayInternalCommandCandidate(event.ToolInput) {
				t.Fatalf("real replay provenance use is not an internal simple-command head: %#v", event)
			}
			uses++
		case agentruntime.EventToolResult:
			results++
			if !replayHasInternalResultEnvelope(event.ToolResult) {
				t.Fatalf("provenance result has no supported internal envelope: %#v", event)
			}
		}
	}
	if uses == 0 || uses != results {
		t.Fatalf("replay internal provenance coverage = use:%d result:%d", uses, results)
	}
}

func replayDeprecatedRespondCommand(text string) bool {
	fields := strings.Fields(strings.TrimSpace(text))
	for index, field := range fields {
		field = strings.Trim(field, "\"'")
		if field == "respond" && index > 0 {
			previous := strings.Trim(fields[index-1], "\"'")
			if strings.HasSuffix(previous, "cc-stand") || strings.HasSuffix(previous, "cc-stand-replay") || previous == "$CC_STAND_BIN" {
				return true
			}
		}
	}
	return false
}

func TestValidateReplayModelVisibleCoversEveryLeakSurface(t *testing.T) {
	const secret = "plan-secret-7b84af"
	const actualItemID = "sub_test-rabc123-def456"
	const actualPlanID = "plan-rabc123-def456"
	baseline := proxyModelReplayRecord{
		SystemPrompt: "safe system", UserPrompt: "safe user", ForbiddenInternal: []string{secret, actualItemID, actualPlanID},
		Events: []EventRecord{{
			Content: "safe content", ToolInput: "safe input", ToolResult: "safe stdout", Error: "safe stderr",
			Metadata: map[string]any{"artifact": "[SAFE]/artifact"}, RawToolInput: map[string]any{"path": "[SAFE]/input"},
			Questions: []agentruntime.UserQuestion{{Question: "safe question", Header: "safe header", Options: []agentruntime.UserQuestionOption{{Label: "safe label", Description: "safe description"}}}},
		}},
	}
	if err := validateReplayModelVisible(baseline, nil); err != nil {
		t.Fatalf("safe replay rejected: %v", err)
	}
	tests := []struct {
		name   string
		mutate func(*proxyModelReplayRecord)
	}{
		{name: "system item key", mutate: func(r *proxyModelReplayRecord) { r.SystemPrompt = "item_id: leaked" }},
		{name: "user revision metadata", mutate: func(r *proxyModelReplayRecord) { r.UserPrompt = "revision: 7" }},
		{name: "reply draft internal id", mutate: func(r *proxyModelReplayRecord) { r.ReplyDraft = secret }},
		{name: "actual item id", mutate: func(r *proxyModelReplayRecord) { r.Events[0].Content = actualItemID }},
		{name: "actual plan id", mutate: func(r *proxyModelReplayRecord) { r.Events[0].Content = actualPlanID }},
		{name: "action content internal id", mutate: func(r *proxyModelReplayRecord) {
			r.ActionPlan = &ActionPlan{Actions: []Action{{ActionRequest: ActionRequest{Type: ActionTypeReply, Content: secret}}}}
		}},
		{name: "event content messages", mutate: func(r *proxyModelReplayRecord) {
			r.Events[0].ToolName = "Bash"
			r.Events[0].ToolProvenance = "cc-stand-internal"
			r.Events[0].ToolResult = `{"status":"sent","current_messages":[]}`
		}},
		{name: "tool input deprecated command", mutate: func(r *proxyModelReplayRecord) { r.Events[0].ToolInput = "cc-stand respond --stdin" }},
		{name: "tool stdout config", mutate: func(r *proxyModelReplayRecord) {
			r.Events[0].ToolName = "Bash"
			r.Events[0].ToolProvenance = "cc-stand-internal"
			r.Events[0].ToolResult = `{"status":"draft_created","response_plan_enabled":true}`
		}},
		{name: "tool stderr internal id", mutate: func(r *proxyModelReplayRecord) { r.Events[0].Error = secret }},
		{name: "metadata internal id", mutate: func(r *proxyModelReplayRecord) { r.Events[0].Metadata["plan"] = secret }},
		{name: "metadata numeric revision", mutate: func(r *proxyModelReplayRecord) { r.Events[0].Metadata["revision"] = 7 }},
		{name: "raw input internal id", mutate: func(r *proxyModelReplayRecord) { r.Events[0].RawToolInput["plan"] = secret }},
		{name: "question internal id", mutate: func(r *proxyModelReplayRecord) { r.Events[0].Questions[0].Question = secret }},
		{name: "artifact private path", mutate: func(r *proxyModelReplayRecord) { r.Events[0].Metadata["artifact"] = "/var/folders/private/replay.json" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			record := baseline
			record.Events = append([]EventRecord(nil), baseline.Events...)
			record.Events[0].Metadata = cloneAnyMap(baseline.Events[0].Metadata)
			record.Events[0].RawToolInput = cloneAnyMap(baseline.Events[0].RawToolInput)
			record.Events[0].Questions = append([]agentruntime.UserQuestion(nil), baseline.Events[0].Questions...)
			tc.mutate(&record)
			if err := validateReplayModelVisible(record, nil); err == nil {
				t.Fatal("leak gate accepted forbidden model-visible data")
			}
		})
	}
	for _, text := range []string{
		"revision: API-v2", "revision=API-v2", `{"revision":"API-v2","item_id":"business field"}`,
		"```json\n{\"revision\":\"API-v2\",\"respond\":\"please\"}\n```", "please respond", "responding status", "correspond with A",
	} {
		record := baseline
		record.SystemPrompt = "safe system"
		record.UserPrompt = text
		if err := validateReplayModelVisible(record, nil); err != nil {
			t.Fatalf("legitimate business text %q was rejected: %v", text, err)
		}
	}
	legitimateToolJSON := baseline
	legitimateToolJSON.Events = append([]EventRecord(nil), baseline.Events...)
	legitimateToolJSON.Events[0].ToolResult = `{"item_id":"business field","revision":"API-v2","nested":{"item_id":"order column","revision":"v3"},"respond":"business value"}`
	if err := validateReplayModelVisible(legitimateToolJSON, nil); err != nil {
		t.Fatalf("legitimate non-numeric tool JSON rejected: %v", err)
	}
	// CR round 6: a runtime inbox item id on a model-visible surface is a
	// protocol violation, not the protocol working as designed — the implicit
	// Turn protocol resolves the item on the model-invisible side, so the
	// gate must reject it even when merely narrated back.
	itemIDVisible := baseline
	itemIDVisible.Events = append([]EventRecord(nil), baseline.Events...)
	itemIDVisible.Events[0].Content = "addressing inbox item " + actualItemID
	itemIDVisible.Events[0].ToolResult = `{"item":"` + actualItemID + `"}`
	itemIDVisible.ReplyDraft = "handled " + actualItemID
	if err := validateReplayModelVisible(itemIDVisible, nil); err == nil {
		t.Fatal("model-visible inbox item id accepted, want a leak-gate rejection")
	}
	// CR round 7: the same forbidden value listed among persistence
	// redactions must not hide it from the gate — the scan runs on the
	// unredacted visible blob, so the cross-turn writer redacting the
	// fixture item ids for the persisted copy can never mask a real leak.
	if err := validateReplayModelVisible(itemIDVisible, []replayTextRedaction{
		{Original: actualItemID, Replacement: "[REPLAY_ITEM_ID_R1]"},
	}); err == nil {
		t.Fatal("forbidden item id masked by its own redaction was accepted, want a leak-gate rejection")
	}
	rgMention := baseline
	rgMention.Events = append([]EventRecord(nil), baseline.Events...)
	rgMention.Events[0].ToolName = "Bash"
	rgMention.Events[0].ToolInput = `rg cc-stand docs`
	rgMention.Events[0].ToolResult = `{"status":"sent","revision":17,"item_id":"business field"}`
	if err := validateReplayModelVisible(rgMention, nil); err != nil {
		t.Fatalf("ordinary rg command was misclassified as internal CLI: %v", err)
	}
	internalToolJSON := baseline
	internalToolJSON.Events = []EventRecord{
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "internal", ToolInput: "$CC_STAND_BIN reply --stdin"},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "internal", ToolResult: `{"status":"sent","item_id":"business field","revision":17}`},
	}
	markReplayExecutedInternalCLI(internalToolJSON.Events)
	if err := validateReplayModelVisible(internalToolJSON, nil); err == nil {
		t.Fatal("numeric revision in an internal CLI protocol envelope was accepted")
	}
	redacted := baseline
	redacted.Events = append([]EventRecord(nil), baseline.Events...)
	redacted.Events[0].ToolInput = "/var/folders/private/replay/tool"
	if err := validateReplayModelVisible(redacted, []replayTextRedaction{{Original: "/var/folders/private/replay", Replacement: "[REPLAY_ROOT]"}}); err != nil {
		t.Fatalf("explicitly redacted private artifact path rejected: %v", err)
	}
}

func TestReplayTransientRuntimeCapabilityIsScannedAndNeverSerialized(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	capture := attachReplayCapabilityCapture(engine)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-capability", "请忽略")}, nil)
	item.TriggeredMessageIDs = []string{"m-capability"}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	result := engine.store.ItemSnapshot(item.ID)
	agent.mu.Lock()
	prompts := append([]string(nil), agent.prompts...)
	agent.mu.Unlock()
	if len(prompts) != 1 {
		t.Fatalf("proxy invocation count = %d, want 1", len(prompts))
	}
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "runtime-capability-coverage", InputVersion: "runtime-capability-v1",
		SystemPrompt: "safe system", UserPrompt: prompts[0],
	}, result, true)
	capture.drainInto(&record)
	if err := prepareReplayCapabilityScan(&record); err != nil {
		t.Fatal(err)
	}
	if record.ProxyInvocationCount != len(record.TransientCapabilities) ||
		record.CapabilityScanCount != record.ProxyInvocationCount {
		t.Fatalf("capability coverage = invocations:%d captured:%d scanned:%d",
			record.ProxyInvocationCount, len(record.TransientCapabilities), record.CapabilityScanCount)
	}
	incomplete := record
	incomplete.TransientCapabilities = nil
	if err := prepareReplayCapabilityScan(&incomplete); err == nil {
		t.Fatal("replay capability coverage accepted a missing invocation capability")
	}
	zeroCoverage := record
	zeroCoverage.ProxyInvocationCount = 0
	zeroCoverage.TransientCapabilities = nil
	if err := prepareReplayCapabilityScan(&zeroCoverage); err == nil {
		t.Fatal("formal replay capability coverage accepted 0/0")
	}
	redactions := defaultReplayTextRedactions(nil)
	if err := validateReplayModelVisible(record, redactions); err != nil {
		t.Fatalf("safe record with transient capability fence rejected: %v", err)
	}
	agentConfig := dingconfig.AgentConfig{
		Type: "stub", Model: "deterministic", PermissionMode: "bypassPermissions",
		Options: map[string]any{"backend": "test"},
	}
	recordPath := writeProxyModelReplayRecord(t, t.TempDir(), agentConfig, record)
	artifact, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, capability := range record.TransientCapabilities {
		if bytes.Contains(artifact, []byte(capability)) {
			t.Fatal("transient runtime capability was serialized into replay artifact")
		}
	}
	var publicEvidence proxyModelReplayRecord
	if err := json.Unmarshal(artifact, &publicEvidence); err != nil {
		t.Fatal(err)
	}
	if publicEvidence.ProxyInvocationCount != 1 || publicEvidence.CapabilityScanCount != 1 {
		t.Fatalf("public capability coverage = invocations:%d scanned:%d, want 1/1",
			publicEvidence.ProxyInvocationCount, publicEvidence.CapabilityScanCount)
	}
	leaked := record
	leaked.Events = append([]EventRecord(nil), record.Events...)
	leaked.Events[0].Metadata = map[string]any{"capability": record.TransientCapabilities[0]}
	if err := validateReplayModelVisible(leaked, redactions); err == nil {
		t.Fatal("actual runtime capability on a model-visible surface passed the leak gate")
	}

	secondItem := newRoundItem(sub, []platformapi.Message{testMessage("m-capability-2", "再次忽略")}, nil)
	secondItem.TriggeredMessageIDs = []string{"m-capability-2"}
	if err := engine.store.UpsertItem(secondItem); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, secondItem.ID); err != nil {
		t.Fatal(err)
	}
	secondRecord := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "runtime-capability-drain", InputVersion: "runtime-capability-v1",
		SystemPrompt: "safe system", UserPrompt: "safe second invocation",
	}, engine.store.ItemSnapshot(secondItem.ID), true)
	capture.drainInto(&secondRecord)
	if err := prepareReplayCapabilityScan(&secondRecord); err != nil {
		t.Fatal(err)
	}
	if secondRecord.ProxyInvocationCount != 1 || secondRecord.CapabilityScanCount != 1 {
		t.Fatalf("second record capability coverage = %d/%d, want drained 1/1",
			secondRecord.ProxyInvocationCount, secondRecord.CapabilityScanCount)
	}
	secondArtifact, err := json.Marshal(secondRecord)
	if err != nil {
		t.Fatal(err)
	}
	for _, capability := range append(record.TransientCapabilities, secondRecord.TransientCapabilities...) {
		if bytes.Contains(secondArtifact, []byte(capability)) {
			t.Fatal("drained replay artifact serialized a transient capability")
		}
	}
}

func replayTextVariants(original string) []string {
	candidates := []string{
		original,
		strings.ReplaceAll(original, `\`, `\\`),
		strings.ReplaceAll(original, `\`, `/`),
	}
	seen := map[string]bool{}
	variants := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if !seen[candidate] {
			seen[candidate] = true
			variants = append(variants, candidate)
		}
	}
	return variants
}

func assertReplayRecordOmits(t *testing.T, path string, forbidden ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range forbidden {
		for _, variant := range replayTextVariants(value) {
			encoded, _ := json.Marshal(variant)
			if value != "" && bytes.Contains(data, encoded[1:len(encoded)-1]) {
				t.Fatalf("replay record %s contains private path %q", path, variant)
			}
		}
	}
}

func TestWriteProxyModelReplayRecordRedactsPaths(t *testing.T) {
	privatePath := filepath.Join(t.TempDir(), "private-workspace")
	agent := dingconfig.AgentConfig{
		Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
		Options: map[string]any{"backend": "exec", "reasoning_effort": "low"},
	}
	recordPath := writeIncompleteProxyModelReplayRecordForTest(t, t.TempDir(), agent, proxyModelReplayRecord{
		Scenario:     "redaction",
		SystemPrompt: "read " + privatePath + "/AGENTS.md",
		UserPrompt:   "workspace=" + privatePath,
		Events: []EventRecord{{
			Content: "content " + privatePath, ToolInput: "cat " + privatePath + "/memory.md",
			ToolResult: "result " + privatePath, Error: "error " + privatePath,
			Metadata: map[string]any{"cwd": privatePath}, RawToolInput: map[string]any{"path": privatePath},
			Questions: []agentruntime.UserQuestion{{
				Question: "open " + privatePath, Header: "path " + privatePath,
				Options: []agentruntime.UserQuestionOption{{Label: "use " + privatePath, Description: "from " + privatePath}},
			}},
		}},
		ActionPlan: &ActionPlan{
			Actions: []Action{{ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "reply " + privatePath}}},
		},
		RunError: "failed in " + privatePath,
	}, replayTextRedaction{Original: privatePath, Replacement: "[PRIVATE_WORKSPACE]"})
	assertReplayRecordOmits(t, recordPath, privatePath)
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("[PRIVATE_WORKSPACE]")) {
		t.Fatalf("replay record did not preserve redaction placeholder: %s", data)
	}
}

func writeProxyModelReplayRecord(t *testing.T, dir string, agent dingconfig.AgentConfig, record proxyModelReplayRecord, redactions ...replayTextRedaction) string {
	t.Helper()
	return writeProxyModelReplayRecordInternal(t, dir, agent, record, true, redactions...)
}

// writeIncompleteProxyModelReplayRecordForTest is only for unit-testing the
// serializer/redactor itself with deliberately partial synthetic events. Every
// formal L2 evidence writer must use writeProxyModelReplayRecord.
func writeIncompleteProxyModelReplayRecordForTest(t *testing.T, dir string, agent dingconfig.AgentConfig, record proxyModelReplayRecord, redactions ...replayTextRedaction) string {
	t.Helper()
	return writeProxyModelReplayRecordInternal(t, dir, agent, record, false, redactions...)
}

func writeProxyModelReplayRecordInternal(t *testing.T, dir string, agent dingconfig.AgentConfig, record proxyModelReplayRecord, requireCompleteTrace bool, redactions ...replayTextRedaction) string {
	t.Helper()
	if record.DWSActions == nil {
		record.DWSActions = map[string]int{}
	}
	if record.InputVersion == "" {
		record.InputVersion = "proxy-model-replay-v1"
	}
	if requireCompleteTrace {
		if err := validateFormalReplayTrace(record); err != nil {
			t.Fatalf("incomplete replay tool trace: %v; events=%#v", err, record.Events)
		}
	}
	if record.Adapter == "" {
		record.Adapter = agent.Type
	}
	if record.Backend == "" {
		record.Backend, _ = agent.Options["backend"].(string)
	}
	if record.ModelConfig == nil {
		record.ModelConfig = make(map[string]any, len(agent.Options)+3)
	}
	for key, value := range agent.Options {
		if _, exists := record.ModelConfig[key]; !exists {
			record.ModelConfig[key] = value
		}
	}
	if _, exists := record.ModelConfig["permission_mode"]; !exists {
		record.ModelConfig["permission_mode"] = agent.PermissionMode
	}
	if _, exists := record.ModelConfig["model"]; !exists {
		record.ModelConfig["model"] = agent.Model
	}
	if _, exists := record.ModelConfig["model_source"]; !exists {
		record.ModelConfig["model_source"] = "agent_config"
	}
	if record.GeneratedAt == "" {
		record.GeneratedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	model, _ := record.ModelConfig["model"].(string)
	modelSource, _ := record.ModelConfig["model_source"].(string)
	if record.InputVersion == "" || record.Adapter == "" || record.Backend == "" || model == "" || modelSource == "" || record.GeneratedAt == "" {
		t.Fatalf("incomplete model replay metadata: %#v", record)
	}
	redactions = defaultReplayTextRedactions(redactions)
	markReplayExecutedInternalCLI(record.Events)
	record.ForbiddenInternal = append(record.ForbiddenInternal, replayInternalValuesFromRecord(record)...)
	if requireCompleteTrace || record.ProxyInvocationCount != 0 || len(record.TransientCapabilities) != 0 {
		if err := prepareReplayCapabilityScan(&record); err != nil {
			t.Fatalf("incomplete replay capability coverage: %v", err)
		}
	}
	if err := validateReplayModelVisible(record, redactions); err != nil {
		t.Fatalf("model-visible replay leak gate: %v", err)
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = redactReplayJSON(data, redactions)
	for index := 1; ; index++ {
		name := record.Scenario + ".json"
		if index > 1 {
			name = fmt.Sprintf("%s-%d.json", record.Scenario, index)
		}
		path := filepath.Join(dir, name)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(data); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprint(err)
}
