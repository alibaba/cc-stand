package bridge

import (
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// TalkOrigin identifies the original App conversation. It is never a request
// to resume the same provider session in a different process.
type TalkOrigin struct {
	AgentType string `json:"agent_type"`
	SessionID string `json:"session_id"`
	WorkDir   string `json:"work_dir"`
}

// TalkRecord owns a temporary route and its durable App delivery references.
// Chat messages remain in the existing history store; Pending only holds IDs.
type TalkRecord struct {
	ID                    string                        `json:"id"`
	RequestID             string                        `json:"request_id"`
	Fingerprint           string                        `json:"fingerprint"`
	State                 string                        `json:"state"`
	EventID               string                        `json:"event_id"`
	Generation            uint64                        `json:"generation"`
	Origin                TalkOrigin                    `json:"origin"`
	OriginStatus          string                        `json:"origin_status"`
	AccountKey            string                        `json:"account_key"`
	Buffered              []TalkMessageRef              `json:"buffered,omitempty"`
	HandbackItemID        string                        `json:"handback_item_id,omitempty"`
	Subscription          dingconfig.SubscriptionConfig `json:"subscription"`
	PolicySubscriptionID  string                        `json:"policy_subscription_id"`
	HistorySubscriptionID string                        `json:"history_subscription_id"`
	CreatedAt             time.Time                     `json:"created_at"`
	ExpiresAt             time.Time                     `json:"expires_at"`
	ScanCursor            int64                         `json:"scan_cursor"`
	SendStartedAt         int64                         `json:"send_started_at"`
	StartItemID           string                        `json:"start_item_id"`
	SendRequests          map[string]TalkSendRecord     `json:"send_requests"`
	SeenMessageIDs        map[string]bool               `json:"seen_message_ids"`
	Pending               []TalkMessageRef              `json:"pending"`
	Delivery              *TalkDelivery                 `json:"delivery"`
	BlockedReason         string                        `json:"blocked_reason"`
	CloseRequests         map[string]TalkCloseRecord    `json:"close_requests"`
}

// Active deliberately does not infer expiry from wall-clock time. Releasing a
// route requires a persisted terminal transition, including after a restart.
func (r *TalkRecord) Active() bool {
	if r == nil {
		return false
	}
	switch r.State {
	case "closed", "expired", "failed":
		return false
	default:
		return true
	}
}

type TalkSendRecord struct {
	RequestID string `json:"request_id"`
	BodyHash  string `json:"body_hash"`
	ItemID    string `json:"item_id"`
}

type TalkMessageRef struct {
	ID string `json:"id"`
}

// TalkDelivery records an App dispatch claim. Generation fences callbacks
// from a turn that outlived the temporary conversation's lifecycle. QueueID is
// the native queued submission; only TurnID proves that its input has started.
// Expired claims remain eligible for read-only reconciliation without reviving
// the lease or granting a new dispatch generation.
type TalkDelivery struct {
	EventID    string   `json:"event_id"`
	Prompt     string   `json:"prompt"`
	State      string   `json:"state"`
	TurnID     string   `json:"turn_id"`
	QueueID    string   `json:"queue_id,omitempty"`
	MessageIDs []string `json:"message_ids"`
	Generation uint64   `json:"generation"`
}

type TalkCloseRecord struct {
	Fingerprint string `json:"fingerprint"`
	Status      string `json:"status"`
}
