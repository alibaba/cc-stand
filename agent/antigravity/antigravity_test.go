package antigravity

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"cc-stand/agent/runtime"
	"cc-stand/internal/acptest"
)

func TestACPServer(t *testing.T) { acptest.Run() }

func fixture(t *testing.T, mode string) (*Agent, string) {
	t.Helper()
	root := t.TempDir()
	record := filepath.Join(root, "requests.jsonl")
	t.Setenv("CC_STAND_ACP_RECORD", record)
	t.Setenv("ACP_TEST_ENV", "")
	a, err := agentruntime.DefaultRegistry.Create("antigravity", map[string]any{
		"work_dir": filepath.Join(root, "working directory"), "agy_bin": acptest.Binary(t, root, "agy"),
		"system_prompt": "bridge contract", "mode": mode,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.(agentruntime.StartBoundSessionEnv); !ok {
		t.Fatal("proxy must refresh turn capabilities by reopening the child")
	}
	if _, ok := a.(agentruntime.ExternalSessionDiscoverer); ok {
		t.Fatal("session/list must not opt in to external takeover")
	}
	return a.(*Agent), record
}

func start(t *testing.T, a *Agent, id string) agentruntime.AgentSession {
	t.Helper()
	s, err := a.StartSession(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func result(t *testing.T, s agentruntime.AgentSession, prompt, want string) {
	t.Helper()
	if err := s.Send(prompt, nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventResult || !last.Done || last.Content != want || last.SessionID != "acp-test-session" {
		t.Fatalf("unexpected result: %#v", last)
	}
}

func TestNativeACPContinuity(t *testing.T) {
	t.Setenv("ACP_TEST_RESUME_SUPPORTED", "1")
	a, record := fixture(t, "default")
	env := []string{"ACP_TEST_ENV=first"}
	a.SetSessionEnv(env)
	env[0] = "ACP_TEST_ENV=mutated"
	s := start(t, a, "")
	a.SetSessionEnv([]string{"ACP_TEST_ENV=next"})
	result(t, s, "one", "answer:bridge contract\n\none")
	result(t, s, "two", "answer:two")
	id := s.CurrentSessionID()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	resumed := start(t, a, id)
	result(t, resumed, "three", "answer:bridge contract\n\nthree")
	cwd, err := filepath.EvalSymlinks(a.cfg.WorkDir)
	if err != nil {
		t.Fatal(err)
	}
	var methods, launches []string
	for _, req := range acptest.Read(t, record) {
		switch req.Method {
		case "launch":
			args := req.Params["args"].([]any)
			if len(args) < 2 || args[len(args)-2] != acptest.Marker || args[len(args)-1] != "acp" || req.Params["cwd"] != cwd {
				t.Fatalf("unexpected agy launch: %v", req.Params)
			}
			launches = append(launches, req.Params["testEnv"].(string))
		case "session/new", "session/resume", "session/load":
			if req.Params["cwd"] != cwd || (req.Method != "session/new" && req.Params["sessionId"] != id) {
				t.Fatalf("incorrect session binding: %v", req)
			}
			methods = append(methods, req.Method)
		case "session/prompt":
			if req.Params["sessionId"] != id {
				t.Fatal("prompt crossed session boundaries")
			}
			methods = append(methods, req.Method)
		}
	}
	if !slices.Equal(launches, []string{"first", "next"}) || !slices.Equal(methods, []string{
		"session/new", "session/prompt", "session/prompt", "session/resume", "session/prompt",
	}) {
		t.Fatalf("launches %v, session calls %v", launches, methods)
	}
}

func TestPermissionScope(t *testing.T) {
	for _, mode := range []string{"bypassPermissions", "yolo", "default", "", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			a, _ := fixture(t, mode)
			s := start(t, a, "")
			if mode == "bypassPermissions" || mode == "yolo" {
				result(t, s, "PERMISSION", "once")
				return
			}
			if err := s.Send("PERMISSION", nil, nil); err != nil {
				t.Fatal(err)
			}
			select {
			case e := <-s.Events():
				if e.Type != agentruntime.EventPermissionRequest {
					t.Fatalf("permission was not delegated: %v", e.Type)
				}
				if err := s.RespondPermission(e.RequestID, agentruntime.PermissionResult{Behavior: "deny"}); err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no permission request")
			}
			events := acptest.Turn(t, s)
			if last := events[len(events)-1]; last.Type != agentruntime.EventResult || last.Content != "<nil>" {
				t.Fatalf("denial unexpectedly selected an allow option: %#v", last)
			}
		})
	}
}

func TestModelSelectionAndScope(t *testing.T) {
	a, record := fixture(t, "default")
	script := filepath.Join(t.TempDir(), "replies.json")
	data := `{
		"session/new":[{"sessionId":"acp-test-session","configOptions":[{"id":"model","type":"select","name":"Model","currentValue":"standard","options":[{"name":"Fast","value":"fast"}]}]}],
		"session/set_config_option":[{"configOptions":[{"id":"model","type":"select","name":"Model","currentValue":"fast","options":[{"name":"Fast","value":"fast"}]}]}]
	}`
	if err := os.WriteFile(script, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACP_TEST_RESPONSES_FILE", script)
	a.SetSessionEnv([]string{"ACP_TEST_ENV=private-turn"})
	models := a.AvailableModels(t.Context())
	if len(models) != 1 || models[0].Name != "fast" {
		t.Fatalf("models = %+v", models)
	}
	a.SetModel("fast")
	result(t, start(t, a, ""), "check", "answer:bridge contract\n\ncheck")
	a.SetModel("unavailable")
	if err := start(t, a, "").Send("never delivered", nil, nil); err == nil {
		t.Fatal("unadvertised model was accepted")
	}
	list, err := a.ListSessions(t.Context())
	if err != nil || len(list) != 1 || list[0].ID != "listed" {
		t.Fatalf("session list = %v, %v", list, err)
	}
	var calls, launches []string
	for _, req := range acptest.Read(t, record) {
		switch req.Method {
		case "launch":
			launches = append(launches, req.Params["testEnv"].(string))
		case "session/set_config_option":
			if req.Params["configId"] != "model" || req.Params["value"] != "fast" {
				t.Fatalf("model selection = %v", req.Params)
			}
			calls = append(calls, req.Method)
		case "session/set_model", "session/prompt":
			calls = append(calls, req.Method)
		}
	}
	if !slices.Equal(launches, []string{"", "private-turn", "private-turn", ""}) {
		t.Fatalf("turn bindings leaked across discovery: %v", launches)
	}
	if !slices.Equal(calls, []string{"session/set_config_option", "session/prompt"}) {
		t.Fatalf("unexpected model or prompt calls: %v", calls)
	}
}

func TestMissingCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, bin := range []any{"", filepath.Join(t.TempDir(), "private-name"), 42} {
		_, err := New(map[string]any{"agy_bin": bin})
		if err == nil || !strings.Contains(err.Error(), "agy_bin") || strings.Contains(err.Error(), "private-name") {
			t.Fatalf("expected safe installation hint, got %v", err)
		}
	}
}
