//go:build darwin || linux

package agentruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

const ownedProcessFlag = "--cc-stand-owned-process-v1"
const OwnedProcessRegistryEnv = "CC_STAND_PROCESS_REGISTRY"

type ownedProcessRecord struct {
	Version       int    `json:"version"`
	PID           int    `json:"pid"`
	Identity      string `json:"identity"`
	OwnerPID      int    `json:"owner_pid"`
	OwnerIdentity string `json:"owner_identity"`
	Executable    string `json:"executable"`
}

// The private re-exec entry works for the product binary and adapter test binaries.
// It runs before either CLI or testing flags are parsed. Descriptor 3 is the
// parent-only lease; descriptor 4 acknowledges registration and provider startup.
func init() {
	if len(os.Args) >= 5 && os.Args[1] == ownedProcessFlag {
		os.Exit(runOwnedProcess())
	}
}

func ownedRegistryDir(env []string) (string, error) {
	dir := ""
	if env == nil {
		env = os.Environ()
	}
	for _, kv := range env {
		if len(kv) > len(OwnedProcessRegistryEnv)+1 && kv[:len(OwnedProcessRegistryEnv)+1] == OwnedProcessRegistryEnv+"=" {
			dir = kv[len(OwnedProcessRegistryEnv)+1:]
		}
	}
	if dir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(cache, "cc-stand", "owned-processes")
	}
	return filepath.Abs(dir)
}

// StartOwnedCommand must replace cmd.Start, after pipes and process-group setup.
// The returned release is called after cmd.Wait; no descriptor is inherited by tools.
func StartOwnedCommand(cmd *exec.Cmd) (func(), error) {
	return StartOwnedCommandContext(context.Background(), cmd)
}

// StartOwnedCommandContext cancels only startup; the returned lease owns the
// lifetime after successful startup, independently of this context.
func StartOwnedCommandContext(ctx context.Context, cmd *exec.Cmd) (func(), error) {
	return startOwnedCommand(ctx, cmd, 10*time.Second)
}

func startOwnedCommand(ctx context.Context, cmd *exec.Cmd, readyTimeout time.Duration) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cmd.Err != nil {
		return nil, cmd.Err // The provider could not be resolved; guardian is unrelated.
	}
	if cmd.Dir != "" {
		info, err := os.Stat(cmd.Dir)
		if err != nil {
			return nil, ownedPreStartFailure("provider_start", err)
		}
		if !info.IsDir() {
			return nil, ownedPreStartFailure("provider_start", syscall.ENOTDIR)
		}
	}
	if len(cmd.ExtraFiles) != 0 {
		return nil, fmt.Errorf("owned process: extra descriptors are unsupported")
	}
	dir, err := ownedRegistryDir(cmd.Env)
	if err != nil {
		return nil, ownedPreStartFailure("registry", err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, ownedPreStartFailure("registry", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, ownedPreStartFailure("registry", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ownedPreStartFailure("registry", syscall.EINVAL)
	}
	if err := ReapOwnedProcesses(dir); err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, ownedPreStartFailure("guardian_start", err)
	}
	leaseR, leaseW, err := os.Pipe()
	if err != nil {
		return nil, ownedPreStartFailure("guardian_start", err)
	}
	readyR, readyW, err := os.Pipe()
	if err != nil {
		leaseR.Close()
		leaseW.Close()
		return nil, ownedPreStartFailure("guardian_start", err)
	}
	release := func() { _ = leaseW.Close() }
	originalPath, originalArgs := cmd.Path, append([]string(nil), cmd.Args...)
	cmd.Path = self
	cmd.Args = append([]string{self, ownedProcessFlag, dir, originalPath}, originalArgs...)
	cmd.ExtraFiles = []*os.File{leaseR, readyW}
	err = ctx.Err()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		leaseR.Close()
		leaseW.Close()
		readyR.Close()
		readyW.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ownedPreStartFailure("guardian_start", err)
	}
	leaseR.Close()
	readyW.Close()
	if failure := awaitOwnedReady(ctx, readyR, readyTimeout); failure != nil {
		release()
		failure.CleanupConfirmed, failure.ExitCode = cleanupOwnedStartup(cmd)
		slog.Warn("agent guardian startup failed", "pid", cmd.Process.Pid, "stage", failure.Stage, "reason", failure.Reason,
			"errno", int(failure.Errno), "elapsed", failure.Elapsed, "exit_code", failure.ExitCode, "cleanup_confirmed", failure.CleanupConfirmed)
		return nil, failure
	}
	return release, nil
}

// No child exists yet, so falling back cannot overlap an earlier provider.
func ownedPreStartFailure(stage string, err error) *OwnedProcessStartError {
	var errno syscall.Errno
	_ = errors.As(err, &errno)
	return &OwnedProcessStartError{Stage: stage, Reason: "system", Errno: errno, ExitCode: -1, CleanupConfirmed: true}
}

// Success retains the original single-byte protocol. Failure has a separate
// marker and a bounded, allowlisted payload on the private readiness pipe.
type ownedStartupFailure struct {
	Stage string        `json:"stage"`
	Errno syscall.Errno `json:"errno"`
}

