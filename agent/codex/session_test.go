package codex

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestNormalizeReasoningEffort_RejectsMinimal(t *testing.T) {
	if got := normalizeReasoningEffort("minimal"); got != "" {
		t.Fatalf("normalizeReasoningEffort(minimal) = %q, want empty", got)
	}
	if got := normalizeReasoningEffort("min"); got != "" {
		t.Fatalf("normalizeReasoningEffort(min) = %q, want empty", got)
	}
}

func TestCodexExecSessionRejectsSecondActiveTurn(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	if err := cs.acquireTurn(false); err != nil {
		t.Fatalf("acquire first turn: %v", err)
	}
	defer cs.releaseTurn()

	if err := cs.Send("second turn", nil, nil); err == nil || !strings.Contains(err.Error(), "already active") {
		t.Fatalf("Send() error = %v, want active-turn rejection", err)
	}
}

func TestCodexExecSessionNamesThreadAfterThreadStarted(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	type renameCall struct {
		threadID string
		name     string
	}
	calls := make(chan renameCall, 1)
	cs.renameThread = func(threadID, name string) error {
		calls <- renameCall{threadID: threadID, name: name}
		return nil
	}

	if err := cs.SetSessionName("发布生产环境"); err != nil {
		t.Fatalf("SetSessionName: %v", err)
	}
	cs.handleEvent(map[string]any{"type": "thread.started", "thread_id": "thread-exec-1"})

	select {
	case got := <-calls:
		if got.threadID != "thread-exec-1" || got.name != "发布生产环境" {
			t.Fatalf("rename call = %#v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for exec thread rename")
	}
}

func TestCodexExecSessionCloseWaitsForThreadName(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "", "", "", "thread-exec-2", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	cs.renameThread = func(string, string) error {
		close(started)
		<-release
		return nil
	}
	if err := cs.SetSessionName("核对发布结果"); err != nil {
		t.Fatalf("SetSessionName: %v", err)
	}
	<-started

	closed := make(chan error, 1)
	go func() { closed <- cs.Close() }()
	select {
	case err := <-closed:
		t.Fatalf("Close returned before thread naming completed: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-closed; err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestCodexExecSessionDoesNotNameHiddenThread(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "", "", "", "thread-hidden", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()
	cs.exposeInCodexApp = false

	called := make(chan struct{}, 1)
	cs.renameThread = func(string, string) error {
		called <- struct{}{}
		return nil
	}
	if err := cs.SetSessionName("不应显示"); err != nil {
		t.Fatalf("SetSessionName: %v", err)
	}
	cs.handleEvent(map[string]any{"type": "thread.started", "thread_id": "thread-hidden"})

	select {
	case <-called:
		t.Fatal("hidden Codex exec thread was named through app-server")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAvailableReasoningEfforts_ExcludesMinimal(t *testing.T) {
	agent := &Agent{}
	got := agent.AvailableReasoningEfforts()
	want := []string{"low", "medium", "high", "xhigh"}
	if len(got) != len(want) {
		t.Fatalf("AvailableReasoningEfforts len = %d, want %d, got=%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("AvailableReasoningEfforts[%d] = %q, want %q, got=%v", i, got[i], want[i], got)
		}
	}
}

func TestBuildExecArgs_IncludesReasoningEffort(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "o3", "high", "full-auto", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}

	args := cs.buildExecArgs("hello", nil)

	want := []string{
		"exec",
		"--skip-git-repo-check",
		"--full-auto",
		"--model",
		"o3",
		"-c",
		`model_reasoning_effort="high"`,
		"--json",
		"--cd",
		"/tmp/project",
		"-",
	}
	if len(args) != len(want) {
		t.Fatalf("args len = %d, want %d, args=%v", len(args), len(want), args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("args[%d] = %q, want %q, args=%v", i, args[i], want[i], args)
		}
	}
}

func TestBuildExecArgs_DefaultModelUsesGPT55(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "default", "", "full-auto", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}

	args := cs.buildExecArgs("hello", nil)

	if containsSequence(args, []string{"--model", "default"}) {
		t.Fatalf("args should not pass unsupported default model to Codex CLI: %v", args)
	}
	if !containsSequence(args, []string{"--model", "gpt-5.5"}) {
		t.Fatalf("args should map default model to gpt-5.5: %v", args)
	}
}

func TestBuildExecArgs_IncludesBaseURL(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "o3", "high", "full-auto", "", "https://custom.api.example.com", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}

	args := cs.buildExecArgs("hello", nil)

	if !containsSequence(args, []string{"-c", `openai_base_url="https://custom.api.example.com"`}) {
		t.Fatalf("args missing openai_base_url config flag: %v", args)
	}
}

func TestBuildExecArgs_IncludesDeveloperInstructions(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "o3", "high", "full-auto", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	cs.developerInstructions = "cc-stand protocol\n第二行"

	args := cs.buildExecArgs("hello", nil)

	if !containsSequence(args, []string{"-c", `developer_instructions="cc-stand protocol\n第二行"`}) {
		t.Fatalf("args missing developer_instructions config flag: %v", args)
	}
}

func TestBuildExecArgs_OutputOnlyDisablesToolSurfaces(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/output-only", "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	cs.outputOnly = true
	cs.outputSchemaPath = "/tmp/output-only/schema.json"
	cs.mode = "yolo"
	cs.threadID.Store("must-not-resume")

	args := cs.buildExecArgs("hello", nil)
	if containsSequence(args, []string{"exec", "resume"}) {
		t.Fatalf("output-only args resumed a persistent session: %v", args)
	}
	for _, sequence := range [][]string{
		{"--ephemeral"},
		{"--sandbox", "read-only"},
		{"--ignore-user-config"},
		{"--ignore-rules"},
		{"-c", `web_search="disabled"`},
		{"-c", `shell_environment_policy.inherit="none"`},
		{"--output-schema", "/tmp/output-only/schema.json"},
	} {
		if !containsSequence(args, sequence) {
			t.Fatalf("output-only args missing %v: %v", sequence, args)
		}
	}
	for _, feature := range codexOutputOnlyDisabledFeatures {
		if !containsSequence(args, []string{"--disable", feature}) {
			t.Fatalf("output-only args did not disable %q: %v", feature, args)
		}
	}
	if containsSequence(args, []string{"--full-auto"}) || containsSequence(args, []string{"--dangerously-bypass-approvals-and-sandbox"}) {
		t.Fatalf("output-only args enabled write-capable mode: %v", args)
	}
}

func TestStartToollessSessionUsesIsolatedTemporaryWorkspace(t *testing.T) {
	configuredWorkDir := t.TempDir()
	binDir := t.TempDir()
	writeFakeCodexScript(t, binDir, "#!/bin/sh\nexit 0\n", "exit 0")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	rawAgent, err := New(map[string]any{
		"work_dir": configuredWorkDir,
		"backend":  "app_server",
	})
	if err != nil {
		t.Fatal(err)
	}
	starter, ok := rawAgent.(agentruntime.ToollessSessionStarter)
	if !ok {
		t.Fatalf("agent type = %T, want ToollessSessionStarter", rawAgent)
	}
	sess, err := starter.StartToollessSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := sess.(*codexSession)
	if !ok {
		t.Fatalf("session type = %T, want *codexSession", sess)
	}
	if !cs.outputOnly || cs.workDir == configuredWorkDir {
		t.Fatalf("output-only session was not isolated: %#v", cs)
	}
	if _, err := os.Stat(cs.outputSchemaPath); err != nil {
		t.Fatalf("output schema missing: %v", err)
	}
	isolatedDir := cs.workDir
	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(isolatedDir); !os.IsNotExist(err) {
		t.Fatalf("isolated workspace was not removed, stat err=%v", err)
	}
}

func TestAgentPassesSystemPromptToToollessSession(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFakeCodexScript(t, binDir, "#!/bin/sh\nexit 0\n", "exit 0")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	rawAgent, err := New(map[string]any{
		"work_dir":      workDir,
		"system_prompt": "cc-stand recovery protocol",
	})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := rawAgent.(*Agent).StartToollessSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	cs, ok := sess.(*codexSession)
	if !ok {
		t.Fatalf("session type = %T, want *codexSession", sess)
	}
	if !containsSequence(cs.buildExecArgs("hello", nil), []string{"-c", `developer_instructions="cc-stand recovery protocol"`}) {
		t.Fatalf("exec session did not inherit system_prompt: %v", cs.buildExecArgs("hello", nil))
	}
}

func TestBuildExecArgs_IncludesModelProvider(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "openai/gpt-5.3-codex", "", "full-auto", "", "https://router.example.com/api/v1", nil, "shengsuanyun")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}

	args := cs.buildExecArgs("hello", nil)

	if !containsSequence(args, []string{"-c", `model_provider="shengsuanyun"`}) {
		t.Fatalf("args missing model_provider config flag: %v", args)
	}
	if !containsSequence(args, []string{"-c", `openai_base_url="https://router.example.com/api/v1"`}) {
		t.Fatalf("args missing openai_base_url config flag: %v", args)
	}
}

