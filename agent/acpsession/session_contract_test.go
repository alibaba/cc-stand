package acpsession

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"cc-stand/agent/runtime"
	"cc-stand/internal/acptest"
	acp "github.com/coder/acp-go-sdk"
)

func TestACPServer(t *testing.T) { acptest.Run() }

func testConfig(t *testing.T) (Config, string) {
	t.Helper()
	root := t.TempDir()
	record := filepath.Join(root, "requests.jsonl")
	return Config{
		Command: os.Args[0], WorkDir: root,
		Args: func(_, _ string) []string { return []string{"-test.run=^TestACPServer$", "--", acptest.Marker} },
		Env:  agentruntime.MergeEnv(os.Environ(), []string{"CC_STAND_ACP_RECORD=" + record}),
	}, record
}

func TestForkSessionUsesNativeForkAndNeverPromptsSource(t *testing.T) {
	cfg, record := testConfig(t)
	cfg.Env = append(cfg.Env, "ACP_TEST_FORK_SUPPORTED=1")
	s, err := NewForkSession(context.Background(), cfg, "source-session")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("fork task", nil, nil); err != nil {
		t.Fatal(err)
	}
	acptest.Turn(t, s)
	if got := s.CurrentSessionID(); got != "acp-test-forked-session" {
		t.Fatalf("forked session id = %q", got)
	}
	methods := map[string]bool{}
	for _, message := range acptest.Read(t, record) {
		methods[message.Method] = true
		if message.Method == "session/fork" && message.Params["sessionId"] != "source-session" {
			t.Fatalf("fork source = %v", message.Params["sessionId"])
		}
		if message.Method == "session/prompt" && message.Params["sessionId"] != "acp-test-forked-session" {
			t.Fatalf("prompt targeted source: %v", message.Params["sessionId"])
		}
	}
	if !methods["session/fork"] || methods["session/load"] || methods["session/resume"] {
		t.Fatalf("wrong fork methods: %v", methods)
	}
}

func TestForkSessionUsesAdvertisedModelConfig(t *testing.T) {
	responses := modelConfigOpenFixture("session/fork", []any{
		modelConfigSelectFixture("model", "native", true, "native", opaqueModelConfigValue),
	})
	responses["session/fork"][0].(map[string]any)["sessionId"] = "acp-test-forked-session"
	responses["session/set_config_option"] = []any{map[string]any{"configOptions": []any{
		modelConfigSelectFixture("model", opaqueModelConfigValue, true, "native", opaqueModelConfigValue),
	}}}
	cfg, record := scriptedConfig(t, responses)
	cfg.Env = append(cfg.Env, "ACP_TEST_FORK_SUPPORTED=1")
	cfg.Model, cfg.ModelConfigID = opaqueModelConfigValue, "model"
	s, err := NewForkSession(t.Context(), cfg, "source-session")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Send("fork task", nil, nil); err != nil {
		t.Fatal(err)
	}
	acptest.Turn(t, s)
	counts := requestCounts(t, record)
	if counts["session/fork"] != 1 || counts["session/set_config_option"] != 1 || counts["session/set_model"] != 0 || counts["session/prompt"] != 1 {
		t.Fatalf("fork model config requests = %v", counts)
	}
	for _, message := range acptest.Read(t, record) {
		if message.Method == "session/set_config_option" {
			want := map[string]any{"configId": "model", "sessionId": "acp-test-forked-session", "value": opaqueModelConfigValue}
			if !reflect.DeepEqual(message.Params, want) {
				t.Fatalf("fork config request = %#v, want %#v", message.Params, want)
			}
		}
	}
}

func TestForkSessionRejectsMissingProviderCapabilityBeforePrompt(t *testing.T) {
	cfg, record := testConfig(t)
	s, err := NewForkSession(context.Background(), cfg, "source-session")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("fork task", nil, nil); err == nil || !strings.Contains(err.Error(), "session/fork") {
		t.Fatalf("missing fork capability error = %v", err)
	}
	for _, message := range acptest.Read(t, record) {
		if message.Method == "session/prompt" {
			t.Fatal("prompt sent without fork capability")
		}
	}
}

