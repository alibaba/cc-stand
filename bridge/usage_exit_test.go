package bridge

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestUsageExitDrainOnlyTouchesLedger(t *testing.T) {
	s := usageStore(t)
	if err := s.SetSession("business", "kept"); err != nil {
		t.Fatal(err)
	}
	before := usageOtherTables(t, s)
	s.mu.Lock()
	s.usageWriter.enqueue("round", "sub", "synthetic", "proxy", "work", "", queuedSnapshot("exit", 123, "failed"))
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.StopUsageCollection(ctx); err != nil {
		t.Fatal(err)
	}
	if after := usageOtherTables(t, s); !reflect.DeepEqual(before, after) {
		t.Fatal("usage drain changed business tables")
	}
	got, err := s.TokenUsage(ctx, 1, "", time.Now())
	if err != nil || got.Totals.Turns != 1 || *got.Totals.Input.Value != 123 || got.Recent[0].Records[0].Status != "failed" {
		t.Fatalf("lost final failed usage: %+v %v", got, err)
	}
	// The usage-only stop must not close the shared database or release its lock.
	if err := s.SetSession("business", "still-writable"); err != nil {
		t.Fatal(err)
	}
	if other, err := NewStore(s.dataDir); err == nil {
		other.Close()
		t.Fatal("usage stop released the data-dir lock")
	}
	if err := s.StopUsageCollection(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestUsageExitDrainDeadlineDoesNotWaitForStuckIO(t *testing.T) {
	s := usageStore(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.mu.Lock()
	s.faultPersist = func() error {
		once.Do(func() { close(entered) })
		<-release
		return errors.New("synthetic I/O failure")
	}
	s.usageWriter.enqueue("round", "sub", "synthetic", "proxy", "work", "", queuedSnapshot("stuck", 123, "failed"))
	s.mu.Unlock()
	defer func() { close(release); <-s.usageWriter.done }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("writer never entered I/O")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := s.StopUsageCollection(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 300*time.Millisecond {
		t.Fatal("usage shutdown exceeded caller budget")
	}
}

func TestUsageExitDrainSurvivesNonzeroProcessExit(t *testing.T) {
	if dir := os.Getenv("CC_STAND_TEST_USAGE_EXIT_DIR"); dir != "" {
		s, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.WriteFile(dir+"/defer-ran", []byte("unexpected"), 0600); s.Close() }()
		// Hold the business lock until immediately before draining, so the normal
		// periodic writer cannot make this test pass before the exit hook runs.
		s.mu.Lock()
		s.usageWriter.enqueue("round", "sub", "synthetic", "proxy", "work", "", queuedSnapshot("child", 321, "failed"))
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.StopUsageCollection(ctx); err != nil {
			t.Fatal(err)
		}
		os.Exit(1)
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestUsageExitDrainSurvivesNonzeroProcessExit$")
	cmd.Env = append(os.Environ(), "CC_STAND_TEST_USAGE_EXIT_DIR="+dir)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("exit changed: %v\n%s", err, output)
	}
	if _, err := os.Stat(dir + "/defer-ran"); !os.IsNotExist(err) {
		t.Fatal("os.Exit unexpectedly ran defer")
	}
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.TokenUsage(context.Background(), 1, "", time.Now())
	if err != nil || got.Totals.Turns != 1 || *got.Totals.Input.Value != 321 || got.Recent[0].Records[0].Status != "failed" {
		t.Fatalf("nonzero exit lost usage: %+v %v", got, err)
	}
}
