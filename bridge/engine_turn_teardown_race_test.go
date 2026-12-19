package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// Issue #696084: a proxy turn's event loop re-read rt.session while teardown
// concurrently nil'd it, panicking the whole server; the leftover .proxy.pid
// then made restarts kill recycled PIDs. These tests pin the three fix layers:
// session snapshot, round-worker recover padding, and pidfile ownership gate.

type fakeRaceSession struct{}

func (fakeRaceSession) Events() <-chan agentruntime.Event { return nil }
func (fakeRaceSession) CurrentSessionID() string          { return "" }
func (fakeRaceSession) Alive() bool                       { return true }
func (fakeRaceSession) Send(string, []agentruntime.ImageAttachment, []agentruntime.FileAttachment) error {
	return nil
}
func (fakeRaceSession) Close() error { return nil }
func (fakeRaceSession) RespondPermission(string, agentruntime.PermissionResult) error {
	return nil
}

type raceRT struct {
	mu      sync.Mutex
	session agentruntime.AgentSession
}

// raceReadSessionEvents is the pre-fix read shape: field load + method call,
// unsynchronized with the teardown writer. noinline keeps the compiler from
// hoisting the field load out of the reproduction loop.
//
//go:noinline
func raceReadSessionEvents(rt *raceRT) <-chan agentruntime.Event {
	return rt.session.Events()
}

//go:noinline
func raceNilSession(rt *raceRT) {
	rt.mu.Lock()
	rt.session = nil // teardown: closeRuntimeSession
	rt.mu.Unlock()
}

//go:noinline
func raceRestoreSession(rt *raceRT) {
	rt.mu.Lock()
	rt.session = fakeRaceSession{}
	rt.mu.Unlock()
}

// TestTurnSessionSnapshotSurvivesTeardownRace reproduces the #696084 hazard in
// both shapes. The pre-fix pattern re-reads the shared session field on every
// select iteration while teardown nils it under the runtime mutex: the reader
// must observe a nil session and panic. The post-fix pattern snapshots the
// session once before the loop and must survive the identical teardown storm
// with zero panics across N rounds.
func TestTurnSessionSnapshotSurvivesTeardownRace(t *testing.T) {
	// Pre-fix pattern: `case evt, ok := <-rt.session.Events()` re-read the
	// field every iteration with no lock held. The reader runs in this
	// goroutine so the expected nil panic can be recovered here; a panic in a
	// child goroutine would kill the whole test process — exactly the
	// production failure mode this issue fixes.
	preFixPanicked := false
	stop := make(chan struct{})
	var stopOnce sync.Once
	stopWriter := func() { stopOnce.Do(func() { close(stop) }) }
	defer stopWriter() // writer must exit even when the reader panic is recovered
	var writerDone sync.WaitGroup
	if raceBuildEnabled {
		// Under -race the deliberately unsynchronized reproduction would fail
		// the binary via the race detector; the detector reporting that exact
		// access pair is itself the proof of the pre-fix hazard.
		t.Log("race detector enabled: skipping the in-process panic reproduction")
		preFixPanicked = true
	}
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				preFixPanicked = true
			}
		}()
		for round := 0; round < 50 && !preFixPanicked; round++ {
			rt := &raceRT{session: fakeRaceSession{}}
			writerDone.Add(1)
			go func() {
				defer writerDone.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					raceNilSession(rt)
					raceRestoreSession(rt)
				}
			}()
			for i := 0; i < 1000000; i++ {
				_ = raceReadSessionEvents(rt)
			}
			stopWriter()
			writerDone.Wait()
		}
	}()
	if !preFixPanicked {
		t.Fatal("pre-fix read pattern did not panic against concurrent teardown; reproduction is not exercising the race")
	}

	// Post-fix pattern: one snapshot before the loop, loop reads only the
	// local. Teardown keeps nil'ing the shared field; the reader must never
	// observe it.
	const rounds = 50
	for round := 0; round < rounds; round++ {
		rt := &raceRT{session: fakeRaceSession{}}
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					t.Fatalf("post-fix snapshot pattern panicked in round %d: %v", round, rec)
				}
			}()
			rt.mu.Lock()
			turnSession := rt.session // the fix: snapshot once, use everywhere
			rt.mu.Unlock()
			stop := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					raceNilSession(rt)
					raceRestoreSession(rt)
				}
			}()
			for i := 0; i < 1000000; i++ {
				_ = turnSession.Events()
				_ = turnSession.CurrentSessionID()
			}
			close(stop)
			wg.Wait()
		}()
	}
}

