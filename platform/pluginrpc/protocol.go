// Package pluginrpc defines the v1 connector contract. No application state,
// credentials, filesystem paths or raw vendor payloads cross this interface.
package pluginrpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	Version      = 1
	MaxFrame     = 1 << 20 // bytes, excluding LF
	maxCalls     = 16
	streamBuffer = 16
	rpcVersion   = "2.0"
)

var (
	ErrCursor      = errors.New("pluginrpc: history cursor expired")
	ErrProtocol    = errors.New("pluginrpc: invalid protocol")
	ErrOversize    = errors.New("pluginrpc: frame too large")
	ErrUnsupported = errors.New("pluginrpc: unsupported capability")
	ErrClosed      = errors.New("pluginrpc: disconnected")
	ErrBusy        = errors.New("pluginrpc: capacity exceeded")
	ErrRemote      = errors.New("pluginrpc: connector failed")
	validName      = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)
	validID        = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
)

type Method string

const (
	hello         Method = "plugin.hello"
	cancelRequest Method = "$/cancelRequest"
	streamEvent   Method = "stream.event"
	Identity      Method = "connector.identity"
	ResolveSource Method = "connector.resolve_source"
	Conversations Method = "connector.conversations"
	Ack           Method = "connector.ack"
	Read          Method = "connector.read"
	Prepare       Method = "connector.prepare"
	Deliver       Method = "connector.deliver"
	Stream        Method = "connector.stream"
	History       Method = "connector.history"
	Roster        Method = "connector.roster"
	Media         Method = "connector.media"
	React         Method = "connector.react"
	Recall        Method = "connector.recall"
	Receipt       Method = "connector.receipt"
	Shutdown      Method = "plugin.shutdown"
)

func (m Method) mutates() bool { return m == Deliver || m == React || m == Recall || m == Ack }

type Offer struct {
	Protocol    int    `json:"protocol"`
	ConnectorID string `json:"connector_id"`
	APIVersions []int  `json:"api_versions"`
}

type Hello struct {
	Transport    bool     `json:"transport,omitempty"`
	PageAck      bool     `json:"page_ack,omitempty"`
	Protocol     int      `json:"protocol"`
	ConnectorID  string   `json:"connector_id"`
	APIVersion   int      `json:"api_version"`
	AuthModel    string   `json:"auth_model"`
	Capabilities []Method `json:"capabilities"`
}

func (h Hello) Supports(m Method) bool { return m == Shutdown || slices.Contains(h.Capabilities, m) }

func (h Hello) allows(q Request) bool {
	r, ok := q.(*ReadRequest)
	return !ok || h.Transport || (!r.PushPages && r.Options == nil)
}

func (h Hello) valid() bool {
	if h.Protocol != Version || !validName.MatchString(h.ConnectorID) || h.APIVersion != 1 ||
		(h.AuthModel != "none" && h.AuthModel != "plugin" && h.AuthModel != "host") || len(h.Capabilities) == 0 {
		return false
	}
	for i, m := range h.Capabilities {
		if newRequest(m) == nil || m == Shutdown || slices.Contains(h.Capabilities[:i], m) {
			return false
		}
	}
	return (!h.PageAck || h.Transport && h.Supports(Read)) && (!h.Supports(Deliver) || h.Supports(Prepare))
}

func (o Offer) valid() bool {
	return o.Protocol == Version && validName.MatchString(o.ConnectorID) && slices.Contains(o.APIVersions, 1) &&
		!slices.ContainsFunc(o.APIVersions, func(n int) bool { return n < 1 })
}

func (h Hello) accepts(o Offer) bool {
	return h.valid() && o.valid() && o.ConnectorID == h.ConnectorID && slices.Contains(o.APIVersions, h.APIVersion)
}

type AgentSentState string

const (
	AgentSentUnknown  AgentSentState = ""
	AgentSentYes      AgentSentState = "yes"
	AgentSentNo       AgentSentState = "no"
	UntrustedExternal                = "untrusted_external"
)

type MutationOutcome string

