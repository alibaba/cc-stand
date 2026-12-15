package bridge

// Semantic inbox indexes (L2, R4/R5/R8): durable SQLite lookups that free
// full-history validation from the resident set. All indexes are maintained
// inside the same transaction as the inbox row they describe
// (persistInboxItem), so a committed round always carries its semantic
// identities and a rollback never leaks partial index state.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

const sqliteV3SchemaVersion = "3"

// createSemanticIndexSchemaTx creates the L2 index tables.
func createSemanticIndexSchemaTx(tx *sql.Tx) error {
	_, err := tx.Exec(`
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
`)
	return err
}

// missionLinkIndexKey derives the idempotency key for MissionLink equality:
// every field participates, mirroring the struct-value comparison it
// replaces. MissionLink is immutable once written, so the key is stable.
func missionLinkIndexKey(link *MissionLink) string {
	if link == nil {
		return ""
	}
	return strings.Join([]string{
		link.MissionID,
		link.StepID,
		string(link.Kind),
		link.WorkKey,
		link.AssignmentRef,
		link.EndpointRef,
	}, "\x00")
}

// maintainSemanticIndexesTx rewrites the semantic index rows for one item:
// delete-then-insert keeps the index exactly in sync with the row's current
// content (plans replaced, attempts settled, reactions removed).
func maintainSemanticIndexesTx(tx *sql.Tx, item *InboxItem) error {
	if item == nil {
		return nil
	}
	if _, err := tx.Exec("DELETE FROM todo_intent_index WHERE item_id = ?", item.ID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM action_plan_index WHERE item_id = ?", item.ID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM mission_link_index WHERE item_id = ?", item.ID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM reaction_pending_index WHERE item_id = ?", item.ID); err != nil {
		return err
	}
	if plan := item.ActionPlan; plan != nil && strings.TrimSpace(plan.PlanID) != "" {
		if _, err := tx.Exec("INSERT INTO action_plan_index (plan_id, item_id) VALUES (?, ?) ON CONFLICT(plan_id) DO UPDATE SET item_id = excluded.item_id", plan.PlanID, item.ID); err != nil {
			return err
		}
		for _, action := range plan.Actions {
			if action.Type != ActionTypeTodoCreate || strings.TrimSpace(action.TodoIntentKey) == "" {
				continue
			}
			attempt := itemActionAttempt(item, action.ActionID)
			status := ""
			resourceID := ""
			if attempt != nil {
				status = string(attempt.Status)
				resourceID = attempt.ResourceID
			}
			if _, err := tx.Exec(
				"INSERT INTO todo_intent_index (item_id, action_id, intent_key, payload_hash, attempt_status, resource_id) VALUES (?, ?, ?, ?, ?, ?)",
				item.ID, action.ActionID, action.TodoIntentKey, todoPayloadHash(action), status, resourceID,
			); err != nil {
				return err
			}
		}
	}
	if item.MissionLink != nil {
		if key := missionLinkIndexKey(item.MissionLink); key != "" {
			if _, err := tx.Exec("INSERT INTO mission_link_index (link_key, item_id, mission_id) VALUES (?, ?, ?) ON CONFLICT(link_key) DO UPDATE SET item_id = excluded.item_id, mission_id = excluded.mission_id", key, item.ID, item.MissionLink.MissionID); err != nil {
				return err
			}
		}
	}
	if roundHasPendingReactionCleanup(item) {
		if _, err := tx.Exec("INSERT INTO reaction_pending_index (item_id) VALUES (?)", item.ID); err != nil {
			return err
		}
	}
	return nil
}

// migrateSQLiteV3ToV4 adds the semantic index tables and backfills them from
// every archived inbox row inside one CAS-fenced transaction, mirroring the
// earlier schema migrations. Pass one collects only row IDs while the cursor
// is open; pass two decodes and indexes one row at a time after closing it,
// so migration memory stays bounded regardless of archive size.
func (b *sqliteBackend) migrateSQLiteV3ToV4() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version string
	if err := tx.QueryRow("SELECT value FROM meta WHERE key = ?", metaSchemaVersion).Scan(&version); err != nil {
		return fmt.Errorf("bridge: read state.db schema during v3 to v4 migration: %w", err)
	}
	if version != sqliteV3SchemaVersion {
		return fmt.Errorf("bridge: state.db schema changed during migration: got %q, want %q", version, sqliteV3SchemaVersion)
	}
	if err := createSemanticIndexSchemaTx(tx); err != nil {
		return fmt.Errorf("bridge: migrate state.db v3 to v4: %w", err)
	}
	rows, err := tx.Query("SELECT id FROM inbox")
	if err != nil {
		return fmt.Errorf("bridge: migrate state.db v3 to v4: read inbox: %w", err)
	}
	ids := make([]string, 0, 256)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("bridge: migrate state.db v3 to v4: scan inbox: %w", err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("bridge: migrate state.db v3 to v4: iterate inbox: %w", err)
	}
	for _, id := range ids {
		var data string
		if err := tx.QueryRow("SELECT data FROM inbox WHERE id = ?", id).Scan(&data); err != nil {
			return fmt.Errorf("bridge: migrate state.db v3 to v4: read inbox row %q: %w", id, err)
		}
		item := &InboxItem{}
		if err := json.Unmarshal([]byte(data), item); err != nil {
			return fmt.Errorf("bridge: migrate state.db v3 to v4: decode inbox row %q: %w", id, err)
		}
		if err := maintainSemanticIndexesTx(tx, item); err != nil {
			return fmt.Errorf("bridge: migrate state.db v3 to v4: backfill semantic indexes: %w", err)
		}
	}
	result, err := tx.Exec("UPDATE meta SET value = ? WHERE key = ? AND value = ?", sqliteV4SchemaVersion, metaSchemaVersion, sqliteV3SchemaVersion)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return fmt.Errorf("bridge: state.db v3 to v4 migration lost schema CAS")
	}
	return tx.Commit()
}

