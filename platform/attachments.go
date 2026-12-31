package platform

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
)

// Attachments is what the composer may send through a connector right now. It
// is projected onto the source row, so a connector must answer without I/O.
type Attachments struct {
	Send bool `json:"send"`
	// Reason is shown when Send is false: what is missing and where to fix it.
	Reason     string      `json:"reason,omitempty"`
	ReasonSaid *owner.Said `json:"reasonSaid,omitempty"`
	// FileSetupRequired means native images can still be available independently.
	FileSetupRequired bool `json:"fileSetupRequired,omitempty"`
	// MaxBytes bounds any single file.
	MaxBytes int64 `json:"maxBytes,omitempty"`
	// Image and Video are "native" (shown or played in the chat) or "file".
	Image string `json:"image,omitempty"`
	Video string `json:"video,omitempty"`
	// ImageMaxBytes bounds native images. Larger ones are sent as files.
	ImageMaxBytes int64 `json:"imageMaxBytes,omitempty"`
	// VideoTypes lists the extensions a native video may have. Empty means any.
	VideoTypes []string `json:"videoTypes,omitempty"`
	// VideoPoster is set when a native video needs a cover image.
	VideoPoster bool `json:"videoPoster,omitempty"`
	// WithText means that the text and the reply target in the composer go out
	// with the file, as in a mail. Outbound.Note carries the text.
	WithText bool `json:"withText,omitempty"`
	// Note is an extra line under the preview.
	Note     string      `json:"note,omitempty"`
	NoteSaid *owner.Said `json:"noteSaid,omitempty"`
}

const (
	MediaNative = "native"
	MediaAsFile = "file"
)

// AttachmentProvider is implemented by connectors that can send files. scopes
// are the permissions recorded on the source, which may be empty.
type AttachmentProvider interface {
	Attachments(scopes []string) Attachments
}

// ErrTransferCancelled is returned by CommitTransfer after a cancellation.
var ErrTransferCancelled = errors.New("transfer cancelled")

// CommitLimit bounds the step after the commit. It is as long as the upload's,
// because some services take the bytes and send them in that one step.
const CommitLimit = 30 * time.Minute

// Transfer follows one outgoing attachment. The owner can cancel it only while
// nothing can have reached the chat, so a cancelled send is known to be unsent.
type Transfer struct {
	mu        sync.Mutex
	base      context.Context
	cancel    context.CancelFunc
	finish    context.CancelFunc
	committed bool
	cancelled bool
	sent      int64
	total     int64
}

type transferKey struct{}

// WithTransfer derives the cancellable upload context from base. After a
// commit the send continues on base alone, for up to CommitLimit.
func WithTransfer(base context.Context, total int64) (context.Context, *Transfer) {
	ctx, cancel := context.WithCancel(base)
	t := &Transfer{cancel: cancel, finish: func() {}, total: total}
	t.base = context.WithValue(base, transferKey{}, t)
	return context.WithValue(ctx, transferKey{}, t), t
}

// Cancel reports whether the attachment is certain not to be sent.
func (t *Transfer) Cancel() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.committed {
		return false
	}
	t.cancelled = true
	t.cancel()
	return true
}

func (t *Transfer) Cancelled() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cancelled
}

// Progress returns bytes handed to the service, the total, and whether the
// send is past the point of cancellation.
func (t *Transfer) Progress() (int64, int64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sent, t.total, t.committed
}

func (t *Transfer) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cancel()
	t.finish()
}

// ReportTransfer records upload progress. It does nothing outside a transfer.
func ReportTransfer(ctx context.Context, sent int64) {
	if t, ok := ctx.Value(transferKey{}).(*Transfer); ok {
		t.mu.Lock()
		t.sent = min(sent, t.total)
		t.mu.Unlock()
	}
}

// CommitTransfer marks the last step before the message can reach the chat.
// Use the returned context for that step: the owner can no longer cancel it.
func CommitTransfer(ctx context.Context) (context.Context, error) {
	t, ok := ctx.Value(transferKey{}).(*Transfer)
	if !ok {
		return ctx, ctx.Err()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancelled {
		return ctx, ErrTransferCancelled
	}
	if err := ctx.Err(); err != nil {
		return ctx, err
	}
	t.committed = true
	t.base, t.finish = context.WithTimeout(t.base, CommitLimit)
	return t.base, nil
}
