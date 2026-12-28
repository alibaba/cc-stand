package bridge

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const archiveMarker = "message_archive"

// messageFile is the legacy input format. New writes go only to state.db.
type messageFile struct {
	HistoryRoute    string                `json:"history_route,omitempty"`
	HistoryCoverage []HistoryRange        `json:"history_coverage,omitempty"`
	SyncCursor      int64                 `json:"sync_cursor"`
	InitCursor      *MemoryInitCursor     `json:"init_cursor,omitempty"`
	NextSequence    uint64                `json:"next_sequence,omitempty"`
	MessageSequence map[string]uint64     `json:"message_sequence,omitempty"`
	Messages        []platformapi.Message `json:"messages"`
}

// Backfill absent legacy positions after the highest sequence ever allocated.
func ensureMessageSequences(mf *messageFile) {
	if mf.MessageSequence == nil {
		mf.MessageSequence = map[string]uint64{}
	}
	for _, seq := range mf.MessageSequence {
		mf.NextSequence = max(mf.NextSequence, seq)
	}
	for _, msg := range mf.Messages {
		if msg.ID == "" || mf.MessageSequence[msg.ID] != 0 {
			continue
		}
		if mf.NextSequence >= math.MaxInt64 {
			return
		} // rejected by validation
		mf.NextSequence++
		mf.MessageSequence[msg.ID] = mf.NextSequence
	}
}

// The old state migration finishes at v11. A fresh install, state.json import
// and v11 upgrade all pass through here under the same exclusive directory lock,
// before cleanup, event recovery, usage flushing or polling is started.
func (s *Store) openMessageArchive(cfg *dingconfig.Config, existing bool) error {
	version, _, err := s.db.metaGet(metaSchemaVersion)
	if err != nil {
		return err
	}
	mark, _, err := s.db.metaGet(archiveMarker)
	if err != nil {
		return err
	}
	switch version {
	case sqliteSchemaVersion, sqliteV14SchemaVersion, sqliteV13SchemaVersion, sqliteV12SchemaVersion:
		if mark != "complete" {
			return errors.New("missing message archive authority marker")
		}
	case sqliteV11SchemaVersion:
		if mark != "" && mark != "importing" {
			return errors.New("inconsistent message migration state")
		}
		if err := s.importLegacyMessages(cfg, existing, mark == "importing"); err != nil {
			return err
		}
	default:
		return errors.New("invalid schema for message migration")
	}
	// Never recreate missing tables on the authoritative read path.
	var n int
	if err := s.db.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('messages','message_streams','message_bindings','message_imports','im_receipts')").Scan(&n); err != nil {
		return err
	}
	if n != 5 {
		return errors.New("message archive schema incomplete")
	}
	// A maintenance Store with no config may inspect an unambiguous binding.
	rows, err := s.db.db.Query("SELECT subscription_id,min(source_key) FROM message_bindings JOIN message_streams USING(stream_id) GROUP BY subscription_id HAVING count(*)=1")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			return err
		}
		if _, known := s.messageSources[id]; !known {
			s.messageSources[id] = key
		}
	}
	return rows.Err()
}

func (s *Store) publishMessageSchema() error {
	tx, err := s.db.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.importIMReceipts(tx); err != nil {
		return fmt.Errorf("migrate IM evidence: %w", err)
	}
	for sid, cutoff := range s.cleanupCutoffs {
		if _, err = tx.Exec("UPDATE message_streams SET cleared_ms=max(cleared_ms,?) WHERE stream_id IN (SELECT stream_id FROM message_bindings WHERE subscription_id=?)", cutoff.UnixMilli(), sid); err != nil {
			return err
		}
	}
	if err = verifyArchiveReferences(tx); err != nil {
		return err
	}
	r, err := tx.Exec("UPDATE meta SET value=? WHERE key=? AND value=?", sqliteV12SchemaVersion, metaSchemaVersion, sqliteV11SchemaVersion)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return errors.New("message archive schema version changed")
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO meta(key,value) VALUES(?,'complete')", archiveMarker); err != nil {
		return err
	}
	return tx.Commit()
}

