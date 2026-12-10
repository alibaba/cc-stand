package bridge

// Migration, durability, fault-injection, and concurrency tests for the
// SQLite persistence backend.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// writeLegacyStateJSON writes a pretty-printed state.json in the pre-SQLite
// format (the current production schema) for migration fixtures.
func writeLegacyStateJSON(t testing.TB, dataDir string, st *State) {
	t.Helper()
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "state.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func migrationFixtureState() *State {
	now := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	sentAt := now.Add(time.Minute)
	return &State{
		Sessions:                map[string]string{"subscription:sub_a:proxy": "sess-1"},
		SessionAgents:           map[string]string{"subscription:sub_a:proxy": "claudecode"},
		PromptHashes:            map[string]string{"subscription:sub_a:proxy": "hash-1"},
		SessionConfigHashes:     map[string]string{"subscription:sub_a:proxy": "config-1"},
		Cursors:                 map[string][]string{"sub_a": {"m1", "m2", "m3"}},
		VerifiedMentions:        map[string][]string{"sub_a": {"vm1"}},
		PollCursors:             map[string]PollCursor{"sub_a": {TimestampUnixMilli: now.UnixMilli(), MessageID: "m3"}},
		ConversationScanCursors: map[string]int64{"sub_a": now.Add(-time.Second).UnixMilli()},
		ProfileIngestCursors:    map[string]int64{"corp": now.UnixMilli()},
		SelfInfo:                &platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open"},
		Inbox: map[string]*InboxItem{
			"round-sent": {
				ID: "round-sent", SubscriptionID: "sub_a", Status: StatusSent,
				CreatedAt: now, UpdatedAt: now, SentAt: &sentAt, Revision: 3,
				Message:    platformapi.Message{ID: "m1", Content: "hello"},
				ReplyDraft: "a reply",
			},
			"round-processing": {
				ID: "round-processing", SubscriptionID: "sub_a", Status: StatusProcessing,
				CreatedAt: now, UpdatedAt: now, Revision: 2,
				Message: platformapi.Message{ID: "m2", Content: "task"},
			},
			"round-sending": {
				ID: "round-sending", SubscriptionID: "sub_a", Status: StatusProcessing,
				CreatedAt: now, UpdatedAt: now, Revision: 1,
				Message: platformapi.Message{ID: "m3", Content: "outbound"},
				ActionPlan: &ActionPlan{
					ItemID: "round-sending", Revision: 1, PlanID: "p1", PlanHash: "hash-1",
					Actions: []Action{{ActionID: "p1-a0", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "outbound"}}},
				},
				ActionAttempts: []ActionAttempt{
					{PlanID: "p1", ActionID: "p1-a0", Type: ActionTypeReply, Status: ActionDeliverySending},
				},
			},
		},
	}
}

func TestMigrationImportsLegacyStateJSON(t *testing.T) {
	dataDir := t.TempDir()
	want := migrationFixtureState()
	writeLegacyStateJSON(t, dataDir, want)

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if got := store.Session("subscription:sub_a:proxy"); got != "" {
		t.Fatalf("session = %q, want rotated Proxy session", got)
	}
	if got := store.SessionWithRuntimeMetadata("subscription:sub_a:proxy", "hash-1", "claudecode", "config-1"); got != "" {
		t.Fatalf("session with runtime metadata = %q, want rotated Proxy session", got)
	}
	if !store.Seen("sub_a", "m2") {
		t.Fatal("cursor m2 not migrated")
	}
	cursor := store.PollCursor("sub_a")
	if cursor.MessageID != "m3" || cursor.TimestampUnixMilli != want.PollCursors["sub_a"].TimestampUnixMilli {
		t.Fatalf("poll cursor = %+v", cursor)
	}
	if got := store.ProfileIngestCursor("corp"); got != want.ProfileIngestCursors["corp"] {
		t.Fatalf("profile ingest cursor = %d", got)
	}
	if got := store.ConversationScanCursor("sub_a"); got != want.ConversationScanCursors["sub_a"] {
		t.Fatalf("conversation scan cursor = %d", got)
	}
	if info := store.SelfInfo(); info == nil || info.UserID != "self-user" {
		t.Fatalf("self info = %+v", info)
	}
	for id, wantItem := range want.Inbox {
		got := store.Item(id)
		if got == nil {
			t.Fatalf("inbox item %q missing after migration", id)
		}
		if got.Status != wantItem.Status || got.Revision != wantItem.Revision || got.SubscriptionID != wantItem.SubscriptionID {
			t.Fatalf("item %q = status %q rev %d, want %q rev %d", id, got.Status, got.Revision, wantItem.Status, wantItem.Revision)
		}
	}
	sending := store.Item("round-sending")
	if len(sending.ActionAttempts) != 1 || sending.ActionAttempts[0].Status != ActionDeliverySending {
		t.Fatalf("sending fence not preserved: %+v", sending.ActionAttempts)
	}

	// Migration marker and backup must exist; original must be untouched.
	if _, migrated, err := store.db.metaGet("migrated"); err != nil {
		t.Fatal(err)
	} else if !migrated {
		t.Fatal("migrated marker missing")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "state.json.pre-sqlite-migration.bak")); err != nil {
		t.Fatalf("immutable backup missing: %v", err)
	}
	original, err := os.ReadFile(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var untouched State
	if err := json.Unmarshal(original, &untouched); err != nil {
		t.Fatalf("original state.json was modified or corrupted: %v", err)
	}
	if len(untouched.Inbox) != len(want.Inbox) {
		t.Fatal("original state.json content changed")
	}
}

func TestMigrationIsIdempotentAndSkippedWhenComplete(t *testing.T) {
	dataDir := t.TempDir()
	writeLegacyStateJSON(t, dataDir, migrationFixtureState())

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	// Mutate after migration; a re-run must not clobber it.
	if err := store.SetSession("subscription:sub_a:proxy", "sess-2"); err != nil {
		t.Fatal(err)
	}
	store.Close()

	store2, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if got := store2.Session("subscription:sub_a:proxy"); got != "sess-2" {
		t.Fatalf("second open re-migrated and clobbered data: session = %q", got)
	}
	if n := len(store2.ListInbox()); n != 3 {
		t.Fatalf("inbox count after reopen = %d, want 3", n)
	}
}

