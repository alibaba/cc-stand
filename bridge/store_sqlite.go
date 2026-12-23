package bridge

// SQLite persistence backend for the bridge Store.
//
// Store owns reads and writes; durable association queries use SQLite.
// Mutations persist only the affected rows:
//
//   - inbox table: one row per InboxItem (JSON payload bounded by item size)
//   - cursors table: one row per subscription (seen message ID list, capped 1000)
//   - mission_records table: one shared JSON record per Mission
//   - missions table: retired workflow history only
//   - kv table: small category documents (sessions, poll_cursors, etc.)
//
// A single high-frequency state change (MarkSeen, MutateItem) rewrites one
// small row regardless of total historical state size.
//
// Migration from state.json runs under the data-dir exclusive lock before
// message consumption starts. See docs/sqlite-persistence-design.md.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
)

const (
	sqliteSchemaVersion         = "12"
	sqliteV11SchemaVersion      = "11"
	sqliteV10SchemaVersion      = "10"
	sqliteV9SchemaVersion       = "9"
	sqliteV8SchemaVersion       = "8"
	sqliteV7SchemaVersion       = "7"
	sqliteV6SchemaVersion       = "6"
	sqliteV5SchemaVersion       = "5"
	sqliteV4SchemaVersion       = "4"
	sqlitePreviousSchemaVersion = "3"
	sqliteV2SchemaVersion       = "2"
	sqliteLegacyV1SchemaVersion = "1"
)

// Meta keys and accepted migration marker values. loadLocked fails closed on
// any other marker or an unsupported schema_version.
const (
	metaSchemaVersion         = "schema_version"
	migrationMarkerComplete   = "complete"
	migrationMarkerFresh      = "fresh"
	migrationBackupSuffix     = ".pre-sqlite-migration.bak"
	sqliteAuthorityFenceName  = "state.db.authoritative"
	sqliteAuthorityFenceValue = "cc-stand-sqlite-authority-v1\n"
)

type sqliteBackend struct {
	db *sql.DB
	// Archive lists use WAL read snapshots without occupying the single writer.
	readDB *sql.DB
	// Startup cleanup must still target the uniquely linked file validated at open.
	fileIdentity os.FileInfo
	// 事项台账用的时钟；nil 就是真实时间。
	clock func() time.Time
}

