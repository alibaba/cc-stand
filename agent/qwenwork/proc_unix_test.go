//go:build !windows

package qwenwork

import (
	"syscall"
	"testing"
)

func TestNativeGroupCleanupRequiresObservedAbsence(t *testing.T) {
	for _, absent := range []bool{true, false} {
		kills, probes := 0, 0
		err := killNativeGroup(-1234, func(group int, sig syscall.Signal) error {
			if group != -1234 {
				t.Fatal("signaled another process group")
			}
			if sig == syscall.SIGKILL {
				kills++
				return syscall.EPERM
			}
			probes++
			if absent && probes == 2 {
				return syscall.ESRCH
			}
			return nil
		}, func() {})
		if (err == nil) != absent || kills != 1 || probes < 2 {
			t.Fatal("unconfirmed disappearance accepted, or group repeatedly killed")
		}
	}
}
