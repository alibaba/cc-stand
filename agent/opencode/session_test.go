package opencode

import (
	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestACPServer(t *testing.T) { acptest.Run() }

func TestOpenCodeACPLaunchAndSessionConfiguration(t *testing.T) {
	root := t.TempDir()
	record := filepath.Join(root, "requests.jsonl")
	a, err := New(map[string]any{"cmd": acptest.Binary(t, root, "opencode"), "work_dir": root, "model": "provider/model", "agent": "plan", "mode": "yolo", "system_prompt": "BRIDGE CONTRACT"})
	if err != nil {
		t.Fatal(err)
	}
	a.(*Agent).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_ENV=subscription"})
	session, err := a.StartSession(context.Background(), agentruntime.ContinueSession)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if session.CurrentSessionID() != "" {
		t.Fatal("continue sentinel treated as provider ID")
	}
	if err := session.Send("TOOLS", []agentruntime.ImageAttachment{{Data: []byte{1, 2}, MimeType: "image/png"}}, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, session)
	var use, result int
	for _, event := range events {
		switch event.Type {
		case agentruntime.EventToolUse:
			use++
			if event.ToolCallID != "tool-1" || event.ToolName != "Run tests" {
				t.Fatalf("tool use = %#v", event)
			}
		case agentruntime.EventToolResult:
			result++
			if event.ToolCallID != "tool-1" || event.ToolName != "Run tests" || event.ToolResult != "passed" {
				t.Fatalf("tool result = %#v", event)
			}
		}
	}
	if use != 1 || result != 1 || events[len(events)-1].Type != agentruntime.EventResult {
		t.Fatalf("turn event order = %#v", events)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	canonical, _ := acpsession.CanonicalWorkDir(root)
	requests := acptest.Read(t, record)
	model, mode, prompt := false, false, false
	for _, request := range requests {
		switch request.Method {
		case "launch":
			args := request.Params["args"].([]any)
			if request.Params["cwd"] != canonical || request.Params["testEnv"] != "subscription" || args[len(args)-3] != "acp" || args[len(args)-2] != "--cwd" || args[len(args)-1] != canonical {
				t.Fatalf("launch = %#v", request.Params)
			}
		case "session/new":
			if request.Params["cwd"] != canonical {
				t.Fatalf("session cwd = %#v", request.Params)
			}
		case "session/set_model":
			model = request.Params["modelId"] == "provider/model"
		case "session/set_mode":
			mode = request.Params["modeId"] == "plan"
		case "session/prompt":
			blocks := request.Params["prompt"].([]any)
			prompt = len(blocks) == 2 && blocks[0].(map[string]any)["text"] == "BRIDGE CONTRACT\n\nTOOLS" && blocks[1].(map[string]any)["type"] == "image"
		}
	}
	if !model || !mode || !prompt {
		t.Fatalf("model/mode/prompt = %v/%v/%v", model, mode, prompt)
	}
}

func TestOpenCodeACPListUsesExactCWD(t *testing.T) {
	root := t.TempDir()
	a := &Agent{cmd: acptest.Binary(t, root, "opencode"), workDir: root, activeIdx: -1}
	sessions, err := a.ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != "listed" || !sessions[0].Resumable || sessions[0].Status != agentruntime.AgentSessionStatusUnknown {
		t.Fatalf("sessions = %#v", sessions)
	}
}

func TestDeleteSessionUsesConfiguredEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command fixture")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "delete-session")
	script := "#!/bin/sh\n[ \"$1 $2 $3\" = \"session delete synthetic-session\" ] || exit 2\n[ \"$ACP_TEST_ENV\" = configured ] || exit 3\n[ \"$PWD\" = \"$ACP_TEST_CWD\" ] || exit 4\n"
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cwd, err := acpsession.CanonicalWorkDir(root)
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{cmd: bin, workDir: cwd, activeIdx: 0, providers: []agentruntime.ProviderConfig{{Env: map[string]string{"ACP_TEST_ENV": "configured"}}}}
	a.SetSessionEnv([]string{"ACP_TEST_CWD=" + cwd})
	if err := a.DeleteSession(t.Context(), "synthetic-session"); err != nil {
		t.Fatal(err)
	}
	a.SetSessionEnv([]string{"ACP_TEST_CWD=/wrong"})
	if err := a.DeleteSession(t.Context(), "synthetic-session"); err == nil || !strings.Contains(err.Error(), "delete session") {
		t.Fatalf("delete error = %v", err)
	}
}
