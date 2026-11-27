//go:build !windows

package bridge

import (
	"errors"
	"os"
	"syscall"
)

func lockFileExclusiveNonblock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// statUniqueSQLiteFile checks the opened inode, not a separate pathname lookup.
func statUniqueSQLiteFile(f *os.File) (os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return nil, errors.New("bridge: SQLite 文件链接数不是 1，拒绝写入")
	}
	return info, nil
}
