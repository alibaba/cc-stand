package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"testing"
	"time"

	ar "github.com/alibaba/cc-stand/agent/runtime"
)

func waitUsageIdle(t *testing.T, s *Store) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if s.usageWriter.snapshot().Pending == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("usage did not drain: %+v", s.usageWriter.snapshot())
}
func queuedSnapshot(turn string, n int64, status string) *ar.TokenUsageSnapshot {
	return &ar.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "synthetic-session", TurnID: turn, Status: status, Total: usageCounts(1000+n, 100, 50), Last: usageCounts(n, 10, 0), Baseline: usageCounts(1000, 90, 50)}
}
func TestUsageWriterDoesNotWaitForBusinessLockAndCoalesces(t *testing.T) {
	s := usageStore(t)
	s.mu.Lock()
	done := make(chan struct{})
	go func() {
		for i := int64(1); i <= 200; i++ {
			s.usageWriter.enqueue("round", "sub", "synthetic", "proxy", "work", "", queuedSnapshot("t", i, "running"))
		}
		s.usageWriter.enqueue("round", "sub", "synthetic", "proxy", "work", "", queuedSnapshot("t", 200, "completed"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		s.mu.Unlock()
		t.Fatal("capture blocked on business lock")
	}
	// Prove a scheduled flush defers, without waiting on the database.
	s.usageWriter.mu.Lock()
	job := s.usageWriter.jobs[usageKey{"codex_app_server", "synthetic-session", "t"}]
	s.usageWriter.mu.Unlock()
	if err := s.usageWriter.persist(job); !errors.Is(err, errUsageBusy) {
		s.mu.Unlock()
		t.Fatal(err)
	}
	if got := s.usageWriter.snapshot(); got.Pending != 1 || got.Coalesced != 200 {
		s.mu.Unlock()
		t.Fatalf("not coalesced: %+v", got)
	}
	s.mu.Unlock()
	waitUsageIdle(t, s)
	out, err := s.TokenUsage(context.Background(), 1, "", time.Now())
	if err != nil || out.Totals.Turns != 1 || *out.Totals.Input.Value != 200 || out.Recent[0].Records[0].Status != "completed" {
		t.Fatalf("lost terminal or baseline: %+v %v", out, err)
	}
}
func TestUsageWriterKeepsHighWaterAndMissingFields(t *testing.T) {
	s := usageStore(t)
	s.mu.Lock()
	for _, n := range []int64{100, 200, 150} {
		s.usageWriter.enqueue("r", "s", "synthetic", "proxy", "work", "", queuedSnapshot("t", n, "running"))
	}
	u := queuedSnapshot("t", 150, "failed")
	u.Total.Output = nil
	u.Last.Output = nil
	s.usageWriter.enqueue("r", "s", "synthetic", "proxy", "work", "", u)
	s.mu.Unlock()
	waitUsageIdle(t, s)
	out, err := s.TokenUsage(context.Background(), 1, "", time.Now())
	if err != nil || *out.Totals.Input.Value != 200 || *out.Totals.Output.Value != 10 || out.Totals.Partial != 1 {
		t.Fatalf("regression: %+v %v", out, err)
	}
}
func TestUsageWriterRetryCapacityAndShutdown(t *testing.T) {
	var logs lockedLogBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	s := usageStore(t)
	s.mu.Lock()
	s.faultPersist = func() error { return errors.New("synthetic secret must not be logged") }
	for i := 0; i < usagePendingLimit+4; i++ {
		s.usageWriter.enqueue(fmt.Sprint(i), "s", "synthetic", "proxy", "work", "", queuedSnapshot(fmt.Sprint(i), 1, "completed"))
	}
	if got := s.usageWriter.snapshot(); got.Pending != usagePendingLimit || got.Dropped != 4 {
		s.mu.Unlock()
		t.Fatalf("unbounded: %+v", got)
	}
	// Retain just one job to test a failed write and subsequent retry deterministically.
	s.usageWriter.mu.Lock()
	for k := range s.usageWriter.jobs {
		if k.turn != "0" {
			delete(s.usageWriter.jobs, k)
		}
	}
	s.usageWriter.mu.Unlock()
	s.mu.Unlock()
	deadline := time.Now().Add(time.Second)
	for s.usageWriter.snapshot().Failed == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if s.usageWriter.snapshot().Failed == 0 {
		t.Fatal("fault was not observed")
	}
	s.mu.Lock()
	s.faultPersist = nil
	s.mu.Unlock()
	waitUsageIdle(t, s)
	s.mu.Lock()
	s.usageWriter.enqueue("end", "s", "synthetic", "proxy", "work", "", queuedSnapshot("end", 1, "running"))
	stopped := make(chan struct{})
	go func() { s.usageWriter.close(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		s.mu.Unlock()
		t.Fatal("unbounded shutdown")
	}
	s.mu.Unlock()
	if got := s.usageWriter.snapshot(); got.Pending != 0 || got.Dropped != 5 {
		t.Fatal(got)
	}
	for _, event := range []string{"event=started", "event=deferred", "reason=write_failed", "event=recovered", "event=terminal_committed", "event=stopped", "unflushed=1"} {
		if !strings.Contains(logs.String(), event) {
			t.Fatalf("missing %s: %s", event, logs.String())
		}
	}
	if strings.Contains(logs.String(), "synthetic secret") || strings.Contains(logs.String(), "synthetic-session") {
		t.Fatal("private fields leaked")
	}
}
func TestUsageScopedQueriesDoNotLoadUnrequestedData(t *testing.T) {
	s := usageStore(t)
	now := time.Now()
	putUsage(t, s, "round", "turn", now, usageCounts(100, 10, 5), usageCounts(100, 10, 5), "completed")
	for _, view := range []string{"summary", "recent", "detail", "config", "instances", "subscriptions"} {
		got, err := s.TokenUsage(context.Background(), 1, "", now, UsageFilter{AgentType: "codex", View: view, ItemID: "round"})
		if err != nil {
			t.Fatal(err)
		}
		switch view {
		case "summary":
			if got.Totals.Turns != 1 || len(got.Recent) != 0 || len(got.Subscriptions) != 0 || len(got.AgentTypes) != 0 {
				t.Fatal(got)
			}
		case "recent":
			if got.Totals.Turns != 0 || len(got.Recent) != 1 || got.Recent[0].Count != 1 || len(got.Recent[0].Records) != 0 {
				t.Fatal(got)
			}
		case "detail":
			if got.Totals.Turns != 0 || len(got.Recent[0].Records) != 1 {
				t.Fatal(got)
			}
		case "config":
			if len(got.Recent) != 0 || len(got.Subscriptions) != 0 || got.Totals.Turns != 0 {
				t.Fatal(got)
			}
		case "instances":
			if len(got.AgentTypes) != 1 || len(got.Recent) != 0 {
				t.Fatal(got)
			}
		case "subscriptions":
			if len(got.Subscriptions) != 1 || len(got.Recent) != 0 {
				t.Fatal(got)
			}
		}
	}
	// Config metadata must not wait on a business write lock.
	s.mu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := s.TokenUsage(context.Background(), 1, "", now, UsageFilter{View: "config"})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		s.mu.Unlock()
		t.Fatal("metadata touched Store lock")
	}
	s.mu.Unlock()
}

func TestUsageBusinessWritesUnderCollectorLoad(t *testing.T) {
	s := usageStore(t)
	measure := func() []time.Duration {
		var times []time.Duration
		for i := 0; i < 200; i++ {
			start := time.Now()
			if err := s.SetSession("business", fmt.Sprint(i)); err != nil {
				t.Fatal(err)
			}
			times = append(times, time.Since(start))
		}
		sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
		return times
	}
	base := measure()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20000; i++ {
			n := int64(i + 100)
			s.usageWriter.enqueue("load", "sub", "synthetic", "proxy", "load", "", queuedSnapshot("load", n, "running"))
		}
	}()
	loaded := measure()
	<-done
	t.Logf("business SetSession baseline p50=%s p95=%s; with 20000 collector updates p50=%s p95=%s", base[100], base[190], loaded[100], loaded[190])
	if loaded[190] > base[190]*10+50*time.Millisecond {
		t.Fatalf("business latency regression: %s", loaded[190])
	}
	waitUsageIdle(t, s)
}

func TestUsageWriterReportsInvalidAndExpiredUpdates(t *testing.T) {
	s := usageStore(t)
	s.mu.Lock()
	s.usageWriter.enqueue("r", "s", "synthetic", "proxy", "work", "", nil)
	s.usageWriter.enqueue("r", "s", "synthetic", "proxy", "work", "", queuedSnapshot("expired", 1, "running"))
	s.usageWriter.mu.Lock()
	key := usageKey{"codex_app_server", "synthetic-session", "expired"}
	job := *s.usageWriter.jobs[key]
	job.at = time.Now().Add(-usagePendingTTL - time.Second)
	s.usageWriter.jobs[key] = &job
	s.usageWriter.mu.Unlock()
	s.mu.Unlock()
	waitUsageIdle(t, s)
	got := s.usageWriter.snapshot()
	if got.Dropped != 2 || got.DropInvalid != 1 || got.DropExpired != 1 {
		t.Fatalf("missing drop reasons: %+v", got)
	}
	out, err := s.TokenUsage(context.Background(), 1, "", time.Now(), UsageFilter{View: "summary"})
	if err != nil || out.Totals.Turns != 0 {
		t.Fatalf("expired update was written: %+v %v", out, err)
	}
}

func TestUsageWriterBoundsFinishMetadata(t *testing.T) {
	s := usageStore(t)
	u := queuedSnapshot(strings.Repeat("x", 257), 1, "running")
	s.usageWriter.finish(u)
	s.usageWriter.finishExecution(strings.Repeat("x", 257), "exec")
	if got := s.usageWriter.snapshot(); got.Pending != 0 || got.DropInvalid != 2 {
		t.Fatal(got)
	}
	if got := usageErrorClass(context.Canceled); got != "cancelled" {
		t.Fatal(got)
	}
}
