//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"golang.org/x/sys/windows"
)

const detachedProcessPollInterval = 25 * time.Millisecond

func restartServerProcess(_ string, _ []string) error {
	return fmt.Errorf("Windows 暂不支持清理记录所需的同进程重启")
}

func configureDetachedCommand(cmd *exec.Cmd) {}

func interruptDetachedProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}

// detachedProcessAlive reports whether the detached process is still running.
func detachedProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	status, err := windows.WaitForSingleObject(handle, 0)
	return err == nil && status == uint32(windows.WAIT_TIMEOUT)
}

// stopDetachedProcessAndWait terminates a detached process and waits up to
// grace for Windows to report its exit. Windows exposes no softer os.Process
// signal than Kill, so there is no separate force-kill escalation.
func stopDetachedProcessAndWait(pid int, grace time.Duration) error {
	// A kill error is harmless when the process disappeared concurrently; the
	// postcondition of this function is that the process is no longer alive.
	if err := interruptDetachedProcess(pid); err != nil && detachedProcessAlive(pid) {
		return fmt.Errorf("kill detached process %d: %w", pid, err)
	}
	deadline := time.Now().Add(grace)
	for detachedProcessAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(detachedProcessPollInterval)
	}
	if detachedProcessAlive(pid) {
		return fmt.Errorf("detached process %d survived kill", pid)
	}
	return nil
}
