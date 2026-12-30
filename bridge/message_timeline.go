package bridge

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Logical UTF-8 payload bytes exclude indexes, other tables, files and WAL.
// This is a warning only, not a retention policy or a disk-space reservation.
const archiveWarningBytes = 256 << 20

type messageArchiveInfo struct {
	Count        int64 `json:"count"`
	PayloadBytes int64 `json:"payload_bytes"`
	Warning      bool  `json:"warning"`
}

func (s *Store) archiveInfo(sub string) *messageArchiveInfo {
	p, err := s.archiveProgress(sub)
	if err != nil {
		return nil
	}
	return &messageArchiveInfo{Count: p.count, PayloadBytes: p.bytes, Warning: p.bytes >= archiveWarningBytes}
}

// Reuse the same short-lived cursor cache as JSONL but bind the handle to the
// console, source and read mode. An RFC3339 before time is still accepted and
// returned for older clients and for continuing beyond the local archive.
func (s *Server) timelineSnapshot(sub dingconfig.SubscriptionConfig, raw string, local bool) (historySnapshotPage, error) {
	cfg := s.configSnapshot()
	route := historyRoute(cfg, sub)
	if route == "" {
		return historySnapshotPage{}, errHistoryRouteChanged
	}
	if strings.HasPrefix(raw, "page:") {
		snap, err := s.historyPages.get(strings.TrimPrefix(raw, "page:"))
		if err != nil || snap.owner != "timeline" || len(snap.ids) != 1 || snap.ids[0] != sub.ID || snap.local != local || snap.bounds[0].route != route {
			return historySnapshotPage{}, errHistoryCursor
		}
		return snap, nil
	}
	snap := historySnapshotPage{owner: "timeline", ids: []string{sub.ID}, local: local, span: HistoryRange{End: math.MaxInt64}, bounds: []historyBound{{route: route}}, epoch: s.engine.store.historyEpoch()}
	if raw != "" {
		at, err := parseMessageBefore(raw)
		if err != nil || at.UnixMilli() <= 0 {
			return historySnapshotPage{}, httpError{status: 400, msg: "invalid before"}
		}
		snap.before = at.UnixMilli()
		snap.span.End = snap.before - 1
	}
	return snap, nil
}

func (s *Store) timelineRows(ctx context.Context, snap historySnapshotPage, limit int) ([]platformapi.Message, historySnapshotPage, error) {
	var out []archiveRow
	b := snap.bounds[0]
	span := snap.span
	err := s.archiveRead(ctx, snap.ids, func(tx *sql.Tx, refs []archiveRef) error {
		p, err := readProgress(ctx, tx, refs[0])
		if err != nil {
			return err
		}
		seq := int64(math.MaxInt64)
		if snap.pivot.stream != 0 {
			if p.id != b.id || p.high < b.high || p.revision != b.revision {
				return errHistoryCursor
			}
			p.high = b.high
			span.End, seq = snap.pivot.sent, snap.pivot.seq-1
		}
		out, err = timelinePage(ctx, tx, p, span, seq, limit+1)
		if err != nil {
			return err
		}
		b.id, b.high, b.revision = p.id, p.high, p.revision
		snap.bounds = []historyBound{b}
		snap.pivot = historyKey{}
		if len(out) > limit {
			out = out[1:]
			snap.pivot = historyKey{stream: p.id, sent: out[0].sent, seq: out[0].seq}
		}
		return nil
	})
	if err != nil {
		return nil, snap, err
	}
	messages, err := decodeTimeline(ctx, out)
	if err != nil {
		return nil, snap, err
	}
	if snap.epoch != s.historyEpoch() {
		return nil, snap, errHistoryCursor
	}
	return messages, snap, nil
}

func (e *Engine) withCurrentArchive(sub dingconfig.SubscriptionConfig, fn func() error) error {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	current, ok := subscriptionByID(e.cfg.Subscriptions, sub.ID)
	if !ok || current.Platform != sub.Platform || current.Source != sub.Source {
		return errHistoryRouteChanged
	}
	return fn()
}

func timelineError(err error) error {
	var httpErr httpError
	if errors.As(err, &httpErr) {
		return httpErr
	}
	return historyQueryError(err)
}

// Unchanged timelines should not queue a writer. Network access is complete
// before the store rechecks the exact binding and revision read by this page.
func (e *Engine) prepareTimelineMedia(ctx context.Context, sub dingconfig.SubscriptionConfig, adapter platformapi.Transport, rows []platformapi.Message, bound *historyBound) error {
	var changed []platformapi.Message
	for i := range rows {
		if len(rows[i].Attachments) == 0 {
			continue
		}
		before := slices.Clone(rows[i].Attachments)
		e.prepareMessageAttachments(ctx, sub, adapter, &rows[i])
		if !slices.Equal(before, rows[i].Attachments) {
			changed = append(changed, rows[i])
		}
	}
	if len(changed) == 0 {
		return nil
	}
	return e.withCurrentArchive(sub, func() error { return e.store.updateMessages(ctx, sub.ID, changed, bound) })
}
