package platform

import (
	"context"
	"errors"
	"time"
)

// HistoryPager reads further back than a conversation was read so far. A call
// makes one request for messages, so the hub decides how far one click goes.
//
// Slack and Lark page by time. Gmail hands over whole threads.
type HistoryPager interface {
	Older(context.Context, OlderRequest) (OlderPage, error)
}

type OlderRequest struct {
	Source Source
	// Before is the oldest time read without a gap. Messages at that time may
	// not all be known, so they are returned again.
	Before time.Time
	Cursor string // OlderPage.Cursor or ReadResult.Cursor of the last read, if any.
}

// OlderPage holds the newest messages up to Before, without a gap between them.
type OlderPage struct {
	Messages []Message
	Cursor   string
	Start    bool // The service has nothing older.
}

// ErrCursor means that the service no longer knows the cursor. The next call
// goes without it.
var ErrCursor = errors.New("the position in the history expired")
