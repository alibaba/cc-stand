package pluginrpc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Check the exact file before os/exec gets a chance to consult PATHEXT.
func pluginCommand(path string, args []string) (*exec.Cmd, error) {
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return nil, ErrProtocol
	}
	file, err := os.Stat(path)
	if err != nil || !file.Mode().IsRegular() {
		return nil, ErrProtocol
	}
	cmd := exec.Command(path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd, nil
}
