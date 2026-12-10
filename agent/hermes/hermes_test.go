package hermes

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// TestAgent_StartSessionWorkDirRace exercises concurrent SetWorkDir +
// StartSession under -race. StartSession must capture workDir inside the
// mutex critical section, mirroring the qoder adapter contract.
// newHermesSession only initialises the session struct; it does not spawn
// the hermes binary until Send(), so this runs without the CLI on PATH.
func TestAgent_StartSessionWorkDirRace(t *testing.T) {
	root := t.TempDir()
	a := &Agent{workDir: root, binPath: "/usr/bin/true"}

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			a.SetWorkDir(filepath.Join(root, fmt.Sprintf("path-%d", i)))
		}(i)
		go func() {
			defer wg.Done()
			sess, err := a.StartSession(context.Background(), "")
			if err != nil {
				t.Errorf("StartSession: %v", err)
				return
			}
			_ = sess.Close()
		}()
	}
	wg.Wait()
}

// Hermes retains its configured automatic permission policy through ACP.
func TestNormalizeMode(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"yolo", "yolo"},
		{"YOLO", "yolo"},
		{"bypass", "yolo"},
		{"bypassPermissions", "yolo"},
		{"dangerously-skip-permissions", "yolo"},
		{"auto", "yolo"},
		{"default", "yolo"},
		{"", "yolo"},
		{"unknown", "yolo"},
		{"  yolo  ", "yolo"},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q", tt.input), func(t *testing.T) {
			got := normalizeMode(tt.input)
			if got != tt.expected {
				t.Errorf("normalizeMode(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestAgent_Name(t *testing.T) {
	a := &Agent{}
	if got := a.Name(); got != "hermes" {
		t.Errorf("Name() = %q, want %q", got, "hermes")
	}
}

func TestAgent_CLIBinaryName(t *testing.T) {
	a := &Agent{}
	if got := a.CLIBinaryName(); got != "hermes" {
		t.Errorf("CLIBinaryName() = %q, want %q", got, "hermes")
	}
}

func TestAgent_CLIDisplayName(t *testing.T) {
	a := &Agent{}
	if got := a.CLIDisplayName(); got != "Hermes" {
		t.Errorf("CLIDisplayName() = %q, want %q", got, "Hermes")
	}
}

func TestAgent_SetWorkDir(t *testing.T) {
	a := &Agent{}
	a.SetWorkDir("/tmp/test")
	if got := a.GetWorkDir(); got != "/tmp/test" {
		t.Errorf("GetWorkDir() = %q, want %q", got, "/tmp/test")
	}
}

func TestAgent_SetModeAlwaysYolo(t *testing.T) {
	a := &Agent{mode: "yolo"}
	a.SetMode("default")
	if got := a.GetMode(); got != "yolo" {
		t.Errorf("GetMode() after SetMode(default) = %q, want yolo", got)
	}
}

func TestAgent_AvailableModelsEmpty(t *testing.T) {
	a := &Agent{}
	if got := a.AvailableModels(context.Background()); len(got) != 0 {
		t.Errorf("AvailableModels() = %v, want empty", got)
	}
}

func TestAgent_SkillDirs(t *testing.T) {
	a := &Agent{workDir: "/tmp/proj"}
	dirs := a.SkillDirs()
	if len(dirs) == 0 || dirs[0] != filepath.Join("/tmp/proj", ".hermes", "skills") {
		t.Errorf("SkillDirs()[0] = %v, want project .hermes/skills", dirs)
	}
}

func TestAgent_MemoryFiles(t *testing.T) {
	a := &Agent{workDir: "/tmp/proj"}
	if got := a.ProjectMemoryFile(); got != filepath.Join("/tmp/proj", "AGENTS.md") {
		t.Errorf("ProjectMemoryFile() = %q, want <workdir>/AGENTS.md", got)
	}
	if got := a.GlobalMemoryFile(); got == "" || filepath.Base(got) != "AGENTS.md" {
		t.Errorf("GlobalMemoryFile() = %q, want ~/.hermes/AGENTS.md", got)
	}
}

// verify Agent implements agentruntime.Agent
var _ agentruntime.Agent = (*Agent)(nil)

func TestNew_UsesConfiguredBin(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "hermes")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	agent, err := New(map[string]any{"hermes_bin": bin})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a := agent.(*Agent)
	if a.binPath != bin {
		t.Errorf("binPath = %q, want configured %q", a.binPath, bin)
	}
}

func TestNew_RejectsMissingConfiguredBin(t *testing.T) {
	_, err := New(map[string]any{"hermes_bin": "/nonexistent/hermes-binary"})
	if err == nil {
		t.Fatal("expected error for non-executable hermes_bin")
	}
}

func TestSessionRetainsACPHistory(t *testing.T) {
	session, err := newHermesSession(context.Background(), hermesSessionConfig{binPath: "/usr/bin/true", workDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if stateless, ok := any(session).(agentruntime.StatelessTurnSession); ok && stateless.StatelessTurns() {
		t.Fatal("Hermes ACP must retain native history")
	}
}
