package acpsession

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const (
	initializeAttemptTimeout = 45 * time.Second
	initializeAttempts       = 2
	initializeRetryDelay     = 250 * time.Millisecond
	processStartAttempts     = 3
	sessionSetupTimeout      = 20 * time.Second
	closeTimeout             = 3 * time.Second
	stderrLimit              = 32 * 1024
)

type startPolicy struct {
	initializeTimeout  time.Duration
	initializeAttempts int
	retryDelay         time.Duration
	progress           func(agentruntime.SessionStartupProgress)
	reap               func(*process) error // nil uses Close; deterministic failure injection in package tests
	startOwned         func(context.Context, *exec.Cmd) (func(), error)
	processRetryDelay  func() time.Duration
	direct             bool // final fallback; never re-enter guardian retry policy
}

var defaultStartPolicy = startPolicy{
	initializeTimeout:  initializeAttemptTimeout,
	initializeAttempts: initializeAttempts,
	retryDelay:         initializeRetryDelay,
}

// Config contains only process and ACP session settings. Roles and tool authority
// belong to the caller, never to the transport.
type Config struct {
	Command string
	// Args receives the canonical process cwd and optional session display name.
	Args    func(cwd, name string) []string
	WorkDir string
	// Env is a complete child environment; nil means inherit. Client terminals
	// use the same base, so an adapter's environment filter is not undone.
	Env           []string
	Mode          string
	SystemPrompt  string
	Model         string
	ModelConfigID string
	SessionMode   string
	SessionMeta   map[string]any
	PromptMeta    map[string]any
	// InlinePromptError recognizes a provider-specific failure returned as a
	// successful prompt. Its error must be safe to log.
	InlinePromptError func(string) error
	// ClientMeta is sent as clientCapabilities._meta in initialize. Cursor's
	// session/set_model is gated on parameterizedModelPicker=true.
	ClientMeta map[string]any
	// PersistentID is used by a proxy provider such as OpenClaw whose durable
	// Gateway key differs from the ACP connection's session ID.
	PersistentID  string
	name          string
	neutralLaunch bool
}

type process struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	conn       *acp.Connection
	client     *client
	init       acp.InitializeResponse
	stderr     *lockedTailBuffer
	done       chan struct{}
	waitMu     sync.Mutex
	waitErr    error
	cleanupErr error // guarded by waitMu; excludes the provider's exit status
	closeOnce  sync.Once
	closeErr   error
}

func startProcess(ctx context.Context, cfg Config, client *client) (*process, error) {
	return startProcessWithPolicy(ctx, cfg, client, defaultStartPolicy)
}

