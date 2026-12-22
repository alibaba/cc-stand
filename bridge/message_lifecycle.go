package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// A subscription ID rewrite changes only the binding. Retain old files as
// immutable migration input; no archive rows or payloads need copying.
func moveMessageBinding(tx *sql.Tx, oldID, newID string) (bool, error) {
	var from, to bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM message_bindings WHERE subscription_id=?),
 EXISTS(SELECT 1 FROM message_bindings WHERE subscription_id=?)`, oldID, newID).Scan(&from, &to); err != nil {
		return false, err
	}
	if !from {
		return false, nil
	}
	if to {
		return false, fmt.Errorf("message binding already exists: %w", errSubscriptionMigrationTargetConflict)
	}
	if err := moveIMEventsTx(tx, oldID, newID, messageProgress{}, messageProgress{}); err != nil {
		return false, err
	}
	_, err := tx.Exec("UPDATE message_bindings SET subscription_id=? WHERE subscription_id=?", newID, oldID)
	return err == nil, err
}

func snapshotBindings(tx *sql.Tx) (map[int64]string, error) {
	rows, err := tx.Query("SELECT binding_id,subscription_id FROM message_bindings")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := map[int64]string{}
	for rows.Next() {
		var id int64
		var sub string
		if err := rows.Scan(&id, &sub); err != nil {
			return nil, err
		}
		result[id] = sub
	}
	return result, rows.Err()
}

// Merge is only called after the engine has established that both subscriptions
// refer to the same conversation. Never carry a second account's retired data
// or proof of coverage into this operation.
func (s *Store) mergeArchiveTx(tx *sql.Tx, loser, keeper string) error {
	ctx := context.Background()
	l, err := readProgress(ctx, tx, s.archiveRefLocked(loser))
	if err != nil || l.binding == 0 {
		return err
	}
	ref := s.archiveRefLocked(keeper)
	k, err := readProgress(ctx, tx, ref)
	if err != nil {
		return err
	}
	if k.binding == 0 && (k.id == 0 || k.id == l.id) {
		if k.id != l.id {
			if err = changeStreamSource(tx, l.id, ref.source); err != nil {
				return err
			}
		}
		if err = moveIMEventsTx(tx, loser, keeper, l, l); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE message_bindings SET subscription_id=?,history_route='',coverage='[]' WHERE binding_id=?", keeper, l.binding)
		return err
	}
	if k.binding == 0 {
		k, err = ensureProgress(ctx, tx, ref)
		if err != nil {
			return err
		}
	}
	if l.init != nil && k.init != nil && *l.init != *k.init {
		return errors.New("message archive init cursors conflict")
	}
	if k.init == nil {
		k.init = l.init
	}
	if l.id != k.id {
		// The engine may prove two older routes equivalent, but two independent
		// sequence spaces cannot be combined without invalidating Dream.
		if l.high != 0 && k.high != 0 {
			return errors.New("message archives have independent sequences")
		}
		if err = exclusiveStreamTx(tx, l.id, l.binding); err != nil {
			return err
		}
		if l.high != 0 {
			if err = exclusiveStreamTx(tx, k.id, k.binding); err != nil {
				return err
			}
			if _, err = tx.Exec("UPDATE messages SET stream_id=? WHERE stream_id=?", k.id, l.id); err != nil {
				return err
			}
			k.high, k.count, k.bytes = l.high, l.count, l.bytes
		}
		if _, err = tx.Exec("UPDATE message_imports SET stream_id=? WHERE stream_id=?", k.id, l.id); err != nil {
			return err
		}
		if _, err = tx.Exec("DELETE FROM message_streams WHERE stream_id=?", l.id); err != nil {
			return err
		}
	}
	if err = moveIMEventsTx(tx, loser, keeper, l, k); err != nil {
		return err
	}
	k.sync = max(k.sync, l.sync)
	k.revision++
	k.route, k.coverage = "", nil
	if err = k.save(ctx, tx); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT OR IGNORE INTO im_receipts SELECT ?,message_id,reason FROM im_receipts WHERE binding_id=?", k.binding, l.binding); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM im_receipts WHERE binding_id=?", l.binding); err != nil {
		return err
	}
	_, err = tx.Exec("DELETE FROM message_bindings WHERE binding_id=?", l.binding)
	return err
}

var errSharedArchive = errors.New("对话仍绑定其他订阅，不能单独清理或改绑共享记录")

func exclusiveStreamTx(tx *sql.Tx, stream, binding int64) error {
	var shared bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM message_bindings WHERE stream_id=? AND binding_id<>?)", stream, binding).Scan(&shared); err != nil {
		return err
	}
	if shared {
		return errSharedArchive
	}
	return nil
}

func changeStreamSource(tx *sql.Tx, id int64, source string) error {
	var n int
	if err := tx.QueryRow("SELECT count(*) FROM message_bindings WHERE stream_id=?", id).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return errSharedArchive
	}
	if _, err := tx.Exec("UPDATE message_streams SET source_key=?,revision=revision+1 WHERE stream_id=?", source, id); err != nil {
		return err
	}
	_, err := tx.Exec("UPDATE message_bindings SET history_route='',coverage='[]' WHERE stream_id=?", id)
	return err
}

// Explicit cleanup shares the transaction with the durable anti-reimport
// watermark. Never renumber the remaining records or discard receipts.
func clearArchiveTx(tx *sql.Tx, ref archiveRef, cutoff time.Time) error {
	p, err := readProgress(context.Background(), tx, ref)
	if err == nil && p.id == 0 && ref.source != "" {
		p, err = ensureProgress(context.Background(), tx, ref)
	}
	if err != nil || p.id == 0 {
		return err
	}
	if err = exclusiveStreamTx(tx, p.id, p.binding); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE message_bindings SET coverage='[]' WHERE stream_id=?", p.id); err != nil {
		return err
	}
	_, err = tx.Exec("DELETE FROM messages WHERE stream_id=? AND (sent_ms=0 OR sent_ms<=?)", p.id, cutoff.UnixMilli())
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE message_streams SET revision=revision+1,cleared_ms=max(cleared_ms,?),
 message_count=(SELECT count(*) FROM messages m WHERE m.stream_id=message_streams.stream_id),
 payload_bytes=(SELECT coalesce(sum(length(CAST(payload AS BLOB))),0) FROM messages m WHERE m.stream_id=message_streams.stream_id)
 WHERE stream_id=?`, cutoff.UnixMilli(), p.id)
	return err
}

