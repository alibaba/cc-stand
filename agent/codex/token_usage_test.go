package codex

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestUsageAppServerNotifications(t *testing.T) {
	s := &appServerSession{ctx: context.Background(), events: make(chan agentruntime.Event, 20), model: "test-model"}
	s.threadID.Store("thread-a")
	s.handleNotification("turn/started", json.RawMessage(`{"threadId":"thread-a","turn":{"id":"turn-1"}}`))
	start := agentruntime.Event{Usage: s.LastTokenUsage()}
	if start.Usage.Status != "running" || start.Usage.Total != nil {
		t.Fatalf("start: %+v", start)
	}
	payload := `{"threadId":"thread-a","turnId":"turn-1","tokenUsage":{"total":{"inputTokens":1000,"outputTokens":50,"cachedInputTokens":800,"cacheWriteInputTokens":0,"reasoningOutputTokens":12},"last":{"inputTokens":200,"outputTokens":10,"cachedInputTokens":160,"cacheWriteInputTokens":0,"reasoningOutputTokens":2}}}`
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(payload))
	event := agentruntime.Event{Usage: s.LastTokenUsage()}
	if event.Usage == nil || *event.Usage.Total.Input != 1000 || event.Usage.Total.CacheWrite == nil || *event.Usage.Total.CacheWrite != 0 {
		t.Fatalf("usage: %+v", event.Usage)
	}
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{"threadId":"other","turnId":"turn-1","tokenUsage":{}}`))
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(`{"threadId":"thread-a","turnId":"old-turn","tokenUsage":{}}`))
	if len(s.events) != 0 {
		t.Fatal("foreign/stale usage leaked")
	}
	s.completeTurn("failed", "synthetic failure")
	terminal := <-s.events
	if terminal.Type != agentruntime.EventError || terminal.Usage == nil || terminal.Usage.Status != "failed" || *terminal.Usage.Last.Input != 200 {
		t.Fatalf("failure lost usage: %+v", terminal)
	}
	if event.Usage.Status != "running" {
		t.Fatal("previous snapshot mutated")
	}
	s.handleNotification("thread/tokenUsage/updated", json.RawMessage(payload))
	if len(s.events) != 0 {
		t.Fatal("post-terminal usage leaked")
	}
}
func TestUsageMissingOptionalAndZero(t *testing.T) {
	s := &appServerSession{ctx: context.Background(), events: make(chan agentruntime.Event, 4), currentTurn: "t"}
	s.threadID.Store("s")
	s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":0,"outputTokens":0},"last":{"inputTokens":0,"outputTokens":0}}}`))
	u := s.LastTokenUsage()
	if u.Total.Input == nil || *u.Total.Input != 0 || u.Total.CacheWrite != nil || u.Total.Reasoning != nil {
		t.Fatalf("zero/unknown confused: %+v", u)
	}
	s.completeTurn("interrupted", "")
	if e := <-s.events; e.Usage == nil || e.Usage.Status != "interrupted" {
		t.Fatalf("interrupted: %+v", e)
	}
}

func TestUsageTerminalCarriesBaselineWhenProgressIsDropped(t *testing.T) {
	s := &appServerSession{ctx: context.Background(), events: make(chan agentruntime.Event, 1), currentTurn: "t"}
	s.threadID.Store("s")
	// Occupy the best-effort progress channel. Both observations are dropped,
	// but the adapter must retain the first baseline in its terminal snapshot.
	s.events <- agentruntime.Event{Type: agentruntime.EventText}
	s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":1000,"outputTokens":100},"last":{"inputTokens":100,"outputTokens":10}}}`))
	s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":1300,"outputTokens":140},"last":{"inputTokens":300,"outputTokens":40}}}`))
	<-s.events
	s.completeTurn("completed", "")
	u := (<-s.events).Usage
	if u == nil || u.Baseline == nil || *u.Baseline.Input != 900 || *u.Total.Input-*u.Baseline.Input != 400 {
		t.Fatalf("lost first usage baseline: %+v", u)
	}
}

func TestUsageTerminalStatusMatchesTurnOutcome(t *testing.T) {
	for raw, want := range map[string]string{" COMPLETED ": "completed", "success": "completed", "cancelled": "interrupted", "turn_aborted": "interrupted", "failed": "failed", "unexpected": "failed"} {
		s := &appServerSession{currentTurn: "t", meterSnapshot: &agentruntime.TokenUsageSnapshot{TurnID: "t"}}
		if got := s.finishTokenMeterLocked(raw); got.Status != want {
			t.Fatalf("%q: got %q want %q", raw, got.Status, want)
		}
	}
}

func TestUsageLeavesRoomForTerminalEvent(t *testing.T) {
	s := &appServerSession{events: make(chan agentruntime.Event, 2), currentTurn: "t"}
	s.threadID.Store("s")
	s.events <- agentruntime.Event{Type: agentruntime.EventText}
	s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":100,"outputTokens":10},"last":{"inputTokens":100,"outputTokens":10}}}`))
	s.completeTurn("completed", "")
	<-s.events
	if event := <-s.events; event.Type != agentruntime.EventResult || event.Usage == nil {
		t.Fatalf("usage displaced terminal: %+v", event)
	}
}

func TestUsageLateCalculableFieldPreservesGap(t *testing.T) {
	for _, tc := range []struct {
		name, total, last string
		prior             bool
		partial           bool
	}{
		{"missing_last", `,"cacheWriteInputTokens":5`, "", true, true},
		{"missing_total", "", `,"cacheWriteInputTokens":1`, true, true},
		{"missing_both", "", "", true, true},
		{"explicit_zero", `,"cacheWriteInputTokens":0`, `,"cacheWriteInputTokens":0`, true, false},
		{"first_observation_after_start", "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &appServerSession{ctx: context.Background(), events: make(chan agentruntime.Event, 4), currentTurn: "t"}
			s.threadID.Store("s")
			s.startTokenMeter("s", "t")
			if tc.prior {
				s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":100,"outputTokens":10` + tc.total + `},"last":{"inputTokens":100,"outputTokens":10` + tc.last + `}}}`))
			}
			earlier := s.LastTokenUsage()
			earlierPartial := earlier.Partial
			s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":200,"outputTokens":20,"cacheWriteInputTokens":15},"last":{"inputTokens":100,"outputTokens":10,"cacheWriteInputTokens":2}}}`))
			u := s.LastTokenUsage()
			want := int64(2)
			if tc.name == "explicit_zero" {
				want = 15
			}
			if u.Partial != tc.partial || *u.Total.CacheWrite-*u.Baseline.CacheWrite != want || u.Total.Reasoning != nil {
				t.Fatalf("gap/value/unknown: %+v", u)
			}
			// Repetition and normal completion must not clear a previously known gap.
			s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":200,"outputTokens":20,"cacheWriteInputTokens":15},"last":{"inputTokens":100,"outputTokens":10,"cacheWriteInputTokens":2}}}`))
			s.completeTurn("completed", "")
			terminal := (<-s.events).Usage
			if terminal.Partial != tc.partial || terminal.Status != "completed" || earlier.Partial != earlierPartial || u.Partial != tc.partial {
				t.Fatal("lost gap on completion or mutated published snapshot")
			}
		})
	}
}
