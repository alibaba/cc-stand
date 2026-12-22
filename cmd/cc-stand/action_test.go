package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/issue"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func mustBridgeServer(t testing.TB, path string, cfg *dingconfig.Config, engine *bridge.Engine) *bridge.Server {
	t.Helper()
	s, err := bridge.NewServer(path, cfg, engine)
	if err != nil {
		t.Fatalf("bridge.NewServer: %v", err)
	}
	return s
}

type executeTestAgent struct {
	session *executeTestSession
}

func (a *executeTestAgent) Name() string { return "execute-test" }
func (a *executeTestAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	a.session = &executeTestSession{events: make(chan agentruntime.Event, 8)}
	return a.session, nil
}
func (a *executeTestAgent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *executeTestAgent) Stop() error { return nil }

type envRecordingExecuteAgent struct {
	executeTestAgent
	setEnv func([]string)
}

type routedExecuteAgent struct {
	executeTestAgent
	normalStarts   int
	externalStarts int
	sessionID      string
	transport      string
}

func (a *routedExecuteAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	a.normalStarts++
	return nil, errors.New("default transport must not be used")
}

func (a *routedExecuteAgent) StartExternalSession(_ context.Context, sessionID, transport string) (agentruntime.AgentSession, error) {
	a.externalStarts++
	a.sessionID = sessionID
	a.transport = transport
	a.session = &executeTestSession{events: make(chan agentruntime.Event, 8), id: sessionID}
	return a.session, nil
}

func (a *envRecordingExecuteAgent) SetSessionEnv(env []string) {
	if a.setEnv != nil {
		a.setEnv(append([]string(nil), env...))
	}
}

type executeTestSession struct {
	events chan agentruntime.Event
	name   string
	id     string
}

func (s *executeTestSession) SetSessionName(name string) error {
	s.name = name
	return nil
}
func (s *executeTestSession) Send(string, []agentruntime.ImageAttachment, []agentruntime.FileAttachment) error {
	s.events <- agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolInput: "go test ./bridge"}
	s.events <- agentruntime.Event{Type: agentruntime.EventText, Content: "正在执行 bridge 测试\n"}
	s.events <- agentruntime.Event{Type: agentruntime.EventResult, Content: "bridge 测试通过", Done: true}
	return nil
}
func (s *executeTestSession) RespondPermission(string, agentruntime.PermissionResult) error {
	return nil
}
func (s *executeTestSession) Events() <-chan agentruntime.Event { return s.events }
func (s *executeTestSession) CurrentSessionID() string {
	if s.id != "" {
		return s.id
	}
	return "exec-test-session"
}
func (s *executeTestSession) Alive() bool  { return true }
func (s *executeTestSession) Close() error { close(s.events); return nil }

type hangingExecuteAgent struct{}

func (a *hangingExecuteAgent) Name() string { return "hanging-execute-test" }
func (a *hangingExecuteAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	return &hangingExecuteSession{events: make(chan agentruntime.Event)}, nil
}
func (a *hangingExecuteAgent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *hangingExecuteAgent) Stop() error { return nil }

type hangingExecuteSession struct {
	events chan agentruntime.Event
	once   sync.Once
}

type errorExecuteAgent struct{}

func (a *errorExecuteAgent) Name() string { return "error-execute-test" }
func (a *errorExecuteAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	return &errorExecuteSession{events: make(chan agentruntime.Event, 1)}, nil
}
func (a *errorExecuteAgent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *errorExecuteAgent) Stop() error { return nil }

type errorExecuteSession struct {
	events chan agentruntime.Event
}

func (s *errorExecuteSession) Send(string, []agentruntime.ImageAttachment, []agentruntime.FileAttachment) error {
	s.events <- agentruntime.Event{Type: agentruntime.EventError, Content: "agent failed"}
	return nil
}
func (s *errorExecuteSession) RespondPermission(string, agentruntime.PermissionResult) error {
	return nil
}
func (s *errorExecuteSession) Events() <-chan agentruntime.Event { return s.events }
func (s *errorExecuteSession) CurrentSessionID() string          { return "error-session" }
func (s *errorExecuteSession) Alive() bool                       { return true }
func (s *errorExecuteSession) Close() error                      { close(s.events); return nil }

func (s *hangingExecuteSession) Send(string, []agentruntime.ImageAttachment, []agentruntime.FileAttachment) error {
	return nil
}
func (s *hangingExecuteSession) RespondPermission(string, agentruntime.PermissionResult) error {
	return nil
}
func (s *hangingExecuteSession) Events() <-chan agentruntime.Event { return s.events }
func (s *hangingExecuteSession) CurrentSessionID() string          { return "hanging-session" }
func (s *hangingExecuteSession) Alive() bool                       { return true }
func (s *hangingExecuteSession) Close() error {
	s.once.Do(func() { close(s.events) })
	return nil
}

func TestReplyStdinFlagMustPrecedeItemID(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/reply" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		got = append(got, body)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "draft_created"})
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)

	withStdin(t, "hello from stdin\n", func() {
		_ = captureStdout(t, func() {
			runReply([]string{"-config", cfgPath, "-stdin", "item-safe"})
		})
	})
	_ = captureStdout(t, func() {
		runReply([]string{"-config", cfgPath, "item-unsafe", "-stdin"})
	})

	if len(got) != 2 {
		t.Fatalf("reply calls = %d, want 2", len(got))
	}
	if got[0]["item_id"] != "item-safe" || got[0]["content"] != "hello from stdin" {
		t.Fatalf("safe stdin form posted %#v", got[0])
	}
	if got[1]["item_id"] != "item-unsafe" || got[1]["content"] != "-stdin" {
		t.Fatalf("unsafe item-before-flag form should treat -stdin as content, got %#v", got[1])
	}
}

func TestReplyUTF16LEStdin(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "draft_created"})
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	input := append([]byte{0xff, 0xfe}, utf16Bytes(binary.LittleEndian, "中文")...)
	if err := runReplyCommand([]string{"-config", cfgPath, "-stdin", "item-utf16"}, bytes.NewReader(input), io.Discard); err != nil {
		t.Fatalf("runReplyCommand: %v", err)
	}
	if got["content"] != "中文" {
		t.Fatalf("reply content = %q, want 中文", got["content"])
	}
}

func TestReplyPostsRepeatedExplicitMentions(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/reply" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "draft_created"})
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	_ = captureStdout(t, func() {
		runReply([]string{"-config", cfgPath, "-at-open-id", "open-b", "-at-open-id", "open-c", "item-mentions", "整理结果"})
	})

	ids, ok := got["at_open_ids"].([]any)
	if !ok || len(ids) != 2 || ids[0] != "open-b" || ids[1] != "open-c" {
		t.Fatalf("at_open_ids = %#v, want [open-b open-c]", got["at_open_ids"])
	}
}

func TestReactTextPostsTextEmotionRequest(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/react-text" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "text_reacted"})
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	out := captureStdout(t, func() {
		runReactText([]string{"-config", cfgPath, "item-text-react", "这是秘密🤭"})
	})
	if got["item_id"] != "item-text-react" || got["text"] != "这是秘密🤭" {
		t.Fatalf("react-text request = %#v", got)
	}
	if !strings.Contains(out, "text_reacted") {
		t.Fatalf("react-text stdout = %q", out)
	}
}

