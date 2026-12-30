package eventinbox

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// newTestInbox 在临时目录里建一个只有 events 表的库；连接和状态库一样只开一个，用一把锁借出。
func newTestInbox(t *testing.T) *Inbox {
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
	if err := CreateSchemaTx(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	return New(func() (*sql.DB, func(), error) {
		mu.Lock()
		return db, mu.Unlock, nil
	})
}

func TestPutRequiresSourceAndKind(t *testing.T) {
	in := newTestInbox(t)
	if _, _, err := in.Put(Event{Kind: "message"}, PutOnce); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing source: err = %v", err)
	}
	if _, _, err := in.Put(Event{Source: "im"}, PutOnce); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing kind: err = %v", err)
	}
}

func TestPutOnceKeepsTheFirstRow(t *testing.T) {
	in := newTestInbox(t)
	first, created, err := in.Put(Event{Source: "cron", Kind: "proactive", SourceKey: "job-1@09:00", Scope: "sub_a", Payload: []byte(`{"n":1}`)}, PutOnce)
	if err != nil || !created || first.Status != StatusPending || first.ID == 0 {
		t.Fatalf("first put = %+v created=%v err=%v", first, created, err)
	}
	if _, err := in.Mark(first.ID, StatusDone, "round-1", ""); err != nil {
		t.Fatal(err)
	}
	again, created, err := in.Put(Event{Source: "cron", Kind: "proactive", SourceKey: "job-1@09:00", Scope: "sub_a", Payload: []byte(`{"n":2}`)}, PutOnce)
	if err != nil || created {
		t.Fatalf("duplicate put created=%v err=%v", created, err)
	}
	// 已有的那一行原样返回；它已经结束，内容不再保留。
	if again.ID != first.ID || again.Status != StatusDone || again.Outcome != "round-1" || len(again.Payload) != 0 {
		t.Fatalf("duplicate put returned %+v, want the stored row without its payload", again)
	}
}