// TodoIntentIndexEntry is one indexed TodoCreate action of a persisted plan.
type TodoIntentIndexEntry struct {
	ItemID      string
	ActionID    string
	PayloadHash string
	Status      ActionDeliveryStatus
	ResourceID  string
}

// TodoIntentEntries returns every indexed TodoCreate action carrying
// intentKey, across the full archived history.
func (b *sqliteBackend) todoIntentEntries(intentKey string) ([]TodoIntentIndexEntry, error) {
	if b == nil || b.db == nil {
		return nil, ErrStoreClosed
	}
	rows, err := b.db.Query(`SELECT item_id, action_id, payload_hash, attempt_status, resource_id FROM todo_intent_index WHERE intent_key = ?
UNION ALL
SELECT json_extract(value,'$.item_id'),json_extract(value,'$.action_id'),json_extract(value,'$.payload_hash'),json_extract(value,'$.attempt_status'),json_extract(value,'$.resource_id')
FROM meta WHERE key >= ? AND key < ?`, intentKey, "subscription_cleanup_todo:"+intentKey+":", "subscription_cleanup_todo:"+intentKey+";")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []TodoIntentIndexEntry{}
	for rows.Next() {
		var entry TodoIntentIndexEntry
		var status string
		if err := rows.Scan(&entry.ItemID, &entry.ActionID, &entry.PayloadHash, &status, &entry.ResourceID); err != nil {
			return nil, err
		}
		entry.Status = ActionDeliveryStatus(status)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// planItemID resolves the round owning the given plan ID, if any.
func (b *sqliteBackend) planItemID(planID string) (string, bool, error) {
	if b == nil || b.db == nil {
		return "", false, ErrStoreClosed
	}
	var itemID string
	err := b.db.QueryRow("SELECT item_id FROM action_plan_index WHERE plan_id = ?", planID).Scan(&itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return itemID, true, nil
}

// missionLinkItemID resolves the round holding the given MissionLink key.
func (b *sqliteBackend) missionLinkItemID(linkKey string) (string, bool, error) {
	if b == nil || b.db == nil {
		return "", false, ErrStoreClosed
	}
	var itemID string
	err := b.db.QueryRow("SELECT item_id FROM mission_link_index WHERE link_key = ?", linkKey).Scan(&itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return itemID, true, nil
}

// reactionPendingIDs returns every round that still owes trigger-reaction
// cleanup, including archived rounds the resident scan cannot see.
func (b *sqliteBackend) reactionPendingIDs() ([]string, error) {
	if b == nil || b.db == nil {
		return nil, ErrStoreClosed
	}
	rows, err := b.db.Query("SELECT item_id FROM reaction_pending_index")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ItemByPlanID returns the round whose current ActionPlan carries planID,
// reading archived rounds back from SQLite on demand. Read-only: archived
// rows are returned as transient copies, not rehydrated into memory.
func (s *Store) ItemByPlanID(planID string) *InboxItem {
	planID = strings.TrimSpace(planID)
	if planID == "" {
		return nil
	}
	itemID, ok, err := s.db.planItemID(planID)
	if err != nil {
		slog.Warn("plan index lookup failed", "plan", planID, "error", err)
		return nil
	}
	if !ok {
		return nil
	}
	return s.ItemSnapshot(itemID)
}

// TodoIntentEntries returns every indexed TodoCreate action carrying
// intentKey across the full archived history (L2, R4).
func (s *Store) TodoIntentEntries(intentKey string) ([]TodoIntentIndexEntry, error) {
	if strings.TrimSpace(intentKey) == "" {
		return nil, nil
	}
	return s.db.todoIntentEntries(intentKey)
}

// ReactionPendingItemIDs returns rounds that still owe trigger-reaction
// cleanup, including archived ones (L2, R8). Errors degrade to an empty
// list: startup reaction retry is best-effort by design.
func (s *Store) ReactionPendingItemIDs() []string {
	ids, err := s.db.reactionPendingIDs()
	if err != nil {
		slog.Warn("reaction pending index lookup failed", "error", err)
		return nil
	}
	return ids
}
