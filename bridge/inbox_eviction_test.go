package bridge

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func evictionFixtureItem(id, subID string, status InboxStatus, at time.Time) *InboxItem {
	return &InboxItem{
		ID:             id,
		SubscriptionID: subID,
		Status:         status,
		CreatedAt:      at,
		UpdatedAt:      at,
		Revision:       1,
		Message:        platformapi.Message{ID: "msg-" + id, Content: "hello " + id},
	}
}

func insertEvictionFixture(t *testing.T, store *Store, item *InboxItem) {
	t.Helper()
	if ok, err := store.InsertItem(item); err != nil {
		t.Fatalf("insert %s: %v", item.ID, err)
	} else if !ok {
		t.Fatalf("insert %s: already exists", item.ID)
	}
}

func seedEvictionInbox(t *testing.T, store *Store, now time.Time) {
	t.Helper()
	old := now.Add(-10 * 24 * time.Hour)
	insertEvictionFixture(t, store, evictionFixtureItem("old-sent", "sub_a", StatusSent, old))
	insertEvictionFixture(t, store, evictionFixtureItem("old-ignored", "sub_a", StatusIgnored, old))
	insertEvictionFixture(t, store, evictionFixtureItem("old-superseded", "sub_b", StatusSuperseded, old))
	insertEvictionFixture(t, store, evictionFixtureItem("old-draft", "sub_a", StatusDraft, old))
	insertEvictionFixture(t, store, evictionFixtureItem("old-failed", "sub_b", StatusFailed, old))
	insertEvictionFixture(t, store, evictionFixtureItem("recent-sent", "sub_a", StatusSent, now.Add(-time.Hour)))
	insertEvictionFixture(t, store, evictionFixtureItem("recent-draft", "sub_b", StatusDraft, now))
}

func residentIDs(store *Store) map[string]bool {
	ids := map[string]bool{}
	for _, item := range store.ListInbox() {
		ids[item.ID] = true
	}
	return ids
}