const (
	Confirmed MutationOutcome = "confirmed"
	Rejected  MutationOutcome = "rejected"
	Unknown   MutationOutcome = "unknown"
)

type Source struct {
	Type           string `json:"type,omitempty"`
	Target         string `json:"target,omitempty"`
	TargetOpenID   string `json:"target_open_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	Profile        string `json:"profile,omitempty"`
}

func (s Source) valid() bool {
	return present(s.Type) && optionalText(s.Target, s.TargetOpenID, s.ConversationID, s.Profile) && (present(s.ConversationID) || present(s.Target) || present(s.TargetOpenID))
}

// A missing profile carries no new account evidence. The caller still pins
// the session to an account and resolves aliases before any mutation.
func (s Source) matches(profile, conversation string) bool {
	return (s.Profile == "" || profile == "" || s.Profile == profile) &&
		(s.ConversationID == "" || s.ConversationID == conversation)
}

func (p Page) inScope(s Source) bool {
	for _, m := range p.Messages {
		if !s.matches(m.Profile, m.ConversationID) {
			return false
		}
	}
	return true
}

func (e Event) inScope(s Source) bool {
	switch {
	case e.Message != nil:
		return s.matches(e.Message.Profile, e.Message.ConversationID)
	case e.Reaction != nil:
		return s.matches("", e.Reaction.ConversationID)
	case e.Hint != nil:
		return s.matches("", e.Hint.ConversationID)
	}
	return false
}

// An adapter may resolve a profile alias, never the destination.
func (s Source) sameDestination(other Source) bool {
	if present(s.Profile) && !present(other.Profile) {
		return false
	}
	s.Profile = other.Profile
	return s == other
}

func optionalText(values ...string) bool {
	for _, s := range values {
		if s != "" && !present(s) {
			return false
		}
	}
	return true
}

func present(s string) bool { return strings.TrimSpace(s) != "" }

type SenderKind string

const (
	SenderPerson     SenderKind = "person"
	SenderUnverified SenderKind = "unverified"
)

// These display fields inherit the enclosing message's provenance. In
// particular, a card has no callback payloads or executable action IDs.
type QuotedMessage struct {
	ID         string `json:"id,omitempty"`
	Sender     string `json:"sender,omitempty"`
	Content    string `json:"content"`
	CreateTime string `json:"create_time,omitempty"`
}

type MentionName struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Attachment struct {
	Video      *VideoInfo `json:"video,omitempty"`
	Error      string     `json:"error,omitempty"`
	ResourceID string     `json:"resource_id"`
	Kind       string     `json:"kind"`
	Type       string     `json:"type,omitempty"`
	FileName   string     `json:"file_name,omitempty"`
	MimeType   string     `json:"mime_type,omitempty"`
	Size       int64      `json:"size,omitempty"`
	PosterID   string     `json:"poster_id,omitempty"`
	DurationMS int64      `json:"duration_ms,omitempty"`
	Transcript string     `json:"transcript,omitempty"`
}

type RichRef struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Title     string `json:"title,omitempty"`
	URL       string `json:"url,omitempty"`
	NodeID    string `json:"node_id,omitempty"`
	MinutesID string `json:"minutes_id,omitempty"`
	Source    string `json:"source,omitempty"`
}

type MessageCard struct {
	Record   *MessageRecord `json:"record,omitempty"`
	Title    string         `json:"title,omitempty"`
	Subtitle string         `json:"subtitle,omitempty"`
	Theme    string         `json:"theme,omitempty"`
	Blocks   []CardBlock    `json:"blocks,omitempty"`
}

type CardBlock struct {
	Kind     string      `json:"kind"`
	Text     string      `json:"text,omitempty"`
	Theme    string      `json:"theme,omitempty"`
	URL      string      `json:"url,omitempty"`
	Columns  []string    `json:"columns,omitempty"`
	Rows     [][]string  `json:"rows,omitempty"`
	Children []CardBlock `json:"children,omitempty"`
}

func validBlocks(blocks []CardBlock, depth int) bool {
	for _, b := range blocks {
		if depth > 3 || !present(b.Kind) || !validBlocks(b.Children, depth+1) {
			return false
		}
		for _, row := range b.Rows {
			if row == nil {
				return false
			}
		}
	}
	return true
}

type MessageReaction struct {
	Emoji string   `json:"emoji"`
	Users []string `json:"users,omitempty"`
	Count int      `json:"count"`
}

type Message struct {
	Metadata            *Metadata         `json:"metadata,omitempty"`
	Platform            string            `json:"platform,omitempty"`
	Profile             string            `json:"profile,omitempty"`
	ThreadRootID        string            `json:"thread_root_id,omitempty"`
	CreateTimeUnixMilli int64             `json:"create_time_unix_milli,omitempty"`
	NativeTime          string            `json:"native_time,omitempty"`
	NativeQuoteTime     string            `json:"native_quote_time,omitempty"`
	Inactive            bool              `json:"inactive,omitempty"`
	Timezone            string            `json:"timezone,omitempty"`
	ReplyCount          int               `json:"reply_count,omitempty"`
	ViaBot              bool              `json:"via_bot,omitempty"`
	BotName             string            `json:"bot_name,omitempty"`
	BotAvatar           string            `json:"bot_avatar,omitempty"`
	Avatar              string            `json:"avatar,omitempty"`
	MentionNames        []MentionName     `json:"mention_names,omitempty"`
	MailRoute           string            `json:"mail_route,omitempty"`
	MailSender          string            `json:"mail_sender,omitempty"`
	ClientMessageID     string            `json:"client_message_id,omitempty"`
	EditedAt            int64             `json:"edited_at,omitempty"`
	Deleted             bool              `json:"deleted,omitempty"`
	IsBot               bool              `json:"is_bot,omitempty"`
	SenderKind          SenderKind        `json:"sender_kind,omitempty"`
	System              bool              `json:"system,omitempty"`
	MentionsMe          bool              `json:"mentions_me,omitempty"`
	MentionIDs          []string          `json:"mention_ids,omitempty"`
	QuotedMessage       *QuotedMessage    `json:"quoted_message,omitempty"`
	Attachments         []Attachment      `json:"attachments,omitempty"`
	RichRefs            []RichRef         `json:"rich_refs,omitempty"`
	Card                *MessageCard      `json:"card,omitempty"`
	Reactions           []MessageReaction `json:"reactions,omitempty"`
	ID                  string            `json:"id"`
	OpenMessageID       string            `json:"open_message_id,omitempty"`
	ConversationID      string            `json:"conversation_id"`
	SenderUserID        string            `json:"sender_user_id,omitempty"`
	SenderOpenID        string            `json:"sender_open_id,omitempty"`
	Sender              string            `json:"sender,omitempty"`
	IsSelf              bool              `json:"is_self,omitempty"`
	AgentSent           AgentSentState    `json:"agent_sent,omitempty"`
	Content             string            `json:"content,omitempty"`
	CreateTime          string            `json:"create_time,omitempty"`
	ThreadID            string            `json:"thread_id,omitempty"`
	ResourceIDs         []string          `json:"resource_ids,omitempty"`
	Provenance          string            `json:"provenance"`
}

func (m Message) valid() bool {
	if !optionalText(m.ClientMessageID, m.OpenMessageID, m.SenderUserID, m.SenderOpenID, m.ThreadID, m.ThreadRootID, m.Profile) ||
		m.EditedAt < 0 || !allPresent(m.MentionIDs) ||
		(m.QuotedMessage != nil && (!optionalText(m.QuotedMessage.ID) || !timestamp(m.QuotedMessage.CreateTime))) ||
		(m.SenderKind != "" && m.SenderKind != SenderPerson && m.SenderKind != SenderUnverified) ||
		(m.Card != nil && !validBlocks(m.Card.Blocks, 1)) {
		return false
	}
	for _, name := range m.MentionNames {
		if !present(name.ID) {
			return false
		}
	}
	for _, a := range m.Attachments {
		if !present(a.ResourceID) || !present(a.Kind) || !optionalText(a.PosterID) || a.Size < 0 || a.DurationMS < 0 {
			return false
		}
	}
	for _, ref := range m.RichRefs {
		if !present(ref.ID) || !present(ref.Kind) || !optionalText(ref.NodeID, ref.MinutesID) {
			return false
		}
	}
	for _, r := range m.Reactions {
		if !present(r.Emoji) || r.Count < 0 || !allPresent(r.Users) {
			return false
		}
	}
	return present(m.ID) && present(m.ConversationID) && m.Provenance == UntrustedExternal && timestamp(m.CreateTime) &&
		(m.AgentSent == AgentSentUnknown || m.AgentSent == AgentSentYes || m.AgentSent == AgentSentNo) && allPresent(m.ResourceIDs)
}

func allPresent(ids []string) bool {
	for _, id := range ids {
		if !present(id) {
			return false
		}
	}
	return true
}

func timestamp(s string) bool {
	if s == "" {
		return true
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

type Outbound struct {
	Original       *Message `json:"original,omitempty"`
	PosterID       string   `json:"poster_id,omitempty"`
	DurationMS     int64    `json:"duration_ms,omitempty"`
	Source         Source   `json:"source"`
	OperationID    string   `json:"operation_id"`
	OriginalID     string   `json:"original_id,omitempty"`
	Text           string   `json:"text,omitempty"`
	Mentions       []string `json:"mentions,omitempty"`
	Thread         bool     `json:"thread,omitempty"`
	Note           string   `json:"note,omitempty"`
	Quote          bool     `json:"quote,omitempty"`
	AITag          bool     `json:"ai_tag,omitempty"`
	DisclosureText string   `json:"disclosure_text,omitempty"`
	MediaType      string   `json:"media_type,omitempty"`
	ResourceID     string   `json:"resource_id,omitempty"`
}

func (o Outbound) valid() bool {
	return validOriginal(o.Original, o.Source, o.OriginalID) && o.DurationMS >= 0 && o.Source.valid() && optionalText(o.OriginalID, o.Text, o.MediaType, o.ResourceID, o.PosterID) && present(o.OperationID) && (present(o.Text) || present(o.ResourceID)) &&
		(!o.Quote && !o.Thread || present(o.OriginalID)) && allPresent(o.Mentions) && (present(o.MediaType) == present(o.ResourceID))
}

type SendReceipt struct {
	FileID             string `json:"file_id,omitempty"`
	OpenTaskID         string `json:"open_task_id,omitempty"`
	UUID               string `json:"uuid,omitempty"`
	ConversationID     string `json:"conversation_id,omitempty"`
	Profile            string `json:"profile,omitempty"`
	OpenMessageID      string `json:"open_message_id,omitempty"`
	OpenConversationID string `json:"open_conversation_id,omitempty"`
}

func (r SendReceipt) valid() bool {
	return optionalText(r.OpenTaskID, r.UUID, r.OpenMessageID, r.FileID, r.ConversationID, r.Profile, r.OpenConversationID) &&
		(present(r.OpenTaskID) || present(r.UUID) || present(r.OpenMessageID) || present(r.FileID))
}

type Mutation struct {
	Said      *Explanation    `json:"said,omitempty"`
	Accepted  bool            `json:"accepted,omitempty"`
	Detail    string          `json:"detail,omitempty"`
	Outcome   MutationOutcome `json:"outcome"`
	MessageID string          `json:"message_id,omitempty"`
	Receipt   *SendReceipt    `json:"receipt,omitempty"`
}

type Page struct {
	Pages          []ReadBoundary `json:"pages,omitempty"`
	LocalBuffer    bool           `json:"local_buffer,omitempty"`
	HoldAutomation bool           `json:"hold_automation,omitempty"`
	Skipped        string         `json:"skipped,omitempty"`
	BatchID        string         `json:"batch_id,omitempty"`
	Messages       []Message      `json:"messages"`
	Cursor         string         `json:"cursor,omitempty"`
	CoveredThrough string         `json:"covered_through,omitempty"`
	Complete       bool           `json:"complete,omitempty"`
	Start          bool           `json:"start,omitempty"`
}

type Contact struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	Kind       string `json:"kind"`
	Provenance string `json:"provenance"`
}

type RosterPage struct {
	Entries []Contact `json:"entries"`
	Cursor  string    `json:"cursor,omitempty"`
}

type MediaChunk struct {
	Data       []byte `json:"data"`
	Cursor     string `json:"cursor,omitempty"`
	Provenance string `json:"provenance"`
}

type SelfInfo struct {
	Avatar     string `json:"avatar,omitempty"`
	Source     string `json:"source,omitempty"`
	Nick       string `json:"nick,omitempty"`
	UserID     string `json:"user_id,omitempty"`
	OpenID     string `json:"open_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Workspace  string `json:"workspace,omitempty"`
	Provenance string `json:"provenance"`
}