func TestSessionCancelDrainsTurnAndCapturedCancelCannotReachNextTurn(t *testing.T) {
	cfg, record := testConfig(t)
	s, err := NewSession(context.Background(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("WAIT", nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-s.Events():
		if event.Content != "waiting" {
			t.Fatalf("first event = %#v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("prompt did not start")
	}
	interrupt, ok := s.CaptureTurnInterrupt()
	if !ok {
		t.Fatal("no captured turn")
	}
	if err := s.Send("overlap", nil, nil); err == nil {
		t.Fatal("overlapping prompt accepted")
	}
	if err := interrupt(); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	if len(events) != 2 || events[0].Content != "cancel tail" || events[1].Type != agentruntime.EventError {
		t.Fatalf("cancelled turn = %#v", events)
	}
	if !errors.Is(events[1].Error, context.Canceled) {
		t.Fatalf("cancelled prompt must retain the cancellation cause: %v", events[1].Error)
	}
	if err := s.Send("next", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := interrupt(); err != nil {
		t.Fatal(err)
	}
	events = acptest.Turn(t, s)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventResult || last.Content != "answer:next" {
		t.Fatalf("next turn = %#v", events)
	}
	cancels := 0
	for _, m := range acptest.Read(t, record) {
		if m.Method == "session/cancel" {
			cancels++
		}
	}
	if cancels != 1 {
		t.Fatalf("cancel notifications = %d", cancels)
	}
}

func TestSessionDisconnectHasOneTerminalAndDoesNotReplayPrompt(t *testing.T) {
	cfg, record := testConfig(t)
	s, err := NewSession(context.Background(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("DISCONNECT", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	if len(events) != 1 || events[0].Type != agentruntime.EventError {
		t.Fatalf("disconnect = %#v", events)
	}
	if err := s.Send("retry", nil, nil); err == nil {
		t.Fatal("disconnected session accepted another prompt")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if event, ok := <-s.Events(); ok {
		t.Fatalf("extra event after disconnect = %#v", event)
	}
	prompts := 0
	for _, m := range acptest.Read(t, record) {
		if m.Method == "session/prompt" {
			prompts++
		}
	}
	if prompts != 1 {
		t.Fatalf("prompt was replayed %d times", prompts)
	}
}

func TestSessionPrefersAdvertisedResumeAndDurableID(t *testing.T) {
	cfg, record := testConfig(t)
	cfg.Env = append(cfg.Env, "ACP_TEST_RESUME_SUPPORTED=1")
	cfg.PersistentID = "durable-provider-key"
	s, err := NewSession(context.Background(), cfg, "wire-session-id")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("current", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	for _, event := range events {
		if event.SessionID != "durable-provider-key" || strings.Contains(event.Content, "historical replay") {
			t.Fatalf("resume event = %#v", event)
		}
	}
	resume := 0
	for _, m := range acptest.Read(t, record) {
		if m.Method == "session/load" || m.Method == "session/new" {
			t.Fatalf("wrong resume route %s", m.Method)
		}
		if m.Method == "session/resume" {
			resume++
			if m.Params["sessionId"] != "wire-session-id" {
				t.Fatalf("wire ID = %#v", m.Params)
			}
		}
	}
	if resume != 1 {
		t.Fatalf("resume count = %d", resume)
	}
}

func TestSessionRejectsNullRestoreWithoutPromptOrNewSession(t *testing.T) {
	for _, method := range []string{"session/load", "session/resume"} {
		t.Run(method, func(t *testing.T) {
			cfg, record := testConfig(t)
			cfg.Env = append(cfg.Env, "ACP_TEST_NULL_RESTORE=1")
			if method == "session/resume" {
				cfg.Env = append(cfg.Env, "ACP_TEST_RESUME_ONLY=1")
			}
			s, err := NewSession(context.Background(), cfg, "existing")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.Send("must not execute", nil, nil); err == nil || !strings.Contains(err.Error(), "null from "+method) {
				t.Fatalf("restore error = %v", err)
			}
			for _, m := range acptest.Read(t, record) {
				if m.Method == "session/new" || m.Method == "session/prompt" {
					t.Fatalf("invalid restore led to %s", m.Method)
				}
			}
		})
	}
}

func TestProviderRPCErrorsDoNotExposePrivatePayloads(t *testing.T) {
	for _, method := range []string{"initialize", "session/new", "session/list", "session/prompt"} {
		t.Run(method, func(t *testing.T) {
			cfg, _ := testConfig(t)
			cfg.Env = append(cfg.Env, "ACP_TEST_ERROR_METHOD="+method)
			var err error
			if method == "session/list" {
				_, err = ListSessions(context.Background(), cfg)
			} else {
				var s *Session
				s, err = NewSession(context.Background(), cfg, "")
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				err = s.Send("synthetic", nil, nil)
				if err == nil {
					events := acptest.Turn(t, s)
					err = events[len(events)-1].Error
				}
			}
			if err == nil || !strings.Contains(err.Error(), "ACP code -32603") || strings.Contains(err.Error(), "synthetic-private") {
				t.Fatalf("public RPC error = %v", err)
			}
			if IsPromptInternalError(err) != (method == "session/prompt") {
				t.Fatal("wire internal error classified for the wrong recovery boundary")
			}
		})
	}
}

func TestToolFinalUpdateRetainsCompletedInputAndName(t *testing.T) {
	sink := newEventSink(4)
	c := newClient(context.Background(), t.TempDir(), "default", nil, sink)
	c.beginTurn()
	c.updateTool("tool", "bash", map[string]any{"cwd": "/synthetic"}, nil, nil, acp.ToolCallStatusPending, "session")
	c.updateTool("tool", "Run command", map[string]any{"command": "pwd"}, "result", nil, acp.ToolCallStatusCompleted, "session")
	c.updateTool("tool", "duplicate", nil, "duplicate", nil, acp.ToolCallStatusCompleted, "session")
	if len(sink.ch) != 2 {
		t.Fatalf("tool event count = %d", len(sink.ch))
	}
	<-sink.ch
	result := <-sink.ch
	if result.ToolName != "Run command" || result.ToolInputRaw["command"] != "pwd" || result.ToolResult != "result" {
		t.Fatalf("final tool event = %#v", result)
	}
}

func TestInitializeRetryIsOnlyBeforeSessionCreation(t *testing.T) {
	// Inject a long first response instead of making provider startup race a
	// 200 ms budget, which can expire before the fixture receives initialize.
	cfg, record := faultConfig(t, map[string][]acptest.Fault{"initialize": {{DelayMS: 10000}}})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := newClient(ctx, cfg.WorkDir, "default", cfg.Env, nil)
	p, err := startProcessWithPolicy(ctx, cfg, client, startPolicy{initializeTimeout: 3 * time.Second, initializeAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	launches, initializes := 0, 0
	for _, m := range acptest.Read(t, record) {
		if m.Method == "launch" {
			launches++
		}
		if m.Method == "initialize" {
			initializes++
		}
		if m.Method == "session/new" || m.Method == "session/prompt" {
			t.Fatalf("initialization created a session: %s", m.Method)
		}
	}
	if launches != 2 || initializes != 2 {
		t.Fatalf("launches=%d initializes=%d", launches, initializes)
	}
}

func TestListLaunchIsPrivateAndRemoved(t *testing.T) {
	cfg, record := testConfig(t)
	rows, err := ListSessions(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "listed" {
		t.Fatalf("list rows = %#v", rows)
	}
	for _, m := range acptest.Read(t, record) {
		if m.Method == "session/new" || m.Method == "session/prompt" {
			t.Fatalf("discovery started execution: %s", m.Method)
		}
		if m.Method == "launch" {
			cwd := m.Params["cwd"].(string)
			if cwd == cfg.WorkDir {
				t.Fatal("discovery launched inside workspace")
			}
			if _, err := os.Stat(cwd); !os.IsNotExist(err) {
				t.Fatalf("discovery directory remains: %v", err)
			}
		}
	}
}

func TestSessionOwnerCancellationAndConcurrentClose(t *testing.T) {
	cfg, _ := testConfig(t)
	ctx, cancel := context.WithCancel(context.Background())
	s, err := NewSession(ctx, cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send("WAIT", nil, nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = s.Close() }()
	}
	closed := make(chan struct{})
	go func() { wg.Wait(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(8 * time.Second):
		t.Fatal("concurrent Close blocked")
	}
	if s.Alive() {
		t.Fatal("cancelled session remains alive")
	}
	if err := s.Send("late", nil, nil); err == nil {
		t.Fatal("closed session accepted a prompt")
	}
}
