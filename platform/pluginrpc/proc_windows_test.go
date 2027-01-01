package pluginrpc

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsRequiresExactExecutable(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATHEXT", ".CMD;.BAT;.COM;.EXE")
	for _, name := range []string{"tool.cmd", "tool.bat", "tool.com", "tool.v1.cmd", "tool.v1.exe.cmd", "native.EXE"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "directory.exe"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tool.cmd", "tool.bat", "tool.com", "tool", "tool.v1", "tool.v1.exe", "directory.exe"} {
		if _, err := pluginCommand(filepath.Join(root, name), nil); err != ErrProtocol {
			t.Fatal(name, err)
		}
	}
	cmd, err := pluginCommand(filepath.Join(root, "native.EXE"), nil)
	if err != nil || cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow {
		t.Fatal("visible or missing executable", err)
	}
}
