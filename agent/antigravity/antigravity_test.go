package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestACPServer(t *testing.T) { acptest.Run() }

func openSession(t *testing.T, ag agentruntime.Agent, id string) agentruntime.AgentSession {
	t.Helper()
	s, err := ag.StartSession(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func send(t *testing.T, s agentruntime.AgentSession, prompt string) []agentruntime.Event {
	t.Helper()
	if err := s.Send(prompt, nil, nil); err != nil {
		t.Fatal(err)
	}
	return acptest.Turn(t, s)
}

func TestAntigravityACPManagedSession(t *testing.T) {
	dir := t.TempDir()
	cwd, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	bin := acptest.Binary(t, t.TempDir(), "agy")
	record := filepath.Join(t.TempDir(), "acp.jsonl")
	const model = "fixture-model-high" // Existing agy model ID including effort.
	def := Definition()
	if !def.Prompt.SystemPrompt || def.Prompt.Contract != "antigravity/acp-bridge-prompt/v1" {
		t.Fatalf("wrong prompt contract for the new transport: %+v", def.Prompt)
	}
	ag, err := def.New(map[string]any{"antigravity_bin": bin, "work_dir": dir, "model": model, "mode": "bypassPermissions", "system_prompt": "BRIDGE"})
	if err != nil {
		t.Fatal(err)
	}
	if _, external := ag.(agentruntime.ExternalSessionDiscoverer); external {
		t.Fatal("Antigravity has not opted into external session takeover")
	}
	ag.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_RESUME_SUPPORTED=1", "ACP_TEST_ENV=first"})
	s := openSession(t, ag, "")
	events := send(t, s, "TOOLS")
	last := events[len(events)-1]
	sid := last.SessionID
	if last.Type != agentruntime.EventResult || !last.Done || last.Content != "answer:BRIDGE\n\nTOOLS" ||
		sid != "acp-test-session" || s.CurrentSessionID() != sid || last.InputTokens != 30 || last.OutputTokens != 7 {
		t.Fatalf("first result = %+v", last)
	}
	var toolCalls, toolResults int
	for _, e := range events {
		switch e.Type {
		case agentruntime.EventToolUse:
			toolCalls++
			if e.ToolCallID != "tool-1" || e.SessionID != sid {
				t.Fatal("tool call lost its identity")
			}
		case agentruntime.EventToolResult:
			toolResults++
			if e.ToolCallID != "tool-1" || e.SessionID != sid || e.ToolResult != "passed" {
				t.Fatalf("tool result = %+v", e)
			}
		}
	}
	if toolCalls != 1 || toolResults != 1 {
		t.Fatalf("tool calls/results = %d/%d", toolCalls, toolResults)
	}
	events = send(t, s, "PERMISSION")
	if got := events[len(events)-1]; got.Type != agentruntime.EventResult || got.Content != "once" || got.SessionID != sid {
		t.Fatalf("automatic permission = %+v, want allow_once", got)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ag.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_RESUME_SUPPORTED=1", "ACP_TEST_ENV=second"})
	resumed := openSession(t, ag, sid)
	const followUp = "Explain this message: didn't answer after 3 tries. Provider said: HTTP 404."
	events = send(t, resumed, followUp)
	if got := events[len(events)-1]; got.Type != agentruntime.EventResult || got.Content != "answer:BRIDGE\n\n"+followUp || got.SessionID != sid {
		t.Fatalf("resumed result = %+v", got)
	}

	var calls, prompts, env []string
	for _, req := range acptest.Read(t, record) {
		if req.Method == "" { // Client's answer to session/request_permission.
			continue
		}
		calls = append(calls, req.Method)
		switch req.Method {
		case "launch":
			args := req.Params["args"].([]any)
			pos := slices.Index(args, any(acptest.Marker))
			if pos < 0 || len(args[pos+1:]) != 1 || args[pos+1] != "acp" || req.Params["cwd"] != cwd {
				t.Fatalf("unexpected agy invocation: %v", req.Params)
			}
			env = append(env, req.Params["testEnv"].(string))
		case "session/new", "session/resume":
			if req.Params["cwd"] != cwd || (req.Method == "session/resume" && req.Params["sessionId"] != sid) {
				t.Fatalf("wrong session scope: %+v", req)
			}
		case "session/set_model":
			if req.Params["modelId"] != model || req.Params["sessionId"] != sid {
				t.Fatalf("model selection = %v", req.Params)
			}
		case "session/prompt":
			prompts = append(prompts, req.Params["prompt"].([]any)[0].(map[string]any)["text"].(string))
		}
	}
	want := strings.Fields("launch initialize session/new session/set_model session/prompt session/prompt launch initialize session/resume session/set_model session/prompt")
	if !slices.Equal(calls, want) || !slices.Equal(env, []string{"first", "second"}) ||
		!slices.Equal(prompts, []string{"BRIDGE\n\nTOOLS", "PERMISSION", "BRIDGE\n\n" + followUp}) {
		t.Fatalf("calls=%v, environment=%v, prompts=%q", calls, env, prompts)
	}
}

func TestAntigravityACPManualPermissionAndCancellation(t *testing.T) {
	dir := t.TempDir()
	ag, err := New(map[string]any{"agy_bin": acptest.Binary(t, dir, "agy"), "work_dir": dir})
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "acp.jsonl")
	ag.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record})
	s := openSession(t, ag, "")
	if err := s.Send("PERMISSION", nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-s.Events():
		if ev.Type != agentruntime.EventPermissionRequest || ev.RequestID == "" {
			t.Fatalf("manual mode did not request permission: %+v", ev)
		}
		if err := s.RespondPermission(ev.RequestID, agentruntime.PermissionResult{Behavior: "deny"}); err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for permission request")
	}
	events := acptest.Turn(t, s)
	if last := events[len(events)-1]; last.Type != agentruntime.EventResult {
		t.Fatalf("denied permission = %+v", last)
	}
	denied := slices.ContainsFunc(acptest.Read(t, record), func(m acptest.Message) bool {
		outcome, _ := m.Result["outcome"].(map[string]any)
		return m.ID == "permission-1" && outcome["outcome"] == "cancelled" && outcome["optionId"] == nil
	})
	if !denied {
		t.Fatal("denial must cancel the ACP permission request without choosing an allow option")
	}
	if err := s.Send("WAIT", nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-s.Events():
		if e.Type != agentruntime.EventText || e.Content != "waiting" {
			t.Fatalf("expected active turn, got %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for active turn")
	}
	if err := s.Send("overlap", nil, nil); err == nil {
		t.Fatal("accepted overlapping turn")
	}
	if err := s.(agentruntime.Interruptible).Interrupt(); err != nil {
		t.Fatal(err)
	}
	events = acptest.Turn(t, s)
	if last := events[len(events)-1]; last.Type != agentruntime.EventError || !errors.Is(last.Error, context.Canceled) {
		t.Fatalf("expected a cancelled prompt: %+v", last)
	}
}

func TestAntigravityACPModelCatalogAndInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	bin := acptest.Binary(t, dir, "agy")
	record := filepath.Join(dir, "acp.jsonl")
	replies := filepath.Join(dir, "responses.json")
	if err := os.WriteFile(replies, []byte(`{"session/new":[{"sessionId":"acp-test-session","configOptions":[{"id":"model","type":"select","name":"Model","currentValue":"base-model","options":[{"value":"base-model","name":"Base model"}]}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ag, err := New(map[string]any{"agy_bin": bin, "work_dir": dir, "model": "invalid"})
	if err != nil {
		t.Fatal(err)
	}
	ag.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_RESPONSES_FILE=" + replies, "ACP_TEST_ERROR_METHOD=session/set_model"})
	if got := ag.(agentruntime.ModelSwitcher).AvailableModels(t.Context()); len(got) != 1 || got[0].Name != "base-model" {
		t.Fatalf("ACP model catalog = %+v", got)
	}
	s := openSession(t, ag, "")
	if err := s.Send("must not run", nil, nil); err == nil || !strings.Contains(err.Error(), "set model") {
		t.Fatalf("invalid model = %v", err)
	}
	for _, req := range acptest.Read(t, record) {
		if req.Method == "session/prompt" {
			t.Fatal("delivered a prompt despite rejected model selection")
		}
	}
}
