//go:build unix

package acpsession

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

func isRootUser() bool { return os.Geteuid() == 0 }

// prepareCmdForKill puts the spawned child into its own process group so that
// the entire descendant tree can be terminated with a single signal aimed at
// the negative PID. Without this, cc-stand can only signal the direct child
// (the qodercli process), leaving any grandchildren (MCP server processes) as
// orphans that may spin at 100% CPU when their parent disappears.
func prepareCmdForKill(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// signalProcessGroup sends sig to the entire process group rooted at cmd.
// Returns nil if the group is already gone.
func signalProcessGroup(cmd *exec.Cmd, sig syscall.Signal) error {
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

// forceKillCmd SIGKILLs the entire process group rooted at cmd. Use this
// as the last-resort escalation when graceful shutdown has timed out.
func forceKillCmd(cmd *exec.Cmd) error {
	err := signalProcessGroup(cmd, syscall.SIGKILL)
	if runtime.GOOS != "darwin" || !errors.Is(err, syscall.EPERM) {
		return err
	}
	// Darwin killpg can return EPERM when only zombies remain. Give the OS
	// a bounded window to reap them, and accept ONLY a confirmed missing group;
	// a live group or persistent permission error must still fail cleanup.
	until := time.Now().Add(100 * time.Millisecond)
	for {
		probeErr := syscall.Kill(-cmd.Process.Pid, 0)
		if errors.Is(probeErr, syscall.ESRCH) {
			return nil
		}
		if !errors.Is(probeErr, syscall.EPERM) || time.Now().After(until) {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
}