func TestRunActCommandPostsStrictContinuedActionPlan(t *testing.T) {
	var got bridge.ActionPlanSubmission
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/act" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "draft_created", "current_revision": 1})
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	input := `{"revision":1,"continue_turn":true,"actions":[{"ref":"progress","type":"reply","content":"我先确认"}]}`
	var out bytes.Buffer
	if err := runActCommand([]string{"-config", cfgPath, "-stdin", "item-1"}, strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if got.ItemID != "item-1" || !got.ContinueTurn || len(got.Actions) != 1 || got.Actions[0].Type != bridge.ActionTypeReply {
		t.Fatalf("submission = %#v", got)
	}
	if !strings.Contains(out.String(), "draft_created") {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestRunActCommandRejectsUnknownJSONField(t *testing.T) {
	input := `{"revision":1,"surprise":true,"actions":[]}`
	if err := runActCommand([]string{"-stdin", "item-1"}, strings.NewReader(input), io.Discard); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("runActCommand() error = %v", err)
	}
}

func TestImplicitProxyReplyAndActResolveCurrentTurn(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-direct")
	var replyBody map[string]any
	var actBody bridge.ActionPlanSubmission
	contextCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/proxy/context":
			contextCalls++
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["proxy_subscription_id"] != "sub-direct" {
				t.Fatalf("proxy context body = %#v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"item_id": "item-hidden", "revision": 9, "turn_capability": "cap-hidden"})
		case "/api/internal/reply":
			if got := r.Header.Get(bridge.ProxyTurnCapabilityHeader); got != "cap-hidden" {
				t.Fatalf("reply capability header = %q", got)
			}
			if err := json.NewDecoder(r.Body).Decode(&replyBody); err != nil {
				t.Fatal(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "sent"})
		case "/api/internal/act":
			if got := r.Header.Get(bridge.ProxyTurnCapabilityHeader); got != "cap-hidden" {
				t.Fatalf("act capability header = %q", got)
			}
			if err := json.NewDecoder(r.Body).Decode(&actBody); err != nil {
				t.Fatal(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "sent", "current_revision": 9})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	if err := runReplyCommand([]string{"--config", cfgPath, "--continue", "--stdin"}, strings.NewReader("我看下"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if replyBody["item_id"] != "item-hidden" || replyBody["content"] != "我看下" || replyBody["continue_turn"] != true || replyBody["revision"] != float64(9) || replyBody["implicit_turn"] != true {
		t.Fatalf("implicit reply body = %#v", replyBody)
	}
	if err := runReplyCommand([]string{"--config", cfgPath, "--at-sender", "--message-id", "msg-sender", "--stdin"}, strings.NewReader("收到"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if replyBody["at_sender"] != true || replyBody["message_id"] != "msg-sender" || replyBody["revision"] != float64(9) || replyBody["implicit_turn"] != true {
		t.Fatalf("implicit sender mention body = %#v", replyBody)
	}

	plan := `{"revision":1,"actions":[{"ref":"final","type":"reply","content":"好了"}]}`
	var actOut bytes.Buffer
	if err := runActCommand([]string{"--config", cfgPath, "--stdin"}, strings.NewReader(plan), &actOut); err != nil {
		t.Fatal(err)
	}
	if actBody.ItemID != "item-hidden" || actBody.Revision != 9 || !actBody.ImplicitTurn || len(actBody.Actions) != 1 {
		t.Fatalf("implicit act body = %#v", actBody)
	}
	if strings.Contains(actOut.String(), "current_revision") || strings.Contains(actOut.String(), "item-hidden") || !strings.Contains(actOut.String(), `"status":"sent"`) {
		t.Fatalf("implicit act output leaked turn keys: %q", actOut.String())
	}
	if contextCalls != 3 {
		t.Fatalf("context calls = %d, want 3", contextCalls)
	}
}

// TestImplicitReplyRoutesViaAddrEnvOverride pins the CC_STAND_ADDR override
// born from the L2 hermes-proxy replay work (specs/epic-fixed-hermes-proxy.md
// T3): the model-driven pilot must reach the in-process server even when the
// on-disk config points elsewhere (the replay originally needed this because
// the banned hermes-as-proxy config could not even Load; the ban was lifted
// 2026-08-27, but the override itself stays operator-visible behavior and
// keeps this regression). CC_STAND_ADDR routes ahead of config loading, so the
// pilot never dials the config's own ServerAddr.
func TestImplicitReplyRoutesViaAddrEnvOverride(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{
			DataDir:        filepath.Join(dir, "data"),
			ListenInterval: time.Second,
			// Deliberately unreachable: the override must win, and the control
			// below must fail on validation before ever dialing this.
			ServerAddr: "127.0.0.1:1",
		},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: "hermes"},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID: "sub-x", Platform: "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u", TargetOpenID: "o"},
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(cfgPath, &cfg); err != nil {
		t.Fatal(err)
	}
	// The config itself must be loadable (hermes as proxy is legal after the
	// 2026-08-27 lift); what stays deliberately broken is its ServerAddr, so the
	// control below proves the override — not the config — decided the target.
	if _, err := dingconfig.Load(cfgPath); err != nil {
		t.Fatalf("Load(config) = %v, want a valid config after the hermes proxy lift", err)
	}

	var replied bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/proxy/context":
			_ = json.NewEncoder(w).Encode(map[string]any{"item_id": "item-1", "revision": 3, "turn_capability": "cap-1"})
		case "/api/internal/reply":
			replied = true
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "draft"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("CC_STAND_ADDR", srv.URL)
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-x")
	if err := runReplyCommand([]string{"--config", cfgPath, "--stdin"}, strings.NewReader("回复内容"), io.Discard); err != nil {
		t.Fatalf("runReplyCommand with CC_STAND_ADDR = %v, want it to route past the blocked config", err)
	}
	if !replied {
		t.Fatal("reply never reached the server addressed by CC_STAND_ADDR")
	}

	// Control: without the override the same command must fail against the
	// config's unreachable ServerAddr (sanitized to a model-safe category),
	// proving the override — not some other routing change — is what let the
	// pilot through above.
	t.Setenv("CC_STAND_ADDR", "")
	err := runReplyCommand([]string{"--config", cfgPath, "--stdin"}, strings.NewReader("回复内容"), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "implicit_turn_service_unavailable") {
		t.Fatalf("runReplyCommand without CC_STAND_ADDR = %v, want the unreachable-config failure", err)
	}
}

func TestImplicitProxyTerminalCommandsSanitizeInternalTurnErrors(t *testing.T) {
	if err := sanitizeTurnContextError(errors.New(`message_id "missing" not found in subscription "sub-hidden"`)); err == nil || err.Error() != "invalid_message_id" {
		t.Fatalf("historical message lookup misclassified as missing turn: %v", err)
	}
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-direct")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/proxy/context":
			_ = json.NewEncoder(w).Encode(map[string]any{"item_id": "item-hidden", "revision": 9, "turn_capability": "cap-hidden"})
		case "/api/internal/reply":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusConflict)
			if body["quote"] == true {
				_ = json.NewEncoder(w).Encode(map[string]string{"error": `message_id "missing" not found in inbox item "item-hidden"`})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "stale_revision: expected 9, current revision is 10"})
			}
		case "/api/internal/act":
			_ = json.NewEncoder(w).Encode(bridge.ActionPlanResult{
				Status: "plan_rejected", CurrentRevision: 10,
				Errors: []bridge.ActionPlanProblem{{Path: "revision", Reason: "stale_revision", Allowed: []string{"10"}}},
			})
		case "/api/internal/ignore":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(http.StatusConflict)
			if body["reason"] == "interrupted" {
				_ = json.NewEncoder(w).Encode(map[string]string{"error": `inbox item "item-hidden" was interrupted`})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "stale_revision: expected 9, current revision is 10"})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	invalid := runReplyCommand([]string{"--config", cfgPath, "--quote", "--message-id", "missing", "--stdin"}, strings.NewReader("引用"), io.Discard)
	if invalid == nil || invalid.Error() != "invalid_message_id" {
		t.Fatalf("invalid message error = %v", invalid)
	}
	stale := runReplyCommand([]string{"--config", cfgPath, "--stdin"}, strings.NewReader("最终结果"), io.Discard)
	if stale == nil || stale.Error() != "stale_turn" {
		t.Fatalf("stale turn error = %v", stale)
	}
	var actOut bytes.Buffer
	plan := `{"actions":[{"ref":"final","type":"reply","content":"结果"}]}`
	staleAct := runActCommand([]string{"--config", cfgPath, "--stdin"}, strings.NewReader(plan), &actOut)
	if staleAct == nil || staleAct.Error() != "stale_turn" {
		t.Fatalf("stale act error = %v", staleAct)
	}
	if got := actOut.String(); got != "" {
		t.Fatalf("implicit stale act produced model-visible output: %q", got)
	}
	ignoredStale := runIgnoreCommand([]string{"--config", cfgPath, "stale"}, io.Discard)
	if ignoredStale == nil || ignoredStale.Error() != "stale_turn" {
		t.Fatalf("stale ignore error = %v", ignoredStale)
	}
	ignoredInterrupted := runIgnoreCommand([]string{"--config", cfgPath, "interrupted"}, io.Discard)
	if ignoredInterrupted == nil || ignoredInterrupted.Error() != "turn_interrupted" {
		t.Fatalf("interrupted ignore error = %v", ignoredInterrupted)
	}
	for _, err := range []error{invalid, stale, ignoredStale, ignoredInterrupted} {
		if strings.Contains(err.Error(), "item-hidden") || strings.Contains(err.Error(), "revision") || strings.ContainsAny(err.Error(), "910") {
			t.Fatalf("implicit error leaked internal turn keys: %q", err)
		}
	}
}

func TestStaleReplyAndActExitSilently(t *testing.T) {
	if mode := os.Getenv("CC_STAND_STALE_CONTROL_HELPER"); mode != "" {
		args := []string{"--config", os.Getenv("CC_STAND_STALE_CONTROL_CONFIG"), "--stdin"}
		switch mode {
		case "reply":
			runReply(args)
		case "act":
			runAct(args)
		}
		return
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/proxy/context":
			_ = json.NewEncoder(w).Encode(map[string]any{"item_id": "item-hidden", "revision": 9, "turn_capability": "cap-hidden"})
		case "/api/internal/reply":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "stale_revision: expected 9, current revision is 10"})
		case "/api/internal/act":
			_ = json.NewEncoder(w).Encode(bridge.ActionPlanResult{
				Status: "plan_rejected", CurrentRevision: 10,
				Errors: []bridge.ActionPlanProblem{{Path: "revision", Reason: "stale_revision"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	for _, tc := range []struct {
		name  string
		stdin string
	}{
		{name: "reply", stdin: "最终结果"},
		{name: "act", stdin: `{"actions":[{"ref":"final","type":"reply","content":"最终结果"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestStaleReplyAndActExitSilently$")
			cmd.Env = append(os.Environ(),
				"CC_STAND_STALE_CONTROL_HELPER="+tc.name,
				"CC_STAND_STALE_CONTROL_CONFIG="+cfgPath,
				bridge.ProxySubscriptionEnv+"=sub-direct",
			)
			cmd.Stdin = strings.NewReader(tc.stdin)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			exitErr, ok := err.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != staleTurnControlExitCode {
				t.Fatalf("stale %s exit = %v, stdout=%q stderr=%q", tc.name, err, stdout.String(), stderr.String())
			}
			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf("stale %s leaked output: stdout=%q stderr=%q", tc.name, stdout.String(), stderr.String())
			}
		})
	}
}

func TestImplicitExecutionErrorsRedactTurnIdentity(t *testing.T) {
	const itemID = "sub-hidden-rdeadbeef-secret"
	if got := sanitizeImplicitExecutionError(fmt.Errorf("inbox item %q has a committed action plan", itemID), itemID); strings.Contains(got.Error(), itemID) || !strings.Contains(got.Error(), "current turn") {
		t.Fatalf("sanitized execution error = %q", got)
	}
	if got := sanitizeImplicitExecutionError(fmt.Errorf("stale execution revision: got 2, current 3"), itemID); got.Error() != "stale_turn" {
		t.Fatalf("stale execution error = %q", got)
	}
}

func TestImplicitProxyCurrentTurnUtilityCommands(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-direct")
	type request struct {
		Path string
		Body map[string]any
	}
	var got []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			_ = json.NewEncoder(w).Encode(map[string]any{"item_id": "item-hidden", "revision": 4, "turn_capability": "cap-hidden"})
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		got = append(got, request{Path: r.URL.Path, Body: body})
		switch r.URL.Path {
		case "/api/internal/rich/list", "/api/internal/rich/read":
			_ = json.NewEncoder(w).Encode(map[string]string{"content": "ok"})
		case "/api/internal/todo/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "items": []any{}})
		case "/api/internal/todo/get":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "item": map[string]any{"id": "task-1"}})
		case "/api/internal/recall/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"actions": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	_ = captureStdout(t, func() { runIgnore([]string{"--config", cfgPath, "无需更多动作"}) })
	_ = captureStdout(t, func() { runReact([]string{"--config", cfgPath, "--message-id", "m-2", "赞"}) })
	_ = captureStdout(t, func() { runReactText([]string{"--config", cfgPath, "--message-id", "m-2", "这是秘密🤭"}) })
	_ = captureStdout(t, func() { runUnreact([]string{"--config", cfgPath, "--message-id", "m-2", "赞"}) })
	_ = captureStdout(t, func() { runRich([]string{"list", "--config", cfgPath}) })
	_ = captureStdout(t, func() { runRich([]string{"read", "--config", cfgPath, "doc-1"}) })
	if err := runTodoCommand([]string{"list", "--config", cfgPath, "--status", "open"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runTodoCommand([]string{"get", "--config", cfgPath, "--task-id", "task-1"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runRecallCommand([]string{"list", "--config", cfgPath}, io.Discard); err != nil {
		t.Fatal(err)
	}

	wantPaths := []string{
		"/api/internal/ignore", "/api/internal/react", "/api/internal/react-text", "/api/internal/unreact",
		"/api/internal/rich/list", "/api/internal/rich/read", "/api/internal/todo/list", "/api/internal/todo/get",
		"/api/internal/recall/list",
	}
	if len(got) != len(wantPaths) {
		t.Fatalf("requests = %#v", got)
	}
	for i, want := range wantPaths {
		if got[i].Path != want || got[i].Body["item_id"] != "item-hidden" {
			t.Fatalf("request[%d] = %#v, want path=%s hidden item", i, got[i], want)
		}
	}
	if got[0].Body["reason"] != "无需更多动作" || got[0].Body["revision"] != float64(4) || got[0].Body["implicit_turn"] != true ||
		got[1].Body["message_id"] != "m-2" || got[1].Body["revision"] != float64(4) || got[1].Body["implicit_turn"] != true ||
		got[2].Body["revision"] != float64(4) || got[2].Body["implicit_turn"] != true ||
		got[3].Body["revision"] != float64(4) || got[3].Body["implicit_turn"] != true ||
		got[4].Body["implicit_turn"] != true || got[5].Body["handle"] != "doc-1" || got[7].Body["task_id"] != "task-1" ||
		got[8].Body["implicit_turn"] != true {
		t.Fatalf("implicit utility bodies = %#v", got)
	}
}

func TestImplicitUtilityExecutionErrorsAreActionableWithoutTurnIdentity(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-secret")
	const (
		secretItem     = "item-secret-918273"
		secretRevision = int64(918273)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			_ = json.NewEncoder(w).Encode(map[string]any{"item_id": secretItem, "revision": secretRevision, "turn_capability": "cap-hidden"})
			return
		}
		http.Error(w, fmt.Sprintf("item_id=%s revision=%d unavailable", secretItem, secretRevision), http.StatusConflict)
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	tests := []struct {
		name string
		run  func(io.Writer) error
	}{
		{name: "react", run: func(out io.Writer) error {
			return runEmojiCommand([]string{"--config", cfgPath, "--message-id", "m-1", "赞"}, false, out)
		}},
		{name: "unreact", run: func(out io.Writer) error {
			return runEmojiCommand([]string{"--config", cfgPath, "--message-id", "m-1", "赞"}, true, out)
		}},
		{name: "react_text", run: func(out io.Writer) error {
			return runReactTextCommand([]string{"--config", cfgPath, "--message-id", "m-1", "收到👌"}, out)
		}},
		{name: "rich_list_text", run: func(out io.Writer) error {
			return runRichListCommand([]string{"--config", cfgPath}, out)
		}},
		{name: "rich_list_json", run: func(out io.Writer) error {
			return runRichListCommand([]string{"--config", cfgPath, "--format", "json"}, out)
		}},
		{name: "rich_read", run: func(out io.Writer) error {
			return runRichReadCommand([]string{"--config", cfgPath, "doc-1"}, out)
		}},
		{name: "todo_list", run: func(out io.Writer) error {
			return runTodoCommand([]string{"list", "--config", cfgPath}, out)
		}},
		{name: "todo_get", run: func(out io.Writer) error {
			return runTodoCommand([]string{"get", "--config", cfgPath, "--task-id", "task-1"}, out)
		}},
		{name: "recall_list", run: func(out io.Writer) error {
			return runRecallCommand([]string{"list", "--config", cfgPath}, out)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			err := tc.run(&stdout)
			if err == nil {
				t.Fatal("implicit command unexpectedly succeeded")
			}
			visible := strings.ToLower(stdout.String() + "\n" + err.Error())
			for _, forbidden := range []string{strings.ToLower(secretItem), "item_id", "revision", "918273"} {
				if strings.Contains(visible, forbidden) {
					t.Fatalf("implicit output leaked %q: %q", forbidden, visible)
				}
			}
			if err.Error() != "implicit_turn_operation_failed: the operation could not be completed; inspect current state before retrying" {
				t.Fatalf("implicit error = %q", err)
			}
		})
	}
}

func TestImplicitReplyClassifiesContextFailuresWithoutSensitiveDetails(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-secret")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "cap-secret")
	tests := []struct {
		name        string
		serverError string
		want        string
	}{
		{
			name:        "missing context",
			serverError: `turn_context_unavailable: item_id=item-secret`,
			want:        "implicit_turn_context_missing: no active subscription turn is available; wait for a current Proxy turn",
		},
		{
			name:        "expired context",
			serverError: `stale_turn: capability=cap-secret item_id=item-secret`,
			want:        "implicit_turn_context_expired: this implicit turn is no longer current; stop and wait for fresh context",
		},
		{
			name:        "forbidden context",
			serverError: `turn_context_forbidden: item_id=item-secret capability=cap-secret`,
			want:        "implicit_turn_forbidden: this turn cannot use subscription reply or action tools",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/internal/proxy/context" {
					t.Fatalf("unexpected path %q", r.URL.Path)
				}
				http.Error(w, tc.serverError, http.StatusInternalServerError)
			}))
			defer srv.Close()
			cfgPath := writeExecuteTestConfig(t, srv.URL)

			err := runReplyCommand([]string{"--config", cfgPath, "--stdin"}, strings.NewReader("安全回复"), io.Discard)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("implicit context error = %v, want %q", err, tc.want)
			}
			visible := strings.ToLower(err.Error())
			for _, forbidden := range []string{"item-secret", "item_id", "cap-secret", "capability"} {
				if strings.Contains(visible, forbidden) {
					t.Fatalf("implicit context error leaked %q: %q", forbidden, visible)
				}
			}
		})
	}
}

func TestImplicitReplyAndActClassifyExecutionFailuresWithoutSensitiveDetails(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-secret")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "cap-secret")
	tests := []struct {
		name        string
		endpoint    string
		serverError string
		want        string
		run         func(string) error
	}{
		{
			name:        "reply operation failed",
			endpoint:    "/api/internal/reply",
			serverError: `execute action action-secret: credential=secret-value`,
			want:        "implicit_turn_operation_failed: the operation could not be completed; inspect current state before retrying",
			run: func(configPath string) error {
				return runReplyCommand([]string{"--config", configPath, "--stdin"}, strings.NewReader("安全回复"), io.Discard)
			},
		},
		{
			name:        "act delivery unknown",
			endpoint:    "/api/internal/act",
			serverError: `action action-secret may have completed but sent state could not be persisted`,
			want:        "implicit_turn_delivery_unknown: delivery may have completed; do not retry until the user verifies the external result",
			run: func(configPath string) error {
				plan := `{"actions":[{"ref":"reply","type":"reply","content":"安全回复"}]}`
				return runActCommand([]string{"--config", configPath, "--stdin"}, strings.NewReader(plan), io.Discard)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/internal/proxy/context":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"item_id":         "item-secret",
						"revision":        7,
						"turn_capability": "cap-secret",
					})
				case tc.endpoint:
					http.Error(w, tc.serverError, http.StatusInternalServerError)
				default:
					t.Fatalf("unexpected path %q", r.URL.Path)
				}
			}))
			defer srv.Close()
			cfgPath := writeExecuteTestConfig(t, srv.URL)

			err := tc.run(cfgPath)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("implicit execution error = %v, want %q", err, tc.want)
			}
			visible := strings.ToLower(err.Error())
			for _, forbidden := range []string{"item-secret", "action-secret", "cap-secret", "secret-value", "credential"} {
				if strings.Contains(visible, forbidden) {
					t.Fatalf("implicit execution error leaked %q: %q", forbidden, visible)
				}
			}
		})
	}
}

func TestImplicitReactionStaleErrorIsModelSafe(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-stale")
	const secretItem = "stale-secret-item-482731"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			_ = json.NewEncoder(w).Encode(map[string]any{"item_id": secretItem, "revision": 482731, "turn_capability": "cap-hidden"})
			return
		}
		http.Error(w, "stale_revision: item "+secretItem+" current revision is 482732", http.StatusConflict)
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)
	var stdout bytes.Buffer
	err := runEmojiCommand([]string{"--config", cfgPath, "--message-id", "m-1", "赞"}, false, &stdout)
	if err == nil || err.Error() != "stale_turn" {
		t.Fatalf("implicit stale reaction error = %v", err)
	}
	visible := strings.ToLower(stdout.String() + err.Error())
	for _, forbidden := range []string{secretItem, "482731", "482732", "revision", "item"} {
		if strings.Contains(visible, forbidden) {
			t.Fatalf("implicit stale reaction leaked %q: %q", forbidden, visible)
		}
	}
}

func TestImplicitReactionsRequireMessageID(t *testing.T) {
	if err := requireImplicitReactionMessageID(""); err == nil || !strings.Contains(err.Error(), "--message-id") {
		t.Fatalf("empty implicit reaction message id error = %v", err)
	}
	if err := requireImplicitReactionMessageID("m-2"); err != nil {
		t.Fatalf("stable implicit reaction message id rejected: %v", err)
	}
}

func TestCurrentTurnCommandsKeepExplicitItemAlias(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	type request struct {
		Path string
		Body map[string]any
	}
	var got []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			t.Fatal("explicit --item unexpectedly resolved implicit proxy context")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		got = append(got, request{Path: r.URL.Path, Body: body})
		switch r.URL.Path {
		case "/api/internal/rich/list", "/api/internal/rich/read":
			_ = json.NewEncoder(w).Encode(map[string]string{"content": "ok"})
		case "/api/internal/todo/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "items": []any{}})
		case "/api/internal/todo/get":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "item": map[string]any{"id": "task-1"}})
		case "/api/internal/act":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "sent", "current_revision": 1})
		default:
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "sent"})
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)
	const itemID = "item-explicit"

	if err := runReplyCommand([]string{"--config", cfgPath, "--item", itemID, "--stdin"}, strings.NewReader("回复"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runReplyCommand([]string{"--config", cfgPath, "--item", itemID, "--continue", "--stdin"}, strings.NewReader("进度"), io.Discard); err != nil {
		t.Fatal(err)
	}
	plan := `{"revision":1,"actions":[{"ref":"reply","type":"reply","content":"完成"}]}`
	if err := runActCommand([]string{"--config", cfgPath, "--item", itemID, "--stdin"}, strings.NewReader(plan), io.Discard); err != nil {
		t.Fatal(err)
	}
	_ = captureStdout(t, func() { runIgnore([]string{"--config", cfgPath, "--item", itemID, "无需动作"}) })
	_ = captureStdout(t, func() { runReact([]string{"--config", cfgPath, "--item", itemID, "--message-id", "m-1", "赞"}) })
	_ = captureStdout(t, func() {
		runReactText([]string{"--config", cfgPath, "--item", itemID, "--message-id", "m-1", "收到👌"})
	})
	_ = captureStdout(t, func() { runUnreact([]string{"--config", cfgPath, "--item", itemID, "--message-id", "m-1", "赞"}) })
	_ = captureStdout(t, func() { runRich([]string{"list", "--config", cfgPath, "--item", itemID}) })
	_ = captureStdout(t, func() { runRich([]string{"read", "--config", cfgPath, "--item", itemID, "doc-1"}) })
	if err := runTodoCommand([]string{"list", "--config", cfgPath, "--item", itemID}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runTodoCommand([]string{"get", "--config", cfgPath, "--item", itemID, "--task-id", "task-1"}, io.Discard); err != nil {
		t.Fatal(err)
	}

	if len(got) != 11 {
		t.Fatalf("requests = %#v", got)
	}
	for index, req := range got {
		if req.Body["item_id"] != itemID {
			t.Fatalf("request[%d] = %#v, want explicit item", index, req)
		}
	}
	if got[1].Body["continue_turn"] != true {
		t.Fatalf("explicit continuation body = %#v", got[1].Body)
	}
}

func TestProxyContextDisambiguatesIgnoreAndKeepsExplicitAliases(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-direct")
	var bodies []map[string]any
	contextCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			contextCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"item_id": "active-item", "revision": 7, "turn_capability": "cap-hidden"})
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	if err := runReplyCommand([]string{"--config", cfgPath, "legacy-item", "显式回复"}, strings.NewReader(""), io.Discard); err != nil {
		t.Fatal(err)
	}
	_ = captureStdout(t, func() { runIgnore([]string{"--config", cfgPath, "legacy-item", "显式忽略"}) })
	generatedItemID := "sub-direct-rabc123-def456"
	_ = captureStdout(t, func() { runIgnore([]string{"--config", cfgPath, "--item", generatedItemID}) })
	_ = captureStdout(t, func() { runIgnore([]string{"--config", cfgPath, "--item", "legacy-custom-item"}) })
	_ = captureStdout(t, func() { runIgnore([]string{"--config", cfgPath, "legacy-custom-item"}) })

	t.Setenv(bridge.ProxySubscriptionEnv, "")
	_ = captureStdout(t, func() { runIgnore([]string{"--config", cfgPath, "legacy-external-item", "外部显式忽略"}) })

	if contextCalls != 2 {
		t.Fatalf("implicit reasons resolved context %d times, want 2", contextCalls)
	}
	if len(bodies) != 6 || bodies[0]["item_id"] != "legacy-item" || bodies[0]["content"] != "显式回复" ||
		bodies[1]["item_id"] != "active-item" || bodies[1]["reason"] != "legacy-item 显式忽略" || bodies[1]["revision"] != float64(7) ||
		bodies[2]["item_id"] != generatedItemID || bodies[2]["reason"] != "" ||
		bodies[3]["item_id"] != "legacy-custom-item" || bodies[3]["reason"] != "" ||
		bodies[4]["item_id"] != "active-item" || bodies[4]["reason"] != "legacy-custom-item" || bodies[4]["revision"] != float64(7) ||
		bodies[5]["item_id"] != "legacy-external-item" || bodies[5]["reason"] != "外部显式忽略" {
		t.Fatalf("legacy positional bodies = %#v", bodies)
	}
}

func TestImplicitIgnoreFailsClosedWhenContextResolutionFails(t *testing.T) {
	if os.Getenv("CC_STAND_IGNORE_CONTEXT_HELPER") == "1" {
		runIgnore([]string{"--config", os.Getenv("CC_STAND_IGNORE_CONTEXT_CONFIG"), "looks-like-existing-item"})
		return
	}
	var ignoreCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/internal/proxy/context" {
			http.Error(w, "turn_context_unavailable", http.StatusInternalServerError)
			return
		}
		if r.URL.Path == "/api/internal/ignore" {
			ignoreCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ignored"})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)
	cmd := exec.Command(os.Args[0], "-test.run=^TestImplicitIgnoreFailsClosedWhenContextResolutionFails$")
	cmd.Env = append(os.Environ(),
		"CC_STAND_IGNORE_CONTEXT_HELPER=1",
		"CC_STAND_IGNORE_CONTEXT_CONFIG="+cfgPath,
		bridge.ProxySubscriptionEnv+"=sub-direct",
	)
	output, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "implicit_turn_context_missing") || strings.Contains(string(output), "server error (500)") {
		t.Fatalf("helper = %v, output=%s", err, output)
	}
	if ignoreCalls.Load() != 0 {
		t.Fatalf("context failure reached ignore endpoint %d times", ignoreCalls.Load())
	}
}

func TestRunTodoCommandsUseReadOnlyInternalAPI(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/api/internal/todo/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "items": []map[string]any{{"id": "task-1", "title": "提交周报"}}})
		case "/api/internal/todo/get":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "item": map[string]any{"id": "task-1", "title": "提交周报"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	var out bytes.Buffer
	if err := runTodoCommand([]string{"list", "-config", cfgPath, "-item-id", "item-1", "-status", "open"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := runTodoCommand([]string{"get", "-config", cfgPath, "-item-id", "item-1", "-task-id", "task-1"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "/api/internal/todo/list,/api/internal/todo/get" || !strings.Contains(out.String(), "task-1") {
		t.Fatalf("paths=%v stdout=%q", paths, out.String())
	}
}

func TestTodoListUsageShowsImplicitItemAsOptional(t *testing.T) {
	err := runTodoCommand([]string{"list", "unexpected"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "todo list [--item-id <item_id>]") {
		t.Fatalf("todo list usage error = %v", err)
	}
}

func TestReactPostsExplicitMessageID(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/react" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "reacted"})
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	_ = captureStdout(t, func() {
		runReact([]string{"-config", cfgPath, "-message-id", "m-2", "item-reaction", "赞"})
	})
	if got["item_id"] != "item-reaction" || got["message_id"] != "m-2" || got["emoji"] != "赞" {
		t.Fatalf("react body = %#v", got)
	}
}

func TestExecuteForegroundStreamsEventsAndReportsResult(t *testing.T) {
	t.Setenv("CC_STAND_PROXY_SUBSCRIPTION_ID", "sub-proxy")
	agentType := "cc-stand-execute-foreground-test"
	agent := &executeTestAgent{}
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})

	var mu sync.Mutex
	var gotEvents []map[string]any
	var gotResult map[string]any
	var gotStart map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/start":
			if err := json.NewDecoder(r.Body).Decode(&gotStart); err != nil {
				t.Errorf("decode start: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id":                  "item-1",
				"exec_id":                  "exec-test-123",
				"name":                     "发布生产环境",
				"status":                   "started",
				"prompt":                   "执行 bridge 测试",
				"prompt_delivery_contract": "claude-contract-test-v1",
				"agent": map[string]any{
					"type": agentType,
				},
			})
		case "/api/internal/execute/event":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode event: %v", err)
			}
			mu.Lock()
			gotEvents = append(gotEvents, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/api/internal/execute/result":
			if err := json.NewDecoder(r.Body).Decode(&gotResult); err != nil {
				t.Errorf("decode result: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	var out bytes.Buffer

	if err := executeForeground(context.Background(), cfgPath, "item-1", "跑 bridge 测试", &out, executeCLIOptions{Revision: 7}); err != nil {
		t.Fatalf("executeForeground: %v", err)
	}

	stdout := out.String()
	if !bytes.Contains([]byte(stdout), []byte("Bash")) {
		t.Fatalf("stdout missing tool event: %s", stdout)
	}
	if !bytes.Contains([]byte(stdout), []byte("正在执行 bridge 测试")) {
		t.Fatalf("stdout missing text event: %s", stdout)
	}
	if !bytes.Contains([]byte(stdout), []byte("bridge 测试通过")) {
		t.Fatalf("stdout missing result: %s", stdout)
	}

	mu.Lock()
	eventCount := len(gotEvents)
	mu.Unlock()
	if eventCount < 3 {
		t.Fatalf("expected events reported to server, got %d", eventCount)
	}
	for _, event := range gotEvents {
		if event["exec_id"] != "exec-test-123" || event["prompt_delivery_contract"] != "claude-contract-test-v1" {
			t.Fatalf("event callback lost execution contract fence: %#v", event)
		}
	}
	if gotResult["item_id"] != "item-1" || gotResult["result"] != "bridge 测试通过" {
		t.Fatalf("unexpected result callback: %#v", gotResult)
	}
	if gotResult["prompt_delivery_contract"] != "claude-contract-test-v1" {
		t.Fatalf("result callback lost prompt contract fence: %#v", gotResult)
	}
	if gotStart["revision"] != float64(7) {
		t.Fatalf("execute start revision = %#v, want 7", gotStart["revision"])
	}
	if gotStart["proxy_subscription_id"] != "sub-proxy" {
		t.Fatalf("execute start proxy_subscription_id = %#v, want sub-proxy", gotStart["proxy_subscription_id"])
	}
	if agent.session == nil {
		t.Fatal("execution agent did not create a session")
	}
	if agent.session.name != "发布生产环境" {
		t.Fatalf("execution session name = %q, want execution task name", agent.session.name)
	}
}

func TestResolveExecuteItemIDWithExplicitItemUsesResolveEndpoint(t *testing.T) {
	t.Setenv("CC_STAND_PROXY_SUBSCRIPTION_ID", "sub-proxy")
	var request map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/execute/resolve" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode resolve request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"item_id": "item-resolved"})
	}))
	defer srv.Close()

	got, err := resolveExecuteItemID(writeExecuteTestConfig(t, srv.URL), "item-explicit")
	if err != nil {
		t.Fatal(err)
	}
	if got != "item-resolved" {
		t.Fatalf("resolved item = %q, want item-resolved", got)
	}
	if request["item_id"] != "item-explicit" || request["proxy_subscription_id"] != "sub-proxy" {
		t.Fatalf("resolve request = %#v", request)
	}
}

func TestImplicitExecuteCarriesCurrentTurnCapabilityToStart(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-proxy")
	var startBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/proxy/context":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id":         "item-current",
				"revision":        7,
				"turn_capability": "cap-current",
			})
		case "/api/internal/execute/start":
			if got := r.Header.Get(bridge.ProxyTurnCapabilityHeader); got != "cap-current" {
				t.Fatalf("execute start capability header = %q, want cap-current", got)
			}
			if err := json.NewDecoder(r.Body).Decode(&startBody); err != nil {
				t.Fatal(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id": "item-current",
				"exec_id": "exec-current",
				"status":  "started",
				"prompt":  "run",
				"agent":   map[string]any{"type": "test"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	configPath := writeExecuteTestConfig(t, srv.URL)
	itemID, err := resolveExecuteItemID(configPath, "")
	if err != nil {
		t.Fatal(err)
	}
	var start executeStartResponse
	if err := requestExecuteStart(configPath, itemID, "run", executeCLIOptions{}, &start); err != nil {
		t.Fatal(err)
	}
	if itemID != "item-current" || startBody["proxy_subscription_id"] != "sub-proxy" {
		t.Fatalf("implicit execute binding = item:%q body:%#v", itemID, startBody)
	}
}

func TestLegacyExecutePositionalTargetAcceptsCurrentGeneratedItemID(t *testing.T) {
	itemID := "sub-direct-r2zzzzzzzz-m42"
	gotItemID, taskArgs := resolveExecuteCLIArgs("", []string{itemID, "执行任务"}, false)

	if gotItemID != itemID || strings.Join(taskArgs, " ") != "执行任务" {
		t.Fatalf("legacy execute args = item %q, task %q", gotItemID, strings.Join(taskArgs, " "))
	}
}

func TestImplicitExecutePreservesUnquotedMultiwordTask(t *testing.T) {
	gotItemID, taskArgs := resolveExecuteCLIArgs("", []string{"排查", "登录", "失败"}, true)

	if gotItemID != "" || strings.Join(taskArgs, " ") != "排查 登录 失败" {
		t.Fatalf("implicit execute args = item %q, task %q", gotItemID, strings.Join(taskArgs, " "))
	}
}

func TestExecuteForegroundInjectsProgressIdentity(t *testing.T) {
	agentType := "cc-stand-execute-progress-env-test"
	var gotEnv []string
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &envRecordingExecuteAgent{setEnv: func(env []string) { gotEnv = env }}, nil
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/start":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id": "item-progress", "exec_id": "exec-progress", "session_id": "session-progress", "history_capability": "synthetic-read-grant",
				"status": "started", "prompt": "执行任务", "agent": map[string]any{"type": agentType},
			})
		case "/api/internal/execute/event", "/api/internal/execute/result":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)
	if err := executeForeground(context.Background(), cfgPath, "item-progress", "run", io.Discard); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(gotEnv, "\n")
	for _, want := range []string{
		bridge.ProxySubscriptionEnv,
		"CC_STAND_CONFIG=" + cfgPath,
		"CC_STAND_EXEC_ITEM_ID=item-progress",
		"CC_STAND_EXEC_ID=exec-progress",
		"CC_STAND_EXEC_SESSION_ID=session-progress",
		bridge.ExecHistoryCapabilityEnv + "=synthetic-read-grant",
		"CC_STAND_BIN=",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("session env missing %q: %v", want, gotEnv)
		}
	}
}

func TestRunProgressUsesInjectedExecutionIdentity(t *testing.T) {
	var got bridge.ExternalExecuteProgressRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/execute/progress" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode progress request: %v", err)
			return
		}
		_ = json.NewEncoder(w).Encode(bridge.ExternalExecuteProgressResult{
			Status: "accepted", CurrentSequence: 2, RoundID: "progress-round",
		})
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)
	t.Setenv("CC_STAND_EXEC_ITEM_ID", "item-progress")
	t.Setenv("CC_STAND_EXEC_ID", "exec-progress")
	t.Setenv("CC_STAND_EXEC_SESSION_ID", "session-progress")
	stdout := captureStdout(t, func() {
		runProgress([]string{
			"--config", cfgPath, "--kind", "input_required",
			"--summary", "请确认目标环境",
		})
	})
	if got.ItemID != "item-progress" || got.ExecID != "exec-progress" || got.SessionID != "session-progress" ||
		got.Sequence != 0 || got.Kind != bridge.ExecutionProgressInputRequired || got.Summary != "请确认目标环境" {
		t.Fatalf("progress request = %+v", got)
	}
	if !strings.Contains(stdout, `"status":"accepted"`) || !strings.Contains(stdout, `"round_id":"progress-round"`) {
		t.Fatalf("progress stdout = %q", stdout)
	}
}

func TestExecuteForegroundRetriesExactSuccessCallback(t *testing.T) {
	agentType := "cc-stand-execute-terminal-retry-test"
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &executeTestAgent{}, nil
	})
	var callbacks []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/start":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id": "item-retry", "exec_id": "exec-retry", "prompt": "run",
				"agent": map[string]any{"type": agentType},
			})
		case "/api/internal/execute/event":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/api/internal/execute/result":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			callbacks = append(callbacks, body)
			if len(callbacks) < 3 {
				http.Error(w, "temporary persistence failure", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if err := executeForeground(context.Background(), writeExecuteTestConfig(t, srv.URL), "item-retry", "run", io.Discard); err != nil {
		t.Fatalf("executeForeground: %v", err)
	}
	if len(callbacks) != 3 {
		t.Fatalf("terminal callback attempts = %d, want 3", len(callbacks))
	}
	for _, callback := range callbacks {
		if callback["result"] != "bridge 测试通过" || callback["error"] != "" {
			t.Fatalf("callback changed across retry: %#v", callbacks)
		}
	}
}

func TestExecuteForegroundRenewsLeaseUntilTerminalIsDurable(t *testing.T) {
	agentType := "cc-stand-execute-terminal-lease-test"
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &executeTestAgent{}, nil
	})
	originalInterval := executionLeaseRenewInterval
	executionLeaseRenewInterval = 10 * time.Millisecond
	defer func() { executionLeaseRenewInterval = originalInterval }()
	var processCalls atomic.Int64
	var resultCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/process":
			var registration struct {
				DeadlineAt time.Time `json:"deadline_at"`
			}
			if err := json.NewDecoder(r.Body).Decode(&registration); err != nil {
				t.Error(err)
			}
			if !registration.DeadlineAt.IsZero() {
				t.Error("unbounded task registered an artificial deadline")
			}
			processCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/api/internal/execute/event":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/api/internal/execute/result":
			if resultCalls.Add(1) < 3 {
				http.Error(w, "temporary persistence failure", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	start := executeStartResponse{
		ItemID: "item-terminal-lease", ExecID: "exec-terminal-lease", Prompt: "run",
		Agent: dingconfig.AgentConfig{Type: agentType, Options: map[string]any{"timeout_mins": 0.00001}},
	}
	if err := executeForeground(context.Background(), writeExecuteTestConfig(t, srv.URL), start.ItemID, "run", io.Discard, executeCLIOptions{
		PreparedStart: &start, SelfRegister: true,
	}); err != nil {
		t.Fatal(err)
	}
	if resultCalls.Load() != 3 {
		t.Fatalf("terminal callback attempts = %d, want 3", resultCalls.Load())
	}
	if processCalls.Load() <= 1 {
		t.Fatalf("process lease calls = %d, want renewal during terminal persistence retry", processCalls.Load())
	}
}

func TestExecuteForegroundUsesPersistedExternalSessionTransport(t *testing.T) {
	agentType := "cc-stand-execute-external-transport-test"
	agent := &routedExecuteAgent{}
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})
	var terminal map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/event":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/api/internal/execute/result":
			if err := json.NewDecoder(r.Body).Decode(&terminal); err != nil {
				t.Fatal(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	start := executeStartResponse{
		ItemID: "item-external-transport", ExecID: "exec-external-transport", Prompt: "continue",
		Agent: dingconfig.AgentConfig{Type: agentType}, ResumeID: "provider-thread-1",
		ProviderTransport: "desktop-ipc-test", DeadlineAt: time.Now().Add(time.Minute),
	}
	if err := executeForeground(context.Background(), writeExecuteTestConfig(t, srv.URL), start.ItemID, "continue", io.Discard, executeCLIOptions{
		PreparedStart: &start,
	}); err != nil {
		t.Fatal(err)
	}
	if agent.normalStarts != 0 || agent.externalStarts != 1 || agent.sessionID != start.ResumeID || agent.transport != start.ProviderTransport {
		t.Fatalf("external start routing = %#v", agent)
	}
	if terminal["agent_session_id"] != start.ResumeID || terminal["result"] != "bridge 测试通过" {
		t.Fatalf("terminal callback = %#v", terminal)
	}
}

func TestExecuteForegroundRetriesExactErrorCallback(t *testing.T) {
	agentType := "cc-stand-execute-error-terminal-retry-test"
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &errorExecuteAgent{}, nil
	})
	var callbacks []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/start":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id": "item-error-retry", "exec_id": "exec-error-retry", "prompt": "run",
				"prompt_delivery_contract": "error-contract-v1",
				"agent":                    map[string]any{"type": agentType},
			})
		case "/api/internal/execute/event":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/api/internal/execute/result":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			callbacks = append(callbacks, body)
			if len(callbacks) == 1 {
				http.Error(w, "temporary persistence failure", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	err := executeForeground(context.Background(), writeExecuteTestConfig(t, srv.URL), "item-error-retry", "run", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "agent failed") {
		t.Fatalf("executeForeground error = %v", err)
	}
	if len(callbacks) != 2 {
		t.Fatalf("terminal callback attempts = %d, want 2", len(callbacks))
	}
	for _, callback := range callbacks {
		if callback["error"] != "agent failed" || callback["result"] != "" || callback["prompt_delivery_contract"] != "error-contract-v1" {
			t.Fatalf("callback changed across retry: %#v", callbacks)
		}
	}
}

func TestPreparedDetachedExecutionRegistersLeaseBeforeAgentStart(t *testing.T) {
	agentType := "cc-stand-execute-self-register-test"
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &executeTestAgent{}, nil
	})
	var order []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/process":
			order = append(order, "process")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/api/internal/execute/event":
			order = append(order, "event")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/api/internal/execute/result":
			order = append(order, "result")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	start := executeStartResponse{
		ItemID: "item-self-register", ExecID: "exec-self-register", Prompt: "run",
		Agent: dingconfig.AgentConfig{Type: agentType}, DeadlineAt: time.Now().Add(time.Minute),
	}
	err := executeForeground(context.Background(), writeExecuteTestConfig(t, srv.URL), start.ItemID, "run", io.Discard, executeCLIOptions{
		PreparedStart: &start, SelfRegister: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(order) == 0 || order[0] != "process" || order[len(order)-1] != "result" {
		t.Fatalf("request order = %#v, want process registration before agent events and result", order)
	}
}

func TestDetachedExecutionStopsWhenBridgeClosesLease(t *testing.T) {
	agentType := "cc-stand-execute-lease-closed-test"
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &hangingExecuteAgent{}, nil
	})
	originalInterval := executionLeaseRenewInterval
	executionLeaseRenewInterval = 10 * time.Millisecond
	defer func() { executionLeaseRenewInterval = originalInterval }()
	registerCalls := 0
	var terminal map[string]string
	leaseLost := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/process":
			registerCalls++
			switch registerCalls {
			case 2:
				http.Error(w, "temporary bridge failure", http.StatusServiceUnavailable)
				return
			case 4:
				_ = json.NewEncoder(w).Encode(map[string]string{"status": "already_finished"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "/api/internal/execute/result":
			if err := json.NewDecoder(r.Body).Decode(&terminal); err != nil {
				t.Fatal(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	start := executeStartResponse{
		ItemID: "item-lease-closed", ExecID: "exec-lease-closed", Prompt: "hang",
		Agent: dingconfig.AgentConfig{Type: agentType}, DeadlineAt: time.Now().Add(time.Minute),
	}
	startedAt := time.Now()
	err := executeForeground(context.Background(), writeExecuteTestConfig(t, srv.URL), start.ItemID, "hang", io.Discard, executeCLIOptions{
		PreparedStart: &start,
		SelfRegister:  true,
		OnLeaseLost: func(cause error) {
			leaseLost <- cause
		},
	})
	if err == nil || !strings.Contains(err.Error(), "lease was closed") {
		t.Fatalf("executeForeground error = %v, want closed lease", err)
	}
	if time.Since(startedAt) > time.Second {
		t.Fatalf("closed lease did not stop execution promptly")
	}
	select {
	case cause := <-leaseLost:
		if cause == nil || !strings.Contains(cause.Error(), "lease was closed") {
			t.Fatalf("lease loss cause = %v, want bridge-closed lease", cause)
		}
	default:
		t.Fatal("closed lease did not trigger the process-level exit fence")
	}
	if registerCalls != 4 {
		t.Fatalf("process registration calls = %d, want transient failure recovery before bridge closure", registerCalls)
	}
	if terminal["error"] == "" || terminal["result"] != "" {
		t.Fatalf("terminal callback = %#v, want one failure terminal", terminal)
	}
}

func TestExecuteForegroundReportsStartFailure(t *testing.T) {
	var gotResult map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/start":
			http.Error(w, `{"error":"agent config \"codex\" not found"}`, http.StatusInternalServerError)
		case "/api/internal/execute/result":
			if err := json.NewDecoder(r.Body).Decode(&gotResult); err != nil {
				t.Errorf("decode result: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	var out bytes.Buffer
	err := executeForeground(context.Background(), cfgPath, "item-1", "跑 bridge 测试", &out)
	if err == nil {
		t.Fatal("expected executeForeground to fail")
	}
	if gotResult["item_id"] != "item-1" {
		t.Fatalf("result item_id = %v, want item-1; callback=%#v", gotResult["item_id"], gotResult)
	}
	if got, _ := gotResult["error"].(string); !strings.Contains(got, `agent config \"codex\" not found`) && !strings.Contains(got, `agent config "codex" not found`) {
		t.Fatalf("result error = %q, want missing codex config; callback=%#v", got, gotResult)
	}
}

func TestExecuteForegroundReportsAgentStartupFailureWithSessionMetadata(t *testing.T) {
	var gotResult map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/start":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id":        "item-1",
				"exec_id":        "exec-started-1",
				"session_id":     "session-started-1",
				"name":           "启动失败任务",
				"workspace":      "/tmp/cc-stand-state",
				"agent_work_dir": "/tmp/repo",
				"status":         "started",
				"prompt":         "执行 bridge 测试",
				"agent": map[string]any{
					"type": "missing-execute-agent-for-startup-failure",
				},
			})
		case "/api/internal/execute/result":
			if err := json.NewDecoder(r.Body).Decode(&gotResult); err != nil {
				t.Errorf("decode result: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	var out bytes.Buffer
	err := executeForeground(context.Background(), cfgPath, "item-1", "跑 bridge 测试", &out)
	if err == nil {
		t.Fatal("expected executeForeground to fail")
	}
	if gotResult["item_id"] != "item-1" || gotResult["exec_id"] != "exec-started-1" {
		t.Fatalf("result callback lost execution identity: %#v", gotResult)
	}
	if gotResult["workspace"] != "/tmp/cc-stand-state" || gotResult["session_id"] != "session-started-1" {
		t.Fatalf("result callback lost session metadata: %#v", gotResult)
	}
	if gotResult["agent_work_dir"] != "/tmp/repo" {
		t.Fatalf("result callback agent_work_dir = %v, want /tmp/repo; callback=%#v", gotResult["agent_work_dir"], gotResult)
	}
	if got, _ := gotResult["error"].(string); !strings.Contains(got, "missing-execute-agent-for-startup-failure") {
		t.Fatalf("result error = %q, want missing agent type; callback=%#v", got, gotResult)
	}
}

func TestExecuteForegroundTimesOutAndReportsFailure(t *testing.T) {
	agentType := "cc-stand-execute-timeout-test"
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &hangingExecuteAgent{}, nil
	})

	var gotResult map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/start":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id":                  "item-timeout",
				"exec_id":                  "exec-timeout",
				"status":                   "started",
				"prompt":                   "执行长任务",
				"prompt_delivery_contract": "timeout-contract-v1",
				"agent": map[string]any{
					"type": agentType,
				},
			})
		case "/api/internal/execute/result":
			if err := json.NewDecoder(r.Body).Decode(&gotResult); err != nil {
				t.Errorf("decode result: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	startedAt := time.Now()
	err := executeForeground(context.Background(), cfgPath, "item-timeout", "执行长任务", io.Discard, executeCLIOptions{Timeout: 40 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "execution timed out after 40ms") {
		t.Fatalf("executeForeground timeout error = %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed > time.Second {
		t.Fatalf("timeout returned after %v, want under 1s", elapsed)
	}
	if gotResult["item_id"] != "item-timeout" || gotResult["exec_id"] != "exec-timeout" {
		t.Fatalf("timeout callback lost identity: %#v", gotResult)
	}
	if got, _ := gotResult["error"].(string); !strings.Contains(got, "execution timed out after 40ms") {
		t.Fatalf("timeout callback error = %q; callback=%#v", got, gotResult)
	}
	if gotResult["prompt_delivery_contract"] != "timeout-contract-v1" {
		t.Fatalf("timeout callback lost prompt contract fence: %#v", gotResult)
	}
}

func TestExternalExecutionHasNoDefaultDeadline(t *testing.T) {
	for _, legacy := range []any{nil, 2, 0, -1, "invalid", []string{"bad"}} {
		got, err := externalExecutionTimeout(executeStartResponse{Agent: dingconfig.AgentConfig{Options: map[string]any{"timeout_mins": legacy}}}, 0)
		if err != nil || got != 0 {
			t.Fatalf("legacy %v: timeout=%v err=%v", legacy, got, err)
		}
	}
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := executionTaskContext(parent, 0)
	defer cancel()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("unbounded task has deadline")
	}
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
	cancelParent()
	if ctx.Err() != context.Canceled {
		t.Fatal("caller cancellation lost")
	}
}

func TestPostExecutionTerminalExtendsExpiredDeadline(t *testing.T) {
	var gotResult map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/execute/result" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotResult); err != nil {
			t.Fatalf("decode result: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	body := map[string]string{"item_id": "item-expired", "exec_id": "exec-expired", "result": "done"}
	if err := postExecutionTerminal(cfgPath, body, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("postExecutionTerminal with expired execution deadline: %v", err)
	}
	if gotResult["exec_id"] != "exec-expired" || gotResult["result"] != "done" {
		t.Fatalf("terminal callback = %#v", gotResult)
	}
}

func TestInterruptExecutionSessionUsesSessionScopedEndpoint(t *testing.T) {
	var gotPath string
	var gotSessionID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode interrupt request: %v", err)
		}
		gotSessionID = body["session_id"]
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "interrupted"})
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	data, err := interruptExecutionSession(cfgPath, "session-1")
	if err != nil {
		t.Fatalf("interruptExecutionSession: %v", err)
	}
	if gotPath != "/api/internal/execution/interrupt" {
		t.Fatalf("path = %q, want session-scoped interrupt endpoint", gotPath)
	}
	if gotSessionID != "session-1" {
		t.Fatalf("session_id = %q", gotSessionID)
	}
	if !bytes.Contains(data, []byte(`"status":"interrupted"`)) {
		t.Fatalf("response = %s", data)
	}
}

func TestRunRichListReadSearchBasicPaths(t *testing.T) {
	var got []struct {
		Path string
		Body map[string]any
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		got = append(got, struct {
			Path string
			Body map[string]any
		}{Path: r.URL.Path, Body: body})
		switch r.URL.Path {
		case "/api/internal/rich/list":
			_ = json.NewEncoder(w).Encode(map[string]string{"content": "handle=msg1_doc_1\n"})
		case "/api/internal/rich/read":
			_ = json.NewEncoder(w).Encode(map[string]string{"content": "正文\n"})
		case "/api/internal/rich/search":
			_ = json.NewEncoder(w).Encode(map[string]string{"content": "1. kind=doc title=\"方案\"\n"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	out := captureStdout(t, func() {
		runRich([]string{"list", "--config", cfgPath, "item-1"})
	})
	if !strings.Contains(out, "msg1_doc_1") {
		t.Fatalf("rich list stdout = %q", out)
	}
	out = captureStdout(t, func() {
		runRich([]string{"read", "--config", cfgPath, "--refresh", "--full", "item-1", "msg1_doc_1"})
	})
	if !strings.Contains(out, "正文") {
		t.Fatalf("rich read stdout = %q", out)
	}
	out = captureStdout(t, func() {
		runRich([]string{"search", "--config", cfgPath, "--limit", "5", "doc", "方案"})
	})
	if !strings.Contains(out, "方案") {
		t.Fatalf("rich search stdout = %q", out)
	}
	if len(got) != 3 {
		t.Fatalf("requests = %#v", got)
	}
	if got[0].Path != "/api/internal/rich/list" || got[0].Body["item_id"] != "item-1" {
		t.Fatalf("list request = %#v", got[0])
	}
	if got[1].Path != "/api/internal/rich/read" || got[1].Body["item_id"] != "item-1" || got[1].Body["handle"] != "msg1_doc_1" || got[1].Body["refresh"] != true || got[1].Body["full"] != true {
		t.Fatalf("read request = %#v", got[1])
	}
	if got[2].Path != "/api/internal/rich/search" || got[2].Body["kind"] != "doc" || got[2].Body["query"] != "方案" || got[2].Body["limit"] != float64(5) {
		t.Fatalf("search request = %#v", got[2])
	}
}

func TestRunRichSearchAcceptsFlagsAfterQuery(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/rich/search" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"items":  []map[string]string{{"kind": "minutes", "minutes_id": "minutes-1"}},
		})
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	out := captureStdout(t, func() {
		runRich([]string{"search", "minutes", "synthetic-project", "-format", "json", "--limit=3", "-config", cfgPath})
	})
	if !strings.Contains(out, `"minutes_id":"minutes-1"`) {
		t.Fatalf("rich search JSON stdout = %q", out)
	}
	if got["kind"] != "minutes" || got["query"] != "synthetic-project" || got["format"] != "json" || got["limit"] != float64(3) {
		t.Fatalf("rich search request = %#v", got)
	}
}

func TestSplitRichSearchArgs(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantFlags []string
		wantPos   []string
		wantErr   string
	}{
		{
			name:      "flags before and after multiword query",
			args:      []string{"--format=json", "minutes", "ai", "dbs", "-limit", "5"},
			wantFlags: []string{"--format=json", "-limit", "5"},
			wantPos:   []string{"minutes", "ai", "dbs"},
		},
		{
			name:      "double dash keeps flag-shaped query terms",
			args:      []string{"--config", "config.yaml", "minutes", "--", "-format", "literal"},
			wantFlags: []string{"--config", "config.yaml"},
			wantPos:   []string{"minutes", "-format", "literal"},
		},
		{name: "unknown flag", args: []string{"minutes", "query", "--json"}, wantErr: "unknown rich search flag"},
		{name: "missing value", args: []string{"minutes", "query", "--limit"}, wantErr: "requires a value"},
		{name: "flag-shaped missing value", args: []string{"minutes", "query", "--format", "--bogus"}, wantErr: "requires a value"},
		{name: "empty inline value", args: []string{"minutes", "query", "--format="}, wantErr: "requires a value"},
		{name: "invalid format", args: []string{"minutes", "query", "--format", "yaml"}, wantErr: "must be text or json"},
		{name: "invalid limit", args: []string{"minutes", "query", "--limit=0"}, wantErr: "positive integer"},
		{name: "non-numeric limit", args: []string{"minutes", "query", "--limit=many"}, wantErr: "positive integer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotFlags, gotPos, err := splitRichSearchArgs(tt.args)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotFlags, tt.wantFlags) || !reflect.DeepEqual(gotPos, tt.wantPos) {
				t.Fatalf("flags=%#v positional=%#v, want flags=%#v positional=%#v", gotFlags, gotPos, tt.wantFlags, tt.wantPos)
			}
		})
	}
}

func TestRunRichReadHistoryMessageFlags(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/rich/read" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"content": "历史正文\n"})
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	out := captureStdout(t, func() {
		runRich([]string{"read", "--config", cfgPath, "--subscription", "sub", "--message", "msg-1", "doc_1"})
	})
	if !strings.Contains(out, "历史正文") {
		t.Fatalf("rich read history stdout = %q", out)
	}
	if got["subscription_id"] != "sub" || got["message_id"] != "msg-1" || got["ref_id"] != "doc_1" {
		t.Fatalf("history read request = %#v", got)
	}
}

func TestRunRichReadDirectFlags(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/rich/read" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		got = append(got, body)
		_ = json.NewEncoder(w).Encode(map[string]string{"content": "直接读取正文\n"})
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	for _, args := range [][]string{
		{"read", "--config", cfgPath, "--minutes-id", "minutes-1", "--refresh", "--full"},
		{"read", "--config", cfgPath, "--doc-node", "node-1", "--refresh"},
	} {
		out := captureStdout(t, func() { runRich(args) })
		if !strings.Contains(out, "直接读取正文") {
			t.Fatalf("rich direct read stdout = %q", out)
		}
	}
	if len(got) != 2 {
		t.Fatalf("direct read requests = %#v", got)
	}
	if got[0]["minutes_id"] != "minutes-1" || got[0]["refresh"] != true || got[0]["full"] != true {
		t.Fatalf("minutes direct read request = %#v", got[0])
	}
	if got[1]["doc_node"] != "node-1" || got[1]["refresh"] != true {
		t.Fatalf("doc direct read request = %#v", got[1])
	}
}

func TestRunSearchCommandsUsePublicAPIs(t *testing.T) {
	var gotPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.String())
		switch r.URL.Path {
		case "/api/search/person":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "张三", "userId": "u1", "openDingTalkId": "open1", "profile": "corp-secondary"}})
		case "/api/search/group":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"title": "工程群", "openConversationId": "cid1", "profile": "corp-secondary"}})
		case "/api/conversations/top":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"title": "置顶群", "type": "group", "source": map[string]any{"type": "group", "target": "cid2", "profile": "corp-secondary"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	out := captureStdout(t, func() {
		runSearch([]string{"person", "--config", cfgPath, "张三"})
	})
	if !strings.Contains(out, "张三") || !strings.Contains(out, "open1") || !strings.Contains(out, "corp-secondary") {
		t.Fatalf("person search stdout = %q", out)
	}
	out = captureStdout(t, func() {
		runSearch([]string{"person", "--config", cfgPath, "李四", "--json"})
	})
	if !strings.Contains(out, `"name"`) || !strings.Contains(out, "张三") || !strings.Contains(out, `"profile": "corp-secondary"`) {
		t.Fatalf("person search json stdout = %q", out)
	}
	out = captureStdout(t, func() {
		runSearch([]string{"group", "--config", cfgPath, "工程"})
	})
	if !strings.Contains(out, "工程群") || !strings.Contains(out, "cid1") || !strings.Contains(out, "corp-secondary") {
		t.Fatalf("group search stdout = %q", out)
	}
	out = captureStdout(t, func() {
		runSearch([]string{"group", "--config", cfgPath, "产品", "--json"})
	})
	if !strings.Contains(out, `"title"`) || !strings.Contains(out, "工程群") || !strings.Contains(out, `"profile": "corp-secondary"`) {
		t.Fatalf("group search json stdout = %q", out)
	}
	out = captureStdout(t, func() {
		runSearch([]string{"top", "--config", cfgPath, "--limit", "7", "--exclude-muted"})
	})
	if !strings.Contains(out, "置顶群") || !strings.Contains(out, "cid2") || !strings.Contains(out, "corp-secondary") {
		t.Fatalf("top search stdout = %q", out)
	}
	want := []string{
		"/api/search/person?q=%E5%BC%A0%E4%B8%89",
		"/api/search/person?q=%E6%9D%8E%E5%9B%9B",
		"/api/search/group?q=%E5%B7%A5%E7%A8%8B",
		"/api/search/group?q=%E4%BA%A7%E5%93%81",
		"/api/conversations/top?exclude-muted=true&limit=7",
	}
	if len(gotPaths) != len(want) {
		t.Fatalf("paths = %#v", gotPaths)
	}
	for i := range want {
		if gotPaths[i] != want[i] {
			t.Fatalf("path[%d] = %q, want %q; all=%#v", i, gotPaths[i], want[i], gotPaths)
		}
	}
}

