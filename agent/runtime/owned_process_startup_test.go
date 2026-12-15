//go:build darwin || linux

package agentruntime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestOwnedStartupFailureDetailsAndCleanup(t *testing.T) {
	for _, mode := range []string{"missing-provider", "process-group", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command("/bin/sleep", "60")
			cmd.Env = append(os.Environ(), OwnedProcessRegistryEnv+"="+t.TempDir())
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			timeout := 10 * time.Second
			wantStage, wantReason := "provider_start", "system"
			switch mode {
			case "missing-provider":
				cmd.Path = filepath.Join(t.TempDir(), "synthetic-private-provider")
			case "process-group":
				cmd.SysProcAttr = nil
				wantStage = "process_group"
			case "timeout":
				timeout = time.Nanosecond
				wantStage, wantReason = "ready", "timeout"
			}
			release, err := startOwnedCommand(t.Context(), cmd, timeout)
			if release != nil {
				release()
			}
			var failure *OwnedProcessStartError
			if !errors.As(err, &failure) || failure.Stage != wantStage || failure.Reason != wantReason {
				t.Fatalf("startup error = %v", err)
			}
			if !failure.CleanupConfirmed || cmd.Process == nil || !processExitedForTest(cmd.Process.Pid) {
				t.Fatalf("startup was not cleaned up: %v", err)
			}
			if failure.Retryable() != (mode == "timeout") {
				t.Fatalf("retry classification: %v", err)
			}
			if mode == "missing-provider" && failure.Errno != syscall.ENOENT {
				t.Fatalf("lost errno: %v", err)
			}
			if strings.Contains(err.Error(), "synthetic-private") {
				t.Fatal("provider path leaked")
			}
		})
	}
}

func TestOwnedReadinessCancellationAndSafeProtocol(t *testing.T) {
	for _, tc := range []struct {
		name, payload, reason string
		cancel                bool
	}{
		{"closed", "", "closed", false},
		{"system", "\x02{\"stage\":\"registry\",\"errno\":13}", "system", false},
		{"private stage", "\x02{\"stage\":\"synthetic-private-secret\",\"errno\":13}", "protocol", false},
		{"invalid", "\x02synthetic-private-secret", "protocol", false},
		{"truncated failure", "\x02{", "protocol", false},
		{"cancel", "", "canceled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			defer w.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			} else {
				_, _ = w.Write([]byte(tc.payload))
				_ = w.Close()
			}
			failure := awaitOwnedReady(ctx, r, time.Second)
			if failure == nil || failure.Reason != tc.reason {
				t.Fatalf("failure = %v", failure)
			}
			if tc.cancel && !errors.Is(failure, context.Canceled) {
				t.Fatal("lost cancellation identity")
			}
			if strings.Contains(failure.Error(), "synthetic-private") {
				t.Fatal("unsafe readiness payload escaped")
			}
			if failure.Retryable() {
				t.Fatal("retry allowed before cleanup")
			}
		})
	}
}

func TestOwnedStartupTransientErrnosRequireCleanup(t *testing.T) {
	for _, tc := range []struct {
		errno syscall.Errno
		retry bool
	}{
		{syscall.EAGAIN, true}, {syscall.EINTR, true}, {syscall.ENOMEM, true}, {syscall.ETXTBSY, true},
		{syscall.ENOENT, false}, {syscall.EACCES, false}, {syscall.EPERM, false}, {syscall.ENOSPC, false},
	} {
		failure := &OwnedProcessStartError{Stage: "provider_start", Reason: "system", Errno: tc.errno}
		if failure.Retryable() {
			t.Fatal("retry before cleanup")
		}
		failure.CleanupConfirmed = true
		if failure.Retryable() != tc.retry {
			t.Fatalf("errno %d: retry=%v", tc.errno, failure.Retryable())
		}
	}
}

func TestOwnedPreStartFailureSeparatesRegistryFromMissingProvider(t *testing.T) {
	for _, mode := range []string{"registry", "missing-provider"} {
		t.Run(mode, func(t *testing.T) {
			blocked := filepath.Join(t.TempDir(), "synthetic-private-registry")
			if err := os.WriteFile(blocked, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("/bin/true")
			if mode == "missing-provider" {
				t.Setenv("PATH", t.TempDir())
				cmd = exec.Command("synthetic-missing-provider")
			}
			cmd.Env = MergeEnv(os.Environ(), []string{OwnedProcessRegistryEnv + "=" + blocked})
			release, err := StartOwnedCommandContext(t.Context(), cmd)
			if err == nil || release != nil || cmd.Process != nil {
				t.Fatalf("release=%v process=%v err=%v", release != nil, cmd.Process, err)
			}
			if mode == "missing-provider" {
				if !errors.Is(err, exec.ErrNotFound) || GuardianFallbackAllowed(err) {
					t.Fatalf("provider lookup failure misclassified: %v", err)
				}
			} else {
				var failure *OwnedProcessStartError
				if !errors.As(err, &failure) || failure.Stage != "registry" || !GuardianFallbackAllowed(err) || strings.Contains(err.Error(), "synthetic-private") {
					t.Fatalf("unsafe or unclassified registry failure: %v", err)
				}
			}
		})
	}
}
