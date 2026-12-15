package bridge

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// Regressions for the closed-Store crash found on 2026-08-18 (during an L3-draft
// run; see docs/agent-interaction-verification.md).
//
// Two defects, and each needs its own test because either one alone kills the
// process:
//
//  1. Store.Close nils the backend, and persist paths dereferenced it — SIGSEGV
//     instead of an error. Reachable in normal operation: daemon shutdown races an
//     in-flight round which then persists its result.
//  2. Engine.recoverRoundPanic persisted the failure while recovering, hit the same
//     nil, and turned the recover into a repanic — so the mechanism that exists to
//     stop one bad round from taking down the server took down the server.
//
// A panic in a test kills the whole package binary, so "it returns an error" is
// asserted directly rather than through a helper that could mask it.

func TestStorePersistAfterCloseReturnsErrStoreClosed(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Created BEFORE the close, so the mutation below actually reaches the persist
	// path. The first version of this test mutated a nonexistent item and passed on
	// "file does not exist" — a green assertion that never touched the code under
	// test, which is the failure mode this file exists to catch elsewhere.
	existing := &InboxItem{
		ID: "item-persisted-before-close", SubscriptionID: "sub-closed-store",
		Status: StatusQueued, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := store.UpsertItem(existing); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// One case per persist funnel, because they reach the backend differently:
	// targeted persists go through beginTx, batch saves through persistFullState.
	t.Run("targeted persist through beginTx", func(t *testing.T) {
		err := store.SetSessionWithRuntimeMetadata("subscription:closed:proxy",
			"session-1", "prompt-hash", "claudecode", "config-hash")
		if !errors.Is(err, ErrStoreClosed) {
			t.Fatalf("SetSessionWithRuntimeMetadata after Close = %v, want ErrStoreClosed", err)
		}
	})
	t.Run("batch save through persistFullState", func(t *testing.T) {
		if err := store.Save(); !errors.Is(err, ErrStoreClosed) {
			t.Fatalf("Save after Close = %v, want ErrStoreClosed", err)
		}
	})
	t.Run("item mutation reaches the persist path", func(t *testing.T) {
		// MutateItem is the call recoverRoundPanic makes, so it is the one that turned
		// a contained round panic into a process crash.
		_, err := store.MutateItem(existing.ID, func(i *InboxItem) { i.Status = StatusFailed })
		if !errors.Is(err, ErrStoreClosed) {
			t.Fatalf("MutateItem on an existing item after Close = %v, want ErrStoreClosed", err)
		}
	})
	// Close must stay idempotent: shutdown paths call it from more than one place.
	if err := store.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}
}

// TestStoreCloseSerializesWithInFlightPersist covers the half the serial
// "close then write" tests above cannot: the shutdown-vs-in-flight race itself.
// Close must take s.mu — the same lock every persist path holds while reading
// s.db — or there is both a data race on the field and a check-then-close window
// where a writer that already opened its transaction is closed underneath.
//
// The faultPersist hook fires under s.mu before the backend is touched, so it
// parks a Save inside the critical section; Close is then required to wait for
// that Save to finish rather than racing it. Without s.mu in Close, -race flags
// the field race and the ordering assertion below fails.
func TestStoreCloseSerializesWithInFlightPersist(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inside := make(chan struct{})
	release := make(chan struct{})
	var parkedOnce sync.Once
	store.SetFaultPersist(func() error {
		parkedOnce.Do(func() { close(inside) })
		<-release
		return nil
	})

	writeDone := make(chan error, 1)
	go func() { writeDone <- store.Save() }()
	<-inside // a persist is now in flight, holding s.mu

	closeDone := make(chan error, 1)
	go func() { closeDone <- store.Close() }()
	// Close must NOT return while the persist is still in flight: that is the
	// exact window where the underlying sql.DB used to be closed under a live
	// transaction. A bounded wait, not a sleep-and-hope: the writer is parked
	// deterministically on `release`.
	select {
	case err := <-closeDone:
		t.Fatalf("Close returned while a persist was in flight: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	// Serialized, so the in-flight persist completes cleanly instead of hitting
	// a closed database.
	if err := <-writeDone; err != nil {
		t.Fatalf("in-flight persist must complete before Close takes effect: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close after the in-flight persist: %v", err)
	}
	// And the after-close semantics the serial test proves are unchanged.
	if err := store.Save(); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("Save after Close = %v, want ErrStoreClosed", err)
	}
}

// TestStoreCloseConcurrentIdempotent covers the half neither serial test above
// can: Close-vs-Close itself. Shutdown paths call Close from more than one place,
// and nothing forces those calls to be ordered. The dir-lock handle s.lock must
// be captured and nil'd under s.mu — the same critical section that closes s.db —
// or two concurrent Closes race on the field and both pass a live handle to
// releaseDirLock, unlocking and closing the same directory lock twice (the second
// unlock can release a lock another process has since acquired on the same file).
//
// Verified by experiment before the fix: with s.lock handled outside s.mu this
// test trips the race detector on the s.lock field read/write; under -race it
// fails deterministically rather than by timing luck.
func TestStoreCloseConcurrentIdempotent(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	var wg sync.WaitGroup
	wg.Add(n)
	errs := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			<-start // launch all Closes together to maximize the overlap window
			errs <- store.Close()
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Close = %v, want nil", err)
		}
	}
	// The after-close semantics the serial tests prove are unchanged.
	if err := store.Save(); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("Save after Close = %v, want ErrStoreClosed", err)
	}
}

