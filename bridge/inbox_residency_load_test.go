package bridge

import (
	"fmt"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// L1b acceptance: startup load narrowing. Terminal rounds older than the
// retention load as summaries only; the resident set must not scale with
// archive size, while dedup coverage and on-demand rehydration stay intact.

const l1bRetention = 7 * 24 * time.Hour

func seedNarrowedArchiveFixture(t *testing.T, store *Store, now time.Time, archivedCount int) {
	t.Helper()
	for i := 0; i < archivedCount; i++ {
		item := evictionFixtureItem(fmt.Sprintf("archived-%03d", i), "sub_archived", StatusSent, now.Add(-30*24*time.Hour))
		item.Revision = 3
		insertEvictionFixture(t, store, item)
	}
	insertEvictionFixture(t, store, evictionFixtureItem("open-queued", "sub_active", StatusQueued, now))
	insertEvictionFixture(t, store, evictionFixtureItem("open-draft", "sub_active", StatusDraft, now.Add(-time.Hour)))
	insertEvictionFixture(t, store, evictionFixtureItem("open-failed", "sub_active", StatusFailed, now.Add(-2*time.Hour)))
	insertEvictionFixture(t, store, evictionFixtureItem("recent-sent", "sub_active", StatusSent, now.Add(-time.Hour)))
	insertEvictionFixture(t, store, evictionFixtureItem("recent-ignored", "sub_active", StatusIgnored, now.Add(-2*time.Hour)))
}

// TestNarrowedStartupLoadBoundsResidentSet is the core acceptance: a large
// archived history must not grow the resident set; dedup stays full-history;
// archived rounds remain readable and mutable through rehydration.
func TestNarrowedStartupLoadBoundsResidentSet(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	const archivedCount = 400

	seed := func() *Store {
		store, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	store := seed()
	seedNarrowedArchiveFixture(t, store, now, archivedCount)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir, l1bRetention)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	stats := reopened.ResidencyStats()
	// 3 open + 2 recent terminal; the 400 old terminal rounds are summaries.
	if stats.ResidentRounds != 5 {
		t.Fatalf("resident_rounds = %d, want 5 (must not scale with archive)", stats.ResidentRounds)
	}
	if stats.ArchivedSummaries != archivedCount {
		t.Fatalf("archived_summaries = %d, want %d", stats.ArchivedSummaries, archivedCount)
	}
	if stats.StartupRowsLoaded != archivedCount+5 {
		t.Fatalf("startup_rows_loaded = %d, want %d", stats.StartupRowsLoaded, archivedCount+5)
	}

	// R1 acceptance: every historical message ID stays deduplicated.
	for i := 0; i < archivedCount; i += 37 {
		msgID := fmt.Sprintf("msg-archived-%03d", i)
		if !reopened.MessageInInbox("sub_archived", msgID) {
			t.Fatalf("MessageInInbox(%q) = false after narrowed load", msgID)
		}
	}
	if !reopened.MessageInInbox("sub_active", "msg-open-queued") {
		t.Fatal("resident round message lost from dedup")
	}

	// Archived rounds stay visible through the merged listing, absent from
	// the resident listing.
	resident := map[string]bool{}
	for _, item := range reopened.ListInbox() {
		resident[item.ID] = true
	}
	if resident["archived-000"] {
		t.Fatal("archived round leaked into resident listing")
	}
	if merged := reopened.ListInboxIncludingArchived(); len(merged) != archivedCount+5 {
		t.Fatalf("merged listing = %d items, want %d", len(merged), archivedCount+5)
	}

	// Point reads rehydrate transparently from the archive.
	item := reopened.ItemSnapshot("archived-000")
	if item == nil || item.Status != StatusSent || item.Revision != 3 {
		t.Fatalf("archived round unreadable after narrowed load: %+v", item)
	}

	// Mutations on archived rounds rehydrate under the normal CAS path and
	// preserve the persisted revision.
	updated, err := reopened.MutateItem("archived-001", func(i *InboxItem) { i.Error = "rehydrated" })
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != 3 || updated.Error != "rehydrated" {
		t.Fatalf("rehydrated mutation lost state: revision=%d error=%q", updated.Revision, updated.Error)
	}
	stats = reopened.ResidencyStats()
	if stats.Rehydrations != 1 {
		t.Fatalf("cold_rehydrations = %d, want 1", stats.Rehydrations)
	}
	if stats.ResidentRounds != 6 {
		t.Fatalf("resident_rounds after rehydration = %d, want 6", stats.ResidentRounds)
	}

	// InsertItem must not overwrite an archived (summary-only) row.
	if inserted, err := reopened.InsertItem(evictionFixtureItem("archived-002", "sub_archived", StatusSent, now)); err != nil || inserted {
		t.Fatalf("insert over archived row: inserted=%v err=%v", inserted, err)
	}
}

// TestNarrowedStartupKeepsWorkingSetResident pins the residency exceptions:
// unsettled delivery attempts, Mission-linked rounds and pending reaction
// cleanup stay resident regardless of age.
func TestNarrowedStartupKeepsWorkingSetResident(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := now.Add(-30 * 24 * time.Hour)

	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	uncertain := evictionFixtureItem("old-uncertain", "sub_a", StatusSent, old)
	uncertain.ActionAttempts = []ActionAttempt{{ActionID: "a1", Status: ActionDeliveryUnknown}}
	insertEvictionFixture(t, store, uncertain)

	missionLinked := evictionFixtureItem("old-mission", "sub_a", StatusSent, old)
	missionLinked.MissionLink = &MissionLink{MissionID: "mission-1"}
	insertEvictionFixture(t, store, missionLinked)

	reactionPending := evictionFixtureItem("old-reaction", "sub_a", StatusSent, old)
	reactionPending.TriggerReactions = []TriggerReaction{{MessageID: "m1", Emoji: "👌"}}
	insertEvictionFixture(t, store, reactionPending)

	insertEvictionFixture(t, store, evictionFixtureItem("old-plain", "sub_a", StatusSent, old))
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir, l1bRetention)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	resident := map[string]bool{}
	for _, item := range reopened.ListInbox() {
		resident[item.ID] = true
	}
	for _, id := range []string{"old-uncertain", "old-mission", "old-reaction"} {
		if !resident[id] {
			t.Fatalf("working-set round %s must stay resident", id)
		}
	}
	if resident["old-plain"] {
		t.Fatal("plain aged terminal round must load as summary only")
	}
	if stats := reopened.ResidencyStats(); stats.ArchivedSummaries != 1 {
		t.Fatalf("archived_summaries = %d, want 1", stats.ArchivedSummaries)
	}
}

