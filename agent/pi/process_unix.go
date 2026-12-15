//go:build unix

package pi

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func preparePiProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func (s *Session) killProcessGroup() error {
	s.killOnce.Do(func() {
		s.processMu.Lock()
		cmd := s.cmd
		s.processMu.Unlock()
		if cmd == nil || cmd.Process == nil {
			return
		}
		group := -cmd.Process.Pid
		err := syscall.Kill(group, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) || err == nil {
			return
		}
		if errors.Is(err, syscall.EPERM) {
			for range 50 {
				if errors.Is(syscall.Kill(group, 0), syscall.ESRCH) {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		s.killErr = errors.New("pi: cannot reclaim native process group")
	})
	return s.killErr
}