func TestRunSubsAddEditAndSetters(t *testing.T) {
	var created dingconfig.SubscriptionConfig
	var updated []dingconfig.SubscriptionConfig
	current := dingconfig.SubscriptionConfig{
		ID:         "sub-1",
		Name:       "旧名",
		Platform:   "dingtalkdws",
		Source:     dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open1"},
		Mode:       dingconfig.ModeTranslatePrivate,
		SendPolicy: dingconfig.SendPolicyApproval,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/subscriptions":
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Errorf("decode create: %v", err)
			}
			created.ID = "sub-created"
			_ = json.NewEncoder(w).Encode(created)
		case r.Method == http.MethodGet && r.URL.Path == "/api/subscriptions/sub-1":
			_ = json.NewEncoder(w).Encode(current)
		case r.Method == http.MethodPut && r.URL.Path == "/api/subscriptions/sub-1":
			var body dingconfig.SubscriptionConfig
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode update: %v", err)
			}
			updated = append(updated, body)
			current = body
			_ = json.NewEncoder(w).Encode(body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	out := captureStdout(t, func() {
		runSubs([]string{"add", "--config", cfgPath, "--type", "group", "--target", "cid1", "--name", "cc-stand 工程群", "--send-policy", "auto", "--agent-role", "global", "--confirm", "--trigger-keyword", "发布"})
	})
	if !strings.Contains(out, "sub-created") {
		t.Fatalf("subs add stdout = %q", out)
	}
	if created.Source.Type != "group" || created.Source.Target != "cid1" || created.Name != "cc-stand 工程群" || created.SendPolicy != "auto" || created.AgentRole != dingconfig.AgentRoleGlobal || created.ExecutionPolicy != dingconfig.ExecutionPolicyAuto || !created.AllowExtendedSend {
		t.Fatalf("created subscription = %+v", created)
	}
	if len(created.TriggerKeywords) != 1 || created.TriggerKeywords[0] != "发布" {
		t.Fatalf("created trigger keywords = %#v", created.TriggerKeywords)
	}

	out = captureStdout(t, func() {
		runSubs([]string{"edit", "sub-1", "--config", cfgPath, "--name", "新名", "--send-policy", "always", "--agent-role", "standard", "--execution-policy", "disabled", "--disallow-extended-send", "--disable", "--trigger-keyword", "审批"})
	})
	if !strings.Contains(out, "updated") {
		t.Fatalf("subs edit stdout = %q", out)
	}
	if len(updated) != 1 {
		t.Fatalf("updated = %#v", updated)
	}
	if updated[0].Name != "新名" || updated[0].SendPolicy != "always" || updated[0].AgentRole != dingconfig.AgentRoleStandard || updated[0].ExecutionPolicy != dingconfig.ExecutionPolicyDisabled || updated[0].AllowExtendedSend || updated[0].Enabled == nil || *updated[0].Enabled {
		t.Fatalf("edited subscription = %+v", updated[0])
	}
	if len(updated[0].TriggerKeywords) != 1 || updated[0].TriggerKeywords[0] != "审批" {
		t.Fatalf("edited trigger keywords = %#v", updated[0].TriggerKeywords)
	}

	_ = captureStdout(t, func() {
		runSubs([]string{"set-policy", "--config", cfgPath, "sub-1", "auto"})
	})
	_ = captureStdout(t, func() {
		runSubs([]string{"enable", "--config", cfgPath, "sub-1"})
	})
	_ = captureStdout(t, func() {
		runSubs([]string{"set-role", "--config", cfgPath, "--confirm", "sub-1", "global"})
	})
	if len(updated) != 4 {
		t.Fatalf("update count = %d, want 4; updated=%#v", len(updated), updated)
	}
	if updated[1].SendPolicy != "auto" {
		t.Fatalf("set-policy update = %+v", updated[1])
	}
	if updated[2].Enabled == nil || !*updated[2].Enabled {
		t.Fatalf("enable update = %+v", updated[2])
	}
	if updated[3].AgentRole != dingconfig.AgentRoleGlobal {
		t.Fatalf("set-role update = %+v", updated[3])
	}
}