// VACUUM INTO takes a consistent snapshot including committed WAL frames.
// The backup lives under the same private data directory as the legacy files.
func (s *Store) backupBeforeMessageImport() error {
	parent := filepath.Join(s.dataDir, "backups")
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	if st, err := os.Lstat(parent); err != nil || !st.IsDir() {
		return errors.New("unsafe message backup directory")
	}
	dir, err := os.MkdirTemp(parent, "before-message-archive-")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "state.db")
	if _, err = s.db.db.Exec("VACUUM INTO ?", path); err != nil {
		return fmt.Errorf("backup state before importing messages: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func (s *Store) importLegacyMessages(cfg *dingconfig.Config, existing, resume bool) error {
	root, err := os.OpenRoot(s.dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Lstat("messages")
	var names []string
	if err == nil {
		if !dir.IsDir() {
			return errors.New("legacy messages path is not a directory")
		}
		d, err := root.Open("messages")
		if err != nil {
			return err
		}
		entries, err := d.ReadDir(-1)
		err = errors.Join(err, d.Close())
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".json") {
				names = append(names, entry.Name())
			}
		}
		slices.Sort(names)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !resume {
		if existing || len(names) > 0 {
			if err := s.checkImportSpace(root, names); err != nil {
				return err
			}
			if err := s.backupBeforeMessageImport(); err != nil {
				return err
			}
		}
		tx, err := s.db.beginTx()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err = tx.Exec(messageSchema); err != nil {
			return err
		}
		// Save the whole input set, including files that have not yet
		// committed. A failed file cannot disappear on the next attempt.
		for _, name := range names {
			if _, err := tx.Exec("INSERT INTO message_imports(name) VALUES(?)", name); err != nil {
				return err
			}
		}
		if _, err = tx.Exec("INSERT INTO meta(key,value) VALUES(?,'importing')", archiveMarker); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	}
	// One bounded legacy file per transaction. A restart checks every completed
	// file's digest. A missing/replaced file cannot silently drop a conversation.
	for _, name := range names {
		if err := s.importMessageFile(root, name, cfg); err != nil {
			return fmt.Errorf("import %q: %w", name, err)
		}
	}
	var count int
	if err = s.db.db.QueryRow("SELECT COUNT(*) FROM message_imports").Scan(&count); err != nil {
		return err
	}
	if count != len(names) {
		return errors.New("legacy message set changed during migration")
	}
	return s.publishMessageSchema()
}

func (s *Store) importMessageFile(root *os.Root, name string, cfg *dingconfig.Config) error {
	sub := strings.TrimSuffix(name, ".json")
	if sub == "" || !filepath.IsLocal(name) {
		return errors.New("invalid legacy subscription file")
	}
	path := filepath.Join("messages", name)
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("refusing non-regular message file")
	}
	f, err := root.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	actual, err := statUniqueSQLiteFile(f)
	if err != nil || !os.SameFile(info, actual) {
		return errors.New("unsafe legacy message file identity")
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	var prior string
	var priorKey string
	err = s.db.db.QueryRow("SELECT digest,coalesce(source_key,'') FROM message_imports LEFT JOIN message_streams USING(stream_id) WHERE name=?", name).Scan(&prior, &priorKey)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("legacy message set changed during migration")
	}
	if err != nil {
		return err
	}
	if prior != "" {
		if prior != digest {
			return errors.New("legacy message file changed during migration")
		}
		if priorKey != s.messageSources[sub] {
			return errors.New("legacy source changed during migration")
		}
		return nil
	}
	// An older writer can legitimately encode an empty messages slice as
	// null. A missing field, however, is not a recognizable archive.
	var fields struct {
		Messages json.RawMessage `json:"messages"`
	}
	if json.Unmarshal(raw, &fields) != nil || fields.Messages == nil {
		return errors.New("invalid legacy message JSON: missing messages")
	}
	var mf messageFile
	if err = json.Unmarshal(raw, &mf); err != nil {
		return errors.New("invalid legacy message JSON")
	}
	if cfg != nil {
		if known, ok := subscriptionByID(cfg.Subscriptions, sub); ok {
			for _, msg := range mf.Messages {
				if err := verifyLegacyIdentity(known, msg); err != nil {
					return err
				}
			}
		}
	}
	ensureMessageSequences(&mf)
	if mf.NextSequence > math.MaxInt64 {
		return errors.New("legacy message sequence out of range")
	}
	for _, m := range mf.Messages {
		if m.ID == "" || mf.MessageSequence[m.ID] == 0 {
			return errors.New("invalid legacy message identity or sequence")
		}
	}
	ctx := context.Background()
	tx, err := s.db.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := ensureProgress(ctx, tx, s.archiveRefLocked(sub))
	if err != nil {
		return err
	}
	var claimed bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM message_imports WHERE stream_id=?)", p.id).Scan(&claimed); err != nil {
		return err
	}
	if claimed || p.count != 0 || p.high != 0 {
		return errors.New("legacy message destination is occupied")
	}
	p.high = int64(mf.NextSequence)
	p.sync, p.init, p.route = mf.SyncCursor, mf.InitCursor, mf.HistoryRoute
	if p.route != "" {
		for _, r := range mf.HistoryCoverage {
			if r.End < r.Start {
				return errors.New("invalid legacy coverage interval")
			}
		}
		p.coverage = trimCoverage(mf.HistoryCoverage, s.cleanupCutoffs[sub])
	}
	if _, err = p.insertMessages(ctx, tx, mf.Messages, s.cleanupCutoffs[sub], mf.MessageSequence); err != nil {
		return err
	}
	if err = p.save(ctx, tx); err != nil {
		return err
	}
	if err = verifyMessageImport(tx, p, &mf, s.cleanupCutoffs[sub]); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE message_imports SET digest=?,stream_id=? WHERE name=? AND digest=''", digest, p.id, name); err != nil {
		return err
	}
	return tx.Commit()
}

