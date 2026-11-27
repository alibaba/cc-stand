package loopat

import (
	"context"
	"sync"
	"testing"
	"time"

	"cc-stand/agent/runtime"
)

func newTestLoopSession() (*loopSession, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &loopSession{
		baseURL: "http://127.0.0.1:0",
		loopID:  "loop-test",
		events:  make(chan agentruntime.Event, 8),
		ctx:     ctx,
		cancel:  cancel,
	}
	s.alive.Store(true)
	return s, cancel
}

// TestCloseAbandonsWedgedWorkerAndRecordsLeak proves Close is bounded: a
// stream worker that never returns must not wedge teardown, and the
// abandoned session must be visible in the leak registry.
func TestCloseAbandonsWedgedWorkerAndRecordsLeak(t *testing.T) {
	orig := loopatCloseWaitTimeout
	loopatCloseWaitTimeout = 200 * time.Millisecond
	defer func() { loopatCloseWaitTimeout = orig }()

	before := len(agentruntime.DefaultLeakRegistry().Snapshot())

	s, cancel := newTestLoopSession()
	defer cancel()
	// Wedged worker: ignores ctx, never finishes.
	var neverDone sync.WaitGroup
	neverDone.Add(1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		neverDone.Wait()
	}()

	start := time.Now()
	if err := s.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Close took %s, want ~200ms bounded abandon", elapsed)
	}
	if s.Alive() {
		t.Fatal("session still reports alive after Close")
	}

	leaks := agentruntime.DefaultLeakRegistry().Snapshot()
	if len(leaks) != before+1 {
		t.Fatalf("leak count = %d, want %d", len(leaks), before+1)
	}
	leak := leaks[0] // newest first
	if leak.Owner != "loopat" || leak.PID != 0 {
		t.Fatalf("leak = %+v, want owner=loopat pid=0", leak)
	}
	if leak.Command != "loopat loop=loop-test" || leak.Reason == "" {
		t.Fatalf("leak missing metadata: %+v", leak)
	}
}

// TestCloseJoinsCleanWorkersWithoutLeak verifies the happy path stays fast
// and records nothing.
func TestCloseJoinsCleanWorkersWithoutLeak(t *testing.T) {
	orig := loopatCloseWaitTimeout
	loopatCloseWaitTimeout = 2 * time.Second
	defer func() { loopatCloseWaitTimeout = orig }()

	before := len(agentruntime.DefaultLeakRegistry().Snapshot())

	s, cancel := newTestLoopSession()
	defer cancel()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		<-s.ctx.Done()
	}()

	start := time.Now()
	if err := s.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Close took %s, clean join should be immediate", elapsed)
	}
	if got := len(agentruntime.DefaultLeakRegistry().Snapshot()); got != before {
		t.Fatalf("leak count = %d, want %d", got, before)
	}
}
