//go:build windows

package qwenwork

import (
	"errors"
	"os"
	"os/exec"
)

func isRootUser() bool                   { return false }
func prepareNativeProcess(cmd *exec.Cmd) {}
func killNativeProcess(cmd *exec.Cmd) error {
	err := cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	if err != nil {
		return errors.New("qwenwork: 无法回收 CLI 进程")
	}
	return nil
}
