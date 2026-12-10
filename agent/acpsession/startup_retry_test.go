package acpsession

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func startupRequestCounts(t *testing.T, path string) map[string]int {
	t.Helper()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return map[string]int{}
	}
	return requestCounts(t, path)
}

func TestGuardianRetryBudgetAndInitializeInterleaving(t *testing.T) {
	guardian := func(attempt int) agentruntime.SessionStartupProgress {
		return agentruntime.SessionStartupProgress{Phase: "process_start", Reason: "timeout", Attempt: attempt, MaxAttempts: 3}
	}
	initialize := func(attempt, limit int, reason string) agentruntime.SessionStartupProgress {
		return agentruntime.SessionStartupProgress{Phase: "initialize", Reason: reason, Attempt: attempt, MaxAttempts: limit}
	}
	fallback := agentruntime.SessionStartupProgress{Phase: "process_fallback", Reason: "timeout", Attempt: 4, MaxAttempts: 4}
	for _, tc := range []struct {
		name                       string
		guardianFailures           map[int]bool
		initFaults                 []acptest.Fault
		wantStarts, wantInitialize int
		wantSuccess                bool
		wantProgress               []agentruntime.SessionStartupProgress
		wantFinalProcessStart      bool
	}{
		{"guardian twice then success", map[int]bool{1: true, 2: true}, nil, 3, 1, true,
			[]agentruntime.SessionStartupProgress{guardian(2), guardian(3)}, false},
		{"guardian exhausted falls back", map[int]bool{1: true, 2: true, 3: true}, nil, 3, 1, true,
			[]agentruntime.SessionStartupProgress{guardian(2), guardian(3), fallback}, false},
		{"guardian then initialize then success", map[int]bool{1: true}, []acptest.Fault{{Code: -32603}}, 3, 2, true,
			[]agentruntime.SessionStartupProgress{guardian(2), initialize(3, 3, "internal")}, false},
		{"guardian then initialize timeout then success", map[int]bool{1: true}, []acptest.Fault{{DelayMS: 10000}}, 3, 2, true,
			[]agentruntime.SessionStartupProgress{guardian(2), initialize(3, 3, "timeout")}, false},
		{"initialize then guardian then success", map[int]bool{2: true}, []acptest.Fault{{Code: -32603}}, 3, 2, true,
			[]agentruntime.SessionStartupProgress{initialize(2, 2, "internal"), guardian(3)}, false},
		{"guardian twice then initialize failure", map[int]bool{1: true, 2: true}, []acptest.Fault{{Code: -32603}}, 3, 1, false,
			[]agentruntime.SessionStartupProgress{guardian(2), guardian(3)}, false},
		{"guardian then initialize exhausted", map[int]bool{1: true}, []acptest.Fault{{Code: -32603}, {Code: -32603}}, 3, 2, false,
			[]agentruntime.SessionStartupProgress{guardian(2), initialize(3, 3, "internal")}, false},
		{"initialize then guardian exhausted falls back", map[int]bool{2: true, 3: true}, []acptest.Fault{{Code: -32603}}, 3, 2, true,
			[]agentruntime.SessionStartupProgress{initialize(2, 2, "internal"), guardian(3), fallback}, false},
		{"initialize remains limited to two", nil, []acptest.Fault{{Code: -32603}, {Code: -32603}}, 2, 2, false,
			[]agentruntime.SessionStartupProgress{initialize(2, 2, "internal")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, record := faultConfig(t, map[string][]acptest.Fault{"initialize": tc.initFaults})
			cfg.Env = agentruntime.MergeEnv(cfg.Env, []string{agentruntime.OwnedProcessRegistryEnv + "=" + t.TempDir()})
			starts, delays := 0, 0
			var progress []agentruntime.SessionStartupProgress
			policy := startPolicy{initializeTimeout: 3 * time.Second, initializeAttempts: 2,
				processRetryDelay: func() time.Duration { delays++; return 0 },
				progress:          func(p agentruntime.SessionStartupProgress) { progress = append(progress, p) },
				startOwned: func(ctx context.Context, cmd *exec.Cmd) (func(), error) {
					starts++
					if tc.guardianFailures[starts] {
						return nil, &agentruntime.OwnedProcessStartError{Stage: "ready", Reason: "timeout", CleanupConfirmed: true, ExitCode: -1}
					}
					return agentruntime.StartOwnedCommandContext(ctx, cmd)
				},
			}
			p, err := startProcessWithPolicy(t.Context(), cfg, newClient(t.Context(), cfg.WorkDir, "default", cfg.Env, nil), policy)
			if p != nil {
				defer p.Close()
			}
			if (err == nil) != tc.wantSuccess || starts != tc.wantStarts {
				t.Fatalf("starts=%d err=%v", starts, err)
			}
			counts := startupRequestCounts(t, record)
			if counts["initialize"] != tc.wantInitialize || counts["session/new"] != 0 || counts["session/prompt"] != 0 {
				t.Fatalf("requests=%v", counts)
			}
			if !slices.Equal(progress, tc.wantProgress) {
				t.Fatalf("progress=%+v, want %+v", progress, tc.wantProgress)
			}
			if err != nil {
				var failure *initializationError
				if !errors.As(err, &failure) || failure.processStart != tc.wantFinalProcessStart {
					t.Fatalf("wrong final failure phase: %v", err)
				}
				phase := "初始化"
				if tc.wantFinalProcessStart {
					phase = "启动"
				}
				if !strings.HasPrefix(err.Error(), "acp: "+phase+"失败") {
					t.Fatalf("wrong final failure message: %v", err)
				}
			}
			if len(tc.guardianFailures) > 0 {
				for _, event := range progress {
					if event.Attempt > event.MaxAttempts || (event.MaxAttempts > 3 && event.Phase != "process_fallback") {
						t.Fatalf("bad progress=%v", event)
					}
				}
				if err != nil && !strings.Contains(err.Error(), "3/3") {
					t.Fatalf("lost attempt count: %v", err)
				}
				if delays == 0 {
					t.Fatal("guardian retry did not back off")
				}
			}
		})
	}
}