func awaitOwnedReady(ctx context.Context, ready *os.File, timeout time.Duration) *OwnedProcessStartError {
	started := time.Now()
	defer ready.Close()
	stop := context.AfterFunc(ctx, func() { _ = ready.Close() })
	defer stop()
	failure := &OwnedProcessStartError{Stage: "ready", Reason: "protocol", ExitCode: -1}
	readingFailure := false
	err := ready.SetReadDeadline(started.Add(timeout))
	if err == nil {
		var marker [1]byte
		_, err = io.ReadFull(ready, marker[:])
		if err == nil && marker[0] == 1 && ctx.Err() == nil {
			return nil
		}
		if err == nil && marker[0] == 2 {
			readingFailure = true
			var detail ownedStartupFailure
			err = json.NewDecoder(io.LimitReader(ready, 512)).Decode(&detail)
			if err == nil {
				switch detail.Stage {
				case "guardian_identity", "owner_identity", "process_group", "registry", "lease", "provider_start":
					failure.Stage, failure.Reason, failure.Errno = detail.Stage, "system", detail.Errno
				}
			}
		}
	}
	switch {
	case ctx.Err() != nil:
		failure.Reason, failure.cause = "canceled", ctx.Err()
	case errors.Is(err, os.ErrDeadlineExceeded):
		failure.Reason = "timeout"
	case !readingFailure && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)):
		failure.Reason = "closed"
	}
	failure.Elapsed = time.Since(started)
	return failure
}

// A failed start is retryable only after group termination was accepted and the
// guardian was reaped. Retain its record on uncertainty for later diagnostics.
func cleanupOwnedStartup(cmd *exec.Cmd) (bool, int) {
	killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	cmd.WaitDelay = 2 * time.Second
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case waitErr := <-done:
		var exited *exec.ExitError
		clean := (killErr == nil || errors.Is(killErr, syscall.ESRCH)) &&
			(waitErr == nil || errors.As(waitErr, &exited))
		code := -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		return clean, code
	case <-time.After(3 * time.Second):
		return false, -1
	}
}

func runOwnedProcess() int {
	lease := os.NewFile(3, "parent-lease")
	ready := os.NewFile(4, "startup-ready")
	if lease == nil || ready == nil {
		return 125
	}
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	fail := func(stage string, err error) int {
		var errno syscall.Errno
		_ = errors.As(err, &errno)
		_, _ = ready.Write([]byte{2})
		_ = json.NewEncoder(ready).Encode(ownedStartupFailure{Stage: stage, Errno: errno})
		return 125
	}
	// Stay alive while a group TERM gives the provider its graceful-close window.
	// A caught handler (not SIG_IGN) resets to the default in the executed child.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	pid, owner := os.Getpid(), os.Getppid()
	identity, err := ownedProcessIdentity(pid)
	if err != nil {
		return fail("guardian_identity", err)
	}
	ownerID, err := ownedProcessIdentity(owner)
	if err != nil {
		return fail("owner_identity", err)
	}
	group, err := syscall.Getpgid(pid)
	if err != nil || group != pid {
		return fail("process_group", err)
	}
	record := ownedProcessRecord{1, pid, identity, owner, ownerID, os.Args[3]}
	if err := writeOwnedProcessRecord(os.Args[2], record); err != nil {
		return fail("registry", err)
	}
	lost := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, lease); close(lost) }()
	select {
	case <-lost:
		return fail("lease", nil)
	default:
	}
	child := &exec.Cmd{Path: os.Args[3], Args: os.Args[4:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Env: os.Environ()}
	if err := child.Start(); err != nil {
		return fail("provider_start", err)
	}
	if _, err := ready.Write([]byte{1}); err != nil {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return 125
	}
	ready.Close()
	exited := make(chan struct{})
	go func() { _ = child.Wait(); close(exited) }()
	select {
	case <-lost:
	case <-exited:
	}
	// Include the guardian itself: nobody remains to hold the protocol pipes open.
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	return 125
}

// writeOwnedProcessRecord publishes a complete private record before a provider
// may start. A failed write leaves an existing record intact and removes the temp.
func writeOwnedProcessRecord(dir string, record ownedProcessRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".starting-")
	if err != nil {
		return err
	}
	name := temp.Name()
	if _, err = temp.Write(data); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, filepath.Join(dir, strconv.Itoa(record.PID)+".json"))
	}
	if err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// ReapOwnedProcesses only signals a matching recorded group with a dead owner.
// Unknown identities fail closed. Historical integer-only proxy PID files are separate.
func ReapOwnedProcesses(dir string) error {
	if dir == "" {
		var err error
		dir, err = ownedRegistryDir(nil)
		if err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var r ownedProcessRecord
		if json.Unmarshal(data, &r) != nil || r.Version != 1 || r.PID <= 1 || r.OwnerPID <= 1 || r.Identity == "" || r.OwnerIdentity == "" {
			continue
		}
		actual, err := ownedProcessIdentity(r.PID)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			_ = os.Remove(path)
			continue
		}
		if err != nil || actual != r.Identity {
			continue
		}
		parent, err := ownedProcessIdentity(r.OwnerPID)
		if err == nil && parent == r.OwnerIdentity {
			continue
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
			continue
		}
		group, err := syscall.Getpgid(r.PID)
		if err != nil || group != r.PID {
			continue
		}
		// Recheck birth identity immediately before signalling; never trust PID alone.
		if current, err := ownedProcessIdentity(r.PID); err != nil || current != r.Identity {
			continue
		}
		if err := syscall.Kill(-r.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("owned process: reclaim group: %w", err)
		}
	}
	return nil
}

// ProcessIdentity returns a kernel creation identity, not a PID-only ownership claim.
func ProcessIdentity(pid int) (string, error) { return ownedProcessIdentity(pid) }
