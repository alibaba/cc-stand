//go:build !windows

package dingconfig

import "os"

func atomicReplaceFile(source, target string) error {
	return os.Rename(source, target)
}
