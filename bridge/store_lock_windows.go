//go:build windows

package bridge

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func lockFileExclusiveNonblock(f *os.File) error {
	var overlapped windows.Overlapped
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY)
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &overlapped)
}

func unlockFile(f *os.File) error {
	var overlapped windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &overlapped)
}

// FileInfo.Sys does not expose link counts on Windows; query the same handle.
func statUniqueSQLiteFile(f *os.File) (os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var stat windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &stat); err != nil {
		return nil, err
	}
	if stat.NumberOfLinks != 1 {
		return nil, errors.New("bridge: SQLite 文件链接数不是 1，拒绝写入")
	}
	return info, nil
}
