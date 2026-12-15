package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

type healthStub struct {
	health     map[string]any
	status     map[string]any
	subs       any
	healthCode int
	statusCode int
	subsCode   int
	healthHits int
	statusHits int
	subsHits   int
	daemonHits int

	mu         sync.Mutex
	requests   []string
	storeLock  *sync.Mutex
	hangHealth bool
}

func (stub *healthStub) record(path string) {
	stub.mu.Lock()
	stub.requests = append(stub.requests, path)
	stub.mu.Unlock()
}

func (stub *healthStub) paths() []string {
	stub.mu.Lock()
	defer stub.mu.Unlock()
	return append([]string(nil), stub.requests...)
}

func startHealthStub(t *testing.T, stub *healthStub) *httptest.Server {
	t.Helper()
	if stub.healthCode == 0 {
		stub.healthCode = http.StatusOK
	}
	if stub.statusCode == 0 {
		stub.statusCode = http.StatusOK
	}
	if stub.subsCode == 0 {
		stub.subsCode = http.StatusOK
	}
	if stub.health == nil {
		stub.health = map[string]any{
			"daemon_running": false,
			"active_turns":   0,
			"last_poll_at":   "",
		}
	}
	if stub.status == nil {
		stub.status = map[string]any{"version": "v2.6.9", "commit": "abc1234"}
	}
	if stub.subs == nil {
		stub.subs = []any{}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.record(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			stub.healthHits++
			if stub.hangHealth {
				<-r.Context().Done()
				return
			}
			if stub.healthCode != http.StatusOK {
				http.Error(w, `{"error":"health unavailable"}`, stub.healthCode)
				return
			}
			_ = json.NewEncoder(w).Encode(stub.health)
		case "/api/status":
			if stub.storeLock != nil {
				stub.storeLock.Lock()
				defer stub.storeLock.Unlock()
			}
			stub.statusHits++
			if stub.statusCode != http.StatusOK {
				http.Error(w, `{"error":"status unavailable"}`, stub.statusCode)
				return
			}
			_ = json.NewEncoder(w).Encode(stub.status)
		case "/api/subscriptions":
			if stub.storeLock != nil {
				stub.storeLock.Lock()
				defer stub.storeLock.Unlock()
			}
			stub.subsHits++
			if stub.subsCode != http.StatusOK {
				http.Error(w, `{"error":"subscriptions unavailable"}`, stub.subsCode)
				return
			}
			_ = json.NewEncoder(w).Encode(stub.subs)
		case "/api/daemon/status":
			stub.daemonHits++
			http.Error(w, `{"error":"health verb must not use daemon status"}`, http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func healthTestSub(id, name string, enabled *bool) dingconfig.SubscriptionConfig {
	return dingconfig.SubscriptionConfig{
		ID:       id,
		Name:     name,
		Enabled:  enabled,
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "user", Target: "u-" + id, TargetOpenID: "open-" + id},
	}
}

func writeHealthTestConfig(t *testing.T, serverURL string, mutate func(*dingconfig.Config)) string {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{
			DataDir:        dir,
			ServerAddr:     serverURL,
			ListenInterval: time.Second,
		},
		Agents: map[string]dingconfig.AgentConfig{},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	cfg.ApplyDefaults()
	cfg.Runtime.ServerAddr = serverURL
	path := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(path, &cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	return path
}

func runHealth(t *testing.T, args []string) (stdout, stderr string, code int) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	code = runHealthCommand(args, &outBuf, &errBuf)
	return outBuf.String(), errBuf.String(), code
}

// runHealthWithDeps drives the verb with injected tunables. Tests use this
// instead of overwriting package state, so parallel health reads cannot see
// each other's bounds.
func runHealthWithDeps(t *testing.T, args []string, deps healthReadDeps) (stdout, stderr string, code int) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	code = runHealthCommandWithDeps(args, &outBuf, &errBuf, deps)
	return outBuf.String(), errBuf.String(), code
}

func decodeHealthEnvelope(t *testing.T, stdout string) healthEnvelope {
	t.Helper()
	var envelope healthEnvelope
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &envelope); err != nil {
		t.Fatalf("health --json did not emit JSON: %v\noutput: %q", err, stdout)
	}
	return envelope
}

func healthTopLevelKeys(t *testing.T, raw string) []string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(raw)))
	tok, err := dec.Token()
	if err != nil {
		t.Fatalf("envelope start: %v", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		t.Fatalf("envelope started with %v, want object", tok)
	}
	var keys []string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			t.Fatalf("envelope key: %v", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			t.Fatalf("envelope key %v is not a string", keyTok)
		}
		keys = append(keys, key)
		var skip any
		if err := dec.Decode(&skip); err != nil {
			t.Fatalf("envelope value for %s: %v", key, err)
		}
	}
	return keys
}

