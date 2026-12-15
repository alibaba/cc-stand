//go:build !windows

package codex

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockCodexThreadWriterLockForTest(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}

func unlockCodexThreadWriterLockForTest(file *os.File) {
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
}
