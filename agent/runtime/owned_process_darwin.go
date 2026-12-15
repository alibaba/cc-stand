package agentruntime

import (
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"syscall"
)

func ownedProcessIdentity(pid int) (string, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		// SysctlKinfoProc reports EIO for an absent PID on macOS. Only translate
		// it when the kernel independently confirms absence; other errors stay closed.
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return "", syscall.ESRCH
		}
		return "", err
	}
	return fmt.Sprintf("%d:%d", info.Proc.P_starttime.Sec, info.Proc.P_starttime.Usec), nil
}
