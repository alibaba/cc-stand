package bridge

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// These tests pin the durable dedup index contract (schema v3,
// round_message_ids): every message that ever entered a persisted round
// stays queryable for its subscription forever — eviction, message-set
// mutation and narrowed startup loads must never drop coverage
// (docs/inbox-residency-design.md, invariant 1).

func probeItem(id, subID, msgID string) *InboxItem {
	return &InboxItem{
		ID:             id,
		Revision:       1,
		SubscriptionID: subID,
		Subscription:   "probe " + subID,
		Status:         StatusSent,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
		Message: platformapi.Message{
			ID:             msgID,
			ConversationID: "cid-" + subID,
			Sender:         "probe-sender",
			Content:        "probe content",
		},
		Source:     dingconfig.SourceConfig{Type: "group", Target: "cid-" + subID, ConversationID: "cid-" + subID},
		Mode:       dingconfig.ModeTranslatePrivate,
		SendPolicy: dingconfig.SendPolicyApproval,
	}
}

func checkDedup(t *testing.T, s *Store, label, subID, msgID string, want bool) {
	t.Helper()
	if got := s.MessageInInbox(subID, msgID); got != want {
		t.Fatalf("%s: MessageInInbox(%q, %q) = %v, want %v", label, subID, msgID, got, want)
	}
}

