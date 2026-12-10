package acpsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func faultConfig(t *testing.T, faults map[string][]acptest.Fault) (Config, string) {
	t.Helper()
	cfg, record := testConfig(t)
	path := filepath.Join(cfg.WorkDir, "faults.json")
	data, err := json.Marshal(faults)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Env = append(cfg.Env, "ACP_TEST_FAULTS_FILE="+path)
	return cfg, record
}

func requestCounts(t *testing.T, path string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, m := range acptest.Read(t, path) {
		counts[m.Method]++
	}
	return counts
}

func TestInitializeInternalErrorRetryBound(t *testing.T) {
	for _, tc := range []struct {
		name    string
		faults  []acptest.Fault
		success bool
	}{
		{"internal then success", []acptest.Fault{{Code: -32603, Bare: true}}, true},
		{"internal twice", []acptest.Fault{{Code: -32603}, {Code: -32603}}, false},
		{"disconnect then success", []acptest.Fault{{Disconnect: true}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, record := faultConfig(t, map[string][]acptest.Fault{"initialize": tc.faults})
			s, err := NewSession(t.Context(), cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			err = s.Send("synthetic", nil, nil)
			if (err == nil) != tc.success {
				t.Fatalf("Send = %v, success = %v", err, tc.success)
			}
			if err == nil {
				acptest.Turn(t, s)
			} else if strings.Contains(err.Error(), "synthetic-private") {
				t.Fatal("private payload leaked")
			}
			counts := requestCounts(t, record)
			wantPrompts := 0
			if tc.success {
				wantPrompts = 1
			}
			if counts["initialize"] != 2 || counts["session/new"] != wantPrompts || counts["session/prompt"] != wantPrompts {
				t.Fatalf("requests = %v", counts)
			}
		})
	}
}

func TestInitializePermanentAndSessionSetupErrorsDoNotRetry(t *testing.T) {
	for _, tc := range []struct {
		method string
		code   int
	}{
		{"initialize", -32000}, {"initialize", -32600}, {"initialize", -32601}, {"initialize", -32602}, {"initialize", -32700}, {"initialize", -32800},
		{"session/new", -32603}, {"session/load", -32603}, {"session/resume", -32603}, {"session/set_model", -32603}, {"session/set_mode", -32603},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.method, tc.code), func(t *testing.T) {
			cfg, record := faultConfig(t, map[string][]acptest.Fault{tc.method: {{Code: tc.code}}})
			resume := ""
			if tc.method == "session/load" || tc.method == "session/resume" {
				resume = "existing"
			}
			if tc.method == "session/resume" {
				cfg.Env = append(cfg.Env, "ACP_TEST_RESUME_ONLY=1")
			}
			if tc.method == "session/set_model" {
				cfg.Model = "synthetic"
			}
			if tc.method == "session/set_mode" {
				cfg.SessionMode = "synthetic"
			}
			s, err := NewSession(t.Context(), cfg, resume)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.Send("never delivered", nil, nil); err == nil {
				t.Fatal("expected failure")
			}
			counts := requestCounts(t, record)
			if counts["initialize"] != 1 || counts["session/prompt"] != 0 {
				t.Fatalf("requests = %v", counts)
			}
		})
	}
}

func TestInitializeLastReasonAttemptsAndReap(t *testing.T) {
	for _, tc := range []struct {
		name     string
		faults   []acptest.Fault
		kind     string
		attempts int
		reapFail bool
	}{
		{"timeout then internal", []acptest.Fault{{DelayMS: 3000}, {Code: -32603}}, "internal", 2, false},
		{"internal then auth", []acptest.Fault{{Code: -32603}, {Code: -32000}}, "rejected", 2, false},
		{"reap failed", []acptest.Fault{{Code: -32603}}, "internal", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, record := faultConfig(t, map[string][]acptest.Fault{"initialize": tc.faults})
			var progress []agentruntime.SessionStartupProgress
			policy := startPolicy{initializeTimeout: 300 * time.Millisecond, initializeAttempts: 2, progress: func(p agentruntime.SessionStartupProgress) { progress = append(progress, p) }}
			if tc.reapFail {
				policy.reap = func(p *process) error { _ = p.Close(); return errors.New("synthetic reap failure") }
			}
			p, err := startProcessWithPolicy(t.Context(), cfg, newClient(t.Context(), cfg.WorkDir, "default", cfg.Env, nil), policy)
			if p != nil {
				p.Close()
				t.Fatal("unexpected success")
			}
			var safe *RequestError
			if !errors.As(err, &safe) || safe.Kind != tc.kind || safe.Attempts != tc.attempts || !strings.Contains(err.Error(), fmt.Sprintf("%d/2", tc.attempts)) {
				t.Fatalf("last error = %v / %#v", err, safe)
			}
			if len(progress) != tc.attempts-1 || requestCounts(t, record)["initialize"] != tc.attempts {
				t.Fatal("retry count/reap gate mismatch")
			}
			if tc.name == "timeout then internal" && progress[0].Reason != "timeout" {
				t.Fatal("first failure was not classified as a local timeout")
			}
		})
	}
}

