//go:build unix

package codex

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

func TestAppServerReapsToolProcessGroup(t *testing.T) {
	for _, direct := range []bool{false, true} {
		t.Run(map[bool]string{false: "guardian", true: "direct-fallback"}[direct], func(t *testing.T) {
			testAppServerReapsToolProcessGroup(t, direct)
		})
	}
}

func testAppServerReapsToolProcessGroup(t *testing.T, direct bool) {
	for _, how := range []string{"close", "parent-cancel", "leader-exit"} {
		t.Run(how, func(t *testing.T) {
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(exe, " ") {
				t.Skip("cli_path contains spaces")
			}
			marker := filepath.Join(t.TempDir(), "child.pid")
			registry := t.TempDir()
			if direct {
				registry = filepath.Join(registry, "unavailable")
				if err := os.WriteFile(registry, []byte("synthetic blocked registry"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			a, err := New(map[string]any{"cli_path": exe + " -test.run=^TestDefaultBackendHelper$ --", "work_dir": t.TempDir(), "env": map[string]string{"CC_STAND_CODEX_DEFAULT_HELPER": "1", "CC_STAND_CODEX_CHILD_MARKER": marker, agentruntime.OwnedProcessRegistryEnv: registry}})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			session, err := a.StartSession(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			s := session.(*appServerSession)
			if direct && slices.Contains(s.cmd.Args, "--cc-stand-owned-process-v1") {
				t.Fatal("fallback still launched a guardian")
			}
			data, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(string(data))
			if err != nil {
				t.Fatal(err)
			}
			defer syscall.Kill(pid, syscall.SIGKILL)
			switch how {
			case "close":
				var wg sync.WaitGroup
				for i := 0; i < 3; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						if err := s.Close(); err != nil {
							t.Error(err)
						}
					}()
				}
				wg.Wait()
			case "parent-cancel":
				cancel()
			case "leader-exit":
				_ = s.request("test/exit", nil, nil)
			}
			deadline := time.After(4 * time.Second)
			for {
				select {
				case _, ok := <-s.Events():
					if !ok {
						goto closed
					}
				case <-deadline:
					t.Fatal("event channel did not close")
				}
			}
		closed:
			until := time.Now().Add(3 * time.Second)
			for !processExitedForTest(pid) {
				if time.Now().After(until) {
					t.Fatalf("tool child %d survived %s", pid, how)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if s.Alive() {
				t.Fatal("session still alive")
			}
		})
	}
}

func TestAppServerCloseTimeoutRecordsLeakAndDropsLateEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &appServerSession{ctx: ctx, cancel: cancel, events: make(chan agentruntime.Event, 1), pending: make(map[int64]chan rpcResponseEnvelope)}
	s.wg.Add(1) // Simulate an unjoinable producer without leaving a real process behind.
	defer s.wg.Done()
	before := len(agentruntime.DefaultLeakRegistry().Snapshot())
	if err := s.Close(); err == nil {
		t.Fatal("cleanup timeout reported success")
	}
	if err := s.Close(); err == nil {
		t.Fatal("repeated close lost failure")
	}
	s.emit(agentruntime.Event{Type: agentruntime.EventResult}) // Must not panic after the bounded close.
	entries := agentruntime.DefaultLeakRegistry().Snapshot()
	if len(entries) != before+1 || entries[len(entries)-1].Owner != "codex-app-server" {
		t.Fatal("missing or duplicate leak record")
	}
}

// Exited accepts a missing PID or a Linux zombie. Container PID 1 may leave a
// killed orphan unreaped: kill(pid, 0) still succeeds, but it cannot execute.
// Read/parse failures fail closed so a live child never passes the assertion.
func processExitedForTest(pid int) bool {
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

func TestAppServerClosePreservesProcessCleanupFailure(t *testing.T) {
	for _, stalled := range []bool{false, true} {
		t.Run(strconv.FormatBool(stalled), func(t *testing.T) {
			testAppServerClosePreservesProcessCleanupFailure(t, stalled)
		})
	}
}

func testAppServerClosePreservesProcessCleanupFailure(t *testing.T, stalled bool) {
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.Command("/synthetic/codex")
	// Keep a real owned process alive while verifying its diagnostic identity.
	// Older Go versions invalidate Process.Pid after Wait.
	probe := exec.Command("/bin/sleep", "60")
	if err := probe.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Process.Kill(); _ = probe.Wait() }()
	cmd.Process = probe.Process
	failure := errors.New("synthetic process-group cleanup failure")
	s := &appServerSession{ctx: ctx, cancel: cancel, cmd: cmd, events: make(chan agentruntime.Event, 1), pending: make(map[int64]chan rpcResponseEnvelope)}
	s.killOnce.Do(func() { s.killErr = failure })
	if stalled {
		s.wg.Add(1)
		defer s.wg.Done()
	}
	before := len(agentruntime.DefaultLeakRegistry().Snapshot())
	for i := 0; i < 2; i++ {
		err := s.Close()
		if !errors.Is(err, failure) {
			t.Fatalf("cleanup failure lost: %v", err)
		}
		if stalled && !strings.Contains(err.Error(), "process cleanup timed out") {
			t.Fatalf("cleanup timeout lost: %v", err)
		}
	}
	records := agentruntime.DefaultLeakRegistry().Snapshot()
	if len(records) != before+1 {
		t.Fatal("cleanup failure not recorded exactly once")
	}
	got := records[0] // Snapshot returns newest first.
	if got.PID != probe.Process.Pid || got.Command != "codex" || got.Owner != "codex-app-server" {
		t.Fatalf("wrong diagnostic: %+v", got)
	}
	if _, ok := <-s.Events(); ok {
		t.Fatal("events remain open after failed cleanup")
	}
}

func TestAppServerConnectMissingDefaultBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &appServerSession{ctx: ctx, cancel: cancel, workDir: t.TempDir()}
	if err := s.connect(); err == nil || !strings.Contains(err.Error(), "app-server start") {
		t.Fatalf("missing binary error = %v", err)
	}
	if s.cmd != nil || s.leaseRelease != nil {
		t.Fatal("failed connection published process state")
	}
}

func TestAppServerFailedGuardianStartClosesAllPipeEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &appServerSession{ctx: ctx, cancel: cancel, cliBin: os.Args[0], workDir: t.TempDir()}
	var failed *exec.Cmd
	err := s.connectWithStarter(func(_ context.Context, cmd *exec.Cmd) (func(), error) {
		failed = cmd
		return nil, &agentruntime.OwnedProcessStartError{Stage: "registry", Reason: "system", CleanupConfirmed: true}
	})
	if err == nil || failed == nil || s.cmd != nil {
		t.Fatalf("failed connection published process: %v", err)
	}
	for _, pipe := range []*os.File{failed.Stdin.(*os.File), failed.Stdout.(*os.File), failed.Stderr.(*os.File)} {
		if _, err := pipe.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("failed start left pipe open: %v", err)
		}
	}
}
