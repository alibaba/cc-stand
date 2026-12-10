package acpsession

import (
	"context"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestSessionInterruptWithFullEventQueue(t *testing.T) {
	for _, prompt := range []string{"terminal pending", "FLOOD DISCONNECT"} {
		t.Run(prompt, func(t *testing.T) {
			cfg, _ := testConfig(t)
			s, err := NewSession(t.Context(), cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			s.events = newEventSink(1)
			if err := s.Send(prompt, nil, nil); err != nil {
				t.Fatal(err)
			}
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for {
				ready := len(s.events.ch) == cap(s.events.ch)
				if prompt == "FLOOD DISCONNECT" {
					select {
					case <-s.process.conn.Done():
					default:
						ready = false
					}
				} else if s.client.turnMu.TryLock() {
					ready = ready && !s.client.active
					s.client.turnMu.Unlock()
				} else {
					ready = false
				}
				if ready {
					break
				}
				select {
				case <-tick.C:
				case <-deadline.C:
					t.Fatal("provider did not reach event backpressure")
				}
			}
			captured := make(chan func() error, 1)
			go func() { interrupt, _ := s.CaptureTurnInterrupt(); captured <- interrupt }()
			var interrupt func() error
			select {
			case interrupt = <-captured:
				if interrupt == nil {
					t.Fatal("pending turn cannot be interrupted")
				}
			case <-time.After(time.Second):
				t.Fatal("event backpressure blocked cancellation capture")
			}
			finished := make(chan error, 1)
			go func() { finished <- interrupt() }()
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(8 * time.Second):
				t.Fatal("event backpressure blocked bounded cancellation")
			}
			if s.Alive() {
				t.Fatal("undrainable connection stayed alive")
			}
			if err := s.Send("must not replay", nil, nil); err == nil {
				t.Fatal("closed connection accepted a new turn")
			}
		})
	}
}

func TestClientOwnsEnvironmentSnapshot(t *testing.T) {
	env := []string{"ACP_TEST_ENV=original"}
	c := newClient(context.Background(), t.TempDir(), "default", env, nil)
	env[0] = "ACP_TEST_ENV=mutated"
	if c.extraEnv[0] != "ACP_TEST_ENV=original" {
		t.Fatal("caller changed client environment")
	}
	for _, env := range [][]string{nil, {}} {
		c := newClient(t.Context(), t.TempDir(), "default", env, newEventSink(1))
		if (c.extraEnv == nil) != (env == nil) {
			t.Fatal("nil and explicit empty environments were conflated")
		}
	}
}

func TestSessionImmediateNextTurnAfterTerminal(t *testing.T) {
	cfg, _ := testConfig(t)
	s, err := NewSession(t.Context(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range 20 {
		if err := s.Send("next", nil, nil); err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case e := <-s.Events():
				if e.Type == agentruntime.EventError {
					t.Fatal(e.Error)
				}
				if e.Type == agentruntime.EventResult {
					goto next
				}
			case <-time.After(5 * time.Second):
				t.Fatal("missing terminal event")
			}
		}
	next:
	}
}
