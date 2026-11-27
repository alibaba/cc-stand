//go:build windows

package bridge

import "strings"

func handoffIdentityLockBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "locked") || strings.Contains(msg, "in use")
}
