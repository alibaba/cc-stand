// Package platform defines message transport contracts independent of application state.
package platform

import "strings"

// Wire field names are retained so existing message archives and YAML remain readable.
type Source struct {
	Type           string `yaml:"type" json:"type"`
	Target         string `yaml:"target" json:"target"`
	TargetOpenID   string `yaml:"target_open_id" json:"target_open_id"`
	ConversationID string `yaml:"conversation_id,omitempty" json:"conversation_id,omitempty"`
	Profile        string `yaml:"profile,omitempty" json:"profile,omitempty"`
}

// AgentSentState reports whether the platform marked a message as sent by an AI
// agent rather than typed by a human.
//
// Tri-state on purpose. "No" is a positive statement from the platform (a human
// typed this), which is a different fact from "the platform told us nothing"
// (AgentSentUnknown). Collapsing the two would make every caller guess, and the
// owner-reply guard is exactly the place that must not guess: it decides whether
// a self message means "the human owner already answered" or "another consumer of
// the same account answered", and getting it wrong either talks over the owner or
// silently disables every direct chat.
//
// The zero value is AgentSentUnknown, so messages archived before this field
// existed — and adapters with no such signal — stay explicitly unknown instead of
// silently claiming "human". Additive and omitempty: existing stores load
// unchanged.
type AgentSentState string

const (
	AgentSentUnknown AgentSentState = ""
	AgentSentYes     AgentSentState = "yes"
	AgentSentNo      AgentSentState = "no"
)

// SenderKind tells whether a service proved who is behind a message. The zero
// value means that the adapter has nothing to add to Message.IsBot.
type SenderKind string

const (
	// SenderPerson: the service names a person, whatever app the message came through.
	SenderPerson SenderKind = "person"
	// SenderUnverified: the message came through an app and the account behind it
	// could not be looked up yet, or a mail names the owner's address and nothing
	// shows that he sent it. It is shown as a person and never answered automatically.
	SenderUnverified SenderKind = "unverified"
)

type MessageReaction struct {
	Emoji string
	Users []string
	Count int
}
type Message struct {
	ClientMessageID     string            `json:"-"` // Slack client_msg_id, for matching an echo before its receipt.
	EditedAt            int64             `json:"edited_at,omitempty"`
	Deleted             bool              `json:"deleted,omitempty"`
	Inactive            bool              `json:"inactive,omitempty"`
	Timezone            string            `json:"timezone,omitempty"`
	ReplyCount          int               `json:"replyCount,omitempty"`
	Reactions           []MessageReaction `json:"reactions,omitempty"`
	ViaBot              bool              `json:"viaBot,omitempty"`
	BotName             string            `json:"botName,omitempty"`
	BotAvatar           string            `json:"botAvatar,omitempty"`
	IsBot               bool              `json:"isBot,omitempty"`
	SenderKind          SenderKind        `json:"sender_kind,omitempty"`
	Avatar              string            `json:"avatar,omitempty"`
	Card                *MessageCard      `json:"card,omitempty"`
	System              bool              `json:"system,omitempty"`
	MentionIDs          []string          `json:"-"` // Authoritative Slack IDs, independent of display text.
	MentionNames        map[string]string `json:"mention_names,omitempty"`
	ThreadRootID        string            `json:"thread_root_id,omitempty"`
	Platform            string            `json:"platform,omitempty"`
	ID                  string            `json:"id"`
	OpenMessageID       string            `json:"open_message_id"`
	ConversationID      string            `json:"conversation_id"`
	Sender              string            `json:"sender"`
	SenderUserID        string            `json:"sender_user_id"`
	SenderOpenID        string            `json:"sender_open_id"`
	MentionsMe          bool              `json:"mentions_me,omitempty"`
	ThreadID            string            `json:"thread_id,omitempty"`
	IsSelf              bool              `json:"is_self,omitempty"`
	AgentSent           AgentSentState    `json:"agent_sent,omitempty"`
	Content             string            `json:"content"`
	QuotedMessage       *QuotedMessage    `json:"quoted_message,omitempty"`
	Attachments         []Attachment      `json:"attachments,omitempty"`
	RichRefs            []RichRef         `json:"rich_refs,omitempty"`
	CreateTime          string            `json:"create_time"`
	CreateTimeUnixMilli int64             `json:"create_time_unix_milli"`
	Profile             string            `json:"profile,omitempty"`
	Raw                 map[string]any    `json:"raw,omitempty"`
}

type QuotedMessage struct {
	ID         string `json:"id,omitempty"`
	Sender     string `json:"sender,omitempty"`
	Content    string `json:"content"`
	CreateTime string `json:"create_time,omitempty"`
}