type ActiveConversation struct {
	Metadata                   *Metadata `json:"metadata,omitempty"`
	LastMessage                *Message  `json:"last_message,omitempty"`
	Type                       string    `json:"type,omitempty"`
	ID                         string    `json:"id"`
	Source                     Source    `json:"source"`
	Title                      string    `json:"title,omitempty"`
	UnreadCount                int       `json:"unread_count,omitempty"`
	LastMessageCreateUnixMilli int64     `json:"last_message_create_unix_milli,omitempty"`
	Provenance                 string    `json:"provenance"`
}

type ConversationPage struct {
	Entries []ActiveConversation `json:"entries"`
	Cursor  string               `json:"cursor,omitempty"`
	BatchID string               `json:"batch_id,omitempty"`
}

type ReactionChange struct {
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	Emoji          string `json:"emoji"`
	User           string `json:"user"`
	Removed        bool   `json:"removed,omitempty"`
}

// Hint carries no message body or evidence of coverage.
type Hint struct {
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id,omitempty"`
	ThreadID       string `json:"thread_id,omitempty"`
	SingleChat     bool   `json:"single_chat,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
}

type Event struct {
	Cursor   string          `json:"cursor"`
	DedupKey string          `json:"dedup_key"`
	Message  *Message        `json:"message,omitempty"`
	Revised  bool            `json:"revised,omitempty"`
	Reaction *ReactionChange `json:"reaction,omitempty"`
	Hint     *Hint           `json:"hint,omitempty"`
}

func (e Event) valid() bool {
	if !present(e.Cursor) || !present(e.DedupKey) || len(e.DedupKey) > 256 {
		return false
	}
	switch {
	case e.Message != nil:
		return e.Reaction == nil && e.Hint == nil && e.Message.valid()
	case e.Revised:
		return false
	case e.Reaction != nil:
		r := e.Reaction
		return e.Hint == nil && present(r.ConversationID) && present(r.MessageID) && present(r.Emoji) && present(r.User)
	case e.Hint != nil:
		return present(e.Hint.ConversationID) && optionalText(e.Hint.MessageID, e.Hint.ThreadID) && timestamp(e.Hint.CreatedAt)
	default:
		return false
	}
}

// A connector receives concrete pointer requests. Emit is synchronous, only
// available during Stream, and may not be retained after Call returns.
type Emit func(Event) error
type Connector interface {
	Call(context.Context, Request, Emit) (Result, error)
}

type Request interface {
	Method() Method
	valid() bool
}

type IdentityRequest struct {
	Profile string `json:"profile,omitempty"`
}

type ResolveSourceRequest struct {
	Source Source `json:"source"`
}

type ConversationsRequest struct {
	Profile      string `json:"profile,omitempty"`
	Cursor       string `json:"cursor,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	ExcludeMuted bool   `json:"exclude_muted,omitempty"`
}