// Only trusted discovery and profile canonicalization may promote an existing
// binding. A full config edit (even one that looks similar) never does this.
type learnedSource struct{ Sub, Before, After string }

const learnedSourceJournal = "message_archive_learned_sources"

func learnedSources(old, next *dingconfig.Config, canonical bool) []learnedSource {
	byID := make(map[string]dingconfig.SubscriptionConfig, len(old.Subscriptions))
	for _, sub := range old.Subscriptions {
		byID[sub.ID] = sub
	}
	var changes []learnedSource
	for _, sub := range next.Subscriptions {
		prev, ok := byID[sub.ID]
		if !ok || prev.Platform != sub.Platform || prev.Source == sub.Source {
			continue
		}
		before := prev.Source
		if before.Profile == "" || canonical {
			before.Profile = sub.Source.Profile
		}
		if before.ConversationID == "" {
			before.ConversationID = sub.Source.ConversationID
		}
		if before != sub.Source {
			continue
		}
		a, b := archiveSource(prev), archiveSource(sub)
		if a != b && b != "" {
			changes = append(changes, learnedSource{sub.ID, a, b})
		}
	}
	return changes
}

// The YAML rename and SQLite commit cannot share a transaction. Persist the
// proven pair first. Startup uses the actual saved route to finish or abandon
// the promotion after an interruption. No DB lock spans a config saver.
func (s *Store) persistLearnedSources(old, next *dingconfig.Config, canonical bool, save func(*dingconfig.Config) error) error {
	changes := learnedSources(old, next, canonical)
	if s == nil || len(changes) == 0 {
		if save != nil {
			return save(next)
		}
		return nil
	}
	data, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	if err = s.writeLearnedSources(old, data); err != nil {
		return fmt.Errorf("prepare archive binding: %w", err)
	}
	if save != nil {
		if err = save(next); err != nil {
			return errors.Join(err, s.writeLearnedSources(old, nil))
		}
	}
	if err = s.writeLearnedSources(next, nil); err != nil {
		if save != nil {
			if undo := save(old); undo != nil {
				return errors.Join(err, fmt.Errorf("restore config after archive error: %w", undo))
			}
		}
		return errors.Join(err, s.writeLearnedSources(old, nil))
	}
	return nil
}

func (s *Store) writeLearnedSources(cfg *dingconfig.Config, pending []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return ErrStoreClosed
	}
	tx, err := s.db.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = reconcileLearnedSourcesTx(tx, archiveSources(cfg)); err != nil {
		return err
	}
	if pending != nil {
		if _, err = tx.Exec("INSERT INTO meta(key,value) VALUES(?,?)", learnedSourceJournal, string(pending)); err != nil {
			return err
		}
	}
	return s.commitArchiveBindings(tx)
}

// Refresh only the small set of cleanup watermarks when a route changes.
// This keeps poll-time checks in memory even when a cleaned conversation
// has been subscribed to again under a different local ID.
func (s *Store) commitArchiveBindings(tx *sql.Tx) error {
	rows, err := tx.Query("SELECT source_key,cleared_ms FROM message_streams WHERE cleared_ms>0 AND " + confirmedSourceSQL)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	floors := map[string]time.Time{}
	for rows.Next() {
		var key string
		var ms int64
		if err := rows.Scan(&key, &ms); err != nil {
			return err
		}
		floors[key] = time.UnixMilli(ms)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.streamCutoffs = floors
	return nil
}

func (s *Store) messageCutoffLocked(sub string) time.Time {
	floor := s.cleanupCutoffs[sub]
	if stream := s.streamCutoffs[s.messageSources[sub]]; stream.After(floor) {
		return stream
	}
	return floor
}

func reconcileLearnedSourcesTx(tx *sql.Tx, actual map[string]string) error {
	var data []byte
	err := tx.QueryRow("SELECT value FROM meta WHERE key=?", learnedSourceJournal).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var changes []learnedSource
	if json.Unmarshal(data, &changes) != nil || len(changes) == 0 {
		return errors.New("invalid archive binding journal")
	}
	for _, c := range changes {
		if actual[c.Sub] != c.After || c.After == "" {
			continue
		}
		p, err := readProgress(context.Background(), tx, archiveRef{c.Sub, c.Before})
		if err != nil {
			return err
		}
		if p.binding != 0 {
			if err = changeStreamSource(tx, p.id, c.After); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec("DELETE FROM meta WHERE key=?", learnedSourceJournal)
	return err
}
