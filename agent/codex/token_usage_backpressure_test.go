package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	ar "github.com/alibaba/cc-stand/agent/runtime"
)

func TestUsageFinalTextAndResultKeepTheirQueueSlots(t *testing.T) {
	s := &appServerSession{ctx: context.Background(), events: make(chan ar.Event, 128), currentTurn: "t", pendingMsgs: []string{"final answer"}}
	s.threadID.Store("s")
	for i := 0; i < 126; i++ {
		s.emit(ar.Event{Type: ar.EventText, Content: fmt.Sprint(i)})
	}
	raw := json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":110,"outputTokens":10},"last":{"inputTokens":10,"outputTokens":2}}}`)
	for i := 0; i < 10000; i++ {
		s.observeTokenUsage(raw)
	}
	if len(s.events) != 126 {
		t.Fatalf("usage consumed business slots: %d", len(s.events))
	}
	s.completeTurn("completed", "")
	for i := 0; i < 126; i++ {
		if e := <-s.events; e.Content != fmt.Sprint(i) {
			t.Fatalf("business order changed: %+v", e)
		}
	}
	if e := <-s.events; e.Type != ar.EventText || e.Content != "final answer" {
		t.Fatalf("final text lost: %+v", e)
	}
	select {
	case e := <-s.events:
		if e.Type != ar.EventResult || e.Usage == nil || *e.Usage.Total.Input-*e.Usage.Baseline.Input != 10 {
			t.Fatalf("terminal lost: %+v", e)
		}
	default:
		t.Fatal("usage displaced result")
	}
	blob, err := json.Marshal(s.LastTokenUsage())
	if err != nil || len(blob) > 1024 {
		t.Fatalf("unbounded snapshot: %d %v", len(blob), err)
	}
}

func TestUsageCoalescingPreservesFirstBaselineAndHighWater(t *testing.T) {
	s := &appServerSession{events: make(chan ar.Event, 8), currentTurn: "t"}
	s.threadID.Store("s")
	observe := func(total, last string) {
		s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":` + total + `,"last":` + last + `}}`))
	}
	observe(`{"inputTokens":100,"outputTokens":10}`, `{"inputTokens":20,"outputTokens":2}`)
	first := s.LastTokenUsage()
	observe(`{"inputTokens":150,"outputTokens":20,"cacheWriteInputTokens":5}`, `{"inputTokens":50,"outputTokens":10,"cacheWriteInputTokens":5}`)
	observe(`{"inputTokens":120,"outputTokens":15}`, `{"inputTokens":1,"outputTokens":1}`)
	u := s.LastTokenUsage()
	if !u.Partial || *u.Total.Input != 150 || *u.Baseline.Input != 80 || *u.Total.CacheWrite != 5 || *u.Baseline.CacheWrite != 0 {
		t.Fatalf("lost high water/baseline: %+v", u)
	}
	if *first.Total.Input != 100 || first.Baseline.CacheWrite != nil || first.Partial || first.ObservedAt != u.ObservedAt {
		t.Fatal("published snapshot mutated or timestamp changed")
	}
	// A business event gets the latest snapshot, repeated unchanged events do not.
	s.emit(ar.Event{Type: ar.EventText, Content: "one"})
	s.emit(ar.Event{Type: ar.EventText, Content: "two"})
	if (<-s.events).Usage != u || (<-s.events).Usage != nil {
		t.Fatal("snapshot attachment/dedup failed")
	}
	s.completeTurn("completed", "")
	<-s.events
	s.stateMu.Lock()
	s.currentTurn = "next"
	s.stateMu.Unlock()
	s.startTokenMeter("s", "next")
	if next := s.LastTokenUsage(); next.Baseline != nil || next.Total != nil || next.Partial {
		t.Fatal("previous counters crossed turns")
	}
}

func TestUsageSnapshotConcurrentReadAndBusinessEmit(t *testing.T) {
	s := &appServerSession{ctx: context.Background(), events: make(chan ar.Event, 1000), currentTurn: "t"}
	s.threadID.Store("s")
	raw := json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":10},"last":{"inputTokens":10}}}`)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			s.observeTokenUsage(raw)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			if u := s.LastTokenUsage(); u != nil {
				_, _ = json.Marshal(u)
			}
			s.emit(ar.Event{Type: ar.EventText})
		}
	}()
	wg.Wait()
	if len(s.events) != 1000 {
		t.Fatal("unexpected usage event")
	}
}

func TestUsageCoalescingRejectsInvalidSubsetWithoutLosingKnownCounts(t *testing.T) {
	s := &appServerSession{currentTurn: "t"}
	s.threadID.Store("s")
	s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":100,"outputTokens":10,"cachedInputTokens":50},"last":{"inputTokens":100,"outputTokens":10,"cachedInputTokens":50}}}`))
	first := s.LastTokenUsage()
	s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":90,"outputTokens":10,"cachedInputTokens":200},"last":{"inputTokens":90,"outputTokens":10,"cachedInputTokens":200}}}`))
	if u := s.LastTokenUsage(); !u.Partial || *u.Total.Input != 100 || *u.Total.CacheRead != 50 {
		t.Fatalf("invalid subset discarded earlier valid usage: %+v", u)
	}
	s.observeTokenUsage(json.RawMessage(`{"threadId":"s","turnId":"t","tokenUsage":{"total":{"inputTokens":-1,"outputTokens":10},"last":{"inputTokens":-1,"outputTokens":10}}}`))
	if u := s.LastTokenUsage(); !u.Partial || *u.Total.Input != 100 || first.Partial {
		t.Fatal("invalid counter poisoned snapshot")
	}
}

func TestUsageSnapshotClearedBeforeNewSendAndReadableAfterClose(t *testing.T) {
	previous := &ar.TokenUsageSnapshot{Source: "codex_app_server", SessionID: "s", TurnID: "old", Status: "completed"}
	s := &appServerSession{ctx: context.Background(), meterSnapshot: previous}
	s.threadID.Store("s")
	s.alive.Store(true)
	// With no stdin, turn/start fails immediately, after beginning the new Send.
	if err := s.Send("synthetic", nil, nil); err == nil {
		t.Fatal("expected closed transport")
	}
	if s.LastTokenUsage() != nil || previous.TurnID != "old" {
		t.Fatal("new Send retained or mutated old turn")
	}
	ctx, cancel := context.WithCancel(context.Background())
	closed := &appServerSession{ctx: ctx, cancel: cancel, events: make(chan ar.Event, 1), meterSnapshot: previous}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if closed.LastTokenUsage() != previous {
		t.Fatal("Close discarded the final snapshot")
	}
}