type AckRequest struct {
	Profile string `json:"profile,omitempty"`
	BatchID string `json:"batch_id"`
}

type ReadRequest struct {
	PushPages bool `json:"push_pages,omitempty"`
	onPage    func(*Page) error
	Options   *ReadOptions `json:"options,omitempty"`
	Source    Source       `json:"source"`
	From      string       `json:"from,omitempty"`
	Through   string       `json:"through,omitempty"`
	Cursor    string       `json:"cursor,omitempty"`
}

type PrepareRequest Outbound
type DeliverRequest Outbound
type StreamRequest struct {
	Source Source `json:"source"`
	Cursor string `json:"cursor,omitempty"`
}

type HistoryRequest struct {
	Source Source `json:"source"`
	Before string `json:"before,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type RosterRequest struct {
	Profile string `json:"profile,omitempty"`
	Query   string `json:"query,omitempty"`
	Cursor  string `json:"cursor,omitempty"`
}

type MediaRequest struct {
	transfers  *mediaTransfers
	Message    *Message `json:"message,omitempty"`
	Source     Source   `json:"source"`
	MessageID  string   `json:"message_id"`
	ResourceID string   `json:"resource_id"`
	Cursor     string   `json:"cursor,omitempty"`
}

type RecallRequest struct {
	Source      Source `json:"source"`
	MessageID   string `json:"message_id"`
	OperationID string `json:"operation_id"`
}

type ReactRequest struct {
	Original *Message `json:"original,omitempty"`
	RecallRequest
	Emoji  string `json:"emoji,omitempty"`
	Text   string `json:"text,omitempty"`
	Remove bool   `json:"remove,omitempty"`
}

type ReceiptRequest SendReceipt
type ShutdownRequest struct{}

func (*IdentityRequest) Method() Method      { return Identity }
func (*ResolveSourceRequest) Method() Method { return ResolveSource }
func (*ConversationsRequest) Method() Method { return Conversations }
func (*AckRequest) Method() Method           { return Ack }
func (*ReadRequest) Method() Method          { return Read }
func (*PrepareRequest) Method() Method       { return Prepare }
func (*DeliverRequest) Method() Method       { return Deliver }
func (*StreamRequest) Method() Method        { return Stream }
func (*HistoryRequest) Method() Method       { return History }
func (*RosterRequest) Method() Method        { return Roster }
func (*MediaRequest) Method() Method         { return Media }
func (*ReactRequest) Method() Method         { return React }
func (*RecallRequest) Method() Method        { return Recall }
func (*ReceiptRequest) Method() Method       { return Receipt }
func (*ShutdownRequest) Method() Method      { return Shutdown }

func (q *IdentityRequest) valid() bool      { return optionalText(q.Profile) }
func (q *ResolveSourceRequest) valid() bool { return q.Source.valid() }
func (q *ConversationsRequest) valid() bool { return optionalText(q.Profile) && q.Limit >= 0 }
func (q *AckRequest) valid() bool           { return optionalText(q.Profile) && present(q.BatchID) }

func (q *ReadRequest) valid() bool {
	return q.Options.valid() && q.Source.valid() && timestamp(q.From) && timestamp(q.Through)
}

func (q *PrepareRequest) valid() bool { return Outbound(*q).valid() }
func (q *DeliverRequest) valid() bool { return Outbound(*q).valid() }

func (q *StreamRequest) valid() bool {
	s := q.Source
	return s.valid() || (s.ConversationID == "" && s.Target == "" && s.TargetOpenID == "" &&
		present(s.Profile) && strings.TrimSpace(s.Profile) == s.Profile && optionalText(s.Type))
}

func (q *HistoryRequest) valid() bool { return q.Source.valid() && timestamp(q.Before) }
func (*RosterRequest) valid() bool    { return true }

func (q *MediaRequest) valid() bool {
	return validOriginal(q.Message, q.Source, q.MessageID) && q.Source.valid() && present(q.MessageID) && present(q.ResourceID)
}

func (q *ReactRequest) valid() bool {
	return validOriginal(q.Original, q.Source, q.MessageID) && q.RecallRequest.valid() && (present(q.Emoji) != present(q.Text)) && (!q.Remove || present(q.Emoji))
}

func (q *RecallRequest) valid() bool {
	return q.Source.valid() && present(q.OperationID) && present(q.MessageID)
}

func (q *ReceiptRequest) valid() bool { return SendReceipt(*q).valid() }
func (*ShutdownRequest) valid() bool  { return true }

func newRequest(m Method) Request {
	switch m {
	case Identity:
		return &IdentityRequest{}
	case ResolveSource:
		return &ResolveSourceRequest{}
	case Conversations:
		return &ConversationsRequest{}
	case Ack:
		return &AckRequest{}
	case Read:
		return &ReadRequest{}
	case Prepare:
		return &PrepareRequest{}
	case Deliver:
		return &DeliverRequest{}
	case Stream:
		return &StreamRequest{}
	case History:
		return &HistoryRequest{}
	case Roster:
		return &RosterRequest{}
	case Media:
		return &MediaRequest{}
	case React:
		return &ReactRequest{}
	case Recall:
		return &RecallRequest{}
	case Receipt:
		return &ReceiptRequest{}
	case Shutdown:
		return &ShutdownRequest{}
	}
	return nil
}

// Result has exactly one payload, except Stream and Shutdown, which return {}.
type Result struct {
	Identity      *SelfInfo         `json:"identity,omitempty"`
	Source        *Source           `json:"source,omitempty"`
	Conversations *ConversationPage `json:"conversations,omitempty"`
	Page          *Page             `json:"page,omitempty"`
	Prepared      *Outbound         `json:"prepared,omitempty"`
	Mutation      *Mutation         `json:"mutation,omitempty"`
	Roster        *RosterPage       `json:"roster,omitempty"`
	Media         *MediaChunk       `json:"media,omitempty"`
}

func (r Result) valid(q Request) bool {
	count := 0
	for _, set := range []bool{r.Identity != nil, r.Source != nil, r.Conversations != nil, r.Page != nil, r.Prepared != nil, r.Mutation != nil, r.Roster != nil, r.Media != nil} {
		if set {
			count++
		}
	}
	if q.Method() == Stream || q.Method() == Shutdown {
		return count == 0
	}
	if count != 1 {
		return false
	}
	switch q.Method() {
	case Identity:
		who := r.Identity
		return who != nil && who.Provenance == UntrustedExternal && optionalText(who.UserID, who.OpenID) && (present(who.OpenID) || (present(who.UserID) && !strings.EqualFold(strings.TrimSpace(who.UserID), "PUBLIC-ACCOUNT")))
	case ResolveSource:
		p, ok := q.(*ResolveSourceRequest)
		return ok && r.Source != nil && r.Source.valid() && p.Source.sameDestination(*r.Source)
	case Conversations:
		if r.Conversations == nil || r.Conversations.Entries == nil || !optionalText(r.Conversations.BatchID) {
			return false
		}
		profile := q.(*ConversationsRequest).Profile
		for _, e := range r.Conversations.Entries {
			if profile != "" && e.Source.Profile != "" && e.Source.Profile != profile {
				return false
			}
			if m := e.LastMessage; m != nil && !e.Source.matches(m.Profile, m.ConversationID) {
				return false
			}
			if (e.LastMessage != nil && !e.LastMessage.valid()) || !present(e.ID) || !e.Source.valid() || e.Provenance != UntrustedExternal || e.UnreadCount < 0 || e.LastMessageCreateUnixMilli < 0 {
				return false
			}
		}
		return true
	case Read, History:
		if r.Page == nil || r.Page.Messages == nil || !optionalText(r.Page.BatchID) || !timestamp(r.Page.CoveredThrough) || !timestamp(r.Page.Skipped) {
			return false
		}
		for _, m := range r.Page.Messages {
			if !m.valid() {
				return false
			}
		}
		switch request := q.(type) {
		case *ReadRequest:
			if !r.Page.inScope(request.Source) {
				return false
			}
		case *HistoryRequest:
			if !r.Page.inScope(request.Source) {
				return false
			}
		}
		if !r.Page.validPages() {
			return false
		}
		if q.Method() == History {
			return len(r.Page.Pages) == 0 && r.Page.CoveredThrough == "" && !r.Page.Complete && !r.Page.LocalBuffer && !r.Page.HoldAutomation && r.Page.Skipped == "" && r.Page.BatchID == ""
		}
		return true
	case Prepare:
		p, ok := q.(*PrepareRequest)
		return ok && r.Prepared != nil && r.Prepared.valid() && r.Prepared.OperationID == p.OperationID && p.Source.sameDestination(r.Prepared.Source) &&
			r.Prepared.OriginalID == p.OriginalID && r.Prepared.ResourceID == p.ResourceID && r.Prepared.PosterID == p.PosterID
	case Deliver, React, Recall, Receipt, Ack:
		m := r.Mutation
		return m != nil && (!m.Accepted || m.Outcome == Unknown) && (m.Outcome == Confirmed || m.Outcome == Rejected || m.Outcome == Unknown) && (m.Receipt == nil || m.Receipt.valid())
	case Roster:
		if r.Roster == nil || r.Roster.Entries == nil {
			return false
		}
		for _, e := range r.Roster.Entries {
			if !present(e.ID) || (e.Kind != "user" && e.Kind != "group") || e.Provenance != UntrustedExternal {
				return false
			}
		}
		return true
	case Media:
		return r.Media != nil && r.Media.Data != nil && len(r.Media.Data) <= MediaChunkSize && r.Media.Provenance == UntrustedExternal
	}
	return false
}

// Only notifications omit ID. Error responses to uncorrelatable input use null.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *string         `json:"id,omitempty"`
	Method  Method          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *string         `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

const readPage Method = "read.page"
const readAck Method = "read.ack"

type pageNotification struct {
	RequestID string `json:"request_id"`
	Page      *Page  `json:"page"`
}

type streamNotification struct {
	RequestID string `json:"request_id"`
	Event     Event  `json:"event"`
}

type cancellation struct {
	ID string `json:"id"`
}

func marshalFrame(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, ErrProtocol
	}
	if len(b) > MaxFrame {
		return nil, ErrOversize
	}
	return append(b, '\n'), nil
}