func TestHealthJSONEnvelopeShapeAndKeyOrder(t *testing.T) {
	resetContextFileEnv(t)
	stub := &healthStub{
		health: map[string]any{
			"daemon_running": true,
			"active_turns":   0,
			"last_poll_at":   "2026-09-22T04:00:00Z",
			"pid":            1,
			"goroutines":     9,
		},
		subs: []map[string]any{
			{"id": "sub_a", "name": "单聊甲", "enabled": true, "mode": "must-not-leak"},
		},
	}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, func(cfg *dingconfig.Config) {
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{healthTestSub("sub_a", "单聊甲", boolPtr(true))}
	})

	stdout, stderr, code := runHealth(t, []string{"--config", configPath, "--json"})
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (stderr=%q stdout=%q)", code, stderr, stdout)
	}
	if stub.healthHits != 1 {
		t.Fatalf("health bypass hits = %d, want 1", stub.healthHits)
	}
	if stub.statusHits != 0 || stub.subsHits != 0 || stub.daemonHits != 0 {
		t.Fatalf("health verb must only call /api/health, got status=%d subs=%d daemon=%d paths=%v", stub.statusHits, stub.subsHits, stub.daemonHits, stub.paths())
	}
	if strings.Count(stdout, "\n") != 1 {
		t.Fatalf("stdout must be a single JSON line: %q", stdout)
	}
	wantKeys := []string{
		"status", "daemon_running", "active_turns", "last_poll_at",
		"server_version", "server_commit", "cli_version", "cli_commit",
		"program_notify", "subscriptions",
	}
	if got := healthTopLevelKeys(t, stdout); !equalStrings(got, wantKeys) {
		t.Fatalf("key order = %v, want %v", got, wantKeys)
	}

	envelope := decodeHealthEnvelope(t, stdout)
	if envelope.Status != "ok" {
		t.Fatalf("status = %q, want ok", envelope.Status)
	}
	if !envelope.DaemonRunning || envelope.ActiveTurns != 0 {
		t.Fatalf("daemon/turns = %#v", envelope)
	}
	if envelope.LastPollAt == nil || *envelope.LastPollAt != "2026-09-22T04:00:00Z" {
		t.Fatalf("last_poll_at = %#v", envelope.LastPollAt)
	}
	if envelope.ProgramNotify.Source != nil || envelope.ProgramNotify.SourceAuthorized != nil {
		t.Fatalf("omitting --source must leave source keys null: %#v", envelope.ProgramNotify)
	}
	if len(envelope.Subscriptions) != 1 || envelope.Subscriptions[0].NotifyAllowed != nil {
		t.Fatalf("subscriptions without --source must keep notify_allowed null: %#v", envelope.Subscriptions)
	}
	if strings.Contains(stdout, `"mode"`) {
		t.Fatalf("envelope must not leak extra subscription fields: %s", stdout)
	}
}

func TestHealthJSONDaemonStoppedIsSuccess(t *testing.T) {
	resetContextFileEnv(t)
	stub := &healthStub{health: map[string]any{
		"daemon_running": false,
		"active_turns":   0,
		"last_poll_at":   nil,
	}}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, nil)

	stdout, stderr, code := runHealth(t, []string{"--json", "--config", configPath})
	if code != 0 || stderr != "" {
		t.Fatalf("daemon_running=false must exit 0 with empty stderr: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	envelope := decodeHealthEnvelope(t, stdout)
	if envelope.Status != "ok" || envelope.DaemonRunning {
		t.Fatalf("envelope = %#v, want status=ok daemon_running=false", envelope)
	}
	if envelope.LastPollAt != nil {
		t.Fatalf("never-polled last_poll_at = %#v, want null", envelope.LastPollAt)
	}
}

func TestHealthJSONActiveTurnsAreDataOnly(t *testing.T) {
	resetContextFileEnv(t)
	stub := &healthStub{health: map[string]any{
		"daemon_running": true,
		"active_turns":   7,
		"last_poll_at":   "2026-09-22T04:01:00Z",
	}}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, nil)

	stdout, _, code := runHealth(t, []string{"--config", configPath, "--json"})
	if code != 0 {
		t.Fatalf("active_turns>0 must not fail: exit=%d stdout=%q", code, stdout)
	}
	envelope := decodeHealthEnvelope(t, stdout)
	if envelope.Status != "ok" || envelope.ActiveTurns != 7 {
		t.Fatalf("envelope = %#v, want status=ok active_turns=7", envelope)
	}
}

