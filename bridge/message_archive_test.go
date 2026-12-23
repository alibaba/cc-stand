package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func closeArchiveTestResource(t *testing.T, resource io.Closer) {
	t.Helper()
	if err := resource.Close(); err != nil {
		t.Errorf("close archive test resource: %v", err)
	}
}

func TestMessageArchiveRetainsHistoryAndSequence(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, s)
	rows := make([]platformapi.Message, 5012)
	for i := range rows {
		rows[i] = platformapi.Message{ID: fmt.Sprintf("m%d", i), CreateTimeUnixMilli: 100 + int64(i), Content: "archived"}
	}
	n, err := s.PersistMessages("a", rows, 5111)
	if err != nil || n != len(rows) {
		t.Fatalf("append %d: %v", n, err)
	}
	if got := s.LoadMessages("a", 101, 0, 1); len(got) != 1 || got[0].ID != "m0" {
		t.Fatalf("oldest row missing beyond 5000, got %d", len(got))
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, reopened)
	n, err = reopened.PersistMessages("a", append(rows[:1:1], platformapi.Message{ID: "late", CreateTimeUnixMilli: 50}), 100)
	if err != nil || n != 1 || reopened.SyncCursor("a") != 5111 {
		t.Fatalf("reopen %d: %v", n, err)
	}
	batch, _, err := reopened.LoadMessagesAfterSequence("a", uint64(len(rows)), 1)
	if err != nil || len(batch) != 1 || batch[0].Message.ID != "late" {
		t.Fatalf("late message: n=%d err=%v", len(batch), err)
	}
	if !reopened.LastMessageTime("a").Equal(time.UnixMilli(5111)) {
		t.Fatal("late input changed the latest timeline entry")
	}
}

func TestMessageArchivePromotionRequiresConfigCommit(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	s := e.store
	rows := fenceConversation().Messages
	if _, err := s.PersistMessages(sub.ID, rows, 17); err != nil {
		t.Fatal(err)
	}
	fail := errors.New("synthetic disk error")
	mutate := func(cfg *dingconfig.Config) error { cfg.Subscriptions[0].Source.Profile = "confirmed"; return nil }
	if err := e.commitConfigIncrementPersisted(mutate, func(*dingconfig.Config) error { return fail }); !errors.Is(err, fail) {
		t.Fatalf("save did not fail at persistence boundary: %v", err)
	}
	if !s.HasMessages(sub.ID) || e.Config().Subscriptions[0].Source.Profile != "" {
		t.Fatal("invalid publication after failed save")
	}
	// Force a failure after the config saver succeeds. The persisted config
	// must be restored. A retry after removing the fault must be possible.
	if _, err := s.db.db.Exec("CREATE TRIGGER fail_rebind BEFORE UPDATE OF source_key ON message_streams BEGIN SELECT RAISE(ABORT,'synthetic archive error'); END"); err != nil {
		t.Fatal(err)
	}
	var disk *dingconfig.Config
	err := e.commitConfigIncrementPersisted(mutate, func(c *dingconfig.Config) error { disk = c.Clone(); return nil })
	if err == nil || disk == nil || disk.Subscriptions[0].Source.Profile != "" || !s.HasMessages(sub.ID) {
		t.Fatal("failed promotion diverged from persisted configuration")
	}
	if _, err := s.db.db.Exec("DROP TRIGGER fail_rebind"); err != nil {
		t.Fatal(err)
	}
	if err := e.commitConfigIncrementPersisted(mutate, func(c *dingconfig.Config) error { disk = c.Clone(); return nil }); err != nil {
		t.Fatal(err)
	}
	if disk.Subscriptions[0].Source.Profile != "confirmed" || !s.HasMessages(sub.ID) || s.SyncCursor(sub.ID) != 17 {
		t.Fatal("learned profile dropped the original archive")
	}
}

func TestMessageArchiveCleanupOnlyCurrentAccount(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	s := e.store
	original := e.Config()
	other := original.Clone()
	other.Subscriptions[0].Source.Profile = "other"
	for _, cfg := range []*dingconfig.Config{original, other} {
		s.publishArchiveSources(cfg)
		if _, err := s.PersistMessages(sub.ID, []platformapi.Message{{ID: "same", Content: cfg.Subscriptions[0].Source.Profile, CreateTimeUnixMilli: 100}}, 101); err != nil {
			t.Fatal(err)
		}
	}
	job := SubscriptionCleanupJob{SubscriptionID: sub.ID, Cutoff: time.UnixMilli(200), Categories: []string{SubscriptionCleanupMessages}}
	if err := s.cleanupDatabase(job, false, false); err != nil {
		t.Fatal(err)
	}
	if s.HasMessages(sub.ID) {
		t.Fatal("active account not cleaned")
	}
	s.publishArchiveSources(original)
	if !s.HasMessages(sub.ID) {
		t.Fatal("cleanup deleted another account's retired archive")
	}
}