func trimCoverage(rs []HistoryRange, cutoff time.Time) []HistoryRange {
	if !cutoff.IsZero() {
		for i := range rs {
			rs[i].Start = max(rs[i].Start, cutoff.UnixMilli()+1)
		}
	}
	return mergeHistoryRanges(rs)
}

func verifyMessageImport(tx *sql.Tx, p messageProgress, mf *messageFile, cutoff time.Time) error {
	expected := map[string]platformapi.Message{}
	for _, msg := range mf.Messages {
		if cleanupMessageAllowed(cutoff, msg) {
			expected[msg.ID] = msg
		}
	}
	rows, err := tx.Query("SELECT message_id,seq,payload FROM messages WHERE stream_id=?", p.id)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var seq uint64
		var raw []byte
		if err := rows.Scan(&id, &seq, &raw); err != nil {
			return err
		}
		msg, err := decodeArchiveMessage(raw)
		if orig, ok := expected[id]; err != nil || !ok || !messageJSONEqual(msg, orig) || mf.MessageSequence[id] != seq {
			return errors.New("message migration verification failed")
		}
		delete(expected, id)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(expected) > 0 {
		return errors.New("missing rows after message migration")
	}
	return nil
}

// Check a lower-bound estimate before starting the backup. Filesystem quotas,
// concurrent writers outside this process and SQLite index/WAL overhead mean
// that a successful check never replaces transaction error handling.
func (s *Store) checkImportSpace(root *os.Root, names []string) error {
	var estimate uint64
	if err := s.db.db.QueryRow("SELECT (page_count-freelist_count)*page_size FROM pragma_page_count(),pragma_freelist_count(),pragma_page_size()").Scan(&estimate); err != nil {
		return err
	}
	for _, name := range names {
		st, err := root.Lstat(filepath.Join("messages", name))
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular message file %q", name)
		}
		if st.Size() < 0 || uint64(st.Size()) > math.MaxUint64-estimate {
			return errors.New("legacy archive size overflow")
		}
		estimate += uint64(st.Size())
	}
	free, err := availableArchiveSpace(s.dataDir)
	if errors.Is(err, os.ErrInvalid) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check archive disk space: %w", err)
	}
	if free < estimate {
		return fmt.Errorf("消息迁移空间不足，预计至少需要 %d 字节，当前可用 %d 字节", estimate, free)
	}
	return nil
}

