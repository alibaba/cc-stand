//go:build !windows

package bridge

import (
	"errors"
	"strings"
	"syscall"
)

func handoffIdentityLockBusy(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "locked") || strings.Contains(msg, "in use")
}
