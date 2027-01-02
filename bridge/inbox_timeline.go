package bridge

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
)

func (e *Engine) timelineItem(item *InboxItem) *InboxItem {
	// markSelfInboxItem copies both the primary and grouped messages.
	row := e.markSelfInboxItem(item)
	row.Message.Raw = nil
	for i := range row.Messages {
		row.Messages[i].Raw = nil
	}
	return row
}

// A page counts completed root rounds, not individual drafts. Keep unfinished
// families on the first page even when the parent has long since been evicted.
type inboxTimelinePage struct {
	Items      []*InboxItem `json:"items"`
	NextBefore string       `json:"next_before,omitempty"`
}

type timelineRound struct {
	id, parent string
	created    time.Time
	pinned     bool
}

func (s *Store) inboxTimelinePage(ctx context.Context, subID, before, focus string, limit int, visible func(string, string, string, uint64) bool) (inboxTimelinePage, error) {
	if err := s.mu.LockContext(ctx); err != nil {
		return inboxTimelinePage{}, err
	}
	rounds := make(map[string]timelineRound)
	for id, i := range s.state.Inbox {
		if i != nil && i.SubscriptionID == subID && i.ChatSession == "" && visible(id, subID, i.TalkID, i.TalkGeneration) {
			// A private Agent response is not a todo. A timer with undelivered
			// instructions still needs attention even in that state.
			pendingTimer := i.isTimer() && len(i.Instructions) > i.DeliveredInstrCount
			history := isTerminalStatus(i.Status) || (i.Status == StatusPendingReply && !pendingTimer)
			rounds[id] = timelineRound{id, i.ParentID, i.CreatedAt, !history || roundHasUnsettledAttempts(i)}
		}
	}
	for id, i := range s.inboxSummaries {
		if i.SubscriptionID == subID && !i.standChat && visible(id, subID, i.talkID, i.talkGeneration) {
			rounds[id] = timelineRound{id, i.ParentID, i.CreatedAt, !isTerminalStatus(i.Status) || i.Unsettled}
		}
	}
	s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return inboxTimelinePage{}, err
	}
	// Child drafts carry the original round's ID. An invisible parent must
	// never be pulled into a page by following a child reference.
	root := func(r timelineRound) string {
		if _, ok := rounds[r.parent]; ok {
			return r.parent
		}
		return r.id
	}
	pinned := make(map[string]bool)
	for _, r := range rounds {
		if r.pinned || r.id == focus {
			pinned[root(r)] = true
		}
	}
	older := func(a, b timelineRound) bool {
		if a.created.Equal(b.created) {
			return a.id > b.id
		}
		return a.created.Before(b.created)
	}
	cursor, ok := rounds[before]
	if before != "" && !ok {
		return inboxTimelinePage{}, httpError{status: http.StatusConflict, msg: "timeline cursor expired"}
	}
	var history []timelineRound
	for _, r := range rounds {
		if root(r) == r.id && !pinned[r.id] && (before == "" || older(r, cursor)) {
			history = append(history, r)
		}
	}
	sort.Slice(history, func(i, j int) bool { return older(history[j], history[i]) })
	page := inboxTimelinePage{Items: make([]*InboxItem, 0)}
	if len(history) > limit {
		history = history[:limit]
		page.NextBefore = history[limit-1].id
	}
	selected := make(map[string]bool, len(history))
	for _, r := range history {
		selected[r.id] = true
	}
	var ids []string
	for id, r := range rounds {
		key := root(r)
		if selected[key] || (before == "" && pinned[key]) {
			ids = append(ids, id)
		}
	}
	items, err := s.timelineItems(ctx, ids)
	if err != nil {
		return inboxTimelinePage{}, err
	}
	for _, item := range items {
		if item.SubscriptionID == subID && item.ChatSession == "" && visible(item.ID, subID, item.TalkID, item.TalkGeneration) {
			page.Items = append(page.Items, item)
		}
	}
	sort.Slice(page.Items, func(i, j int) bool {
		a, b := page.Items[i], page.Items[j]
		if a.CreatedAt.Equal(b.CreatedAt) {
			return a.ID < b.ID
		}
		return a.CreatedAt.After(b.CreatedAt)
	})
	if err := s.mu.LockContext(ctx); err != nil {
		return inboxTimelinePage{}, err
	}
	s.countListReadLocked(InboxReadPurposeUIList, page.Items)
	s.mu.Unlock()
	return page, ctx.Err()
}

// Fetch only the missing bodies. SQLite reads and decoding never hold the
// writer lock. Recheck membership after IO: cleanup wins over stale archive
// data, and a rehydrated resident wins over its older on-disk snapshot.
func (s *Store) timelineItems(ctx context.Context, ids []string) (map[string]*InboxItem, error) {
	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	db := s.db
	items := make(map[string]*InboxItem, len(ids))
	var missing []any
	for _, id := range ids {
		if i := s.state.Inbox[id]; i != nil {
			cp := *i
			items[id] = &cp
		} else if _, ok := s.inboxSummaries[id]; ok {
			missing = append(missing, id)
		}
	}
	s.mu.Unlock()
	if len(missing) == 0 {
		return items, ctx.Err()
	}
	for len(missing) > 0 {
		n := min(len(missing), 100)
		query := "SELECT id, data FROM inbox WHERE id IN (?" + strings.Repeat(",?", n-1) + ")"
		batch, err := db.queryInboxItemsContext(ctx, query, missing[:n]...)
		if err != nil {
			return nil, err
		}
		for id, item := range batch {
			items[id] = item
		}
		missing = missing[n:]
	}
	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer s.mu.Unlock()
	for _, id := range ids {
		if i := s.state.Inbox[id]; i != nil {
			if items[id] == nil {
				items[id] = new(InboxItem)
			}
			*items[id] = *i
		} else if _, ok := s.inboxSummaries[id]; !ok {
			delete(items, id)
		} else if items[id] == nil {
			return nil, httpError{status: http.StatusConflict, msg: "timeline changed during read"}
		}
	}
	return items, nil
}