func verifyLegacyIdentity(sub dingconfig.SubscriptionConfig, m platformapi.Message) error {
	platform := firstNonEmpty(strings.TrimSpace(sub.Platform), "dingtalkdws")
	src := sub.Source
	if m.Platform != "" && m.Platform != platform {
		return errors.New("legacy message platform disagrees with subscription")
	}
	if profile := strings.TrimSpace(m.Profile); profile != "" && src.Profile != "" && profile != strings.TrimSpace(src.Profile) {
		return errors.New("legacy message account disagrees with subscription")
	}
	cid := src.ConversationID
	if cid == "" && src.Type == "group" {
		cid = src.Target
	}
	if cid != "" && m.ConversationID != "" && cid != m.ConversationID {
		return errors.New("legacy message conversation disagrees with subscription")
	}
	return nil
}

// Foreign keys are disabled on the shared writer. Verify references explicitly
// in the publication transaction, including files committed before a restart.
func verifyArchiveReferences(tx *sql.Tx) error {
	for _, q := range []string{
		"SELECT 1 FROM message_imports LEFT JOIN message_streams USING(stream_id) WHERE digest='' OR message_streams.stream_id IS NULL",
		"SELECT 1 FROM message_bindings LEFT JOIN message_streams USING(stream_id) WHERE message_streams.stream_id IS NULL",
		"SELECT 1 FROM message_streams LEFT JOIN message_bindings USING(stream_id) WHERE binding_id IS NULL",
		"SELECT 1 FROM im_receipts LEFT JOIN message_bindings USING(binding_id) WHERE message_bindings.binding_id IS NULL",
		"SELECT 1 FROM messages LEFT JOIN message_streams USING(stream_id) WHERE message_streams.stream_id IS NULL OR seq>seq_hi",
		"SELECT 1 FROM message_streams s WHERE message_count<>(SELECT count(*) FROM messages m WHERE m.stream_id=s.stream_id)",
	} {
		var invalid bool
		if err := tx.QueryRow("SELECT EXISTS(" + q + ")").Scan(&invalid); err != nil {
			return err
		}
		if invalid {
			return errors.New("archive migration has incomplete or inconsistent records")
		}
	}
	return nil
}

// A maintenance command may have performed the cutover before an Engine
// supplied a config. Validate the original evidence from the new database,
// never by reopening a legacy file after publication.
func verifyMaintenanceImport(tx *sql.Tx, sub dingconfig.SubscriptionConfig, source string) error {
	rows, err := tx.Query(`SELECT DISTINCT m.profile,coalesce(json_extract(m.payload,'$.platform'),''),coalesce(json_extract(m.payload,'$.conversation_id'),'')
 FROM message_bindings b JOIN message_streams s USING(stream_id) JOIN message_imports i USING(stream_id) JOIN messages m USING(stream_id)
 WHERE b.subscription_id=? AND s.source_key=?`, sub.ID, source)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var m platformapi.Message
		if err = rows.Scan(&m.Profile, &m.Platform, &m.ConversationID); err != nil {
			return err
		}
		if err = verifyLegacyIdentity(sub, m); err != nil {
			return err
		}
	}
	return rows.Err()
}
