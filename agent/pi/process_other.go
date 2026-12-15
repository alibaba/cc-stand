//go:build !unix

package pi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

func preparePiProcess(*exec.Cmd) {}

func (s *Session) killProcessGroup() error {
	s.killOnce.Do(func() {
		s.processMu.Lock()
		cmd := s.cmd
		s.processMu.Unlock()
		if cmd == nil || cmd.Process == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := exec.CommandContext(ctx, "taskkill", "/T", "/F", "/PID", fmt.Sprint(cmd.Process.Pid)).Run(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			s.killErr = errors.New("pi: cannot reclaim native process tree")
		}
	})
	return s.killErr
}
