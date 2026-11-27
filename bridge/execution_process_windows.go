//go:build windows

package bridge

import (
	"os"
	"time"

	"golang.org/x/sys/windows"
)

func signalExecutionProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}

// forceKillExecutionProcess uses the same primitive as the initial signal on
// Windows because os.Process exposes termination, not Unix-style soft signals.
func forceKillExecutionProcess(pid int) error {
	return signalExecutionProcess(pid)
}

// executionProcessAlive reports whether the Windows process is still running.
func executionProcessAlive(pid int) bool {
	return windowsProcessAlive(pid)
}

func signalProxyProcess(pid int) error {
	return signalExecutionProcess(pid)
}

func proxyProcessAlive(pid int) bool {
	return windowsProcessAlive(pid)
}

func windowsProcessAlive(pid int) bool {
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

// proxyProcessStartTime reports when pid started via GetProcessTimes. ok is
// false when the lookup fails; callers treat an unknown start time as
// "ownership unproven" and must not kill (issue #696084).
func proxyProcessStartTime(pid int) (time.Time, bool) {
	if pid <= 0 {
		return time.Time{}, false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return time.Time{}, false
	}
	defer windows.CloseHandle(handle)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, creation.Nanoseconds()), true
}
