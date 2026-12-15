//go:build unix

package claudecode

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	processGroupGoneConfirmAttempts = 100
	processGroupGoneConfirmInterval = 20 * time.Millisecond
)

// prepareCmdForKill puts the spawned child into its own process group so that
// the entire descendant tree can be terminated with a single signal aimed at
// the negative PID. Without this, cc-stand can only signal the direct
// child (e.g. the `claude` CLI), leaving any grandchildren (MCP server
// processes such as the Telegram bridge) as orphans that may spin at 100%
// CPU when their parent disappears.
//
// Mirrors the pattern used by agent/codex/proc_unix.go.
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
	return signalProcessGroup(cmd, syscall.SIGKILL)
}

// forceKillAndConfirmCmd handles a macOS race where killing a process group
// can return EPERM while the last descendant is concurrently disappearing.
// Only an observed absence of the original process group converts EPERM to
// success; a live or unobservable group keeps the cleanup failure visible.
func forceKillAndConfirmCmd(cmd *exec.Cmd) error {
	return forceKillAndConfirmCmdWith(
		cmd,
		forceKillCmd,
		processGroupAlive,
		processGroupGoneConfirmAttempts,
		func() { time.Sleep(processGroupGoneConfirmInterval) },
	)
}

func forceKillAndConfirmCmdWith(
	cmd *exec.Cmd,
	kill func(*exec.Cmd) error,
	probe func(*exec.Cmd) (bool, error),
	attempts int,
	wait func(),
) error {
	killErr := kill(cmd)
	if killErr == nil || !errors.Is(killErr, syscall.EPERM) {
		return killErr
	}
	if attempts < 1 {
		attempts = 1
	}

	var probeErr error
	for attempt := 0; attempt < attempts; attempt++ {
		alive, err := probe(cmd)
		if err == nil && !alive {
			return nil
		}
		probeErr = err
		if attempt+1 < attempts {
			wait()
		}
	}
	if probeErr != nil {
		return fmt.Errorf("%w; original process group disappearance unconfirmed: %v", killErr, probeErr)
	}
	return fmt.Errorf("%w; original process group remains alive after %d checks", killErr, attempts)
}

func processGroupAlive(cmd *exec.Cmd) (bool, error) {
	if cmd == nil || cmd.Process == nil {
		return false, nil
	}
	err := syscall.Kill(-cmd.Process.Pid, 0)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	return false, err
}