func TestMigrationCorruptStateJSONFailsActionably(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "state.json"), []byte("{not valid json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := NewStore(dataDir)
	if err == nil {
		t.Fatal("NewStore succeeded with corrupt state.json")
	}
	// Original must remain untouched and no migration marker written.
	if _, statErr := os.Stat(filepath.Join(dataDir, "state.json")); statErr != nil {
		t.Fatal("corrupt state.json was removed")
	}
	backend, berr := openSQLiteBackend(dataDir)
	if berr != nil {
		t.Fatal(berr)
	}
	defer backend.close()
	if _, migrated, err := backend.metaGet("migrated"); err != nil {
		t.Fatal(err)
	} else if migrated {
		t.Fatal("migration marker written despite failure")
	}
}

func TestMigrationRetriesWhenNoAuthorityEvidenceExists(t *testing.T) {
	dataDir := t.TempDir()
	writeLegacyStateJSON(t, dataDir, migrationFixtureState())

	// Merely opening the database creates a schema skeleton. Without a backup
	// or authority fence this is still distinguishable from a committed
	// migration, so the legacy import may safely proceed.
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	backend.close()

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("migration with only a schema skeleton failed: %v", err)
	}
	defer store.Close()
	if n := len(store.ListInbox()); n != 3 {
		t.Fatalf("inbox after retry = %d, want 3", n)
	}
}

func TestFailedMigrationRemovesNewBackupForRetry(t *testing.T) {
	dataDir := t.TempDir()
	writeLegacyStateJSON(t, dataDir, migrationFixtureState())

	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec("DROP TABLE inbox"); err != nil {
		t.Fatal(err)
	}
	if err := migrateStateJSON(dataDir, backend); err == nil {
		t.Fatal("migration succeeded with the inbox table missing")
	}
	if err := backend.close(); err != nil {
		t.Fatal(err)
	}

	backupPath := filepath.Join(dataDir, "state.json"+migrationBackupSuffix)
	if _, err := os.Stat(backupPath); !os.IsNotExist(err) {
		t.Fatalf("failed migration left authority evidence that would block retry: %v", err)
	}

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("retry after ordinary migration failure failed: %v", err)
	}
	defer store.Close()
	if n := len(store.ListInbox()); n != 3 {
		t.Fatalf("inbox after retry = %d, want 3", n)
	}
}

func TestValidSQLiteMetaBackfillsAuthorityFence(t *testing.T) {
	dataDir := t.TempDir()
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec(
		"INSERT INTO meta (key, value) VALUES ('migrated', ?), (?, ?)",
		migrationMarkerFresh, metaSchemaVersion, sqliteLegacyV1SchemaVersion,
	); err != nil {
		t.Fatal(err)
	}
	if err := backend.close(); err != nil {
		t.Fatal(err)
	}

	fencePath := filepath.Join(dataDir, sqliteAuthorityFenceName)
	if _, err := os.Stat(fencePath); !os.IsNotExist(err) {
		t.Fatalf("authority fence unexpectedly exists before backfill: %v", err)
	}
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(fencePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != sqliteAuthorityFenceValue {
		t.Fatalf("authority fence = %q, want %q", got, sqliteAuthorityFenceValue)
	}
}

func TestCurrentSQLiteMetaWithoutMissionTableFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec(
		"INSERT INTO meta (key, value) VALUES ('migrated', ?), (?, ?)",
		migrationMarkerFresh, metaSchemaVersion, sqliteSchemaVersion,
	); err != nil {
		t.Fatal(err)
	}
	if err := backend.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(dataDir); err == nil || !strings.Contains(err.Error(), "missions") {
		t.Fatalf("NewStore accepted schema v2 without missions table: %v", err)
	}
}

func TestSQLiteV1ToV2MigrationRollsBackDDLWithVersionFence(t *testing.T) {
	dataDir := t.TempDir()
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.close()
	if _, err := backend.db.Exec(
		"INSERT INTO meta (key, value) VALUES ('migrated', ?), (?, ?)",
		migrationMarkerFresh, metaSchemaVersion, sqliteLegacyV1SchemaVersion,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec(`
CREATE TRIGGER reject_schema_upgrade
BEFORE UPDATE ON meta
WHEN OLD.key = 'schema_version'
BEGIN
  SELECT RAISE(ABORT, 'injected schema migration failure');
END;
`); err != nil {
		t.Fatal(err)
	}
	if err := backend.migrateSQLiteV1ToV2(); err == nil {
		t.Fatal("v1 to v2 migration succeeded through injected meta failure")
	}
	version, ok, err := backend.metaGet(metaSchemaVersion)
	if err != nil || !ok || version != sqliteLegacyV1SchemaVersion {
		t.Fatalf("failed migration changed schema version: %q, %v, %v", version, ok, err)
	}
	var tableCount int
	if err := backend.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='missions'").Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if tableCount != 0 {
		t.Fatal("failed migration committed missions DDL without the version fence")
	}
}

func TestMissingBothMetaRowsFailsClosedWithoutRemigration(t *testing.T) {
	dataDir := t.TempDir()
	writeLegacyStateJSON(t, dataDir, migrationFixtureState())

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSession("subscription:sub_a:proxy", "sqlite-session"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec("DELETE FROM meta"); err != nil {
		t.Fatal(err)
	}
	if err := backend.close(); err != nil {
		t.Fatal(err)
	}

	if _, err := NewStore(dataDir); err == nil {
		t.Fatal("NewStore silently re-imported legacy JSON after both meta rows were removed")
	}

	backend, err = openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.close()
	var data string
	if err := backend.db.QueryRow("SELECT value FROM kv WHERE key = 'sessions'").Scan(&data); err != nil {
		t.Fatal(err)
	}
	sessions := map[string]string{}
	if err := json.Unmarshal([]byte(data), &sessions); err != nil {
		t.Fatal(err)
	}
	if got := sessions["subscription:sub_a:proxy"]; got != "sqlite-session" {
		t.Fatalf("SQLite state was overwritten from stale JSON: session = %q", got)
	}
}

func TestMovedAuthoritativeDatabaseFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	writeLegacyStateJSON(t, dataDir, migrationFixtureState())

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSession("subscription:sub_a:proxy", "sqlite-session"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dataDir, "state.db")
	movedPath := filepath.Join(dataDir, "state.db.moved")
	if err := os.Rename(dbPath, movedPath); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(dataDir); err == nil {
		t.Fatal("NewStore silently re-imported legacy JSON after state.db was moved")
	}
	if _, err := os.Stat(movedPath); err != nil {
		t.Fatalf("moved authoritative database was not preserved: %v", err)
	}
}

