package bridge

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

func awaitProgress(t *testing.T, done <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s did not progress", label)
	}
}
func eventuallyProgress(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal("condition did not become true")
		}
		time.Sleep(time.Millisecond)
	}
}

// All polling in these tests goes through an in-memory public transport.
func useProgressTestPlatform(e *Engine) {
	e.pollMu.Lock()
	defer e.pollMu.Unlock()
	e.cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	e.cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	e.platforms["progress-test"] = &syntheticPlatform{owner: "test-owner"}
	for i := range e.cfg.Subscriptions {
		e.cfg.Subscriptions[i].Platform = "progress-test"
		e.cfg.Subscriptions[i].Source = dingconfig.SourceConfig{Type: "group", Target: "test-conversation", Profile: "test-account"}
	}
}

func TestHistoryBlockedReadPoolDoesNotBlockWritesOrPoll(t *testing.T) {
	e, _ := newRoundTestEngine(t, &stubAgent{})
	useProgressTestPlatform(e)
	db := e.store.db.readDB
	conn1, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn1.Close()
	conn2, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	historyDone := make(chan struct{})
	var readErr error
	before := db.Stats().WaitCount
	go func() {
		defer close(historyDone)
		_, readErr = e.store.listInboxMergedContext(ctx, "sub_test", InboxReadPurposeUIList)
	}()
	eventuallyProgress(t, func() bool { return db.Stats().WaitCount > before })
	progress := make(chan struct{})
	go func() {
		defer close(progress)
		if err := e.store.SetSessionWithHash("other", "new", "hash"); err != nil {
			t.Error(err)
		}
		if _, err := e.PollOnce(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	awaitProgress(t, progress, "writer and poll while history waits")
	cancel()
	awaitProgress(t, historyDone, "history cancellation")
	if !errors.Is(readErr, context.Canceled) {
		t.Fatalf("history error=%v", readErr)
	}
	if db.Stats().InUse != 2 {
		t.Fatal("canceled history retained a connection")
	}
}

func TestHealthAndHistoryCancellationWhileStoreLocked(t *testing.T) {
	e, _ := newRoundTestEngine(t, &stubAgent{})
	server := &Server{engine: e}
	e.store.mu.Lock()
	server.daemonMu.Lock()
	defer e.store.mu.Unlock()
	defer server.daemonMu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := httptest.NewRecorder()
		server.handleHealth(w, httptest.NewRequest("GET", "/healthz", nil))
		if w.Code != 200 {
			t.Errorf("health=%d", w.Code)
		}
	}()
	awaitProgress(t, done, "lock-free health")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := e.store.listInboxMergedContext(ctx, "", InboxReadPurposeUIList)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("history lock admission=%v", err)
	}
}

func TestPollSchedulerCoalescesTrailingRequestsAndDropsCanceled(t *testing.T) {
	var scheduler pollScheduler
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	run := func(ctx context.Context) (int, error) {
		n := calls.Add(1)
		if n == 1 {
			close(entered)
			<-release
		}
		return int(n), nil
	}
	first := make(chan struct{})
	go func() { defer close(first); _, _ = scheduler.run(context.Background(), run) }()
	awaitProgress(t, entered, "first cycle")
	const followers = 24
	var wg sync.WaitGroup
	for i := 0; i < followers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := scheduler.run(context.Background(), run)
			if err != nil || n != 2 {
				t.Errorf("trailing result=%d,%v", n, err)
			}
		}()
	}
	eventuallyProgress(t, func() bool {
		scheduler.mu.Lock()
		defer scheduler.mu.Unlock()
		return scheduler.pending != nil && scheduler.pending.waiters == followers
	})
	ctx, cancel := context.WithCancel(context.Background())
	canceled := make(chan struct{})
	go func() {
		defer close(canceled)
		_, err := scheduler.run(ctx, run)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled=%v", err)
		}
	}()
	eventuallyProgress(t, func() bool {
		scheduler.mu.Lock()
		defer scheduler.mu.Unlock()
		return scheduler.pending.waiters == followers+1
	})
	cancel()
	awaitProgress(t, canceled, "queued cancellation")
	close(release)
	awaitProgress(t, first, "first cycle completion")
	all := make(chan struct{})
	go func() { wg.Wait(); close(all) }()
	awaitProgress(t, all, "coalesced followers")
	if calls.Load() != 2 {
		t.Fatalf("cycles=%d, want 2", calls.Load())
	}
}

