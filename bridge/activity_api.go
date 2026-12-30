package bridge

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

type activityEntry struct {
	ID             string    `json:"id"`
	ItemID         string    `json:"item_id"`
	SubscriptionID string    `json:"subscription_id"`
	StandID        string    `json:"stand_id"`
	CCID           string    `json:"cc_id"`
	Status         string    `json:"status"`
	Title          string    `json:"title"`
	At             time.Time `json:"at"`
}

func (s *Server) handleActivity(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	limit := 100
	if value := r.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed <= 0 {
			return nil, httpError{status: http.StatusBadRequest, msg: "limit must be a positive integer"}
		}
		limit = min(parsed, 500)
	}
	subscriptionID := strings.TrimSpace(r.URL.Query().Get("subscription_id"))
	standID := strings.TrimSpace(r.URL.Query().Get("stand_id"))
	items, err := s.engine.store.listInboxMergedContext(r.Context(), subscriptionID, InboxReadPurposeUIList)
	if err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].UpdatedAt.After(items[j].UpdatedAt)
	})
	entries := make([]activityEntry, 0, min(limit, len(items)))
	for _, item := range items {
		if standID != "" && item.StandID != standID {
			continue
		}
		entries = append(entries, activityEntry{
			ID:             item.ID,
			ItemID:         item.ID,
			SubscriptionID: item.SubscriptionID,
			StandID:        item.StandID,
			CCID:           item.CCID,
			Status:         string(item.Status),
			Title:          activityTitle(item),
			At:             item.UpdatedAt,
		})
		if len(entries) == limit {
			break
		}
	}
	return map[string]any{"entries": entries}, nil
}

func activityTitle(item *InboxItem) string {
	title := item.ReplyDraft
	if title == "" && item.Decision != nil {
		title = item.Decision.ReplyDraft
	}
	if title == "" {
		messages := item.AllMessages()
		if len(messages) > 0 {
			title = messages[0].Content
		}
	}
	runes := []rune(title)
	if len(runes) > 80 {
		return string(runes[:80])
	}
	return title
}
