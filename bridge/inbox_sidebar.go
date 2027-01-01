package bridge

import (
	"context"
	"sort"
	"time"
)

// inboxSidebarRow carries only what counts, sorting and focus navigation need.
// Talk identity is checked before returning a row, never sent to the client.
type inboxSidebarRow struct {
	ID             string      `json:"id"`
	SubscriptionID string      `json:"subscription_id"`
	Status         InboxStatus `json:"status"`
	UpdatedAt      time.Time   `json:"updated_at"`
	CreatedAt      time.Time   `json:"-"`
	TalkID         string      `json:"-"`
	TalkGeneration uint64      `json:"-"`
}

func projectInboxSidebar(item *InboxItem) inboxSidebarRow {
	return inboxSidebarRow{
		ID: item.ID, SubscriptionID: item.SubscriptionID, Status: item.Status,
		UpdatedAt: item.UpdatedAt, CreatedAt: item.CreatedAt,
		TalkID: item.TalkID, TalkGeneration: item.TalkGeneration,
	}
}

func (s *Store) listInboxSidebar(ctx context.Context, visible func(id, subID, talkID string, generation uint64) bool, asc bool) ([]inboxSidebarRow, error) {
	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	// Snapshot both sets under one lock so a concurrent eviction or rehydration
	// cannot lose a row. Do not scan messages or read SQLite on this path.
	rows := make([]inboxSidebarRow, 0, len(s.state.Inbox)+len(s.inboxSummaries))
	for _, item := range s.state.Inbox {
		if item != nil {
			rows = append(rows, projectInboxSidebar(item))
		}
	}
	for id, item := range s.inboxSummaries {
		if s.state.Inbox[id] == nil {
			rows = append(rows, item.inboxSidebarRow)
		}
	}
	s.mu.Unlock()

	filtered := rows[:0]
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if visible(row.ID, row.SubscriptionID, row.TalkID, row.TalkGeneration) {
			filtered = append(filtered, row)
		}
	}
	sort.Slice(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		if a.CreatedAt.Equal(b.CreatedAt) {
			return a.ID < b.ID
		}
		if asc {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.CreatedAt.After(b.CreatedAt)
	})
	return filtered, nil
}
