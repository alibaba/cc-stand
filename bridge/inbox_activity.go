package bridge

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
)

// inboxActivity is a display-only read model. Never use its truncated text
// as input to a reply or an approval. Fetch the complete round by ID first.
type inboxActivity struct {
	ID                   string          `json:"id"`
	SubscriptionID       string          `json:"subscription_id"`
	Subscription         string          `json:"subscription"`
	Status               InboxStatus     `json:"status"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
	SentAt               *time.Time      `json:"sent_at,omitempty"`
	Revision             int64           `json:"revision"`
	StandID              string          `json:"stand_id,omitempty"`
	CCID                 string          `json:"cc_id,omitempty"`
	TimerDueAt           *time.Time      `json:"timer_due_at,omitempty"`
	Script               bool            `json:"script,omitempty"`
	TriggeredMessageIDs  []string        `json:"triggered_message_ids,omitempty"`
	SendPolicy           string          `json:"send_policy,omitempty"`
	Message              activityMessage `json:"message"`
	Preview              string          `json:"preview,omitempty"`
	NoReply              bool            `json:"no_reply,omitempty"`
	PlanID               string          `json:"plan_id,omitempty"`
	ActionCount          int             `json:"action_count,omitempty"`
	DeliveryState        string          `json:"delivery_state,omitempty"`
	CanDismiss           bool            `json:"can_dismiss"`
	InternalContinuation bool            `json:"internal_continuation,omitempty"`

	// Visibility is checked against the current config and Talk ownership,
	// even for rounds that have left the resident set.
	talkID         string
	talkGeneration uint64
	standChat      bool
}

type activityMessage struct {
	ID      string `json:"id"`
	Sender  string `json:"sender"`
	Content string `json:"content"`
}

func activityExcerpt(s string) string {
	s = strings.TrimSpace(s)
	const limit = 120
	n, cut := 0, 0
	for index := range s {
		if n == limit-1 {
			cut = index
		} else if n == limit {
			return s[:cut] + "…"
		}
		n++
	}
	return strings.Clone(s)
}

func projectInboxActivity(item *InboxItem) inboxActivity {
	row := inboxActivity{
		ID: item.ID, SubscriptionID: item.SubscriptionID, Subscription: item.Subscription,
		Status: item.Status, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt, Revision: item.Revision,
		StandID: item.StandID, CCID: item.CCID, Script: item.ScriptResult != "", SendPolicy: item.SendPolicy,
		Message:    activityMessage{ID: item.Message.ID, Sender: item.Message.Sender, Content: activityExcerpt(item.Message.Content)},
		CanDismiss: isBulkDismissibleItem(item), talkID: item.TalkID, talkGeneration: item.TalkGeneration, standChat: item.ChatSession != "",
		InternalContinuation: item.Continuation != nil && item.ActionPlan == nil && (item.ReplyDraft == "" || item.Continuation.ReturnID != ""),
	}
	if item.SentAt != nil {
		sentAt := *item.SentAt
		row.SentAt = &sentAt
	}
	if item.TimerDueAt != nil {
		due := *item.TimerDueAt
		row.TimerDueAt = &due
	}
	if item.CCID != "" {
		row.TriggeredMessageIDs = slices.Clone(item.TriggeredMessageIDs)
	}
	row.DeliveryState, _ = blockedDeliveryState(item)
	preview := item.ReplyDraft
	if plan := item.ActionPlan; plan != nil {
		row.PlanID, row.ActionCount = plan.PlanID, len(plan.Actions)
		for _, action := range plan.Actions {
			if action.Type == ActionTypeReply && preview == "" {
				preview = action.Content
				break
			}
		}
	}
	if item.Decision != nil {
		row.NoReply = item.Status == StatusIgnored && item.Decision.Action == "ignore"
		if preview == "" {
			preview = item.Decision.Reasoning
		}
	}
	if item.Status == StatusFailed && item.Error != "" {
		preview = item.Error
	}
	row.Preview = activityExcerpt(preview)
	return row
}

// Residents and archive summaries are disjoint under Store.mu. Project live
// rounds under that same lock, then sort and encode after releasing it.
func (s *Store) listInboxActivity(ctx context.Context, visible func(id, subID, talkID string, generation uint64) bool, asc bool) ([]inboxActivity, error) {
	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	rows := make([]inboxActivity, 0, len(s.state.Inbox)+len(s.inboxSummaries))
	for _, item := range s.state.Inbox {
		if item != nil && item.ChatSession == "" && visible(item.ID, item.SubscriptionID, item.TalkID, item.TalkGeneration) {
			rows = append(rows, projectInboxActivity(item))
		}
	}
	for _, row := range s.inboxSummaries {
		if !row.standChat && visible(row.ID, row.SubscriptionID, row.talkID, row.talkGeneration) {
			rows = append(rows, row.inboxActivity)
		}
	}
	s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].CreatedAt.Equal(rows[j].CreatedAt) {
			return rows[i].ID < rows[j].ID
		}
		if asc {
			return rows[i].CreatedAt.Before(rows[j].CreatedAt)
		}
		return rows[i].CreatedAt.After(rows[j].CreatedAt)
	})
	return rows, nil
}
