package platform

import (
	"context"
	"time"
)

// Change points at a conversation with news. It is a hint for the scheduler,
// never evidence: only a read can store or remove a message. An empty ID means
// that the service names the conversation but not the message.
type Change struct {
	Conversation, ID, Thread string
	Direct                   bool
}

// ChangeFinder asks the service once where something happened, instead of
// asking every conversation in turn.
type ChangeFinder interface {
	Changes(context.Context) ([]Change, error)
}

// ReadMarker returns how far the owner has read a conversation on any device.
type ReadMarker interface {
	LastRead(context.Context, Source) (time.Time, error)
}

// Request kinds with a limit of their own.
const (
	HistoryRequests = "history"
	ThreadRequests  = "threads"
	StateRequests   = "state"
	ChangeRequests  = "changes"
)

// Metered reports what an adapter spends. Allowance is the number of requests
// per minute that background work may use, below the documented limit.
type Metered interface {
	Allowance(kind string) int
	Spent(kind string) int64
	RetryAt(kind string) time.Time
}

// MessageEvent may carry a native push message. The plugin bridge
// projects only a discovery hint, never proof of history coverage.
type MessageEvent struct {
	EventID, ConversationID, MessageID string
	SingleChat, NeedsDelta, NeedsMedia bool
	CreatedAt                          time.Time
	Message                            Message
}

// Event is one pushed change. Exactly one of Message and Reaction is set.
type Event struct {
	Conversation string
	Message      *Message
	Revised      bool // The message is an edit, never a new arrival.
	Reaction     *ReactionChange
}
type ReactionChange struct {
	MessageID, Emoji, User string
	Removed                bool
}
