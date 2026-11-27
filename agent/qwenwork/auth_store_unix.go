//go:build !windows

package qwenwork

import (
	"errors"
	"os"
	"syscall"
)

func checkPrivate(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("千问办公认证目录和文件必须属于当前用户，且仅属主可访问（目录 0700、文件 0600）")
	}
	return nil
}
func tryLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return false, nil
	}
	return err == nil, err
}
func unlockFile(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
func syncPrivateDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return errors.New("千问办公凭据目录同步失败")
	}
	defer f.Close()
	if f.Sync() != nil {
		return errors.New("千问办公凭据目录同步失败")
	}
	return nil
}
