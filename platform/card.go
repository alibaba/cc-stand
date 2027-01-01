package platform

import "regexp"

var recordPath = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,3}$`)

func ValidRecordPath(path string) bool { return len(path) <= 15 && recordPath.MatchString(path) }

// MessageCard contains display data only. Callback payloads and action IDs
// from third-party apps must never be executable client instructions.
type MessageCard struct {
	// Thumbnails are message-scoped resources, separate from attachments.
	Kind     string         `json:"kind,omitempty"`
	Resource string         `json:"resource,omitempty"`
	Record   *MessageRecord `json:"record,omitempty"`
	Title    string         `json:"title,omitempty"`
	Subtitle string         `json:"subtitle,omitempty"`
	Theme    string         `json:"theme,omitempty"`
	Blocks   []CardBlock    `json:"blocks"`
}

type CardBlock struct {
	Theme    string      `json:"theme,omitempty"`
	Kind     string      `json:"kind"`
	Text     string      `json:"text,omitempty"`
	URL      string      `json:"url,omitempty"`
	Children []CardBlock `json:"children,omitempty"`
	Columns  []string    `json:"columns,omitempty"`
	Rows     [][]string  `json:"rows,omitempty"`
}

type MessageRecord struct {
	Version   int                 `json:"version"`
	Title     string              `json:"title,omitempty"`
	Truncated bool                `json:"truncated,omitempty"`
	Items     []MessageRecordItem `json:"items"`
}
type MessageRecordItem struct {
	Path     string              `json:"path"`
	Datatype int                 `json:"datatype"`
	Sender   string              `json:"sender"`
	TimeText string              `json:"timeText"`
	Text     string              `json:"text,omitempty"`
	Title    string              `json:"title,omitempty"`
	URL      string              `json:"url,omitempty"`
	Media    *RecordMedia        `json:"media,omitempty"`
	Children []MessageRecordItem `json:"children,omitempty"`
}
type RecordMedia struct {
	Video       *VideoInfo `json:"video,omitempty"`
	Kind        string     `json:"kind"`
	HasThumb    bool       `json:"hasThumb"`
	HasOriginal bool       `json:"hasOriginal"`
	Size        int64      `json:"size,omitempty"`
	DurationSec int        `json:"durationSec,omitempty"`
	Name        string     `json:"name,omitempty"`
	Mime        string     `json:"mime,omitempty"`
}
