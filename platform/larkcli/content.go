// Adapted from cc-stand platform/larkcli (Apache-2.0).
package larkcli

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	p "github.com/alibaba/cc-stand/platform"
)

// feishuMessage mirrors history and the CLI thread shortcut.
type feishuMessage struct {
	MessageID  string `json:"message_id"`
	RootID     string `json:"root_id"`
	ParentID   string `json:"parent_id"`
	ThreadID   string `json:"thread_id"`
	MsgType    string `json:"msg_type"`
	CreateTime string `json:"create_time"`
	ChatID     string `json:"chat_id"`
	Body       struct {
		Content string `json:"content"`
	} `json:"body"`
	MessageType string          `json:"message_type"`
	Sender      feishuSender    `json:"sender"`
	Mentions    []feishuMention `json:"mentions"`
	Deleted     bool            `json:"deleted"`
	Updated     bool            `json:"updated"`
	UpdateTime  string          `json:"update_time"`
	ReplyTo     string          `json:"reply_to"`
	ReplyCount  int             `json:"reply_count"`
	Content     string          `json:"content"`
}

// History encodes content as a JSON string. Some shortcut versions
// return the corresponding object directly.
func (m *feishuMessage) UnmarshalJSON(data []byte) error {
	*m = feishuMessage{}
	type message feishuMessage
	var raw struct {
		*message
		Content json.RawMessage `json:"content"`
		Body    struct {
			Content json.RawMessage `json:"content"`
		} `json:"body"`
	}
	raw.message = (*message)(m)
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	decode := func(b json.RawMessage) string {
		var s string
		if json.Unmarshal(b, &s) == nil {
			return s
		}
		return string(b)
	}
	m.Content = decode(raw.Content)
	m.Body.Content = decode(raw.Body.Content)
	return nil
}

type feishuSender struct {
	ID         string `json:"id"`
	IDType     string `json:"id_type"`
	SenderType string `json:"sender_type"`
	TenantKey  string `json:"tenant_key"`
	// Some shortcut responses carry a display name. Raw history generally does not.
	Name       string `json:"name"`
	SenderName string `json:"sender_name"`
	Avatar     string `json:"avatar_url"`
	Photo      string `json:"avatar"`
	Type       string `json:"type"`
}

type feishuMention struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	ID   struct {
		OpenID  string `json:"open_id"`
		UserID  string `json:"user_id"`
		UnionID string `json:"union_id"`
	} `json:"id"`
}