func TestPutAgainResetsTheRow(t *testing.T) {
	in := newTestInbox(t)
	first, _, err := in.Put(Event{Source: "im", Kind: "message", SourceKey: "sub_a\x00m1", Scope: "sub_a", Payload: []byte(`{"v":1}`)}, PutAgain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.Mark(first.ID, StatusDone, "round-1", ""); err != nil {
		t.Fatal(err)
	}
	again, created, err := in.Put(Event{Source: "im", Kind: "message", SourceKey: "sub_a\x00m1", Scope: "sub_a", Payload: []byte(`{"v":2}`)}, PutAgain)
	if err != nil || !created {
		t.Fatalf("redelivery created=%v err=%v", created, err)
	}
	if again.ID != first.ID || again.Status != StatusPending || again.Outcome != "" || string(again.Payload) != `{"v":2}` {
		t.Fatalf("redelivery returned %+v, want the same row back in pending with the new payload", again)
	}
	stored, found, err := in.Get(first.ID)
	if err != nil || !found || stored.Status != StatusPending || string(stored.Payload) != `{"v":2}` {
		t.Fatalf("stored row = %+v found=%v err=%v", stored, found, err)
	}
}

func TestEmptySourceKeyNeverDeduplicates(t *testing.T) {
	in := newTestInbox(t)
	a, createdA, err := in.Put(Event{Source: "console", Kind: "instruction", Scope: "sub_a"}, PutOnce)
	if err != nil {
		t.Fatal(err)
	}
	b, createdB, err := in.Put(Event{Source: "console", Kind: "instruction", Scope: "sub_a"}, PutOnce)
	if err != nil {
		t.Fatal(err)
	}
	if !createdA || !createdB || a.ID == b.ID || a.SourceKey == "" || a.SourceKey == b.SourceKey {
		t.Fatalf("two keyless puts = %+v / %+v", a, b)
	}
}

func TestMarkDoesNotReopenFinishedRows(t *testing.T) {
	in := newTestInbox(t)
	ev, _, err := in.Put(Event{Source: "im", Kind: "message", SourceKey: "k", Scope: "s"}, PutOnce)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := in.Mark(ev.ID, StatusHeld, "", ""); err != nil || !ok {
		t.Fatalf("pending -> held ok=%v err=%v", ok, err)
	}
	if ok, err := in.Mark(ev.ID, StatusFailed, "", "boom"); err != nil || !ok {
		t.Fatalf("held -> failed ok=%v err=%v", ok, err)
	}
	if ok, err := in.Mark(ev.ID, StatusDone, "late", ""); err != nil || ok {
		t.Fatalf("failed -> done ok=%v err=%v, want no change", ok, err)
	}
	stored, _, _ := in.Get(ev.ID)
	if stored.Status != StatusFailed || stored.Error != "boom" {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestUnfinishedListsPendingAndHeldInOrder(t *testing.T) {
	in := newTestInbox(t)
	var ids []int64
	for _, key := range []string{"a", "b", "c", "d"} {
		ev, _, err := in.Put(Event{Source: "im", Kind: "message", SourceKey: key, Scope: "s"}, PutOnce)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, ev.ID)
	}
	_, _ = in.Mark(ids[1], StatusHeld, "", "")
	_, _ = in.Mark(ids[2], StatusDone, "", "")
	_, _ = in.Mark(ids[3], StatusFailed, "", "x")
	unfinished, err := in.Unfinished()
	if err != nil {
		t.Fatal(err)
	}
	if len(unfinished) != 2 || unfinished[0].ID != ids[0] || unfinished[1].ID != ids[1] || unfinished[1].Status != StatusHeld {
		t.Fatalf("unfinished = %+v", unfinished)
	}
	counts, err := in.Counts()
	if err != nil || counts[StatusPending] != 1 || counts[StatusHeld] != 1 || counts[StatusDone] != 1 || counts[StatusFailed] != 1 {
		t.Fatalf("counts = %v err=%v", counts, err)
	}
}

func TestSettleFinishesOnlyUnfinishedRowsOfTheSource(t *testing.T) {
	in := newTestInbox(t)
	held, _, _ := in.Put(Event{Source: "im", Kind: "message", SourceKey: "k1", Scope: "s", Payload: []byte(`{"text":"正文"}`)}, PutOnce)
	_, _ = in.Mark(held.ID, StatusHeld, "", "")
	if got, _, _ := in.Get(held.ID); string(got.Payload) != `{"text":"正文"}` {
		t.Fatalf("a held row must keep its payload for redelivery: %+v", got)
	}
	failed, _, _ := in.Put(Event{Source: "im", Kind: "message", SourceKey: "k2", Scope: "s"}, PutOnce)
	_, _ = in.Mark(failed.ID, StatusFailed, "", "x")
	other, _, _ := in.Put(Event{Source: "console", Kind: "instruction", SourceKey: "k1", Scope: "s"}, PutOnce)

	n, err := in.Settle("im", []string{"k1", "k2", "missing", ""}, "round-9")
	if err != nil || n != 1 {
		t.Fatalf("settled %d rows, err=%v; want 1", n, err)
	}
	if got, _, _ := in.Get(held.ID); got.Status != StatusDone || got.Outcome != "round-9" || len(got.Payload) != 0 {
		t.Fatalf("held row = %+v", got)
	}
	if got, _, _ := in.Get(failed.ID); got.Status != StatusFailed {
		t.Fatalf("failed row = %+v", got)
	}
	if got, _, _ := in.Get(other.ID); got.Status != StatusPending {
		t.Fatalf("row of another source = %+v", got)
	}
}

func TestPruneExpiresStaleAndDeletesOldFinished(t *testing.T) {
	in := newTestInbox(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	clock := now.Add(-10 * time.Hour)
	in.SetClockForTest(func() time.Time { return clock })
	staleHeld, _, _ := in.Put(Event{Source: "im", Kind: "message", SourceKey: "old-held", Scope: "s"}, PutOnce)
	_, _ = in.Mark(staleHeld.ID, StatusHeld, "", "")
	oldDone, _, _ := in.Put(Event{Source: "im", Kind: "message", SourceKey: "old-done", Scope: "s"}, PutOnce)
	_, _ = in.Mark(oldDone.ID, StatusDone, "", "")
	clock = now.Add(-time.Hour)
	fresh, _, _ := in.Put(Event{Source: "im", Kind: "message", SourceKey: "fresh", Scope: "s"}, PutOnce)
	clock = now

	deleted, expired, err := in.Prune(now.Add(-8*time.Hour), now.Add(-6*time.Hour))
	if err != nil || deleted != 1 || expired != 1 {
		t.Fatalf("prune deleted=%d expired=%d err=%v; want 1 and 1", deleted, expired, err)
	}
	if _, found, _ := in.Get(oldDone.ID); found {
		t.Fatal("old finished row survived")
	}
	if got, _, _ := in.Get(staleHeld.ID); got.Status != StatusFailed || got.Error == "" {
		t.Fatalf("stale held row = %+v, want expired", got)
	}
	if got, _, _ := in.Get(fresh.ID); got.Status != StatusPending {
		t.Fatalf("fresh row = %+v", got)
	}
}

func TestDeleteScopeRemovesEveryRowOfTheScope(t *testing.T) {
	in := newTestInbox(t)
	_, _, _ = in.Put(Event{Source: "im", Kind: "message", SourceKey: "a1", Scope: "sub_a"}, PutOnce)
	_, _, _ = in.Put(Event{Source: "console", Kind: "instruction", Scope: "sub_a"}, PutOnce)
	keep, _, _ := in.Put(Event{Source: "im", Kind: "message", SourceKey: "b1", Scope: "sub_b"}, PutOnce)
	n, err := in.DeleteScope("sub_a")
	if err != nil || n != 2 {
		t.Fatalf("deleted %d err=%v", n, err)
	}
	if _, found, _ := in.Get(keep.ID); !found {
		t.Fatal("row of another scope was deleted")
	}
	if n, err := in.DeleteScope(" "); err != nil || n != 0 {
		t.Fatalf("empty scope deleted %d err=%v", n, err)
	}
}

func TestPutTxOwnedByCallerAndMigrationRollback(t *testing.T) {
	in := newTestInbox(t)
	db, unlock, err := in.conn()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	ev := Event{Source: "im", Kind: "message", Scope: "old", SourceKey: "old-001", Payload: []byte(`{"synthetic":true}`)}
	if _, created, err := in.PutTx(t.Context(), tx, ev, PutOnce); err != nil || !created {
		t.Fatal("failed to stage", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	unlock()
	if rows, err := in.Unfinished(); err != nil || len(rows) != 0 {
		t.Fatal("event survived caller rollback", err)
	}
	db, unlock, err = in.conn()
	if err != nil {
		t.Fatal(err)
	}
	tx, err = db.Begin()
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	for i := range 130 {
		ev.SourceKey = fmt.Sprintf("key-%d", i)
		if _, created, err := in.PutTx(t.Context(), tx, ev, PutOnce); err != nil || !created {
			t.Fatal("failed to stage", err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx, err = db.Begin()
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	failure := errors.New("synthetic abort")
	seen := 0
	err = MigrateSourceTx(tx, "im", "old", func(ev *Event) error {
		seen++
		ev.Scope = "new"
		if seen == 130 {
			return failure
		}
		return nil
	})
	if !errors.Is(err, failure) || seen != 130 {
		t.Fatal("migration forgot the final batch", err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	unlock()
	rows, err := in.Unfinished()
	if err != nil || len(rows) != 130 {
		t.Fatal(len(rows), err)
	}
	for _, row := range rows {
		if row.Scope != "old" {
			t.Fatal("migration was not transactional")
		}
	}
}
