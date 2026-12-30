package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// StoredMessages is a point lookup, including messages outside the latest page.
func (s *Store) StoredMessages(sub string, ids []string) map[string]platformapi.Message {
	msgs, _ := s.storedMessages(context.Background(), sub, ids, false)
	return msgs
}

func (s *Store) storedMessages(ctx context.Context, sub string, ids []string, allowOpenID bool) (map[string]platformapi.Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	encoded := make(map[string][]byte, len(ids))
	err := s.archiveRead(ctx, []string{sub}, func(tx *sql.Tx, refs []archiveRef) error {
		p, err := readProgress(ctx, tx, refs[0])
		if err != nil || p.id == 0 {
			return err
		}
		query := "SELECT payload FROM messages WHERE stream_id=? AND message_id=?"
		if allowOpenID {
			query += " UNION ALL SELECT payload FROM messages WHERE stream_id=? AND open_id=? AND open_id<>'' LIMIT 1"
		}
		st, err := tx.PrepareContext(ctx, query)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		for _, id := range ids {
			if id == "" {
				continue
			}
			args := []any{p.id, id}
			if allowOpenID {
				args = append(args, p.id, id)
			}
			var raw []byte
			if err := st.QueryRowContext(ctx, args...).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
				continue
			} else if err != nil {
				return err
			}
			encoded[id] = raw
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]platformapi.Message, len(encoded))
	for id, raw := range encoded {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m, err := decodeArchiveMessage(raw)
		if err != nil {
			return nil, err
		}
		if m.ID != id && (!allowOpenID || m.OpenMessageID != id) {
			return nil, errHistoryStorage
		}
		out[id] = m
	}
	return out, ctx.Err()
}

// The normalized profile is indexed independently of the raw payload. A
// previous supplier must not be forgotten merely because a group is busy.
func (s *Store) archiveSupplierProfiles(ctx context.Context, sub string) (map[string]int, error) {
	out := map[string]int{}
	err := s.archiveRead(ctx, []string{sub}, func(tx *sql.Tx, refs []archiveRef) error {
		p, err := readProgress(ctx, tx, refs[0])
		if err != nil {
			return err
		}
		// A read-only alias cannot claim another binding's observations as
		// evidence for a profile repair.
		if p.binding == 0 {
			return nil
		}
		rows, err := tx.QueryContext(ctx, "SELECT profile,count(*) FROM messages WHERE stream_id=? GROUP BY profile", p.id)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var key string
			var n int
			if err := rows.Scan(&key, &n); err != nil {
				return err
			}
			out[key] = n
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) UpdateMessages(sub string, msgs []platformapi.Message) error {
	return s.updateMessages(context.Background(), sub, msgs, nil)
}

// Attachment preparation runs outside the DB. The exact revision that was
// read must still be current before we write back the prepared page.
func (s *Store) updateMessages(ctx context.Context, sub string, msgs []platformapi.Message, bound *historyBound) error {
	if len(msgs) == 0 {
		return nil
	}
	if err := s.mu.LockContext(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := readProgress(ctx, tx, s.archiveRefLocked(sub))
	if err != nil {
		return err
	}
	if bound != nil && (bound.id != p.id || bound.revision != p.revision) {
		return errHistoryCursor
	}
	if p.id == 0 {
		return nil
	}
	if err = s.updateArchiveTx(ctx, tx, sub, &p, msgs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if bound != nil {
		bound.revision = p.revision
	}
	return nil
}

func (s *Store) updateArchiveTx(ctx context.Context, tx *sql.Tx, sub string, p *messageProgress, msgs []platformapi.Message) error {
	changed := false
	for _, m := range msgs {
		if m.ID == "" || !cleanupMessageAllowed(s.messageCutoffLocked(sub), m) {
			continue
		}
		var prev []byte
		err := tx.QueryRowContext(ctx, "SELECT payload FROM messages WHERE stream_id=? AND message_id=?", p.id, m.ID).Scan(&prev)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err = decodeArchiveMessage(prev); err != nil {
			return err
		}
		next, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("encode message update: %w", err)
		}
		if string(next) == string(prev) {
			continue
		}
		if _, err = tx.ExecContext(ctx, `UPDATE messages SET payload=?, sent_ms=?, open_id=?,profile=? WHERE stream_id=? AND message_id=?`, string(next), archiveMillis(m), m.OpenMessageID, strings.TrimSpace(m.Profile), p.id, m.ID); err != nil {
			return err
		}
		p.bytes += int64(len(next) - len(prev))
		changed = true
	}
	if !changed {
		return nil
	}
	p.revision++
	return p.save(ctx, tx)
}

// The first archive copy may be a history-only result, with attachments not
// yet downloaded. Keep that row's identity, text and sequence. Only carry
// forward local media with a matching platform resource ID.
func (p *messageProgress) enrichDuplicate(ctx context.Context, tx *sql.Tx, incoming platformapi.Message) error {
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT payload FROM messages WHERE stream_id=? AND message_id=?", p.id, incoming.ID).Scan(&raw); err != nil {
		return err
	}
	stored, err := decodeArchiveMessage(raw)
	if err != nil || stored.ID != incoming.ID {
		return errHistoryStorage
	}
	if stored.Content != incoming.Content || stored.ConversationID != "" && incoming.ConversationID != "" && stored.ConversationID != incoming.ConversationID {
		slog.Warn("archive retained prior message on unversioned conflict", "stream_id", p.id)
		return nil
	}
	updated := mergeAttachmentDownloads(stored, incoming)
	if slices.Equal(stored.Attachments, updated.Attachments) {
		return nil
	}
	body, err := json.Marshal(updated)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE messages SET payload=? WHERE stream_id=? AND message_id=?", string(body), p.id, stored.ID); err != nil {
		return err
	}
	p.bytes += int64(len(body) - len(raw))
	p.revision++
	return nil
}