func TestBuildExecArgs_ResumeOmitsCdFlag(t *testing.T) {
	cs, err := newCodexSession(context.Background(), "codex", nil, "/tmp/project", "", "", "full-auto", "thread-abc", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}

	args := cs.buildExecArgs("hello", nil)

	// codex exec resume does not support --cd; verify it's absent.
	for i, arg := range args {
		if arg == "--cd" {
			t.Fatalf("resume args should not contain --cd, but found at index %d: %v", i, args)
		}
	}

	// --json and stdin marker must still be present.
	if !containsSequence(args, []string{"--json", "-"}) {
		t.Fatalf("resume args missing --json + stdin marker: %v", args)
	}
}

func TestGetModelAndReasoningEffort_FromRuntimeConfigWhenUnset(t *testing.T) {
	oldRuntimeConfigTimeout := codexRuntimeConfigTimeout
	codexRuntimeConfigTimeout = 10 * time.Second
	t.Cleanup(func() {
		codexRuntimeConfigTimeout = oldRuntimeConfigTimeout
	})

	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	script := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"id":1,"result":{"protocolVersion":"2"}}\n'
      ;;
    *'"method":"config/read"'*)
      printf '{"id":2,"result":{"config":{"model":"gpt-5.4","model_reasoning_effort":"xhigh"},"origins":{}}}\n'
      ;;
  esac
