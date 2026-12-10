package bridge

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"cc-stand/dingconfig"
)

func TestProxyContextFileFollowsTurnLifecycleAndActualListener(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "done" }}}}
	e, sub := newRoundTestEngine(t, agent)
	path := proxyContextFilePath(ProxyWorkDir(e.cfg.Runtime.DataDir, sub.ID))
	e.controlAddr.Store("127.0.0.1:18499")
	var previous string
	e.proxyTurnCapabilityForTest = func(_ string, capability string) {
		value := readProxyContextFileTest(t, path)
		if value.Capability != capability || capability == "" || capability == previous || value.ServerAddr != "127.0.0.1:18499" {
			t.Error("active file does not match the current turn and listener")
		}
		previous = capability
	}
	for _, id := range []string{"context-first", "context-next"} {
		seedTurnOutputItem(t, e, id)
		if _, err := e.runAgentTurn(context.Background(), sub, id, "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test", id), nil); err != nil {
			t.Fatal(err)
		}
		if value := readProxyContextFileTest(t, path); value.Capability != "" {
			t.Fatal("ended turn retained capability")
		}
	}
	if err := e.writeProxyContextFile(path, sub.ID, "old-process-capability"); err != nil {
		t.Fatal(err)
	}
	_ = NewEngine(e.cfg, e.store)
	if value := readProxyContextFileTest(t, path); value.Capability != "" {
		t.Fatal("engine restart retained previous authority")
	}
}

func TestProxyContextFileWriteFailureReleasesLifecycleLock(t *testing.T) {
	e, sub := newRoundTestEngine(t, &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "done" }}}})
	rt, _, err := e.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	validPath := rt.contextFile
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rt.contextFile = filepath.Join(blocker, "context.json")
	if _, err := e.runAgentTurn(context.Background(), sub, "bad-context", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test", "synthetic"), nil); err == nil {
		t.Fatal("write failure accepted")
	}
	rt.contextFile = validPath
	seedTurnOutputItem(t, e, "good-context")
	done := make(chan error, 1)
	go func() {
		_, err := e.runAgentTurn(context.Background(), sub, "good-context", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test", "synthetic"), nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("context write failure leaked lifecycle lock")
	}
}

func readProxyContextFileTest(t *testing.T, path string) ProxyContextFile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value ProxyContextFile
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestProxyContextFileAtomicSnapshotsAndRevocation(t *testing.T) {
	e := &Engine{configPath: "/test/config.yaml"}
	e.controlAddr.Store("127.0.0.1:18420")
	path := proxyContextFilePath(filepath.Join(t.TempDir(), "subscription"))
	if err := e.writeProxyContextFile(path, "sub-1", "first"); err != nil {
		t.Fatal(err)
	}
	old := readProxyContextFileTest(t, path)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			value := readProxyContextFileTest(t, path)
			if value.Capability != "first" && value.Capability != "next" {
				t.Errorf("partial snapshot: %#v", value)
			}
		}
	}()
	for i := 0; i < 20; i++ {
		if err := e.writeProxyContextFile(path, "sub-1", "next"); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if old.Capability != "first" {
		t.Fatal("old in-memory snapshot was changed")
	}
	if err := e.writeProxyContextFile(path, "sub-1", ""); err != nil {
		t.Fatal(err)
	}
	value := readProxyContextFileTest(t, path)
	if value.Capability != "" || value.SubscriptionID != "sub-1" || value.ServerAddr != "127.0.0.1:18420" {
		t.Fatalf("revoked snapshot = %#v", value)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("context permissions = %v", info.Mode())
	}
}

func TestProxyContextFileRemovedOnDisableOrDelete(t *testing.T) {
	root := t.TempDir()
	e := &Engine{configPath: "/test/config.yaml"}
	old := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: root}, Subscriptions: []dingconfig.SubscriptionConfig{{ID: "removed"}, {ID: "disabled"}, {ID: "kept"}}}
	disabled := false
	next := &dingconfig.Config{Subscriptions: []dingconfig.SubscriptionConfig{{ID: "disabled", Enabled: &disabled}, {ID: "kept"}}}
	for _, sub := range old.Subscriptions {
		if err := e.writeProxyContextFile(proxyContextFilePath(ProxyWorkDir(root, sub.ID)), sub.ID, "cap"); err != nil {
			t.Fatal(err)
		}
	}
	revokeRemovedProxyContextFiles(old, next)
	for _, id := range []string{"removed", "disabled"} {
		if _, err := os.Stat(proxyContextFilePath(ProxyWorkDir(root, id))); !os.IsNotExist(err) {
			t.Fatalf("%s context remains: %v", id, err)
		}
	}
	if value := readProxyContextFileTest(t, proxyContextFilePath(ProxyWorkDir(root, "kept"))); value.Capability != "cap" {
		t.Fatal("unrelated active context changed")
	}
}

