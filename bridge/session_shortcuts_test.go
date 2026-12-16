package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestShortcutCommand(t *testing.T) {
	cwd := t.TempDir()
	for _, tc := range []struct{ agent, id, want string }{
		{"codex", "s", "'codex' 'resume' 's'"}, {"claudecode", "s", "'claude' '--resume' 's'"},
		{"qoder", "s", "'qodercli' '-r' 's'"}, {"opencode", "s", "'opencode' '--session' 's'"},
		{"hermes", "s", "'hermes' '--tui' '--resume' 's'"}, {"openclaw", "agent:main:s", "'openclaw' 'tui' '--session' 'agent:main:s'"},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			row := sessionShortcut{AgentType: tc.agent, SessionID: tc.id, WorkDir: cwd, Status: "idle", config: dingconfig.AgentConfig{Type: tc.agent}}
			got, err := shortcutCommand(row)
			if err != nil || got != "cd "+quoteTerminalArg(cwd)+" && "+tc.want {
				t.Fatalf("command=%q err=%v", got, err)
			}
		})
	}
	base := sessionShortcut{AgentType: "codex", SessionID: "s", WorkDir: cwd, Status: "idle", config: dingconfig.AgentConfig{Type: "codex"}}
	for _, tc := range []struct {
		name   string
		change func(*sessionShortcut)
	}{
		{"unknown-agent", func(r *sessionShortcut) { r.AgentType = "other"; r.config.Type = "other" }},
		{"running", func(r *sessionShortcut) { r.Status = "running" }}, {"unknown-status", func(r *sessionShortcut) { r.Status = "unknown" }},
		{"missing-cwd", func(r *sessionShortcut) { r.WorkDir = "" }}, {"relative-cwd", func(r *sessionShortcut) { r.WorkDir = "repo" }},
		{"missing-id", func(r *sessionShortcut) { r.SessionID = "" }}, {"flag-id", func(r *sessionShortcut) { r.SessionID = "--last" }},
		{"newline", func(r *sessionShortcut) { r.SessionID = "x\ny" }}, {"changed-agent", func(r *sessionShortcut) { r.config.Type = "hermes" }},
		{"environment", func(r *sessionShortcut) {
			r.config.Options = map[string]any{"env": map[string]string{"EXAMPLE": "value"}}
		}},
		{"short-gateway-key", func(r *sessionShortcut) { r.AgentType = "openclaw"; r.config.Type = "openclaw" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := base
			tc.change(&row)
			if cmd, err := shortcutCommand(row); err == nil {
				t.Fatalf("allowed %s", cmd)
			}
		})
	}
}

func TestTerminalArgRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell argument test")
	}
	value := "space ' ; $(echo injected) `echo injected`"
	out, err := exec.Command("sh", "-c", "printf '%s' "+quoteTerminalArg(value)).Output()
	if err != nil || string(out) != value {
		t.Fatalf("output=%q err=%v", out, err)
	}
}

func TestPiShortcutUsesBackendResumeWithFrozenStorage(t *testing.T) {
	root := t.TempDir()
	row := sessionShortcut{AgentType: "pi", SessionID: "existing-session", WorkDir: root, Status: "idle",
		dataDir: filepath.Join(root, "server-data"), launcher: "/installed cc-stand/bin",
		config: dingconfig.AgentConfig{Type: "pi", Model: "synthetic-model", Options: map[string]any{
			"session_root": filepath.Join(root, "private sessions"), "cli_path": "/opt/pi/bin/pi", "thinking": "low", "cli_args": []string{"--synthetic-flag"}}}}
	cmd, err := shortcutCommand(row)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{quoteTerminalArg(row.launcher), "'pi' 'resume' '--session' 'existing-session'",
		"'--cwd' " + quoteTerminalArg(root), "'--session-root' " + quoteTerminalArg(row.config.Options["session_root"].(string)),
		"'--cli-path' '/opt/pi/bin/pi'", "'--model' 'synthetic-model'", "'--thinking' 'low'", "'--cli-args' '[\"--synthetic-flag\"]'"} {
		if !strings.Contains(cmd, part) {
			t.Fatalf("missing %q in %q", part, cmd)
		}
	}
	row.config.Options = nil
	cmd, err = shortcutCommand(row)
	if err != nil || !strings.Contains(cmd, quoteTerminalArg(filepath.Join(row.dataDir, "pi", "sessions"))) {
		t.Fatalf("default did not reuse runtime storage: %q %v", cmd, err)
	}
	row.dataDir = ""
	if _, err := shortcutCommand(row); err == nil {
		t.Fatal("guessed a session root without runtime metadata")
	}
}

