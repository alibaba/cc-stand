//go:build !windows

package qwenwork

import (
	"errors"
	"os"
	"syscall"
)

func execResume(cfg nativeConfig, id string) error {
	if err := os.Chdir(cfg.WorkDir); err != nil {
		return errors.New("qwenwork: 无法进入原会话工作目录")
	}
	// exec keeps the foreground process and terminal descriptors. The interactive
	// CLI belongs to the user terminal, not to the daemon's process guardian.
	if err := syscall.Exec(cfg.Command, append([]string{cfg.Command}, cfg.resumeArgs(id)...), cfg.Env); err != nil {
		return errors.New("qwenwork: 原生终端启动失败，请检查 qoderclicn")
	}
	return nil
}
