//go:build windows

package codex

import (
	"os"

	"golang.org/x/sys/windows"
)

var codexWriterLockTestOverlapped windows.Overlapped

func lockCodexThreadWriterLockForTest(file *os.File) error {
	return windows.LockFileEx(
		windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		1,
		0,
		&codexWriterLockTestOverlapped,
	)
}

func unlockCodexThreadWriterLockForTest(file *os.File) {
	_ = windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &codexWriterLockTestOverlapped)
}