func TestPollAdmissionCancelsWithoutOrphanCycle(t *testing.T) {
	e, _ := newRoundTestEngine(t, &stubAgent{})
	e.pollCycleMu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := e.PollOnce(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("poll=%v", err)
		}
	}()
	awaitProgress(t, done, "poll admission cancellation")
	e.pollCycleMu.Unlock()
	if !e.PollProgress().StartedAt.IsZero() {
		t.Fatal("canceled poll started")
	}
	e.pollScheduler.mu.Lock()
	defer e.pollScheduler.mu.Unlock()
	if e.pollScheduler.active != nil || e.pollScheduler.pending != nil {
		t.Fatal("orphan scheduled cycle")
	}
}

func TestRuntimeCommitDoesNotHoldEngineLockAndResetFencesLateWrite(t *testing.T) {
	e, sub := newRoundTestEngine(t, &stubAgent{})
	rt, _, err := e.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	key := e.runtimeKey(sub, "proxy")
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	e.store.SetFaultPersist(func() error { once.Do(func() { close(entered); <-release }); return nil })
	committed := make(chan struct{})
	go func() {
		defer close(committed)
		if _, err := e.storeRuntimeSessionIfCurrent(key, rt, "old-session"); err != nil {
			t.Error(err)
		}
	}()
	awaitProgress(t, entered, "blocked session transaction")
	lookup := make(chan struct{})
	go func() { defer close(lookup); _ = e.runtimeIsCurrent(key, rt) }()
	awaitProgress(t, lookup, "unrelated engine lookup")
	reset := make(chan struct{})
	go func() {
		defer close(reset)
		if err := e.dropRuntimeSession(key); err != nil {
			t.Error(err)
		}
	}()
	close(release)
	awaitProgress(t, committed, "old commit completion")
	awaitProgress(t, reset, "reset completion")
	e.store.SetFaultPersist(nil)
	if ok, err := e.storeRuntimeSessionIfCurrent(key, rt, "late-session"); err != nil || ok {
		t.Fatalf("late commit=%v,%v", ok, err)
	}
	if got := e.store.Session(key); got != "" {
		t.Fatalf("reset left session %q", got)
	}
}

func TestRuntimeCommitCancellationWhileStoreBusy(t *testing.T) {
	e, sub := newRoundTestEngine(t, &stubAgent{})
	rt, _, err := e.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	key := e.runtimeKey(sub, "proxy")
	e.store.mu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	ok, err := e.storeRuntimeSessionContext(ctx, key, rt, "canceled")
	e.store.mu.Unlock()
	if ok || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("commit=%v,%v", ok, err)
	}
	if got := e.store.Session(key); got != "" {
		t.Fatal("canceled result committed")
	}
}

func TestReaperBlockedCloseDoesNotBlockPollAndJoins(t *testing.T) {
	agent := &stubAgent{}
	e, sub := newRoundTestEngine(t, agent)
	useProgressTestPlatform(e)
	e.pollMu.Lock()
	e.cfg.Runtime.SessionIdleRetention = time.Millisecond
	e.pollMu.Unlock()
	rt, _, err := e.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	rt.session = &stubSession{agent: agent, events: make(chan agentruntime.Event, 1), closeStarted: entered, closeRelease: release}
	rt.lastActiveUnix.Store(time.Now().Add(-time.Hour).UnixMilli())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan struct{})
	go func() { defer close(stopped); e.runSessionReaper(ctx) }()
	awaitProgress(t, entered, "reaper Close")
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		_, err := e.PollOnce(context.Background())
		if err != nil {
			t.Error(err)
		}
	}()
	awaitProgress(t, polled, "poll during hung Close")
	cancel()
	close(release)
	awaitProgress(t, stopped, "reaper exit acknowledgment")
}

