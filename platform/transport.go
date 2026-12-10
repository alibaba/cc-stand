package platform

import (
	"context"
	"errors"
	"fmt"
	"time"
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
	Source        Source
	From, Through time.Time
}
type ReadPage struct {
	Messages []Message
	// CoveredThrough proves a complete prefix, not merely the newest message.
	// Zero keeps the last durable checkpoint while still storing messages.
	CoveredThrough time.Time
}
type ReadResult struct{ Complete bool }

type Outbound struct {
	Source         Source
	Original       Message
	Text           string
	Mentions       []string
	Quote          bool
	AITag          bool
	DisclosureText string
	OperationID    string
	MediaType      string
	FilePath       string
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
	// Detail is a sanitized diagnostic, not raw protocol output.
	Detail string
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