func TestHealthJSONLegacyFieldsReflectSubscriptionRules(t *testing.T) {
	resetContextFileEnv(t)
	enabledFalse := false
	stub := &healthStub{subs: []map[string]any{
		{"id": "sub_ok", "name": "允许", "enabled": true},
		{"id": "sub_off", "name": "停用", "enabled": enabledFalse},
		{"id": "sub_other", "name": "范围外", "enabled": true},
	}}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, func(cfg *dingconfig.Config) {
		enabledFalse := false
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{
			healthTestSub("sub_ok", "允许", boolPtr(true)),
			healthTestSub("sub_off", "停用", &enabledFalse),
			healthTestSub("sub_other", "范围外", boolPtr(true)),
		}
		cfg.Subscriptions[0].AllowExtendedSend = true
		cfg.Subscriptions[1].AllowExtendedSend = true
		cfg.Subscriptions[2].SetAllowExtendedSend(false)
	})

	t.Run("source label", func(t *testing.T) {
		stdout, _, code := runHealth(t, []string{"--json", "--source", "task-intake", "--config", configPath})
		if code != 0 {
			t.Fatalf("exit = %d stdout=%q", code, stdout)
		}
		envelope := decodeHealthEnvelope(t, stdout)
		if envelope.ProgramNotify.Source == nil || *envelope.ProgramNotify.Source != "task-intake" {
			t.Fatalf("source echo = %#v", envelope.ProgramNotify.Source)
		}
		if envelope.ProgramNotify.SourceAuthorized == nil || !*envelope.ProgramNotify.SourceAuthorized {
			t.Fatalf("source_authorized = %#v, want true", envelope.ProgramNotify.SourceAuthorized)
		}
		byID := map[string]*bool{}
		for _, sub := range envelope.Subscriptions {
			byID[sub.ID] = sub.NotifyAllowed
		}
		if byID["sub_ok"] == nil || !*byID["sub_ok"] {
			t.Fatalf("sub_ok notify_allowed = %#v, want true", byID["sub_ok"])
		}
		if byID["sub_off"] == nil || *byID["sub_off"] {
			t.Fatalf("disabled subscription must be notify_allowed=false, got %#v", byID["sub_off"])
		}
		if byID["sub_other"] == nil || *byID["sub_other"] {
			t.Fatalf("proactive sending disabled must be notify_allowed=false, got %#v", byID["sub_other"])
		}
	})

	t.Run("any local source", func(t *testing.T) {
		stdout, _, code := runHealth(t, []string{"--config", configPath, "--source=other-bot", "--json"})
		if code != 0 {
			t.Fatalf("unauthorized source is still a successful health read: exit=%d stdout=%q", code, stdout)
		}
		envelope := decodeHealthEnvelope(t, stdout)
		if envelope.ProgramNotify.Source == nil || *envelope.ProgramNotify.Source != "other-bot" {
			t.Fatalf("source echo = %#v", envelope.ProgramNotify.Source)
		}
		if envelope.ProgramNotify.SourceAuthorized == nil || !*envelope.ProgramNotify.SourceAuthorized {
			t.Fatalf("source_authorized = %#v, want true", envelope.ProgramNotify.SourceAuthorized)
		}
	})

	t.Run("source omitted stays null", func(t *testing.T) {
		stdout, _, code := runHealth(t, []string{"--json", "--config", configPath})
		if code != 0 {
			t.Fatal(stdout)
		}
		envelope := decodeHealthEnvelope(t, stdout)
		if envelope.ProgramNotify.Source != nil || envelope.ProgramNotify.SourceAuthorized != nil {
			t.Fatalf("omitted --source must not be treated as unauthorized: %#v", envelope.ProgramNotify)
		}
		for _, sub := range envelope.Subscriptions {
			if sub.NotifyAllowed != nil {
				t.Fatalf("notify_allowed must be null without --source: %#v", sub)
			}
		}
	})
}

func TestHealthJSONLastPollAtNullVersusRFC3339(t *testing.T) {
	resetContextFileEnv(t)
	t.Run("empty string from health bypass is null", func(t *testing.T) {
		stub := &healthStub{health: map[string]any{
			"daemon_running": true, "active_turns": 0, "last_poll_at": "",
		}}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		configPath := writeHealthTestConfig(t, server.URL, nil)
		stdout, _, code := runHealth(t, []string{"--json", "--config", configPath})
		if code != 0 {
			t.Fatal(stdout)
		}
		if decodeHealthEnvelope(t, stdout).LastPollAt != nil {
			t.Fatalf("empty last_poll_at must become null: %s", stdout)
		}
	})
	t.Run("rfc3339 is preserved", func(t *testing.T) {
		stub := &healthStub{health: map[string]any{
			"daemon_running": true, "active_turns": 0, "last_poll_at": "2026-09-21T16:00:00+08:00",
		}}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		configPath := writeHealthTestConfig(t, server.URL, nil)
		stdout, _, code := runHealth(t, []string{"--json", "--config", configPath})
		if code != 0 {
			t.Fatal(stdout)
		}
		got := decodeHealthEnvelope(t, stdout).LastPollAt
		if got == nil || *got != "2026-09-21T16:00:00+08:00" {
			t.Fatalf("last_poll_at = %#v", got)
		}
	})
}