func TestDiagnosticProfilesRequireOwnerAndCancelSampling(t *testing.T) {
	s := &Server{ownerControlToken: "test-owner"}
	req := httptest.NewRequest(http.MethodPost, "/api/diagnostics/profile?name=block", nil)
	w := httptest.NewRecorder()
	s.handleDiagnosticProfile(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("anonymous=%d", w.Code)
	}
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set(OwnerControlTokenHeader, "test-owner")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req = req.WithContext(ctx)
	s.handleDiagnosticProfile(httptest.NewRecorder(), req)
	if !diagnosticProfileMu.TryLock() {
		t.Fatal("canceled sampler leaked ownership")
	}
	diagnosticProfileMu.Unlock()
	req = httptest.NewRequest(http.MethodPost, "/api/diagnostics/profile?name=goroutine", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set(OwnerControlTokenHeader, "test-owner")
	w = httptest.NewRecorder()
	s.handleDiagnosticProfile(w, req)
	if w.Code != 200 || w.Body.Len() == 0 {
		t.Fatal("missing goroutine profile")
	}
}

func TestPollSchedulerCancelsFinalWaiterAndJoinsOwner(t *testing.T) {
	var scheduler pollScheduler
	entered, exited := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ownerDone := make(chan struct{})
	go func() {
		defer close(ownerDone)
		_, err := scheduler.run(ctx, func(ctx context.Context) (int, error) {
			close(entered)
			defer close(exited)
			<-ctx.Done()
			return 0, ctx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("owner error=%v", err)
		}
	}()
	awaitProgress(t, entered, "cycle entered")
	pendingCtx, cancelPending := context.WithCancel(context.Background())
	pendingDone := make(chan struct{})
	var extra atomic.Int32
	go func() {
		defer close(pendingDone)
		_, _ = scheduler.run(pendingCtx, func(context.Context) (int, error) { extra.Add(1); return 0, nil })
	}()
	eventuallyProgress(t, func() bool { scheduler.mu.Lock(); defer scheduler.mu.Unlock(); return scheduler.pending != nil })
	cancelPending()
	awaitProgress(t, pendingDone, "last pending waiter canceled")
	cancel()
	awaitProgress(t, ownerDone, "owner cancellation acknowledged")
	select {
	case <-exited:
	default:
		t.Fatal("owner returned before cycle exited")
	}
	if extra.Load() != 0 {
		t.Fatal("orphan trailing cycle ran")
	}
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	if scheduler.active != nil || scheduler.pending != nil {
		t.Fatal("scheduler not empty after cancellation")
	}
}

func TestRuntimeAdmissionCancelsDuringGlobalReset(t *testing.T) {
	e, sub := newRoundTestEngine(t, &stubAgent{})
	e.runtimeLifecycleMu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, err := e.runtimeForContext(ctx, sub, "proxy")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("runtime admission=%v", err)
		}
	}()
	awaitProgress(t, done, "global lifecycle admission")
	e.runtimeLifecycleMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.runtimes) != 0 {
		t.Fatal("canceled request created a runtime")
	}
}

func TestRuntimeCommitCancellationWaitingForWriteConnection(t *testing.T) {
	e, sub := newRoundTestEngine(t, &stubAgent{})
	rt, _, err := e.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	key := e.runtimeKey(sub, "proxy")
	conn, err := e.store.db.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	ok, err := e.storeRuntimeSessionContext(ctx, key, rt, "canceled-db-write")
	if ok || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("commit result=%v,%v", ok, err)
	}
	if got := e.store.Session(key); got != "" {
		t.Fatalf("canceled transaction left %q in memory", got)
	}
}

func TestReaperSkipsTurnThatBecameBusyAfterScan(t *testing.T) {
	e, sub := newRoundTestEngine(t, &stubAgent{})
	rt, _, err := e.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.reapIdleRuntime(e.runtimeKey(sub, "proxy"), rt, time.Now(), time.Millisecond)
	}()
	awaitProgress(t, done, "busy turn skipped")
	rt.mu.Unlock()
}

func TestHealthDaemonSnapshotClearedForProcessExit(t *testing.T) {
	e, _ := newRoundTestEngine(t, &stubAgent{})
	s := &Server{engine: e, config: e.Config(), daemonRunning: true}
	s.daemonHealth.Store(true)
	s.stopDaemonForProcessExit()
	if s.daemonHealth.Load() {
		t.Fatal("process exit left stale daemon health")
	}
}
