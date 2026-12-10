package acpsession

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestGuardianExhaustionFallsBackToDirectAgent(t *testing.T) {
	cfg, record := testConfig(t)
	starts := 0
	var failedPipes []*os.File
	var progress []agentruntime.SessionStartupProgress
	policy := startPolicy{
		initializeTimeout: 3 * time.Second, initializeAttempts: 2,
		processRetryDelay: func() time.Duration { return 0 },
		progress:          func(p agentruntime.SessionStartupProgress) { progress = append(progress, p) },
		startOwned: func(_ context.Context, cmd *exec.Cmd) (func(), error) {
			starts++
			failedPipes = append(failedPipes, cmd.Stdin.(*os.File), cmd.Stdout.(*os.File))
			return nil, &agentruntime.OwnedProcessStartError{Stage: "ready", Reason: "timeout", CleanupConfirmed: true, ExitCode: -1}
		},
	}
	p, err := startProcessWithPolicy(t.Context(), cfg, newClient(t.Context(), cfg.WorkDir, "default", cfg.Env, nil), policy)
	if err != nil {
		t.Fatalf("guardian failure prevented direct agent startup: %v", err)
	}
	defer p.Close()
	for _, pipe := range failedPipes {
		if _, err := pipe.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("failed start left pipe open: %v", err)
		}
	}
	if starts != 3 || !slices.Equal(p.cmd.Args, append([]string{cfg.Command}, cfg.Args(cfg.WorkDir, "")...)) {
		t.Fatalf("starts=%d direct argv=%v", starts, p.cmd.Args)
	}
	counts := startupRequestCounts(t, record)
	if counts["launch"] != 1 || counts["initialize"] != 1 || counts["session/prompt"] != 0 {
		t.Fatalf("requests=%v", counts)
	}
	if len(progress) != 3 || progress[2].Phase != "process_fallback" || progress[2].Attempt != 4 || progress[2].MaxAttempts != 4 {
		t.Fatalf("progress=%+v", progress)
	}
}

func TestGuardianFallbackStopsAfterDirectFailureOrCancellation(t *testing.T) {
	for _, mode := range []string{"cancel", "missing-provider", "initialize-error"} {
		t.Run(mode, func(t *testing.T) {
			cfg, record := faultConfig(t, map[string][]acptest.Fault{"initialize": {{Code: -32603}}})
			if mode == "missing-provider" {
				cfg.Command = filepath.Join(t.TempDir(), "missing-provider")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			starts := 0
			policy := startPolicy{
				initializeTimeout: 3 * time.Second, initializeAttempts: 2,
				processRetryDelay: func() time.Duration { return 0 },
				progress: func(p agentruntime.SessionStartupProgress) {
					if p.Phase == "process_fallback" && mode == "cancel" {
						cancel()
					}
				},
				startOwned: func(context.Context, *exec.Cmd) (func(), error) {
					starts++
					return nil, &agentruntime.OwnedProcessStartError{Stage: "ready", Reason: "timeout", CleanupConfirmed: true}
				},
			}
			p, err := startProcessWithPolicy(ctx, cfg, newClient(ctx, cfg.WorkDir, "default", cfg.Env, nil), policy)
			if p != nil {
				p.Close()
				t.Fatal("unexpected process")
			}
			if err == nil || starts != 3 {
				t.Fatalf("starts=%d err=%v", starts, err)
			}
			if mode == "cancel" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("lost cancellation: %v", err)
				}
			} else if !strings.Contains(err.Error(), "直接启动 Agent 失败") {
				t.Fatalf("lost fallback diagnostic: %v", err)
			}
			wantInitialize := 0
			if mode == "initialize-error" {
				wantInitialize = 1
			}
			counts := startupRequestCounts(t, record)
			if counts["launch"] != wantInitialize || counts["initialize"] != wantInitialize || counts["session/new"] != 0 || counts["session/prompt"] != 0 {
				t.Fatalf("unexpected restart or prompt: %v", counts)
			}
		})
	}
}
