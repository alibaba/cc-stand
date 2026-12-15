package agentruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"syscall"
	"time"
)

// OwnedProcessStartError contains only local, safe startup facts. Provider argv,
// paths, environment, stderr and raw errors must never enter this diagnostic.
type OwnedProcessStartError struct {
	Stage            string
	Reason           string
	Errno            syscall.Errno
	Elapsed          time.Duration
	ExitCode         int
	CleanupConfirmed bool
	cause            error // context cancellation only
}

func (e *OwnedProcessStartError) Error() string {
	cleanup := "未确认，停止重试"
	if e.CleanupConfirmed {
		cleanup = "已完成"
	}
	return fmt.Sprintf("owned process: guardian startup failed（阶段=%s，原因=%s，errno=%d，退出码=%d，耗时=%s，清理=%s）",
		e.Stage, e.Reason, e.Errno, e.ExitCode, e.Elapsed.Round(time.Millisecond), cleanup)
}

func (e *OwnedProcessStartError) Unwrap() error { return e.cause }

// GuardianFallbackAllowed applies only before protocol initialization. A failed
// guardian must be reaped first; a provider error or cancellation is not a reason
// to try running the same provider without supervision.
func GuardianFallbackAllowed(err error) bool {
	var failure *OwnedProcessStartError
	if !errors.As(err, &failure) || !failure.CleanupConfirmed || failure.cause != nil || failure.Reason == "canceled" {
		return false
	}
	switch failure.Stage {
	case "ready", "guardian_start", "guardian_identity", "owner_identity", "process_group", "registry":
		return true
	}
	return false
}

// StartDirectCommandContext is the availability fallback for adapters that
// rebuild the command and its pipes after a confirmed guardian failure. The
// adapter continues to own cancellation, process-group cleanup and Wait.
func StartDirectCommandContext(ctx context.Context, cmd *exec.Cmd) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() {}, nil
}

// LogGuardianFallback deliberately excludes provider argv, env and raw errors.
func LogGuardianFallback(err error) {
	var failure *OwnedProcessStartError
	if errors.As(err, &failure) {
		slog.Warn("agent guardian unavailable; starting agent directly", "stage", failure.Stage, "reason", failure.Reason, "errno", int(failure.Errno))
	}
}

// Retryable requires successful cleanup and a narrowly classified transient
// failure. Missing executables, permissions and invalid setup never qualify.
func (e *OwnedProcessStartError) Retryable() bool {
	if !e.CleanupConfirmed || e.cause != nil {
		return false
	}
	switch e.Reason {
	case "timeout", "closed":
		return true
	case "system":
		switch e.Errno {
		case syscall.EAGAIN, syscall.EINTR, syscall.ENOMEM, syscall.ETXTBSY:
			return true
		}
	}
	return false
}
