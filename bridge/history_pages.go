package bridge

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"math"
	"slices"
	"sync"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// JSONL never serializes a platform.Message directly. Raw event data, local
// attachment paths, transport IDs and runtime authority stay in the bridge.
type HistoryRecord struct {
	SubscriptionID string `json:"subscription_id"`
	MessageID      string `json:"message_id"`
	SentMS         int64  `json:"sent_ms"`
	Sender         string `json:"sender,omitempty"`
	Self           bool   `json:"self,omitempty"`
	Text           string `json:"text"`
}

type HistoryScope struct {
	SubscriptionID string         `json:"subscription_id"`
	Missing        []HistoryRange `json:"missing_ranges"`
	Reason         string         `json:"reason,omitempty"`
}

type HistoryPage struct {
	Format    string          `json:"format"`
	Status    string          `json:"status"`
	Range     HistoryRange    `json:"requested_range"`
	Scopes    []HistoryScope  `json:"scopes"`
	Truncated bool            `json:"truncated"`
	Next      string          `json:"next_cursor,omitempty"`
	Records   []HistoryRecord `json:"records,omitempty"`
}

type historyKey struct {
	sent, stream, seq int64
	sub, id           string
}

func newestFirst(a, b historyKey) int {
	return cmp.Or(cmp.Compare(b.sent, a.sent), cmp.Compare(b.stream, a.stream), cmp.Compare(b.seq, a.seq))
}

type historyBound struct {
	id, high, revision int64
	route              string
	missing            []HistoryRange
	reason             string
}

type historySnapshotPage struct {
	owner         string
	ids           []string
	after, before int64
	local         bool
	span          HistoryRange
	bounds        []historyBound
	pivot         historyKey
	epoch         uint64
	expires       time.Time
}

var errHistoryCursor = errors.New("历史游标已失效，请重新查询")

// No payload or authorization credential lives in this bounded cache. A token
// is an opaque lookup handle, never authorization. Reads are repeatable.
type historyPageCache struct {
	mu      sync.Mutex
	entries map[string]historySnapshotPage
}

func (c *historyPageCache) get(token string) (historySnapshotPage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	page, ok := c.entries[token]
	if !ok || !time.Now().Before(page.expires) {
		delete(c.entries, token)
		return historySnapshotPage{}, errHistoryCursor
	}
	return page, nil
}

func (c *historyPageCache) put(page historySnapshotPage) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]historySnapshotPage)
	}
	now := time.Now()
	var oldest string
	for k, v := range c.entries {
		if !v.expires.After(now) {
			delete(c.entries, k)
			continue
		}
		if oldest == "" || v.expires.Before(c.entries[oldest].expires) {
			oldest = k
		}
	}
	if len(c.entries) >= 128 {
		delete(c.entries, oldest)
	}
	if page.expires.IsZero() {
		page.expires = now.Add(5 * time.Minute)
	}
	token := rand.Text()
	c.entries[token] = page
	return token
}

// A strict, total order avoids dropping same-millisecond rows. For a restricted
// set of K conversations, fetch at most K*(limit+1) index keys, then decode
// only the requested page. Each stream uses its own captured sequence ceiling.
func readHistoryKeys(ctx context.Context, tx *sql.Tx, sub string, b historyBound, span HistoryRange, pivot historyKey, n int) ([]historyKey, error) {
	if b.id == 0 {
		return nil, nil
	}
	upper, seq := span.End, int64(math.MaxInt64)
	if pivot.stream != 0 {
		upper = pivot.sent
		switch {
		case b.id == pivot.stream:
			seq = pivot.seq - 1
		case b.id > pivot.stream:
			seq = 0
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT sent_ms,seq,message_id FROM messages
 WHERE stream_id=? AND sent_ms>=? AND (sent_ms,seq)<=(?,?) AND seq<=?
 ORDER BY sent_ms DESC,seq DESC LIMIT ?`, b.id, span.Start, upper, seq, b.high, n)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []historyKey
	for rows.Next() {
		key := historyKey{stream: b.id, sub: sub}
		if err := rows.Scan(&key.sent, &key.seq, &key.id); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func archiveRecord(sub string, m platformapi.Message) HistoryRecord {
	return HistoryRecord{SubscriptionID: sub, MessageID: m.ID, SentMS: archiveMillis(m), Sender: m.Sender, Self: m.IsSelf, Text: m.Content}
}

func (s *Store) historyEpoch() uint64 {
	return s.archiveEpoch.Load()
}

// The snapshot freezes the order and evidence, not a long-running SQLite
// transaction. New messages appear on refresh. Mutations and cleanup fail
// closed rather than mixing snapshots.
func (s *Store) historyPage(ctx context.Context, snap *historySnapshotPage, limit int) (HistoryPage, error) {
	out := HistoryPage{Format: "jsonl", Status: "complete", Range: snap.span}
	first := snap.pivot.stream == 0
	var page []archiveRow
	err := s.archiveRead(ctx, snap.ids, func(tx *sql.Tx, refs []archiveRef) error {
		var keys []historyKey
		for i, ref := range refs {
			p, err := readProgress(ctx, tx, ref)
			if err != nil {
				return err
			}
			b := snap.bounds[i]
			if first {
				b.id, b.high, b.revision = p.id, p.high, p.revision
				if b.route != p.route {
					p.coverage = nil
				}
				b.missing = missingHistoryRanges(snap.span, p.coverage)
				if len(b.missing) == 0 {
					b.reason = ""
				}
				snap.bounds[i] = b
			} else if b.id != 0 && (p.id != b.id || p.revision != b.revision || p.high < b.high) {
				return errHistoryCursor
			}
			if len(b.missing) > 0 {
				out.Status = "partial"
			}
			out.Scopes = append(out.Scopes, HistoryScope{SubscriptionID: ref.sub, Missing: b.missing, Reason: b.reason})
			local, err := readHistoryKeys(ctx, tx, ref.sub, b, snap.span, snap.pivot, limit+1)
			if err != nil {
				return err
			}
			keys = append(keys, local...)
		}
		slices.SortFunc(keys, newestFirst)
		if len(keys) > limit {
			keys = keys[:limit]
			out.Truncated = true
		}
		st, err := tx.PrepareContext(ctx, "SELECT payload FROM messages WHERE stream_id=? AND message_id=?")
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		for _, key := range keys {
			var raw []byte
			if err := st.QueryRowContext(ctx, key.stream, key.id).Scan(&raw); err != nil {
				return err
			}
			page = append(page, archiveRow{historyKey: key, raw: raw})
		}
		return nil
	})
	if err != nil {
		return HistoryPage{}, err
	}
	for _, row := range page {
		m, err := row.decode(ctx)
		if err != nil {
			return HistoryPage{}, err
		}
		out.Records = append(out.Records, archiveRecord(row.sub, m))
		snap.pivot = row.historyKey
	}
	if err := ctx.Err(); err != nil {
		return HistoryPage{}, err
	}
	if snap.epoch != s.historyEpoch() {
		return HistoryPage{}, errHistoryCursor
	}
	return out, nil
}