func TestGuardianRetryStopsOnPermanentFailureCleanupFailureAndCancel(t *testing.T) {
	for _, mode := range []string{"permission", "cleanup", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			cfg, record := testConfig(t)
			cfg.Env = agentruntime.MergeEnv(cfg.Env, []string{agentruntime.OwnedProcessRegistryEnv + "=" + t.TempDir()})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			starts, progress := 0, 0
			failure := &agentruntime.OwnedProcessStartError{Stage: "ready", Reason: "timeout", CleanupConfirmed: true}
			if mode == "permission" {
				failure.Stage = "provider_start"
				failure.Reason = "system"
				failure.Errno = syscall.EACCES
			}
			if mode == "cleanup" {
				failure.CleanupConfirmed = false
			}
			policy := startPolicy{initializeAttempts: 2, processRetryDelay: func() time.Duration { return time.Hour },
				startOwned: func(context.Context, *exec.Cmd) (func(), error) { starts++; return nil, failure },
				progress:   func(agentruntime.SessionStartupProgress) { progress++; cancel() },
			}
			p, err := startProcessWithPolicy(ctx, cfg, newClient(ctx, cfg.WorkDir, "default", cfg.Env, nil), policy)
			if p != nil {
				p.Close()
				t.Fatal("unexpected process")
			}
			if err == nil || starts != 1 {
				t.Fatalf("starts=%d err=%v", starts, err)
			}
			if mode == "cancel" {
				if progress != 1 || !errors.Is(err, context.Canceled) {
					t.Fatalf("progress=%d err=%v", progress, err)
				}
			} else if progress != 0 {
				t.Fatal("permanent/unclean failure retried")
			}
			if len(startupRequestCounts(t, record)) != 0 {
				t.Fatal("ACP request before successful startup")
			}
		})
	}
}

func TestGuardianMixedFailureCancellationKeepsLatestPhase(t *testing.T) {
	for _, backoff := range []time.Duration{0, time.Hour} {
		t.Run(backoff.String(), func(t *testing.T) {
			cfg, record := faultConfig(t, map[string][]acptest.Fault{"initialize": {{Code: -32603}}})
			cfg.Env = agentruntime.MergeEnv(cfg.Env, []string{agentruntime.OwnedProcessRegistryEnv + "=" + t.TempDir()})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			starts := 0
			policy := startPolicy{initializeTimeout: 3 * time.Second, initializeAttempts: 2, retryDelay: backoff,
				processRetryDelay: func() time.Duration { return 0 },
				progress: func(p agentruntime.SessionStartupProgress) {
					if p.Attempt == 3 {
						cancel()
					}
				},
				startOwned: func(ctx context.Context, cmd *exec.Cmd) (func(), error) {
					starts++
					if starts == 1 {
						return nil, &agentruntime.OwnedProcessStartError{Stage: "ready", Reason: "timeout", CleanupConfirmed: true}
					}
					return agentruntime.StartOwnedCommandContext(ctx, cmd)
				},
			}
			p, err := startProcessWithPolicy(ctx, cfg, newClient(ctx, cfg.WorkDir, "default", cfg.Env, nil), policy)
			if p != nil {
				p.Close()
				t.Fatal("unexpected successful startup")
			}
			if !errors.Is(err, context.Canceled) || starts != 2 || !strings.Contains(err.Error(), "初始化失败（已尝试 2/3 次）") {
				t.Fatalf("starts=%d err=%v", starts, err)
			}
			counts := startupRequestCounts(t, record)
			if counts["initialize"] != 1 || counts["session/new"] != 0 || counts["session/prompt"] != 0 {
				t.Fatalf("requests=%v", counts)
			}
		})
	}
}
