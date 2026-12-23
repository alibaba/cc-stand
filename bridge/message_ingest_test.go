package bridge

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestIMArchiveHistoryFirstThenLive(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	ctx := t.Context()
	page := fenceConversation()
	msg := page.Messages[0]
	r := HistoryRange{Start: msg.CreateTimeUnixMilli - 2, End: msg.CreateTimeUnixMilli}
	route := historyRoute(e.Config(), sub)
	if err := e.persistHistoryPage(ctx, sub, route, page.Messages, &r); err != nil {
		t.Fatal(err)
	}
	if e.store.Seen(sub.ID, msg.ID) || len(eventCounts(t, e)) != 0 || e.store.SyncCursor(sub.ID) != 0 || e.store.PollCursor(sub.ID).MessageID != "" || e.store.ConversationScanCursor(sub.ID) != 0 {
		t.Fatal("backfill affected live state")
	}
	for _, want := range []int{1, 0} {
		n, err := e.ingestProfileConversationForSubscription(ctx, e.beginPollCycle(), 0, "", e.platformFor(sub.Platform), page, downloadOpts{}, false)
		if err != nil || n != want {
			t.Fatalf("live=%d want %d err=%v", n, want, err)
		}
	}
	if rows := e.store.LoadMessages(sub.ID, 0, 0, 10); len(rows) != 1 {
		t.Fatalf("row count %d", len(rows))
	}
	if got := eventCounts(t, e); got[eventinbox.StatusHeld] != 1 || len(got) != 1 {
		t.Fatalf("unexpected events: %v", got)
	}
	if got := e.store.PollCursor(sub.ID); got.MessageID != msg.ID || !e.store.Seen(sub.ID, msg.ID) {
		t.Fatal("event without progress")
	}
	if len(nonDirectRounds(e)) != 0 {
		t.Fatal("unexpected immediate round")
	}
	// The receipt must continue to suppress ordinary duplicates after the
	// bounded Seen window and diagnostic event log have both expired.
	e.settleMessageEvents(sub.ID, page.Messages, "synthetic")
	if _, _, err := e.store.EventInbox().Prune(time.Now().Add(time.Hour), time.Time{}); err != nil {
		t.Fatal(err)
	}
	e.store.mu.Lock()
	e.store.state.Cursors[sub.ID] = nil
	e.store.mu.Unlock()
	if n, err := e.ingestProfileConversationForSubscription(ctx, e.beginPollCycle(), 0, "", e.platformFor(sub.Platform), page, downloadOpts{}, false); err != nil || n != 0 || len(eventCounts(t, e)) != 0 {
		t.Fatalf("pruned duplicate: n=%d,err=%v", n, err)
	}
	if n, err := e.ingestProfileConversationForSubscription(ctx, e.beginPollCycle(), 0, "", e.platformFor(sub.Platform), page, downloadOpts{}, true); err != nil || n != 1 || !e.store.VerifiedMentionSeen(sub.ID, msg.ID) {
		t.Fatalf("verified mention lost: n=%d,err=%v", n, err)
	}
}