func startProcessWithPolicy(ctx context.Context, cfg Config, client *client, policy startPolicy) (*process, error) {
	if policy.initializeTimeout <= 0 {
		policy.initializeTimeout = initializeAttemptTimeout
	}
	if policy.initializeAttempts <= 0 {
		policy.initializeAttempts = 1
	}
	policy.initializeAttempts = min(policy.initializeAttempts, initializeAttempts)
	if policy.startOwned == nil {
		policy.startOwned = agentruntime.StartOwnedCommandContext
	}
	if policy.processRetryDelay == nil {
		policy.processRetryDelay = func() time.Duration { return time.Duration(1+rand.IntN(3)) * time.Second }
	}
	limit, initializeFailures := policy.initializeAttempts, 0
	lastProcessStart := false
	var lastErr error
	for attempt := 1; attempt <= limit; attempt++ {
		if err := ctx.Err(); err != nil {
			if attempt > 1 {
				return nil, &initializationError{last: err, attempts: attempt - 1, limit: limit, processStart: lastProcessStart}
			}
			return nil, err
		}
		proc, retryable, err := startProcessAttempt(ctx, cfg, client, policy)
		if err == nil {
			return proc, nil
		}
		var startupErr *agentruntime.OwnedProcessStartError
		var requestErr *RequestError
		delay, reason, phase := policy.retryDelay, "internal", "initialize"
		// The launch budget stays expanded after a guardian failure, but the
		// diagnostic phase must describe this failure, not an earlier one.
		lastProcessStart = errors.As(err, &startupErr)
		if lastProcessStart {
			limit = processStartAttempts
			retryable, reason = startupErr.Retryable(), startupErr.Reason
			if retryable && attempt < limit && ctx.Err() == nil {
				delay = policy.processRetryDelay()
			}
		} else {
			initializeFailures++
			retryable = retryable && initializeFailures < policy.initializeAttempts
		}
		if errors.As(err, &requestErr) {
			requestErr.Attempts = initializeFailures
			reason = requestErr.Kind
		}
		if lastProcessStart {
			phase = "process_start"
		}
		lastErr = &initializationError{last: err, attempts: attempt, limit: limit, processStart: lastProcessStart}
		if !retryable || attempt == limit || ctx.Err() != nil {
			if ctx.Err() == nil && agentruntime.GuardianFallbackAllowed(err) {
				if policy.progress != nil {
					policy.progress(agentruntime.SessionStartupProgress{Phase: "process_fallback", Reason: startupErr.Reason, Attempt: attempt + 1, MaxAttempts: attempt + 1})
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				agentruntime.LogGuardianFallback(err)
				policy.startOwned, policy.direct = agentruntime.StartDirectCommandContext, true
				proc, _, directErr := startProcessAttempt(ctx, cfg, client, policy)
				if directErr != nil {
					return nil, fmt.Errorf("acp: guardian 不可用，直接启动 Agent 失败: %w", directErr)
				}
				return proc, nil
			}
			return nil, lastErr
		}
		if policy.progress != nil {
			policy.progress(agentruntime.SessionStartupProgress{Phase: phase, Reason: reason, Attempt: attempt + 1, MaxAttempts: limit})
		}
		if delay <= 0 {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, &initializationError{last: ctx.Err(), attempts: attempt, limit: limit, processStart: lastProcessStart}
		case <-timer.C:
		}
	}
	return nil, lastErr
}

func startProcessAttempt(ctx context.Context, cfg Config, client *client, policy startPolicy) (*process, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	client.terminalsMu.Lock()
	client.terminalsClosed = false
	client.terminalsMu.Unlock()
	launchDir := cfg.WorkDir
	removeLaunchDir := false
	if cfg.neutralLaunch {
		var err error
		launchDir, err = os.MkdirTemp("", "cc-stand-acp-")
		if err != nil {
			return nil, false, fmt.Errorf("acp: create neutral launch dir: %w", err)
		}
		removeLaunchDir = true
	}
	cleanupLaunchDir := removeLaunchDir
	defer func() {
		if cleanupLaunchDir {
			_ = os.RemoveAll(launchDir)
		}
	}()
	var args []string
	if cfg.Args != nil {
		args = cfg.Args(launchDir, cfg.name)
	}
	cmd := exec.Command(cfg.Command, args...) //nolint:gosec -- configured agent executable.
	cmd.Dir = launchDir
	cmd.Env = cfg.Env
	cmd.WaitDelay = 2 * time.Second
	prepareCmdForKill(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, false, fmt.Errorf("acp: stdin pipe: %w", err)
	}
	// StartOwned may fail before Cmd.Start runs its descriptor cleanup.
	defer func() {
		if pipe, ok := cmd.Stdin.(io.Closer); ok {
			_ = pipe.Close()
		}
	}()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, false, fmt.Errorf("acp: stdout pipe: %w", err)
	}
	defer func() {
		if pipe, ok := cmd.Stdout.(io.Closer); ok {
			_ = pipe.Close()
		}
	}()
	stderr := &lockedTailBuffer{limit: stderrLimit}
	cmd.Stderr = stderr
	release, err := policy.startOwned(ctx, cmd)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, false, fmt.Errorf("acp: start: %w", err)
	}
	cleanupLaunchDir = false

	proc := &process{
		cmd: cmd, stdin: stdin, client: client, stderr: stderr, done: make(chan struct{}),
	}
	// The SDK logs raw malformed frames and notification errors by default.
	// Install the whitelist logger before any receive goroutine can read a
	// frame. Only local queue overflow counters may leave the SDK logger.
	ready := make(chan struct{})
	proc.conn = acp.NewConnection(client.handleRequest, stdin, connectionReader{Reader: stdout, ready: ready})
	proc.conn.SetLogger(slog.New(safeSDKHandler{target: slog.Default()}))
	close(ready)
	go func() {
		err := cmd.Wait()
		release()
		var cleanupErr error
		if policy.direct {
			// With no guardian, the adapter also reaps tools when their leader exits.
			cleanupErr = forceKillCmd(cmd)
			err = errors.Join(err, cleanupErr)
		}
		if removeLaunchDir {
			_ = os.RemoveAll(launchDir)
		}
		proc.waitMu.Lock()
		proc.waitErr = err
		proc.cleanupErr = cleanupErr
		proc.waitMu.Unlock()
		client.closeTerminals()
		close(proc.done)
	}()

	initializeCtx, cancel := context.WithTimeout(ctx, policy.initializeTimeout)
	defer cancel()
	initResponse, err := acp.SendRequest[acp.InitializeResponse](proc.conn, initializeCtx, "initialize", acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber,
		ClientCapabilities: acp.ClientCapabilities{
			Fs:       acp.FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true},
			Terminal: true,
			Meta:     cfg.ClientMeta,
		},
		ClientInfo: &acp.Implementation{Name: "cc-stand", Title: acp.Ptr("cc-stand"), Version: "dev"},
	})
	if err != nil {
		requestErr := safeRequestError("initialize", err, initializeCtx, proc.conn)
		reap := policy.reap
		if reap == nil {
			reap = (*process).Close
		}
		if closeErr := reap(proc); closeErr != nil {
			return nil, false, fmt.Errorf("%w; ACP child 回收失败，停止重试", requestErr)
		}
		retryable := ctx.Err() == nil && (requestErr.Kind == "timeout" || requestErr.Kind == "disconnected" || requestErr.Code == -32603)
		return nil, retryable, requestErr
	}
	if initResponse.ProtocolVersion != acp.ProtocolVersionNumber {
		_ = proc.Close()
		return nil, false, fmt.Errorf("acp: protocol version %d is incompatible with %d", initResponse.ProtocolVersion, acp.ProtocolVersionNumber)
	}
	proc.init = initResponse
	return proc, false, nil
}