func TestMessageArchiveDuplicateEnrichesOnlyMatchedMedia(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	s := e.store
	a := platformapi.Message{ID: "m", Content: "base", CreateTimeUnixMilli: 100, Attachments: []platformapi.Attachment{{Kind: "image", ResourceID: "known"}}}
	if n, err := s.PersistMessages(sub.ID, []platformapi.Message{a}, 0); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	dup := a
	dup.Attachments = []platformapi.Attachment{{Kind: "image", ResourceID: "unknown", LocalPath: "wrong"}, {Kind: "image", ResourceID: "known", LocalPath: "resolved"}}
	if n, err := s.PersistMessages(sub.ID, []platformapi.Message{dup}, 100); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	dup.Content = "stale"
	dup.CreateTimeUnixMilli = 55
	if _, err := s.PersistMessages(sub.ID, []platformapi.Message{dup}, 0); err != nil {
		t.Fatal(err)
	}
	rows, high, err := s.LoadMessagesAfterSequence(sub.ID, 0, 10)
	if err != nil || high != 1 || len(rows) != 1 {
		t.Fatal("duplicate changed sequence", err)
	}
	m := rows[0].Message
	if m.Content != "base" || m.CreateTimeUnixMilli != 100 || len(m.Attachments) != 1 || m.Attachments[0].LocalPath != "resolved" {
		t.Fatal("attachment was lost or overwrote existing content")
	}
}

func TestMessageArchiveAtomicInitCheckpoint(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	s := e.store
	if _, err := s.db.db.Exec("CREATE TRIGGER fail_init BEFORE UPDATE OF init_cursor ON message_bindings BEGIN SELECT RAISE(ABORT,'failed init'); END"); err != nil {
		t.Fatal(err)
	}
	page := fenceConversation().Messages
	if _, err := s.persistInitPage(t.Context(), sub.ID, page, &MemoryInitCursor{NextSince: "next"}); err == nil {
		t.Fatal("checkpoint write failure was ignored")
	}
	if s.HasMessages(sub.ID) || s.InitCursor(sub.ID) != nil {
		t.Fatal("init and archive committed separately")
	}
}

