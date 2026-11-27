//go:build !windows

package qwenwork

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func isRootUser() bool { return os.Getuid() == 0 }

func prepareNativeProcess(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
func killNativeProcess(cmd *exec.Cmd) error {
	return killNativeGroup(-cmd.Process.Pid, syscall.Kill, func() { time.Sleep(20 * time.Millisecond) })
}

func killNativeGroup(group int, signal func(int, syscall.Signal) error, pause func()) error {
	err := signal(group, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	// Darwin can return EPERM while the guardian and its last descendant are
	// disappearing. Only an observed absent group converts that error to success.
	if errors.Is(err, syscall.EPERM) {
		for range 50 {
			if errors.Is(signal(group, 0), syscall.ESRCH) {
				return nil
			}
			pause()
		}
	}
	if err != nil {
		return errors.New("qwenwork: 无法回收 CLI 进程组")
	}
	return nil
}
