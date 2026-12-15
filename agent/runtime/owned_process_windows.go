//go:build windows

package agentruntime

import (
	"context"
	"fmt"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

const OwnedProcessRegistryEnv = "CC_STAND_PROCESS_REGISTRY"

// StartOwnedCommand 在 Windows 上至少保证进程以独立进程组启动；
// guardian/lease 机制暂不实现，所有权由 ProcessIdentity（PID+创建时间）证明。
func StartOwnedCommand(cmd *exec.Cmd) (func(), error) {
	return StartOwnedCommandContext(context.Background(), cmd)
}

func StartOwnedCommandContext(ctx context.Context, cmd *exec.Cmd) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() {}, nil
}

func ReapOwnedProcesses(string) error { return nil }

// ProcessIdentity 用「PID + 进程创建时间」证明所有权，避免 PID 复用误杀。
func ProcessIdentity(pid int) (string, error) {
	if pid <= 0 {
		return "", fmt.Errorf("invalid pid %d", pid)
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(handle)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return "", fmt.Errorf("get process times %d: %w", pid, err)
	}
	created := uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime)
	return fmt.Sprintf("%d:%d", pid, created), nil
}
