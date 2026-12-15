package hermes

import (
	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestACPServer(t *testing.T)                      { acptest.Run() }
func writeFakeHermes(t *testing.T, dir string) string { return acptest.Binary(t, dir, "hermes") }
func waitForResult(t *testing.T, session *acpsession.Session) agentruntime.Event {
	t.Helper()
	events := acptest.Turn(t, session)
	result := events[len(events)-1]
	if result.Type != agentruntime.EventResult {
		t.Fatalf("ACP result: %#v", result)
	}
	return result
}

func TestHermesACPLaunchModelHistoryAndPermissions(t *testing.T) {
	root := t.TempDir()
	record := filepath.Join(root, "requests.jsonl")
	a, err := New(map[string]any{
		"hermes_bin": writeFakeHermes(t, root), "work_dir": root,
		"model": "test-model", "provider": "custom:test", "system_prompt": "BRIDGE CONTRACT",
		"env": map[string]string{"CC_STAND_ACP_RECORD": record},
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := a.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for _, prompt := range []string{"first", "second", "PERMISSION"} {
		if err := session.Send(prompt, nil, nil); err != nil {
			t.Fatal(err)
		}
		events := acptest.Turn(t, session)
		last := events[len(events)-1]
		if last.Type != agentruntime.EventResult {
			t.Fatalf("terminal = %#v", last)
		}
		if prompt == "PERMISSION" && last.Content != "once" {
			t.Fatalf("automatic permission = %q", last.Content)
		}
	}
	id := session.CurrentSessionID()
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := a.StartSession(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if err := resumed.Send("third", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, resumed)
	for _, event := range events {
		if strings.Contains(event.Content, "historical replay") {
			t.Fatal("load replay leaked into current turn")
		}
	}
	requests := acptest.Read(t, record)
	var prompts []string
	loads, models := 0, 0
	canonical, _ := acpsession.CanonicalWorkDir(root)
	for _, request := range requests {
		switch request.Method {
		case "launch":
			if request.Params["cwd"] != canonical {
				t.Fatalf("process cwd = %v", request.Params["cwd"])
			}
			args := request.Params["args"].([]any)
			if args[len(args)-1] != "acp" {
				t.Fatalf("Hermes launch args = %v", args)
			}
		case "session/set_model":
			models++
			if request.Params["modelId"] != "custom:test:test-model" {
				t.Fatalf("model choice = %v", request.Params)
			}
		case "session/load":
			loads++
		case "session/prompt":
			prompts = append(prompts, request.Params["prompt"].([]any)[0].(map[string]any)["text"].(string))
		}
	}
	if loads != 1 || models != 2 {
		t.Fatalf("load/model calls = %d/%d", loads, models)
	}
	if len(prompts) != 4 || prompts[0] != "BRIDGE CONTRACT\n\nfirst" || prompts[1] != "second" || prompts[3] != "BRIDGE CONTRACT\n\nthird" {
		t.Fatalf("prompt carriage = %q", prompts)
	}
}

func TestHermesACPSessionListIsScoped(t *testing.T) {
	root := t.TempDir()
	a, err := New(map[string]any{"hermes_bin": writeFakeHermes(t, root), "work_dir": root})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := a.ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != "listed" || !sessions[0].Resumable || sessions[0].Status != agentruntime.AgentSessionStatusUnknown {
		t.Fatalf("sessions = %#v", sessions)
	}
}
