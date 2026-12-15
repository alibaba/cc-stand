package pi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

type scriptedWriteCloser struct {
	bytes int
	err   error
}

func (w *scriptedWriteCloser) Write(p []byte) (int, error) {
	if w.bytes > len(p) {
		return len(p), w.err
	}
	return w.bytes, w.err
}
func (*scriptedWriteCloser) Close() error { return nil }

func newWriteFailureSession(t *testing.T, writer io.WriteCloser) *Session {
	t.Helper()
	s := &Session{
		cfg:      sessionConfig{command: "synthetic-pi", leakRegistry: &agentruntime.LeakRegistry{}, closeReadWait: 10 * time.Millisecond},
		identity: sessionIdentity{id: "synthetic-session", cwd: t.TempDir()}, stdin: writer,
		waitDone: make(chan struct{}), readDone: make(chan struct{}), pending: make(map[string]pendingRPC), events: newEventQueue(),
	}
	close(s.readDone)
	s.alive.Store(true)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestInterruptControlsHaveCorrelatedAsyncResponses(t *testing.T) {
	s := newWriteFailureSession(t, &scriptedWriteCloser{bytes: 1 << 30})
	turn := &turnState{epoch: 1, requestID: "prompt-1", ack: make(chan rpcResponse, 1), done: make(chan struct{})}
	s.epoch = 1
	s.turn = turn
	if err := s.interruptEpoch(1); err != nil {
		t.Fatal(err)
	}
	s.pendMu.Lock()
	controls := make(map[string]string, len(s.pending))
	for id, pending := range s.pending {
		controls[id] = pending.command
	}
	s.pendMu.Unlock()
	if len(controls) != 2 {
		t.Fatalf("async control pending responses = %+v", controls)
	}
	seen := map[string]bool{}
	for id, command := range controls {
		data, err := json.Marshal(map[string]any{"type": "response", "id": id, "command": command, "success": true})
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		if !s.handleRecord(raw) {
			t.Fatalf("valid %s response was rejected", command)
		}
		seen[command] = true
	}
	if !seen["clear_queue"] || !seen["abort"] {
		t.Fatalf("control responses = %v", seen)
	}
	s.pendMu.Lock()
	remaining := len(s.pending)
	s.pendMu.Unlock()
	if remaining != 0 {
		t.Fatalf("completed async controls remain pending: %d", remaining)
	}
}

type blockingWriteCloser struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingWriteCloser() *blockingWriteCloser {
	return &blockingWriteCloser{started: make(chan struct{}), release: make(chan struct{})}
}

func (w *blockingWriteCloser) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return 0, errors.New("closed")
}

func (w *blockingWriteCloser) Close() error {
	select {
	case <-w.release:
	default:
		close(w.release)
	}
	return nil
}

func TestCancellationReleasesBlockedPromptWrite(t *testing.T) {
	writer := newBlockingWriteCloser()
	s := newWriteFailureSession(t, writer)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- s.SendWithProgress(ctx, "blocked", nil, nil, nil) }()
	select {
	case <-writer.started:
	case <-time.After(time.Second):
		t.Fatal("prompt write did not start")
	}
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("ambiguous canceled write returned a retryable error: %v", err)
		}
		events := collectTurn(t, s)
		if last := events[len(events)-1]; last.Type != agentruntime.EventError {
			t.Fatalf("cancellation terminal = %+v", events)
		}
	case <-time.After(500 * time.Millisecond):
		_ = writer.Close()
		<-result
		t.Fatal("cancellation did not release the blocked prompt write")
	}
}

func TestCloseReleasesAbandonedEventPump(t *testing.T) {
	s := newWriteFailureSession(t, &scriptedWriteCloser{bytes: 1 << 30})
	s.cfg.closeReadWait = 20 * time.Millisecond
	if !s.events.publish(agentruntime.Event{Type: agentruntime.EventText, Content: "unread"}, false) {
		t.Fatal("display event was not accepted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.events.done:
	case <-time.After(time.Second):
		t.Fatal("event pump remained blocked after Close")
	}
}

func TestWriteFailureDeliveryBoundary(t *testing.T) {
	t.Run("zero byte error is retryable and does not close session", func(t *testing.T) {
		s := newWriteFailureSession(t, &scriptedWriteCloser{bytes: 0, err: errors.New("private transport detail")})
		err := s.Send("once", nil, nil)
		if err == nil || strings.Contains(err.Error(), "private transport detail") {
			t.Fatalf("zero-byte Send error = %v", err)
		}
		if !s.Alive() {
			t.Fatal("zero-byte pre-delivery failure retired the session")
		}
		s.mu.Lock()
		active := s.turn != nil
		s.mu.Unlock()
		if active {
			t.Fatal("zero-byte failure left an active turn")
		}
		select {
		case event := <-s.Events():
			t.Fatalf("zero-byte failure emitted a delivered terminal: %+v", event)
		default:
		}
	})
	t.Run("partial write is delivered error without raw transport detail", func(t *testing.T) {
		s := newWriteFailureSession(t, &scriptedWriteCloser{bytes: 7, err: errors.New("private transport detail")})
		if err := s.Send("once", nil, nil); err != nil {
			t.Fatalf("partial write returned retryable Send error: %v", err)
		}
		events := collectTurn(t, s)
		last := events[len(events)-1]
		if last.Type != agentruntime.EventError || last.Error == nil || strings.Contains(last.Error.Error(), "private transport detail") {
			t.Fatalf("partial-write terminal = %+v", last)
		}
	})
}
