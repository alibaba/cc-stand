//go:build windows

package bridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// killWindowsProcessTree 终止整棵进程树。cc-stand 的 qodercli 会带子进程，
// 只杀父进程会留下孤儿，正是 cleanup 失败/会话损坏的来源之一。
func killWindowsProcessTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	// Windows 没有 SIGTERM 等价物，这里有意直接 /T /F 强杀整棵进程树（Unix 侧是
	// 先 SIGTERM 后升级）；只杀父进程会留下孤儿子进程，正是 cleanup 失败的来源。
	// 带超时预算，避免大进程树卡住 engine 的同步清理路径。
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	// 「进程已退出」是常态竞态（pidfile 检查活着、kill 时已退出），视为清理成功，
	// 否则退回单进程 kill 也失败，pidfile 永远清不掉。taskkill 退出码 128 = not found。
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 128 {
		return nil
	}
	if bytes.Contains(bytes.ToLower(out), []byte("not found")) {
		return nil
	}
	if proc, perr := os.FindProcess(pid); perr == nil {
		if kerr := proc.Kill(); kerr == nil {
			return nil
		}
	}
	return fmt.Errorf("taskkill %d: %v: %s", pid, err, strings.TrimSpace(string(out)))
}

func signalExecutionProcess(pid int) error {
	return killWindowsProcessTree(pid)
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
	return killWindowsProcessTree(pid)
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