func TestQwenWorkShortcutUsesResolvedIdentityAndNativeBinary(t *testing.T) {
	root := t.TempDir()
	row := sessionShortcut{AgentType: "qwenwork", SessionID: "existing-session", WorkDir: root, Status: "idle",
		dataDir: filepath.Join(root, "server-data"), launcher: "/installed cc-stand/bin", nativeBin: "/resolved/native CLI",
		config: dingconfig.AgentConfig{Type: "qwenwork", Model: "synthetic-model", PermissionMode: "bypassPermissions", Options: map[string]any{
			"auth_dir": filepath.Join(root, "shared group's identity"), "config_dir": filepath.Join(root, "native config"), "qoderclicn_bin": "/ignored/configured/bin"}}}
	cmd, err := shortcutCommand(row)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{quoteTerminalArg(row.launcher), "'qwenwork' 'resume' '--session' 'existing-session'",
		"'--cwd' " + quoteTerminalArg(root), "'--auth-dir' " + quoteTerminalArg(row.config.Options["auth_dir"].(string)),
		"'--config-dir' " + quoteTerminalArg(row.config.Options["config_dir"].(string)), "'--qoderclicn-bin' " + quoteTerminalArg(row.nativeBin),
		"'--model' 'synthetic-model'", "'--permission-mode' 'bypassPermissions'"} {
		if !strings.Contains(cmd, part) {
			t.Fatalf("missing %q in %q", part, cmd)
		}
	}
	row.config.Options = nil
	cmd, err = shortcutCommand(row)
	if err != nil || !strings.Contains(cmd, quoteTerminalArg(filepath.Join(row.dataDir, "qwenwork", "cli"))) {
		t.Fatalf("default did not reuse runtime identity: %q %v", cmd, err)
	}
	row.dataDir = ""
	if _, err := shortcutCommand(row); err == nil {
		t.Fatal("guessed an authentication directory without runtime metadata")
	}
}

