package main

import (
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestDreamRunSuccessful(t *testing.T) {
	for _, test := range []struct {
		status bridge.DreamRunStatus
		want   bool
	}{
		{bridge.DreamStatusCommitted, true},
		{bridge.DreamStatusNoOp, true},
		{bridge.DreamStatusDryRun, true},
		{bridge.DreamStatusBlockedCapability, false},
		{bridge.DreamStatusRejected, false},
		{bridge.DreamStatusFailed, false},
	} {
		if got := dreamRunSuccessful(test.status); got != test.want {
			t.Errorf("dreamRunSuccessful(%q) = %v, want %v", test.status, got, test.want)
		}
	}
}
