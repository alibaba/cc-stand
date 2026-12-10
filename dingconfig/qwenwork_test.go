package dingconfig

import (
	"path/filepath"
	"testing"
)

func TestPiProfilesShareDataDirectorySessionRoot(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	agent := AgentConfig{Type: "pi", WorkDir: "repo-a"}
	options := agent.ToOptions(data)
	if options["session_root"] != filepath.Join(data, "pi", "sessions") || options["work_dir"] != "repo-a" {
		t.Fatalf("options=%v", options)
	}
	custom := AgentConfig{Type: "pi", Options: map[string]any{"session_root": "/synthetic/pi-sessions"}}
	if custom.ToOptions(data)["session_root"] != "/synthetic/pi-sessions" {
		t.Fatal("explicit Pi session root overridden")
	}
	if _, ok := (AgentConfig{Type: "qoder"}).ToOptions(data)["session_root"]; ok {
		t.Fatal("Qoder session storage changed")
	}
}

func TestQwenWorkProfilesShareDataDirectoryAuthDefault(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	for _, cwd := range []string{"repo-a", "repo-b"} {
		agent := AgentConfig{Type: "qwenwork", WorkDir: cwd}
		options := agent.ToOptions(data)
		if options["auth_dir"] != filepath.Join(data, "qwenwork") || options["work_dir"] != cwd {
			t.Fatalf("options=%v", options)
		}
	}
	custom := AgentConfig{Type: "qwenwork", Options: map[string]any{"auth_dir": "/synthetic/account"}}
	if custom.ToOptions(data)["auth_dir"] != "/synthetic/account" {
		t.Fatal("explicit auth directory overridden")
	}
	if _, ok := (AgentConfig{Type: "qoder"}).ToOptions(data)["auth_dir"]; ok {
		t.Fatal("Qoder authentication changed")
	}
}
