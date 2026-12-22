//go:build !darwin && !linux && !windows

package bridge

import "os"

func availableArchiveSpace(string) (uint64, error) { return 0, os.ErrInvalid }