// TestNarrowedStartupAggregatesUseSummaries checks that aggregate readers
// still see subscriptions whose rounds are all archived.
func TestNarrowedStartupAggregatesUseSummaries(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	directSend := evictionFixtureItem("old-direct", "sub_direct", StatusSent, now.Add(-8*24*time.Hour))
	directSend.Direct = true
	sentAt := now.Add(-8 * 24 * time.Hour)
	directSend.SentAt = &sentAt
	directSend.Message = platformapi.Message{ID: "msg-old-direct", Content: "direct"}
	insertEvictionFixture(t, store, directSend)
	insertEvictionFixture(t, store, evictionFixtureItem("open-here", "sub_active", StatusQueued, now))
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir, l1bRetention)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	lastActive := reopened.LastActiveAtBySubscription()
	if lastActive["sub_direct"].IsZero() {
		t.Fatal("archived-only subscription lost from last-active aggregate")
	}
	if !reopened.HasDirectSendSince("sub_direct", now.Add(-9*24*time.Hour)) {
		t.Fatal("archived direct send invisible to HasDirectSendSince")
	}
	if reopened.HasDirectSendSince("sub_direct", now.Add(-time.Hour)) {
		t.Fatal("HasDirectSendSince matched a direct send outside the window")
	}
}

// TestFullLoadWithoutRetention keeps the legacy behavior for callers that do
// not pass a retention (tests, tooling): everything resident, no summaries.
func TestFullLoadWithoutRetention(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	seedNarrowedArchiveFixture(t, store, now, 20)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	stats := reopened.ResidencyStats()
	if stats.ResidentRounds != 25 || stats.ArchivedSummaries != 0 {
		t.Fatalf("full load resident/summaries = %d/%d, want 25/0", stats.ResidentRounds, stats.ArchivedSummaries)
	}
}
