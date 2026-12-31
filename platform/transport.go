package platform

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
)

var ErrUnsupported = errors.New("platform capability not supported")

// SourceResolver materializes an unambiguous account selector when creating a
// subscription. It must never change existing subscription bindings or log in.
type SourceResolver interface {
	ResolveSource(context.Context, Source) (Source, error)
}

// Transport has no approval policy, store, or agent state. Constructors must
// be local and side-effect free. Each operation owns and closes its external
// resources within ctx; no background worker survives a call.
type Transport interface {
	Read(context.Context, ReadRequest, func(ReadPage) error) (ReadResult, error)
	// Prepare validates and normalizes an immutable outbound intent without
	// sending. A plan calls this for every action before its first write.
	Prepare(context.Context, Outbound) (Outbound, error)
	Deliver(context.Context, Outbound) (Delivery, error)
}

type ReadRequest struct {
	Probe       bool // One incremental chat page, no lookback or thread fan-out.
	ColdStart   bool // Bound the initial page count even with a nonzero lower time bound.
	ThreadOnly  bool // Read the requested conversation thread without advancing the chat watermark.
	Buffered    bool // Consume the immutable directory-sync batch, never used for pre-send refreshes.
	Threads     []string
	ThreadRoots map[string]string
	// ThreadFrom is independent of From. An unvisited thread needs its full history.
	ThreadFrom  map[string]time.Time
	MissingRoot bool // ThreadOnly: fetch the root separately if the list omits it.
	// Recheck also returns messages at or before From, so that edits, deletions
	// and reactions on stored messages are seen. The newest page is returned
	// whatever its age, and older pages until From and RecheckFrom are covered.
	Recheck     bool
	RecheckFrom time.Time
	PageSize    int
	// ThreadLimit bounds the threads visited by this read. Zero keeps the
	// default of the adapter and a negative value visits none.
	ThreadLimit int
	// ThreadHints are visited first. ThreadSeen tells when each thread was last read.
	ThreadHints   []string
	ThreadSeen    map[string]time.Time
	Source        Source
	From, Through time.Time
}
type ReadPage struct {
	Messages []Message
	// Discovery and attempts are durable even if pagination fails. Only the
	// final successful page of a thread proves coverage for that thread.
	DiscoveredThreads    []string
	ThreadID             string
	ThreadCoveredThrough time.Time
	// CoveredThrough proves a complete prefix, not merely the newest message.
	// Zero keeps the last durable checkpoint while still storing messages.
	CoveredThrough time.Time
	// Listed is set when the service listed every message of an interval.
	Listed *Listing
}

// Listing proves coverage after From, up to and including Through. A stored
// message inside it that IDs does not name no longer exists. Thread is empty
// for the conversation itself, whose list omits replies.
type Listing struct {
	Thread        string
	From, Through time.Time
	IDs           []string
}
type ReadResult struct {
	Complete bool
	// LocalBuffer indicates only the currently retained push queue was drained.
	LocalBuffer, HoldAutomation bool
	// Start: nothing older than what is stored now exists at the service.
	Start bool
	// Skipped is the oldest message of a read that stopped before it was back at
	// From. Cursor is where HistoryPager goes on below the oldest one read.
	Skipped time.Time
	Cursor  string
}

type Outbound struct {
	Source         Source
	Original       Message
	Text           string
	Mentions       []string
	Quote          bool
	Thread         bool
	AITag          bool
	DisclosureText string
	OperationID    string
	MediaType      string // "file", "image" or "video"
	FilePath       string
	PosterPath     string // JPEG cover of a video, when the client could make one
	DurationMS     int64
	Note           string // text that goes out with the file, see Attachments.WithText
}

type DeliveryState string

const (
	DeliveryUnknown   DeliveryState = ""
	DeliveryRejected  DeliveryState = "rejected"
	DeliveryAccepted  DeliveryState = "accepted"
	DeliveryConfirmed DeliveryState = "confirmed"
)

type Delivery struct {
	State     DeliveryState
	Receipt   SendReceipt
	MessageID string
	// Detail is a sanitized diagnostic, not raw protocol output. A rejected
	// attachment shows it to the owner as the reason.
	Detail string
	// Said is how to say Detail in the owner's language. Without it Detail stands
	// as it is, the service's own words.
	Said owner.Said
}

// Why is the reason of a delivery for the owner.
func (d Delivery) Why() owner.Said {
	if d.Said.Text == d.Detail {
		return d.Said
	}
	return owner.Plain(d.Detail)
}

type ReceiptReader interface {
	ObserveDelivery(context.Context, SendReceipt) (Delivery, error)
}
type IdentityReader interface {
	Identity(context.Context, string) (*SelfInfo, error)
}
type MediaReader interface {
	DownloadMedia(context.Context, Message, string, string) error
}
type Reactor interface {
	AddEmoji(context.Context, Source, Message, string) error
	RemoveEmoji(context.Context, Source, Message, string) error
	AddTextEmotion(context.Context, Source, Message, string) error
}
type Recaller interface {
	Recall(context.Context, string, string, string) error
}

// AccountKey is unambiguous even when identifiers contain separators.
// Legacy profile-only state is handled by the owner, not by every adapter.
func AccountKey(instance, account string) string {
	return fmt.Sprintf("%d:%s%s", len(instance), instance, account)
}
func ConversationKey(instance string, source Source) string {
	id := source.ConversationID
	if id == "" {
		id = source.Target
	}
	return AccountKey(AccountKey(instance, source.Profile), source.Type+":"+id)
}

// DeliveryFeatures describes the variants understood by Prepare/Deliver.
// Prepare remains authoritative for the specific target and request.
type DeliveryFeatures struct{ Quotes, Mentions, Attachments bool }
type DeliveryFeatureProvider interface{ DeliveryFeatures() DeliveryFeatures }

// MutationOutcome is implemented by errors from optional write capabilities.
// A plain transport error has no evidence of rejection and remains unknown.
type MutationOutcome interface {
	error
	OutcomeUnknown() bool
}

func IsUnknownMutation(err error) bool {
	if err == nil {
		return false
	}
	var outcome MutationOutcome
	if errors.As(err, &outcome) {
		return outcome.OutcomeUnknown()
	}
	return true
}

// ReactionPreparer validates platform-specific reaction identifiers and target
// requirements without writing. Adapters with such restrictions implement it so
// a later action cannot reject an already partially delivered plan.
type Reaction struct {
	Emoji, Text string
	Remove      bool
}
type ReactionPreparer interface {
	PrepareReaction(context.Context, Source, Message, Reaction) error
}

// RetryHistory is sanitized audit evidence produced by an adapter's bounded
// retry policy. The bridge records it without interpreting protocol error kinds.
type RetryRecord struct {
	Attempt int    `json:"attempt"`
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
	DelayMS int64  `json:"delay_ms,omitempty"`
}
type RetryHistory interface {
	RetryHistory() []RetryRecord
}

// ReactionCatalog supplies stable choices for the control plane and automatic
// random reactions. Absence means there is no advertised random-choice set.
type ReactionCatalog interface{ ReactionEmojis() []string }