func TestMetaQueryErrorFailsBeforeLegacyMigration(t *testing.T) {
	dataDir := t.TempDir()
	writeLegacyStateJSON(t, dataDir, migrationFixtureState())

	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.close()
	if _, err := backend.db.Exec(
		"INSERT INTO kv (key, value) VALUES ('sessions', ?)",
		`{"subscription:sub_a:proxy":"sqlite-session"}`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec("DROP TABLE meta"); err != nil {
		t.Fatal(err)
	}

	store := &Store{
		dataDir:       dataDir,
		path:          filepath.Join(dataDir, "state.json"),
		db:            backend,
		readStats:     newInboxReadStats(),
		residentSizes: map[string]int{},
	}
	if err := store.load(0); err == nil {
		t.Fatal("Store.load accepted a meta query error")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "state.json"+migrationBackupSuffix)); !os.IsNotExist(err) {
		t.Fatalf("meta query error reached legacy migration; backup stat error = %v", err)
	}
	var data string
	if err := backend.db.QueryRow("SELECT value FROM kv WHERE key = 'sessions'").Scan(&data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(data, "sqlite-session") {
		t.Fatalf("meta query error overwrote existing SQLite state: %s", data)
	}
}

func TestLegacyMigrationBackupWithoutMetaFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	st := migrationFixtureState()
	writeLegacyStateJSON(t, dataDir, st)
	data, err := os.ReadFile(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "state.json"+migrationBackupSuffix), data, 0o444); err != nil {
		t.Fatal(err)
	}
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.close(); err != nil {
		t.Fatal(err)
	}

	if _, err := NewStore(dataDir); err == nil {
		t.Fatal("NewStore treated a data dir with migration evidence as a first migration")
	}
}

