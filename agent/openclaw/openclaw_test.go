package openclaw

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestACPServer(t *testing.T) { acptest.Run() }

func fakeAgent(t *testing.T) (*Agent, string) {
	t.Helper()
	root := t.TempDir()
	record := filepath.Join(root, "requests.jsonl")
	a, err := New(map[string]any{"openclaw_bin": acptest.Binary(t, root, "openclaw"), "work_dir": root, "model": "provider/model", "system_prompt": "BRIDGE CONTRACT", "env": map[string]string{
		"CC_STAND_ACP_RECORD": record, "ACP_TEST_GATEWAY_STATE": filepath.Join(root, "gateway.json"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	return a.(*Agent), record
}

func TestOpenClawCreatesAndResumesGatewayKey(t *testing.T) {
	a, record := fakeAgent(t)
	s, err := a.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key := s.CurrentSessionID()
	if !strings.HasPrefix(key, "agent:main:cc-stand:") {
		t.Fatalf("durable ID = %q", key)
	}
	if err := s.Send("first", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, event := range acptest.Turn(t, s) {
		if event.SessionID != key {
			t.Fatalf("wire ID leaked into durable identity: %#v", event)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := a.StartSession(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if err := resumed.Send("next", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, resumed)
	if events[len(events)-1].Type != agentruntime.EventResult {
		t.Fatalf("resume result = %#v", events)
	}
	creates, loads, prompts := 0, 0, 0
	for _, m := range acptest.Read(t, record) {
		switch m.Method {
		case "gateway/sessions.create":
			creates++
			if m.Params["cwd"] == "" || m.Params["model"] != "provider/model" || m.Params["task"] != nil || m.Params["message"] != nil {
				t.Fatalf("session preparation = %#v", m.Params)
			}
		case "session/load":
			loads++
			if m.Params["sessionId"] != key {
				t.Fatalf("resume ID = %#v", m.Params)
			}
		case "session/new":
			meta := m.Params["_meta"].(map[string]any)
			if meta["sessionKey"] != key || meta["requireExistingSession"] != true {
				t.Fatalf("Gateway binding = %#v", meta)
			}
		case "session/prompt":
			prompts++
			if m.Params["_meta"].(map[string]any)["deliver"] != false {
				t.Fatal("prompt enabled direct Gateway delivery")
			}
		}
	}
	if creates != 1 || loads != 1 || prompts != 2 {
		t.Fatalf("create/load/prompt counts = %d/%d/%d", creates, loads, prompts)
	}
}

func TestOpenClawRejectsOldVersionsMissingSessionAndCWDDrift(t *testing.T) {
	for _, test := range []struct{ name, env, resume string }{
		{"old CLI", "ACP_TEST_CLI_VERSION=2026.7.1-2", ""},
		{"old Gateway", "ACP_TEST_GATEWAY_VERSION=2026.7.1", ""},
		{"wrong cwd", "ACP_TEST_GATEWAY_CWD=/wrong/workspace", ""},
		{"missing session", "", "agent:main:missing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, record := fakeAgent(t)
			if test.env != "" {
				a.SetSessionEnv([]string{test.env})
			}
			if s, err := a.StartSession(context.Background(), test.resume); err == nil {
				_ = s.Close()
				t.Fatal("invalid Gateway state accepted")
			}
			for _, m := range acptest.Read(t, record) {
				if m.Method == "session/new" || m.Method == "session/prompt" {
					t.Fatal("failed preparation reached ACP execution")
				}
			}
		})
	}
}

func TestOpenClawTwoWorkspacesShareExistingGateway(t *testing.T) {
	a, _ := fakeAgent(t)
	first, err := a.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	a.SetWorkDir(filepath.Join(t.TempDir(), "second"))
	second, err := a.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if first.CurrentSessionID() == second.CurrentSessionID() {
		t.Fatal("workspaces shared one Gateway session")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Send("second still works", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, second)
	if events[len(events)-1].Type != agentruntime.EventResult {
		t.Fatalf("second session = %#v", events)
	}
	if _, err := os.Stat(a.GetWorkDir()); err != nil {
		t.Fatal(err)
	}
}

func TestOpenClawMinimumVersion(t *testing.T) {
	for raw, want := range map[string]bool{"OpenClaw 2026.9.2 (hash)": true, "2026.10.1": true, "2026.9.1": false, "2026.9.2-beta.1": false, "unknown": false} {
		if supportedVersion(raw) != want {
			t.Fatalf("version %q accepted = %v", raw, !want)
		}
	}
}
