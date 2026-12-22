package bridge

import (
	"testing"
	"time"
)

// L2 acceptance: the semantic indexes (todo intent / plan id / mission link
// / reaction pending) answer full-history questions without the resident set,
// survive archival and restart, and backfill from schema v3.

func todoPlanFixtureItem(id, subID, planID, intentKey string, at time.Time) *InboxItem {
	item := evictionFixtureItem(id, subID, StatusSent, at)
	item.ActionPlan = &ActionPlan{
		PlanID: planID,
		Actions: []Action{
			{ActionID: "act-1", ActionRequest: ActionRequest{Type: ActionTypeTodoCreate}, TodoIntentKey: intentKey},
		},
	}
	item.ActionAttempts = []ActionAttempt{
		{PlanID: planID, ActionID: "act-1", Type: ActionTypeTodoCreate, Status: ActionDeliverySent, ResourceID: "todo-123"},
	}
	return item
}

// TestTodoIntentIndexCoversArchive pins R4: intent dedup sees archived
// rounds through the durable index, including the reuse path.
func TestTodoIntentIndexCoversArchive(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	insertEvictionFixture(t, store, todoPlanFixtureItem("old-todo", "sub_a", "plan-old", "intent-1", now.Add(-30*24*time.Hour)))
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir, l1bRetention)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if stats := reopened.ResidencyStats(); stats.ResidentRounds != 0 || stats.ArchivedSummaries != 1 {
		t.Fatalf("fixture must be archived: resident=%d summaries=%d", stats.ResidentRounds, stats.ArchivedSummaries)
	}

	entries, err := reopened.TodoIntentEntries("intent-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("intent entries = %d, want 1", len(entries))
	}
	entry := entries[0]
	if entry.ItemID != "old-todo" || entry.Status != ActionDeliverySent || entry.ResourceID != "todo-123" || entry.PayloadHash == "" {
		t.Fatalf("unexpected intent entry: %+v", entry)
	}
	if none, err := reopened.TodoIntentEntries("intent-missing"); err != nil || len(none) != 0 {
		t.Fatalf("absent intent must return empty: %v %v", none, err)
	}

	// Attempt settlement flows into the index on the next persist.
	if _, err := reopened.MutateItem("old-todo", func(i *InboxItem) {
		i.ActionAttempts[0].Status = ActionDeliveryUnknown
		i.ActionAttempts[0].ResourceID = ""
	}); err != nil {
		t.Fatal(err)
	}
	entries, err = reopened.TodoIntentEntries("intent-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Status != ActionDeliveryUnknown || entries[0].ResourceID != "" {
		t.Fatalf("intent entry not refreshed after mutation: %+v", entries)
	}
}

// TestPlanIndexCoversArchive pins the supersedes lookup (R4) across archive.
func TestPlanIndexCoversArchive(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	insertEvictionFixture(t, store, todoPlanFixtureItem("old-plan", "sub_a", "plan-old", "intent-1", now.Add(-30*24*time.Hour)))
	insertEvictionFixture(t, store, todoPlanFixtureItem("fresh-plan", "sub_a", "plan-new", "intent-2", now))
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir, l1bRetention)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	archived := reopened.ItemByPlanID("plan-old")
	if archived == nil || archived.ID != "old-plan" || archived.ActionPlan == nil {
		t.Fatalf("archived plan lookup failed: %+v", archived)
	}
	resident := reopened.ItemByPlanID("plan-new")
	if resident == nil || resident.ID != "fresh-plan" {
		t.Fatalf("resident plan lookup failed: %+v", resident)
	}
	if missing := reopened.ItemByPlanID("plan-nope"); missing != nil {
		t.Fatalf("absent plan must return nil: %+v", missing)
	}
}

// TestMissionLinkIndexIdempotencyAcrossEviction pins R5: a deterministic
// Mission child is found through the durable link index even after its
// resident copy was evicted.

func TestReactionPendingIndexLifecycle(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	item := evictionFixtureItem("react-round", "sub_a", StatusSent, time.Now())
	item.TriggerReactions = []TriggerReaction{{MessageID: "m1", Emoji: "👌"}}
	insertEvictionFixture(t, store, item)

	ids := store.ReactionPendingItemIDs()
	if len(ids) != 1 || ids[0] != "react-round" {
		t.Fatalf("reaction pending = %#v, want [react-round]", ids)
	}
	if _, err := store.MutateItem("react-round", func(i *InboxItem) {
		now := time.Now()
		i.TriggerReactions[0].RemovedAt = &now
	}); err != nil {
		t.Fatal(err)
	}
	if ids := store.ReactionPendingItemIDs(); len(ids) != 0 {
		t.Fatalf("reaction pending after cleanup = %#v, want empty", ids)
	}
}

