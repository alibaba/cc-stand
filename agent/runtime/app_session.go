package agentruntime

import "context"

// AppSessionMessenger is an opt-in for delivering a new turn to the existing
// owner of an external App session. Implementations must verify the exact
// session and configured cwd, never resume through a competing background
// writer, and never cancel the App's active turn.
//
// eventID identifies one immutable prompt. It is a reconciliation marker, not
// a promise that the provider offers an idempotent start-turn API. After an
// unknown delivery the caller must use FindAppTurn, not blindly deliver again.
type AppSessionMessenger interface {
	InspectAppSession(ctx context.Context, sessionID string) (AppSessionStatus, error)
	DeliverAppTurn(ctx context.Context, sessionID, eventID, prompt string) (AppTurnReceipt, error)
	FindAppTurn(ctx context.Context, sessionID, eventID, prompt string) (AppTurnReceipt, error)
}

// AppSessionQueuer optionally appends to the original owner's native Queue
// without steering or interrupting its active turn. A queued receipt must carry
// the provider's QueueID. The caller retains its input until FindAppTurn proves
// the same event started in the original thread; unknown submissions must never
// be retried as new queue items.
type AppSessionQueuer interface {
	QueueAppTurn(ctx context.Context, sessionID, eventID, prompt string) (AppTurnReceipt, error)
}

// AppSessionStatus reports idle, busy, or blocked. A busy session may be bound
// for later delivery; it must not be interrupted or treated as idle.
type AppSessionStatus struct {
	State string `json:"state"`
}

// AppTurnReceipt reports queued, accepted, busy, unknown, or not_found. Queued
// proves the original App saved a specific QueueID, but no turn has started yet.
// Accepted proves the App accepted a specific turn, not that the model completed
// the task.
// Busy is valid only when no start was attempted. Not_found requires an
// authoritative negative result; absence from an incomplete snapshot is unknown.
type AppTurnReceipt struct {
	State   string `json:"state"`
	TurnID  string `json:"turn_id,omitempty"`
	QueueID string `json:"queue_id,omitempty"`
}
