package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Streams own message identity and order. A binding owns per-subscription
// progress and delivery evidence. Unresolved identities (legacy maintenance
// stores or isolated Talk records) never share an anonymous stream.
const pendingSourcePrefix = "unresolved:"
const confirmedSourceSQL = "source_key<>'' AND source_key NOT GLOB '" + pendingSourcePrefix + "*'"

func confirmedSource(key string) bool {
	return key != "" && !strings.HasPrefix(key, pendingSourcePrefix)
}

const messageSchema = `
CREATE TABLE IF NOT EXISTS message_streams (
 stream_id INTEGER PRIMARY KEY AUTOINCREMENT, source_key TEXT NOT NULL,
 seq_hi INTEGER NOT NULL DEFAULT 0 CHECK(seq_hi >= 0),
 revision INTEGER NOT NULL DEFAULT 0, message_count INTEGER NOT NULL DEFAULT 0,
 payload_bytes INTEGER NOT NULL DEFAULT 0,
 cleared_ms INTEGER NOT NULL DEFAULT 0 CHECK(cleared_ms>=0)
);
CREATE UNIQUE INDEX IF NOT EXISTS streams_by_source ON message_streams(source_key) WHERE ` + confirmedSourceSQL + `;
CREATE TABLE IF NOT EXISTS message_bindings (
 binding_id INTEGER PRIMARY KEY AUTOINCREMENT,
 subscription_id TEXT NOT NULL, stream_id INTEGER NOT NULL,
 sync_cursor INTEGER NOT NULL DEFAULT 0, init_cursor TEXT NOT NULL DEFAULT 'null',
 history_route TEXT NOT NULL DEFAULT '', coverage TEXT NOT NULL DEFAULT '[]',
 UNIQUE(subscription_id,stream_id)
);
CREATE INDEX IF NOT EXISTS bindings_by_stream ON message_bindings(stream_id);
CREATE TABLE IF NOT EXISTS messages (
 stream_id INTEGER NOT NULL, message_id TEXT NOT NULL, seq INTEGER NOT NULL CHECK(seq>0),
 sent_ms INTEGER NOT NULL, open_id TEXT NOT NULL, profile TEXT NOT NULL, payload TEXT NOT NULL,
 PRIMARY KEY(stream_id,message_id), UNIQUE(stream_id,seq)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS messages_timeline ON messages(stream_id,sent_ms DESC,seq DESC);
CREATE INDEX IF NOT EXISTS messages_open_id ON messages(stream_id,open_id) WHERE open_id<>'';
CREATE INDEX IF NOT EXISTS messages_profile ON messages(stream_id,profile);
CREATE TABLE IF NOT EXISTS im_receipts (
 binding_id INTEGER NOT NULL, message_id TEXT NOT NULL, reason TEXT NOT NULL,
 PRIMARY KEY(binding_id,message_id,reason)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS message_imports (
 name TEXT PRIMARY KEY, digest TEXT NOT NULL DEFAULT '', stream_id INTEGER
) WITHOUT ROWID;`

type archiveRef struct {
	sub, source string
}

func archiveSource(sub dingconfig.SubscriptionConfig) string {
	src := sub.Source
	key := subscriptionConversationKey(sub)
	// DWS group targets are themselves stable conversation IDs. Learning
	// that same ID in the explicit field must not create a second archive.
	if src.Type == "group" && strings.TrimSpace(src.ConversationID) == "" && strings.TrimSpace(src.Target) != "" {
		key = src.Type + "\x00cid\x00" + strings.TrimSpace(src.Target)
	}
	if key == "" && src.TargetOpenID != "" {
		key = src.Type + "\x00open\x00" + src.TargetOpenID
	}
	if key == "" {
		return ""
	}
	instance := firstNonEmpty(strings.TrimSpace(sub.Platform), "dingtalkdws")
	identity := platformapi.AccountKey(platformapi.AccountKey(instance, strings.TrimSpace(src.Profile)), key)
	// A legacy direct target without either account or conversation
	// evidence is not a platform identity. Keep such subscriptions isolated
	// until profile repair or discovery proves their route.
	if instance == "dingtalkdws" && src.Type == "user" && strings.TrimSpace(src.Profile) == "" && strings.TrimSpace(src.ConversationID) == "" {
		return pendingSourcePrefix + identity
	}
	return identity
}