func TestHealthJSONEmptySubscriptionsVersusReadFailure(t *testing.T) {
	resetContextFileEnv(t)
	t.Run("empty array is success", func(t *testing.T) {
		stub := &healthStub{subs: []any{}}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		configPath := writeHealthTestConfig(t, server.URL, nil)
		stdout, _, code := runHealth(t, []string{"--json", "--config", configPath})
		if code != 0 {
			t.Fatal(stdout)
		}
		envelope := decodeHealthEnvelope(t, stdout)
		if envelope.Subscriptions == nil || len(envelope.Subscriptions) != 0 {
			t.Fatalf("empty subscriptions = %#v, want []", envelope.Subscriptions)
		}
		if !strings.Contains(strings.TrimSpace(stdout), `"subscriptions":[]`) {
			t.Fatalf("empty list must serialize as [] not null: %s", stdout)
		}
	})
	t.Run("config unreadable is F-form", func(t *testing.T) {
		stub := &healthStub{}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		missing := filepath.Join(t.TempDir(), "no-such-config.yaml")
		stdout, stderr, code := runHealth(t, []string{"--json", "--config", missing})
		if code == 0 || stdout != "" || stderr == "" {
			t.Fatalf("missing config must be empty stdout + nonzero + stderr: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if strings.Contains(stdout, `"status"`) {
			t.Fatalf("must not emit a partial envelope: %q", stdout)
		}
		if stub.healthHits != 0 {
			t.Fatalf("unreadable config must fail before any HTTP: healthHits=%d", stub.healthHits)
		}
	})
}

func TestHealthFailureFormsKeepStdoutEmpty(t *testing.T) {
	resetContextFileEnv(t)
	t.Run("server unreachable", func(t *testing.T) {
		server := startHealthStub(t, &healthStub{})
		addr := server.URL
		server.Close()
		t.Setenv(serverAddrEnv, addr)
		configPath := writeHealthTestConfig(t, addr, nil)
		stdout, stderr, code := runHealth(t, []string{"--json", "--config", configPath})
		if code == 0 || stdout != "" || !strings.Contains(stderr, "error:") {
			t.Fatalf("unreachable server: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
	t.Run("unknown option", func(t *testing.T) {
		server := startHealthStub(t, &healthStub{})
		t.Setenv(serverAddrEnv, server.URL)
		configPath := writeHealthTestConfig(t, server.URL, nil)
		stdout, stderr, code := runHealth(t, []string{"--json", "--bogus", "--config", configPath})
		if code == 0 || stdout != "" {
			t.Fatalf("unknown option must not write stdout: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if strings.Contains(stdout, "usage:") {
			t.Fatalf("usage must not appear on stdout: %q", stdout)
		}
		if !strings.Contains(stderr, "未知选项") {
			t.Fatalf("stderr = %q, want 未知选项", stderr)
		}
	})
	t.Run("unknown option does not hit the server", func(t *testing.T) {
		stub := &healthStub{}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		configPath := writeHealthTestConfig(t, server.URL, nil)
		_, _, _ = runHealth(t, []string{"--bogus", "--json", "--config", configPath})
		if stub.healthHits != 0 || stub.subsHits != 0 {
			t.Fatalf("unknown options must fail closed before any fetch: health=%d subs=%d", stub.healthHits, stub.subsHits)
		}
	})
	t.Run("missing source value", func(t *testing.T) {
		server := startHealthStub(t, &healthStub{})
		t.Setenv(serverAddrEnv, server.URL)
		configPath := writeHealthTestConfig(t, server.URL, nil)
		stdout, stderr, code := runHealth(t, []string{"--json", "--source"})
		_ = configPath
		if code == 0 || stdout != "" || !strings.Contains(stderr, "缺少取值") {
			t.Fatalf("missing --source value: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

// TestHealthFailureDiagnosticsNameTheirCause is the regression for review item
// health-2. Every failure of this verb stays fail-closed — empty stdout,
// non-zero exit, no partial envelope — so the stderr line is all an operator or
// a calling agent gets. dingconfig.Load's error used to be flattened into one
// "读取配置：…" prefix, which made "the file is not there / not readable" and
// "the file is there but invalid" (two different fixes) read the same, and left
// the unreachable-server case without a label of its own.
func TestHealthFailureDiagnosticsNameTheirCause(t *testing.T) {
	resetContextFileEnv(t)

	const (
		diagUnreadable  = "配置文件不可读"
		diagInvalid     = "配置内容非法"
		diagUnreachable = "无法连接 cc-stand 服务"
	)
	allDiags := []string{diagUnreadable, diagInvalid, diagUnreachable}
	otherDiags := func(want string) []string {
		var banned []string
		for _, diag := range allDiags {
			if diag != want {
				banned = append(banned, diag)
			}
		}
		return banned
	}
	assertFailure := func(t *testing.T, stdout, stderr string, code int, stub *healthStub, wantDiag string, wantHealthHits int, extraBanned ...string) {
		t.Helper()
		if code == 0 {
			t.Fatalf("exit = 0, want non-zero (stderr=%q)", stderr)
		}
		if stdout != "" {
			t.Fatalf("stdout must stay empty on failure, no half envelope: %q", stdout)
		}
		if !strings.Contains(stderr, "error:") {
			t.Fatalf("stderr lost the error prefix: %q", stderr)
		}
		if !strings.Contains(stderr, wantDiag) {
			t.Fatalf("stderr = %q, want diagnostic %q", stderr, wantDiag)
		}
		for _, banned := range append(otherDiags(wantDiag), extraBanned...) {
			if strings.Contains(stderr, banned) {
				t.Fatalf("stderr = %q must not also claim %q", stderr, banned)
			}
		}
		if stub != nil && stub.healthHits != wantHealthHits {
			t.Fatalf("health bypass hits = %d, want %d (stderr=%q)", stub.healthHits, wantHealthHits, stderr)
		}
	}

	t.Run("config file missing", func(t *testing.T) {
		stub := &healthStub{}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		missing := filepath.Join(t.TempDir(), "no-such-config.yaml")
		stdout, stderr, code := runHealth(t, []string{"--json", "--config", missing})
		assertFailure(t, stdout, stderr, code, stub, diagUnreadable, 0)
		if !strings.Contains(stderr, "no such file") {
			t.Fatalf("underlying read error was dropped: %q", stderr)
		}
	})

	t.Run("config file not permitted", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores file permissions")
		}
		stub := &healthStub{}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		configPath := writeHealthTestConfig(t, server.URL, nil)
		if err := os.Chmod(configPath, 0o000); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := runHealth(t, []string{"--json", "--config", configPath})
		assertFailure(t, stdout, stderr, code, stub, diagUnreadable, 0)
		if !strings.Contains(stderr, "permission denied") {
			t.Fatalf("underlying read error was dropped: %q", stderr)
		}
	})

	t.Run("config path is a directory", func(t *testing.T) {
		stub := &healthStub{}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		stdout, stderr, code := runHealth(t, []string{"--json", "--config", t.TempDir()})
		assertFailure(t, stdout, stderr, code, stub, diagUnreadable, 0)
	})

	t.Run("config fails validation", func(t *testing.T) {
		stub := &healthStub{}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		configPath := writeHealthTestConfig(t, server.URL, func(cfg *dingconfig.Config) {
			cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
				ID: "sub_bad", Name: "非法来源", Platform: "dingtalkdws",
				Source: dingconfig.SourceConfig{Type: "channel", Target: "t-1"},
			}}
		})
		stdout, stderr, code := runHealth(t, []string{"--json", "--config", configPath})
		assertFailure(t, stdout, stderr, code, stub, diagInvalid, 0)
		if !strings.Contains(stderr, "source.type must be user or group") {
			t.Fatalf("validate detail was dropped: %q", stderr)
		}
	})

	t.Run("config is not valid yaml", func(t *testing.T) {
		stub := &healthStub{}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		broken := filepath.Join(t.TempDir(), "broken.yaml")
		if err := os.WriteFile(broken, []byte("runtime:\n  server_addr: [oops\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := runHealth(t, []string{"--json", "--config", broken})
		assertFailure(t, stdout, stderr, code, stub, diagInvalid, 0)
	})

	t.Run("server unreachable", func(t *testing.T) {
		stub := &healthStub{}
		server := startHealthStub(t, stub)
		addr := server.URL
		server.Close()
		t.Setenv(serverAddrEnv, addr)
		configPath := writeHealthTestConfig(t, addr, nil)
		stdout, stderr, code := runHealth(t, []string{"--json", "--config", configPath})
		assertFailure(t, stdout, stderr, code, nil, diagUnreachable, 0)
		if !strings.Contains(stderr, "cannot reach cc-stand server") {
			t.Fatalf("underlying transport error was dropped: %q", stderr)
		}
	})

	t.Run("server hangs past the bound", func(t *testing.T) {
		stub := &healthStub{hangHealth: true}
		server := startHealthStub(t, stub)
		configPath := writeHealthTestConfig(t, server.URL, nil)
		stdout, stderr, code := runHealthWithDeps(t, []string{"--json", "--config", configPath}, healthReadDeps{bypassTimeout: 150 * time.Millisecond})
		assertFailure(t, stdout, stderr, code, nil, diagUnreachable, 0)
		if !strings.Contains(stderr, "超时") || !strings.Contains(stderr, "150ms") {
			t.Fatalf("timeout must say it timed out and with which bound: %q", stderr)
		}
	})

	t.Run("server answers non-2xx keeps its status", func(t *testing.T) {
		stub := &healthStub{healthCode: http.StatusInternalServerError}
		server := startHealthStub(t, stub)
		t.Setenv(serverAddrEnv, server.URL)
		configPath := writeHealthTestConfig(t, server.URL, nil)
		stdout, stderr, code := runHealth(t, []string{"--json", "--config", configPath})
		// The server did answer, so "unreachable" would be a lie; keep the
		// status-bearing message and stay fail-closed.
		assertFailure(t, stdout, stderr, code, stub, "server error (500)", 1, allDiags...)
	})
}

func TestHealthJSONServerStampsStayNullWithoutStatusFetch(t *testing.T) {
	resetContextFileEnv(t)
	restore := setBuildVarsForTest(t, "v9.9.9", "clidrift01", "2026-09-22T00:00:00Z")
	defer restore()
	stub := &healthStub{statusCode: http.StatusInternalServerError}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, nil)
	stdout, _, code := runHealth(t, []string{"--json", "--config", configPath})
	if code != 0 {
		t.Fatalf("missing server stamps must degrade, not fail: exit=%d stdout=%q", code, stdout)
	}
	if stub.statusHits != 0 {
		t.Fatalf("/api/status must not be on the health path, hits=%d", stub.statusHits)
	}
	envelope := decodeHealthEnvelope(t, stdout)
	if envelope.Status != "ok" || envelope.ServerVersion != nil || envelope.ServerCommit != nil {
		t.Fatalf("server stamps should be null without /api/status: %#v", envelope)
	}
	if envelope.CLIVersion == nil || *envelope.CLIVersion != "v9.9.9" {
		t.Fatalf("cli_version = %#v, want ldflags value", envelope.CLIVersion)
	}
	if envelope.CLICommit == nil || *envelope.CLICommit != "clidrift01" {
		t.Fatalf("cli_commit = %#v, want ldflags value", envelope.CLICommit)
	}
}

// TestHealthJSONCLIStampsFollowBuildStamp is the regression for review item
// health-1: an unstamped build (no -ldflags injection) used to echo the
// compiled-in placeholders, so consumers read cli_version="dev" /
// cli_commit="none" where the contract asks for null on "unavailable".
// buildStamp.stamped() is already this repo's rule for "this binary carries
// build identity" (doctor and status use it), so the envelope must use the same
// rule and the same placeholder constants.
func TestHealthJSONCLIStampsFollowBuildStamp(t *testing.T) {
	resetContextFileEnv(t)
	stub := &healthStub{}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, nil)

	cases := []struct {
		name        string
		version     string
		commit      string
		wantVersion *string
		wantCommit  *string
	}{
		{
			name:    "unstamped build carries placeholders",
			version: unstampedVersion, commit: unstampedCommit,
		},
		{
			name:    "empty stamps are unavailable too",
			version: "", commit: "",
		},
		{
			name:    "placeholder commit means no identity",
			version: "v2.6.9", commit: unstampedCommit,
		},
		{
			name:    "commit injected without version",
			version: unstampedVersion, commit: "abc1234def5678",
			wantCommit: healthStringPtr("abc1234def5678"),
		},
		{
			name:    "stamped build keeps its values",
			version: "v9.9.9", commit: "clidrift01",
			wantVersion: healthStringPtr("v9.9.9"),
			wantCommit:  healthStringPtr("clidrift01"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			restore := setBuildVarsForTest(t, tc.version, tc.commit, unstampedBuildTime)
			defer restore()
			stdout, stderr, code := runHealth(t, []string{"--json", "--config", configPath})
			if code != 0 || stderr != "" {
				t.Fatalf("stamp availability must not change the exit form: code=%d stderr=%q stdout=%q", code, stderr, stdout)
			}
			for _, banned := range []string{`"dev"`, `"none"`} {
				if strings.Contains(stdout, banned) {
					t.Fatalf("placeholder %s reached the wire: %s", banned, stdout)
				}
			}
			envelope := decodeHealthEnvelope(t, stdout)
			if !healthSameOptionalString(envelope.CLIVersion, tc.wantVersion) {
				t.Fatalf("cli_version = %s, want %s", healthOptionalText(envelope.CLIVersion), healthOptionalText(tc.wantVersion))
			}
			if !healthSameOptionalString(envelope.CLICommit, tc.wantCommit) {
				t.Fatalf("cli_commit = %s, want %s", healthOptionalText(envelope.CLICommit), healthOptionalText(tc.wantCommit))
			}
			wantKeys := []string{
				"status", "daemon_running", "active_turns", "last_poll_at",
				"server_version", "server_commit", "cli_version", "cli_commit",
				"program_notify", "subscriptions",
			}
			if got := healthTopLevelKeys(t, stdout); !equalStrings(got, wantKeys) {
				t.Fatalf("key order changed = %v, want %v", got, wantKeys)
			}
		})
	}

	t.Run("text face renders an unstamped build as unknown", func(t *testing.T) {
		restore := setBuildVarsForTest(t, unstampedVersion, unstampedCommit, unstampedBuildTime)
		defer restore()
		stdout, stderr, code := runHealth(t, []string{"--config", configPath})
		if code != 0 || stderr != "" {
			t.Fatalf("text face: code=%d stderr=%q", code, stderr)
		}
		cliLine := ""
		for _, line := range strings.Split(stdout, "\n") {
			if strings.HasPrefix(line, "cli:") {
				cliLine = line
			}
		}
		if cliLine == "" {
			t.Fatalf("text face has no cli line: %q", stdout)
		}
		if !strings.Contains(cliLine, "unknown") || strings.Contains(cliLine, unstampedVersion) || strings.Contains(cliLine, unstampedCommit) {
			t.Fatalf("unstamped cli line = %q, want unknown without placeholders", cliLine)
		}
	})
}

func healthStringPtr(value string) *string { return &value }

func healthSameOptionalString(got, want *string) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return *got == *want
}

func healthOptionalText(value *string) string {
	if value == nil {
		return "null"
	}
	return *value
}

func TestHealthRequiresNoProgramNotifyConfig(t *testing.T) {
	resetContextFileEnv(t)
	stub := &healthStub{}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, func(cfg *dingconfig.Config) {
	})
	stdout, _, code := runHealth(t, []string{"--json", "--source", "task-intake", "--config", configPath})
	if code != 0 {
		t.Fatalf("health read must work without program notify authorization: exit=%d stdout=%q", code, stdout)
	}
	envelope := decodeHealthEnvelope(t, stdout)
	if !envelope.ProgramNotify.Enabled {
		t.Fatal("legacy enabled reports the local notification capability")
	}
	if envelope.ProgramNotify.SourceAuthorized == nil || !*envelope.ProgramNotify.SourceAuthorized {
		t.Fatalf("legacy source field must report true, got %#v", envelope.ProgramNotify.SourceAuthorized)
	}
}

func TestHealthTextFaceIsNotTheContract(t *testing.T) {
	resetContextFileEnv(t)
	stub := &healthStub{health: map[string]any{
		"daemon_running": false, "active_turns": 2, "last_poll_at": "",
	}}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, nil)
	stdout, stderr, code := runHealth(t, []string{"--config", configPath})
	if code != 0 || stderr != "" {
		t.Fatalf("text face: code=%d stderr=%q", code, stderr)
	}
	if strings.HasPrefix(strings.TrimSpace(stdout), "{") {
		t.Fatalf("text face must not emit the JSON envelope: %q", stdout)
	}
	if !strings.Contains(stdout, "daemon:") || !strings.Contains(stdout, "stopped") {
		t.Fatalf("text face missing daemon line: %q", stdout)
	}
}

func TestHealthJSONIgnoresStoreLockAndSkipsStatusSubscriptions(t *testing.T) {
	resetContextFileEnv(t)
	var storeMu sync.Mutex
	storeMu.Lock()
	t.Cleanup(storeMu.Unlock)
	stub := &healthStub{
		health: map[string]any{
			"daemon_running": true, "active_turns": 3, "last_poll_at": "2026-09-22T05:00:00Z",
		},
		storeLock: &storeMu,
		subs:      []map[string]any{{"id": "from-http", "name": "must-not-appear", "enabled": true}},
	}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, func(cfg *dingconfig.Config) {
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{healthTestSub("sub_cfg", "配置派生", nil)}
	})

	started := time.Now()
	stdout, stderr, code := runHealth(t, []string{"--json", "--config", configPath})
	elapsed := time.Since(started)
	if code != 0 || stderr != "" {
		t.Fatalf("store-lock stand-in must not fail health: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	if elapsed > time.Second {
		t.Fatalf("health blocked on store-lock stand-in for %s", elapsed)
	}
	if got := stub.paths(); !equalStrings(got, []string{"/api/health"}) {
		t.Fatalf("HTTP paths = %v, want only /api/health", got)
	}
	envelope := decodeHealthEnvelope(t, stdout)
	if envelope.Status != "ok" || !envelope.DaemonRunning || envelope.ActiveTurns != 3 {
		t.Fatalf("envelope incomplete: %#v", envelope)
	}
	if len(envelope.Subscriptions) != 1 || envelope.Subscriptions[0].ID != "sub_cfg" {
		t.Fatalf("subscriptions came from HTTP view: %#v", envelope.Subscriptions)
	}
	if envelope.ServerVersion != nil || envelope.ServerCommit != nil {
		t.Fatalf("server stamps must stay null: %#v", envelope)
	}
}

func TestHealthJSONTimesOutHungHealthBypass(t *testing.T) {
	resetContextFileEnv(t)
	stub := &healthStub{hangHealth: true}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, nil)
	started := time.Now()
	stdout, stderr, code := runHealthWithDeps(t, []string{"--json", "--config", configPath}, healthReadDeps{bypassTimeout: 200 * time.Millisecond})
	elapsed := time.Since(started)
	if code == 0 || stdout != "" || !strings.Contains(stderr, "error:") {
		t.Fatalf("hung bypass must be F-form: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if elapsed > time.Second {
		t.Fatalf("bypass timeout did not fire, elapsed=%s", elapsed)
	}
}

// TestHealthBypassTimeoutIsInjectedPerCall is the behavioural half of review
// item health-3: the bound is a per-call value, not shared state. Each parallel
// subtest hangs its own /api/health and must be cut off by the bound it
// injected — firing early means it picked up somebody else's bound, firing late
// means the bound was ignored.
func TestHealthBypassTimeoutIsInjectedPerCall(t *testing.T) {
	resetContextFileEnv(t)
	for _, bound := range []time.Duration{80 * time.Millisecond, 240 * time.Millisecond, 900 * time.Millisecond} {
		t.Run(fmt.Sprintf("injected %dms", bound.Milliseconds()), func(t *testing.T) {
			t.Parallel()
			stub := &healthStub{hangHealth: true}
			server := startHealthStub(t, stub)
			configPath := writeHealthTestConfig(t, server.URL, nil)
			started := time.Now()
			stdout, stderr, code := runHealthWithDeps(t, []string{"--json", "--config", configPath}, healthReadDeps{bypassTimeout: bound})
			elapsed := time.Since(started)
			if code == 0 || stdout != "" || !strings.Contains(stderr, "error:") {
				t.Fatalf("hung bypass must stay F-form: code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			if elapsed < bound-50*time.Millisecond {
				t.Fatalf("fired before its own bound: elapsed=%s bound=%s", elapsed, bound)
			}
			if elapsed > bound+500*time.Millisecond {
				t.Fatalf("injected bound ignored: elapsed=%s bound=%s", elapsed, bound)
			}
		})
	}
}

// TestHealthReadDepsDefaultKeepsTwoSecondBound pins the production default: the
// injection point must not silently change the bound the CLI ships with, and a
// zero-valued (or non-positive) deps must fall back to it rather than disabling
// the timeout — an unbounded health bypass is the failure this verb exists to
// avoid.
func TestHealthReadDepsDefaultKeepsTwoSecondBound(t *testing.T) {
	if healthDefaultBypassTimeout != 2*time.Second {
		t.Fatalf("healthDefaultBypassTimeout = %s, want 2s", healthDefaultBypassTimeout)
	}
	if got := defaultHealthReadDeps().timeout(); got != healthDefaultBypassTimeout {
		t.Fatalf("default deps timeout = %s, want %s", got, healthDefaultBypassTimeout)
	}
	for _, deps := range []healthReadDeps{{}, {bypassTimeout: 0}, {bypassTimeout: -time.Second}} {
		if got := deps.timeout(); got != healthDefaultBypassTimeout {
			t.Fatalf("deps %#v timeout = %s, want fallback %s", deps, got, healthDefaultBypassTimeout)
		}
	}
	if got := (healthReadDeps{bypassTimeout: 250 * time.Millisecond}).timeout(); got != 250*time.Millisecond {
		t.Fatalf("injected timeout = %s, want 250ms", got)
	}
}

// TestHealthVerbKeepsNoPackageLevelMutableState is the static half of review
// item health-3. Nothing in the type system stopped the next knob from being
// added as another test-rewritten package var, so the invariant is asserted
// directly: this verb keeps no package-level mutable state and its tunables
// arrive through healthReadDeps.
func TestHealthVerbKeepsNoPackageLevelMutableState(t *testing.T) {
	data, err := os.ReadFile("health_cmd.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 4096 {
		t.Fatalf("health_cmd.go is only %d bytes; the guard would pass vacuously", len(data))
	}
	source := string(data)
	for i, line := range strings.Split(source, "\n") {
		// Column-0 "var" only: locals inside functions are indented.
		if strings.HasPrefix(line, "var ") || strings.HasPrefix(line, "var(") {
			t.Errorf("health_cmd.go:%d declares package-level mutable state: %s\npass it through healthReadDeps instead", i+1, strings.TrimSpace(line))
		}
	}
	if !strings.Contains(source, "type healthReadDeps struct") {
		t.Error("health_cmd.go lost the healthReadDeps injection point")
	}
	if strings.Contains(source, "healthBypassTimeout") {
		t.Error("the package-level healthBypassTimeout var is back; inject through healthReadDeps")
	}
}

func TestHealthJSONSubscriptionsMatchConfigFourFields(t *testing.T) {
	resetContextFileEnv(t)
	enabledFalse := false
	enabledTrue := true
	stub := &healthStub{
		health: map[string]any{"daemon_running": true, "active_turns": 0, "last_poll_at": nil},
		subs: []map[string]any{
			{"id": "http-only", "name": "must-not-leak", "enabled": true},
		},
	}
	server := startHealthStub(t, stub)
	t.Setenv(serverAddrEnv, server.URL)
	configPath := writeHealthTestConfig(t, server.URL, func(cfg *dingconfig.Config) {
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{
			healthTestSub("sub_on", "开", &enabledTrue),
			healthTestSub("sub_off", "关", &enabledFalse),
			healthTestSub("sub_nil", "缺省", nil),
			healthTestSub("sub_out", "范围外", &enabledTrue),
		}
	})
	cfg, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, code := runHealth(t, []string{"--json", "--source", "task-intake", "--config", configPath})
	if code != 0 {
		t.Fatal(stdout)
	}
	envelope := decodeHealthEnvelope(t, stdout)
	if len(envelope.Subscriptions) != len(cfg.Subscriptions) {
		t.Fatalf("derived count %d != config %d", len(envelope.Subscriptions), len(cfg.Subscriptions))
	}
	for i, sub := range cfg.Subscriptions {
		got := envelope.Subscriptions[i]
		// Independent of health_cmd.go: same four-field meaning as the old
		// GET /api/subscriptions decode (missing enabled → true) plus
		// proactive-send configuration for notify_allowed.
		wantEnabled := sub.Enabled == nil || *sub.Enabled
		if wantEnabled != sub.IsEnabled() {
			t.Fatalf("IsEnabled diverged from nil-or-true decode for %s", sub.ID)
		}
		wantAllowed := wantEnabled && sub.AllowExtendedSend
		if got.ID != sub.ID || got.Name != sub.Name || got.Enabled != wantEnabled {
			t.Fatalf("four-field mismatch at %s: got=%#v want id/name/enabled=%s/%s/%t", sub.ID, got, sub.ID, sub.Name, wantEnabled)
		}
		if got.NotifyAllowed == nil || *got.NotifyAllowed != wantAllowed {
			t.Fatalf("notify_allowed for %s = %#v, want %t", sub.ID, got.NotifyAllowed, wantAllowed)
		}
	}
}

func boolPtr(v bool) *bool { return &v }

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