func TestRunSubsForkUsesSubscriptionForkAPI(t *testing.T) {
	var got bridge.SubscriptionForkRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/subscriptions/sub-source/fork" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatalf("decode fork request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(dingconfig.SubscriptionConfig{
			ID: "sub-target", Name: got.Name,
		})
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	out := captureStdout(t, func() {
		runSubs([]string{
			"fork", "sub-source",
			"--config", cfgPath,
			"--type", "user",
			"--target", "user-target",
			"--target-open-id", "open-target",
			"--name", "小鱼",
		})
	})
	if !strings.Contains(out, "sub-target: forked 小鱼") {
		t.Fatalf("subs fork stdout = %q", out)
	}
	if got.Type != "user" || got.Target != "user-target" || got.TargetOpenID != "open-target" || got.Name != "小鱼" {
		t.Fatalf("fork request = %#v", got)
	}
}

func TestValidateGlobalRoleConfirmation(t *testing.T) {
	tests := []struct {
		name      string
		role      string
		confirmed bool
		wantErr   bool
	}{
		{name: "global requires confirmation", role: dingconfig.AgentRoleGlobal, wantErr: true},
		{name: "global confirmed", role: dingconfig.AgentRoleGlobal, confirmed: true},
		{name: "standard does not require confirmation", role: dingconfig.AgentRoleStandard},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateGlobalRoleConfirmation(tt.role, tt.confirmed)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateGlobalRoleConfirmation() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				if !strings.Contains(err.Error(), "manage all cc-stand subscriptions and global settings") || !strings.Contains(err.Error(), "--confirm") {
					t.Fatalf("validation error does not explain risk and recovery: %v", err)
				}
			}
		})
	}
}

