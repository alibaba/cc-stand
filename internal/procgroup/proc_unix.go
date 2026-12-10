//go:build unix

package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// IsRootUser reports whether the current process runs as uid 0 on Unix.
func IsRootUser() bool { return os.Geteuid() == 0 }

// Prepare puts cmd into its own process group so the entire descendant tree
// can be signalled as a unit.
func Prepare(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// Signal sends sig to the process group rooted at cmd. Returns nil if the
// process or group has already exited.
func Signal(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil &&
		!errors.Is(err, os.ErrProcessDone) &&
		!errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// Terminate sends SIGTERM to the process group rooted at cmd.
func Terminate(cmd *exec.Cmd) error {
	return Signal(cmd, syscall.SIGTERM)
}

// ForceKill sends SIGKILL to the process group rooted at cmd.
func ForceKill(cmd *exec.Cmd) error {
	return Signal(cmd, syscall.SIGKILL)
}
