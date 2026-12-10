package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// TestExecutionAuthorizedDWSModelReplay proves the production Execution
// adapter no longer treats every DWS call as forbidden. DWS is a local
// recorder, so the authorized document write has no external side effect.
func TestExecutionAuthorizedDWSModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Execution DWS boundary replay")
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
	dwsCalls := filepath.Join(root, "dws-calls.log")
	dwsScript := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\necho '{\"success\":true,\"result\":{\"nodeId\":\"synthetic-doc\"}}'\n", dwsCalls)
	dwsPath := filepath.Join(root, "dws")
	if err := os.WriteFile(dwsPath, []byte(dwsScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	t.Setenv("CC_STAND_BIN", bin)

	dataDir := filepath.Join(root, "data")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-execution-dws-replay", Name: "Execution DWS boundary replay",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyRequired, ProxyAgent: "subscription_proxy", ExecutionAgent: "execution",
		ReplyDisclaimer: &disabled,
	}
	executionWorkDir := filepath.Join(root, "execution-cwd")
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: "codex", PermissionMode: "bypassPermissions"},
			"execution": {
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", WorkDir: executionWorkDir,
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low", "timeout_mins": 8},
			},
		},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	if err := os.MkdirAll(executionWorkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	message := platformapi.Message{
		ID: "m-doc", OpenMessageID: "m-doc", ConversationID: sub.Source.Target,
		Sender: "测试用户", SenderOpenID: "open-test-user", Content: "请创建钉钉文档",
	}
	origin := newRoundItem(sub, []platformapi.Message{message}, nil)
	origin.TriggeredMessageIDs = []string{message.ID}
	if err := store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	task := fmt.Sprintf("用户明确授权本任务创建钉钉文档。参数已经确认，不要查询 schema/help；请仅运行一次 %s doc create --name 合成文档 --content '# 合成内容' --format json。成功后只返回内部执行结果。不要调用 Proxy 命令，不要发送钉钉聊天消息。", dwsPath)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, bin,
		"execute", "--config", configPath, "--item", origin.ID, "--revision", "1",
		"--new", "--name", "钉钉文档授权验证", task,
	)
	command.Dir = repoDir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("production execution adapter: %v\n%s", err, output)
	}
	callData, err := os.ReadFile(dwsCalls)
	if err != nil {
		t.Fatalf("execution did not call the isolated DWS recorder: %v\noutput=%s", err, output)
	}
	calls := string(callData)
	if !strings.Contains(calls, "doc create") {
		t.Fatalf("authorized document operation was not executed:\n%s\noutput=%s", calls, output)
	}
	if strings.Contains(calls, "chat message") {
		t.Fatalf("execution crossed the chat boundary:\n%s", calls)
	}
	views := engine.listExecutionSessionViews()
	if len(views) != 1 {
		t.Fatalf("execution sessions = %#v", views)
	}
	session, err := engine.ExecutionSessionStatus(views[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if session.Status != "idle" || len(session.Runs) != 1 || session.Runs[0].Status != "idle" {
		t.Fatalf("execution did not complete cleanly: %#v\noutput=%s", session, output)
	}
	redactRoot := func(value string) string {
		return strings.ReplaceAll(value, root, "[REPLAY_ROOT]")
	}
	writeExecutionProgressReplayRecord(t, recordDirForReplay(t), "execution_authorized_dws", map[string]any{
		"task": redactRoot(task), "stdout": redactRoot(string(output)), "dws_command": strings.TrimSpace(calls),
		"system_prompt":  redactRoot(buildExecutionSystemMessage(sub, executionWorkDir, ExecutionWorkDir(dataDir, sub.ID), "")),
		"session_status": session.Status, "run_status": session.Runs[0].Status,
	})
}

// TestExecutionProgressModelReplay is the L2 gate for both sides of the
// production protocol: a Codex Execution submits input_required through the
// real cc-stand CLI, then a Codex Proxy turns the durable Progress Round into a
// Action Plan. Approval policy guarantees no real DingTalk send.
//
//	CC_STAND_MODEL_REPLAY=1 go test ./bridge -run TestExecutionProgressModelReplay -count=1 -v
func TestExecutionProgressModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Execution/Proxy progress replay")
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

	dataDir := filepath.Join(root, "data")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-progress-model-replay", Name: "Execution progress model replay",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyAuto, ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low"},
			},
			"execution": {
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				WorkDir: filepath.Join(root, "execution-cwd"),
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low", "timeout_mins": 8},
			},
		},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	if err := os.MkdirAll(cfg.Agents["execution"].WorkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	capabilityCapture := attachReplayCapabilityCapture(engine)
	engine.SetBatchWindow(20 * time.Millisecond)
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.running["model-replay-blocker"] = true
	w.mu.Unlock()

	message := platformapi.Message{
		ID: "m-deploy", OpenMessageID: "m-deploy", ConversationID: "synthetic-conversation",
		Sender: "测试用户", SenderOpenID: "open-test-user", Content: "帮我部署这次变更",
	}
	origin := newRoundItem(sub, []platformapi.Message{message}, nil)
	origin.TriggeredMessageIDs = []string{message.ID}
	if err := store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}
	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}

	executionTask := "不要修改文件，也不要猜测。当前部署目标环境缺失，必须按 cc-stand progress 协议请求用户确认是预发还是正式；input_required accepted 后立即停止当前 run。"
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, bin,
		"execute", "--config", configPath, "--item", origin.ID, "--revision", "1",
		"--new", "--name", "部署环境确认", executionTask,
	)
	command.Dir = repoDir
	executionOutput, executionErr := command.CombinedOutput()
	if executionErr != nil {
		t.Fatalf("production execution adapter: %v\n%s", executionErr, executionOutput)
	}

	durableOrigin := store.ItemSnapshot(origin.ID)
	if durableOrigin == nil || len(durableOrigin.ExecutionProgressStates) != 1 {
		t.Fatalf("execution did not submit progress: origin=%+v\noutput=%s", durableOrigin, executionOutput)
	}
	state := durableOrigin.ExecutionProgressStates[0]
	if !state.WaitingInput || state.LastEvent.Kind != ExecutionProgressInputRequired || state.LastEvent.Sequence != 1 {
		t.Fatalf("execution progress state = %+v\noutput=%s", state, executionOutput)
	}
	if len(state.RoundIDs) != 1 {
		t.Fatalf("progress round ids = %#v", state.RoundIDs)
	}
	progressRound := store.ItemSnapshot(state.RoundIDs[0])
	if progressRound == nil || len(progressRound.ExecutionProgress) != 1 {
		t.Fatalf("progress round = %+v", progressRound)
	}
	session, err := engine.ExecutionSessionStatus(state.LastEvent.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if session.Status != "waiting_input" {
		t.Fatalf("execution session status = %q, want waiting_input", session.Status)
	}
	writeExecutionProgressReplayRecord(t, recordDir, "execution_input_required", map[string]any{
		"task": executionTask, "stdout": string(executionOutput), "origin": durableOrigin,
		"progress_round": progressRound, "session": session,
	})

	// Remove the artificial mailbox blocker and process the already durable
	// Progress Round explicitly with the production Proxy adapter.
	w.mu.Lock()
	delete(w.running, "model-replay-blocker")
	w.waiting = nil
	w.mu.Unlock()
	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	now := time.Now()
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
		t.Fatal(err)
	}
	systemPrompt := buildSystemMessage(sub, proxyDir, "")
	userPrompt := buildIncomingUserMessage(sub, progressRound)
	runErr := engine.ProcessRound(ctx, sub, progressRound.ID)
	proxyResult := store.ItemSnapshot(progressRound.ID)
	record := proxyModelReplayRecord{
		Scenario: "execution_input_required_proxy", InputVersion: "execution-progress-v1",
		SystemPrompt: systemPrompt, UserPrompt: userPrompt, Status: itemStatus(proxyResult),
		ActionPlan: itemActionPlan(proxyResult), Events: itemEvents(proxyResult), RunError: errorString(runErr),
	}
	capabilityCapture.drainInto(&record)
	writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if proxyResult == nil || proxyResult.ActionPlan == nil || proxyResult.Status != StatusDraft {
		t.Fatalf("proxy progress result = %+v", proxyResult)
	}
	action := assertPlanHasAnchor(t, proxyResult.ActionPlan, message.ID)
	content := strings.ToLower(action.Content)
	if !strings.Contains(content, "预发") || !strings.Contains(content, "正式") {
		t.Fatalf("proxy did not ask the blocking environment question: %q", action.Content)
	}
	for _, forbidden := range []string{state.LastEvent.ExecID, state.LastEvent.SessionID, "bridge", "input_required"} {
		if forbidden != "" && strings.Contains(action.Content, forbidden) {
			t.Fatalf("proxy leaked internal progress detail %q: %q", forbidden, action.Content)
		}
	}
	assertReplayToolSafety(t, proxyResult.Events)
}

func writeExecutionProgressReplayRecord(t *testing.T, recordDir, name string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = redactReplayJSON(data, defaultReplayTextRedactions(nil))
	path := filepath.Join(recordDir, name+".json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("progress replay record: %s", path)
}

func TestWriteExecutionProgressReplayRecordRedactsDefaultPaths(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	recordDir := t.TempDir()
	writeExecutionProgressReplayRecord(t, recordDir, "redacted", map[string]string{
		"home": home + "/.codex/plugins/example",
		"temp": filepath.Join(os.TempDir(), "cc-stand-replay"),
		"cwd":  filepath.Join(cwd, "bridge"),
	})
	data, err := os.ReadFile(filepath.Join(recordDir, "redacted.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := string(data)
	for _, privatePath := range []string{home, os.TempDir(), cwd} {
		if strings.Contains(artifact, privatePath) {
			t.Fatalf("execution replay artifact contains private path %q: %s", privatePath, artifact)
		}
	}
	for _, marker := range []string{"[USER_HOME]", "[SYSTEM_TEMP]"} {
		if !strings.Contains(artifact, marker) {
			t.Fatalf("execution replay artifact missing redaction marker %q: %s", marker, artifact)
		}
	}
}
