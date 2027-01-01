package pluginrpc

// Metadata is a closed projection. Raw responses and local paths have no wire representation.
type Metadata struct {
	Avatar        string        `json:"avatar,omitempty"`
	Alias         string        `json:"alias,omitempty"`
	Timezone      string        `json:"timezone,omitempty"`
	Bot           bool          `json:"bot,omitempty"`
	Inactive      bool          `json:"inactive,omitempty"`
	External      bool          `json:"external,omitempty"`
	Buffered      bool          `json:"buffered,omitempty"`
	HasRemark     *bool         `json:"has_remark,omitempty"`
	ActiveRank    int64         `json:"active_rank,omitempty"`
	Official      bool          `json:"official,omitempty"`
	RosterChanged bool          `json:"roster_changed,omitempty"`
	UnreadMedia   string        `json:"unread_media,omitempty"`
	SourceName    string        `json:"source_name,omitempty"`
	Decrypted     bool          `json:"decrypted,omitempty"`
	CryptoLayer   string        `json:"crypto_layer,omitempty"`
	MessageType   string        `json:"message_type,omitempty"`
	Operations    []string      `json:"operations,omitempty"`
	Failed        []string      `json:"failed,omitempty"`
	MailID        string        `json:"mail_id,omitempty"`
	Inbox         bool          `json:"inbox,omitempty"`
	ToMe          bool          `json:"to_me,omitempty"`
	Bulk          bool          `json:"bulk,omitempty"`
	Mail          *MailEnvelope `json:"mail,omitempty"`
}

type MailAddress struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
}

type MailEnvelope struct {
	Subject    string        `json:"subject"`
	From       MailAddress   `json:"from"`
	To         []MailAddress `json:"to,omitempty"`
	CC         []MailAddress `json:"cc,omitempty"`
	ReplyTo    []MailAddress `json:"reply_to,omitempty"`
	Quoted     string        `json:"quoted,omitempty"`
	Bulk       bool          `json:"bulk,omitempty"`
	Unverified bool          `json:"unverified,omitempty"`
	Truncated  bool          `json:"truncated,omitempty"`
}

type Explanation struct {
	ID     string     `json:"id"`
	Text   string     `json:"text"`
	Detail string     `json:"detail,omitempty"`
	Args   []Argument `json:"args,omitempty"`
}

type Argument struct {
	Name   string `json:"name"`
	Value  string `json:"value,omitempty"`
	Number *int64 `json:"number,omitempty"`
}

type VideoInfo struct {
	Duration    int    `json:"duration,omitempty"`
	Poster      bool   `json:"poster,omitempty"`
	Playable    bool   `json:"playable,omitempty"`
	Finder      bool   `json:"finder,omitempty"`
	Nickname    string `json:"nickname,omitempty"`
	Description string `json:"description,omitempty"`
}

type MessageRecord struct {
	Version   int          `json:"version"`
	Title     string       `json:"title,omitempty"`
	Truncated bool         `json:"truncated,omitempty"`
	Items     []RecordItem `json:"items,omitempty"`
}

type RecordItem struct {
	Path     string       `json:"path"`
	Datatype int          `json:"datatype"`
	Sender   string       `json:"sender"`
	TimeText string       `json:"time_text"`
	Text     string       `json:"text,omitempty"`
	Title    string       `json:"title,omitempty"`
	URL      string       `json:"url,omitempty"`
	Media    *RecordMedia `json:"media,omitempty"`
	Children []RecordItem `json:"children,omitempty"`
}

type RecordMedia struct {
	Video       *VideoInfo `json:"video,omitempty"`
	Kind        string     `json:"kind"`
	HasThumb    bool       `json:"has_thumb,omitempty"`
	HasOriginal bool       `json:"has_original,omitempty"`
	Size        int64      `json:"size,omitempty"`
	DurationSec int        `json:"duration_sec,omitempty"`
	Name        string     `json:"name,omitempty"`
	Mime        string     `json:"mime,omitempty"`
}