func openSQLiteBackend(dataDir string) (*sqliteBackend, error) {
	dbPath := filepath.Join(dataDir, "state.db")
	identities := make(map[string]os.FileInfo)
	if err := validateCleanupSQLitePaths(dataDir, identities); err != nil {
		return nil, err
	}
	// No DSN pragmas: they would write during Ping, before the identity recheck.
	db, err := openWriterDB(dbPath)
	if err != nil {
		return nil, fmt.Errorf("bridge: open state.db: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("bridge: initialize state.db: %w", err)
	}
	if err := validateCleanupSQLitePaths(dataDir, identities); err != nil {
		db.Close()
		return nil, err
	}
	if identities["state.db"] == nil {
		db.Close()
		return nil, errors.New("bridge: SQLite 文件身份无法确认，拒绝写入")
	}
	// synchronous=FULL: every commit is fsynced before returning, so committed
	// state survives OS crash and power loss — not merely process exit. This is
	// required because the outbound sending claim is committed before the
	// external DWS side effect; losing that fence on power loss would allow a
	// blind resend. The per-commit fsync cost is bounded (single-row commits).
	if _, err := db.Exec("PRAGMA busy_timeout=5000; PRAGMA foreign_keys=0; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;"); err != nil {
		db.Close()
		return nil, fmt.Errorf("bridge: configure state.db: %w", err)
	}
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS kv (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS inbox (id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_inbox_subscription ON inbox (json_extract(data, '$.subscription_id'));
CREATE TABLE IF NOT EXISTS cursors (subscription_id TEXT PRIMARY KEY, message_ids TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS round_message_ids (
  message_id TEXT PRIMARY KEY,
  subscription_id TEXT NOT NULL,
  item_id TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_round_message_ids_sub ON round_message_ids (subscription_id);
CREATE TABLE IF NOT EXISTS todo_intent_index (
  item_id TEXT NOT NULL,
  action_id TEXT NOT NULL,
  intent_key TEXT NOT NULL,
  payload_hash TEXT NOT NULL,
  attempt_status TEXT NOT NULL,
  resource_id TEXT NOT NULL,
  PRIMARY KEY (item_id, action_id)
);
CREATE INDEX IF NOT EXISTS idx_todo_intent_key ON todo_intent_index (intent_key);
CREATE TABLE IF NOT EXISTS action_plan_index (
  plan_id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS mission_link_index (
  link_key TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  mission_id TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS reaction_pending_index (
  item_id TEXT PRIMARY KEY
);
`); err != nil {
		db.Close()
		return nil, fmt.Errorf("bridge: create state.db schema: %w", err)
	}
	readerPath, err := filepath.Abs(dbPath)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("bridge: resolve archive reader path: %w", err)
	}
	readerPath = filepath.ToSlash(readerPath)
	// A file URI needs an absolute path and, on Windows, a slash before the
	// drive letter; otherwise net/url renders it as a remote authority.
	if !strings.HasPrefix(readerPath, "/") {
		readerPath = "/" + readerPath
	}
	readerURL := url.URL{Scheme: "file", Path: readerPath}
	readerURL.RawQuery = "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)"
	reader, err := sql.Open("sqlite", readerURL.String())
	if err == nil {
		reader.SetMaxOpenConns(2)
		err = reader.Ping()
	}
	if err != nil {
		if reader != nil {
			_ = reader.Close()
		}
		_ = db.Close()
		return nil, fmt.Errorf("bridge: open archive reader: %w", err)
	}
	return &sqliteBackend{db: db, readDB: reader, fileIdentity: identities["state.db"], clock: prototypeClock()}, nil
}

func (b *sqliteBackend) close() error {
	if b == nil || b.db == nil {
		return nil
	}
	var readErr error
	if b.readDB != nil {
		readErr = b.readDB.Close()
	}
	return errors.Join(readErr, b.db.Close())
}

// ErrStoreClosed is what a persist path returns once Store.Close has run.
//
// It exists because Close sets Store.db to nil, so every persist call after it
// used to dereference a nil backend and crash the process with SIGSEGV rather
// than failing. That is reachable in normal operation, not just in tests: daemon
// shutdown races an in-flight round, the round persists its result, and the
// process dies. Measured 2026-08-18 during an L3-draft run
// (docs/agent-interaction-verification.md), where it also defeated the round
// panic recovery — see Engine.recoverRoundPanic.
//
// Returning an error rather than pretending success is the fail-closed direction:
// a caller that could not persist must see that, and the daemon's single-writer
// invariant (docs/architecture-heavy-daemon.md) means there is no second writer
// to fall back on.
var ErrStoreClosed = errors.New("bridge: store is closed")

// beginTx guards the nil receiver and nil handle explicitly. Both are reachable:
// Store.Close nils the backend pointer, and a backend built by a failed open path
// can hold a nil handle.
func (b *sqliteBackend) beginTx() (*sql.Tx, error) {
	if b == nil || b.db == nil {
		return nil, ErrStoreClosed
	}
	return b.db.Begin()
}

// persistFullState is the other post-close entry point (batch save), so it needs
// the same guard: the targeted persist family funnels through beginTx, this one
// does not.
func (b *sqliteBackend) persistFullStateGuarded(state *State) error {
	if b == nil || b.db == nil {
		return ErrStoreClosed
	}
	return b.persistFullState(state)
}

func (b *sqliteBackend) metaGet(key string) (string, bool, error) {
	var value string
	err := b.db.QueryRow("SELECT value FROM meta WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("bridge: read state.db meta %q: %w", key, err)
	}
	return value, true, nil
}

func sqliteAuthorityEvidence(dataDir string) (string, bool, error) {
	for _, name := range []string{
		sqliteAuthorityFenceName,
		"state.json" + migrationBackupSuffix,
	} {
		_, err := os.Stat(filepath.Join(dataDir, name))
		switch {
		case err == nil:
			return name, true, nil
		case os.IsNotExist(err):
			continue
		default:
			return "", false, fmt.Errorf("bridge: inspect SQLite authority evidence %q: %w", name, err)
		}
	}
	return "", false, nil
}

func ensureSQLiteAuthorityFence(dataDir string) error {
	path := filepath.Join(dataDir, sqliteAuthorityFenceName)
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if string(data) != sqliteAuthorityFenceValue {
			return fmt.Errorf(
				"bridge: %s 内容未知，本进程无法确认持久化权威性，拒绝启动；"+
					"请保留现有文件并使用写入该围栏的版本恢复",
				sqliteAuthorityFenceName,
			)
		}
		return nil
	case !os.IsNotExist(err):
		return fmt.Errorf("bridge: read SQLite authority fence: %w", err)
	}
	if err := dingconfig.WriteFileAtomic(path, []byte(sqliteAuthorityFenceValue), 0o444); err != nil {
		return fmt.Errorf("bridge: persist SQLite authority fence: %w", err)
	}
	return nil
}

func (b *sqliteBackend) persistKV(tx *sql.Tx, key string, value any) error {
	return b.persistKVContext(context.Background(), tx, key, value)
}
func (b *sqliteBackend) persistKVContext(ctx context.Context, tx *sql.Tx, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, string(data))
	return err
}

// persistInboxItem upserts one inbox row and returns the persisted payload
// size in bytes so callers can maintain the resident-footprint estimate
// without marshaling the item a second time. The durable message-ID dedup
// index (round_message_ids) is maintained in the same transaction, so a
// committed round always carries its message identities for ingest dedup.
func (b *sqliteBackend) persistInboxItem(tx *sql.Tx, id string, item *InboxItem) (int, error) {
	if err := checkCleanupItemTx(tx, item); err != nil {
		return 0, err
	}
	data, err := json.Marshal(item)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec("INSERT INTO inbox (id, data) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data", id, string(data)); err != nil {
		return 0, err
	}
	if err := upsertRoundMessageIDsTx(tx, item); err != nil {
		return 0, err
	}
	// 程序通知的请求记录（去重键 → item）与它指向的 inbox 行同事务写入，
	// 因此「请求记录和消息项一次事务保存」不是约定而是结构：提交后不会出现
	// 有记录无消息或有消息无记录的状态。
	if err := upsertProgramNotificationTx(tx, item); err != nil {
		return 0, err
	}
	if err := maintainSemanticIndexesTx(tx, item); err != nil {
		return 0, err
	}
	if err := recordMissionOutboundTx(tx, item, b.missionNow()); err != nil {
		return 0, err
	}
	return len(data), err
}

// upsertRoundMessageIDsTx registers the round's message IDs in the durable
// dedup index. message_id is the primary key (globally unique by DingTalk
// contract); the UNIQUE constraint also defends against future cross-round
// identity bugs. Empty message IDs are never indexed.
func upsertRoundMessageIDsTx(tx *sql.Tx, item *InboxItem) error {
	if item == nil || item.fixedInput() {
		// 叠加 CC 的轮次、多听轮次和对话自己的轮次共用消息；去重索引只属于对话自己的轮次。
		return nil
	}
	for _, msg := range item.AllMessages() {
		if msg.ID == "" {
			continue
		}
		if _, err := tx.Exec(
			"INSERT INTO round_message_ids (message_id, subscription_id, item_id) VALUES (?, ?, ?) "+
				"ON CONFLICT(message_id) DO UPDATE SET subscription_id = excluded.subscription_id, item_id = excluded.item_id",
			msg.ID, item.SubscriptionID, item.ID,
		); err != nil {
			return err
		}
	}
	return nil
}

// inboxMessageIDsPresent returns the subset of messageIDs that are currently
// indexed for subscriptionID in the durable dedup index. One IN query serves
// a whole ingest batch: ingest is a single-threaded serial pipeline, so a
// batch point lookup under Store.mu replaces the old in-memory msgIndex
// without any concurrency concerns.
func (b *sqliteBackend) inboxMessageIDsPresent(subscriptionID string, messageIDs []string) (map[string]bool, error) {
	if b == nil || b.db == nil {
		return nil, ErrStoreClosed
	}
	found := make(map[string]bool, len(messageIDs))
	if len(messageIDs) == 0 {
		return found, nil
	}
	const chunk = 500 // stay well below SQLite's bound-parameter limits
	for start := 0; start < len(messageIDs); start += chunk {
		end := start + chunk
		if end > len(messageIDs) {
			end = len(messageIDs)
		}
		batch := messageIDs[start:end]
		placeholders := make([]string, len(batch))
		args := make([]any, len(batch)+1)
		args[0] = subscriptionID
		for i, id := range batch {
			placeholders[i] = "?"
			args[i+1] = id
		}
		query := "SELECT message_id FROM round_message_ids WHERE subscription_id = ? AND message_id IN (" + strings.Join(placeholders, ",") + ")"
		rows, err := b.db.Query(query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			found[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (b *sqliteBackend) deleteInboxItem(tx *sql.Tx, id string) error {
	_, err := tx.Exec("DELETE FROM inbox WHERE id = ?", id)
	return err
}

// loadInboxItem reads one persisted inbox row back into memory. It serves the
// on-demand read-back path for rounds evicted from State.Inbox: eviction only
// drops the in-memory copy, the SQLite row stays authoritative.
func (b *sqliteBackend) loadInboxItem(id string) (*InboxItem, error) {
	if b == nil || b.db == nil {
		return nil, ErrStoreClosed
	}
	var data string
	err := b.db.QueryRow("SELECT data FROM inbox WHERE id = ?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bridge: read inbox item %q: %w", id, err)
	}
	item := &InboxItem{}
	if err := json.Unmarshal([]byte(data), item); err != nil {
		return nil, fmt.Errorf("bridge: decode inbox item %q: %w", id, err)
	}
	if item.Revision < 1 {
		item.Revision = 1
	}
	return item, nil
}

// loadInboxItems reads an independent archive snapshot. It must finish its SQL
// read before the caller takes Store.mu to overlay the latest resident objects.
func (b *sqliteBackend) loadInboxItems(subID string) (map[string]*InboxItem, error) {
	return b.loadInboxItemsContext(context.Background(), subID)
}

func (b *sqliteBackend) loadInboxItemsContext(ctx context.Context, subID string) (map[string]*InboxItem, error) {
	query := "SELECT id, data FROM inbox"
	var args []any
	if subID != "" {
		query += " WHERE json_extract(data, '$.subscription_id') = ?"
		args = append(args, subID)
	}
	return b.queryInboxItemsContext(ctx, query, args...)
}

// queryInboxItemsContext decodes the rows of one "SELECT id, data FROM inbox ..." query.
func (b *sqliteBackend) queryInboxItemsContext(ctx context.Context, query string, args ...any) (map[string]*InboxItem, error) {
	if b == nil || b.readDB == nil {
		return nil, ErrStoreClosed
	}
	rows, err := b.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	raw := map[string]string{}
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		raw[id] = data
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	items := make(map[string]*InboxItem, len(raw))
	for id, data := range raw {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item := &InboxItem{}
		if err := json.Unmarshal([]byte(data), item); err != nil {
			return nil, fmt.Errorf("bridge: decode inbox item %q: %w", id, err)
		}
		if item.Revision < 1 {
			item.Revision = 1
		}
		items[id] = item
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// inboxRowsExist reports which of the given IDs currently have a durable inbox
// row. Eviction uses it as the "already persisted" gate: a round whose row is
// missing must stay in memory, because dropping it there would lose data.
func (b *sqliteBackend) inboxRowsExist(ids []string) (map[string]bool, error) {
	if b == nil || b.db == nil {
		return nil, ErrStoreClosed
	}
	found := make(map[string]bool, len(ids))
	const chunk = 500 // stay well below SQLite's bound-parameter limits
	for start := 0; start < len(ids); start += chunk {
		end := start + chunk
		if end > len(ids) {
			end = len(ids)
		}
		batch := ids[start:end]
		placeholders := make([]string, len(batch))
		args := make([]any, len(batch))
		for i, id := range batch {
			placeholders[i] = "?"
			args[i] = id
		}
		query := "SELECT id FROM inbox WHERE id IN (" + strings.Join(placeholders, ",") + ")"
		rows, err := b.db.Query(query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			found[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (b *sqliteBackend) persistMission(tx *sql.Tx, id string, aggregate *MissionAggregate) error {
	aggregateID := ""
	if aggregate != nil {
		aggregateID = aggregate.Mission.ID
	}
	if aggregate == nil || aggregateID != id {
		return fmt.Errorf("bridge: persist mission row %q with aggregate id %q", id, aggregateID)
	}
	data, err := json.Marshal(aggregate)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO missions (id, data) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data", id, string(data))
	return err
}

func (b *sqliteBackend) persistCursors(tx *sql.Tx, subID string, ids []string) error {
	if ids == nil {
		ids = []string{}
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO cursors (subscription_id, message_ids) VALUES (?, ?) ON CONFLICT(subscription_id) DO UPDATE SET message_ids = excluded.message_ids", subID, string(data))
	return err
}

func createMissionSchemaTx(tx *sql.Tx) error {
	_, err := tx.Exec("CREATE TABLE IF NOT EXISTS missions (id TEXT PRIMARY KEY, data TEXT NOT NULL)")
	if err != nil {
		return err
	}
	return createMissionRecordSchema(tx)
}

// initializeFreshSchema publishes the v11 state and event inbox atomically.
// The same restartable archive migration then runs on fresh and existing
// installations before Store can accept a caller.
func (b *sqliteBackend) initializeFreshSchema() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := createMissionSchemaTx(tx); err != nil {
		return fmt.Errorf("bridge: create state.db mission schema: %w", err)
	}
	if err := createUsageSchemaTx(tx); err != nil {
		return err
	}
	if err := createProgramNotificationSchemaTx(tx); err != nil {
		return fmt.Errorf("bridge: create state.db program notification schema: %w", err)
	}
	if err := createCCSchemaTx(tx); err != nil {
		return fmt.Errorf("bridge: create state.db cc schema: %w", err)
	}
	if err := createStandChatSchemaTx(tx); err != nil {
		return fmt.Errorf("bridge: create state.db stand chat schema: %w", err)
	}
	if err := createPluginsSchemaTx(tx); err != nil {
		return fmt.Errorf("bridge: create state.db plugins schema: %w", err)
	}
	if err := eventinbox.CreateSchemaTx(tx); err != nil {
		return fmt.Errorf("bridge: create state.db event inbox schema: %w", err)
	}
	if _, err := tx.Exec(
		"INSERT INTO meta (key, value) VALUES ('migrated', ?), (?, ?)",
		migrationMarkerFresh, metaSchemaVersion, sqliteV11SchemaVersion,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateSQLiteV1ToV2 is the only accepted in-place schema upgrade. DDL and
// the version fence share one SQLite transaction, so an older binary always
// sees version 2 before it could run a full-state save that drops Mission data.
func (b *sqliteBackend) migrateSQLiteV1ToV2() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version string
	if err := tx.QueryRow("SELECT value FROM meta WHERE key = ?", metaSchemaVersion).Scan(&version); err != nil {
		return fmt.Errorf("bridge: read state.db schema during v1 to v2 migration: %w", err)
	}
	if version != sqliteLegacyV1SchemaVersion {
		return fmt.Errorf("bridge: state.db schema changed during migration: got %q, want %q", version, sqliteLegacyV1SchemaVersion)
	}
	if err := createMissionSchemaTx(tx); err != nil {
		return fmt.Errorf("bridge: migrate state.db v1 to v2: %w", err)
	}
	result, err := tx.Exec("UPDATE meta SET value = ? WHERE key = ? AND value = ?", sqliteV2SchemaVersion, metaSchemaVersion, sqliteLegacyV1SchemaVersion)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return fmt.Errorf("bridge: state.db v1 to v2 migration lost schema CAS")
	}
	return tx.Commit()
}

// migrateSQLiteV2ToV3 adds the durable round_message_ids dedup index and
// backfills it from every existing inbox row. DDL, backfill and the version
// fence share one transaction: a crash leaves either the old version 2
// database (safe to retry) or a complete version 3 database. The backfill
// decodes rows one at a time so startup memory stays independent of how
// much identity data is rewritten.
func (b *sqliteBackend) migrateSQLiteV2ToV3() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version string
	if err := tx.QueryRow("SELECT value FROM meta WHERE key = ?", metaSchemaVersion).Scan(&version); err != nil {
		return fmt.Errorf("bridge: read state.db schema during v2 to v3 migration: %w", err)
	}
	if version != sqliteV2SchemaVersion {
		return fmt.Errorf("bridge: state.db schema changed during migration: got %q, want %q", version, sqliteV2SchemaVersion)
	}
	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS round_message_ids (
  message_id TEXT PRIMARY KEY,
  subscription_id TEXT NOT NULL,
  item_id TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_round_message_ids_sub ON round_message_ids (subscription_id);
`); err != nil {
		return fmt.Errorf("bridge: migrate state.db v2 to v3: %w", err)
	}
	rows, err := tx.Query("SELECT data FROM inbox")
	if err != nil {
		return fmt.Errorf("bridge: migrate state.db v2 to v3: read inbox: %w", err)
	}
	type identityRow struct{ messageID, subscriptionID, itemID string }
	// Only the small identity tuples survive the cursor loop; the decoded
	// round payloads are dropped immediately, so migration memory does not
	// scale with archive size.
	identities := make([]identityRow, 0, 256)
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			rows.Close()
			return fmt.Errorf("bridge: migrate state.db v2 to v3: scan inbox: %w", err)
		}
		item := &InboxItem{}
		if err := json.Unmarshal([]byte(data), item); err != nil {
			rows.Close()
			return fmt.Errorf("bridge: migrate state.db v2 to v3: decode inbox row: %w", err)
		}
		for _, msg := range item.AllMessages() {
			if msg.ID != "" {
				identities = append(identities, identityRow{msg.ID, item.SubscriptionID, item.ID})
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("bridge: migrate state.db v2 to v3: iterate inbox: %w", err)
	}
	for _, identity := range identities {
		if _, err := tx.Exec(
			"INSERT INTO round_message_ids (message_id, subscription_id, item_id) VALUES (?, ?, ?) "+
				"ON CONFLICT(message_id) DO UPDATE SET subscription_id = excluded.subscription_id, item_id = excluded.item_id",
			identity.messageID, identity.subscriptionID, identity.itemID,
		); err != nil {
			return fmt.Errorf("bridge: migrate state.db v2 to v3: backfill dedup index: %w", err)
		}
	}
	result, err := tx.Exec("UPDATE meta SET value = ? WHERE key = ? AND value = ?", sqliteV3SchemaVersion, metaSchemaVersion, sqliteV2SchemaVersion)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return fmt.Errorf("bridge: state.db v2 to v3 migration lost schema CAS")
	}
	return tx.Commit()
}

// loadState reads state from SQLite into a fresh State struct. Inbox rows
// are decoded one at a time; only residency-worthy rounds (see
// residencyWanted) stay fully resident, the rest are reduced to summaries so
// startup memory does not scale with archive size. A zero cutoff keeps the
// legacy full load.
func (b *sqliteBackend) loadState(cutoff time.Time) (*State, map[string]inboxSummary, error) {
	st, summaries, _, err := b.loadStateWithMetadata(cutoff)
	return st, summaries, err
}

// loadStateWithMetadata additionally builds compact archive-wide projections
// while each inbox row is already decoded. This preserves minimal residency:
// archived InboxItem bodies are still discarded after their summary and Proxy
// provider-session identities have been extracted.
func (b *sqliteBackend) loadStateWithMetadata(cutoff time.Time) (*State, map[string]inboxSummary, map[string]struct{}, error) {
	st := &State{
		Sessions:                    map[string]string{},
		SessionAgents:               map[string]string{},
		SessionConfigHashes:         map[string]string{},
		Cursors:                     map[string][]string{},
		VerifiedMentions:            map[string][]string{},
		PollCursors:                 map[string]PollCursor{},
		ConversationScanCursors:     map[string]int64{},
		ProfileIngestCursors:        map[string]int64{},
		SubscriptionIngestIssues:    map[string]SubscriptionIngestIssue{},
		PendingDefaultGroupMentions: map[string]PendingDefaultGroupMention{},
		Inbox:                       map[string]*InboxItem{},
		Missions:                    map[string]*MissionAggregate{},
	}
	summaries := map[string]inboxSummary{}
	proxyProviderSessionIDs := map[string]struct{}{}
	rows, err := b.db.Query("SELECT key, value FROM kv")
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, nil, nil, err
		}
		if err := decodeKV(st, key, value); err != nil {
			return nil, nil, nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}

	cursorRows, err := b.db.Query("SELECT subscription_id, message_ids FROM cursors")
	if err != nil {
		return nil, nil, nil, err
	}
	defer cursorRows.Close()
	for cursorRows.Next() {
		var subID, data string
		if err := cursorRows.Scan(&subID, &data); err != nil {
			return nil, nil, nil, err
		}
		var ids []string
		if err := json.Unmarshal([]byte(data), &ids); err != nil {
			return nil, nil, nil, fmt.Errorf("bridge: decode cursors for %q: %w", subID, err)
		}
		st.Cursors[subID] = ids
	}
	if err := cursorRows.Err(); err != nil {
		return nil, nil, nil, err
	}

	inboxRows, err := b.db.Query("SELECT id, data FROM inbox")
	if err != nil {
		return nil, nil, nil, err
	}
	defer inboxRows.Close()
	for inboxRows.Next() {
		var id, data string
		if err := inboxRows.Scan(&id, &data); err != nil {
			return nil, nil, nil, err
		}
		item := &InboxItem{}
		if err := json.Unmarshal([]byte(data), item); err != nil {
			return nil, nil, nil, fmt.Errorf("bridge: decode inbox item %q: %w", id, err)
		}
		rememberProxyProviderSessionIDs(proxyProviderSessionIDs, item)
		if item.Revision < 1 {
			item.Revision = 1
		}
		if residencyWanted(item, cutoff) {
			st.Inbox[id] = item
		} else {
			summaries[id] = summarizeInboxItem(item)
		}
	}
	if err := inboxRows.Err(); err != nil {
		return nil, nil, nil, err
	}

	missionRows, err := b.db.Query("SELECT id, data FROM missions")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("bridge: read missions: %w", err)
	}
	defer missionRows.Close()
	for missionRows.Next() {
		var id, data string
		if err := missionRows.Scan(&id, &data); err != nil {
			return nil, nil, nil, err
		}
		aggregate := &MissionAggregate{}
		if err := json.Unmarshal([]byte(data), aggregate); err != nil {
			return nil, nil, nil, fmt.Errorf("bridge: decode mission %q: %w", id, err)
		}
		if aggregate.Mission.ID != id {
			return nil, nil, nil, fmt.Errorf("bridge: mission row %q contains aggregate id %q", id, aggregate.Mission.ID)
		}
		st.Missions[id] = aggregate
	}
	if err := missionRows.Err(); err != nil {
		return nil, nil, nil, err
	}
	// A stored JSON null decodes to a nil map and would panic on first write;
	// restore every category to a writable empty map (legacy loader parity).
	normalizeState(st)
	recordRows, err := b.db.Query("SELECT id,data FROM mission_records")
	if err != nil {
		return nil, nil, nil, err
	}
	st.MissionRecords = map[string]*MissionRecord{}
	for recordRows.Next() {
		var id string
		var data []byte
		if err := recordRows.Scan(&id, &data); err != nil {
			recordRows.Close()
			return nil, nil, nil, err
		}
		var r MissionRecord
		if err := json.Unmarshal(data, &r); err != nil {
			recordRows.Close()
			return nil, nil, nil, err
		}
		if r.ID != id {
			recordRows.Close()
			return nil, nil, nil, fmt.Errorf("mission record ID mismatch")
		}
		st.MissionRecords[id] = &r
	}
	err = recordRows.Err()
	recordRows.Close()
	if err != nil {
		return nil, nil, nil, err
	}
	return st, summaries, proxyProviderSessionIDs, nil
}

func decodeKV(st *State, key, value string) error {
	switch key {
	case "talks":
		return json.Unmarshal([]byte(value), &st.Talks)
	case "sessions":
		return json.Unmarshal([]byte(value), &st.Sessions)
	case "session_agents":
		return json.Unmarshal([]byte(value), &st.SessionAgents)
	case "prompt_hashes":
		return json.Unmarshal([]byte(value), &st.PromptHashes)
	case "session_config_hashes":
		return json.Unmarshal([]byte(value), &st.SessionConfigHashes)
	case "verified_mentions":
		return json.Unmarshal([]byte(value), &st.VerifiedMentions)
	case "poll_cursors":
		return json.Unmarshal([]byte(value), &st.PollCursors)
	case "conversation_scan_cursors":
		return json.Unmarshal([]byte(value), &st.ConversationScanCursors)
	case "profile_ingest_cursors":
		return json.Unmarshal([]byte(value), &st.ProfileIngestCursors)
	case "subscription_ingest_issues":
		return json.Unmarshal([]byte(value), &st.SubscriptionIngestIssues)
	case "pending_default_group_mentions":
		return json.Unmarshal([]byte(value), &st.PendingDefaultGroupMentions)
	case "self_info":
		return json.Unmarshal([]byte(value), &st.SelfInfo)
	case "platform_self_info":
		return json.Unmarshal([]byte(value), &st.PlatformSelfInfo)
	case "profile_self_info":
		return json.Unmarshal([]byte(value), &st.ProfileSelfInfo)
	}
	return nil
}

// persistFullState writes the entire state in one transaction. Used by
// migration and batch operations (subscription ID migration, orphan adoption).
func (b *sqliteBackend) persistFullState(st *State) error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := b.writeFullStateTx(tx, st); err != nil {
		return err
	}
	return tx.Commit()
}

func readSubscriptionMigrationSnapshotTx(tx *sql.Tx, snapshot *subscriptionMigrationState) error {
	rows, err := tx.Query("SELECT key,value FROM meta WHERE key GLOB 'subscription_cleanup_cutoff:*' OR key GLOB 'subscription_cleanup_item:*'")
	if err != nil {
		return err
	}
	snapshot.cleanupMetadata = map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			rows.Close()
			return err
		}
		snapshot.cleanupMetadata[key] = value
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = tx.Query("SELECT message_id,subscription_id,item_id FROM round_message_ids")
	if err != nil {
		return err
	}
	for rows.Next() {
		var row subscriptionMigrationMessageID
		if err := rows.Scan(&row.messageID, &row.subscriptionID, &row.itemID); err != nil {
			rows.Close()
			return err
		}
		snapshot.roundMessageIDs = append(snapshot.roundMessageIDs, row)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = tx.Query("SELECT dedup_key,source,subscription_id,request_id,body_hash,item_id,created_at FROM program_notifications")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var row subscriptionMigrationNotification
		if err := rows.Scan(&row.dedupKey, &row.source, &row.subscriptionID, &row.requestID, &row.bodyHash, &row.itemID, &row.createdAt); err != nil {
			return err
		}
		snapshot.programNotifications = append(snapshot.programNotifications, row)
	}
	return rows.Err()
}

func (b *sqliteBackend) restoreSubscriptionMigrationSnapshotTx(tx *sql.Tx, snapshot *subscriptionMigrationState, st *State) error {
	current, err := snapshotBindings(tx)
	if err != nil {
		return err
	}
	for id, sid := range snapshot.archiveBindings {
		if current[id] == sid {
			continue
		}
		if current[id] == "" {
			return errors.New("missing archive binding during subscription rollback")
		}
		if err := moveIMEventsTx(tx, current[id], sid, messageProgress{}, messageProgress{}); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE message_bindings SET subscription_id=? WHERE binding_id=?", sid, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("DELETE FROM meta WHERE key GLOB 'subscription_cleanup_cutoff:*' OR key GLOB 'subscription_cleanup_item:*'"); err != nil {
		return err
	}
	for key, value := range snapshot.cleanupMetadata {
		if _, err := tx.Exec("INSERT INTO meta(key,value) VALUES(?,?)", key, value); err != nil {
			return err
		}
	}
	// Only existing row identities may change before the ordinary cleanup barrier checks bodies.
	for id, item := range st.Inbox {
		if _, err := tx.Exec("UPDATE inbox SET data=json_set(data, '$.subscription_id', ?) WHERE id=?", item.SubscriptionID, id); err != nil {
			return err
		}
	}
	if err := b.writeFullStateTx(tx, st); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM round_message_ids"); err != nil {
		return err
	}
	for _, row := range snapshot.roundMessageIDs {
		if _, err := tx.Exec("INSERT INTO round_message_ids(message_id,subscription_id,item_id) VALUES(?,?,?)", row.messageID, row.subscriptionID, row.itemID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("DELETE FROM program_notifications"); err != nil {
		return err
	}
	for _, row := range snapshot.programNotifications {
		if _, err := tx.Exec("INSERT INTO program_notifications(dedup_key,source,subscription_id,request_id,body_hash,item_id,created_at) VALUES(?,?,?,?,?,?,?)", row.dedupKey, row.source, row.subscriptionID, row.requestID, row.bodyHash, row.itemID, row.createdAt); err != nil {
			return err
		}
	}
	return nil
}

// Cleanup fences must commit with the candidate, even when State has no matching rows.
func (b *sqliteBackend) writeSubscriptionMigrationTx(tx *sql.Tx, st *State, oldID, newID string) (time.Time, error) {
	// Retained history may change identity, but still passes the ordinary body-write barrier.
	if _, err := tx.Exec("UPDATE inbox SET data=json_set(data, '$.subscription_id', ?) WHERE json_extract(data, '$.subscription_id')=?", newID, oldID); err != nil {
		return time.Time{}, fmt.Errorf("migrate inbox subscription identity: %w", err)
	}
	var cutoffMillis int64
	for _, sid := range []string{oldID, newID} {
		var value string
		err := tx.QueryRow("SELECT value FROM meta WHERE key=?", cleanupCutoffPrefix+sid).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("read subscription migration cutoff: %w", err)
		}
		millis, err := strconv.ParseInt(value, 10, 64)
		if err != nil || millis <= 0 {
			return time.Time{}, errors.New("bridge: 清理截止水位损坏")
		}
		cutoffMillis = max(cutoffMillis, millis)
	}
	var cutoff time.Time
	if cutoffMillis > 0 {
		cutoff = time.UnixMilli(cutoffMillis)
		// Retain the old fence against replay; merge cutoffs numerically, not by text width.
		if _, err := tx.Exec("INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", cleanupCutoffPrefix+newID, fmt.Sprintf("%020d", cutoffMillis)); err != nil {
			return time.Time{}, fmt.Errorf("migrate subscription cleanup cutoff: %w", err)
		}
	}
	if _, err := tx.Exec("UPDATE meta SET value=? WHERE key GLOB 'subscription_cleanup_item:*' AND value=?", newID, oldID); err != nil {
		return time.Time{}, fmt.Errorf("migrate subscription cleanup item tombstones: %w", err)
	}
	// Deleted rounds have no Inbox candidate to re-index, but their durable
	// message IDs must remain visible to ingest under the new subscription ID.
	if _, err := tx.Exec("UPDATE round_message_ids SET subscription_id=? WHERE subscription_id=?", newID, oldID); err != nil {
		return time.Time{}, fmt.Errorf("migrate subscription message dedup: %w", err)
	}
	if err := b.writeFullStateTx(tx, st); err != nil {
		return time.Time{}, err
	}
	return cutoff, nil
}

func (b *sqliteBackend) writeFullStateTx(tx *sql.Tx, st *State) error {
	if err := createMissionSchemaTx(tx); err != nil {
		return err
	}
	// JSON import goes through here before the message migration. Normal saves
	// must never recreate, truncate or change ownership of the archive.
	if err := createUsageSchemaTx(tx); err != nil {
		return err
	}
	if err := createProgramNotificationSchemaTx(tx); err != nil {
		return err
	}
	if err := createCCSchemaTx(tx); err != nil {
		return err
	}
	if err := createStandChatSchemaTx(tx); err != nil {
		return err
	}
	if err := createPluginsSchemaTx(tx); err != nil {
		return err
	}
	if err := eventinbox.CreateSchemaTx(tx); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM kv"); err != nil {
		return err
	}
	// Deliberately no DELETE FROM inbox: terminal rounds may be evicted from
	// the in-memory State while their rows must remain the durable archive.
	// Full-state saves therefore upsert only the resident rows; absence from
	// st.Inbox no longer means "delete the row" (issue #688576). kv, cursors
	// and missions stay fully resident in memory, so their DELETE+rewrite
	// semantics are unchanged.
	if _, err := tx.Exec("DELETE FROM cursors"); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM missions"); err != nil {
		return err
	}
	if err := b.persistKV(tx, "talks", st.Talks); err != nil {
		return err
	}
	if err := b.persistKV(tx, "sessions", st.Sessions); err != nil {
		return err
	}
	if err := b.persistKV(tx, "session_agents", st.SessionAgents); err != nil {
		return err
	}
	if err := b.persistKV(tx, "prompt_hashes", st.PromptHashes); err != nil {
		return err
	}
	if err := b.persistKV(tx, "session_config_hashes", st.SessionConfigHashes); err != nil {
		return err
	}
	if err := b.persistKV(tx, "verified_mentions", st.VerifiedMentions); err != nil {
		return err
	}
	if err := b.persistKV(tx, "poll_cursors", st.PollCursors); err != nil {
		return err
	}
	if err := b.persistKV(tx, "conversation_scan_cursors", st.ConversationScanCursors); err != nil {
		return err
	}
	if err := b.persistKV(tx, "profile_ingest_cursors", st.ProfileIngestCursors); err != nil {
		return err
	}
	if err := b.persistKV(tx, "subscription_ingest_issues", st.SubscriptionIngestIssues); err != nil {
		return err
	}
	if err := b.persistKV(tx, "pending_default_group_mentions", st.PendingDefaultGroupMentions); err != nil {
		return err
	}
	if st.SelfInfo != nil {
		if err := b.persistKV(tx, "self_info", st.SelfInfo); err != nil {
			return err
		}
	}
	if err := b.persistKV(tx, "profile_self_info", st.ProfileSelfInfo); err != nil {
		return err
	}
	if err := b.persistKV(tx, "platform_self_info", st.PlatformSelfInfo); err != nil {
		return err
	}
	for subID, ids := range st.Cursors {
		if err := b.persistCursors(tx, subID, ids); err != nil {
			return err
		}
	}
	for id, item := range st.Inbox {
		if _, err := b.persistInboxItem(tx, id, item); err != nil {
			return err
		}
	}
	// round_message_ids rows for rounds that are no longer in st.Inbox
	// (archived after eviction or a narrowed startup load) are deliberately
	// kept: historical message IDs must never leave the dedup query range.
	if _, err := tx.Exec("DELETE FROM mission_records"); err != nil {
		return err
	}
	for _, r := range st.MissionRecords {
		if err := writeMissionRecord(context.Background(), tx, r); err != nil {
			return err
		}
	}
	for id, aggregate := range st.Missions {
		if err := b.persistMission(tx, id, aggregate); err != nil {
			return err
		}
	}
	// Only initialization and the migration coordinator publish schema versions.
	return nil
}

