package cursor

import (
	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestACPServer(t *testing.T)                      { acptest.Run() }
func writeFakeCursor(t *testing.T, dir string) string { return acptest.Binary(t, dir, "cursor-agent") }

func TestCursorACPLaunchModelHistoryAndPermissions(t *testing.T) {
	root := t.TempDir()
	record := filepath.Join(root, "requests.jsonl")
	a, err := New(map[string]any{
		"cursor_bin": writeFakeCursor(t, root), "work_dir": root,
		"model": "test-model", "system_prompt": "BRIDGE CONTRACT",
	})
	if err != nil {
		t.Fatal(err)
	}
	a.(*Agent).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record})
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
				t.Fatalf("Cursor launch args = %v", args)
			}
		case "initialize":
			// Cursor's session/set_model silently rejects every model id unless
			// the client advertised parameterizedModelPicker at initialize time.
			caps, _ := request.Params["clientCapabilities"].(map[string]any)
			meta, _ := caps["_meta"].(map[string]any)
			if meta["parameterizedModelPicker"] != true {
				t.Fatalf("initialize clientCapabilities._meta = %#v", caps["_meta"])
			}
		case "session/set_model":
			models++
			if request.Params["modelId"] != "test-model" {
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

func TestCursorAvailableModelsUsesACPCatalog(t *testing.T) {
	root := t.TempDir()
	responses := filepath.Join(root, "responses.json")
	payload := map[string]any{"session/new": []any{map[string]any{
		"sessionId": "probe-session",
		"configOptions": []any{map[string]any{
			"type": "select", "id": "model", "name": "Model", "currentValue": "default",
			"options": []any{
				map[string]any{"value": "default", "name": "Auto"},
				map[string]any{"value": "composer-2.5", "name": "Composer 2.5"},
			},
		}},
	}}}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(responses, data, 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(map[string]any{"cursor_bin": writeFakeCursor(t, root), "work_dir": root})
	if err != nil {
		t.Fatal(err)
	}
	a.(*Agent).SetSessionEnv([]string{"ACP_TEST_RESPONSES_FILE=" + responses})
	models := a.(*Agent).AvailableModels(context.Background())
	if len(models) != 2 || models[0].Name != "default" || models[0].Desc != "Auto" || models[1].Name != "composer-2.5" {
		t.Fatalf("AvailableModels() = %#v, want the ACP-advertised catalog", models)
	}
}

func TestCursorACPSessionListIsScoped(t *testing.T) {
	root := t.TempDir()
	a, err := New(map[string]any{"cursor_bin": writeFakeCursor(t, root), "work_dir": root})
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