func TestProxyContextCommandSeparatesBinaryAndQuotedPrefix(t *testing.T) {
	contextPath := `C:\workspace with spaces\tool-context.json`
	command := replyStdinExample("windows", `C:\Program Files\cc-stand.exe`, "", "", "hello", "--context-file", contextPath)
	if !strings.Contains(command, `-FilePath 'C:\Program Files\cc-stand.exe'`) || !strings.Contains(command, `'--context-file', '"C:\workspace with spaces\tool-context.json"'`) {
		t.Fatalf("PowerShell invocation lost argument boundaries: %s", command)
	}
	command = actStdinExample("linux", "/tmp/bin with spaces/cc-stand", "", "{}", "--context-file", "/tmp/sub's context.json")
	if !strings.Contains(command, `'/tmp/bin with spaces/cc-stand' --context-file '/tmp/sub'"'"'s context.json' act`) {
		t.Fatalf("shell invocation lost quoting: %s", command)
	}
	command = missionStdinExample("windows", `C:\Program Files\cc-stand.exe`, "start", "{}", "--context-file", contextPath)
	if !strings.Contains(command, `-FilePath 'C:\Program Files\cc-stand.exe'`) || !strings.Contains(command, `'--context-file', '"C:\workspace with spaces\tool-context.json"', 'mission', 'start', '-stdin'`) {
		t.Fatalf("Mission invocation lost argument boundaries: %s", command)
	}
}

func TestProxyContextBindingUsesResolvedAgentType(t *testing.T) {
	for _, tc := range []struct {
		name, agentType, override string
		wantFile                  bool
	}{
		{name: "claudecode", agentType: "claudecode"},
		{name: "codex", agentType: "codex"},
		{name: "antigravity", agentType: "antigravity"},
		{name: "deepseek", agentType: "deepseek"},
		{name: "hermes", agentType: "hermes"},
		{name: "opencode", agentType: "opencode"},
		{name: "qoder", agentType: "qoder"},
		{name: "named_gateway", agentType: "openclaw", wantFile: true},
		{name: "subscription_selects_gateway", agentType: "codex", override: "openclaw", wantFile: true},
		{name: "subscription_selects_local", agentType: "openclaw", override: "codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, sub := newRoundTestEngine(t, &stubAgent{})
			e.cfg.Agents["custom-proxy"] = dingconfig.AgentConfig{Type: tc.agentType}
			sub.ProxyAgent = "custom-proxy"
			sub.Proxy.Type = tc.override
			spec, err := e.agentRuntimeSpec(sub, "proxy")
			if err != nil {
				t.Fatal(err)
			}
			preview, err := (&Server{engine: e}).compilePromptPreview(e.cfg, sub, sub.ID)
			if err != nil {
				t.Fatal(err)
			}
			for source, prompt := range map[string]string{"runtime": spec.options["system_prompt"].(string), "preview": preview.Reply.SystemPrompt} {
				if got := strings.Contains(prompt, "--context-file"); got != tc.wantFile {
					t.Errorf("%s context-file = %t, want %t", source, got, tc.wantFile)
				}
				if tc.wantFile && !strings.Contains(prompt, proxyContextFilePath(ProxyWorkDir(e.cfg.Runtime.DataDir, sub.ID))) {
					t.Errorf("%s lost the subscription context path", source)
				}
			}
		})
	}
}

func TestProxyContextMissionPromptExampleExecutesWithSubscriptionFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("executes the Unix shell example; PowerShell arguments are checked separately")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "cc stand")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\ncat\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_BIN", binary)
	subDir := filepath.Join(dir, "subscription's context")
	prompt := buildSystemMessage(dingconfig.SubscriptionConfig{ID: "sub-test"}, subDir, "", proxySystemMessageContext{AgentType: "openclaw"})
	var command string
	for _, block := range strings.Split(prompt, "```") {
		if strings.HasPrefix(block, "bash\n") && strings.Contains(block, " mission start -stdin\n") {
			if command != "" {
				t.Fatal("multiple Mission start examples")
			}
			command = strings.TrimPrefix(block, "bash\n")
		}
	}
	if command == "" {
		t.Fatal("Mission start shell example is missing")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sh", "-c", command).CombinedOutput()
	if err != nil {
		t.Fatalf("Mission shell example failed: %v\n%s", err, out)
	}
	lines := strings.Split(string(out), "\n")
	wantArgs := []string{"--context-file", proxyContextFilePath(subDir), "mission", "start", "-stdin"}
	if len(lines) < len(wantArgs) || strings.Join(lines[:len(wantArgs)], "\n") != strings.Join(wantArgs, "\n") {
		t.Fatalf("Mission command lost its subscription arguments: %q", out)
	}
	var record map[string]string
	if err := json.Unmarshal([]byte(strings.Join(lines[len(wantArgs):], "\n")), &record); err != nil {
		t.Fatalf("Mission record JSON is invalid: %v", err)
	}
	if record["goal"] != "核对发布条件" || record["context"] != "已获授权的背景与预期结果" || len(record) != 2 {
		t.Fatalf("Mission example does not use the shared record contract: %#v", record)
	}
}