func archiveSources(cfg *dingconfig.Config) map[string]string {
	m := make(map[string]string)
	if cfg != nil {
		for _, sub := range cfg.Subscriptions {
			m[sub.ID] = archiveSource(sub)
		}
	}
	return m
}

func (s *Store) archiveRefLocked(id string) archiveRef {
	return archiveRef{id, s.messageSources[id]}
}

// A standalone Store can be opened without config by maintenance commands.
// Bind such a legacy archive only once, before publishing the Engine.
func (s *Store) bindArchiveSources(cfg *dingconfig.Config) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return ErrStoreClosed
	}
	next := archiveSources(cfg)
	if cfg == nil {
		next = s.messageSources
	}
	tx, err := s.db.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if cfg != nil {
		if err := reconcileLearnedSourcesTx(tx, next); err != nil {
			return err
		}
	}
	if cfg != nil {
		for _, sub := range cfg.Subscriptions {
			key := next[sub.ID]
			if key == "" {
				continue
			}
			r, err := tx.Exec("UPDATE message_streams SET source_key=? WHERE stream_id IN (SELECT stream_id FROM message_bindings WHERE subscription_id=?) AND source_key=''", key, sub.ID)
			if err != nil {
				return fmt.Errorf("bind message source: %w", err)
			}
			n, err := r.RowsAffected()
			if err != nil {
				return err
			}
			if n > 0 {
				if err = verifyMaintenanceImport(tx, sub, key); err != nil {
					return fmt.Errorf("verify imported messages for %q: %w", sub.ID, err)
				}
			}
		}
	}
	if err := s.commitArchiveBindings(tx); err != nil {
		return err
	}
	s.messageSources = next
	return nil
}

// Called while holding the config write lock. New identities start empty.
// Retired streams remain isolated and can only be selected by their old route.
func (s *Store) publishArchiveSources(cfg *dingconfig.Config) {
	if s == nil {
		return
	}
	next := archiveSources(cfg)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !maps.Equal(s.messageSources, next) {
		s.messageSources = next
		s.archiveEpoch.Add(1)
	}
}

type messageProgress struct {
	id, binding, high, sync, revision, count, bytes int64
	init                                            *MemoryInitCursor
	route                                           string
	coverage                                        []HistoryRange
}

const archiveLookup = `SELECT stream_id,binding_id,seq_hi,sync_cursor,revision,message_count,payload_bytes,init_cursor,history_route,coverage
FROM message_bindings JOIN message_streams USING(stream_id) WHERE subscription_id=? AND source_key=?`

type progressReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readProgress(ctx context.Context, tx progressReader, ref archiveRef) (messageProgress, error) {
	var p messageProgress
	var init, coverage []byte
	err := tx.QueryRowContext(ctx, archiveLookup, ref.sub, ref.source).Scan(&p.id, &p.binding, &p.high, &p.sync, &p.revision, &p.count, &p.bytes, &init, &p.route, &coverage)
	if errors.Is(err, sql.ErrNoRows) {
		// The config has proven a platform identity but this alias may not
		// have written yet. Share rows, never another binding's progress.
		if !confirmedSource(ref.source) {
			return messageProgress{}, nil
		}
		err = tx.QueryRowContext(ctx, `SELECT stream_id,seq_hi,revision,message_count,payload_bytes
 FROM message_streams WHERE source_key=? AND `+confirmedSourceSQL, ref.source).Scan(&p.id, &p.high, &p.revision, &p.count, &p.bytes)
		if errors.Is(err, sql.ErrNoRows) {
			return messageProgress{}, nil
		}
		return p, err
	}
	if err != nil {
		return p, err
	}
	if json.Unmarshal(init, &p.init) != nil || json.Unmarshal(coverage, &p.coverage) != nil {
		return p, errors.New("bridge: 消息归档进度损坏")
	}
	return p, nil
}

func ensureProgress(ctx context.Context, tx *sql.Tx, ref archiveRef) (messageProgress, error) {
	if ref.sub == "" {
		return messageProgress{}, errors.New("bridge: missing message subscription")
	}
	p, err := readProgress(ctx, tx, ref)
	if err != nil || p.binding != 0 {
		return p, err
	}
	if p.id == 0 {
		r, err := tx.ExecContext(ctx, "INSERT INTO message_streams(source_key) VALUES(?)", ref.source)
		if err != nil {
			return p, err
		}
		p.id, err = r.LastInsertId()
		if err != nil {
			return p, err
		}
	}
	r, err := tx.ExecContext(ctx, "INSERT INTO message_bindings(subscription_id,stream_id) VALUES(?,?)", ref.sub, p.id)
	if err != nil {
		return p, err
	}
	p.binding, err = r.LastInsertId()
	return p, err
}

