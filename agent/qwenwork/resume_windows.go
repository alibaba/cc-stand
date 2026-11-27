//go:build windows

package qwenwork

import "errors"

func execResume(nativeConfig, string) error {
	return errors.New("qwenwork: Windows 暂不支持千问办公终端恢复")
}
