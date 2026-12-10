package bridge

import (
	"testing"
	"time"
)

func residencyFixtureStore(t *testing.T, dir string) *Store {
	t.Helper()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func seedResidencyFixture(t *testing.T, store *Store, now time.Time) {
	t.Helper()
	insertEvictionFixture(t, store, evictionFixtureItem("open-queued", "sub_a", StatusQueued, now))
	insertEvictionFixture(t, store, evictionFixtureItem("done-sent", "sub_a", StatusSent, now.Add(-time.Hour)))
}

// Read-path classification: each accessor records its purpose tag and the
// status classes of the rounds it returned.
func TestResidencyStatsCountsReadPurposes(t *testing.T) {
	store := residencyFixtureStore(t, t.TempDir())
	defer store.Close()
	seedResidencyFixture(t, store, time.Now())

	store.ListInboxFor(InboxReadPurposeRecovery)
	store.ListInboxForSubscriptionFor("sub_a", InboxReadPurposeGuard)
	store.MessageInInbox("sub_a", "msg-open-queued")
	store.ItemSnapshot("open-queued")
	store.LastActiveAtBySubscription()

	stats := store.ResidencyStats()
	want := map[string]int64{
		InboxReadPurposeRecovery:  1,
		InboxReadPurposeGuard:     1,
		InboxReadPurposeDedup:     1,
		InboxReadPurposePoint:     1,
		InboxReadPurposeAggregate: 1,
	}
	for purpose, count := range want {
		if stats.ReadsByPurpose[purpose] != count {
			t.Fatalf("reads_by_purpose[%s] = %d, want %d", purpose, stats.ReadsByPurpose[purpose], count)
		}
	}
	// Both list reads saw one open and one terminal round.
	if stats.RoundsReadOpen != 2 || stats.RoundsReadTerminal != 2 {
		t.Fatalf("rounds read open/terminal = %d/%d, want 2/2", stats.RoundsReadOpen, stats.RoundsReadTerminal)
	}
	if stats.ResidentRounds != 2 {
		t.Fatalf("resident_rounds = %d, want 2", stats.ResidentRounds)
	}
}

// Footprint estimate tracks inserts, mutations and eviction.
func TestResidencyStatsEstimatesBytes(t *testing.T) {
	store := residencyFixtureStore(t, t.TempDir())
	defer store.Close()
	now := time.Now()
	seedResidencyFixture(t, store, now)

	stats := store.ResidencyStats()
	if stats.EstimatedBytes <= 0 {
		t.Fatalf("estimated_resident_bytes = %d, want > 0", stats.EstimatedBytes)
	}
	before := stats.EstimatedBytes

	if _, err := store.MutateItem("open-queued", func(i *InboxItem) {
		i.Error = "grow the payload a little to change the serialized size"
	}); err != nil {
		t.Fatal(err)
	}
	if stats = store.ResidencyStats(); stats.EstimatedBytes <= before {
		t.Fatalf("estimated bytes did not grow after mutation: %d <= %d", stats.EstimatedBytes, before)
	}

	evicted, err := store.EvictTerminalInbox(now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 1 {
		t.Fatalf("evicted = %d, want 1", evicted)
	}
	stats = store.ResidencyStats()
	if stats.Evictions != 1 {
		t.Fatalf("terminal_evictions = %d, want 1", stats.Evictions)
	}
	if stats.ResidentRounds != 1 || stats.EstimatedBytes <= 0 {
		t.Fatalf("after eviction resident/bytes = %d/%d, want 1/>0", stats.ResidentRounds, stats.EstimatedBytes)
	}
	if stats.EstimatedBytes >= before {
		t.Fatalf("estimated bytes did not shrink after eviction: %d >= %d", stats.EstimatedBytes, before)
	}
}

// Cold archive reads and rehydrations are counted separately: a point read of
// an evicted round stays transient, a mutation pulls it back into memory.
func TestResidencyStatsCountsColdReadsAndRehydrations(t *testing.T) {
	store := residencyFixtureStore(t, t.TempDir())
	defer store.Close()
	now := time.Now()
	seedResidencyFixture(t, store, now)
	if _, err := store.EvictTerminalInbox(now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if item := store.ItemSnapshot("done-sent"); item == nil {
		t.Fatal("evicted round must still be readable through ItemSnapshot")
	}
	stats := store.ResidencyStats()
	if stats.ArchivedReads != 1 {
		t.Fatalf("archived_point_reads = %d, want 1", stats.ArchivedReads)
	}
	if stats.Rehydrations != 0 {
		t.Fatalf("cold_rehydrations = %d, want 0 before mutation", stats.Rehydrations)
	}
	if stats.ResidentRounds != 1 {
		t.Fatalf("transient archive read must not re-resident the round; resident = %d", stats.ResidentRounds)
	}

	if _, err := store.MutateItem("done-sent", func(i *InboxItem) { i.Error = "rehydrated" }); err != nil {
		t.Fatal(err)
	}
	stats = store.ResidencyStats()
	if stats.Rehydrations != 1 {
		t.Fatalf("cold_rehydrations = %d, want 1 after mutation", stats.Rehydrations)
	}
	if stats.ResidentRounds != 2 {
		t.Fatalf("resident = %d, want 2 after rehydration", stats.ResidentRounds)
	}
}

// Startup row count survives a reopen and seeds the footprint estimate.
func TestResidencyStatsStartupRowsLoaded(t *testing.T) {
	dir := t.TempDir()
	store := residencyFixtureStore(t, dir)
	seedResidencyFixture(t, store, time.Now())
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := residencyFixtureStore(t, dir)
	defer reopened.Close()
	stats := reopened.ResidencyStats()
	if stats.StartupRowsLoaded != 2 {
		t.Fatalf("startup_rows_loaded = %d, want 2", stats.StartupRowsLoaded)
	}
	if stats.ResidentRounds != 2 || stats.EstimatedBytes <= 0 {
		t.Fatalf("reopened resident/bytes = %d/%d, want 2/>0", stats.ResidentRounds, stats.EstimatedBytes)
	}
}