func (p *messageProgress) save(ctx context.Context, tx *sql.Tx) error {
	init, err := json.Marshal(p.init)
	if err != nil {
		return err
	}
	coverage, err := json.Marshal(p.coverage)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE message_streams SET seq_hi=?,revision=?,message_count=?,payload_bytes=? WHERE stream_id=?`, p.high, p.revision, p.count, p.bytes, p.id)
	if err != nil || p.binding == 0 {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE message_bindings SET sync_cursor=?,init_cursor=?,history_route=?,coverage=? WHERE binding_id=? AND stream_id=?`,
		p.sync, string(init), p.route, string(coverage), p.binding, p.id)
	return err
}

func messageTime(m platformapi.Message) time.Time {
	if m.CreateTimeUnixMilli > 0 {
		return time.UnixMilli(m.CreateTimeUnixMilli)
	}
	raw := strings.TrimSpace(m.CreateTime)
	if raw != "" {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, time.Local); err == nil {
			return t
		}
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

func archiveMillis(m platformapi.Message) int64 {
	if t := messageTime(m); !t.IsZero() {
		return t.UnixMilli()
	}
	return 0
}

const insertMessageSQL = `INSERT INTO messages(stream_id,message_id,seq,sent_ms,open_id,profile,payload)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(stream_id,message_id) DO NOTHING`

// insertMessages never allocates a second position on duplicate delivery.
// Prescribed positions are for legacy import only. Do not silently ignore
// a different message already occupying the same sequence.
func (p *messageProgress) insertMessages(ctx context.Context, tx *sql.Tx, msgs []platformapi.Message, cutoff time.Time, positions map[string]uint64) (int, error) {
	if len(msgs) == 0 {
		return 0, nil
	}
	st, err := tx.PrepareContext(ctx, insertMessageSQL)
	if err != nil {
		return 0, err
	}
	defer func() { _ = st.Close() }()
	n := 0
	for _, m := range msgs {
		if m.ID == "" || !cleanupMessageAllowed(cutoff, m) {
			continue
		}
		seq := p.high + 1
		if positions != nil {
			seq = int64(positions[m.ID])
		}
		if seq <= 0 {
			return 0, errors.New("bridge: 消息序号无效或溢出")
		}
		b, err := json.Marshal(m)
		if err != nil {
			return 0, fmt.Errorf("encode message: %w", err)
		}
		res, err := st.ExecContext(ctx, p.id, m.ID, seq, archiveMillis(m), m.OpenMessageID, strings.TrimSpace(m.Profile), string(b))
		if err != nil {
			return 0, fmt.Errorf("insert message: %w", err)
		}
		added, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		if added == 0 {
			if positions != nil {
				return 0, errors.New("bridge: 旧消息 ID 重复")
			}
			if err := p.enrichDuplicate(ctx, tx, m); err != nil {
				return 0, err
			}
			continue
		}
		p.high = max(seq, p.high)
		p.bytes += int64(len(b))
		p.count++
		n++
	}
	return n, nil
}

// Caller holds Store.mu. The caller may also append the admission receipt and
// event to this transaction. History backfill has no access to those operations.
func (s *Store) appendArchiveTx(ctx context.Context, tx *sql.Tx, id string, msgs []platformapi.Message, sync int64, route string, proof *HistoryRange) (messageProgress, int, error) {
	p, err := ensureProgress(ctx, tx, s.archiveRefLocked(id))
	if err != nil {
		return p, 0, err
	}
	cutoff := s.messageCutoffLocked(id)
	initialRevision := p.revision
	n, err := p.insertMessages(ctx, tx, msgs, cutoff, nil)
	if err != nil {
		return p, 0, err
	}
	changed := n != 0 || sync > p.sync || p.revision != initialRevision
	p.sync = max(sync, p.sync)
	if route != "" {
		if route != p.route {
			p.route, p.coverage = route, nil
			changed = true
		}
		if proof != nil {
			r := *proof
			if !cutoff.IsZero() {
				r.Start = max(r.Start, cutoff.UnixMilli()+1)
			}
			if r.Start <= r.End {
				p.coverage = mergeHistoryRanges(append(p.coverage, r))
				changed = true
			}
		}
	}
	if changed {
		err = p.save(ctx, tx)
	}
	return p, n, err
}

func (s *Store) persistMessagesLocked(ctx context.Context, subID string, msgs []platformapi.Message, sync int64, route string, proof *HistoryRange) (int, error) {
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	_, n, err := s.appendArchiveTx(ctx, tx, subID, msgs, sync, route, proof)
	if err != nil {
		return 0, err
	}
	if err = ctx.Err(); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *Store) PersistMessages(subID string, msgs []platformapi.Message, syncCursor int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistMessagesLocked(context.Background(), subID, msgs, syncCursor, "", nil)
}

func (s *Store) SetSyncCursor(subID string, ts int64) error {
	_, err := s.PersistMessages(subID, nil, ts)
	return err
}

// Commit an initialization page with its own checkpoint. Unlike an IM event
// this cannot advance Seen, live sync or poll positions.
func (s *Store) persistInitPage(ctx context.Context, subID string, msgs []platformapi.Message, cursor *MemoryInitCursor) (int, error) {
	if err := s.mu.LockContext(ctx); err != nil {
		return 0, err
	}
	defer s.mu.Unlock()
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := ensureProgress(ctx, tx, s.archiveRefLocked(subID))
	if err != nil {
		return 0, err
	}
	n, err := p.insertMessages(ctx, tx, msgs, s.messageCutoffLocked(subID), nil)
	if err != nil {
		return 0, err
	}
	if cursor != nil {
		p.init = cursor
	}
	if err = p.save(ctx, tx); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *Store) SetInitCursor(subID string, cursor *MemoryInitCursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := ensureProgress(context.Background(), tx, s.archiveRefLocked(subID))
	if err != nil {
		return err
	}
	p.init = cursor
	if err = p.save(context.Background(), tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Read a short WAL snapshot, never wait for a reader while holding Store.mu.
// Close can invalidate the captured pool; database/sql returns a read error.
func (s *Store) archiveRead(ctx context.Context, ids []string, read func(*sql.Tx, []archiveRef) error) error {
	if err := s.mu.LockContext(ctx); err != nil {
		return err
	}
	if s.db == nil || s.db.readDB == nil {
		s.mu.Unlock()
		return ErrStoreClosed
	}
	db := s.db.readDB
	refs := make([]archiveRef, len(ids))
	for i, id := range ids {
		refs[i] = s.archiveRefLocked(id)
	}
	s.mu.Unlock()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return read(tx, refs)
}

// Dispatch, settlement and polling must keep moving when both read-only
// connections are busy exporting history. This lookup never reads a body.
func (s *Store) archiveProgress(sub string) (messageProgress, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil || s.db.db == nil {
		return messageProgress{}, ErrStoreClosed
	}
	return readProgress(context.Background(), s.db.db, s.archiveRefLocked(sub))
}

func (s *Store) SyncCursor(sub string) int64 { p, _ := s.archiveProgress(sub); return p.sync }
func (s *Store) InitCursor(sub string) *MemoryInitCursor {
	p, _ := s.archiveProgress(sub)
	return p.init
}
func (s *Store) HasMessages(sub string) bool { p, _ := s.archiveProgress(sub); return p.count > 0 }

func (s *Store) LastMessageTime(sub string) time.Time {
	var ms int64
	_ = s.archiveRead(context.Background(), []string{sub}, func(tx *sql.Tx, refs []archiveRef) error {
		ref := refs[0]
		if confirmedSource(ref.source) {
			return tx.QueryRow(`SELECT sent_ms FROM messages WHERE stream_id=(SELECT stream_id FROM message_streams WHERE source_key=? AND `+confirmedSourceSQL+`) ORDER BY sent_ms DESC,seq DESC LIMIT 1`, ref.source).Scan(&ms)
		}
		return tx.QueryRow(`SELECT sent_ms FROM messages WHERE stream_id=(SELECT stream_id FROM message_bindings JOIN message_streams USING(stream_id) WHERE subscription_id=? AND source_key=?) ORDER BY sent_ms DESC,seq DESC LIMIT 1`, sub, ref.source).Scan(&ms)
	})
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

func decodeArchiveMessage(raw []byte) (platformapi.Message, error) {
	var msg platformapi.Message
	if err := json.Unmarshal(raw, &msg); err != nil || msg.ID == "" {
		return msg, errors.New("bridge: 归档消息损坏")
	}
	return msg, nil
}

// Take ownership of the bytes for this bounded page. Release rows and the
// read transaction before decoding potentially large platform payloads.
type archiveRow struct {
	historyKey
	raw []byte
}

func fetchArchiveRows(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]archiveRow, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []archiveRow
	for rows.Next() {
		var r archiveRow
		if err = rows.Scan(&r.id, &r.sent, &r.seq, &r.raw); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (r archiveRow) decode(ctx context.Context) (platformapi.Message, error) {
	if err := ctx.Err(); err != nil {
		return platformapi.Message{}, err
	}
	m, err := decodeArchiveMessage(r.raw)
	if err != nil {
		return m, err
	}
	if m.ID != r.id || archiveMillis(m) != r.sent {
		return platformapi.Message{}, errHistoryStorage
	}
	return m, nil
}

func decodeTimeline(ctx context.Context, rows []archiveRow) ([]platformapi.Message, error) {
	var out []platformapi.Message
	for _, r := range rows {
		m, err := r.decode(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, ctx.Err()
}

func timelinePage(ctx context.Context, tx *sql.Tx, p messageProgress, window HistoryRange, beforeSeq int64, limit int) ([]archiveRow, error) {
	if limit <= 0 || p.id == 0 {
		return nil, nil
	}
	rows, err := fetchArchiveRows(ctx, tx, `SELECT message_id,sent_ms,seq,payload FROM messages WHERE stream_id=? AND sent_ms>=? AND (sent_ms,seq)<=(?,?) AND seq<=? ORDER BY sent_ms DESC,seq DESC LIMIT ?`, p.id, window.Start, window.End, beforeSeq, p.high, limit)
	if err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	return rows, nil
}

// LoadMessages retains the open-interval contract for existing callers.
func (s *Store) LoadMessages(sub string, before, after int64, limit int) []platformapi.Message {
	span := HistoryRange{0, math.MaxInt64}
	if before > 0 {
		span.End = before - 1
	}
	if after > 0 && after < math.MaxInt64 {
		span.Start = after + 1
	}
	if after == math.MaxInt64 {
		return nil
	}
	out, _ := s.readTimeline(context.Background(), sub, span, math.MaxInt64, limit)
	return out
}

func (s *Store) readTimeline(ctx context.Context, sub string, span HistoryRange, beforeSeq int64, limit int) ([]platformapi.Message, error) {
	var out []archiveRow
	err := s.archiveRead(ctx, []string{sub}, func(tx *sql.Tx, refs []archiveRef) error {
		p, err := readProgress(ctx, tx, refs[0])
		if err != nil {
			return err
		}
		out, err = timelinePage(ctx, tx, p, span, beforeSeq, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return decodeTimeline(ctx, out)
}

func (s *Store) LoadMessagesAfterSequence(sub string, after uint64, limit int) ([]sequencedMessage, uint64, error) {
	if limit <= 0 {
		return nil, after, nil
	}
	var page []archiveRow
	var high uint64
	ctx := context.Background()
	err := s.archiveRead(ctx, []string{sub}, func(tx *sql.Tx, refs []archiveRef) error {
		p, err := readProgress(ctx, tx, refs[0])
		if err != nil {
			return err
		}
		high = uint64(p.high)
		if after > high {
			return fmt.Errorf("dream message cursor ahead of store: committed sequence %d, latest retained sequence %d", after, high)
		}
		page, err = fetchArchiveRows(ctx, tx, "SELECT message_id,sent_ms,seq,payload FROM messages WHERE stream_id=? AND seq>? ORDER BY seq LIMIT ?", p.id, after, limit)
		return err
	})
	if err != nil {
		return nil, high, err
	}
	var out []sequencedMessage
	next := after + 1
	for _, row := range page {
		if uint64(row.seq) != next {
			return nil, high, fmt.Errorf("dream message cursor gap: expected %d, got %d", next, row.seq)
		}
		msg, err := row.decode(ctx)
		if err != nil {
			return nil, high, err
		}
		out = append(out, sequencedMessage{Sequence: next, Message: msg})
		next++
	}
	if len(page) < limit && next <= high {
		return nil, high, fmt.Errorf("dream message cursor gap: no messages retained through sequence %d", high)
	}
	return out, high, nil
}