func TestIMArchiveEventAndCursorsRollbackTogether(t *testing.T) {
	for _, table := range []string{"events", "cursors", "kv"} {
		t.Run(table, func(t *testing.T) {
			e, sub := fenceFixtureEngine(t)
			s := e.store
			ctx := t.Context()
			if _, err := s.db.db.Exec("CREATE TRIGGER fail_batch BEFORE INSERT ON " + table + " BEGIN SELECT RAISE(ABORT,'synthetic write failure'); END"); err != nil {
				t.Fatal(err)
			}
			conv := fenceConversation()
			page := liveMessagePage{archive: conv.Messages, sync: conv.Messages[0].CreateTimeUnixMilli, inputs: []profileIngestMessage{{message: conv.Messages[0], verifiedMention: true}}}
			if _, err := s.commitLivePage(ctx, sub.ID, page, s.EventInbox(), true); err == nil {
				t.Fatal("expected abort")
			}
			if s.HasMessages(sub.ID) || s.SyncCursor(sub.ID) != 0 || s.Seen(sub.ID, conv.Messages[0].ID) || s.VerifiedMentionSeen(sub.ID, conv.Messages[0].ID) || s.PollCursor(sub.ID).MessageID != "" || len(eventCounts(t, e)) != 0 {
				t.Fatal("failed transaction leaked")
			}
			if _, err := s.db.db.Exec("DROP TRIGGER fail_batch"); err != nil {
				t.Fatal(err)
			}
			receipt, err := s.commitLivePage(ctx, sub.ID, page, s.EventInbox(), true)
			if err != nil || len(receipt.events) != 1 || receipt.added != 1 {
				t.Fatalf("failed retry: %v", err)
			}
			// Stop between the durable commit and dispatcher delivery.
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(e.cfg.Runtime.DataDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeArchiveTestResource(t, reopened) })
			recovered := NewEngine(e.cfg, reopened)
			recovered.SetBatchWindow(time.Hour)
			if !reopened.HasMessages(sub.ID) || !reopened.Seen(sub.ID, conv.Messages[0].ID) || eventCounts(t, recovered)[eventinbox.StatusPending] != 1 {
				t.Fatal("commit was not durable")
			}
			if recovered.RecoverEvents(ctx) != 1 || eventCounts(t, recovered)[eventinbox.StatusHeld] != 1 {
				t.Fatal("pending input not recovered")
			}
			w := recovered.workerFor(sub)
			w.mu.Lock()
			defer w.mu.Unlock()
			if len(w.pendingMsgs) != 1 {
				t.Fatalf("replay count=%d", len(w.pendingMsgs))
			}
		})
	}
}

func TestIMArchiveNoRebindLeak(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	page := fenceConversation()
	r, err := e.store.commitLivePage(t.Context(), sub.ID, liveMessagePage{archive: page.Messages, inputs: []profileIngestMessage{{message: page.Messages[0]}}}, e.store.EventInbox(), true)
	if err != nil || len(r.events) != 1 {
		t.Fatal("missing event", err)
	}
	changed := e.Config()
	changed.Subscriptions[0].Source.Profile = "different-account"
	e.store.publishArchiveSources(changed)
	if e.store.HasMessages(sub.ID) {
		t.Fatal("new account can see the old archive")
	}
	if n := e.RecoverEvents(t.Context()); n != 1 || len(nonDirectRounds(e)) != 0 || eventCounts(t, e)[eventinbox.StatusDone] != 1 {
		t.Fatal("replayed into a new binding")
	}
	m := platformapi.Message{ID: page.Messages[0].ID, Content: "unrelated", CreateTimeUnixMilli: 1}
	if n, err := e.store.PersistMessages(sub.ID, []platformapi.Message{m}, 0); err != nil || n != 1 {
		t.Fatalf("cross-source collision: %d %v", n, err)
	}
	e.store.publishArchiveSources(e.Config())
	if ms := e.store.LoadMessages(sub.ID, 0, 0, 3); len(ms) != 1 || ms[0].Content != page.Messages[0].Content {
		t.Fatal("old stream overwritten")
	}
}

func TestIMArchiveReadPoolSaturationCannotBlockAdmission(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	s := e.store
	readers := s.db.readDB
	a, err := readers.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, a)
	b, err := readers.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, b)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	before := readers.Stats().WaitCount
	readDone := make(chan error, 1)
	go func() {
		_, _, _, err := s.historySnapshot(ctx, sub.ID, "route", HistoryRange{Start: 1, End: 100}, 10)
		readDone <- err
	}()
	eventuallyProgress(t, func() bool { return readers.Stats().WaitCount > before })
	cancel()
	if err := <-readDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("reader cancellation: %v", err)
	}
	page := fenceConversation()
	done := make(chan error, 1)
	go func() {
		_, err := e.ingestLivePage(t.Context(), sub, liveMessagePage{archive: page.Messages, inputs: []profileIngestMessage{{message: page.Messages[0]}}})
		done <- err
	}()
	select {
	case err = <-done:
		if err != nil || eventCounts(t, e)[eventinbox.StatusHeld] != 1 {
			t.Fatalf("delivery failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		_ = a.Close()
		_ = b.Close()
		<-done
		t.Fatal("real-time admission queued behind exhausted history pool")
	}
}
