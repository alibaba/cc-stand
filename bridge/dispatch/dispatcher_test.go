package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

func newTestInbox(t *testing.T) *eventinbox.Inbox {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := eventinbox.CreateSchemaTx(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	return eventinbox.New(func() (*sql.DB, func(), error) {
		mu.Lock()
		return db, mu.Unlock, nil
	})
}

func TestSubmitPersistsThenDeliversAndRecordsTheOutcome(t *testing.T) {
	inbox := newTestInbox(t)
	d := New(inbox)
	var seen eventinbox.Event
	d.Handle("console", "instruction", func(_ context.Context, ev eventinbox.Event) (Outcome, error) {
		// 交付时事件已经落库。
		stored, found, err := inbox.Get(ev.ID)
		if err != nil || !found || stored.Status != eventinbox.StatusPending {
			t.Errorf("event not persisted before delivery: %+v found=%v err=%v", stored, found, err)
		}
		seen = ev
		return Outcome{Ref: "round-1", Value: 42}, nil
	})
	outcome, err := d.Submit(context.Background(), eventinbox.Event{Source: "console", Kind: "instruction", Scope: "sub_a"}, eventinbox.PutOnce)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Status != eventinbox.StatusDone || outcome.Ref != "round-1" || outcome.Value != 42 || outcome.Duplicate {
		t.Fatalf("outcome = %+v", outcome)
	}
	stored, _, _ := inbox.Get(seen.ID)
	if stored.Status != eventinbox.StatusDone || stored.Outcome != "round-1" {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestSubmitWithoutHandlerIsRejectedBeforePersisting(t *testing.T) {
	inbox := newTestInbox(t)
	d := New(inbox)
	if _, err := d.Submit(context.Background(), eventinbox.Event{Source: "x", Kind: "y"}, eventinbox.PutOnce); !errors.Is(err, ErrNoHandler) {
		t.Fatalf("err = %v", err)
	}
	if counts, _ := inbox.Counts(); len(counts) != 0 {
		t.Fatalf("an unhandled event was persisted: %v", counts)
	}
}

func TestHandlerErrorMarksTheEventFailed(t *testing.T) {
	inbox := newTestInbox(t)
	d := New(inbox)
	boom := errors.New("boom")
	d.Handle("console", "instruction", func(context.Context, eventinbox.Event) (Outcome, error) { return Outcome{}, boom })
	if _, err := d.Submit(context.Background(), eventinbox.Event{Source: "console", Kind: "instruction", SourceKey: "k"}, eventinbox.PutOnce); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	counts, _ := inbox.Counts()
	if counts[eventinbox.StatusFailed] != 1 {
		t.Fatalf("counts = %v", counts)
	}
	// 失败的事件不再重放。
	if n, err := d.Recover(context.Background(), time.Time{}); err != nil || n != 0 {
		t.Fatalf("recover redelivered %d err=%v", n, err)
	}
}

func TestDeferredDeliveryPreservesOriginalEvent(t *testing.T) {
	inbox := newTestInbox(t)
	d := New(inbox)
	var id int64
	d.Handle("im", "message", func(_ context.Context, ev eventinbox.Event) (Outcome, error) {
		if id == 0 {
			id = ev.ID
			return Outcome{}, ErrDeferred
		}
		if ev.ID != id || string(ev.Payload) != "{}" {
			t.Fatal("deferred event lost its identity or payload")
		}
		return Outcome{}, nil
	})
	ev := eventinbox.Event{Source: "im", Kind: "message", SourceKey: "m1", Payload: []byte("{}")}
	if _, err := d.Submit(context.Background(), ev, eventinbox.PutAgain); !errors.Is(err, ErrDeferred) {
		t.Fatalf("expected deferred delivery, got %v", err)
	}
	for _, want := range []int{1, 0} {
		n, err := d.Recover(context.Background(), time.Time{})
		if err != nil || n != want {
			t.Fatalf("redelivered %d, want %d, err=%v", n, want, err)
		}
	}
}

func TestPutOnceDuplicateIsNotDeliveredAgain(t *testing.T) {
	inbox := newTestInbox(t)
	d := New(inbox)
	calls := 0
	d.Handle("cron", "proactive", func(context.Context, eventinbox.Event) (Outcome, error) {
		calls++
		return Outcome{Ref: "round-1"}, nil
	})
	ev := eventinbox.Event{Source: "cron", Kind: "proactive", SourceKey: "job@09:00"}
	if _, err := d.Submit(context.Background(), ev, eventinbox.PutOnce); err != nil {
		t.Fatal(err)
	}
	outcome, err := d.Submit(context.Background(), ev, eventinbox.PutOnce)
	if err != nil || !outcome.Duplicate || outcome.Ref != "round-1" || outcome.Status != eventinbox.StatusDone {
		t.Fatalf("duplicate outcome = %+v err=%v", outcome, err)
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times", calls)
	}
}

func TestPutAgainDeliversAgain(t *testing.T) {
	inbox := newTestInbox(t)
	d := New(inbox)
	calls := 0
	d.Handle("im", "message", func(context.Context, eventinbox.Event) (Outcome, error) {
		calls++
		return Outcome{Status: eventinbox.StatusHeld}, nil
	})
	ev := eventinbox.Event{Source: "im", Kind: "message", SourceKey: "sub\x00m1"}
	for range 2 {
		outcome, err := d.Submit(context.Background(), ev, eventinbox.PutAgain)
		if err != nil || outcome.Duplicate || outcome.Status != eventinbox.StatusHeld {
			t.Fatalf("outcome = %+v err=%v", outcome, err)
		}
	}
	if calls != 2 {
		t.Fatalf("handler ran %d times, want 2", calls)
	}
	if counts, _ := inbox.Counts(); counts[eventinbox.StatusHeld] != 1 || len(counts) != 1 {
		t.Fatalf("counts = %v, want one held row", counts)
	}
}

func TestRecoverRedeliversUnfinishedEventsInOrderAndExpiresStaleOnes(t *testing.T) {
	inbox := newTestInbox(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	clock := now.Add(-10 * time.Hour)
	inbox.SetClockForTest(func() time.Time { return clock })
	// 上一个进程留下的：一条太旧的 pending、一条 held、一条 pending、一条已经结束的。
	stale, _, _ := inbox.Put(eventinbox.Event{Source: "im", Kind: "message", SourceKey: "stale"}, eventinbox.PutOnce)
	clock = now.Add(-time.Hour)
	held, _, _ := inbox.Put(eventinbox.Event{Source: "im", Kind: "message", SourceKey: "held"}, eventinbox.PutOnce)
	_, _ = inbox.Mark(held.ID, eventinbox.StatusHeld, "", "")
	pending, _, _ := inbox.Put(eventinbox.Event{Source: "console", Kind: "instruction", SourceKey: "pending"}, eventinbox.PutOnce)
	done, _, _ := inbox.Put(eventinbox.Event{Source: "console", Kind: "instruction", SourceKey: "done"}, eventinbox.PutOnce)
	_, _ = inbox.Mark(done.ID, eventinbox.StatusDone, "round-0", "")
	clock = now

	d := New(inbox)
	var order []string
	record := func(_ context.Context, ev eventinbox.Event) (Outcome, error) {
		order = append(order, ev.SourceKey)
		return Outcome{Ref: "round-" + ev.SourceKey}, nil
	}
	d.Handle("im", "message", record)
	d.Handle("console", "instruction", record)
	n, err := d.Recover(context.Background(), now.Add(-6*time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("recovered %d err=%v, want 2", n, err)
	}
	if len(order) != 2 || order[0] != "held" || order[1] != "pending" {
		t.Fatalf("redelivery order = %v", order)
	}
	if got, _, _ := inbox.Get(stale.ID); got.Status != eventinbox.StatusFailed {
		t.Fatalf("stale event = %+v, want expired", got)
	}
	for _, id := range []int64{held.ID, pending.ID} {
		if got, _, _ := inbox.Get(id); got.Status != eventinbox.StatusDone || got.Outcome == "" {
			t.Fatalf("redelivered event = %+v", got)
		}
	}
	// 再跑一次没有可重放的。
	if n, err := d.Recover(context.Background(), now.Add(-6*time.Hour)); err != nil || n != 0 {
		t.Fatalf("second recover redelivered %d err=%v", n, err)
	}
}

func TestRecoverSkipsEventsWithoutHandlerButKeepsGoing(t *testing.T) {
	inbox := newTestInbox(t)
	_, _, _ = inbox.Put(eventinbox.Event{Source: "gone", Kind: "kind", SourceKey: "a"}, eventinbox.PutOnce)
	_, _, _ = inbox.Put(eventinbox.Event{Source: "console", Kind: "instruction", SourceKey: "b"}, eventinbox.PutOnce)
	d := New(inbox)
	calls := 0
	d.Handle("console", "instruction", func(context.Context, eventinbox.Event) (Outcome, error) {
		calls++
		return Outcome{}, nil
	})
	n, err := d.Recover(context.Background(), time.Time{})
	if err != nil || n != 1 || calls != 1 {
		t.Fatalf("recovered %d calls=%d err=%v", n, calls, err)
	}
	counts, _ := inbox.Counts()
	if counts[eventinbox.StatusFailed] != 1 || counts[eventinbox.StatusDone] != 1 {
		t.Fatalf("counts = %v", counts)
	}
}

func TestDispatcherWithoutInboxDeliversDirectly(t *testing.T) {
	d := New(nil)
	d.Handle("console", "instruction", func(_ context.Context, ev eventinbox.Event) (Outcome, error) {
		if ev.ID != 0 {
			t.Errorf("event id = %d, want 0 without an inbox", ev.ID)
		}
		return Outcome{Ref: "round-1"}, nil
	})
	outcome, err := d.Submit(context.Background(), eventinbox.Event{Source: "console", Kind: "instruction"}, eventinbox.PutOnce)
	if err != nil || outcome.Ref != "round-1" {
		t.Fatalf("outcome = %+v err=%v", outcome, err)
	}
	if n, err := d.Recover(context.Background(), time.Time{}); err != nil || n != 0 {
		t.Fatalf("recover = %d err=%v", n, err)
	}
}

func TestProcessingKeyRoundTrip(t *testing.T) {
	for _, c := range []struct{ scope, lane, key string }{
		{"sub_abc", "", "sub_abc"},
		{"sub_abc", CCLane("cc_1"), "sub_abc~cc:cc_1"},
		{"standchat_stand_1", "", "standchat_stand_1"},
	} {
		if got := ProcessingKey(c.scope, c.lane); got != c.key {
			t.Fatalf("ProcessingKey(%q,%q) = %q, want %q", c.scope, c.lane, got, c.key)
		}
		scope, lane := SplitProcessingKey(c.key)
		if scope != c.scope || lane != c.lane {
			t.Fatalf("SplitProcessingKey(%q) = %q,%q", c.key, scope, lane)
		}
	}
	if CCLane("") != "" || LaneCC("") != "" || LaneCC(CCLane("cc_9")) != "cc_9" || LaneCC("other") != "" {
		t.Fatal("lane helpers disagree")
	}
}