type SendReceipt struct {
	FileID         string `json:"file_id,omitempty"`
	OpenTaskID     string `json:"open_task_id,omitempty"`
	UUID           string `json:"uuid,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	Profile        string `json:"profile,omitempty"`
	// OpenMessageID is set only when the send response itself carries a platform
	// message id. Empty means this send did not return one; callers must not
	// invent it from OpenTaskID or UUID.
	OpenMessageID string `json:"open_message_id,omitempty"`
	// OpenConversationID is set only when the send response itself carries a
	// platform conversation id, distinct from ConversationID (the destination
	// the caller already knew).
	OpenConversationID string `json:"open_conversation_id,omitempty"`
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

type RichContent struct {
	Ref       RichRef `json:"ref"`
	Title     string  `json:"title,omitempty"`
	Text      string  `json:"text,omitempty"`
	Truncated bool    `json:"truncated,omitempty"`
	Error     string  `json:"error,omitempty"`
}

type RichSearchResult struct {
	Kind      string `json:"kind"`
	Title     string `json:"title,omitempty"`
	URL       string `json:"url,omitempty"`
	NodeID    string `json:"node_id,omitempty"`
	MinutesID string `json:"minutes_id,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	Owner     string `json:"owner,omitempty"`
}

type VideoInfo struct {
	Duration    int    `json:"duration,omitempty"`
	Poster      bool   `json:"poster,omitempty"`
	Playable    bool   `json:"playable,omitempty"`
	Finder      bool   `json:"finder,omitempty"`
	Nickname    string `json:"nickname,omitempty"`
	Description string `json:"description,omitempty"`
}

type Attachment struct {
	Transcript string     `json:"transcript,omitempty"`
	Video      *VideoInfo `json:"video,omitempty"`
	Size       int64      `json:"size,omitempty"`
	Kind       string     `json:"kind"`
	Type       string     `json:"type"`
	ResourceID string     `json:"resource_id"`
	LocalPath  string     `json:"local_path,omitempty"`
	FileName   string     `json:"file_name,omitempty"`
	MimeType   string     `json:"mime_type,omitempty"`
	Error      string     `json:"error,omitempty"`
	// PosterID is a second resource of the same message: a video's cover image.
	PosterID   string `json:"poster_id,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

type Contact struct {
	Name           string `json:"name"`
	Nick           string `json:"nick"`
	UserID         string `json:"userId"`
	OpenDingTalkID string `json:"openDingTalkId"`
	Department     string `json:"department"`
	Profile        string `json:"profile,omitempty"`
}

type Group struct {
	Title              string `json:"title"`
	OpenConversationID string `json:"openConversationId"`
	MemberCount        int    `json:"memberCount"`
	MyRole             string `json:"myRole"`
	GroupType          string `json:"groupType"`
	CreateAt           string `json:"createAt"`
	Profile            string `json:"profile,omitempty"`
}

type ActiveConversation struct {
	ID                         string         `json:"id"`
	Title                      string         `json:"title"`
	Type                       string         `json:"type"`
	UnreadCount                int            `json:"unread_count"`
	LastMessageCreateUnixMilli int64          `json:"last_message_create_unix_milli,omitempty"`
	Source                     Source         `json:"source"`
	LastMessage                Message        `json:"last_message,omitempty"`
	Raw                        map[string]any `json:"raw,omitempty"`
}

type ConversationMessages struct {
	ConversationID string    `json:"conversation_id"`
	Title          string    `json:"title,omitempty"`
	SingleChat     bool      `json:"single_chat"`
	Profile        string    `json:"profile,omitempty"`
	Messages       []Message `json:"messages"`
}

type SelfInfo struct {
	Avatar    string `json:"avatar,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Nick      string `json:"nick"`
	Name      string `json:"name"`
	UserID    string `json:"userId"`
	OpenID    string `json:"openId"`
	Source    string `json:"source,omitempty"`
}

type TodoCreateInput struct {
	Title           string
	ExecutorUserIDs []string
	DueAt           string
	Priority        int
	Recurrence      string
}

type TodoTask struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Done     bool   `json:"done"`
	DueAt    string `json:"due_at,omitempty"`
	Priority int    `json:"priority,omitempty"`
	Profile  string `json:"profile,omitempty"`
}

type TodoReminder struct {
	BaseTime          string `json:"baseTime"`
	DueDateOffset     int    `json:"dueDateOffset,omitempty"`
	ReminderTimeStamp string `json:"reminderTimeStamp,omitempty"`
}

type TodoPatch struct {
	Title    *string
	DueAt    *string
	Priority *int
}

type CalendarEventCreateInput struct {
	Title            string
	Start            string
	End              string
	IsAllDay         bool
	Location         string
	Description      string
	AddOnlineMeeting *bool
}

type CalendarEventUpdateInput struct {
	Title       string
	Start       string
	End         string
	IsAllDay    *bool
	Location    string
	Description string
}

type CalendarEvent struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	Start            string `json:"start"`
	End              string `json:"end"`
	IsAllDay         bool   `json:"is_all_day,omitempty"`
	Location         string `json:"location,omitempty"`
	Description      string `json:"description,omitempty"`
	Status           string `json:"status,omitempty"`
	OnlineMeetingURL string `json:"online_meeting_url,omitempty"`
	Organizer        string `json:"organizer,omitempty"`
	AttendeeCount    int    `json:"attendee_count,omitempty"`
	Profile          string `json:"profile,omitempty"`
}

func (s *SelfInfo) ComparableUserID() string {
	if s == nil || strings.EqualFold(strings.TrimSpace(s.UserID), "PUBLIC-ACCOUNT") {
		return ""
	}
	return strings.TrimSpace(s.UserID)
}

func (s *SelfInfo) HasIdentity() bool {
	return s != nil && (strings.TrimSpace(s.OpenID) != "" || s.ComparableUserID() != "")
}
