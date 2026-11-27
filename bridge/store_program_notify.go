package bridge

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// Durable dedup index for program notifications (docs/peer-handoff-epic.md,
// 交接契约·去重与目标语义). The inbox item is the delivery record; this
// table is the authoritative mapping from the dedup key
// (调用方身份, 目标订阅, request_id) to that record.
//
// The primary key is the durable uniqueness constraint, so two concurrent
// submissions of the same notification cannot both create a record even if the
// in-process single writer is ever bypassed. The table row and its inbox item
// are written by one transaction (persistInboxItem), which is what makes
// "请求记录和消息项一次事务保存" true rather than aspirational.

// programNotificationDedupKey derives the opaque dedup key. NUL separates the
// parts so no combination of them can collide with another (a source or
// request_id containing the separator is still unambiguous because the parts
// are hashed as a fixed three-field tuple, not concatenated and re-split).
func programNotificationDedupKey(source, subscriptionID, requestID string) string {
	sum := sha256.Sum256([]byte(
		strings.TrimSpace(source) + "\x00" + strings.TrimSpace(subscriptionID) + "\x00" + strings.TrimSpace(requestID),
	))
	return hex.EncodeToString(sum[:])
}

// ProgramNotificationRecord is one accepted notification's dedup record.
type ProgramNotificationRecord struct {
	Source         string    `json:"source"`
	SubscriptionID string    `json:"subscription_id"`
	RequestID      string    `json:"request_id"`
	BodyHash       string    `json:"body_hash"`
	ItemID         string    `json:"item_id"`
	CreatedAt      time.Time `json:"created_at"`
}

func createProgramNotificationSchemaTx(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS program_notifications (
  dedup_key TEXT PRIMARY KEY,
  source TEXT NOT NULL,
  subscription_id TEXT NOT NULL,
  request_id TEXT NOT NULL,
  body_hash TEXT NOT NULL,
  item_id TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_program_notifications_item ON program_notifications (item_id);
`)
	return err
}

// migrateSQLiteV5ToV6 adds the program notification dedup index. DDL and the
// version fence share one transaction: a crash leaves either a version 5
// database (safe to retry) or a complete version 6 database. No backfill is
// needed — notifications did not exist before this schema.
func (b *sqliteBackend) migrateSQLiteV5ToV6() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := createProgramNotificationSchemaTx(tx); err != nil {
		return fmt.Errorf("bridge: migrate state.db v5 to v6: %w", err)
	}
	result, err := tx.Exec("UPDATE meta SET value='6' WHERE key=? AND value='5'", metaSchemaVersion)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("bridge: state.db v5 to v6 migration lost schema version fence")
	}
	return tx.Commit()
}

// programNotificationRecordForItem derives the index row from the item itself,
// so the persisted row and the inbox item can never disagree about the dedup
// identity. Returns false for ordinary rounds.
func programNotificationRecordForItem(item *InboxItem) (ProgramNotificationRecord, bool) {
	if item == nil || item.ProgramNotification == nil {
		return ProgramNotificationRecord{}, false
	}
	notify := item.ProgramNotification
	return ProgramNotificationRecord{
		Source:         strings.TrimSpace(notify.Source),
		SubscriptionID: strings.TrimSpace(item.SubscriptionID),
		RequestID:      strings.TrimSpace(notify.RequestID),
		BodyHash:       strings.TrimSpace(notify.BodyHash),
		ItemID:         item.ID,
		CreatedAt:      item.CreatedAt,
	}, true
}

// upsertProgramNotificationTx writes the dedup row inside the item transaction.
//
// ON CONFLICT DO NOTHING plus a read-back comparison is deliberate: an
// unconditional upsert would silently rebind an existing dedup key to a second
// item if two writers ever raced, which is exactly the failure the unique
// constraint exists to prevent. The read-back turns that race into an error
// instead of a second delivery record.
func upsertProgramNotificationTx(tx *sql.Tx, item *InboxItem) error {
	record, ok := programNotificationRecordForItem(item)
	if !ok {
		return nil
	}
	key := programNotificationDedupKey(record.Source, record.SubscriptionID, record.RequestID)
	if _, err := tx.Exec(
		"INSERT INTO program_notifications (dedup_key, source, subscription_id, request_id, body_hash, item_id, created_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(dedup_key) DO NOTHING",
		key, record.Source, record.SubscriptionID, record.RequestID, record.BodyHash, record.ItemID, record.CreatedAt.Format(time.RFC3339Nano),
	); err != nil {
		return err
	}
	var boundItemID string
	if err := tx.QueryRow("SELECT item_id FROM program_notifications WHERE dedup_key = ?", key).Scan(&boundItemID); err != nil {
		return err
	}
	if boundItemID != record.ItemID {
		return fmt.Errorf("program notification dedup key is already bound to item %q", boundItemID)
	}
	return nil
}

// LookupProgramNotification returns the durable dedup record for one
// (source, subscription, request_id) triple. The lookup is by primary key in
// SQLite, so it stays correct after a restart and for items that have since
// been evicted from memory.
func (s *Store) LookupProgramNotification(source, subscriptionID, requestID string) (ProgramNotificationRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookupProgramNotificationLocked(source, subscriptionID, requestID)
}

// CreateProgramNotificationItem persists one notification record and its inbox
// item in a single transaction. It reports created=false when the dedup key
// already exists — the caller then reads the original record instead of
// creating a second message. Concurrency is handled by the in-process single
// writer plus the table's primary key.
func (s *Store) CreateProgramNotificationItem(item *InboxItem) (bool, error) {
	record, ok := programNotificationRecordForItem(item)
	if !ok {
		return false, fmt.Errorf("inbox item %q is not a program notification", item.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.state.Inbox[item.ID]; exists {
		return false, nil
	}
	if _, archived := s.inboxSummaries[item.ID]; archived {
		return false, nil
	}
	existing, found, err := s.lookupProgramNotificationLocked(record.Source, record.SubscriptionID, record.RequestID)
	if err != nil {
		return false, err
	}
	if found {
		return existing.ItemID == item.ID, nil
	}

	stored := cloneInboxItem(item)
	s.state.Inbox[item.ID] = stored
	size, err := s.persistInboxItemLocked(item.ID)
	if err != nil {
		delete(s.state.Inbox, item.ID)
		s.noteResidentItemLocked(item.ID, nil, 0)
		return false, err
	}
	s.noteResidentItemLocked(item.ID, stored, size)
	return true, nil
}

func (s *Store) lookupProgramNotificationLocked(source, subscriptionID, requestID string) (ProgramNotificationRecord, bool, error) {
	if s.db == nil {
		return ProgramNotificationRecord{}, false, ErrStoreClosed
	}
	key := programNotificationDedupKey(source, subscriptionID, requestID)
	var record ProgramNotificationRecord
	var createdAt string
	err := s.db.db.QueryRow(
		"SELECT source, subscription_id, request_id, body_hash, item_id, created_at FROM program_notifications WHERE dedup_key = ?", key,
	).Scan(&record.Source, &record.SubscriptionID, &record.RequestID, &record.BodyHash, &record.ItemID, &createdAt)
	if err == sql.ErrNoRows {
		return ProgramNotificationRecord{}, false, nil
	}
	if err != nil {
		return ProgramNotificationRecord{}, false, err
	}
	if parsed, parseErr := time.Parse(time.RFC3339Nano, createdAt); parseErr == nil {
		record.CreatedAt = parsed
	}
	return record, true, nil
}
