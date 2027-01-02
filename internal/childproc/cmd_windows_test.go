package childproc

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestHiddenGroup(t *testing.T) {
	c := exec.Command("node.exe", "--version")
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	prepare(c)
	want := uint32(syscall.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW)
	if !c.SysProcAttr.HideWindow || c.SysProcAttr.CreationFlags&want != want {
		t.Fatal(c.SysProcAttr)
	}
}

func TestNpmArgv(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "npm & tools")
	t.Setenv("PATH", dir+";"+os.Getenv("PATH"))
	for name, entry := range map[string]string{"codex": "@openai/codex/bin/codex.js", "claude": "@anthropic-ai/claude-code/cli.js"} {
		script := filepath.Join(dir, "node_modules", entry)
		if err := os.MkdirAll(filepath.Dir(script), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(script, []byte("process.stdout.write(JSON.stringify(process.argv.slice(2)))"), 0600); err != nil {
			t.Fatal(err)
		}
		shim := filepath.Join(dir, name+".cmd")
		if err := os.WriteFile(shim, []byte("@exit /b 42"), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"one two", `a"&b|c^d%PATH%!x!<f>`, "", "你好", "end\\"}
		for _, bin := range []string{name, shim} {
			cmd := CommandContext(t.Context(), bin, args...)
			if !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
				t.Fatal(cmd.SysProcAttr)
			}
			raw, err := cmd.Output()
			var got []string
			if err != nil || json.Unmarshal(raw, &got) != nil || !slices.Equal(args, got) {
				t.Fatalf("%s %q %v", bin, raw, err)
			}
		}
	}
	other := filepath.Join(dir, "other.cmd")
	if err := os.WriteFile(other, []byte("@exit /b 0"), 0600); err != nil {
		t.Fatal(err)
	}
	if Command(other).Err == nil {
		t.Fatal("unknown batch file allowed")
	}
}

func TestWindowsLauncherResolution(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATHEXT", ".EXE;.CMD;.BAT;.COM")
	for _, name := range []string{"run.cmd", "agent.v1.cmd", "tool.v2.bat", "other.com", "ok.v3.EXE"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".\\run", ".\\ok.v3.EXE", filepath.Join(dir, "agent.v1"), filepath.Join(dir, "tool.v2"), filepath.Join(dir, "other.com")} {
		cmd := Command(name)
		cmd.Dir = dir
		if cmd.Err == nil {
			t.Errorf("allowed unsafe launcher %q as %q", name, cmd.Path)
		}
	}
	cmd := Command(filepath.Join(dir, "ok.v3"))
	if cmd.Err != nil || cmd.Path != filepath.Join(dir, "ok.v3.exe") {
		t.Fatalf("native launcher: %q %v", cmd.Path, cmd.Err)
	}
}

func TestNpmRejectsNonExecutableNode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("PATHEXT", ".EXE;.CMD")
	script := filepath.Join(dir, "node_modules", "@openai", "codex", "bin", "codex.js")
	if err := os.MkdirAll(filepath.Dir(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{script, filepath.Join(dir, "codex.cmd"), filepath.Join(dir, "node.exe.cmd")} {
		if err := os.WriteFile(file, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if Command(filepath.Join(dir, "codex.cmd")).Err == nil {
		t.Fatal("allowed batch fallback after npm conversion")
	}
}