// TestRecoverRoundPanicSurvivesAPanickingRecovery is the proof for the SECOND net,
// and it needs a trigger the first fix does not already remove.
//
// Verified by experiment, because the obvious test does not prove what it looks
// like it proves: with a closed store, dropping the beginTx guard still produced a
// green run, since the inner recover caught the nil dereference. Each net has to be
// exercised by a case only it can survive.
//
// A nil Store panics inside MutateItem itself (it locks s.mu), which is not a path
// ErrStoreClosed can guard — exactly the "recovery fails for some other reason"
// class this net exists for.
func TestRecoverRoundPanicSurvivesAPanickingRecovery(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dataDir}}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	// Nulled after construction: NewEngine reads the store while wiring itself up, so
	// it cannot be built without one.
	engine.store = nil

	func() {
		defer engine.recoverRoundPanic("sub-nil-store", "item-nil-store")
		panic("synthetic round panic with no store at all")
	}()
	// Reaching this line is the assertion: without the inner recover the repanic
	// takes the whole binary down, so there is nothing left to assert on.
}

// TestRecoverRoundPanicSurvivesAClosedStore drives the real recovery path with a
// closed store — the exact shape measured on 2026-08-18. Both nets cover it now, so
// it is a shape regression rather than the proof for either fix (see the two tests
// that isolate them).
func TestRecoverRoundPanicSurvivesAClosedStore(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-closed-store", Name: "closed store", Platform: "dingtalkdws",
		Source:     dingconfig.SourceConfig{Type: "user", Target: "peer"},
		Mode:       dingconfig.ModeTranslatePrivate,
		SendPolicy: dingconfig.SendPolicyApproval,
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Exactly the shape launchClaimedRound uses: the recovery runs as a deferred
	// call while a panic is in flight.
	func() {
		defer engine.recoverRoundPanic(sub.ID, "item-that-was-never-persisted")
		panic("synthetic round panic while the store is closed")
	}()

	// Reaching here at all is the assertion — a repanic would have killed the
	// binary. The crash record is best-effort and lives outside the store, so it is
	// checked only as a soft signal that the recovery got that far.
	if _, err := store.MutateItem("item-that-was-never-persisted", func(*InboxItem) {}); err == nil {
		t.Fatal("the store is closed; MutateItem must not report success")
	}
}

// TestErrStoreClosedIsIdentifiable keeps the sentinel usable by callers that need
// to tell "shutting down" apart from a real persistence fault: an unwrapped
// string would force them to match on text.
func TestErrStoreClosedIsIdentifiable(t *testing.T) {
	if !errors.Is(ErrStoreClosed, ErrStoreClosed) {
		t.Fatal("sentinel must match itself")
	}
	wrapped := errors.New("outer: " + ErrStoreClosed.Error())
	if errors.Is(wrapped, ErrStoreClosed) {
		t.Fatal("a same-text error must NOT match: callers rely on wrapping, not on the message")
	}
	if !strings.Contains(ErrStoreClosed.Error(), "closed") {
		t.Fatalf("sentinel text should say what happened, got %q", ErrStoreClosed.Error())
	}
}
