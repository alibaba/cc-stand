package agentruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

func TestGuardianFallbackRequiresConfirmedCleanupAndGuardianFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"no error", nil, false},
		{"unclassified", errors.New("unknown startup error"), false},
		{"wrapped ready timeout", fmt.Errorf("start: %w", &OwnedProcessStartError{Stage: "ready", Reason: "timeout", CleanupConfirmed: true}), true},
		{"missing guardian", &OwnedProcessStartError{Stage: "guardian_start", Reason: "system", CleanupConfirmed: true}, true},
		{"registry unavailable", &OwnedProcessStartError{Stage: "registry", Reason: "system", CleanupConfirmed: true}, true},
		{"cleanup uncertain", &OwnedProcessStartError{Stage: "ready", Reason: "timeout"}, false},
		{"canceled", &OwnedProcessStartError{Stage: "ready", Reason: "canceled", CleanupConfirmed: true}, false},
		{"deadline", &OwnedProcessStartError{Stage: "ready", Reason: "timeout", CleanupConfirmed: true, cause: context.DeadlineExceeded}, false},
		{"provider failure", &OwnedProcessStartError{Stage: "provider_start", Reason: "system", CleanupConfirmed: true}, false},
		{"lost lease", &OwnedProcessStartError{Stage: "lease", Reason: "system", CleanupConfirmed: true}, false},
		{"unknown stage", &OwnedProcessStartError{Stage: "unknown", Reason: "system", CleanupConfirmed: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := GuardianFallbackAllowed(tc.err); got != tc.want {
				t.Fatalf("fallback=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestDirectFallbackHonorsCancellationBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	release, err := StartDirectCommandContext(ctx, cmd)
	if !errors.Is(err, context.Canceled) || release != nil || cmd.Process != nil {
		t.Fatalf("release=%v process=%v err=%v", release != nil, cmd.Process, err)
	}
}