done
`
	powershellScript := `
while (($line = [Console]::In.ReadLine()) -ne $null) {
  if ($line -like '*"method":"initialize"*') {
    [Console]::Out.WriteLine('{"id":1,"result":{"protocolVersion":"2"}}')
  } elseif ($line -like '*"method":"config/read"*') {
    [Console]::Out.WriteLine('{"id":2,"result":{"config":{"model":"gpt-5.4","model_reasoning_effort":"xhigh"},"origins":{}}}')
  }
}
`
	writeFakeCodexScript(t, binDir, script, powershellScript)

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	if got := cs.GetModel(); got != "gpt-5.4" {
		t.Fatalf("GetModel() = %q, want gpt-5.4", got)
	}
	if got := cs.GetReasoningEffort(); got != "xhigh" {
		t.Fatalf("GetReasoningEffort() = %q, want xhigh", got)
	}
}

func TestRefreshContextUsageFromRollout_UsesLastTokenCount(t *testing.T) {
	workDir := t.TempDir()
	codexHome := filepath.Join(workDir, ".codex")
	rolloutDir := filepath.Join(codexHome, "sessions", "2026", "04", "12")
	if err := os.MkdirAll(rolloutDir, 0o755); err != nil {
		t.Fatalf("mkdir rollout dir: %v", err)
	}

	sessionID := "019d8019-d05a-7612-ace2-db549494c0f9"
	rolloutPath := filepath.Join(rolloutDir, "rollout-2026-04-12T05-11-08-"+sessionID+".jsonl")
	rollout := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"` + sessionID + `","cwd":"/tmp/project"}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"codex"}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50665316,"cached_input_tokens":46971872,"output_tokens":156453,"reasoning_output_tokens":75023,"total_tokens":50821769},"last_token_usage":{"input_tokens":180805,"cached_input_tokens":139776,"output_tokens":619,"reasoning_output_tokens":32,"total_tokens":181424},"model_context_window":258400},"rate_limits":{"limit_id":"codex"}}}`,
		"",
	}, "\n")
	if err := os.WriteFile(rolloutPath, []byte(rollout), 0o644); err != nil {
		t.Fatalf("write rollout: %v", err)
	}

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", sessionID, "", []string{"CODEX_HOME=" + codexHome}, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	cs.refreshContextUsageFromRollout()

	usage := cs.GetContextUsage()
	if usage == nil {
		t.Fatal("GetContextUsage() = nil, want rollout token count")
	}
	if usage.UsedTokens != 181424 {
		t.Fatalf("used tokens = %d, want 181424", usage.UsedTokens)
	}
	if usage.BaselineTokens != codexContextBaselineTokens {
		t.Fatalf("baseline tokens = %d, want %d", usage.BaselineTokens, codexContextBaselineTokens)
	}
	if usage.TotalTokens != 181424 {
		t.Fatalf("total tokens = %d, want 181424", usage.TotalTokens)
	}
	if usage.InputTokens != 180805 {
		t.Fatalf("input tokens = %d, want 180805", usage.InputTokens)
	}
	if usage.ContextWindow != 258400 {
		t.Fatalf("context window = %d, want 258400", usage.ContextWindow)
	}
}

