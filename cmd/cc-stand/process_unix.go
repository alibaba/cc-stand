//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	detachedProcessPollInterval   = 25 * time.Millisecond
	detachedForceKillPollInterval = 10 * time.Millisecond
	detachedProcessForceKillWait  = 500 * time.Millisecond
)

func restartServerProcess(executable string, args []string) error {
	return syscall.Exec(executable, append([]string{executable}, args...), os.Environ())
}

func configureDetachedCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func interruptDetachedProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGINT); err == nil {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGINT)
}

// forceKillDetachedProcess terminates the detached process group, falling back
// to the leader when the process group is no longer addressable.
func forceKillDetachedProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGKILL)
}

// detachedProcessAlive reports whether either the detached process-group
// leader or one of its remaining group members is still alive.
func detachedProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if syscall.Kill(-pid, 0) == nil {
		return true
	}
	return syscall.Kill(pid, 0) == nil
}

// stopDetachedProcessAndWait interrupts a detached process group and escalates
// to SIGKILL when it does not exit within grace.
func stopDetachedProcessAndWait(pid int, grace time.Duration) error {
	// A signal error is harmless when the process disappeared concurrently; the
	// postcondition of this function is that no process in the group remains.
	if err := interruptDetachedProcess(pid); err != nil && detachedProcessAlive(pid) {
		return fmt.Errorf("interrupt detached process %d: %w", pid, err)
	}
	deadline := time.Now().Add(grace)
	for detachedProcessAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(detachedProcessPollInterval)
	}
	if !detachedProcessAlive(pid) {
		return nil
	}
	if err := forceKillDetachedProcess(pid); err != nil && detachedProcessAlive(pid) {
		return fmt.Errorf("force-kill detached process %d: %w", pid, err)
	}
	deadline = time.Now().Add(detachedProcessForceKillWait)
	for detachedProcessAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(detachedForceKillPollInterval)
	}
	if detachedProcessAlive(pid) {
		return fmt.Errorf("detached process %d survived force-kill", pid)
	}
	return nil
}