// migrateStateJSON imports state.json into SQLite under the exclusive
// data-dir lock. The original file is preserved as an immutable backup and
// never modified. On failure the transaction rolls back; the state.db schema
// skeleton may remain, but it has no committed migration marker or imported
// rows, so the next startup retries safely.
func migrateStateJSON(dataDir string, backend *sqliteBackend) (retErr error) {
	jsonPath := filepath.Join(dataDir, "state.json")
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		return fmt.Errorf("bridge: migration read state.json: %w", err)
	}
	st := &State{}
	if err := json.Unmarshal(data, st); err != nil {
		return fmt.Errorf("bridge: migration parse state.json: %w", err)
	}
	normalizeState(st)

	backupPath := jsonPath + migrationBackupSuffix
	backupCreated := false
	commitAttempted := false
	if _, err := os.Stat(backupPath); os.IsNotExist(err) {
		// Immutable (0444): the backup is the rollback source and must not be
		// modified in place by this or any later process.
		if err := os.WriteFile(backupPath, data, 0o444); err != nil {
			return fmt.Errorf("bridge: migration create backup: %w", err)
		}
		backupCreated = true
	} else if err != nil {
		return fmt.Errorf("bridge: migration inspect backup: %w", err)
	}
	defer func() {
		if retErr == nil || !backupCreated || commitAttempted {
			return
		}
		if err := os.Remove(backupPath); err != nil && !os.IsNotExist(err) {
			retErr = errors.Join(retErr, fmt.Errorf("bridge: remove backup from failed migration: %w", err))
		}
	}()

	tx, err := backend.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The JSON migration must import exactly the state.json inbox set, so clear
	// any leftover rows first (writeFullStateTx itself no longer deletes inbox
	// rows, see the eviction archive invariant).
	if _, err := tx.Exec("DELETE FROM inbox"); err != nil {
		return fmt.Errorf("bridge: migration clear inbox: %w", err)
	}
	if err := backend.writeFullStateTx(tx, st); err != nil {
		return fmt.Errorf("bridge: migration import: %w", err)
	}
	if err := verifyMigrationTx(tx, st); err != nil {
		return fmt.Errorf("bridge: migration verification failed: %w", err)
	}
	if _, err := tx.Exec(
		"INSERT INTO meta (key, value) VALUES ('migrated', ?), (?, ?) "+
			"ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		migrationMarkerComplete, metaSchemaVersion, sqliteV11SchemaVersion); err != nil {
		return err
	}
	// A commit error can be ambiguous: preserve the backup as authority evidence
	// so the next startup fails closed instead of assuming the transaction lost.
	commitAttempted = true
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("bridge: migration commit: %w", err)
	}
	return nil
}

