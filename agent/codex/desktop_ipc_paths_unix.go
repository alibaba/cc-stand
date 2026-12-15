//go:build !windows

package codex

import (
	"os"
	"path/filepath"
	"syscall"
)

func codexDesktopIPCPath(codexHome string) string {
	path := filepath.Join(resolveCodexHomeDir(codexHome), "ipc", "ipc.sock")
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if !ownedUnixSocket(path) {
		return ""
	}
	return filepath.Clean(path)
}

func ownedUnixSocket(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}
