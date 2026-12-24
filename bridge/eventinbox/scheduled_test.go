package eventinbox

import (
	"errors"
	"testing"
	"time"
)

func cancelEventForTest(in *Inbox, id int64) (bool, error) {
	db, release, err := in.conn()
	if err != nil {
		return false, err
	}
	defer release()
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	ok, err := CancelScheduledTx(tx, id, in.now())
	if err != nil {
		return false, err
	}
	return ok, tx.Commit()
}

func TestScheduledDeliverySurvivesPruneAndChecksIdentity(t *testing.T) {
	in := newTestInbox(t)
	start := time.Unix(1_800_000_000, 0)
	in.SetClockForTest(func() time.Time { return start })
	due := start.Add(48 * time.Hour)
	ev := Event{Source: "source", Kind: "wake", SourceKey: "first", Scope: "s", RequestHash: "hash", NotBeforeMS: due.UnixMilli(), Payload: []byte(`{"data":1}`)}
	first, created, err := in.Put(ev, PutOnce)
	if err != nil || !created || first.Status != StatusScheduled {
		t.Fatalf("scheduled=%v, created=%v, err=%v", first.Status, created, err)
	}
	if list, err := in.Unfinished(); err != nil || len(list) != 0 {
		t.Fatalf("future event included in recovery: %v, %v", list, err)
	}
	if _, expired, err := in.Prune(time.Time{}, due.Add(-time.Hour)); err != nil || expired != 0 {
		t.Fatalf("early expiry: %d, %v", expired, err)
	}
	if ids, err := in.ReleaseDue(due.Add(-time.Millisecond), time.Hour, 1); err != nil || len(ids) != 0 {
		t.Fatalf("early release %v: %v", ids, err)
	}
	if ids, err := in.ReleaseDue(due, time.Hour, 1); err != nil || len(ids) != 1 || ids[0] != first.ID {
		t.Fatalf("release %v: %v", ids, err)
	}
	if cancelled, err := cancelEventForTest(in, first.ID); err != nil || cancelled {
		t.Fatalf("cancel after release: %v, %v", cancelled, err)
	}
	if _, expired, err := in.Prune(time.Time{}, due.Add(-time.Hour)); err != nil || expired != 0 {
		t.Fatalf("newly pending event expired: %v, %v", expired, err)
	}
	if ok, err := in.Mark(first.ID, StatusDone, "accepted", ""); err != nil || !ok {
		t.Fatalf("completion = %v, %v", ok, err)
	}
	again, created, err := in.Put(ev, PutOnce)
	if err != nil || created || again.Status != StatusDone || len(again.Payload) != 0 || again.RequestHash != "hash" {
		t.Fatalf("repeat = %+v, %v, %v", again, created, err)
	}
	ev.RequestHash = "conflict"
	if _, _, err := in.Put(ev, PutOnce); !errors.Is(err, ErrConflict) {
		t.Fatalf("reused key error = %v", err)
	}
}

func TestScheduledCancelAndExpire(t *testing.T) {
	in := newTestInbox(t)
	due := time.Now().Add(time.Hour)
	put := func(key string) Event {
		t.Helper()
		v, _, err := in.Put(Event{Source: "s", Kind: "k", SourceKey: key, NotBeforeMS: due.UnixMilli(), Payload: []byte(`"secret"`)}, PutOnce)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	a, b := put("a"), put("b")
	if ok, err := cancelEventForTest(in, a.ID); err != nil || !ok {
		t.Fatalf("cancel=%v, error=%v", ok, err)
	}
	if ids, err := in.ReleaseDue(due.Add(7*time.Hour), 6*time.Hour, 10); err != nil || len(ids) != 0 {
		t.Fatalf("stale delivery=%v, %v", ids, err)
	}
	for id, want := range map[int64]Status{a.ID: StatusCancelled, b.ID: StatusFailed} {
		if ev, ok, err := in.Get(id); err != nil || !ok || ev.Status != want || len(ev.Payload) != 0 {
			t.Fatalf("terminal event %d: %s, %v", id, ev.Status, err)
		}
	}
}
