//go:build darwin || linux

package pi

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func TestGuardianFallbackRebuildsIdenticalCommandAndPipes(t *testing.T) {
	f := newPiFixture(t, "success")
	var failed *exec.Cmd
	ownedCalls, directCalls := 0, 0
	f.agent.startOwned = func(_ context.Context, cmd *exec.Cmd) (func(), error) {
		ownedCalls++
		failed = cmd
		return nil, &agentruntime.OwnedProcessStartError{Stage: "registry", Reason: "system", CleanupConfirmed: true}
	}
	f.agent.startDirect = func(ctx context.Context, cmd *exec.Cmd) (func(), error) {
		directCalls++
		return agentruntime.StartDirectCommandContext(ctx, cmd)
	}
	s := f.start(t, "").(*Session)
	if ownedCalls != 1 || directCalls != 1 {
		t.Fatalf("starter calls owned=%d direct=%d", ownedCalls, directCalls)
	}
	if failed == nil || failed == s.cmd {
		t.Fatal("direct fallback reused the failed guardian command")
	}
	if !slices.Equal(failed.Args, s.cmd.Args) || failed.Dir != s.cmd.Dir || !slices.Equal(failed.Env, s.cmd.Env) {
		t.Fatal("direct fallback changed args, cwd, or environment")
	}
	if s.cmd.SysProcAttr == nil || !s.cmd.SysProcAttr.Setpgid {
		t.Fatal("direct fallback lost process-group ownership")
	}
	if failed.Stdin != nil {
		if _, err := failed.Stdin.(*os.File).Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("failed guardian stdin reader remains open: %v", err)
		}
	}
	if failed.Stdout != nil {
		if _, err := failed.Stdout.(*os.File).Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("failed guardian stdout writer remains open: %v", err)
		}
	}
	if err := s.Send("once", nil, nil); err != nil {
		t.Fatal(err)
	}
	if events := collectTurn(t, s); events[len(events)-1].Type != agentruntime.EventResult {
		t.Fatalf("fallback events = %+v", events)
	}
}

func TestGuardianFailureDoesNotFallbackOutsidePolicy(t *testing.T) {
	for _, test := range []struct {
		name    string
		failure error
		cancel  bool
	}{
		{name: "unclassified", failure: errors.New("synthetic startup failure")},
		{name: "cleanup uncertain", failure: &agentruntime.OwnedProcessStartError{Stage: "registry", Reason: "system", CleanupConfirmed: false}},
		{name: "provider failure", failure: &agentruntime.OwnedProcessStartError{Stage: "provider_start", Reason: "system", CleanupConfirmed: true}},
		{name: "cancellation", cancel: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newPiFixture(t, "success")
			directCalls := 0
			f.agent.startOwned = func(ctx context.Context, _ *exec.Cmd) (func(), error) {
				if test.cancel {
					return nil, ctx.Err()
				}
				return nil, test.failure
			}
			f.agent.startDirect = func(context.Context, *exec.Cmd) (func(), error) {
				directCalls++
				return nil, errors.New("must not start")
			}
			ctx, cancel := context.WithCancel(context.Background())
			if test.cancel {
				cancel()
			}
			defer cancel()
			if _, err := f.agent.StartSession(ctx, ""); err == nil {
				t.Fatal("guardian failure unexpectedly started a session")
			}
			if directCalls != 0 {
				t.Fatalf("direct fallback calls = %d", directCalls)
			}
			if _, err := os.Stat(f.record); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("provider launched despite rejected fallback: %v", err)
			}
		})
	}
}

func TestConcurrentCloseIsBoundedAndIdempotent(t *testing.T) {
	f := newPiFixture(t, "close-hang")
	f.agent.closeGrace = 20 * time.Millisecond
	f.agent.closeKillWait = time.Second
	f.agent.closeReadWait = time.Second
	s := f.start(t, "")
	before := len(agentruntime.DefaultLeakRegistry().Snapshot())
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Close = %v", err)
		}
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("concurrent Close exceeded budget: %s", elapsed)
	}
	if got := len(agentruntime.DefaultLeakRegistry().Snapshot()); got != before {
		t.Fatalf("successful close recorded leaks: before=%d after=%d", before, got)
	}
	if _, ok := <-s.Events(); ok {
		t.Fatal("event stream remains open after close")
	}
}

func TestCloseTimeoutRecordsOneSafeLeak(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	preparePiProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(reaped)
	}()
	registry := &agentruntime.LeakRegistry{}
	s := &Session{
		cfg:      sessionConfig{command: "sleep", leakRegistry: registry, closeGrace: 10 * time.Millisecond, closeKillWait: 20 * time.Millisecond, closeReadWait: 20 * time.Millisecond},
		identity: sessionIdentity{id: "synthetic"}, cmd: cmd, stdin: stdin,
		waitDone: make(chan struct{}), readDone: make(chan struct{}), pending: make(map[string]pendingRPC), events: newEventQueue(),
	}
	var first error
	for range 2 {
		err := s.Close()
		if err == nil || !strings.Contains(err.Error(), "cleanup timed out") {
			t.Fatalf("Close timeout = %v", err)
		}
		if first == nil {
			first = err
		} else if err.Error() != first.Error() {
			t.Fatalf("repeated Close changed error: %v != %v", err, first)
		}
	}
	entries := registry.Snapshot()
	if len(entries) != 1 {
		t.Fatalf("leak records = %+v", entries)
	}
	leak := entries[0]
	if leak.Owner != "pi" || leak.PID != cmd.Process.Pid || leak.Command != "sleep" || strings.Contains(leak.Command, "60") {
		t.Fatalf("unsafe or incorrect leak identity = %+v", leak)
	}
	select {
	case <-reaped:
	case <-time.After(time.Second):
		t.Fatal("synthetic process was not reaped")
	}
}

func TestOwnedProcessGroupReapsDescendant(t *testing.T) {
	for _, scenario := range []string{"close-hang", "leader-exit"} {
		t.Run(scenario, func(t *testing.T) {
			f := newPiFixture(t, scenario)
			f.agent.closeGrace = 20 * time.Millisecond
			marker := filepath.Join(t.TempDir(), "child.pid")
			f.agent.SetSessionEnv([]string{"CC_STAND_PI_FAKE_CHILD_MARKER=" + marker})
			s := f.start(t, "")
			data, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(string(data))
			if err != nil {
				t.Fatal(err)
			}
			defer syscall.Kill(pid, syscall.SIGKILL)
			if scenario == "leader-exit" {
				if err := s.Send("exit", nil, nil); err != nil {
					t.Fatal(err)
				}
				if events := collectTurn(t, s); events[len(events)-1].Type != agentruntime.EventError {
					t.Fatalf("leader-exit events = %+v", events)
				}
			} else if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-s.(*Session).waitDone:
			case <-time.After(3 * time.Second):
				t.Fatal("native leader was not reaped")
			}
			deadline := time.Now().Add(3 * time.Second)
			for !piProcessExitedForTest(pid) {
				if time.Now().After(deadline) {
					t.Fatalf("descendant %d survived %s", pid, scenario)
				}
				time.Sleep(10 * time.Millisecond)
			}
			_ = s.Close()
		})
	}
}

func piProcessExitedForTest(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return false
	}
	fields := strings.Fields(string(data[end+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}