func TestGetSessionHistorySkipsLargeInjectedContext(t *testing.T) {
	codexHome := t.TempDir()
	rolloutDir := filepath.Join(codexHome, "sessions", "2026", "07", "10")
	if err := os.MkdirAll(rolloutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionID := "019f-history-large-context"
	path := filepath.Join(rolloutDir, "rollout-2026-07-10T10-00-00-"+sessionID+".jsonl")
	largeSystemContext := "<recommended_plugins>" + strings.Repeat("x", 400_000)
	lines := []map[string]any{
		{
			"timestamp": "2026-07-10T10:00:00Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message", "role": "user",
				"content": []map[string]any{{"type": "input_text", "text": largeSystemContext}},
			},
		},
		{
			"timestamp": "2026-07-10T10:01:00Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message", "role": "user",
				"content": []map[string]any{{"type": "input_text", "text": "实际用户消息"}},
			},
		},
		{
			"timestamp": "2026-07-10T10:02:00Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message", "role": "assistant",
				"content": []map[string]any{{"type": "output_text", "text": "实际助手回复"}},
			},
		},
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, line := range lines {
		if err := enc.Encode(line); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	entries, err := getSessionHistory(sessionID, codexHome, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Content != "实际用户消息" || entries[1].Content != "实际助手回复" {
		t.Fatalf("history = %#v, want actual user/assistant entries after large context", entries)
	}
}

func TestSend_WithImages_PassesImageArgsAndDefaultPrompt(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	argsFile := filepath.Join(workDir, "args.txt")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"$CODEX_ARGS_FILE.tmp\"\nmv \"$CODEX_ARGS_FILE.tmp\" \"$CODEX_ARGS_FILE\"\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-1\"}'\n" +
		"printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
	powershellScript := `
[IO.File]::WriteAllLines($env:CODEX_ARGS_FILE + ".tmp", (fakeCodexArgs))
[IO.File]::Move($env:CODEX_ARGS_FILE + ".tmp", $env:CODEX_ARGS_FILE)
[Console]::Out.WriteLine('{"type":"thread.started","thread_id":"thread-1"}')
[Console]::Out.WriteLine('{"type":"turn.completed"}')
`
	writeFakeCodexScript(t, binDir, script, powershellScript)

	t.Setenv("CODEX_ARGS_FILE", argsFile)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	img := agentruntime.ImageAttachment{
		MimeType: "image/png",
		Data:     []byte("png-bytes"),
		FileName: "sample.png",
	}
	if err := cs.Send("", []agentruntime.ImageAttachment{img}, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	args := waitForArgsFile(t, argsFile)
	if !containsSequence(args, []string{"exec", "--skip-git-repo-check"}) {
		t.Fatalf("args missing exec prelude: %v", args)
	}
	if !containsSequence(args, []string{"--json", "--cd"}) {
		t.Fatalf("args missing --json --cd sequence: %v", args)
	}
	imagePath := valueAfter(args, "--image")
	if imagePath == "" {
		t.Fatalf("args missing --image: %v", args)
	}
	if !strings.HasPrefix(imagePath, agentruntime.WorkspaceImageDir(workDir)+string(filepath.Separator)) {
		t.Fatalf("image path = %q, want under work dir image cache", imagePath)
	}
	data, err := os.ReadFile(imagePath)
	if err != nil {
		t.Fatalf("read staged image: %v", err)
	}
	if string(data) != string(img.Data) {
		t.Fatalf("staged image content = %q, want %q", string(data), string(img.Data))
	}
	if got := args[len(args)-1]; got != "-" {
		t.Fatalf("last arg = %q, want stdin marker '-'; args=%v", got, args)
	}
}

func TestCodexSessionStageImagesRejectsSymlinkedArtifactRoot(t *testing.T) {
	workDir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workDir, ".cc-stand")); err != nil {
		t.Skipf("create symlink: %v", err)
	}
	cs := &codexSession{workDir: workDir}

	if _, paths, err := cs.stageImages("inspect", []agentruntime.ImageAttachment{{
		MimeType: "image/png",
		Data:     []byte("image-bytes"),
	}}); err == nil {
		t.Fatalf("stageImages() paths = %v, nil; want link rejection", paths)
	}
	if _, err := os.Stat(filepath.Join(outside, "images")); !os.IsNotExist(err) {
		t.Fatalf("outside image directory stat error = %v, want not-exist", err)
	}
}

