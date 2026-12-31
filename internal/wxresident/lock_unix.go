//go:build !windows

package wxresident

import (
	"os"
	"syscall"
)

func tryLock(f *os.File, shared bool) error {
	mode := syscall.LOCK_EX
	if shared {
		mode = syscall.LOCK_SH
	}
	err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
	if err == syscall.EWOULDBLOCK {
		return ErrBusy
	}
	return err
}

const Refused = syscall.ECONNREFUSED