// verifyMigrationTx compares every persisted row with the normalized source
// state inside the migration transaction before it commits. Migration is a
// one-time startup path, so a full scan is preferable to sampling: it proves
// that session metadata, cursor positions, and safety-critical inbox fields
// such as revisions and action delivery fences all survived the import.
func verifyMigrationTx(tx *sql.Tx, st *State) error {
	kv := map[string]any{
		"talks":                          st.Talks,
		"sessions":                       st.Sessions,
		"session_agents":                 st.SessionAgents,
		"prompt_hashes":                  st.PromptHashes,
		"session_config_hashes":          st.SessionConfigHashes,
		"verified_mentions":              st.VerifiedMentions,
		"poll_cursors":                   st.PollCursors,
		"conversation_scan_cursors":      st.ConversationScanCursors,
		"profile_ingest_cursors":         st.ProfileIngestCursors,
		"subscription_ingest_issues":     st.SubscriptionIngestIssues,
		"pending_default_group_mentions": st.PendingDefaultGroupMentions,
	}
	if st.SelfInfo != nil {
		kv["self_info"] = st.SelfInfo
	}
	kv["profile_self_info"] = st.ProfileSelfInfo
	kv["platform_self_info"] = st.PlatformSelfInfo
	if err := verifyMigrationKVTx(tx, kv); err != nil {
		return err
	}
	if err := verifyMigrationCursorsTx(tx, st.Cursors); err != nil {
		return err
	}
	if err := verifyMigrationInboxTx(tx, st.Inbox); err != nil {
		return err
	}
	return verifyMigrationMissionsTx(tx, st.Missions)
}