func TestSend_ResumeWithImages_PlacesSessionBeforeImageFlags(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	argsFile := filepath.Join(workDir, "args.txt")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"$CODEX_ARGS_FILE.tmp\"\nmv \"$CODEX_ARGS_FILE.tmp\" \"$CODEX_ARGS_FILE\"\n" +
		"printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
	powershellScript := `
[IO.File]::WriteAllLines($env:CODEX_ARGS_FILE + ".tmp", (fakeCodexArgs))
[IO.File]::Move($env:CODEX_ARGS_FILE + ".tmp", $env:CODEX_ARGS_FILE)
[Console]::Out.WriteLine('{"type":"turn.completed"}')
`
	writeFakeCodexScript(t, binDir, script, powershellScript)

	t.Setenv("CODEX_ARGS_FILE", argsFile)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "thread-123", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	if err := cs.Send("describe this", []agentruntime.ImageAttachment{{MimeType: "image/jpeg", Data: []byte("jpg")}}, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	args := waitForArgsFile(t, argsFile)
	if !containsSequence(args, []string{"exec", "resume", "--skip-git-repo-check"}) {
		t.Fatalf("args missing resume prelude: %v", args)
	}
	tidIndex := indexOf(args, "thread-123")
	imageIndex := indexOf(args, "--image")
	jsonIndex := indexOf(args, "--json")
	promptIndex := indexOf(args, "-")
	if tidIndex == -1 || imageIndex == -1 || jsonIndex == -1 || promptIndex == -1 {
		t.Fatalf("missing resume/image/json/stdin args: %v", args)
	}
	// Verify order: thread-id -> --image -> --json -> --cd -> prompt
	if !(tidIndex < imageIndex && imageIndex < jsonIndex && jsonIndex < promptIndex) {
		t.Fatalf("unexpected arg order: %v", args)
	}
}

func TestSend_UsesStdinForMultilinePrompt(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	argsFile := filepath.Join(workDir, "args.txt")
	stdinFile := filepath.Join(workDir, "stdin.txt")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"$CODEX_ARGS_FILE.tmp\"\nmv \"$CODEX_ARGS_FILE.tmp\" \"$CODEX_ARGS_FILE\"\n" +
		"cat > \"$CODEX_STDIN_FILE\"\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-stdin\"}'\n" +
		"printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
	powershellScript := `
[IO.File]::WriteAllLines($env:CODEX_ARGS_FILE + ".tmp", (fakeCodexArgs))
[IO.File]::Move($env:CODEX_ARGS_FILE + ".tmp", $env:CODEX_ARGS_FILE)
[IO.File]::WriteAllText($env:CODEX_STDIN_FILE, [Console]::In.ReadToEnd())
[Console]::Out.WriteLine('{"type":"thread.started","thread_id":"thread-stdin"}')
[Console]::Out.WriteLine('{"type":"turn.completed"}')
`
	writeFakeCodexScript(t, binDir, script, powershellScript)

	t.Setenv("CODEX_ARGS_FILE", argsFile)
	t.Setenv("CODEX_STDIN_FILE", stdinFile)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "thread-stdin", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	prompt := "line1\nline2"
	if err := cs.Send(prompt, nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	args := waitForArgsFile(t, argsFile)
	if !containsSequence(args, []string{"--json", "-"}) {
		t.Fatalf("args missing stdin marker: %v", args)
	}

	// cat > file creates the path before stdin is fully read; polling until
	// content matches avoids racing an empty read (flaky under -cover / CI).
	waitForFileEquals(t, stdinFile, prompt)
}

func TestSend_HandlesLargeJSONLines(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	largeText := strings.Repeat("x", 11*1024*1024)
	encodedText, err := json.Marshal(largeText)
	if err != nil {
		t.Fatalf("marshal large text: %v", err)
	}

	payload := strings.Join([]string{
		`{"type":"thread.started","thread_id":"thread-large"}`,
		`{"type":"item.completed","item":{"type":"agent_message","content":[{"type":"output_text","text":` + string(encodedText) + `}]}}`,
		`{"type":"turn.completed"}`,
	}, "\n") + "\n"

	payloadFile := filepath.Join(workDir, "payload.jsonl")
	if err := os.WriteFile(payloadFile, []byte(payload), 0o644); err != nil {
		t.Fatalf("write payload: %v", err)
	}

	script := "#!/bin/sh\ncat \"$CODEX_PAYLOAD_FILE\"\n"
	powershellScript := `[Console]::Out.Write([IO.File]::ReadAllText($env:CODEX_PAYLOAD_FILE))
`
	writeFakeCodexScript(t, binDir, script, powershellScript)

	t.Setenv("CODEX_PAYLOAD_FILE", payloadFile)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	if err := cs.Send("hello", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	var gotTextLen int
	var gotResult bool
	timeout := time.After(5 * time.Second)

	for !gotResult {
		select {
		case evt := <-cs.Events():
			if evt.Type == agentruntime.EventError {
				t.Fatalf("unexpected error event: %v", evt.Error)
			}
			if evt.Type == agentruntime.EventText {
				gotTextLen = len(evt.Content)
			}
			if evt.Type == agentruntime.EventResult && evt.Done {
				gotResult = true
			}
		case <-timeout:
			t.Fatal("timed out waiting for large JSON line events")
		}
	}

	if gotTextLen != len(largeText) {
		t.Fatalf("text len = %d, want %d", gotTextLen, len(largeText))
	}
	if got := cs.CurrentSessionID(); got != "thread-large" {
		t.Fatalf("CurrentSessionID() = %q, want thread-large", got)
	}
}

func TestCompletedOnlyToolEmitsPairedStableCallID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cs := &codexSession{ctx: ctx, events: make(chan agentruntime.Event, 2)}
	cs.handleItemCompleted(map[string]any{"item": map[string]any{
		"id": "tool-call-42", "type": "web_search", "status": "completed",
		"action": map[string]any{"queries": []any{"turn context"}},
		"result": map[string]any{"ok": true},
	}})
	use := <-cs.events
	result := <-cs.events
	if use.Type != agentruntime.EventToolUse || result.Type != agentruntime.EventToolResult || use.ToolCallID != "tool-call-42" || result.ToolCallID != use.ToolCallID || result.ToolName != use.ToolName {
		t.Fatalf("completed-only tool events are not paired: use=%#v result=%#v", use, result)
	}
}

func TestWaitForArgsFile_WaitsForNonEmptyContent(t *testing.T) {
	workDir := t.TempDir()
	argsFile := filepath.Join(workDir, "args.txt")

	if err := os.WriteFile(argsFile, []byte(""), 0o644); err != nil {
		t.Fatalf("write empty args file: %v", err)
	}

	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = os.WriteFile(argsFile, []byte("exec\n--json\n"), 0o644)
	}()

	args := waitForArgsFile(t, argsFile)
	if !containsSequence(args, []string{"exec", "--json"}) {
		t.Fatalf("expected non-empty args sequence, got: %v", args)
	}
}

func TestWriteFakeCodexScript_PreservesArgsWithSpaces(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	argsFile := filepath.Join(workDir, "args.txt")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CODEX_ARGS_FILE.tmp\"\nmv \"$CODEX_ARGS_FILE.tmp\" \"$CODEX_ARGS_FILE\"\n"
	powershellScript := `[IO.File]::WriteAllLines($env:CODEX_ARGS_FILE + ".tmp", (fakeCodexArgs))
[IO.File]::Move($env:CODEX_ARGS_FILE + ".tmp", $env:CODEX_ARGS_FILE)
`
	writeFakeCodexScript(t, binDir, script, powershellScript)
	t.Setenv("CODEX_ARGS_FILE", argsFile)

	cmd := exec.Command(filepath.Join(binDir, "codex"), "exec", "--cd", filepath.Join(workDir, "dir with spaces"), "-")
	if err := cmd.Run(); err != nil {
		t.Fatalf("fake codex run: %v", err)
	}

	args := waitForArgsFile(t, argsFile)
	wantPath := filepath.Join(workDir, "dir with spaces")
	if !containsSequence(args, []string{"exec", "--cd", wantPath, "-"}) {
		t.Fatalf("args = %v, want path with spaces preserved as %q", args, wantPath)
	}
}

const fakeCodexPowerShellPrelude = `
function fakeCodexArgs {
  if ([string]::IsNullOrWhiteSpace($env:CODEX_FAKE_ARGS_FILE) -or -not (Test-Path -LiteralPath $env:CODEX_FAKE_ARGS_FILE)) {
    return @()
  }
  return @(Get-Content -LiteralPath $env:CODEX_FAKE_ARGS_FILE)
}
`

func writeFakeCodexScript(t *testing.T, dir, shellScript, powershellScript string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		psPath := filepath.Join(dir, "codex.ps1")
		if err := os.WriteFile(psPath, []byte(fakeCodexPowerShellPrelude+powershellScript), 0o644); err != nil {
			t.Fatalf("write fake codex powershell script: %v", err)
		}
		cmdPath := filepath.Join(dir, "codex.cmd")
		cmdScript := "@echo off\r\n" +
			"setlocal\r\n" +
			"set \"CODEX_FAKE_SCRIPT=%~dp0codex.ps1\"\r\n" +
			"set \"CODEX_FAKE_ARGS_FILE=%TEMP%\\codex-fake-args-%RANDOM%-%RANDOM%.txt\"\r\n" +
			"type nul > \"%CODEX_FAKE_ARGS_FILE%\"\r\n" +
			":args\r\n" +
			"if \"%~1\"==\"\" goto run\r\n" +
			">> \"%CODEX_FAKE_ARGS_FILE%\" echo(%~1\r\n" +
			"shift\r\n" +
			"goto args\r\n" +
			":run\r\n" +
			"powershell -NoProfile -ExecutionPolicy Bypass -File \"%CODEX_FAKE_SCRIPT%\"\r\n" +
			"set \"CODEX_FAKE_EXIT=%ERRORLEVEL%\"\r\n" +
			"del \"%CODEX_FAKE_ARGS_FILE%\" >nul 2>nul\r\n" +
			"exit /b %CODEX_FAKE_EXIT%\r\n"
		if err := os.WriteFile(cmdPath, []byte(cmdScript), 0o755); err != nil {
			t.Fatalf("write fake codex cmd shim: %v", err)
		}
		return
	}
	scriptPath := filepath.Join(dir, "codex")
	if err := os.WriteFile(scriptPath, []byte(shellScript), 0o755); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}
}

