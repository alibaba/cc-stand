package bridge

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

type manualAgentTurnIdleTimer struct {
	ch       chan time.Time
	reset    chan time.Duration
	stopOnce sync.Once
	stopped  chan struct{}
}

func newManualAgentTurnIdleTimer() *manualAgentTurnIdleTimer {
	return &manualAgentTurnIdleTimer{
		ch:      make(chan time.Time, 1),
		reset:   make(chan time.Duration, 4),
		stopped: make(chan struct{}),
	}
}

func (t *manualAgentTurnIdleTimer) C() <-chan time.Time {
	return t.ch
}

func (t *manualAgentTurnIdleTimer) Reset(timeout time.Duration) {
	t.reset <- timeout
}

func (t *manualAgentTurnIdleTimer) Stop() {
	t.stopOnce.Do(func() { close(t.stopped) })
}

func TestRunAgentTurnTimeoutTracksEventIdleTime(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(nil)
	rt := &agentRuntime{
		agent:     &nonRotatableAgent{},
		session:   sess,
		agentType: "fake",
		role:      "proxy",
		subID:     sub.ID,
	}
	installRotateTestRuntime(t, engine, sub, "proxy", rt)

	timer := newManualAgentTurnIdleTimer()
	timerStarted := make(chan struct{})
	engine.agentTurnIdleTimerFactory = func(timeout time.Duration) agentTurnIdleTimer {
		if timeout != defaultAgentTurnIdleTimeout {
			t.Errorf("idle timeout = %v, want %v", timeout, defaultAgentTurnIdleTimeout)
		}
		close(timerStarted)
		return timer
	}

	result := make(chan error, 1)
	go func() {
		seedTurnOutputItem(t, engine, "item-idle-timeout")
		_, err := engine.runAgentTurn(context.Background(), sub, "item-idle-timeout", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "hello"), nil)
		result <- err
	}()

	select {
	case <-timerStarted:
	case <-time.After(time.Second):
		t.Fatal("turn did not start idle timer")
	}

	for _, evt := range []agentruntime.Event{
		{Type: agentruntime.EventThinking, Content: "working"},
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolInput: "go test ./..."},
	} {
		sess.events <- evt
		select {
		case got := <-timer.reset:
			if got != defaultAgentTurnIdleTimeout {
				t.Fatalf("reset timeout = %v, want %v", got, defaultAgentTurnIdleTimeout)
			}
		case err := <-result:
			t.Fatalf("turn ended while events were arriving: %v", err)
		case <-time.After(time.Second):
			t.Fatal("agent event did not refresh idle timeout")
		}
	}

	noiseSessionID := "noise-only-session"
	sess.events <- agentruntime.Event{Type: agentruntime.EventThinking, SessionID: noiseSessionID}
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for engine.store.Session(engine.runtimeKey(sub, "proxy")) != noiseSessionID {
		select {
		case err := <-result:
			t.Fatalf("turn ended while processing noise event: %v", err)
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("noise event was not consumed")
		}
	}
	select {
	case got := <-timer.reset:
		t.Fatalf("noise event unexpectedly reset idle timeout to %v", got)
	default:
	}

	select {
	case err := <-result:
		t.Fatalf("turn ended before idle timer fired: %v", err)
	default:
	}

	timer.ch <- time.Now()
	select {
	case <-timer.stopped:
	case <-time.After(time.Second):
		t.Fatal("silence diagnostic not consumed")
	}
	select {
	case err := <-result:
		t.Fatalf("silence stopped active task: %v", err)
	default:
	}
	if !sess.Alive() {
		t.Fatal("silence closed session")
	}
	sess.events <- agentruntime.Event{Type: agentruntime.EventResult, Done: true, Content: "completed after quiet tool"}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("quiet task could not complete")
	}
}

func TestSilentTurnCanBeCanceled(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(nil)
	rt := &agentRuntime{agent: &nonRotatableAgent{}, session: sess, agentType: "fake", role: "proxy", subID: sub.ID}
	installRotateTestRuntime(t, engine, sub, "proxy", rt)
	timer := newManualAgentTurnIdleTimer()
	ready := make(chan struct{})
	engine.agentTurnIdleTimerFactory = func(time.Duration) agentTurnIdleTimer { close(ready); return timer }
	seedTurnOutputItem(t, engine, "silent-cancel")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := engine.runAgentTurn(ctx, sub, "silent-cancel", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "work"), nil)
		done <- err
	}()
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("turn not started")
	}
	timer.ch <- time.Now()
	select {
	case <-timer.stopped:
	case <-time.After(time.Second):
		t.Fatal("silence not processed")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("silent task ignored cancellation")
	}
	if sess.Alive() {
		t.Fatal("canceled task retained session")
	}
}
