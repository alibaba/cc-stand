//go:build darwin || linux

package bridge

import "golang.org/x/sys/unix"

func availableArchiveSpace(dir string) (uint64, error) {
	var info unix.Statfs_t
	if err := unix.Statfs(dir, &info); err != nil {
		return 0, err
	}
	return uint64(info.Bavail) * uint64(info.Bsize), nil
}