func TestRunExecutionInterruptUsesSessionScopedEndpoint(t *testing.T) {
	var interruptedPath string
	var interruptedSessionID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/internal/execution/interrupt":
			interruptedPath = r.URL.Path
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode interrupt: %v", err)
			}
			interruptedSessionID = body["session_id"]
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "interrupted"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	out := captureStdout(t, func() {
		runExecution([]string{"interrupt", "--config", cfgPath, "session-1"})
	})
	if interruptedPath != "/api/internal/execution/interrupt" {
		t.Fatalf("interrupted path = %q", interruptedPath)
	}
	if interruptedSessionID != "session-1" {
		t.Fatalf("interrupted session = %q", interruptedSessionID)
	}
	if !strings.Contains(out, "interrupted") {
		t.Fatalf("stdout = %q", out)
	}
}

func TestRunDiagnosticsCommandsUsePublicAPIs(t *testing.T) {
	started := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":           "test",
				"pid":               123,
				"server_addr":       ":8420",
				"config_path":       "/tmp/config.yaml",
				"data_dir":          "/tmp/data",
				"registered_agents": []string{"codex"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/daemon/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"running": started, "pid": 123})
		case r.Method == http.MethodPost && r.URL.Path == "/api/daemon/start":
			started = true
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "started", "pid": 123})
		case r.Method == http.MethodGet && r.URL.Path == "/api/dws/status":
			_ = json.NewEncoder(w).Encode(bridge.DWSStatusResponse{Installed: true, Authenticated: true, VersionOK: true, SelfOK: true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/inbox":
			_ = json.NewEncoder(w).Encode([]bridge.InboxItem{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	out := captureStdout(t, func() {
		runDaemon([]string{"status", "--config", cfgPath, "--json"})
	})
	if !strings.Contains(out, `"running": false`) {
		t.Fatalf("daemon status stdout = %q", out)
	}
	out = captureStdout(t, func() {
		runDaemon([]string{"start", "--config", cfgPath, "--json"})
	})
	if !strings.Contains(out, `"status": "started"`) {
		t.Fatalf("daemon start stdout = %q", out)
	}
	out = captureStdout(t, func() {
		runDoctor([]string{"--config", cfgPath, "--json"})
	})
	for _, want := range []string{`"server_ok": true`, `"daemon_running": true`, `"dws"`, `"agents"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor stdout missing %q:\n%s", want, out)
		}
	}
}

func TestRunLogsTailsDataLogs(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: filepath.Join(dir, "data")}}
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(cfgPath, &cfg); err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(cfg.Runtime.DataDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "cc-stand.log")
	if err := os.WriteFile(logPath, []byte("old\npoll failed token=secret-value\npoll completed\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() {
		runLogs([]string{"--config", cfgPath, "--source", "data", "--lines", "2", "--json"})
	})
	if strings.Contains(out, `"line": "old"`) {
		t.Fatalf("logs should only include tail lines: %s", out)
	}
	if strings.Contains(out, "secret-value") {
		t.Fatalf("logs should redact sensitive-looking fields: %s", out)
	}
	if !strings.Contains(out, "poll completed") || !strings.Contains(out, "redacted") {
		t.Fatalf("logs stdout = %q", out)
	}
}

func TestRunIssueCreatePrintsReportWithDiagnostics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "test", "pid": 123})
		case r.Method == http.MethodGet && r.URL.Path == "/api/daemon/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"running": true, "pid": 123})
		case r.Method == http.MethodGet && r.URL.Path == "/api/dws/status":
			_ = json.NewEncoder(w).Encode(bridge.DWSStatusResponse{Installed: true, Authenticated: true, VersionOK: true, SelfOK: true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	out := captureStdout(t, func() {
		runIssue([]string{
			"create", "--config", cfgPath, "--print",
			"--title", "收不到消息",
			"--actual", "daemon running 但没有新消息",
			"--expected", "可以收到消息",
			"--steps", "1. 打开 Web\n2. 等待轮询",
		})
	})
	for _, want := range []string{"# 【P2】收不到消息", "## 实际行为", "daemon running", "## cc-stand 诊断", `"daemon"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("issue report missing %q:\n%s", want, out)
		}
	}
}

// The public source registers no submit backend, so an internal backend name
// must degrade to the printable manual report instead of failing or reaching
// out to any tool. The overlay repo carries the matching submit-path tests
// (issue_aone_overlay_test.go) that run against the registered backend.
func TestRunIssueCreateUnregisteredBackendPrintsReport(t *testing.T) {
	if issue.Registered("aone") {
		t.Skip("overlay-synced tree registers aone; issue_aone_overlay_test.go covers that path")
	}
	oldRunner := issueCommandRunner
	defer func() { issueCommandRunner = oldRunner }()
	called := false
	issueCommandRunner = func(string, ...string) ([]byte, error) {
		called = true
		return nil, os.ErrNotExist
	}
	cfgPath := writeExecuteTestConfig(t, "http://127.0.0.1:1")

	out := captureStdout(t, func() {
		runIssue([]string{
			"create", "--config", cfgPath, "--no-diagnostics",
			"--backend", "aone",
			"--title", "反馈依赖缺失",
			"--actual", "本机问题",
		})
	})
	if called {
		t.Fatal("unregistered backend must not run an external submit command")
	}
	for _, want := range []string{"submit manually at", "# 【P2】反馈依赖缺失", "本机问题"} {
		if !strings.Contains(out, want) {
			t.Fatalf("fallback stdout missing %q:\n%s", want, out)
		}
	}

	out = captureStdout(t, func() {
		runIssue([]string{
			"create", "--config", cfgPath, "--no-diagnostics", "--json",
			"--backend", "aone",
			"--title", "反馈依赖缺失",
			"--actual", "本机问题",
		})
	})
	if called {
		t.Fatal("unregistered backend must not run an external submit command (json)")
	}
	for _, want := range []string{`"submitted": false`, `"title": "【P2】反馈依赖缺失"`, `"description"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("fallback json missing %q:\n%s", want, out)
		}
	}
}

func TestRunIssueCreatePrintsReportWithoutSubmittingByDefault(t *testing.T) {
	oldRunner := issueCommandRunner
	defer func() { issueCommandRunner = oldRunner }()
	t.Setenv("CC_STAND_ISSUE_BACKEND", "local")
	called := false
	issueCommandRunner = func(string, ...string) ([]byte, error) {
		called = true
		return nil, os.ErrNotExist
	}
	cfgPath := writeExecuteTestConfig(t, "http://127.0.0.1:1")

	out := captureStdout(t, func() {
		runIssue([]string{
			"create", "--config", cfgPath, "--no-diagnostics",
			"--title", "默认不提交",
			"--actual", "本机问题",
		})
	})
	if called {
		t.Fatal("local backend must not run an external submit command")
	}
	for _, want := range []string{"submit manually at", "github.com/alibaba/cc-stand/issues", "# 【P2】默认不提交"} {
		if !strings.Contains(out, want) {
			t.Fatalf("local report missing %q:\n%s", want, out)
		}
	}
}

func TestExecuteForegroundStopsWhenServerReportsInterrupted(t *testing.T) {
	agentType := "cc-stand-execute-interrupted-test"
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &executeTestAgent{}, nil
	})

	var gotResult map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/start":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id":    "item-1",
				"exec_id":    "exec-interrupted-1",
				"session_id": "session-interrupted-1",
				"workspace":  "/tmp/cc-stand-state",
				"status":     "started",
				"prompt":     "执行 bridge 测试",
				"agent": map[string]any{
					"type": agentType,
				},
			})
		case "/api/internal/execute/event":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "interrupted"})
		case "/api/internal/execute/result":
			if err := json.NewDecoder(r.Body).Decode(&gotResult); err != nil {
				t.Errorf("decode result: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	var out bytes.Buffer
	err := executeForeground(context.Background(), cfgPath, "item-1", "跑 bridge 测试", &out)
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("expected interrupted error, got %v", err)
	}
	if gotResult["item_id"] != "item-1" || gotResult["exec_id"] != "exec-interrupted-1" {
		t.Fatalf("result callback lost execution identity after interrupt: %#v", gotResult)
	}
	if got, _ := gotResult["error"].(string); !strings.Contains(got, "interrupted") {
		t.Fatalf("result error = %q, want interrupted; callback=%#v", got, gotResult)
	}
}

func TestExecuteDetachStartsForegroundChildAndReturnsLogPath(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker.txt")
	envMarker := filepath.Join(dir, "env-marker.txt")
	logPath := filepath.Join(dir, "execute.log")
	bin := filepath.Join(dir, "cc-stand-fake")
	script := "#!/bin/sh\n" +
		"echo \"$@\" > " + shellQuote(marker) + "\n" +
		"echo \"${CC_STAND_PROXY_SUBSCRIPTION_ID-unset}\" > " + shellQuote(envMarker) + "\n" +
		"sleep 1\n" +
		"echo child-output\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_BIN", bin)
	t.Setenv(bridge.ProxySubscriptionEnv, "sub-proxy")
	registeredPID := 0
	var requestOrder []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/resolve":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode resolve: %v", err)
			}
			if body["item_id"] != "item-1" {
				t.Fatalf("resolve item_id = %q", body["item_id"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id": "item-1",
			})
		case "/api/internal/execute/start":
			requestOrder = append(requestOrder, "start")
			writeDetachedExecuteStart(t, w, "item-1", "exec-detach-1")
		case "/api/internal/execute/process":
			requestOrder = append(requestOrder, "process")
			var body struct {
				ItemID string `json:"item_id"`
				PID    int    `json:"pid"`
				Action string `json:"action"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode process: %v", err)
			}
			if body.ItemID != "item-1" || body.PID <= 0 || body.Action != "register" {
				t.Fatalf("unexpected process registration: %+v", body)
			}
			registeredPID = body.PID
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	startedAt := time.Now()
	got, err := executeDetached(cfgPath, "item-1", "跑 bridge 测试", logPath, executeCLIOptions{Revision: 7})
	if err != nil {
		t.Fatalf("executeDetached: %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed > 750*time.Millisecond {
		t.Fatalf("executeDetached waited %v for the long child; acknowledgement path must return quickly", elapsed)
	}
	if got.LogPath != logPath || got.ExecID != "exec-detach-1" || got.Status != "accepted" {
		t.Fatalf("detach result = %#v", got)
	}
	if registeredPID <= 0 {
		t.Fatal("expected detached child PID to be registered")
	}
	if !reflect.DeepEqual(requestOrder, []string{"start", "process"}) {
		t.Fatalf("request order = %#v, want durable start before process registration", requestOrder)
	}

	waitForFile(t, marker)
	args, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(args, []byte("execute --config "+cfgPath+" --item item-1 --prepared-start-stdin --self-register-process --revision 7 跑 bridge 测试")) {
		t.Fatalf("unexpected child args: %s", string(args))
	}
	waitForFileContains(t, envMarker, "unset")
	childEnv, err := os.ReadFile(envMarker)
	if err != nil {
		t.Fatal(err)
	}
	if string(childEnv) != "unset\n" {
		t.Fatalf("detached child proxy subscription env = %q, want unset", childEnv)
	}
	waitForFileContains(t, logPath, "child-output")
	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(logData, []byte("child-output")) {
		t.Fatalf("log missing child output: %s", string(logData))
	}
}

func TestExecuteDetachResolvesSubscriptionIDToLatestOpenItem(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker.txt")
	logPath := filepath.Join(dir, "execute.log")
	bin := filepath.Join(dir, "cc-stand-fake")
	// Publish the marker only after its contents are complete.
	script := "#!/bin/sh\n" +
		"echo \"$@\" > " + shellQuote(marker+".tmp") + "\n" +
		"mv " + shellQuote(marker+".tmp") + " " + shellQuote(marker) + "\n" +
		"echo child-output\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_BIN", bin)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/resolve":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode resolve: %v", err)
			}
			if body["item_id"] != "sub-1" {
				t.Fatalf("resolve item_id = %q", body["item_id"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id": "item-open",
			})
		case "/api/internal/execute/start":
			writeDetachedExecuteStart(t, w, "item-open", "exec-detach-open")
		case "/api/internal/execute/process":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	got, err := executeDetached(cfgPath, "sub-1", "跑 bridge 测试", logPath)
	if err != nil {
		t.Fatalf("executeDetached: %v", err)
	}
	if got.LogPath != logPath {
		t.Fatalf("log path = %q, want %q", got.LogPath, logPath)
	}

	waitForFile(t, marker)
	args, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(args, []byte("execute --config "+cfgPath+" --item item-open --prepared-start-stdin --self-register-process 跑 bridge 测试")) {
		t.Fatalf("unexpected child args: %s", string(args))
	}
}

func TestExecuteDetachResolvesCurrentActiveItemWhenNoItemPassed(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker.txt")
	logPath := filepath.Join(dir, "execute.log")
	bin := filepath.Join(dir, "cc-stand-fake")
	script := "#!/bin/sh\n" +
		"echo \"$@\" > " + shellQuote(marker) + "\n" +
		"echo child-output\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_BIN", bin)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/internal/execute/resolve":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode resolve: %v", err)
			}
			if body["item_id"] != "" {
				t.Fatalf("resolve item_id = %q", body["item_id"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item_id": "item-active",
			})
		case "/api/internal/execute/start":
			writeDetachedExecuteStart(t, w, "item-active", "exec-detach-active")
		case "/api/internal/execute/process":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	got, err := executeDetached(cfgPath, "", "跑 bridge 测试", logPath)
	if err != nil {
		t.Fatalf("executeDetached: %v", err)
	}
	if got.LogPath != logPath {
		t.Fatalf("log path = %q, want %q", got.LogPath, logPath)
	}

	waitForFile(t, marker)
	args, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(args, []byte("execute --config "+cfgPath+" --item item-active --prepared-start-stdin --self-register-process 跑 bridge 测试")) {
		t.Fatalf("unexpected child args: %s", string(args))
	}
}