// Only the server resynchronizes after bad input. A host must disconnect
// immediately, even when a broken plugin never finishes an oversized line.
func readFrame(r *bufio.Reader, resync bool) ([]byte, error) {
	var b []byte
	for {
		part, err := r.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull {
			if err == io.EOF && len(b)+len(part) > 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if len(b)+len(part) > MaxFrame+1 || (err == bufio.ErrBufferFull && len(b)+len(part) > MaxFrame) {
			for resync && err == bufio.ErrBufferFull {
				_, err = r.ReadSlice('\n')
			}
			return nil, ErrOversize
		}
		b = append(b, part...)
		if err == nil {
			return b[:len(b)-1], nil
		}
	}
}

func decode(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return ErrProtocol
	}
	return nil
}

// encoding/json normally accepts duplicate keys, null scalar values and
// case-insensitive field aliases. Reject these before decoding typed payloads.
func checkFrame(b []byte) error {
	if !utf8.Valid(b) || !json.Valid(b) {
		return errParse
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return checkValue(d, 0, "", b)
}

var errParse = errors.New("pluginrpc: parse error")

func checkValue(d *json.Decoder, depth int, field string, frame []byte) error {
	if depth > 16 {
		return ErrProtocol
	}
	t, err := d.Token()
	if err == nil && t == nil && depth == 1 && field == "id" {
		// Only an uncorrelatable error response may have a null ID.
		var failure struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   *struct {
				Code    *int    `json:"code"`
				Message *string `json:"message"`
			} `json:"error"`
		}
		if decode(frame, &failure) == nil && failure.JSONRPC == rpcVersion && failure.Error != nil &&
			failure.Error.Code != nil && failure.Error.Message != nil {
			return nil
		}
	}
	if err != nil || t == nil {
		return ErrProtocol
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	var seen map[string]bool
	if delim == '{' {
		seen = make(map[string]bool)
	}
	for d.More() {
		var name string
		if seen != nil {
			k, err := d.Token()
			key, ok := k.(string)
			if err != nil || !ok || seen[key] || !validName.MatchString(key) {
				return ErrProtocol
			}
			seen[key] = true
			name = key
		}
		if err := checkValue(d, depth+1, name, frame); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}
