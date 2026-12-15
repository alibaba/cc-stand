package qwenwork

import (
	"context"
	"errors"
	"os"
	"time"
)

func privateDir(dir string) error {
	if dir == "" {
		return errors.New("千问办公 auth_dir 不能为空")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.New("千问办公私有目录创建失败")
	}
	stat, err := os.Lstat(dir)
	if err != nil || !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
		return errors.New("千问办公认证目录必须是私有目录，禁止符号链接")
	}
	return checkPrivate(stat)
}

func openPrivateFile(path string, create bool) (*os.File, error) {
	before, err := os.Lstat(path)
	if err == nil {
		if !before.Mode().IsRegular() {
			return nil, errors.New("千问办公凭据或锁必须是普通文件，禁止符号链接")
		}
		if err := checkPrivate(before); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("千问办公私有文件检查失败")
	}
	flags := os.O_RDONLY
	if create {
		flags = os.O_CREATE | os.O_RDWR
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		return nil, errors.New("千问办公私有文件打开失败")
	}
	after, err := f.Stat()
	linked, linkErr := os.Lstat(path)
	if err != nil || linkErr != nil || !after.Mode().IsRegular() || !os.SameFile(after, linked) || (before != nil && !os.SameFile(before, after)) {
		f.Close()
		return nil, errors.New("千问办公私有文件发生变化")
	}
	if err := checkPrivate(after); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func openAndClosePrivate(path string) (bool, error) {
	f, err := openPrivateFile(path, false)
	if err != nil {
		return false, err
	}
	return true, f.Close()
}

func (m *AuthManager) lock(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := privateDir(m.dir); err != nil {
		return nil, err
	}
	f, err := openPrivateFile(m.dir+string(os.PathSeparator)+".lock", true)
	if err != nil {
		return nil, err
	}
	for {
		ok, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, errors.New("千问办公凭据锁失败")
		}
		if ok {
			if err := ctx.Err(); err != nil {
				unlockFile(f)
				f.Close()
				return nil, err
			}
			return func() { unlockFile(f); f.Close() }, nil
		}
		if err := waitContext(ctx, 50*time.Millisecond); err != nil {
			f.Close()
			return nil, err
		}
	}
}