// TestDedupIndexCoversMutationPaths exercises every inbox mutation path and
// asserts the durable index registers new identities, remaps subscription
// moves, and never loses historical coverage.
func TestDedupIndexCoversMutationPaths(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// InsertItem
	if _, err := store.InsertItem(probeItem("r1", "sub-a", "m1")); err != nil {
		t.Fatal(err)
	}
	checkDedup(t, store, "after insert", "sub-a", "m1", true)
	checkDedup(t, store, "after insert other sub", "sub-b", "m1", false)
	checkDedup(t, store, "after insert other msg", "sub-a", "mX", false)

	// Duplicate InsertItem is a no-op.
	if inserted, err := store.InsertItem(probeItem("r1", "sub-a", "m1")); err != nil || inserted {
		t.Fatalf("duplicate insert: inserted=%v err=%v", inserted, err)
	}
	checkDedup(t, store, "after duplicate insert", "sub-a", "m1", true)

	// UpsertItem with a multi-message item.
	multi := probeItem("r2", "sub-a", "m2")
	multi.Messages = []platformapi.Message{{ID: "m2"}, {ID: "m3"}}
	if err := store.UpsertItem(multi); err != nil {
		t.Fatal(err)
	}
	checkDedup(t, store, "after upsert m2", "sub-a", "m2", true)
	checkDedup(t, store, "after upsert m3", "sub-a", "m3", true)

	// MutateItem changing the message set: new IDs become queryable and old
	// IDs stay queryable — dedup coverage is monotonic.
	if _, err := store.MutateItem("r2", func(i *InboxItem) {
		i.Messages = []platformapi.Message{{ID: "m4"}}
	}); err != nil {
		t.Fatal(err)
	}
	checkDedup(t, store, "after mutate m4", "sub-a", "m4", true)
	checkDedup(t, store, "historical m2 kept", "sub-a", "m2", true)
	checkDedup(t, store, "historical m3 kept", "sub-a", "m3", true)

	// MutateItem changing subscription remaps the index ownership.
	if _, err := store.MutateItem("r1", func(i *InboxItem) {
		i.SubscriptionID = "sub-b"
	}); err != nil {
		t.Fatal(err)
	}
	checkDedup(t, store, "after sub move old", "sub-a", "m1", false)
	checkDedup(t, store, "after sub move new", "sub-b", "m1", true)

	// Persist failure must not leak uncommitted identities (fault before tx).
	store.SetFaultPersist(func() error { return errors.New("fault") })
	if _, err := store.MutateItem("r2", func(i *InboxItem) {
		i.Messages = []platformapi.Message{{ID: "m5"}}
	}); err == nil {
		t.Fatal("expected fault error")
	}
	checkDedup(t, store, "after failed mutate m5 absent", "sub-a", "m5", false)
	if err := store.UpsertItem(probeItem("r3", "sub-a", "m6")); err == nil {
		t.Fatal("expected fault error on upsert")
	}
	checkDedup(t, store, "after failed upsert m6 absent", "sub-a", "m6", false)
	if _, err := store.InsertItem(probeItem("r4", "sub-a", "m7")); err == nil {
		t.Fatal("expected fault error on insert")
	}
	checkDedup(t, store, "after failed insert m7 absent", "sub-a", "m7", false)
	store.SetFaultPersist(nil)

	// MutateItemAndInsert: primary mutation plus related inserts in one commit.
	related := probeItem("r5", "sub-a", "m8")
	if _, _, err := store.MutateItemAndInsert("r2", []*InboxItem{related}, func(i *InboxItem) bool {
		i.Messages = []platformapi.Message{{ID: "m9"}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	checkDedup(t, store, "after mutate+insert m9", "sub-a", "m9", true)
	checkDedup(t, store, "after mutate+insert m8", "sub-a", "m8", true)

	// MutateItemAndInsert failure rolls back both.
	store.SetFaultPersist(func() error { return errors.New("fault") })
	if _, _, err := store.MutateItemAndInsert("r2", []*InboxItem{probeItem("r6", "sub-a", "m10")}, func(i *InboxItem) bool {
		i.Messages = []platformapi.Message{{ID: "m11"}}
		return true
	}); err == nil {
		t.Fatal("expected fault error")
	}
	checkDedup(t, store, "after failed mutate+insert m11 absent", "sub-a", "m11", false)
	checkDedup(t, store, "after failed mutate+insert m10 absent", "sub-a", "m10", false)
	store.SetFaultPersist(nil)

	// MutateItemAndRelated: primary plus related mutation in one commit.
	if _, _, err := store.MutateItemAndRelated("r2", []string{"r5"}, nil, func(primary *InboxItem, related map[string]*InboxItem) bool {
		primary.Messages = []platformapi.Message{{ID: "m12"}}
		related["r5"].Messages = []platformapi.Message{{ID: "m13"}}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	checkDedup(t, store, "after mutate+related m12", "sub-a", "m12", true)
	checkDedup(t, store, "after mutate+related m13", "sub-a", "m13", true)

	// MigrateSubscriptionID moves index ownership for in-state rounds.
	stats, err := store.MigrateSubscriptionID("sub-a", "sub-c")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Migrated == 0 {
		t.Fatal("expected migration to move items")
	}
	checkDedup(t, store, "after migrate m12", "sub-c", "m12", true)
	checkDedup(t, store, "after migrate old sub", "sub-a", "m12", false)

	// AdoptOrphanItems re-parents index ownership.
	stats, err = store.AdoptOrphanItems(map[string]bool{"sub-d": true}, func(src dingconfig.SourceConfig) string { return "sub-d" })
	if err != nil {
		t.Fatal(err)
	}
	if stats.Migrated == 0 {
		t.Fatal("expected orphan adoption")
	}
	checkDedup(t, store, "after adopt m12", "sub-d", "m12", true)
	checkDedup(t, store, "after adopt old sub", "sub-c", "m12", false)

	// Reopen: the index is durable; no rebuild needed.
	dir := store.dataDir
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store2, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	checkDedup(t, store2, "after reopen m12", "sub-d", "m12", true)
	checkDedup(t, store2, "after reopen m1", "sub-d", "m1", true)
	checkDedup(t, store2, "after reopen absent", "sub-d", "mX", false)
}

// TestDedupIndexBatchQuery covers the ingest-batch point lookup: one query
// answers the whole batch, unknown and empty IDs stay absent.
func TestDedupIndexBatchQuery(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	multi := probeItem("batch-round", "sub-a", "b1")
	multi.Messages = []platformapi.Message{{ID: "b1"}, {ID: "b2"}, {ID: ""}}
	if err := store.UpsertItem(multi); err != nil {
		t.Fatal(err)
	}

	found := store.MessagesInInbox("sub-a", []string{"b1", "b2", "b3", ""})
	if !found["b1"] || !found["b2"] {
		t.Fatalf("batch lookup missed indexed ids: %#v", found)
	}
	if found["b3"] || found[""] {
		t.Fatalf("batch lookup reported absent ids: %#v", found)
	}
	if other := store.MessagesInInbox("sub-b", []string{"b1", "b2"}); len(other) != 0 {
		t.Fatalf("batch lookup crossed subscriptions: %#v", other)
	}
	if empty := store.MessagesInInbox("sub-a", nil); len(empty) != 0 {
		t.Fatalf("empty batch must return empty result: %#v", empty)
	}
}

// TestDedupIndexSurvivesEviction is the R1 acceptance at runtime: evicting a
// terminal round from memory must not remove its message identities from the
// queryable range, including across a restart.
func TestDedupIndexSurvivesEviction(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	insertEvictionFixture(t, store, evictionFixtureItem("old-sent", "sub_a", StatusSent, now.Add(-10*24*time.Hour)))
	checkDedup(t, store, "before eviction", "sub_a", "msg-old-sent", true)
	evicted, err := store.EvictTerminalInbox(now.Add(-7 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 1 {
		t.Fatalf("evicted = %d, want 1", evicted)
	}
	checkDedup(t, store, "after eviction", "sub_a", "msg-old-sent", true)

	dir := store.dataDir
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	checkDedup(t, reopened, "after reopen post-eviction", "sub_a", "msg-old-sent", true)
}

// TestDedupIndexBackfillFromV2 simulates a schema-version-2 database (index
// table emptied, version downgraded) and asserts the v2-to-v3 migration
// backfills full historical coverage from the archived inbox rows.
func TestDedupIndexBackfillFromV2(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	multi := probeItem("legacy-round", "sub-a", "legacy-1")
	multi.Messages = []platformapi.Message{{ID: "legacy-1"}, {ID: "legacy-2"}}
	if err := store.UpsertItem(multi); err != nil {
		t.Fatal(err)
	}
	// Downgrade: drop the index contents and reset the version fence.
	if _, err := store.db.db.Exec("DELETE FROM round_message_ids"); err != nil {
		t.Fatal(err)
	}
	removeV12ArchiveForLegacyFixture(t, store)
	if _, err := store.db.db.Exec("UPDATE meta SET value = '2' WHERE key = 'schema_version'"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	checkDedup(t, reopened, "migrated legacy-1", "sub-a", "legacy-1", true)
	checkDedup(t, reopened, "migrated legacy-2", "sub-a", "legacy-2", true)
	checkDedup(t, reopened, "migrated absent", "sub-a", "legacy-x", false)
}

// TestUpsertCallerReuseKeepsDedupConsistent is the regression for the
// caller-reuse ownership bug: the store must own a clone, so mutating the
// caller's pointer after an upsert never leaks un-persisted identities.
func TestUpsertCallerReuseKeepsDedupConsistent(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	item := probeItem("reused", "sub-old", "message-old")
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	// Reuse the same pointer, change identity, upsert again.
	item.SubscriptionID = "sub-new"
	item.Subscription = "sub-new"
	item.Message.ID = "message-new"
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	checkDedup(t, store, "new identity", "sub-new", "message-new", true)
	// Historical coverage is monotonic: the old identity was really ingested
	// once, so it stays deduplicated under its original subscription.
	checkDedup(t, store, "historical identity kept", "sub-old", "message-old", true)
	checkDedup(t, store, "no cross leak", "sub-new", "message-old", false)

	// Mutating the caller's pointer after a successful upsert must not leak
	// into store state or the dedup index.
	item.Message.ID = "message-leaked"
	if store.MessageInInbox("sub-new", "message-leaked") {
		t.Fatal("post-upsert caller mutation leaked into dedup index (store aliased the caller pointer)")
	}
	if got := store.Item("reused"); got == nil || got.Message.ID != "message-new" {
		t.Fatalf("stored item mutated through caller pointer: %+v", got)
	}

	// Reopen keeps both the current and the historical identities.
	dir := store.dataDir
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	checkDedup(t, reopened, "reopen new identity", "sub-new", "message-new", true)
	checkDedup(t, reopened, "reopen never persisted", "sub-new", "message-leaked", false)
}

// TestDedupLookupDoesNotAmplifyWithGrowth asserts the per-message dedup
// lookup stays flat as unrelated inbox history grows (indexed SQLite point
// query, not a scan).
func TestDedupLookupDoesNotAmplifyWithGrowth(t *testing.T) {
	measure := func(inboxCount int) time.Duration {
		store, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		for i := 0; i < inboxCount; i++ {
			subID := fmt.Sprintf("sub-%02d", i%20)
			item := probeItem(fmt.Sprintf("round-%05d", i), subID, fmt.Sprintf("m-%d", i))
			item.ReplyDraft = strings.Repeat("r", 300)
			if err := store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		for i := 0; i < 100; i++ {
			store.MessageInInbox("sub-00", "nonexistent-message")
		}
		return time.Since(start) / 100
	}
	small := measure(100)
	large := measure(4000)
	if large > small*8+200*time.Microsecond {
		t.Fatalf("dedup lookup amplified with state size: small(100)=%v large(4000)=%v", small, large)
	}
	t.Logf("dedup lookup per-call: small(100)=%v large(4000)=%v", small, large)
}