// The peer-handoff preset writes a bare `cc-stand handoff-id`, while every other
// Proxy example is compiled with the subscription binding. An agent that binds
// only through the context file cannot run the bare command at all, so the
// compiled prompt carries the same prefix — and the emitted line has to survive
// a real shell, placeholders included.
func TestProxyContextHandoffIDExampleExecutesWithSubscriptionFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("executes the Unix shell example; PowerShell arguments are checked separately")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "cc stand")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_BIN", binary)
	subDir := filepath.Join(dir, "subscription's context")
	prompt := buildSystemMessage(handoffRoleSubscription(t), subDir, "", proxySystemMessageContext{AgentType: "openclaw"})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sh", "-c", handoffIDExampleBlock(t, prompt)).CombinedOutput()
	if err != nil {
		t.Fatalf("handoff-id shell example failed: %v\n%s", err, out)
	}
	want := []string{"--context-file", proxyContextFilePath(subDir), "handoff-id", "--title", "<标题>", "--description", "<内容>", "--json"}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("handoff-id example lost its subscription binding: %q", out)
	}
}

// An agent with full environment binding inherits the turn identity, and there
// the preset's bare command is already correct: no compiled example, no
// subscription context path. A profile that does not ask for the handoff command
// gets no example either, so unrelated roles do not carry a dead CLI block.
func TestHandoffIDExampleFollowsAgentContextBinding(t *testing.T) {
	for _, tc := range []struct {
		agentType   string
		wantExample bool
	}{
		{agentType: "claudecode"},
		{agentType: "codex"},
		{agentType: "hermes"},
		{agentType: "opencode"},
		{agentType: "qoder"},
		{agentType: "openclaw", wantExample: true},
	} {
		t.Run(tc.agentType, func(t *testing.T) {
			workDir := t.TempDir()
			prompt := buildSystemMessage(handoffRoleSubscription(t), workDir, "", proxySystemMessageContext{AgentType: tc.agentType})
			if !strings.Contains(prompt, "cc-stand handoff-id") {
				t.Fatal("handoff role text is missing")
			}
			if got := strings.Contains(prompt, "handoff-id --title '<标题>'"); got != tc.wantExample {
				t.Errorf("compiled handoff-id example = %t, want %t", got, tc.wantExample)
			}
			if got := strings.Contains(prompt, proxyContextFilePath(workDir)); got != tc.wantExample {
				t.Errorf("subscription context path in prompt = %t, want %t", got, tc.wantExample)
			}
		})
	}

	t.Run("profile_without_handoff", func(t *testing.T) {
		cfg := dingconfig.DefaultConfig()
		cfg.PromptProfile.Role = dingconfig.PromptRoleEngineering
		sub := effectivePromptSubscription(cfg, dingconfig.SubscriptionConfig{ID: "sub-test"})
		prompt := buildSystemMessage(sub, t.TempDir(), "", proxySystemMessageContext{AgentType: "openclaw"})
		if !strings.Contains(prompt, "--context-file") {
			t.Fatal("context-file agent lost its binding examples")
		}
		if strings.Contains(prompt, "handoff-id") {
			t.Fatal("engineering profile advertises the handoff command")
		}
	})
}

func TestHandoffIDExampleQuotesPlaceholdersForPowerShell(t *testing.T) {
	got := handoffIDExample("windows", `& 'C:\Program Files\cc-stand.exe' '--context-file' 'C:\ctx.json'`)
	if !strings.Contains(got, `& 'C:\Program Files\cc-stand.exe' '--context-file' 'C:\ctx.json'`) {
		t.Fatalf("PowerShell invocation lost argument boundaries: %s", got)
	}
	if !strings.Contains(got, "--title '<标题>' --description '<内容>' --json") {
		t.Fatalf("PowerShell placeholders are not quoted: %s", got)
	}
}

func handoffRoleSubscription(t *testing.T) dingconfig.SubscriptionConfig {
	t.Helper()
	cfg := dingconfig.DefaultConfig()
	cfg.PromptProfile.Role = dingconfig.PromptRoleHandoff
	return effectivePromptSubscription(cfg, dingconfig.SubscriptionConfig{ID: "sub-test"})
}

func handoffIDExampleBlock(t *testing.T, prompt string) string {
	t.Helper()
	var command string
	for _, block := range strings.Split(prompt, "```") {
		if strings.HasPrefix(block, "bash\n") && strings.Contains(block, " handoff-id --title ") {
			if command != "" {
				t.Fatal("multiple handoff-id examples")
			}
			command = strings.TrimSpace(strings.TrimPrefix(block, "bash\n"))
		}
	}
	if command == "" {
		t.Fatal("handoff-id shell example is missing")
	}
	return command
}
