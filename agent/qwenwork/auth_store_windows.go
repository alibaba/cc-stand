//go:build windows

package qwenwork

import (
	"errors"
	"os"
)

// POSIX chmod does not enforce a private Windows DACL. Fail closed until a
// native ACL-backed credential store has been implemented and verified.
func checkPrivate(os.FileInfo) error {
	return errors.New("千问办公独立认证目前支持 macOS/Linux，Windows 私有凭据存储尚未实现")
}
func tryLock(*os.File) (bool, error) { return false, checkPrivate(nil) }
func unlockFile(*os.File)            {}
func syncPrivateDir(string) error    { return checkPrivate(nil) }