func verifyMigrationKVTx(tx *sql.Tx, expected map[string]any) error {
	rows, err := tx.Query("SELECT key, value FROM kv")
	if err != nil {
		return err
	}
	defer rows.Close()

	seen := 0
	for rows.Next() {
		var key, data string
		if err := rows.Scan(&key, &data); err != nil {
			return err
		}
		value, ok := expected[key]
		if !ok {
			return fmt.Errorf("migration kv contains unexpected key %q", key)
		}
		if err := verifyMigrationJSON("kv "+key, data, value); err != nil {
			return err
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if seen != len(expected) {
		return fmt.Errorf("migration kv count mismatch: imported %d, expected %d", seen, len(expected))
	}
	return nil
}

func verifyMigrationCursorsTx(tx *sql.Tx, expected map[string][]string) error {
	rows, err := tx.Query("SELECT subscription_id, message_ids FROM cursors")
	if err != nil {
		return err
	}
	defer rows.Close()

	seen := 0
	for rows.Next() {
		var subID, data string
		if err := rows.Scan(&subID, &data); err != nil {
			return err
		}
		ids, ok := expected[subID]
		if !ok {
			return fmt.Errorf("migration cursors contain unexpected subscription %q", subID)
		}
		if ids == nil {
			ids = []string{}
		}
		if err := verifyMigrationJSON("cursor "+subID, data, ids); err != nil {
			return err
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if seen != len(expected) {
		return fmt.Errorf("migration cursors count mismatch: imported %d, expected %d", seen, len(expected))
	}
	return nil
}

func verifyMigrationInboxTx(tx *sql.Tx, expected map[string]*InboxItem) error {
	rows, err := tx.Query("SELECT id, data FROM inbox")
	if err != nil {
		return err
	}
	defer rows.Close()

	seen := 0
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return err
		}
		item, ok := expected[id]
		if !ok {
			return fmt.Errorf("migration inbox contains unexpected item %q", id)
		}
		if item == nil {
			return fmt.Errorf("migration inbox source item %q is null", id)
		}
		if err := verifyMigrationJSON("inbox "+id, data, item); err != nil {
			return err
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if seen != len(expected) {
		return fmt.Errorf("migration inbox count mismatch: imported %d, expected %d", seen, len(expected))
	}
	return nil
}

func verifyMigrationMissionsTx(tx *sql.Tx, expected map[string]*MissionAggregate) error {
	rows, err := tx.Query("SELECT id, data FROM missions")
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return err
		}
		aggregate, ok := expected[id]
		if !ok {
			return fmt.Errorf("migration missions contain unexpected id %q", id)
		}
		if aggregate == nil {
			return fmt.Errorf("migration mission source %q is null", id)
		}
		if err := verifyMigrationJSON("mission "+id, data, aggregate); err != nil {
			return err
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if seen != len(expected) {
		return fmt.Errorf("migration mission count mismatch: imported %d, expected %d", seen, len(expected))
	}
	return nil
}

func verifyMigrationJSON(label, actual string, expected any) error {
	data, err := json.Marshal(expected)
	if err != nil {
		return fmt.Errorf("migration encode expected %s: %w", label, err)
	}
	if actual != string(data) {
		return fmt.Errorf("migration %s content mismatch", label)
	}
	return nil
}

func normalizeState(st *State) {
	if st.Talks == nil {
		st.Talks = map[string]*TalkRecord{}
	}
	if st.Sessions == nil {
		st.Sessions = map[string]string{}
	}
	if st.SessionAgents == nil {
		st.SessionAgents = map[string]string{}
	}
	if st.PromptHashes == nil {
		st.PromptHashes = map[string]string{}
	}
	if st.SessionConfigHashes == nil {
		st.SessionConfigHashes = map[string]string{}
	}
	if st.Cursors == nil {
		st.Cursors = map[string][]string{}
	}
	if st.VerifiedMentions == nil {
		st.VerifiedMentions = map[string][]string{}
	}
	if st.PollCursors == nil {
		st.PollCursors = map[string]PollCursor{}
	}
	if st.ConversationScanCursors == nil {
		st.ConversationScanCursors = map[string]int64{}
	}
	if st.ProfileIngestCursors == nil {
		st.ProfileIngestCursors = map[string]int64{}
	}
	if st.SubscriptionIngestIssues == nil {
		st.SubscriptionIngestIssues = map[string]SubscriptionIngestIssue{}
	}
	if st.PendingDefaultGroupMentions == nil {
		st.PendingDefaultGroupMentions = map[string]PendingDefaultGroupMention{}
	}
	if st.Inbox == nil {
		st.Inbox = map[string]*InboxItem{}
	}
	if st.MissionRecords == nil {
		st.MissionRecords = map[string]*MissionRecord{}
	}
	if st.Missions == nil {
		st.Missions = map[string]*MissionAggregate{}
	}
	for _, item := range st.Inbox {
		if item != nil && item.Revision < 1 {
			item.Revision = 1
		}
	}
}