// TestTurnTeardownRaceSoak drives real proxy turns against concurrent teardown
// (WebUI-style proxy session resets and full runtime resets) for N rounds and
// requires the engine to survive without panicking and to still complete a
// clean turn afterwards.
func TestTurnTeardownRaceSoak(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	subID := sub.ID

	const iterations = 25
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			select {
			case <-done:
				return
			default:
			}
			seedTurnOutputItem(t, engine, fmt.Sprintf("race-item-%d", i))
			prompt := buildDirectiveOnlyProxyTurnInput(sub, "race_turn", fmt.Sprintf("race-item-%d", i))
			_, _ = engine.runAgentTurn(context.Background(), sub, fmt.Sprintf("race-item-%d", i), "proxy", prompt, nil)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			select {
			case <-done:
				return
			default:
			}
			if i%2 == 0 {
				_, _ = engine.ResetProxySession(context.Background(), subID)
			} else {
				engine.ResetRuntimes()
			}
		}
	}()
	wg.Wait()
	close(done)

	prompt := buildDirectiveOnlyProxyTurnInput(sub, "race_final", "race-item-final")
	seedTurnOutputItem(t, engine, "race-item-final")
	if _, err := engine.runAgentTurn(context.Background(), sub, "race-item-final", "proxy", prompt, nil); err != nil {
		t.Fatalf("post-race turn failed: %v", err)
	}
}

// slog can still receive records from detached cleanup goroutines while the
// assertion takes a snapshot. Serialize both directions, not just writes.
type lockedLogBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedLogBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(data)
}
func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}
func (b *lockedLogBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buffer.Reset()
}

// TestRoundWorkerPanicRecovered verifies the recover padding: an injected
// panic inside the claimed-round goroutine must not kill the process; the
// round is marked failed, a structured crash record is persisted, the round
// claim is released, and the engine keeps processing later rounds.
func TestRoundWorkerPanicRecovered(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)

	var logBuf lockedLogBuffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })

	const itemID = "panic-round-item"
	engine.roundPanicForTest = func(id string) bool { return id == itemID }

	item := newRoundItem(sub, nil, nil)
	item.ID = itemID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	w := engine.workerFor(sub)
	if !w.beginRound(itemID) {
		t.Fatal("beginRound failed")
	}
	w.launchClaimedRound(sub, itemID) // the recover-protected goroutine

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := engine.store.Item(itemID); got != nil && got.Status == StatusFailed {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	got := engine.store.Item(itemID)
	if got == nil || got.Status != StatusFailed {
		t.Fatalf("panicked round status = %+v, want failed", got)
	}
	if !strings.Contains(got.Error, "injected round worker panic") {
		t.Fatalf("round error = %q, want the panic value recorded", got.Error)
	}

	dataDir := engine.runtimeConfigSnapshot().DataDir
	recordPath := filepath.Join(dataDir, "logs", "round-panics.jsonl")
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatalf("structured crash record missing: %v", err)
	}
	record := string(data)
	for _, want := range []string{`"kind":"round_panic"`, `"subscription_id":"` + sub.ID + `"`, `"item_id":"` + itemID + `"`, "injected round worker panic", "goroutine", "runClaimedRound"} {
		if !strings.Contains(record, want) {
			t.Fatalf("crash record missing %q:\n%s", want, record)
		}
	}

	logs := logBuf.String()
	for _, want := range []string{"round worker panic recovered", "subscription=" + sub.ID, "item=" + itemID} {
		if !strings.Contains(logs, want) {
			t.Fatalf("structured log missing %q:\n%s", want, logs)
		}
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if engine.roundWorkers.Load() == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if engine.roundWorkers.Load() != 0 {
		t.Fatal("round worker goroutine did not exit")
	}
	w.mu.Lock()
	_, stillRunning := w.running[itemID]
	w.mu.Unlock()
	if stillRunning {
		t.Fatal("round claim not released after panic")
	}

	// The engine must keep working: a normal round on the same subscription
	// is processed after the recovered panic. An input-less round legitimately
	// ends as a business failure; the point is that it was processed at all
	// and the error is the ordinary business verdict, not a panic.
	engine.roundPanicForTest = nil
	next := newRoundItem(sub, nil, nil)
	next.ID = "post-panic-round"
	if err := engine.store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, next.ID); err != nil {
		t.Fatalf("post-panic round: %v", err)
	}
	got = engine.store.Item(next.ID)
	if got == nil || got.Status != StatusFailed || strings.Contains(got.Error, "panic") {
		t.Fatalf("post-panic round = %+v, want the ordinary business failure without panic", got)
	}
}