// 任务 a：超龄终态条目被逐出，近期条目与非终态条目（无论账龄）保留。
func TestEvictTerminalInboxEvictsOnlyAgedTerminalItems(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	seedEvictionInbox(t, store, now)

	evicted, err := store.EvictTerminalInbox(now.Add(-7 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 3 {
		t.Fatalf("evicted = %d, want 3", evicted)
	}
	resident := residentIDs(store)
	for _, id := range []string{"old-sent", "old-ignored", "old-superseded"} {
		if resident[id] {
			t.Fatalf("aged terminal item %s still resident after eviction", id)
		}
	}
	for _, id := range []string{"old-draft", "old-failed", "recent-sent", "recent-draft"} {
		if !resident[id] {
			t.Fatalf("item %s must stay resident (non-terminal or recent)", id)
		}
	}
	// A second pass finds nothing new.
	evicted, err = store.EvictTerminalInbox(now.Add(-7 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 0 {
		t.Fatalf("second pass evicted = %d, want 0", evicted)
	}
}

// 任务 b：逐出后查询/统计不崩，且已逐出条目可按需回读。
func TestEvictedInboxQueriesStillWork(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	seedEvictionInbox(t, store, now)
	if _, err := store.EvictTerminalInbox(now.Add(-7 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Item / ItemSnapshot read the archived rows back on demand.
	item := store.Item("old-sent")
	if item == nil || item.Status != StatusSent || item.SubscriptionID != "sub_a" {
		t.Fatalf("Item(old-sent) = %+v, want archived round read back", item)
	}
	if snap := store.ItemSnapshot("old-ignored"); snap == nil || snap.Status != StatusIgnored {
		t.Fatalf("ItemSnapshot(old-ignored) = %+v, want archived round read back", snap)
	}
	if store.Item("missing") != nil {
		t.Fatal("Item(missing) must stay nil")
	}

	// Merged listings include archived rounds; resident listings do not.
	merged := store.ListInboxIncludingArchived()
	if len(merged) != 7 {
		t.Fatalf("merged listing = %d items, want 7", len(merged))
	}
	for i := 1; i < len(merged); i++ {
		if merged[i-1].CreatedAt.Before(merged[i].CreatedAt) {
			t.Fatal("merged listing not sorted by CreatedAt desc")
		}
	}
	mergedSub := store.ListInboxForSubscriptionIncludingArchived("sub_a")
	if len(mergedSub) != 4 { // old-sent, old-ignored, old-draft, recent-sent
		t.Fatalf("merged sub_a listing = %d items, want 4", len(mergedSub))
	}
	if got := len(store.ListInbox()); got != 4 {
		t.Fatalf("resident listing = %d items, want 4", got)
	}

	// Aggregate scans over the resident set must not panic or miscount.
	if stats := store.LastActiveAtBySubscription(); len(stats) == 0 {
		t.Fatal("LastActiveAtBySubscription returned no stats after eviction")
	}
	// R1 invariant (docs/inbox-residency-design.md): eviction drops only the
	// in-memory round object; the durable dedup index keeps every historical
	// message ID queryable so ingest can never re-trigger an archived round.
	if !store.MessageInInbox("sub_a", "msg-old-sent") {
		t.Fatal("evicted round must keep its message IDs in the durable dedup index")
	}
	if !store.MessageInInbox("sub_a", "msg-recent-sent") {
		t.Fatal("resident round must stay indexed")
	}
	if store.ChildCountOf("old-sent") != 0 {
		t.Fatal("ChildCountOf must tolerate evicted parents")
	}
}

// 任务 c（数据不丢）：逐出只动内存；full-state 保存与重启后归档行仍在。
func TestEvictionDoesNotLoseArchivedRows(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	seedEvictionInbox(t, store, now)
	if _, err := store.EvictTerminalInbox(now.Add(-7 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Full-state save must upsert resident rows without deleting archived ones.
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := len(reopened.ListInbox()); got != 7 {
		t.Fatalf("reopen sees %d inbox rows, want all 7 (no data loss)", got)
	}
	for _, id := range []string{"old-sent", "old-ignored", "old-superseded"} {
		if reopened.Item(id) == nil {
			t.Fatalf("archived item %s lost after eviction + full-state save", id)
		}
	}
}

// 任务 c（内存代理断言）：驻留条目数随归档下降，且只下降被逐出的部分。
func TestEvictionReducesResidentInboxCount(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	old := now.Add(-30 * 24 * time.Hour)
	for i := 0; i < 50; i++ {
		status := StatusSent
		if i%3 == 0 {
			status = StatusIgnored
		}
		insertEvictionFixture(t, store, evictionFixtureItem(
			"aged-"+string(rune('a'+i%26))+"-"+string(rune('0'+i/26)), "sub_a", status, old))
	}
	for i := 0; i < 5; i++ {
		insertEvictionFixture(t, store, evictionFixtureItem("keep-"+string(rune('a'+i)), "sub_a", StatusSent, now))
	}
	if got := len(store.ListInbox()); got != 55 {
		t.Fatalf("resident count before eviction = %d, want 55", got)
	}

	evicted, err := store.EvictTerminalInbox(now.Add(-7 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 50 {
		t.Fatalf("evicted = %d, want 50", evicted)
	}
	if got := len(store.ListInbox()); got != 5 {
		t.Fatalf("resident count after eviction = %d, want 5", got)
	}
	// The archive still holds everything.
	if got := len(store.ListInboxIncludingArchived()); got != 55 {
		t.Fatalf("merged count after eviction = %d, want 55", got)
	}
}

// 已持久化才可逐：磁盘行缺失的终态条目必须 fail-closed 留在内存。
func TestEvictSkipsTerminalItemWithoutDurableRow(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	old := now.Add(-10 * 24 * time.Hour)
	insertEvictionFixture(t, store, evictionFixtureItem("orphan-terminal", "sub_a", StatusSent, old))
	insertEvictionFixture(t, store, evictionFixtureItem("durable-terminal", "sub_a", StatusSent, old))

	// Simulate a broken persistence invariant behind the store's back.
	tx, err := store.db.beginTx()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.db.deleteInboxItem(tx, "orphan-terminal"); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	evicted, err := store.EvictTerminalInbox(now.Add(-7 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if evicted != 1 {
		t.Fatalf("evicted = %d, want 1 (only the durable row)", evicted)
	}
	resident := residentIDs(store)
	if !resident["orphan-terminal"] {
		t.Fatal("unpersisted terminal item was evicted and would be lost")
	}
	if resident["durable-terminal"] {
		t.Fatal("durable terminal item should have been evicted")
	}
}

// 变更路径透明复水：逐出后的条目仍可被 Mutate* 更新并落盘。
func TestMutateItemRehydratesEvictedRound(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	insertEvictionFixture(t, store, evictionFixtureItem("old-sent", "sub_a", StatusSent, now.Add(-10*24*time.Hour)))
	if _, err := store.EvictTerminalInbox(now.Add(-7 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := len(store.ListInbox()); got != 0 {
		t.Fatalf("resident count = %d, want 0 after eviction", got)
	}

	updated, err := store.MutateItem("old-sent", func(item *InboxItem) {
		item.Error = "rehydrated"
		item.UpdatedAt = now
	})
	if err != nil {
		t.Fatalf("MutateItem on evicted round: %v", err)
	}
	if updated.Error != "rehydrated" {
		t.Fatalf("mutation lost: %+v", updated)
	}
	// Rehydrated and persisted: a fresh store sees the update.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if item := reopened.Item("old-sent"); item == nil || item.Error != "rehydrated" {
		t.Fatalf("reopened item = %+v, want persisted rehydration mutation", item)
	}
}

// Mutate* 对未知条目仍返回 ErrNotExist（归档里也没有时不能误复水）。
func TestMutateItemUnknownIDStillNotExists(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.MutateItem("ghost", func(*InboxItem) {}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("MutateItem(ghost) error = %v, want ErrNotExist", err)
	}
}

// Engine 入口：retention 生效；负值关闭逐出。
func TestEngineEvictArchivedInboxRespectsRetentionConfig(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	seedEvictionInbox(t, store, now)

	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dir}}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	t.Cleanup(func() { drainEngine(engine) })

	if got := engine.EvictArchivedInbox(now); got != 3 {
		t.Fatalf("EvictArchivedInbox = %d, want 3 under default 168h retention", got)
	}

	// Negative retention disables eviction entirely.
	insertEvictionFixture(t, store, evictionFixtureItem("ancient-sent", "sub_a", StatusSent, now.Add(-365*24*time.Hour)))
	cfg.Runtime.InboxTerminalRetention = -1
	if got := engine.EvictArchivedInbox(now); got != 0 {
		t.Fatalf("EvictArchivedInbox with disabled retention = %d, want 0", got)
	}
	if residentIDs(store)["ancient-sent"] != true {
		t.Fatal("disabled retention must keep every round resident")
	}
}