func TestMessageArchivePromotionResumesFromSavedRoute(t *testing.T) {
	for _, saved := range []bool{true, false} {
		e, sub := fenceFixtureEngine(t)
		original := e.Config()
		current := original.Clone()
		current.Subscriptions[0].Source.Profile = "confirmed"
		if _, err := e.store.PersistMessages(sub.ID, fenceConversation().Messages, 987); err != nil {
			t.Fatal(err)
		}
		journal, err := json.Marshal(learnedSources(original, current, false))
		if err != nil {
			t.Fatal(err)
		}
		if err = e.store.writeLearnedSources(original, journal); err != nil {
			t.Fatal(err)
		}
		if err = e.store.Close(); err != nil {
			t.Fatal(err)
		}
		cfg := original
		if saved {
			cfg = current
		}
		s, err := NewStoreWithSubscriptionCleanup(cfg.Runtime.DataDir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer closeArchiveTestResource(t, s)
		if !s.HasMessages(sub.ID) || s.SyncCursor(sub.ID) != 987 {
			t.Fatalf("interrupted binding lost messages, saved=%t", saved)
		}
		if _, ok, err := s.db.metaGet(learnedSourceJournal); err != nil || ok {
			t.Fatalf("journal not consumed: %v", err)
		}
	}
}

func TestMessageArchiveOneStreamIndependentBindings(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	alias := sub
	alias.ID = "another-subscription"
	alias.Name = "another display name"
	alias.Source.ConversationID = sub.Source.Target
	cfg := e.Config()
	cfg.Subscriptions = append(cfg.Subscriptions, alias)
	s := e.store
	s.publishArchiveSources(cfg)
	msg := fenceConversation().Messages[0]
	page := liveMessagePage{archive: []platformapi.Message{msg}, sync: 402, inputs: []profileIngestMessage{{message: msg}}}
	if n, err := s.PersistMessages(sub.ID, page.archive, 301); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if !s.HasMessages(alias.ID) || s.SyncCursor(alias.ID) != 0 {
		t.Fatal("same platform identity either lost its archive or inherited another subscription's checkpoint")
	}
	for _, id := range []string{alias.ID, sub.ID} {
		result, err := s.commitLivePage(t.Context(), id, page, s.EventInbox(), true)
		if err != nil || result.added != 0 || len(result.events) != 1 {
			t.Fatalf("admit via %q added=%d events=%d err=%v", id, result.added, len(result.events), err)
		}
		if id == alias.ID && s.SyncCursor(sub.ID) != 301 {
			t.Fatal("shared sync cursor")
		}
	}
	var streams, rows, receipts int
	if err := s.db.db.QueryRow("SELECT (SELECT count(*) FROM message_streams),(SELECT count(*) FROM messages),(SELECT count(*) FROM im_receipts)").Scan(&streams, &rows, &receipts); err != nil || streams != 1 || rows != 1 || receipts != 2 {
		t.Fatalf("streams=%d rows=%d receipts=%d err=%v", streams, rows, receipts, err)
	}
	if err := s.cleanupDatabase(SubscriptionCleanupJob{SubscriptionID: alias.ID, Cutoff: time.Now(), Categories: []string{SubscriptionCleanupMessages}}, false, false); err == nil || !s.HasMessages(sub.ID) {
		t.Fatal("one alias erased another live binding")
	}
	if _, err := s.MigrateSubscriptionID(alias.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	if !s.HasMessages("renamed") || !s.HasMessages(sub.ID) || s.HasMessages(alias.ID) {
		t.Fatal("alias rename lost the platform stream")
	}
}

func TestMessageArchiveLegacyConflictingBindingsBlockPublication(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	alias := sub
	alias.ID = "same-platform-source"
	cfg := e.Config()
	cfg.Subscriptions = append(cfg.Subscriptions, alias)
	dir := t.TempDir()
	cfg.Runtime.DataDir = dir
	writeLegacyArchive(t, dir, sub.ID, legacyArchive())
	writeLegacyArchive(t, dir, alias.ID, legacyArchive())
	if s, err := NewStoreWithSubscriptionCleanup(dir, cfg); err == nil {
		closeArchiveTestResource(t, s)
		t.Fatal("independent legacy sequence spaces silently combined")
	}
}

func TestMessageArchiveCutoffFollowsStreamAcrossNewSubscription(t *testing.T) {
	e, sub := fenceFixtureEngine(t)
	original := e.Config()
	s := e.store
	msg := platformapi.Message{ID: "old-input", CreateTimeUnixMilli: 99}
	if _, err := s.PersistMessages(sub.ID, []platformapi.Message{msg}, 100); err != nil {
		t.Fatal(err)
	}
	job := SubscriptionCleanupJob{SubscriptionID: sub.ID, Cutoff: time.UnixMilli(100), Categories: []string{SubscriptionCleanupMessages}}
	if err := s.cleanupDatabase(job, false, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	alias := original.Clone()
	alias.Subscriptions[0].ID = "new-binding"
	reopened, err := NewStoreWithSubscriptionCleanup(original.Runtime.DataDir, alias)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, reopened)
	if reopened.SubscriptionCleanupAllowsMessage("new-binding", msg) {
		t.Fatal("new binding lifted the deletion watermark")
	}
	r, err := reopened.commitLivePage(t.Context(), "new-binding", liveMessagePage{archive: []platformapi.Message{msg}, inputs: []profileIngestMessage{{message: msg}}}, reopened.EventInbox(), true)
	if err != nil || r.added != 0 || len(r.events) != 0 || reopened.HasMessages("new-binding") {
		t.Fatal("a deleted message was reimported", err)
	}
}

func TestMessageArchiveUnresolvedDirectCannotInheritAnotherRoute(t *testing.T) {
	dir := t.TempDir()
	a := blankDirectSubscription("a", "display")
	b := blankDirectSubscription("b", "same target")
	cfg := &dingconfig.Config{Subscriptions: []dingconfig.SubscriptionConfig{a, b}}
	cfg.Runtime.DataDir = dir
	s, err := NewStoreWithSubscriptionCleanup(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, s)
	for _, sub := range cfg.Subscriptions {
		if n, err := s.PersistMessages(sub.ID, []platformapi.Message{{ID: "id", Content: sub.ID, CreateTimeUnixMilli: 100}}, 100); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}
	for _, sub := range cfg.Subscriptions {
		if m := s.LoadMessages(sub.ID, 0, 0, 10); len(m) != 1 || m[0].Content != sub.ID || s.LastMessageTime(sub.ID).UnixMilli() != 100 {
			t.Fatal("unconfirmed sources shared history")
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// A manual YAML change has no evidence from discovery. It cannot
	// implicitly acquire the old account when the process restarts.
	cfg.Subscriptions[0].Source.Profile = "different"
	cfg.Subscriptions[0].Source.Target = "different-peer"
	reopened, err := NewStoreWithSubscriptionCleanup(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeArchiveTestResource(t, reopened)
	if reopened.HasMessages("a") || !reopened.HasMessages("b") {
		t.Fatal("unverified route inherited another account's history")
	}
}