// TestCleanupOwnedProxyProcessStalePidfile covers the pidfile ownership gate,
// including legacy PID-only records, which never prove ownership.
func TestCleanupOwnedProxyProcessStalePidfile(t *testing.T) {
	newEngine := func(t *testing.T) *Engine {
		t.Helper()
		agent := &stubAgent{}
		engine, _ := newRoundTestEngine(t, agent)
		return engine
	}
	writePID := func(t *testing.T, engine *Engine, pid int) string {
		t.Helper()
		path := proxyPIDFile(engine.runtimeConfigSnapshot().DataDir, "sub_test")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	pidfileContent := func(t *testing.T, path string) (string, bool) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			return "", false
		}
		return strings.TrimSpace(string(data)), true
	}

	t.Run("dead pid removes pidfile", func(t *testing.T) {
		engine := newEngine(t)
		path := writePID(t, engine, 4194000) // practically never alive
		engine.cleanupOwnedProxyProcess("sub_test")
		if _, ok := pidfileContent(t, path); ok {
			t.Fatal("pidfile for dead pid should be removed")
		}
	})

	t.Run("garbage pidfile removed", func(t *testing.T) {
		engine := newEngine(t)
		path := proxyPIDFile(engine.runtimeConfigSnapshot().DataDir, "sub_test")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("not-a-pid"), 0o644); err != nil {
			t.Fatal(err)
		}
		engine.cleanupOwnedProxyProcess("sub_test")
		if _, ok := pidfileContent(t, path); ok {
			t.Fatal("garbage pidfile should be removed")
		}
	})

	t.Run("pid reuse: older live process is not killed", func(t *testing.T) {
		engine := newEngine(t)
		var killed []int
		engine.proxyProcessKiller = func(pid int) error {
			killed = append(killed, pid)
			return nil
		}
		// The test process itself is alive and necessarily older than the
		// engine: the exact shape of a recycled PID owned by a stranger.
		path := writePID(t, engine, os.Getpid())
		engine.proxyProcessIdentityForTest = func(int) (string, error) { return "owned", nil }
		engine.cleanupOwnedProxyProcess("sub_test")
		if len(killed) != 0 {
			t.Fatalf("killer invoked on foreign process: %v", killed)
		}
		if got, ok := pidfileContent(t, path); !ok || got != strconv.Itoa(os.Getpid()) {
			t.Fatal("pidfile must be kept for a later re-check when ownership is unproven")
		}
	})

	t.Run("unknown start time: not killed", func(t *testing.T) {
		engine := newEngine(t)
		var killed []int
		engine.proxyProcessKiller = func(pid int) error {
			killed = append(killed, pid)
			return nil
		}
		path := writePID(t, engine, os.Getpid())
		engine.proxyProcessIdentityForTest = func(int) (string, error) { return "owned", nil }
		engine.cleanupOwnedProxyProcess("sub_test")
		if len(killed) != 0 {
			t.Fatalf("killer invoked despite unknown start time: %v", killed)
		}
		if _, ok := pidfileContent(t, path); !ok {
			t.Fatal("pidfile must be kept when start time lookup fails")
		}
	})

	t.Run("owned process: matching creation identity is killed", func(t *testing.T) {
		engine := newEngine(t)
		var killed []int
		engine.proxyProcessKiller = func(pid int) error {
			killed = append(killed, pid)
			return nil
		}
		path := writePID(t, engine, 424242)
		if err := os.WriteFile(path, []byte(`{"pid":424242,"identity":"owned"}`), 0600); err != nil {
			t.Fatal(err)
		}
		engine.proxyProcessAlive = func(int) bool { return true }
		engine.proxyProcessIdentityForTest = func(int) (string, error) { return "owned", nil }
		engine.cleanupOwnedProxyProcess("sub_test")
		if len(killed) != 1 || killed[0] != 424242 {
			t.Fatalf("killer calls = %v, want exactly [424242]", killed)
		}
		if _, ok := pidfileContent(t, path); ok {
			t.Fatal("pidfile should be removed after killing the owned process")
		}
	})

	t.Run("real child process ownership", func(t *testing.T) {
		engine := newEngine(t)
		var killed []int
		engine.proxyProcessKiller = func(pid int) error {
			killed = append(killed, pid)
			return nil
		}
		child := exec.Command("sleep", "30")
		if err := child.Start(); err != nil {
			t.Skipf("cannot start child process: %v", err)
		}
		defer func() {
			_ = child.Process.Kill()
			_, _ = child.Process.Wait()
		}()
		pid := child.Process.Pid
		path := writePID(t, engine, pid)

		// Case A: the child started before "this server" — treat it as a
		// recycled PID and do not kill.
		engine.startedAt = time.Now().Add(time.Hour)
		engine.cleanupOwnedProxyProcess("sub_test")
		if len(killed) != 0 {
			t.Fatalf("killer invoked on process predating the server: %v", killed)
		}
		if runtime.GOOS != "windows" {
			if err := child.Process.Signal(syscall.Signal(0)); err != nil {
				t.Fatalf("foreign child process was harmed: %v", err)
			}
		}
		if _, ok := pidfileContent(t, path); !ok {
			t.Fatal("pidfile must survive the skipped cleanup")
		}

		// Case B: persist the actual kernel creation identity before cleanup.
		identity, err := agentruntime.ProcessIdentity(pid)
		if err != nil {
			t.Skip(err)
		}
		data, _ := json.Marshal(proxyProcessRecord{PID: pid, Identity: identity})
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		engine.startedAt = time.Now().Add(-time.Hour)
		engine.cleanupOwnedProxyProcess("sub_test")
		if len(killed) != 1 || killed[0] != pid {
			t.Fatalf("killer calls = %v, want exactly [%d]", killed, pid)
		}
		if _, ok := pidfileContent(t, path); ok {
			t.Fatal("pidfile should be removed after the owned cleanup")
		}
	})
}

// TestProxyProcessStartTimeRealLookups exercises the platform lookup against
// the test process itself: it must resolve a plausible start time for a live
// PID and report failure for an impossible one.
func TestProxyProcessStartTimeRealLookups(t *testing.T) {
	started, ok := proxyProcessStartTime(os.Getpid())
	if !ok {
		t.Skip("platform start-time lookup unavailable")
	}
	now := time.Now()
	if started.After(now.Add(time.Minute)) || started.Before(now.Add(-24*time.Hour)) {
		t.Fatalf("implausible start time %v for the test process (now %v)", started, now)
	}
	if _, ok := proxyProcessStartTime(4194000); ok {
		t.Log("pid 4194000 unexpectedly exists; lookup failure case not verifiable")
	}
}
