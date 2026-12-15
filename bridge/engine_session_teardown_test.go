package bridge

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// hungCloseSession simulates an adapter whose Close never returns (issue
// #692878: a grandchild outside the process group keeps the stdout write end
// open so cmd.Wait blocks forever). The bridge teardown join must give up
// after its bound instead of holding the runtime mutex permanently.
type hungCloseSession struct {
	events   chan agentruntime.Event
	release  chan struct{}
	returned chan struct{}
	err      error
	count    atomic.Int32
}

func newHungCloseSession(release chan struct{}, err error) *hungCloseSession {
	return &hungCloseSession{
		events:   make(chan agentruntime.Event),
		release:  release,
		returned: make(chan struct{}),
		err:      err,
	}
}

func (s *hungCloseSession) Send(string, []agentruntime.ImageAttachment, []agentruntime.FileAttachment) error {
	return nil
}
func (s *hungCloseSession) RespondPermission(string, agentruntime.PermissionResult) error { return nil }
func (s *hungCloseSession) Events() <-chan agentruntime.Event                             { return s.events }
func (s *hungCloseSession) CurrentSessionID() string                                      { return "hung" }
func (s *hungCloseSession) Alive() bool                                                   { return true }
func (s *hungCloseSession) Close() error {
	s.count.Add(1)
	<-s.release
	close(s.returned)
	return s.err
}

func withShortTeardownJoin(t *testing.T, d time.Duration) {
	t.Helper()
	prev := sessionTeardownJoinTimeout
	sessionTeardownJoinTimeout = d
	t.Cleanup(func() { sessionTeardownJoinTimeout = prev })
}

func TestRuntimeSessionTeardownJoinTimesOutOnHungClose(t *testing.T) {
	withShortTeardownJoin(t, 50*time.Millisecond)

	release := make(chan struct{})
	defer close(release)
	teardown := newRuntimeSessionTeardown(newHungCloseSession(release, nil))

	start := time.Now()
	err := teardown.close()
	if err == nil {
		t.Fatal("expected timeout error from hung session Close, got nil")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("close() blocked too long: %v", elapsed)
	}

	// A second waiter must not block forever on the still-running owner.
	errCh := make(chan error, 1)
	go func() { errCh <- teardown.close() }()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected timeout error for second waiter, got nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second close() blocked forever on hung owner")
	}
}

func TestRuntimeSessionTeardownLateCloseResultIsJoinable(t *testing.T) {
	withShortTeardownJoin(t, 50*time.Millisecond)

	release := make(chan struct{})
	wantErr := errors.New("late close failure")
	sess := newHungCloseSession(release, wantErr)
	teardown := newRuntimeSessionTeardown(sess)

	if err := teardown.close(); err == nil {
		t.Fatal("expected timeout error, got nil")
	}

	close(release)
	select {
	case <-sess.returned:
	case <-time.After(5 * time.Second):
		t.Fatal("owner goroutine never finished Close")
	}

	// Once the abandoned owner finishes, later joins observe its result and
	// never invoke Close a second time.
	if err := teardown.close(); !errors.Is(err, wantErr) {
		t.Fatalf("late join: got %v, want %v", err, wantErr)
	}
	if got := sess.count.Load(); got != 1 {
		t.Fatalf("Close invoked %d times, want 1", got)
	}
}

func TestRuntimeSessionTeardownReturnsCloseError(t *testing.T) {
	withShortTeardownJoin(t, 5*time.Second)

	wantErr := errors.New("adapter close failed")
	sess := &hungCloseSession{events: make(chan agentruntime.Event), release: make(chan struct{}), returned: make(chan struct{}), err: wantErr}
	close(sess.release)
	teardown := newRuntimeSessionTeardown(sess)

	if err := teardown.close(); !errors.Is(err, wantErr) {
		t.Fatalf("close(): got %v, want %v", err, wantErr)
	}
	if err := teardown.close(); !errors.Is(err, wantErr) {
		t.Fatalf("second close(): got %v, want cached %v", err, wantErr)
	}
	if got := sess.count.Load(); got != 1 {
		t.Fatalf("Close invoked %d times, want 1", got)
	}

	var nilTeardown *runtimeSessionTeardown
	if err := nilTeardown.close(); err != nil {
		t.Fatalf("nil teardown: got %v, want nil", err)
	}
}