// Fake CLI writers publish args by rename so this reader never observes a
// non-empty prefix while the shell is still writing the remaining arguments.
func waitForArgsFile(t *testing.T, path string) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			text := strings.TrimSpace(string(data))
			if text != "" {
				lines := strings.Split(text, "\n")
				args := make([]string, 0, len(lines))
				for _, line := range lines {
					line = strings.TrimSpace(line)
					if line != "" {
						args = append(args, line)
					}
				}
				if len(args) > 0 {
					return args
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for non-empty args file: %s", path)
	return nil
}

func waitForFileEquals(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && string(data) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, _ := os.ReadFile(path)
	t.Fatalf("stdin file %s: got %q, want %q", path, string(data), want)
}

func containsSequence(args, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for i := 0; i+len(want) <= len(args); i++ {
		match := true
		for j := range want {
			if args[i+j] != want[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func valueAfter(args []string, key string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key {
			return args[i+1]
		}
	}
	return ""
}

func indexOf(args []string, target string) int {
	for i, arg := range args {
		if arg == target {
			return i
		}
	}
	return -1
}

func TestCodexSession_ContinueSessionTreatedAsFresh(t *testing.T) {
	s, err := newCodexSession(context.Background(), "codex", nil, "/tmp", "", "", "full-auto", agentruntime.ContinueSession, "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer s.Close()

	if got := s.CurrentSessionID(); got != "" {
		t.Errorf("ContinueSession should be treated as fresh: threadID = %q, want empty", got)
	}
}

func TestClose_ForceKillsProcessGroupAfterGracefulTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-group semantics differ on windows")
	}

	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	script := "#!/bin/sh\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-close\"}'\n" +
		"(sleep 0.12; printf '%s\\n' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"late child output\"}}'; sleep 30) &\n" +
		"wait\n"
	scriptPath := filepath.Join(binDir, "codex")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	oldCloseTimeout := codexSessionCloseTimeout
	oldForceKillWait := codexSessionForceKillWait
	codexSessionCloseTimeout = 50 * time.Millisecond
	codexSessionForceKillWait = 500 * time.Millisecond
	t.Cleanup(func() {
		codexSessionCloseTimeout = oldCloseTimeout
		codexSessionForceKillWait = oldForceKillWait
	})

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}

	if err := cs.Send("hello", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	waitForThreadID(t, cs, "thread-close")

	closeStarted := time.Now()
	if err := cs.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(closeStarted); elapsed > time.Second {
		t.Fatalf("Close took too long after force kill: %v", elapsed)
	}

	select {
	case evt, ok := <-cs.Events():
		if ok {
			t.Fatalf("unexpected event after Close: %#v", evt)
		}
	case <-time.After(700 * time.Millisecond):
		t.Fatal("timed out waiting for events channel to close")
	}
}

func TestSendWaitsForCompletedProcessExitBeforeResume(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-group semantics differ on windows")
	}

	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	startsFile := filepath.Join(workDir, "starts.txt")
	releaseFile := filepath.Join(workDir, "release.signal")
	// Prompt is passed on stdin (--json -), not as a trailing argv argument.
	script := "#!/bin/sh\n" +
		"prompt=$(cat)\n" +
		"printf '%s\\n' \"$prompt\" >> \"$CODEX_STARTS_FILE\"\n" +
		"if [ \"$prompt\" = \"first\" ]; then\n" +
		"  printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-overlap\"}'\n" +
		"  printf '%s\\n' '{\"type\":\"turn.completed\"}'\n" +
		"  while [ ! -f \"$CODEX_RELEASE_FILE\" ]; do sleep 0.01; done\n" +
		"  exit 0\n" +
		"fi\n" +
		"sleep 30\n"
	scriptPath := filepath.Join(binDir, "codex")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}

	t.Setenv("CODEX_STARTS_FILE", startsFile)
	t.Setenv("CODEX_RELEASE_FILE", releaseFile)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	oldCloseTimeout := codexSessionCloseTimeout
	oldForceKillWait := codexSessionForceKillWait
	oldTurnExitTimeout := codexTurnExitTimeout
	codexSessionCloseTimeout = 50 * time.Millisecond
	codexSessionForceKillWait = 500 * time.Millisecond
	codexTurnExitTimeout = time.Second
	t.Cleanup(func() {
		codexSessionCloseTimeout = oldCloseTimeout
		codexSessionForceKillWait = oldForceKillWait
		codexTurnExitTimeout = oldTurnExitTimeout
	})

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}

	if err := cs.Send("first", nil, nil); err != nil {
		t.Fatalf("Send(first): %v", err)
	}
	waitForThreadID(t, cs, "thread-overlap")
	waitForDoneResult(t, cs.Events())

	secondDone := make(chan error, 1)
	go func() {
		secondDone <- cs.Send("second", nil, nil)
	}()
	time.Sleep(50 * time.Millisecond)
	if got := countFileLines(startsFile); got != 1 {
		t.Fatalf("second process started before first exited: starts=%d", got)
	}
	// Release the first process only after proving the second Send is gated.
	if err := os.WriteFile(releaseFile, []byte("release\n"), 0o600); err != nil {
		t.Fatalf("release first process: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("Send(second): %v", err)
	}
	waitForFileLines(t, startsFile, 2)

	closeStarted := time.Now()
	if err := cs.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(closeStarted); elapsed > time.Second {
		t.Fatalf("Close took too long after force killing tracked processes: %v", elapsed)
	}

	select {
	case evt, ok := <-cs.Events():
		if ok {
			t.Fatalf("unexpected event after Close: %#v", evt)
		}
	case <-time.After(700 * time.Millisecond):
		t.Fatal("timed out waiting for events channel to close")
	}
}

func TestInterruptKillsExecWaitsForDoneAndAllowsNextSend(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell process semantics differ on windows")
	}
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	starts := filepath.Join(workDir, "starts")
	script := "#!/bin/sh\n" +
		"prompt=$(cat)\n" +
		"printf '%s\\n' \"$prompt\" >> \"$CODEX_INTERRUPT_STARTS\"\n" +
		"if [ \"$prompt\" = first ]; then printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"interrupt-thread\"}'; while :; do sleep 1; done; fi\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"interrupt-thread\"}'\n" +
		"printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_INTERRUPT_STARTS", starts)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close() // Also reap the fake process when a startup assertion fails.
	if err := cs.Send("first", nil, nil); err != nil {
		t.Fatal(err)
	}
	waitForThreadID(t, cs, "interrupt-thread")
	results := make(chan error, 2)
	go func() { results <- cs.Interrupt() }()
	go func() { results <- cs.Interrupt() }()
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatalf("Interrupt() = %v", err)
		}
	}
	if err := cs.Send("second", nil, nil); err != nil {
		t.Fatalf("Send after Interrupt: %v", err)
	}
	waitForDoneResult(t, cs.Events())
	if got := countFileLines(starts); got != 2 {
		t.Fatalf("starts = %d, want 2", got)
	}
	if err := cs.Close(); err != nil {
		t.Fatal(err)
	}
}

func waitForThreadID(t *testing.T, cs *codexSession, want string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case <-time.After(10 * time.Millisecond):
			if cs.CurrentSessionID() == want {
				return
			}
		case <-timeout:
			t.Fatalf("timed out waiting for thread id %q", want)
		}
	}
}

func waitForDoneResult(t *testing.T, events <-chan agentruntime.Event) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case evt, ok := <-events:
			if !ok {
				t.Fatal("events channel closed before done result")
			}
			if evt.Type == agentruntime.EventError {
				t.Fatalf("unexpected error event: %v", evt.Error)
			}
			if evt.Type == agentruntime.EventResult && evt.Done {
				return
			}
		case <-timeout:
			t.Fatal("timed out waiting for done result")
		}
	}
}

func waitForFileLines(t *testing.T, path string, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			count := 0
			for _, line := range lines {
				if strings.TrimSpace(line) != "" {
					count++
				}
			}
			if count >= want {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d lines in %s", want, path)
}

func countFileLines(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}