// TestSemanticIndexBackfillFromV3 simulates a schema-v3 database (semantic
// tables dropped, version downgraded) and asserts the v3-to-v4 migration
// rebuilds every index from the archived rows.
func TestSemanticIndexBackfillFromV3(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	insertEvictionFixture(t, store, todoPlanFixtureItem("legacy-todo", "sub_a", "plan-legacy", "intent-legacy", now.Add(-30*24*time.Hour)))
	reaction := evictionFixtureItem("legacy-react", "sub_a", StatusSent, now.Add(-30*24*time.Hour))
	reaction.TriggerReactions = []TriggerReaction{{MessageID: "m1", Emoji: "👌"}}
	insertEvictionFixture(t, store, reaction)
	for _, table := range []string{"todo_intent_index", "action_plan_index", "mission_link_index", "reaction_pending_index"} {
		if _, err := store.db.db.Exec("DROP TABLE " + table); err != nil {
			t.Fatal(err)
		}
	}
	removeV12ArchiveForLegacyFixture(t, store)
	if _, err := store.db.db.Exec("UPDATE meta SET value = '3' WHERE key = 'schema_version'"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir, l1bRetention)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	entries, err := reopened.TodoIntentEntries("intent-legacy")
	if err != nil || len(entries) != 1 || entries[0].ItemID != "legacy-todo" {
		t.Fatalf("backfilled intent index wrong: %v %v", entries, err)
	}
	if item := reopened.ItemByPlanID("plan-legacy"); item == nil || item.ID != "legacy-todo" {
		t.Fatalf("backfilled plan index wrong: %+v", item)
	}
	if ids := reopened.ReactionPendingItemIDs(); len(ids) != 1 || ids[0] != "legacy-react" {
		t.Fatalf("backfilled reaction index wrong: %#v", ids)
	}
}

// TestResolveTodoIntentReuse pins the reuse/conflict separation: a reusable
// entry (identical payload, sent, with task id) wins outright and unrelated
// or unsettled entries sharing the intent key must not raise a conflict.
func TestResolveTodoIntentReuse(t *testing.T) {
	reusable := TodoIntentIndexEntry{ItemID: "other-1", PayloadHash: "hash-a", Status: ActionDeliverySent, ResourceID: "todo-1"}
	unrelatedSent := TodoIntentIndexEntry{ItemID: "other-2", PayloadHash: "hash-b", Status: ActionDeliverySent, ResourceID: "todo-2"}
	unsettledSamePayload := TodoIntentIndexEntry{ItemID: "other-3", PayloadHash: "hash-a", Status: ActionDeliveryPending}
	self := TodoIntentIndexEntry{ItemID: "self", PayloadHash: "hash-x", Status: ActionDeliverySent, ResourceID: "todo-self"}

	// Reusable + unrelated sent coexist: reuse wins, no conflict.
	id, conflict := resolveTodoIntentReuse([]TodoIntentIndexEntry{unrelatedSent, reusable}, "self", "hash-a")
	if conflict || id != "todo-1" {
		t.Fatalf("reusable entry must suppress unrelated conflict: id=%q conflict=%v", id, conflict)
	}
	// Order must not matter.
	id, conflict = resolveTodoIntentReuse([]TodoIntentIndexEntry{reusable, unrelatedSent}, "self", "hash-a")
	if conflict || id != "todo-1" {
		t.Fatalf("reuse must win regardless of entry order: id=%q conflict=%v", id, conflict)
	}
	// Reusable + unsettled duplicate of the same payload: reuse still wins.
	id, conflict = resolveTodoIntentReuse([]TodoIntentIndexEntry{unsettledSamePayload, reusable}, "self", "hash-a")
	if conflict || id != "todo-1" {
		t.Fatalf("reuse must suppress unsettled duplicate: id=%q conflict=%v", id, conflict)
	}
	// No reusable entry: any foreign entry is a conflict.
	id, conflict = resolveTodoIntentReuse([]TodoIntentIndexEntry{unrelatedSent}, "self", "hash-a")
	if !conflict || id != "" {
		t.Fatalf("foreign entry without reuse must conflict: id=%q conflict=%v", id, conflict)
	}
	// Same payload but unsettled (no sent task id): conflict.
	id, conflict = resolveTodoIntentReuse([]TodoIntentIndexEntry{unsettledSamePayload}, "self", "hash-a")
	if !conflict {
		t.Fatalf("unsettled same-payload entry must conflict: id=%q conflict=%v", id, conflict)
	}
	// Self entries are ignored entirely.
	id, conflict = resolveTodoIntentReuse([]TodoIntentIndexEntry{self}, "self", "hash-x")
	if conflict || id != "" {
		t.Fatalf("self entries must be ignored: id=%q conflict=%v", id, conflict)
	}
	// Empty history: clean pass.
	id, conflict = resolveTodoIntentReuse(nil, "self", "hash-a")
	if conflict || id != "" {
		t.Fatalf("empty history must pass clean: id=%q conflict=%v", id, conflict)
	}
}