func TestInitializeProgressAndBackoffCancellationAreSendScoped(t *testing.T) {
	cfg, record := faultConfig(t, map[string][]acptest.Fault{"initialize": {{Code: -32603, Bare: true}}})
	s, err := NewSession(t.Context(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	progressSeen := false
	err = s.SendWithProgress(ctx, "never delivered", nil, nil, func(p agentruntime.SessionStartupProgress) {
		progressSeen = true
		if p.Phase != "initialize" || p.Reason != "internal" || p.Attempt != 2 || p.MaxAttempts != 2 {
			t.Errorf("progress = %#v", p)
		}
		if len(s.events.ch) != 0 {
			t.Error("startup progress entered ordinary model events")
		}
		cancel()
	})
	if !progressSeen || !errors.Is(err, context.Canceled) {
		t.Fatalf("progress=%v err=%v", progressSeen, err)
	}
	counts := requestCounts(t, record)
	if counts["initialize"] != 1 || counts["session/new"] != 0 || counts["session/prompt"] != 0 {
		t.Fatalf("requests after backoff cancel = %v", counts)
	}
}

func TestInitializeLocalFailuresAndVersionDoNotRetry(t *testing.T) {
	for _, kind := range []string{"binary", "cwd", "version"} {
		t.Run(kind, func(t *testing.T) {
			cfg, record := testConfig(t)
			if kind == "binary" {
				cfg.Command = filepath.Join(cfg.WorkDir, "missing")
			}
			if kind == "cwd" {
				cfg.WorkDir = filepath.Join(cfg.WorkDir, "missing")
			}
			if kind == "version" {
				cfg, record = scriptedConfig(t, map[string][]any{"initialize": {map[string]any{"protocolVersion": 999}}})
			}
			progress := 0
			p, err := startProcessWithPolicy(t.Context(), cfg, newClient(t.Context(), cfg.WorkDir, "default", cfg.Env, nil), startPolicy{initializeTimeout: time.Second, initializeAttempts: 2, progress: func(agentruntime.SessionStartupProgress) { progress++ }})
			if p != nil {
				p.Close()
				t.Fatal("unexpected success")
			}
			attempts := "1/2"
			var startupErr *agentruntime.OwnedProcessStartError
			if errors.As(err, &startupErr) {
				attempts = "1/3"
			}
			if err == nil || progress != 0 || !strings.Contains(err.Error(), attempts) {
				t.Fatalf("err=%v progress=%d", err, progress)
			}
			if kind == "version" && requestCounts(t, record)["initialize"] != 1 {
				t.Fatal("version error retried")
			}
		})
	}
}

func TestPrompt500IsStructuredAndTransportDoesNotReplay(t *testing.T) {
	cfg, record := faultConfig(t, map[string][]acptest.Fault{"session/prompt": {{Code: 500, ToolStatus: "completed"}}})
	s, err := NewSession(t.Context(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("synthetic", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	last := events[len(events)-1]
	if !IsPromptInternalError(last.Error) || strings.Contains(last.Error.Error(), "synthetic-private") || requestCounts(t, record)["session/prompt"] != 1 {
		t.Fatalf("prompt error = %v", last.Error)
	}
	if len(events) != 3 {
		t.Fatalf("tool history lost: %d events", len(events))
	}
}

func TestInitializeMalformedSensitivePayloadIsNotLogged(t *testing.T) {
	logs := &lockedTailBuffer{limit: 64 * 1024}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer slog.SetDefault(old)
	cfg, _ := faultConfig(t, map[string][]acptest.Fault{"initialize": {{RawLine: "synthetic-private-secret"}, {RawLine: "synthetic-private-secret"}}})
	p, err := startProcessWithPolicy(t.Context(), cfg, newClient(t.Context(), cfg.WorkDir, "default", cfg.Env, nil), startPolicy{initializeTimeout: 250 * time.Millisecond, initializeAttempts: 2})
	if p != nil {
		p.Close()
		t.Fatal("malformed initialize unexpectedly succeeded")
	}
	if err == nil || strings.Contains(err.Error(), "synthetic-private") || strings.Contains(logs.String(), "synthetic-private") {
		t.Fatal("raw protocol payload escaped safe diagnostics")
	}
}

func TestInitializeCancellationStopsNextAttempt(t *testing.T) {
	cfg, record := faultConfig(t, map[string][]acptest.Fault{"initialize": {{DelayMS: 3000}}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	observed := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			data, err := os.ReadFile(record)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				observed <- err
				cancel()
				return
			}
			if strings.Contains(string(data), `"method":"initialize"`) {
				// Cancel inside initialize, not during child startup on a busy host.
				observed <- nil
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				observed <- ctx.Err()
				return
			case <-ticker.C:
			}
		}
	}()
	p, err := startProcessWithPolicy(ctx, cfg, newClient(ctx, cfg.WorkDir, "default", cfg.Env, nil), startPolicy{initializeTimeout: 10 * time.Second, initializeAttempts: 2, retryDelay: 250 * time.Millisecond})
	cancel()
	observationErr := <-observed
	if p != nil {
		p.Close()
		t.Fatal("started after cancellation")
	}
	if observationErr != nil {
		t.Fatalf("observe initialize before cancellation: %v", observationErr)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if counts := requestCounts(t, record); counts["initialize"] != 1 {
		t.Fatalf("requests = %v", counts)
	}
}