func TestExecuteForegroundEndToEndWithBridgeServer(t *testing.T) {
	agentType := "cc-stand-execute-e2e-test"
	agentruntime.RegisterAgent(agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &executeTestAgent{}, nil
	})

	dir := t.TempDir()
	store, err := bridge.NewStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{
			DataDir:        filepath.Join(dir, "data"),
			ListenInterval: time.Second,
		},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentType},
			"execution":          {Type: agentType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:             "sub-e2e",
			Name:           "E2E",
			Platform:       "dingtalkdws",
			Source:         dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			Mode:           dingconfig.ModeTranslatePrivate,
			SendPolicy:     dingconfig.SendPolicyApproval,
			ProxyAgent:     "subscription_proxy",
			ExecutionAgent: "execution",
		}},
	}
	cfg.ApplyDefaults()
	engine := bridge.NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	now := time.Now()
	item := &bridge.InboxItem{
		ID:             "item-e2e",
		SubscriptionID: "sub-e2e",
		Subscription:   "E2E",
		Status:         bridge.StatusProcessing,
		CreatedAt:      now,
		UpdatedAt:      now,
		Message: platformapi.Message{
			ID:            "msg-e2e",
			OpenMessageID: "msg-e2e",
			Sender:        "同事",
			Content:       "帮我跑 bridge 测试",
			CreateTime:    "10:00",
		},
		Source:     cfg.Subscriptions[0].Source,
		Mode:       cfg.Subscriptions[0].Mode,
		SendPolicy: cfg.Subscriptions[0].SendPolicy,
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(dir, "config.yaml")
	srv := httptest.NewServer(mustBridgeServer(t, cfgPath, cfg, engine).Handler())
	defer srv.Close()
	// Server maintenance owns the published config; the client needs a detached
	// copy with the test listener address, not an unsynchronized live mutation.
	clientCfg := engine.Config()
	clientCfg.Runtime.ServerAddr = srv.URL
	if err := dingconfig.Save(cfgPath, clientCfg); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := executeForeground(context.Background(), cfgPath, item.ID, "跑 bridge 测试", &out); err != nil {
		t.Fatalf("executeForeground e2e: %v", err)
	}
	stdout := out.String()
	if !bytes.Contains([]byte(stdout), []byte("tool: Bash")) {
		t.Fatalf("stdout missing tool event: %s", stdout)
	}
	if !bytes.Contains([]byte(stdout), []byte("bridge 测试通过")) {
		t.Fatalf("stdout missing final result: %s", stdout)
	}

	got := store.Item(item.ID)
	// Completion atomically closes the origin and creates a durable result
	// round; the result Proxy turn then runs asynchronously.
	if len(got.Events) < 3 {
		t.Fatalf("expected execution events stored, got %+v", got.Events)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		settled := false
		for _, candidate := range store.ListInbox() {
			if candidate.ID == item.ID || len(candidate.ExecResults) == 0 {
				continue
			}
			settled = candidate.Status != bridge.StatusQueued && candidate.Status != bridge.StatusProcessing
		}
		if settled {
			time.Sleep(20 * time.Millisecond)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("execution result Proxy round did not settle")
}

func TestScheduleCLIWireShape(t *testing.T) {
	next := time.Date(2026, 7, 9, 9, 0, 0, 0, time.Local)
	var created bridge.ScheduleCreateRequest
	var patched map[string]any
	var runPath, pausePath, resumePath, statusPath string
	var unexpected []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/schedules":
			var req bridge.ScheduleCreateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode create: %v", err)
			}
			created = req
			_ = json.NewEncoder(w).Encode(bridge.ScheduleView{ScheduleJob: &bridge.ScheduleJob{
				ID:         "sch_1",
				CronExpr:   created.CronExpr,
				TargetType: created.TargetType,
				TargetID:   created.TargetID,
				Prompt:     created.Prompt,
				Enabled:    true,
			}})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/schedules/sch_1":
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode patch: %v", err)
			}
			patched = req
			_ = json.NewEncoder(w).Encode(bridge.ScheduleView{ScheduleJob: &bridge.ScheduleJob{ID: "sch_1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/schedules/sch_1":
			_ = json.NewEncoder(w).Encode(bridge.ScheduleView{ScheduleJob: &bridge.ScheduleJob{
				ID:          "sch_1",
				CronExpr:    "0 9 * * *",
				TargetType:  bridge.ScheduleTargetSubscription,
				TargetID:    "sub_1",
				Prompt:      "整理",
				Description: "每日整理",
				Enabled:     true,
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/schedules/sch_1/run":
			runPath = r.URL.Path
			_ = json.NewEncoder(w).Encode(bridge.ScheduleRunResult{Run: &bridge.ScheduleRun{RunID: "sr_1", ScheduleID: "sch_1", Status: bridge.ScheduleRunSuccess}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/schedules/pause":
			pausePath = r.URL.Path
			_ = json.NewEncoder(w).Encode(bridge.ScheduleStatus{ScheduleEnabled: false})
		case r.Method == http.MethodPost && r.URL.Path == "/api/schedules/resume":
			resumePath = r.URL.Path
			_ = json.NewEncoder(w).Encode(bridge.ScheduleStatus{ScheduleEnabled: true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/schedules/status":
			statusPath = r.URL.Path
			_ = json.NewEncoder(w).Encode(bridge.ScheduleStatus{ScheduleEnabled: true, DaemonRunning: true, Total: 1, ActiveJobs: 1, NextRunAt: &next, NextScheduleID: "sch_1"})
		default:
			unexpected = append(unexpected, r.Method+" "+r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	_ = captureStdout(t, func() {
		runSchedule([]string{"add", "--config", cfgPath, "--sub", "sub_1", "--cron", "0 9 * * *", "--prompt", "整理"})
	})
	if created.CronExpr != "0 9 * * *" || created.OnceAt != nil || created.TargetType != bridge.ScheduleTargetSubscription || created.TargetID != "sub_1" || created.Prompt != "整理" {
		t.Fatalf("created = %#v", created)
	}
	_ = captureStdout(t, func() {
		runSchedule([]string{"add", "--config", cfgPath, "--sub", "sub_1", "--once", "2026-07-15T18:30:00+08:00", "--prompt", "提醒"})
	})
	if created.OnceAt == nil || created.OnceAt.Format(time.RFC3339) != "2026-07-15T18:30:00+08:00" || created.CronExpr != "" {
		t.Fatalf("created once schedule = %#v", created)
	}
	_ = captureStdout(t, func() {
		runSchedule([]string{"edit", "sch_1", "--config", cfgPath, "--enabled", "false", "--prompt", "更新"})
	})
	if patched["enabled"] != false || patched["prompt"] != "更新" {
		t.Fatalf("patched = %#v", patched)
	}
	_ = captureStdout(t, func() {
		runSchedule([]string{"edit", "sch_1", "--config", cfgPath, "--once", "2026-07-16 09:00"})
	})
	wantEditOnce := time.Date(2026, 7, 16, 9, 0, 0, 0, time.Local).Format(time.RFC3339)
	if patched["once_at"] != wantEditOnce || patched["cron_expr"] != nil {
		t.Fatalf("patched once schedule = %#v", patched)
	}
	showOut := captureStdout(t, func() {
		runSchedule([]string{"show", "sch_1", "--config", cfgPath})
	})
	if strings.Contains(showOut, "{") || !strings.Contains(showOut, "id: sch_1") || !strings.Contains(showOut, "prompt: 整理") {
		t.Fatalf("show should use human-readable output, got:\n%s", showOut)
	}
	jsonOut := captureStdout(t, func() {
		runSchedule([]string{"show", "sch_1", "--config", cfgPath, "--json"})
	})
	if !strings.Contains(jsonOut, `"id": "sch_1"`) {
		t.Fatalf("show --json should emit JSON, got:\n%s", jsonOut)
	}
	_ = captureStdout(t, func() {
		runSchedule([]string{"run", "--config", cfgPath, "sch_1"})
	})
	runJSON := captureStdout(t, func() {
		runSchedule([]string{"run", "sch_1", "--config", cfgPath, "--json"})
	})
	if !strings.Contains(runJSON, `"run_id": "sr_1"`) {
		t.Fatalf("run --json output = %s", runJSON)
	}
	_ = captureStdout(t, func() {
		runSchedule([]string{"pause", "--config", cfgPath})
	})
	_ = captureStdout(t, func() {
		runSchedule([]string{"resume", "--config", cfgPath})
	})
	_ = captureStdout(t, func() {
		runSchedule([]string{"status", "--config", cfgPath})
	})
	if runPath == "" || pausePath == "" || resumePath == "" || statusPath == "" {
		t.Fatalf("missing paths run=%q pause=%q resume=%q status=%q", runPath, pausePath, resumePath, statusPath)
	}
	if len(unexpected) > 0 {
		t.Fatalf("unexpected requests: %v", unexpected)
	}
}

func TestScheduleCLIListRunsRemoveToggleAndSelf(t *testing.T) {
	next := time.Date(2026, 7, 9, 9, 0, 0, 0, time.Local)
	started := time.Date(2026, 7, 8, 9, 0, 0, 0, time.Local)
	var created []bridge.ScheduleCreateRequest
	var patches []map[string]any
	var listPath, runsQuery, removePath, pausePath, statusPath string
	var unexpected []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/schedules":
			var req bridge.ScheduleCreateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode create: %v", err)
			}
			created = append(created, req)
			enabled := true
			if req.Enabled != nil {
				enabled = *req.Enabled
			}
			_ = json.NewEncoder(w).Encode(bridge.ScheduleView{ScheduleJob: &bridge.ScheduleJob{
				ID:         "sch_self",
				CronExpr:   req.CronExpr,
				TargetType: req.TargetType,
				TargetID:   req.TargetID,
				Prompt:     req.Prompt,
				Enabled:    enabled,
			}, DisabledReason: "job_disabled"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/schedules":
			listPath = r.URL.Path
			_ = json.NewEncoder(w).Encode([]bridge.ScheduleView{
				{ScheduleJob: &bridge.ScheduleJob{
					ID:          "sch_1",
					CronExpr:    "0 9 * * *",
					TargetType:  bridge.ScheduleTargetSubscription,
					TargetID:    "sub_1",
					Prompt:      "整理",
					Enabled:     true,
					LastRunAt:   started,
					LastError:   "previous failure",
					Description: "每日整理",
				}, NextRunAt: &next},
				{ScheduleJob: &bridge.ScheduleJob{
					ID:         "sch_self",
					CronExpr:   "0 10 * * *",
					TargetType: bridge.ScheduleTargetSelf,
					TargetID:   "sub_self",
					Prompt:     "检查问题",
					Enabled:    false,
				}, DisabledReason: "job_disabled"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/schedules/sch_1/runs":
			runsQuery = r.URL.RawQuery
			_ = json.NewEncoder(w).Encode([]bridge.ScheduleRun{
				{RunID: "sr_1", ScheduleID: "sch_1", Trigger: bridge.ScheduleTriggerManual, Status: bridge.ScheduleRunSuccess, StartedAt: started, ItemID: "item_1"},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/schedules/sch_1":
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode patch: %v", err)
			}
			patches = append(patches, req)
			_ = json.NewEncoder(w).Encode(bridge.ScheduleView{ScheduleJob: &bridge.ScheduleJob{ID: "sch_1"}})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/schedules/sch_1":
			removePath = r.URL.Path
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/schedules/pause":
			pausePath = r.URL.Path
			_ = json.NewEncoder(w).Encode(bridge.ScheduleStatus{ScheduleEnabled: false, Total: 1, DisabledJobs: 1})
		case r.Method == http.MethodGet && r.URL.Path == "/api/schedules/status":
			statusPath = r.URL.Path
			_ = json.NewEncoder(w).Encode(bridge.ScheduleStatus{ScheduleEnabled: false, DaemonRunning: false, Total: 1, DisabledJobs: 1})
		default:
			unexpected = append(unexpected, r.Method+" "+r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	listOut := captureStdout(t, func() {
		runSchedule([]string{"list", "--config", cfgPath})
	})
	if listPath == "" || !strings.Contains(listOut, "sch_1") || !strings.Contains(listOut, "previous failure") {
		t.Fatalf("list output/path mismatch path=%q output=\n%s", listPath, listOut)
	}
	listJSON := captureStdout(t, func() {
		runSchedule([]string{"list", "--config", cfgPath, "--json"})
	})
	if !strings.Contains(listJSON, `"id": "sch_1"`) {
		t.Fatalf("list --json output = %s", listJSON)
	}
	runsOut := captureStdout(t, func() {
		runSchedule([]string{"runs", "sch_1", "--config", cfgPath, "--limit", "2"})
	})
	if runsQuery != "limit=2" || !strings.Contains(runsOut, "sr_1") || !strings.Contains(runsOut, "item_1") {
		t.Fatalf("runs query/output mismatch query=%q output=\n%s", runsQuery, runsOut)
	}
	runsJSON := captureStdout(t, func() {
		runSchedule([]string{"runs", "sch_1", "--config", cfgPath, "--json"})
	})
	if !strings.Contains(runsJSON, `"run_id": "sr_1"`) {
		t.Fatalf("runs --json output = %s", runsJSON)
	}
	_ = captureStdout(t, func() {
		runSchedule([]string{"rm", "--config", cfgPath, "sch_1"})
	})
	if removePath == "" {
		t.Fatal("rm did not call DELETE endpoint")
	}
	_ = captureStdout(t, func() {
		runSchedule([]string{"enable", "--config", cfgPath, "sch_1"})
	})
	_ = captureStdout(t, func() {
		runSchedule([]string{"disable", "--config", cfgPath, "sch_1"})
	})
	_ = captureStdout(t, func() {
		runSchedule([]string{"edit", "sch_1", "--config", cfgPath, "--sub", "sub_2"})
	})
	_ = captureStdout(t, func() {
		runSchedule([]string{"edit", "sch_1", "--config", cfgPath, "--self"})
	})
	_ = captureStdout(t, func() {
		runSchedule([]string{"add", "--config", cfgPath, "--self", "--disabled", "--cron", "0 9 * * *", "--prompt", "检查问题"})
	})
	if len(created) != 1 || created[0].TargetType != bridge.ScheduleTargetSelf || created[0].Enabled == nil || *created[0].Enabled {
		t.Fatalf("created self schedule = %#v", created)
	}
	if len(patches) != 4 {
		t.Fatalf("patch count = %d, patches=%#v", len(patches), patches)
	}
	if patches[0]["enabled"] != true || patches[1]["enabled"] != false {
		t.Fatalf("enable/disable patches = %#v", patches[:2])
	}
	if patches[2]["target_type"] != bridge.ScheduleTargetSubscription || patches[2]["target_id"] != "sub_2" {
		t.Fatalf("sub patch = %#v", patches[2])
	}
	if patches[3]["target_type"] != bridge.ScheduleTargetSelf || patches[3]["target_id"] != "" {
		t.Fatalf("self patch = %#v", patches[3])
	}
	pauseJSON := captureStdout(t, func() {
		runSchedule([]string{"pause", "--config", cfgPath, "--json"})
	})
	statusJSON := captureStdout(t, func() {
		runSchedule([]string{"status", "--config", cfgPath, "--json"})
	})
	if pausePath == "" || statusPath == "" || !strings.Contains(pauseJSON, `"schedule_enabled": false`) || !strings.Contains(statusJSON, `"daemon_running": false`) {
		t.Fatalf("pause/status json mismatch pausePath=%q statusPath=%q pause=%s status=%s", pausePath, statusPath, pauseJSON, statusJSON)
	}
	if len(unexpected) > 0 {
		t.Fatalf("unexpected requests: %v", unexpected)
	}
}

func TestScheduleCLIDefaultListEmpty(t *testing.T) {
	var listPath string
	var unexpected []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/schedules" {
			unexpected = append(unexpected, r.Method+" "+r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{})
			return
		}
		listPath = r.URL.Path
		_ = json.NewEncoder(w).Encode([]bridge.ScheduleView{})
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)
	out := captureStdout(t, func() {
		runSchedule([]string{"--config", cfgPath})
	})
	if listPath == "" || !strings.Contains(out, "no schedules configured") {
		t.Fatalf("default list mismatch path=%q output=%s", listPath, out)
	}
	if len(unexpected) > 0 {
		t.Fatalf("unexpected requests: %v", unexpected)
	}
}

func TestParseScheduleTiming(t *testing.T) {
	cronExpr, once, err := parseScheduleTiming(" 0 9 * * * ", "")
	if err != nil || cronExpr != "0 9 * * *" || once != nil {
		t.Fatalf("cron parse = %q, %#v, %v", cronExpr, once, err)
	}
	_, once, err = parseScheduleTiming("", "2026-07-15T18:30:00+08:00")
	if err != nil || once == nil || once.Format(time.RFC3339) != "2026-07-15T18:30:00+08:00" {
		t.Fatalf("RFC3339 parse = %#v, %v", once, err)
	}
	_, once, err = parseScheduleTiming("", "2026-07-15 18:30")
	wantLocal := time.Date(2026, 7, 15, 18, 30, 0, 0, time.Local)
	if err != nil || once == nil || !once.Equal(wantLocal) || once.Location() != time.Local {
		t.Fatalf("local parse = %#v, %v", once, err)
	}
	for _, tc := range []struct {
		cron string
		once string
	}{
		{},
		{cron: "0 9 * * *", once: "2026-07-15 18:30"},
		{once: "tomorrow"},
	} {
		if _, _, err := parseScheduleTiming(tc.cron, tc.once); err == nil {
			t.Fatalf("parseScheduleTiming(%q, %q) should fail", tc.cron, tc.once)
		}
	}
}

func TestDaemonCommandDelegatesToServerStartDaemon(t *testing.T) {
	args := daemonServerArgs([]string{"--config", "/tmp/cfg.yaml"})
	if len(args) != 3 || args[0] != "--config" || args[1] != "/tmp/cfg.yaml" || args[2] != "--start-daemon" {
		t.Fatalf("daemonServerArgs = %#v", args)
	}
}

func writeExecuteTestConfig(t *testing.T, serverURL string) string {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{
			DataDir:        filepath.Join(dir, "data"),
			ListenInterval: time.Second,
			ServerAddr:     serverURL,
		},
		Agents: map[string]dingconfig.AgentConfig{},
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(cfgPath, &cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func writeDetachedExecuteStart(t *testing.T, w http.ResponseWriter, itemID, execID string) {
	t.Helper()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"item_id": itemID,
		"exec_id": execID,
		"status":  "started",
		"prompt":  "执行 bridge 测试",
		"agent": map[string]any{
			"type": "detached-test-agent",
		},
	})
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	fn()
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	return buf.String()
}

func withStdin(t *testing.T, input string, fn func()) {
	t.Helper()
	old := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(input); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdin = r
	defer func() {
		os.Stdin = old
		_ = r.Close()
	}()
	fn()
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func waitForFileContains(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte(want)) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in %s", want, path)
}

func shellQuote(s string) string {
	return "'" + bytes.NewBufferString(s).String() + "'"
}

func TestRunProgressPropagatesHTTPAndOutputErrors(t *testing.T) {
	t.Setenv("CC_STAND_EXEC_ID", "")
	t.Setenv("CC_STAND_EXEC_SESSION_ID", "")
	for _, args := range [][]string{{"--bad-flag"}, {"--kind", "milestone", "--summary", "fact"}, {"--session-id", "s", "--summary", "fact"}, {"--session-id", "s", "--kind", "milestone"}} {
		if err := runProgressCommand(args, io.Discard); err == nil {
			t.Fatalf("invalid args accepted: %q", args)
		}
	}
	status := http.StatusConflict
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			http.Error(w, "synthetic lease conflict", status)
			return
		}
		json.NewEncoder(w).Encode(bridge.ExternalExecuteProgressResult{Status: "accepted", CurrentSequence: 1})
	}))
	defer srv.Close()
	args := []string{"--config", writeExecuteTestConfig(t, srv.URL), "--session-id", "synthetic", "--kind", "milestone", "--summary", "fact"}
	if err := runProgressCommand(args, io.Discard); err == nil || !strings.Contains(err.Error(), "上报执行进度失败") {
		t.Fatalf("HTTP error missing context: %v", err)
	}
	status = http.StatusOK
	writerErr := errors.New("synthetic writer failure")
	if err := runProgressCommand(args, progressErrorWriter{writerErr}); !errors.Is(err, writerErr) {
		t.Fatalf("output error = %v", err)
	}
}

type progressErrorWriter struct{ err error }

func (w progressErrorWriter) Write([]byte) (int, error) { return 0, w.err }

func TestReplyCommandForwardsQuoteTogetherWithAtOpenID(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/reply" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "sent"})
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	err := runReplyCommand([]string{
		"--config", cfgPath, "--item", "item-1",
		"--quote", "--message-id", "message-1",
		"--at-open-id", "open-member-2", "--stdin",
	}, strings.NewReader("引用成员甲的消息并@成员乙"), io.Discard)
	if err != nil {
		t.Fatalf("runReplyCommand = %v", err)
	}
	if body["quote"] != true {
		t.Fatalf("quote = %#v", body["quote"])
	}
	if body["message_id"] != "message-1" {
		t.Fatalf("message_id = %#v", body["message_id"])
	}
	atOpenIDs, ok := body["at_open_ids"].([]any)
	if !ok || len(atOpenIDs) != 1 || atOpenIDs[0] != "open-member-2" {
		t.Fatalf("at_open_ids = %#v", body["at_open_ids"])
	}
}
