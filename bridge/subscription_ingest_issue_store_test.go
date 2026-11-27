package bridge

import (
	"errors"
	"testing"
	"time"
)

// Ingest issues are durable console state: they must survive a restart and follow
// a subscription through an ID migration, otherwise a quarantined conversation
// would silently look healthy again after either event.
func TestSubscriptionIngestIssueSurvivesReloadAndMigration(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	issue := SubscriptionIngestIssue{
		Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
		Profile:       "external",
		Message:       crossOrgIngestIssueMessage,
		ExternalOrg:   true,
		LastSeenAt:    now,
		NextAttemptAt: now.Add(crossOrgIngestQuarantineDelay),
	}
	if err := store.NoteSubscriptionIngestIssue("old-sub", issue); err != nil {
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
	restored, ok := reopened.SubscriptionIngestIssue("old-sub")
	if !ok || restored.Kind != issue.Kind || restored.Profile != "external" || !restored.ExternalOrg {
		t.Fatalf("restored issue = %+v, ok=%v", restored, ok)
	}
	if !restored.NextAttemptAt.Equal(issue.NextAttemptAt) {
		t.Fatalf("restored next_attempt_at = %s, want %s", restored.NextAttemptAt, issue.NextAttemptAt)
	}

	if _, err := reopened.MigrateSubscriptionID("old-sub", "new-sub"); err != nil {
		t.Fatal(err)
	}
	migrated, ok := reopened.SubscriptionIngestIssue("new-sub")
	if !ok || migrated.Kind != issue.Kind {
		t.Fatalf("migrated issue = %+v, ok=%v", migrated, ok)
	}
	if _, ok := reopened.SubscriptionIngestIssue("old-sub"); ok {
		t.Fatal("the old subscription id must not keep a row")
	}
	if all := reopened.SubscriptionIngestIssues(); len(all) != 1 {
		t.Fatalf("issues = %+v, want exactly the migrated row", all)
	}
}

// A failed write must leave the in-memory row exactly as it was: the poll loop
// decides quarantine eligibility from this row, so it must never act on state
// that was not durably stored.
func TestSubscriptionIngestIssuePersistFailureRollsBack(t *testing.T) {
	store := newTestStore(t)
	defer store.Close()
	now := time.Now()
	issue := SubscriptionIngestIssue{
		Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
		LastSeenAt:    now,
		NextAttemptAt: now.Add(crossOrgIngestQuarantineDelay),
	}

	// A brand-new row that cannot be stored must not linger in memory.
	store.SetFaultPersist(func() error { return errors.New("disk full") })
	if err := store.NoteSubscriptionIngestIssue("sub", issue); err == nil {
		t.Fatal("want the persist failure reported")
	}
	if _, ok := store.SubscriptionIngestIssue("sub"); ok {
		t.Fatal("a row that failed to persist must not stay in memory")
	}

	store.SetFaultPersist(nil)
	if err := store.NoteSubscriptionIngestIssue("sub", issue); err != nil {
		t.Fatal(err)
	}
	stored, _ := store.SubscriptionIngestIssue("sub")

	// An update that cannot be stored must keep the previous row.
	store.SetFaultPersist(func() error { return errors.New("disk full") })
	later := issue
	later.LastSeenAt = now.Add(time.Hour)
	if err := store.NoteSubscriptionIngestIssue("sub", later); err == nil {
		t.Fatal("want the persist failure reported")
	}
	kept, _ := store.SubscriptionIngestIssue("sub")
	if !kept.LastSeenAt.Equal(stored.LastSeenAt) || kept.Failures != stored.Failures {
		t.Fatalf("row = %+v, want the previous %+v", kept, stored)
	}

	// A resolve that cannot be stored must leave the subscription quarantined.
	if err := store.ResolveSubscriptionIngestIssue("sub", now.Add(time.Hour)); err == nil {
		t.Fatal("want the persist failure reported")
	}
	if resolved, _ := store.SubscriptionIngestIssue("sub"); !resolved.Active() {
		t.Fatalf("row = %+v, want it still active", resolved)
	}

	store.SetFaultPersist(nil)
	// A zero timestamp falls back to now so the row always records when it
	// recovered.
	if err := store.ResolveSubscriptionIngestIssue("sub", time.Time{}); err != nil {
		t.Fatal(err)
	}
	resolved, _ := store.SubscriptionIngestIssue("sub")
	if resolved.Active() || resolved.ResolvedAt == nil || resolved.ResolvedAt.IsZero() {
		t.Fatalf("row = %+v, want a resolved row with a timestamp", resolved)
	}
}

// The store is the last line of defence for state hygiene: rows with no
// subscription or no classification carry no information and must be rejected
// rather than persisted as noise.
func TestNoteSubscriptionIngestIssueRejectsIncompleteRows(t *testing.T) {
	store := newTestStore(t)
	defer store.Close()
	now := time.Now()
	if err := store.NoteSubscriptionIngestIssue("  ", SubscriptionIngestIssue{Kind: SubscriptionIngestIssueCrossOrgUnauthorized, LastSeenAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.NoteSubscriptionIngestIssue("sub", SubscriptionIngestIssue{LastSeenAt: now}); err != nil {
		t.Fatal(err)
	}
	if issues := store.SubscriptionIngestIssues(); len(issues) != 0 {
		t.Fatalf("issues = %+v, want none", issues)
	}
	if err := store.ResolveSubscriptionIngestIssue(" ", now); err != nil {
		t.Fatal(err)
	}
	if err := store.ResolveSubscriptionIngestIssue("unknown-sub", now); err != nil {
		t.Fatal(err)
	}
}

// FirstSeenAt answers "how long has this conversation been blocked", so it must
// only be inherited while the previous row is still active. A zero LastSeenAt
// still yields a usable FirstSeenAt.
func TestNoteSubscriptionIngestIssueScopesCountersToOneBlockedStretch(t *testing.T) {
	store := newTestStore(t)
	defer store.Close()
	start := time.Now().Add(-time.Hour)
	note := func(at time.Time) SubscriptionIngestIssue {
		t.Helper()
		if err := store.NoteSubscriptionIngestIssue("sub", SubscriptionIngestIssue{
			Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
			ExternalOrg:   true,
			LastSeenAt:    at,
			NextAttemptAt: at.Add(crossOrgIngestQuarantineDelay),
		}); err != nil {
			t.Fatal(err)
		}
		issue, _ := store.SubscriptionIngestIssue("sub")
		return issue
	}

	first := note(start)
	if first.Failures != 1 || !first.FirstSeenAt.Equal(start) {
		t.Fatalf("first = %+v; want failures=1 and first_seen_at=%s", first, start)
	}
	second := note(start.Add(10 * time.Minute))
	if second.Failures != 2 || !second.FirstSeenAt.Equal(start) {
		t.Fatalf("second = %+v; want failures=2 and the original first_seen_at", second)
	}

	if err := store.ResolveSubscriptionIngestIssue("sub", start.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	restart := start.Add(30 * time.Minute)
	third := note(restart)
	if third.Failures != 1 {
		t.Fatalf("failures = %d after a recovery; want the counter to restart", third.Failures)
	}
	if !third.FirstSeenAt.Equal(restart) {
		t.Fatalf("first_seen_at = %s, want the new stretch %s", third.FirstSeenAt, restart)
	}
	if !third.ExternalOrg || third.ResolvedAt != nil {
		t.Fatalf("issue = %+v; want an active external-org row", third)
	}

	// A different kind starts its own stretch, and the external-org marker learned
	// earlier is not forgotten.
	if err := store.NoteSubscriptionIngestIssue("sub", SubscriptionIngestIssue{Kind: "other_kind", LastSeenAt: time.Time{}}); err != nil {
		t.Fatal(err)
	}
	other, _ := store.SubscriptionIngestIssue("sub")
	if other.Failures != 1 || !other.ExternalOrg {
		t.Fatalf("issue = %+v; want failures=1 with a sticky external-org marker", other)
	}
	if !other.FirstSeenAt.IsZero() && !other.FirstSeenAt.Equal(other.LastSeenAt) {
		t.Fatalf("first_seen_at = %s, want it derived from last_seen_at", other.FirstSeenAt)
	}
}

// A continuation whose previous row has a zero FirstSeenAt (only reachable from a
// hand-written row) must still accumulate Failures: it is the same unbroken
// stretch, so the count must not silently reset to 1. FirstSeenAt is filled from
// the current observation.
func TestNoteSubscriptionIngestIssueContinuationWithZeroFirstSeen(t *testing.T) {
	store := newTestStore(t)
	defer store.Close()
	now := time.Now()
	// Seed a hand-written active row with a zero FirstSeenAt but a non-zero
	// LastSeenAt would normally derive FirstSeenAt; force the zero case directly.
	store.mu.Lock()
	store.state.SubscriptionIngestIssues = map[string]SubscriptionIngestIssue{
		"sub": {Kind: SubscriptionIngestIssueCrossOrgUnauthorized, Failures: 3},
	}
	store.mu.Unlock()

	if err := store.NoteSubscriptionIngestIssue("sub", SubscriptionIngestIssue{
		Kind:          SubscriptionIngestIssueCrossOrgUnauthorized,
		LastSeenAt:    now,
		NextAttemptAt: now.Add(crossOrgIngestQuarantineDelay),
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := store.SubscriptionIngestIssue("sub")
	if got.Failures != 4 {
		t.Fatalf("failures = %d, want 4: a continuation must accumulate even with a zero previous first_seen_at", got.Failures)
	}
	if !got.FirstSeenAt.Equal(now) {
		t.Fatalf("first_seen_at = %s, want it filled from the current observation %s", got.FirstSeenAt, now)
	}
}