func (m *feishuMention) UnmarshalJSON(data []byte) error {
	type mentionAlias feishuMention
	var raw struct {
		Key  string          `json:"key"`
		Name string          `json:"name"`
		ID   json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.Key = raw.Key
	m.Name = raw.Name
	var id string
	if json.Unmarshal(raw.ID, &id) == nil {
		m.ID.OpenID = id
		return nil
	}
	var full mentionAlias
	if err := json.Unmarshal(data, &full); err != nil {
		return err
	}
	*m = feishuMention(full)
	return nil
}

// renderContent flattens the Feishu msg_type-specific body into the plain text
// the proxy prompt consumes, and surfaces non-text parts as attachments.
func (a *Adapter) renderContent(item feishuMessage) (string, []p.Attachment, *p.MessageCard) {
	if item.Deleted {
		return "[这条消息已撤回]", nil, nil
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(firstNonEmpty(item.Body.Content, item.Content)), &body)
	switch item.MsgType {
	case "text":
		text, _ := body["text"].(string)
		return normalizeMentions(text), nil, nil
	case "post":
		plain, files, _ := flattenPost(body)
		if body == nil {
			returnText, parsed := parsePostTokens(firstNonEmpty(item.Body.Content, item.Content))
			return normalizeMentions(returnText), parsed, nil
		}
		var unique []p.Attachment
		for _, f := range files {
			if f.Kind == "media" {
				f.Kind = "video"
			}
			unique = addMedia(unique, f)
		}
		for _, f := range postMedia(body) {
			unique = addMedia(unique, f)
		}
		return normalizeMentions(plain), unique, nil
	case "image":
		return "[图片]", imageFiles(body), nil
	case "file":
		key, _ := body["file_key"].(string)
		name, _ := body["file_name"].(string)
		return "[文件] " + name, []p.Attachment{{Kind: "file", Type: "file", ResourceID: key, FileName: name}}, nil
	case "audio":
		key, _ := body["file_key"].(string)
		return "[语音]", []p.Attachment{{Kind: "audio", Type: "audio", ResourceID: key, DurationMS: number(body["duration"]), Transcript: p.VoiceText(body)}}, nil
	case "media", "video":
		key, _ := body["file_key"].(string)
		name, _ := body["file_name"].(string)
		cover, _ := body["image_key"].(string)
		return "[视频]", []p.Attachment{{Kind: "video", Type: "media", ResourceID: key, FileName: name, PosterID: cover, DurationMS: number(body["duration"])}}, nil
	case "sticker":
		return "[表情]", nil, nil
	case "interactive":
		card, text := parseCard(firstNonEmpty(item.Body.Content, item.Content))
		return text, nil, card
	case "share_chat":
		return "[群名片]", nil, nil
	case "share_user":
		return "[个人名片]", nil, nil
	case "merge_forward":
		return "[合并转发]", nil, nil
	case "system":
		if text, _ := body["text"].(string); strings.TrimSpace(text) != "" {
			return normalizeMentions(text), nil, nil
		}
		return renderSystemTemplate(body), nil, nil
	}
	if item.MsgType == "" {
		return "", nil, nil
	}
	return "[" + item.MsgType + "]", nil, nil
}

var systemPlaceholder = regexp.MustCompile(`\{[a-z_]+\}`)

// renderSystemTemplate turns the {placeholder} system-message template into
// plain text, e.g. "{to_chatters} joined {group_name}." -> "胥子睿 joined 零界演化.".
func renderSystemTemplate(body map[string]any) string {
	template, _ := body["template"].(string)
	if strings.TrimSpace(template) == "" {
		return "[系统消息]"
	}
	out := template
	for key, value := range body {
		if key == "template" {
			continue
		}
		text := ""
		switch typed := value.(type) {
		case string:
			text = typed
		case []any:
			parts := make([]string, 0, len(typed))
			for _, item := range typed {
				if str, ok := item.(string); ok && strings.TrimSpace(str) != "" {
					parts = append(parts, str)
				}
			}
			text = strings.Join(parts, "、")
		}
		if text != "" {
			out = strings.ReplaceAll(out, "{"+key+"}", text)
		}
	}
	// The API omits some template values (e.g. group_name); drop the leftovers
	// rather than surface "{group_name}" to the model.
	out = systemPlaceholder.ReplaceAllString(out, "")
	out = strings.Join(strings.Fields(out), " ")
	return "[系统消息] " + out
}

func imageFiles(node object) []p.Attachment {
	key, _ := node["image_key"].(string)
	if strings.TrimSpace(key) == "" {
		return nil
	}
	return []p.Attachment{{Kind: "image", Type: "image", ResourceID: key}}
}

func mediaFiles(node object) []p.Attachment {
	// A video cover is not a separate inline image.
	if key, _ := node["file_key"].(string); strings.TrimSpace(key) != "" {
		return []p.Attachment{{Kind: "media", Type: "media", ResourceID: key}}
	}
	return nil
}

func postRows(body object) []any {
	rows, _ := body["content"].([]any)
	if len(rows) == 0 {
		rows, _ = body["content_v2"].([]any)
	}
	return rows
}

func hasPost(body object) bool {
	title, _ := body["title"].(string)
	return len(postRows(body)) > 0 || strings.TrimSpace(title) != ""
}

// Localized variants describe the same post. Render one complete version,
// preferring the Chinese copy, without duplicating translated images.
func postBody(body object) object {
	if post, ok := body["post"].(object); ok {
		body = post
	}
	if hasPost(body) {
		return body
	}
	locales := []string{"zh_cn", "en_us"}
	for key := range body {
		if key != "zh_cn" && key != "en_us" {
			locales = append(locales, key)
		}
	}
	sort.Strings(locales[2:])
	for _, key := range locales {
		localized, _ := body[key].(object)
		if hasPost(localized) {
			return localized
		}
	}
	return body
}

// The last result is false if the response is incomplete. A literal
// "[图片]" in a text segment is not evidence of a missing image key.
func flattenPost(body object) (string, []p.Attachment, bool) {
	body = postBody(body)
	var files []p.Attachment
	var b strings.Builder
	if title, _ := body["title"].(string); strings.TrimSpace(title) != "" {
		b.WriteString(title)
		b.WriteString("\n")
	}
	complete := hasPost(body)
	for _, rowAny := range postRows(body) {
		row, _ := rowAny.([]any)
		var line strings.Builder
		for _, segAny := range row {
			seg, _ := segAny.(map[string]any)
			if seg == nil {
				continue
			}
			switch seg["tag"] {
			case "text", "md", "code_block":
				s, _ := seg["text"].(string)
				line.WriteString(s)
			case "a":
				s, _ := seg["text"].(string)
				href, _ := seg["href"].(string)
				line.WriteString(s)
				if href != "" {
					line.WriteString("(")
					line.WriteString(href)
					line.WriteString(")")
				}
			case "at":
				name, _ := seg["user_name"].(string)
				if name == "" {
					name, _ = seg["user_id"].(string)
				}
				if !strings.HasPrefix(name, "@") {
					line.WriteString("@")
				}
				line.WriteString(name)
			case "img", "image":
				images := imageFiles(seg)
				complete = complete && len(images) > 0
				files = append(files, images...)
				// Isolate generated markers so prose containing literal markers stays intact.
				if line.Len() > 0 && !strings.HasSuffix(line.String(), "\n") {
					line.WriteByte('\n')
				}
				line.WriteString("[图片]\n")
			case "media":
				files = append(files, mediaFiles(seg)...)
				line.WriteString("[视频]")
			case "sticker":
				line.WriteString("[表情]")
			}
		}
		if line.Len() > 0 {
			b.WriteString(line.String())
			if !strings.HasSuffix(line.String(), "\n") {
				b.WriteByte('\n')
			}
		}
	}
	return strings.TrimRight(b.String(), "\n"), files, complete
}

var xmlMention = regexp.MustCompile(`<at\s+[^>]*?\buser_id=["'](ou_[a-zA-Z0-9_-]+)["'][^>]*>([^<]*)</at>`)

// Keep remote handles intact through the policy and rendering paths.
func normalizeMentions(text string) string {
	if !strings.Contains(text, "<at ") {
		return text
	}
	text = xmlMention.ReplaceAllString(text, "<@$1>")
	var b strings.Builder
	rest := text
	for {
		idx := strings.Index(rest, "<at ")
		if idx < 0 {
			b.WriteString(rest)
			return b.String()
		}
		b.WriteString(rest[:idx])
		end := strings.Index(rest[idx:], "</at>")
		close := strings.Index(rest[idx:], ">")
		if end < 0 || close < 0 || close > end {
			b.WriteString(rest[idx:])
			return b.String()
		}
		name := strings.TrimSpace(rest[idx+close+1 : idx+end])
		if name != "" {
			b.WriteString("@")
			b.WriteString(name)
		}
		rest = rest[idx+end+len("</at>"):]
	}
}