type connectionReader struct {
	io.Reader
	ready <-chan struct{}
}

func (r connectionReader) Read(p []byte) (int, error) { <-r.ready; return r.Reader.Read(p) }

func (p *process) WaitErr() error {
	p.waitMu.Lock()
	defer p.waitMu.Unlock()
	return p.waitErr
}

func (p *process) Close() error {
	if p == nil {
		return nil
	}
	p.closeOnce.Do(func() {
		p.client.cancelPendingPermissions()
		p.client.closeTerminals()
		_ = p.stdin.Close()
		_ = signalProcessGroup(p.cmd, 15)
		select {
		case <-p.done:
		case <-time.After(closeTimeout):
			slog.Warn("acp: graceful close timed out; killing process group")
			if err := forceKillCmd(p.cmd); err != nil {
				p.closeErr = err
			}
			select {
			case <-p.done:
			case <-time.After(2 * time.Second):
				if p.closeErr == nil {
					p.closeErr = fmt.Errorf("acp: process did not exit after force kill")
				}
				agentruntime.DefaultLeakRegistry().Record(agentruntime.ProcessLeak{
					Owner: "acp", PID: p.cmd.Process.Pid, Command: filepath.Base(p.cmd.Path),
					Reason: "process did not exit after force kill",
				})
			}
		}
		p.waitMu.Lock()
		cleanupErr := p.cleanupErr
		p.waitMu.Unlock()
		if cleanupErr != nil {
			p.closeErr = errors.Join(p.closeErr, cleanupErr)
			agentruntime.DefaultLeakRegistry().Record(agentruntime.ProcessLeak{
				Owner: "acp", PID: p.cmd.Process.Pid, Command: filepath.Base(p.cmd.Path),
				Reason: "direct agent process-group cleanup failed",
			})
		}
	})
	return p.closeErr
}

type lockedTailBuffer struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

func (b *lockedTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.data = append(b.data, p...)
	if b.limit > 0 && len(b.data) > b.limit {
		b.data = append([]byte(nil), b.data[len(b.data)-b.limit:]...)
	}
	return n, nil
}

func (b *lockedTailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(append([]byte(nil), b.data...))
}