func TestQwenWorkSessionTerminalAPIIsReadOnlyAndFailsClosed(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cwd := t.TempDir()
	nativeBin := filepath.Join(t.TempDir(), "qoderclicn.exe")
	if err := os.WriteFile(nativeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{ID: "qwen", Name: "Synthetic QwenWork", Proxy: dingconfig.AgentConfig{Type: "qwenwork", WorkDir: cwd,
		Options: map[string]any{"qoderclicn_bin": nativeBin, "synthetic_secret": "must-not-serialize"}}}}
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := sessionKey("qwen", "proxy")
	if err := store.SetSessionWithHashAndAgent(key, "existing-session", "", "qwenwork"); err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	defer server.Close()
	calls := 0
	server.openSessionTerminal = func(_ context.Context, cmd string) error {
		calls++
		if !strings.Contains(cmd, "'qwenwork' 'resume'") || !strings.Contains(cmd, quoteTerminalArg(nativeBin)) {
			t.Fatalf("did not use the original configured CLI: %q", cmd)
		}
		return nil
	}
	rows := server.sessionShortcuts()
	if len(rows) != 1 || rows[0].ResumeCommand == "" || rows[0].BlockedReason != "" {
		t.Fatalf("resume unavailable: %+v", rows)
	}
	encoded, _ := json.Marshal(rows)
	if strings.Contains(string(encoded), "must-not-serialize") || strings.Contains(string(encoded), "QODERCN_JOB_TOKEN") {
		t.Fatal("serialized provider secrets")
	}
	if _, err := os.Stat(filepath.Join(cfg.Runtime.DataDir, "qwenwork")); !os.IsNotExist(err) {
		t.Fatal("generating a command read or created authentication state")
	}
	for _, tc := range []struct {
		id   string
		want int
	}{{"existing-session", 200}, {"stale-session", 409}} {
		req := httptest.NewRequest("POST", "http://localhost/api/session-shortcuts/open", strings.NewReader(fmt.Sprintf("{\"key\":%q,\"session_id\":%q}", key, tc.id)))
		req.RemoteAddr = "127.0.0.1:1234"
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
	// Remove the CLI without mutating the config shared with usage maintenance.
	if err := os.Remove(nativeBin); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://localhost/api/session-shortcuts/open", strings.NewReader(fmt.Sprintf("{\"key\":%q,\"session_id\":\"existing-session\"}", key)))
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != 409 || calls != 1 || store.Session(key) != "existing-session" {
		t.Fatalf("invalid provider launch was not rejected: status=%d launches=%d", rec.Code, calls)
	}
}

func TestLocalTerminalRequest(t *testing.T) {
	for _, tc := range []struct {
		name, remote, host, origin, site string
		want                             bool
	}{
		{"local", "127.0.0.1:1234", "localhost:8420", "http://localhost:8420", "same-origin", true},
		{"ipv6", "[::1]:1234", "[::1]:8420", "http://[::1]:8420", "same-origin", true},
		{"remote", "192.0.2.1:1234", "localhost:8420", "", "", false},
		{"cross-origin", "127.0.0.1:1234", "localhost:8420", "https://example.com", "", false},
		{"rebind", "127.0.0.1:1234", "example.com", "http://example.com", "", false},
		{"null-origin", "127.0.0.1:1234", "localhost:8420", "null", "", false},
		{"cross-site", "127.0.0.1:1234", "localhost:8420", "", "cross-site", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://"+tc.host+"/", nil)
			r.RemoteAddr = tc.remote
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Sec-Fetch-Site", tc.site)
			if got := localTerminalRequest(r); got != tc.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestSessionTerminalAPI(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cwd := t.TempDir()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{ID: "example", Name: "Example", Proxy: dingconfig.AgentConfig{Type: "codex", WorkDir: cwd}}}
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := sessionKey("example", "proxy")
	if err := store.SetSessionWithHashAndAgent(key, "native-id", "", "codex"); err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	defer server.Close()
	calls := 0
	server.openSessionTerminal = func(_ context.Context, cmd string) error {
		calls++
		if !strings.Contains(cmd, quoteTerminalArg(cwd)) || !strings.Contains(cmd, "'resume' 'native-id'") {
			t.Fatalf("wrong command %q", cmd)
		}
		return nil
	}
	for _, tc := range []struct {
		name, key, id string
		want          int
	}{
		{"valid", key, "native-id", 200}, {"stale", key, "old-id", 409}, {"unknown", "unknown", "native-id", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"key":%q,"session_id":%q}`, tc.key, tc.id)
			req := httptest.NewRequest("POST", "http://localhost/api/session-shortcuts/open", strings.NewReader(body))
			req.RemoteAddr = "127.0.0.1:1234"
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
	if calls != 1 {
		t.Fatalf("launches=%d", calls)
	}
	rows := server.sessionShortcuts()
	if len(rows) != 1 || rows[0].WorkDir != cwd || rows[0].Name != "Example" {
		t.Fatalf("rows=%+v", rows)
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "config") {
		t.Fatalf("configuration leaked")
	}
	// A disappeared project must never fall back to the state directory.
	if err := os.Remove(cwd); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://localhost/api/session-shortcuts/open", strings.NewReader(fmt.Sprintf(`{"key":%q,"session_id":"native-id"}`, key)))
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != 409 {
		t.Fatalf("missing cwd: %d %s", rec.Code, rec.Body.String())
	}
	if calls != 1 {
		t.Fatal("launched missing cwd")
	}
}

func TestManagedSessionShortcutUsesActualCWD(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cwd := t.TempDir()
	sub := dingconfig.SubscriptionConfig{ID: "example", Name: "Example", Execution: dingconfig.AgentConfig{Type: "codex", WorkDir: cwd}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	workspace := executionWorkspaceForSubscription(cfg.Runtime.DataDir, sub)
	stateDir := filepath.Join(workspace, "task-1")
	reg := &ExecutionRegistry{Version: 1, Workspace: workspace, Sessions: map[string]*ExecutionSessionRecord{
		"task-1": {ID: "task-1", Name: "Fix example", Workspace: workspace, WorkDir: stateDir, AgentWorkDir: cwd, AgentType: "codex", AgentSessionID: "native-id", Status: "idle", OriginSubscriptionID: "example"},
	}}
	if err := saveExecutionRegistry(reg); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSessionWithHashAndAgent(executionSessionKey(workspace), "native-id", "", "codex"); err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	rows := server.sessionShortcuts()
	if len(rows) != 1 || rows[0].WorkDir != cwd || rows[0].StateDir != stateDir || rows[0].Name != "Fix example" || rows[0].BlockedReason != "" {
		t.Fatalf("rows=%+v", rows)
	}
}

// Opt-in OS smoke: runs a synthetic printf only, never an agent or model.
func TestSessionTerminalSmoke(t *testing.T) {
	if os.Getenv("CC_STAND_TERMINAL_SMOKE") != "1" || runtime.GOOS != "darwin" {
		t.Skip("opt-in macOS Terminal smoke")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "result")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := launchSessionTerminal(ctx, "printf '%s' 'terminal-smoke' > "+quoteTerminalArg(marker)+"; exit"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(marker)
		if err == nil && string(data) == "terminal-smoke" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("terminal did not execute synthetic command")
}

func TestSessionShortcutListAndRequestFailures(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cwd := t.TempDir()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "a", Name: "Same", Proxy: dingconfig.AgentConfig{Type: "codex", WorkDir: cwd}},
		{ID: "b", Name: "Same", Proxy: dingconfig.AgentConfig{Type: "codex", WorkDir: cwd}},
		{ID: "trae", Name: "Trae", Proxy: dingconfig.AgentConfig{Type: "traecli", WorkDir: cwd}},
	}
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, sub := range cfg.Subscriptions {
		if err := store.SetSessionWithHashAndAgent(sessionKey(sub.ID, "proxy"), "native-"+sub.ID, "", sub.Proxy.Type); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetSessionWithHashAndAgent("orphan", "unknown-id", "", ""); err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	calls := 0
	server.openSessionTerminal = func(context.Context, string) error { calls++; return fmt.Errorf("synthetic opener failure") }
	request := func(method, path, body, remote string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		return w
	}
	for _, remote := range []string{"127.0.0.1:1234", "192.0.2.1:1234"} {
		w := request("GET", "/api/session-shortcuts", "", remote)
		if w.Code != 200 {
			t.Fatalf("GET %d: %s", w.Code, w.Body.String())
		}
		var rows []sessionShortcut
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 4 {
			t.Fatalf("rows=%+v", rows)
		}
		positions := map[string]int{}
		for i, row := range rows {
			positions[row.Key] = i
			if row.Key == "orphan" && (row.WorkDir != "" || row.BlockedReason == "") {
				t.Fatalf("guessed orphan metadata: %+v", row)
			}
			if row.AgentType == "traecli" && row.BlockedReason != "此 Agent 暂不支持 TUI 恢复" {
				t.Fatalf("unsupported reason: %+v", row)
			}
			if row.AgentType == "codex" && (remote != "127.0.0.1:1234" || runtime.GOOS != "darwin") && row.BlockedReason == "" {
				t.Fatal("remote/unsupported launch enabled")
			}
		}
		if positions[sessionKey("a", "proxy")] >= positions[sessionKey("b", "proxy")] {
			t.Fatal("tie ordering not deterministic")
		}
	}
	body := `{"key":"subscription:a:proxy","session_id":"native-a"}`
	for _, tc := range []struct {
		method, path, body, remote string
		status                     int
	}{
		{"POST", "/api/session-shortcuts", "", "127.0.0.1:1", 405},
		{"GET", "/api/session-shortcuts/open", "", "127.0.0.1:1", 405},
		{"POST", "/api/session-shortcuts/open", body, "192.0.2.1:1", 403},
		{"POST", "/api/session-shortcuts/open", "{", "127.0.0.1:1", 400},
		{"POST", "/api/session-shortcuts/open", `{"key":"subscription:a:proxy"}`, "127.0.0.1:1", 409},
		{"POST", "/api/session-shortcuts/open", `{"key":"subscription:trae:proxy","session_id":"native-trae"}`, "127.0.0.1:1", 409},
		{"POST", "/api/session-shortcuts/open", body, "127.0.0.1:1", 500},
	} {
		w := request(tc.method, tc.path, tc.body, tc.remote)
		if w.Code != tc.status {
			t.Fatalf("%s %s: %d want %d: %s", tc.method, tc.path, w.Code, tc.status, w.Body.String())
		}
	}
	if calls != 1 {
		t.Fatalf("invalid requests launched: %d", calls)
	}
	now := time.Now().UTC()
	for _, item := range []*InboxItem{
		{ID: "older", SubscriptionID: "a", Status: StatusDraft, UpdatedAt: now.Add(-time.Hour)},
		{ID: "active", SubscriptionID: "b", Status: StatusProcessing, UpdatedAt: now},
	} {
		if err := store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}
	rows := server.sessionShortcuts()
	if rows[0].Key != sessionKey("b", "proxy") || rows[0].Status != "running" || rows[0].BlockedReason == "" {
		t.Fatalf("running/recent row: %+v", rows[0])
	}
	w := request("POST", "/api/session-shortcuts/open", `{"key":"subscription:b:proxy","session_id":"native-b"}`, "127.0.0.1:1")
	if w.Code != 409 || calls != 1 {
		t.Fatalf("running launch: %d, calls=%d", w.Code, calls)
	}
}

func TestShortcutCustomBinaryAndRemoteConfig(t *testing.T) {
	row := sessionShortcut{AgentType: "hermes", SessionID: "native", WorkDir: t.TempDir(), Status: "failed", config: dingconfig.AgentConfig{Type: "hermes", Options: map[string]any{"hermes_bin": "/opt/custom agent/hermes"}}}
	command, err := shortcutCommand(row)
	if err != nil || !strings.Contains(command, "'/opt/custom agent/hermes' '--tui' '--resume' 'native'") {
		t.Fatalf("custom binary: %q %v", command, err)
	}
	row.config.Options = map[string]any{"app_server_url": "https://example.invalid"}
	if _, err := shortcutCommand(row); err == nil {
		t.Fatal("remote configuration allowed")
	}
}

func TestTerminalCommandFileLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable command file")
	}
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "result")
			command := "printf '%s' 'synthetic result' > " + quoteTerminalArg(marker)
			var scriptPath string
			err := launchTerminalCommandFile(context.Background(), command, func(ctx context.Context, path string) error {
				scriptPath = path
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0700 {
					t.Fatalf("mode=%v", info.Mode())
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(string(data), "#!/bin/sh\n/bin/rm -- \"$0\"\n") || !strings.Contains(string(data), command) {
					t.Fatalf("invalid script: %q", data)
				}
				if fail {
					return fmt.Errorf("synthetic launch failure")
				}
				out, err := exec.CommandContext(ctx, "sh", path).CombinedOutput()
				if err != nil {
					t.Fatalf("script: %s %v", out, err)
				}
				return nil
			})
			if (err != nil) != fail {
				t.Fatalf("error=%v", err)
			}
			if _, err := os.Stat(scriptPath); !os.IsNotExist(err) {
				t.Fatalf("script remains after execution/failure: %v", err)
			}
			if !fail {
				data, err := os.ReadFile(marker)
				if err != nil || string(data) != "synthetic result" {
					t.Fatalf("result=%q %v", data, err)
				}
			}
		})
	}
	t.Run("temp-directory-unavailable", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		called := false
		err := launchTerminalCommandFile(context.Background(), "true", func(context.Context, string) error { called = true; return nil })
		if err == nil || called {
			t.Fatalf("error=%v called=%v", err, called)
		}
	})
}

func TestShortcutEnvironmentOptions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		key     string
		value   any
		allowed bool
	}{
		{"empty-env-any", "env", map[string]any{}, true},
		{"empty-env-string", "env", map[string]string{}, true},
		{"empty-run-any", "run_as_env", []any{}, true},
		{"empty-run-string", "run_as_env", []string{}, true},
		{"env-any", "env", map[string]any{"ACCOUNT": "other"}, false},
		{"env-string", "env", map[string]string{"ACCOUNT": "other"}, false},
		{"run-any", "run_as_env", []any{"ACCOUNT"}, false},
		{"run-string", "run_as_env", []string{"ACCOUNT"}, false},
		{"invalid-env", "env", false, false},
		{"invalid-user", "run_as_user", 0, false},
		{"empty-user", "run_as_user", "", true},
		{"nil-env", "env", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := sessionShortcut{AgentType: "codex", SessionID: "s", WorkDir: t.TempDir(), Status: "idle",
				config: dingconfig.AgentConfig{Type: "codex", Options: map[string]any{tc.key: tc.value}}}
			_, err := shortcutCommand(row)
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v err=%v", tc.allowed, err)
			}
		})
	}
}

func TestShortcutQoderIgnoresEmptyOptionKey(t *testing.T) {
	row := sessionShortcut{AgentType: "qoder", SessionID: "s", WorkDir: t.TempDir(), Status: "idle",
		config: dingconfig.AgentConfig{Type: "qoder", Options: map[string]any{"": "/wrong/binary"}}}
	got, err := shortcutCommand(row)
	if err != nil || !strings.HasSuffix(got, "'qodercli' '-r' 's'") {
		t.Fatalf("command=%q err=%v", got, err)
	}
}