func TestVerifyMigrationTxRejectsContentMismatch(t *testing.T) {
	tests := []struct {
		name   string
		want   string
		mutate func(*sql.Tx, *State) error
	}{
		{
			name: "sessions",
			want: "sessions",
			mutate: func(tx *sql.Tx, _ *State) error {
				_, err := tx.Exec(
					"UPDATE kv SET value = ? WHERE key = 'sessions'",
					`{"subscription:sub_a:proxy":"wrong-session"}`,
				)
				return err
			},
		},
		{
			name: "session_agents",
			want: "session_agents",
			mutate: func(tx *sql.Tx, _ *State) error {
				_, err := tx.Exec(
					"UPDATE kv SET value = ? WHERE key = 'session_agents'",
					`{"subscription:sub_a:proxy":"wrong-agent"}`,
				)
				return err
			},
		},
		{
			name: "prompt_hashes",
			want: "prompt_hashes",
			mutate: func(tx *sql.Tx, _ *State) error {
				_, err := tx.Exec(
					"UPDATE kv SET value = ? WHERE key = 'prompt_hashes'",
					`{"subscription:sub_a:proxy":"wrong-hash"}`,
				)
				return err
			},
		},
		{
			name: "cursors",
			want: "cursor",
			mutate: func(tx *sql.Tx, _ *State) error {
				_, err := tx.Exec(
					"UPDATE cursors SET message_ids = ? WHERE subscription_id = 'sub_a'",
					`["wrong-message"]`,
				)
				return err
			},
		},
		{
			name: "inbox_action_attempt",
			want: "inbox",
			mutate: func(tx *sql.Tx, st *State) error {
				item := cloneInboxItem(st.Inbox["round-sending"])
				item.ActionAttempts[0].Status = ActionDeliverySent
				data, err := json.Marshal(item)
				if err != nil {
					return err
				}
				_, err = tx.Exec(
					"UPDATE inbox SET data = ? WHERE id = 'round-sending'",
					string(data),
				)
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dataDir := t.TempDir()
			backend, err := openSQLiteBackend(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			defer backend.close()

			st := migrationFixtureState()
			normalizeState(st)
			tx, err := backend.beginTx()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := backend.writeFullStateTx(tx, st); err != nil {
				t.Fatal(err)
			}
			if err := tt.mutate(tx, st); err != nil {
				t.Fatal(err)
			}
			err = verifyMigrationTx(tx, st)
			if err == nil {
				t.Fatal("migration verification accepted a content mismatch")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("verification error = %q, want category %q", err, tt.want)
			}
		})
	}
}

func TestSQLiteDurabilityAcrossReopen(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	item := &InboxItem{
		ID: "round-durable", SubscriptionID: "sub_x", Status: StatusProcessing,
		CreatedAt: now, UpdatedAt: now, Revision: 1,
		Message: platformapi.Message{ID: "dm1", Content: "durable"},
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeen("sub_x", "dm1"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPollCursor("sub_x", PollCursor{TimestampUnixMilli: now.UnixMilli(), MessageID: "dm1"}); err != nil {
		t.Fatal(err)
	}
	store.Close()

	store2, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	got := store2.Item("round-durable")
	if got == nil || got.Status != StatusProcessing || got.Message.Content != "durable" {
		t.Fatalf("item not durable across reopen: %+v", got)
	}
	if !store2.Seen("sub_x", "dm1") {
		t.Fatal("cursor not durable across reopen")
	}
	if store2.PollCursor("sub_x").MessageID != "dm1" {
		t.Fatal("poll cursor not durable across reopen")
	}
}

func TestPersistFailureRollsBackInboxMutation(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	item := &InboxItem{ID: "round-rb", SubscriptionID: "sub_x", Status: StatusQueued, CreatedAt: now, UpdatedAt: now, Revision: 1}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	store.SetFaultPersist(func() error { return fmt.Errorf("injected") })
	if _, err := store.MutateItem("round-rb", func(i *InboxItem) { i.Status = StatusSent }); err == nil {
		t.Fatal("MutateItem succeeded under persist failure")
	}
	store.SetFaultPersist(nil)
	if got := store.Item("round-rb"); got.Status != StatusQueued {
		t.Fatalf("failed mutation leaked in memory: status = %q", got.Status)
	}
	// Durable state must also be unchanged.
	durable, _, err := store.db.loadState(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if durable.Inbox["round-rb"].Status != StatusQueued {
		t.Fatalf("failed mutation leaked on disk: %q", durable.Inbox["round-rb"].Status)
	}
}

func TestInboundQuoteStoreInputIsolation(t *testing.T) {
	for _, method := range []string{"UpsertItem", "InsertItem"} {
		t.Run(method, func(t *testing.T) {
			store, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			want := platformapi.QuotedMessage{ID: "quoted-input", Sender: "synthetic-sender", Content: "original quote", CreateTime: "2026-01-01T00:00:00Z"}
			quote := want
			item := &InboxItem{
				ID: "round-quote-input", SubscriptionID: "sub_quote", Status: StatusQueued,
				Message: platformapi.Message{ID: "input-primary", QuotedMessage: &quote},
				Messages: []platformapi.Message{
					{ID: "input-first", QuotedMessage: &quote},
					{ID: "input-second", QuotedMessage: &quote},
					{ID: "input-unquoted"},
				},
			}
			if method == "UpsertItem" {
				err = store.UpsertItem(item)
			} else {
				var inserted bool
				inserted, err = store.InsertItem(item)
				if err == nil && !inserted {
					t.Fatal("InsertItem did not insert the item")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			// All input locations share this pointer; none may alias resident state.
			quote = platformapi.QuotedMessage{ID: "changed-input", Sender: "changed-sender", Content: "changed quote", CreateTime: "2026-02-01T00:00:00Z"}
			got := store.ItemSnapshot(item.ID)
			if got == nil || len(got.Messages) != 3 {
				t.Fatalf("unexpected stored item: %+v", got)
			}
			for index, quoted := range []*platformapi.QuotedMessage{got.Message.QuotedMessage, got.Messages[0].QuotedMessage, got.Messages[1].QuotedMessage} {
				if quoted == nil || *quoted != want {
					t.Fatalf("input mutation leaked into quote %d: %+v, want %+v", index, quoted, want)
				}
			}
			if got.Messages[2].QuotedMessage != nil {
				t.Fatal("unquoted message acquired a quote")
			}
		})
	}
}

func TestInboundQuoteStoreSnapshotIsolation(t *testing.T) {
	for _, method := range []string{"ItemSnapshot", "MutateItem", "MutateItemAndInsert", "MutateItemAndRelated"} {
		t.Run(method, func(t *testing.T) {
			store, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			want := platformapi.QuotedMessage{ID: "quoted-snapshot", Sender: "synthetic-sender", Content: "original quote", CreateTime: "2026-01-01T00:00:00Z"}
			quote := want
			item := &InboxItem{
				ID: "round-quote-snapshot", SubscriptionID: "sub_quote", Status: StatusQueued,
				Message: platformapi.Message{ID: "snapshot-primary", QuotedMessage: &quote},
				Messages: []platformapi.Message{
					{ID: "snapshot-first", QuotedMessage: &quote},
					{ID: "snapshot-second", QuotedMessage: &quote},
				},
			}
			if err := store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			var snapshot *InboxItem
			switch method {
			case "ItemSnapshot":
				snapshot = store.ItemSnapshot(item.ID)
			case "MutateItem":
				snapshot, err = store.MutateItem(item.ID, func(*InboxItem) {})
			case "MutateItemAndInsert":
				snapshot, _, err = store.MutateItemAndInsert(item.ID, nil, func(*InboxItem) bool { return false })
			case "MutateItemAndRelated":
				snapshot, _, err = store.MutateItemAndRelated(item.ID, nil, nil, func(*InboxItem, map[string]*InboxItem) bool { return false })
			}
			if err != nil {
				t.Fatal(err)
			}
			if snapshot == nil || len(snapshot.Messages) != 2 {
				t.Fatalf("unexpected snapshot: %+v", snapshot)
			}
			quotes := []*platformapi.QuotedMessage{snapshot.Message.QuotedMessage, snapshot.Messages[0].QuotedMessage, snapshot.Messages[1].QuotedMessage}
			for index, quoted := range quotes {
				if quoted == nil || *quoted != want {
					t.Fatalf("snapshot quote %d = %+v, want %+v", index, quoted, want)
				}
				*quoted = platformapi.QuotedMessage{ID: "changed-snapshot", Sender: "changed-sender", Content: "changed quote", CreateTime: "2026-02-01T00:00:00Z"}
				// A changed quote must not affect other locations in the same copy.
				for other := index + 1; other < len(quotes); other++ {
					if quotes[other] == nil || *quotes[other] != want {
						t.Fatalf("snapshot quote %d aliases quote %d", index, other)
					}
				}
			}
			got := store.ItemSnapshot(item.ID)
			if got == nil || len(got.Messages) != 2 {
				t.Fatalf("unexpected stored item: %+v", got)
			}
			for index, quoted := range []*platformapi.QuotedMessage{got.Message.QuotedMessage, got.Messages[0].QuotedMessage, got.Messages[1].QuotedMessage} {
				if quoted == nil || *quoted != want {
					t.Fatalf("returned snapshot mutation leaked into quote %d: %+v, want %+v", index, quoted, want)
				}
			}
		})
	}
}

func TestInboundQuoteStorePersistFailureRollback(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	want := platformapi.QuotedMessage{ID: "quoted-rollback", Sender: "synthetic-sender", Content: "original quote", CreateTime: "2026-01-01T00:00:00Z"}
	quote := want
	item := &InboxItem{
		ID: "round-quote-rollback", SubscriptionID: "sub_quote", Status: StatusQueued,
		Message: platformapi.Message{ID: "rollback-primary", QuotedMessage: &quote},
		Messages: []platformapi.Message{
			{ID: "rollback-first", QuotedMessage: &quote},
			{ID: "rollback-second", QuotedMessage: &quote},
		},
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	store.SetFaultPersist(func() error { return fmt.Errorf("injected quote persist failure") })
	updated, err := store.MutateItem(item.ID, func(candidate *InboxItem) {
		*candidate.Message.QuotedMessage = platformapi.QuotedMessage{ID: "failed-primary", Sender: "changed-sender", Content: "failed primary quote", CreateTime: "2026-02-01T00:00:00Z"}
		*candidate.Messages[0].QuotedMessage = platformapi.QuotedMessage{ID: "failed-first", Sender: "changed-sender", Content: "failed first quote", CreateTime: "2026-03-01T00:00:00Z"}
	})
	if err == nil || updated != nil {
		t.Fatalf("MutateItem under persist failure = %+v, %v", updated, err)
	}
	store.SetFaultPersist(nil)
	durable, _, err := store.db.loadState(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for location, got := range map[string]*InboxItem{"resident": store.ItemSnapshot(item.ID), "durable": durable.Inbox[item.ID]} {
		if got == nil || len(got.Messages) != 2 {
			t.Fatalf("unexpected %s item: %+v", location, got)
		}
		for index, quoted := range []*platformapi.QuotedMessage{got.Message.QuotedMessage, got.Messages[0].QuotedMessage, got.Messages[1].QuotedMessage} {
			if quoted == nil || *quoted != want {
				t.Fatalf("failed mutation leaked into %s quote %d: %+v, want %+v", location, index, quoted, want)
			}
		}
	}
}

func TestPersistFailureRollsBackSelfInfo(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSelfInfo(&platformapi.SelfInfo{UserID: "old-user", OpenID: "old-open"}); err != nil {
		t.Fatal(err)
	}
	store.SetFaultPersist(func() error { return fmt.Errorf("injected") })
	if err := store.SetSelfInfo(&platformapi.SelfInfo{UserID: "new-user", OpenID: "new-open"}); err == nil {
		t.Fatal("SetSelfInfo succeeded under persist failure")
	}
	store.SetFaultPersist(nil)
	if got := store.SelfInfo(); got == nil || got.UserID != "old-user" || got.OpenID != "old-open" {
		t.Fatalf("failed SetSelfInfo leaked in memory: %+v", got)
	}
	durable, _, err := store.db.loadState(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := durable.SelfInfo; got == nil || got.UserID != "old-user" || got.OpenID != "old-open" {
		t.Fatalf("failed SetSelfInfo leaked on disk: %+v", got)
	}
}

func TestConcurrentMutationsPreserveAllUpdates(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	const workers = 8
	const perWorker = 25
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				id := fmt.Sprintf("round-%d-%d", w, i)
				item := &InboxItem{ID: id, SubscriptionID: "sub_c", Status: StatusQueued, CreatedAt: now, UpdatedAt: now, Revision: 1}
				if err := store.UpsertItem(item); err != nil {
					t.Errorf("UpsertItem %s: %v", id, err)
					return
				}
				if _, err := store.MutateItem(id, func(it *InboxItem) { it.Status = StatusSent }); err != nil {
					t.Errorf("MutateItem %s: %v", id, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	items := store.ListInbox()
	if len(items) != workers*perWorker {
		t.Fatalf("inbox count = %d, want %d", len(items), workers*perWorker)
	}
	for _, item := range items {
		if item.Status != StatusSent {
			t.Fatalf("item %s status = %q, want sent", item.ID, item.Status)
		}
	}
	durable, _, err := store.db.loadState(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(durable.Inbox) != workers*perWorker {
		t.Fatalf("durable inbox count = %d, want %d", len(durable.Inbox), workers*perWorker)
	}
}

func TestConcurrentMixedCategoriesNoLostUpdates(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			_ = store.SetSession(fmt.Sprintf("key-%d", i), fmt.Sprintf("sess-%d", i))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			_ = store.MarkSeen("sub_m", fmt.Sprintf("msg-%d", i))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			_ = store.SetPollCursor("sub_m", PollCursor{TimestampUnixMilli: int64(1000 + i), MessageID: fmt.Sprintf("msg-%d", i)})
		}
	}()
	wg.Wait()
	if got := len(store.state.Cursors["sub_m"]); got != 30 {
		t.Fatalf("seen cursor count = %d, want 30", got)
	}
	if got := store.PollCursor("sub_m").MessageID; got != "msg-29" {
		t.Fatalf("poll cursor = %q, want msg-29", got)
	}
	if got := store.Session("key-29"); got != "sess-29" {
		t.Fatalf("session = %q, want sess-29", got)
	}
}

func TestSingleWriterLockStillEnforced(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := NewStore(dataDir); err == nil {
		t.Fatal("second writer acquired the data dir lock")
	}
}

func TestMigrationSubscriptionIDBatchPersists(t *testing.T) {
	dataDir := t.TempDir()
	st := migrationFixtureState()
	writeLegacyStateJSON(t, dataDir, st)
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stats, err := store.MigrateSubscriptionID("sub_a", "sub_b")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Migrated != 3 {
		t.Fatalf("migrated %d items, want 3", stats.Migrated)
	}
	store.Close()
	store2, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	for _, id := range []string{"round-sent", "round-processing", "round-sending"} {
		if got := store2.Item(id); got == nil || got.SubscriptionID != "sub_b" {
			t.Fatalf("item %s subscription not durably migrated: %+v", id, got)
		}
	}
	if !store2.Seen("sub_b", "m1") {
		t.Fatal("cursors not durably migrated")
	}
}

// TestInboxItemGrowthDoesNotAmplifySingleMutation verifies the core
// acceptance property: a single high-frequency mutation stays flat as total
// historical state grows.
func TestInboxItemGrowthDoesNotAmplifySingleMutation(t *testing.T) {
	measure := func(inboxCount int) time.Duration {
		dataDir := t.TempDir()
		rng := rand.New(rand.NewPCG(42, 7))
		st := &State{
			Sessions: map[string]string{}, Cursors: map[string][]string{},
			PollCursors: map[string]PollCursor{}, Inbox: map[string]*InboxItem{},
		}
		for i := 0; i < inboxCount; i++ {
			st.Inbox[fmt.Sprintf("round-%05d", i)] = &InboxItem{
				ID: fmt.Sprintf("round-%05d", i), SubscriptionID: fmt.Sprintf("sub-%03d", i%20),
				Status: StatusSent, CreatedAt: time.Now(), UpdatedAt: time.Now(), Revision: 1,
				Message:    platformapi.Message{ID: fmt.Sprintf("m-%d", i), Content: strings.Repeat("c", 200+rng.IntN(800))},
				ReplyDraft: strings.Repeat("r", 300+rng.IntN(700)),
			}
		}
		writeLegacyStateJSON(t, dataDir, st)
		store, err := NewStore(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		target := &InboxItem{ID: "round-target", SubscriptionID: "sub-000", Status: StatusQueued, CreatedAt: time.Now(), UpdatedAt: time.Now(), Revision: 1}
		if err := store.UpsertItem(target); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		for i := 0; i < 10; i++ {
			if _, err := store.MutateItem("round-target", func(it *InboxItem) { it.Revision++ }); err != nil {
				t.Fatal(err)
			}
		}
		return time.Since(start) / 10
	}
	small := measure(100)
	large := measure(4000)
	// With full-rewrite persistence large would be ~40x small. Allow generous
	// headroom for SQLite variance; the property under test is absence of
	// linear amplification.
	if large > small*8 {
		t.Fatalf("single mutation amplified with state size: small(100)=%v large(4000)=%v", small, large)
	}
	t.Logf("single MutateItem: 100 items=%v, 4000 items=%v", small, large)
}

func TestMarkSeenFailureRollsBackMemory(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.MarkSeen("sub_rb", "msg-1"); err != nil {
		t.Fatal(err)
	}
	store.SetFaultPersist(func() error { return fmt.Errorf("injected") })
	if err := store.MarkSeen("sub_rb", "msg-2"); err == nil {
		t.Fatal("MarkSeen succeeded under persist failure")
	}
	store.SetFaultPersist(nil)
	if store.Seen("sub_rb", "msg-2") {
		t.Fatal("failed MarkSeen left msg-2 seen in memory; retry would be skipped")
	}
	if !store.Seen("sub_rb", "msg-1") {
		t.Fatal("previously persisted msg-1 was lost by the rollback")
	}
	// Durable state must also not contain the failed write.
	durable, _, err := store.db.loadState(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range durable.Cursors["sub_rb"] {
		if id == "msg-2" {
			t.Fatal("failed MarkSeen leaked msg-2 to disk")
		}
	}
}

func TestUnknownMigrationMarkerFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	// Tamper: an unknown marker value must not be treated as authoritative.
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec("INSERT OR REPLACE INTO meta (key, value) VALUES ('migrated', 'some-future-marker')"); err != nil {
		t.Fatal(err)
	}
	backend.close()
	if _, err := NewStore(dataDir); err == nil {
		t.Fatal("NewStore accepted an unknown migration marker")
	}
}

func TestUnknownSchemaVersionFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec("INSERT OR REPLACE INTO meta (key, value) VALUES ('schema_version', '999')"); err != nil {
		t.Fatal(err)
	}
	backend.close()
	if _, err := NewStore(dataDir); err == nil {
		t.Fatal("NewStore accepted an unsupported schema_version")
	}
}

func TestMissingSchemaVersionFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec("DELETE FROM meta WHERE key = 'schema_version'"); err != nil {
		t.Fatal(err)
	}
	backend.close()
	if _, err := NewStore(dataDir); err == nil {
		t.Fatal("NewStore accepted a migration marker without schema_version")
	}
}

func TestSchemaWithoutMigrationMarkerFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	backend, err := openSQLiteBackend(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.db.Exec("DELETE FROM meta WHERE key = 'migrated'"); err != nil {
		t.Fatal(err)
	}
	backend.close()
	if _, err := NewStore(dataDir); err == nil {
		t.Fatal("NewStore accepted schema_version without a migration marker")
	}
}

func TestMigrationBackupIsImmutable(t *testing.T) {
	dataDir := t.TempDir()
	writeLegacyStateJSON(t, dataDir, migrationFixtureState())
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	info, err := os.Stat(filepath.Join(dataDir, "state.json"+migrationBackupSuffix))
	if err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if perm := info.Mode().Perm(); perm&0o222 != 0 {
		t.Fatalf("backup is writable (perm %v); it must be immutable", perm)
	}
}

func TestNullKVNormalizesToWritableMap(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the sessions category to a JSON null, as a partial writer could.
	if _, err := store.db.db.Exec("INSERT OR REPLACE INTO kv (key, value) VALUES ('sessions', 'null')"); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store2, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore failed on null sessions KV: %v", err)
	}
	defer store2.Close()
	// Must not panic and must be writable.
	if err := store2.SetSession("subscription:sub_x:proxy", "sess-ok"); err != nil {
		t.Fatalf("SetSession after null KV: %v", err)
	}
	if got := store2.Session("subscription:sub_x:proxy"); got != "sess-ok" {
		t.Fatalf("session = %q, want sess-ok", got)
	}
}

type sessionMutationMarshalProbe struct {
	calls atomic.Int32
}

func (p *sessionMutationMarshalProbe) MarshalJSON() ([]byte, error) {
	p.calls.Add(1)
	return []byte("null"), nil
}

func TestSessionMutationDoesNotTouchInbox(t *testing.T) {
	for _, inboxCount := range []int{100, 4000} {
		t.Run(fmt.Sprint(inboxCount), func(t *testing.T) {
			dataDir := t.TempDir()
			st := &State{
				Sessions: map[string]string{}, SessionAgents: map[string]string{}, PromptHashes: map[string]string{}, SessionConfigHashes: map[string]string{},
				Cursors: map[string][]string{}, PollCursors: map[string]PollCursor{}, Inbox: map[string]*InboxItem{},
			}
			for i := 0; i < 100; i++ {
				key := fmt.Sprintf("subscription:sub-%03d:proxy", i)
				st.Sessions[key] = fmt.Sprintf("sess-%d", i)
				st.SessionAgents[key] = "claudecode"
				st.PromptHashes[key] = fmt.Sprintf("hash-%d", i)
				st.SessionConfigHashes[key] = fmt.Sprintf("config-%d", i)
			}
			now := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
			for i := 0; i < inboxCount; i++ {
				st.Inbox[fmt.Sprintf("round-%05d", i)] = &InboxItem{
					ID: fmt.Sprintf("round-%05d", i), SubscriptionID: fmt.Sprintf("sub-%03d", i%20),
					Status: StatusSent, CreatedAt: now, UpdatedAt: now, Revision: 1,
					Message: platformapi.Message{ID: fmt.Sprintf("m-%d", i), Content: strings.Repeat("c", 400)},
				}
			}
			writeLegacyStateJSON(t, dataDir, st)
			store, err := NewStore(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			for key, sessionID := range st.Sessions {
				if err := store.SetSessionWithRuntimeMetadata(key, sessionID, st.PromptHashes[key], st.SessionAgents[key], st.SessionConfigHashes[key]); err != nil {
					t.Fatal(err)
				}
			}

			for _, table := range []string{"inbox", "round_message_ids"} {
				for _, operation := range []string{"INSERT", "UPDATE", "DELETE"} {
					query := fmt.Sprintf("CREATE TRIGGER reject_%s_%s BEFORE %s ON %s BEGIN SELECT RAISE(ABORT, 'inbox history touched'); END", table, operation, operation, table)
					if _, err := store.db.db.Exec(query); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := store.Save(); err == nil || !strings.Contains(err.Error(), "inbox history touched") {
				t.Fatalf("full save bypassed inbox write guard: %v", err)
			}
			const key = "subscription:sub-000:proxy"
			for i := 0; i < 10; i++ {
				if err := store.SetSession(key, fmt.Sprintf("sess-new-%d", i)); err != nil {
					t.Fatalf("SetSession touched inbox history: %v", err)
				}
			}
			for _, table := range []string{"inbox", "round_message_ids"} {
				for _, operation := range []string{"INSERT", "UPDATE", "DELETE"} {
					if _, err := store.db.db.Exec(fmt.Sprintf("DROP TRIGGER reject_%s_%s", table, operation)); err != nil {
						t.Fatal(err)
					}
				}
			}

			probe := &sessionMutationMarshalProbe{}
			store.mu.Lock()
			store.state.Inbox["round-00000"].Events = []EventRecord{{Metadata: map[string]any{"probe": probe}}}
			_, marshalErr := json.Marshal(store.state.Inbox)
			store.mu.Unlock()
			if marshalErr != nil || probe.calls.Load() == 0 {
				t.Fatalf("inbox serialization probe inactive: calls=%d err=%v", probe.calls.Load(), marshalErr)
			}
			probe.calls.Store(0)
			if err := store.SetSession(key, "sess-final"); err != nil {
				t.Fatal(err)
			}
			if calls := probe.calls.Load(); calls != 0 {
				t.Fatalf("SetSession serialized inbox history %d times", calls)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if got := reopened.Session(key); got != "sess-final" {
				t.Fatalf("reopened session = %q, want sess-final", got)
			}
			if got := reopened.ItemSnapshot("round-00000"); got == nil || len(got.Events) != 0 || got.Message.Content != strings.Repeat("c", 400) {
				t.Fatalf("session mutation changed persisted inbox item: %#v", got)
			}
			if !reopened.MessageInInbox("sub-000", "m-0") {
				t.Fatal("session mutation removed inbox message index")
			}
		})
	}
}

func TestUpdateMessagesNoOpDoesNotRewriteFile(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const subID = "sub_msg"
	base := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	msgs := make([]platformapi.Message, 0, 50)
	for i := 0; i < 50; i++ {
		msgs = append(msgs, platformapi.Message{
			ID:                  fmt.Sprintf("m-%d", i),
			ConversationID:      "conv-1",
			Sender:              fmt.Sprintf("user-%d", i%5),
			Content:             strings.Repeat("x", 200),
			CreateTimeUnixMilli: base.Add(time.Duration(i) * time.Second).UnixMilli(),
		})
	}
	if _, err := store.PersistMessages(subID, msgs, base.Add(49*time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}

	path := store.msgPath(subID)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Semantically identical refresh (as the read path performs) must not write.
	identical := append([]platformapi.Message(nil), msgs...)
	if err := store.UpdateMessages(subID, identical); err != nil {
		t.Fatal(err)
	}
	afterNoop, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !afterNoop.ModTime().Equal(before.ModTime()) {
		t.Fatalf("no-op UpdateMessages rewrote the file: mtime %v -> %v", before.ModTime(), afterNoop.ModTime())
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != string(beforeBytes) {
		t.Fatal("no-op UpdateMessages changed file bytes")
	}

	// A real change must still be persisted atomically and survive reopen.
	time.Sleep(20 * time.Millisecond) // ensure a distinguishable mtime on write
	updated := append([]platformapi.Message(nil), msgs...)
	updated[7].Content = "changed content"
	updated[7].Attachments = []platformapi.Attachment{{Kind: "image", LocalPath: "/tmp/img.png", MimeType: "image/png"}}
	if err := store.UpdateMessages(subID, updated); err != nil {
		t.Fatal(err)
	}
	afterChange, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !afterChange.ModTime().After(before.ModTime()) {
		t.Fatalf("real change did not rewrite the file: mtime %v -> %v", before.ModTime(), afterChange.ModTime())
	}
	store.Close()
	store2, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	got := store2.LoadMessages(subID, 0, 0, 100)
	var found *platformapi.Message
	for i := range got {
		if got[i].ID == "m-7" {
			found = &got[i]
		}
	}
	if found == nil || found.Content != "changed content" || len(found.Attachments) != 1 {
		t.Fatalf("real change not durable across reopen: %+v", found)
	}
}

func TestLastMessageTimeCacheConsistentWithWritesAndReopen(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}

	const subID = "sub-cache"
	first := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	if got := store.LastMessageTime(subID); !got.IsZero() {
		t.Fatalf("empty subscription last message time = %v, want zero", got)
	}
	if _, err := store.PersistMessages(subID, []platformapi.Message{{
		ID: "m-1", Content: "first", CreateTimeUnixMilli: first.UnixMilli(),
	}}, first.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if got := store.LastMessageTime(subID); !got.Equal(first) {
		t.Fatalf("last message time after first write = %v, want %v", got, first)
	}
	if _, err := store.PersistMessages(subID, []platformapi.Message{{
		ID: "m-2", Content: "second", CreateTimeUnixMilli: second.UnixMilli(),
	}}, second.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if got := store.LastMessageTime(subID); !got.Equal(second) {
		t.Fatalf("last message time after append = %v, want %v", got, second)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.LastMessageTime(subID); !got.Equal(second) {
		t.Fatalf("cold last message time after reopen = %v, want %v", got, second)
	}
}

func TestMigrateSubscriptionIDInvalidatesStaleMessageTimeCache(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	oldTime := time.Date(2025, 6, 1, 13, 0, 0, 0, time.UTC)
	staleNewTime := oldTime.Add(-time.Hour)
	if _, err := store.PersistMessages("old", []platformapi.Message{{
		ID: "old-message", CreateTimeUnixMilli: oldTime.UnixMilli(),
	}}, oldTime.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PersistMessages("new", []platformapi.Message{{
		ID: "new-message", CreateTimeUnixMilli: staleNewTime.UnixMilli(),
	}}, staleNewTime.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// Keep a warm new-ID cache entry but make the destination path available.
	// Also make the old-ID cache cold, which previously left the warm new entry
	// stale after a successful rename.
	if err := os.Remove(store.msgPath("new")); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	delete(store.msgLastTime, "old")
	store.mu.Unlock()

	store.MigrateSubscriptionID("old", "new")
	if got := store.LastMessageTime("new"); !got.Equal(oldTime) {
		t.Fatalf("last message time after ID migration = %v, want %v", got, oldTime)
	}
}

func TestMigrateSubscriptionIDKeepsCacheOnRenameFailure(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	oldTime := time.Date(2025, 6, 1, 14, 0, 0, 0, time.UTC)
	if _, err := store.PersistMessages("old", []platformapi.Message{{
		ID: "old-message", CreateTimeUnixMilli: oldTime.UnixMilli(),
	}}, oldTime.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// An existing directory at the destination makes file rename fail on all
	// supported platforms. Cache ownership must remain with oldID.
	if err := os.MkdirAll(store.msgPath("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	store.MigrateSubscriptionID("old", "new")

	store.mu.Lock()
	cached, ok := store.msgLastTime["old"]
	store.mu.Unlock()
	if !ok || !cached.Equal(oldTime) {
		t.Fatalf("old cache after failed rename = %v, present=%v, want %v", cached, ok, oldTime)
	}
	if _, err := os.Stat(store.msgPath("old")); err != nil {
		t.Fatalf("old message file moved despite failed rename: %v", err)
	}
}

func TestSubscriptionMigrationRollbackInvalidatesMessageTimeCache(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	oldTime := time.Date(2025, 6, 1, 15, 0, 0, 0, time.UTC)
	if _, err := store.PersistMessages("old", []platformapi.Message{{
		ID: "old-message", CreateTimeUnixMilli: oldTime.UnixMilli(),
	}}, oldTime.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertItem(probeItem("old-round", "old", "old-message")); err != nil {
		t.Fatal(err)
	}
	snapshot := store.subscriptionMigrationSnapshot()
	stats, err := store.MigrateSubscriptionID("old", "new")
	if err != nil {
		t.Fatal(err)
	}
	if !stats.MessagesMoved {
		t.Fatal("message file was not migrated")
	}
	if got := store.LastMessageTime("new"); !got.Equal(oldTime) {
		t.Fatalf("new cache after migration = %v, want %v", got, oldTime)
	}
	if err := store.rollbackSubscriptionResources("old", "new", true, false); err != nil {
		t.Fatal(err)
	}
	if err := store.restoreSubscriptionMigrationSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	if got := store.LastMessageTime("old"); !got.Equal(oldTime) {
		t.Fatalf("old cache after rollback = %v, want %v", got, oldTime)
	}
	if got := store.LastMessageTime("new"); !got.IsZero() {
		t.Fatalf("new cache after rollback = %v, want zero", got)
	}
}

// TestLastMessageTimeCostAcrossSubscriptions measures the cold file-read cost
// and the steady-state cache cost that subscriptionViews pays.
func TestLastMessageTimeCostAcrossSubscriptions(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const subCount = 21
	const msgCount = 5000 // maxStoredMessages cap
	base := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	for s := 0; s < subCount; s++ {
		msgs := make([]platformapi.Message, 0, msgCount)
		for i := 0; i < msgCount; i++ {
			msgs = append(msgs, platformapi.Message{
				ID:                  fmt.Sprintf("sub%02d-m-%05d", s, i),
				ConversationID:      fmt.Sprintf("conv-%02d", s),
				Sender:              fmt.Sprintf("user-%d", i%10),
				Content:             strings.Repeat("c", 300),
				CreateTimeUnixMilli: base.Add(time.Duration(i) * time.Second).UnixMilli(),
			})
		}
		if _, err := store.PersistMessages(fmt.Sprintf("sub-%02d", s), msgs, base.Add(msgCount*time.Second).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}

	// PersistMessages seeds the cache. Clear it to measure one process-cold pass
	// (read+deserialize each sharded message file), then measure a cache-hit pass.
	store.mu.Lock()
	store.msgLastTime = map[string]time.Time{}
	store.mu.Unlock()
	coldStart := time.Now()
	for s := 0; s < subCount; s++ {
		if got := store.LastMessageTime(fmt.Sprintf("sub-%02d", s)); got.IsZero() {
			t.Fatalf("sub-%02d last message time is zero", s)
		}
	}
	cold := time.Since(coldStart)
	warmStart := time.Now()
	for s := 0; s < subCount; s++ {
		if got := store.LastMessageTime(fmt.Sprintf("sub-%02d", s)); got.IsZero() {
			t.Fatalf("sub-%02d warm last message time is zero", s)
		}
	}
	warm := time.Since(warmStart)
	t.Logf("LastMessageTime x%d subs (%d msgs each): cold=%v (%v/sub), warm=%v (%v/sub)",
		subCount, msgCount, cold, cold/subCount, warm, warm/subCount)
	// Generous catastrophe guards only; precise values are evidence, not
	// correctness. Keep the warm ceiling far above expected microseconds so
	// full-suite and -race load do not turn this into a timing flake.
	if cold > 15*time.Second {
		t.Fatalf("cold LastMessageTime across %d subs too slow: %v", subCount, cold)
	}
	if warm > 5*time.Second {
		t.Fatalf("cached LastMessageTime across %d subs too slow: %v", subCount, warm)
	}
}
