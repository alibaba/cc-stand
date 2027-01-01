package slackcli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

// Slack labels, channel references and emoji are useful even on clients which
// only consume plain text. Keep user IDs for account-scoped mention resolution.
var emoji = map[string]string{
	"white_check_mark": "✅", "eyes": "👀", "rocket": "🚀", "thumbsup": "👍", "thumbsdown": "👎",
	"heart": "❤️", "warning": "⚠️", "fire": "🔥", "tada": "🎉", "100": "💯", "x": "❌", "pray": "🙏",
	"wave": "👋", "clap": "👏", "smile": "😄", "joy": "😂", "thinking_face": "🤔", "ok_hand": "👌",
	"heavy_check_mark": "✔️", "rotating_light": "🚨", "bug": "🐛", "sparkles": "✨", "raised_hands": "🙌",
	"heart_eyes": "😍", "muscle": "💪", "information_source": "ℹ️", "memo": "📝", "sunglasses": "😎",
}

func glyph(name string) string {
	switch name {
	case "+1":
		name = "thumbsup"
	case "-1":
		name = "thumbsdown"
	}
	return first(emoji[name], ":"+name+":")
}
func ReactionName(value string) string {
	switch value {
	case "赞":
		return "thumbsup"
	case "爱心":
		return "heart"
	case "暗中观察":
		return "eyes"
	}
	for name, g := range emoji {
		if value == g {
			return name
		}
	}
	if customEmoji.MatchString(value) {
		return strings.Trim(value, ":")
	}
	return ""
}

var (
	customEmoji = regexp.MustCompile(`^:[a-zA-Z0-9_+-]{1,80}:$`)
	markup      = regexp.MustCompile("```(?s:.*?)```|`[^`\n]*`|<[^<>\n]+>|:[a-zA-Z0-9_+-]{1,80}:")
	escapeText  = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	entities    = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
)

func safeLink(link string) string {
	u, e := url.Parse(link)
	if e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(link, " <>\\\r\n\t") {
		return link
	}
	return ""
}
func mrkdwn(text string, plain bool) string {
	result := formatMarkup(text, plain)
	// Only decode after the last protocol parser. In particular, escaped
	// user input must never become a Slack link or mention in the renderer.
	if plain {
		return entities.Replace(result)
	}
	return result
}
func formatMarkup(text string, labels bool) string {
	return markup.ReplaceAllStringFunc(text, func(token string) string {
		if token[0] == ':' {
			return glyph(token[1 : len(token)-1])
		}
		if token[0] != '<' {
			return token
		}
		ref, label, _ := strings.Cut(token[1:len(token)-1], "|")
		switch {
		case strings.HasPrefix(ref, "#"):
			return "#" + first(strings.TrimPrefix(label, "#"), ref[1:])
		case ref == "!here" || ref == "!channel" || ref == "!everyone":
			return "@" + ref[1:]
		case strings.HasPrefix(ref, "!subteam^"):
			return "@" + first(strings.TrimPrefix(label, "@"), strings.TrimPrefix(ref, "!subteam^"))
		case strings.HasPrefix(ref, "!date^"):
			return first(label, "[date]")
		case safeLink(ref) != "" || strings.HasPrefix(ref, "mailto:"):
			if labels {
				return first(label, strings.TrimPrefix(ref, "mailto:"))
			}
			return token
		case strings.Contains(ref, ":"):
			return first(label, "[link]")
		}
		return token
	})
}

func str(o object, key string) string { v, _ := o[key].(string); return v }
func obj(o object, key string) object { v, _ := o[key].(object); return v }
func children(o object, key string) []object {
	list, _ := o[key].([]any)
	var out []object
	for _, item := range list {
		if v, ok := item.(object); ok {
			out = append(out, v)
		}
	}
	return out
}
func textOf(o object) string {
	if str(o, "type") == "plain_text" {
		return mrkdwn(str(o, "text"), true)
	}
	return mrkdwn(str(o, "text"), false)
}

type block = p.CardBlock

func textBlock(o object) block {
	kind := "slack"
	if str(o, "type") == "plain_text" {
		kind = "text"
	}
	return block{Kind: kind, Text: textOf(o)}
}
func element(o object) block {
	switch str(o, "type") {
	case "button":
		return block{Kind: "button", Text: first(textOf(obj(o, "text")), "Open"), URL: safeLink(str(o, "url"))}
	case "image":
		return block{Kind: "image", Text: first(mrkdwn(str(o, "alt_text"), true), textOf(obj(o, "title")), "Image"), URL: safeLink(str(o, "image_url"))}
	case "plain_text", "mrkdwn":
		return textBlock(o)
	default:
		return block{Kind: "note", Text: first(textOf(obj(o, "placeholder")), "Open in Slack")}
	}
}

func inline(o object, channels map[string]string) string {
	text := escapeText.Replace(str(o, "text"))
	switch str(o, "type") {
	case "emoji":
		return escapeText.Replace(glyph(str(o, "name")))
	case "user":
		if id := str(o, "user_id"); userRef.MatchString(id) {
			return "<@" + id + ">"
		}
		return text
	case "channel":
		id := str(o, "channel_id")
		return "#" + first(channels[id], escapeText.Replace(id))
	case "broadcast":
		return "@" + escapeText.Replace(str(o, "range"))
	case "usergroup":
		return "@" + escapeText.Replace(str(o, "usergroup_id"))
	case "link":
		link := str(o, "url")
		if strings.ContainsAny(link, "<>|") || safeLink(link) == "" && !strings.HasPrefix(link, "mailto:") {
			return text
		}
		link = escapeText.Replace(link)
		if text == "" {
			return "<" + link + ">"
		}
		return "<" + link + "|" + text + ">"
	case "date":
		return escapeText.Replace(str(o, "fallback"))
	}
	style := obj(o, "style")
	for _, item := range []struct{ k, mark string }{{"code", "`"}, {"bold", "*"}, {"italic", "_"}, {"strike", "~"}} {
		if style[item.k] == true {
			text = item.mark + text + item.mark
		}
	}
	return text
}
func rich(o object, depth int, channels map[string]string) block {
	if depth > 8 {
		return block{}
	}
	parts := children(o, "elements")
	kind := "slack"
	switch str(o, "type") {
	case "rich_text_list":
		list := block{Kind: "ul"}
		if str(o, "style") == "ordered" {
			list.Kind = "ol"
		}
		for _, part := range parts {
			if b := rich(part, depth+1, channels); b.Kind != "" {
				list.Children = append(list.Children, b)
			}
		}
		return list
	case "rich_text_quote":
		kind = "quote"
	case "rich_text_preformatted":
		kind = "pre"
	}
	var b strings.Builder
	for _, part := range parts {
		b.WriteString(inline(part, channels))
	}
	text := b.String()
	if kind == "pre" {
		text = entities.Replace(text)
	} else {
		text = mrkdwn(text, false)
	}
	return block{Kind: kind, Text: text}
}

func kit(items []object, channels map[string]string) []block {
	var out []block
	for _, o := range items {
		text := obj(o, "text")
		switch str(o, "type") {
		case "header":
			out = append(out, block{Kind: "heading", Text: textOf(text)})
		case "section":
			if text != nil {
				out = append(out, textBlock(text))
			}
			fields := block{Kind: "fields"}
			for _, f := range children(o, "fields") {
				fields.Children = append(fields.Children, textBlock(f))
			}
			if len(fields.Children) > 0 {
				out = append(out, fields)
			}
			if acc := obj(o, "accessory"); acc != nil {
				out = append(out, element(acc))
			}
		case "rich_text":
			for _, part := range children(o, "elements") {
				out = append(out, rich(part, 0, channels))
			}
		case "context", "actions":
			b := block{Kind: "note"}
			if o["type"] == "actions" {
				b.Kind = "action"
			}
			for _, part := range children(o, "elements") {
				b.Children = append(b.Children, element(part))
			}
			out = append(out, b)
		case "divider":
			out = append(out, block{Kind: "divider"})
		case "image":
			out = append(out, element(o))
		case "markdown":
			out = append(out, textBlock(o))
		}
	}
	return out
}

func theme(color string) string {
	switch strings.ToLower(strings.TrimPrefix(color, "#")) {
	case "good", "2eb886", "36a64f", "2ea44f", "00ff00", "28a745":
		return "green"
	case "warning", "ffcc00", "ffae42", "daa038", "ffa500":
		return "orange"
	case "danger", "ff0000", "e01e5a", "d00000", "dc3545", "cc0000":
		return "red"
	default:
		return "blue"
	}
}
func legacy(o object, channels map[string]string) block {
	b := block{Kind: "attachment", Theme: theme(str(o, "color"))}
	add := func(kind, text string) {
		if text != "" {
			b.Children = append(b.Children, block{Kind: kind, Text: mrkdwn(text, kind == "note")})
		}
	}
	add("slack", str(o, "pretext"))
	add("note", str(o, "author_name"))
	if title := str(o, "title"); title != "" {
		b.Children = append(b.Children, block{Kind: "a", Text: mrkdwn(title, true), URL: safeLink(str(o, "title_link"))})
	}
	add("slack", str(o, "text"))
	fields := block{Kind: "fields"}
	for _, f := range children(o, "fields") {
		kind := "wide"
		if f["short"] == true {
			kind = "field"
		}
		fields.Children = append(fields.Children, block{Kind: kind, Text: mrkdwn(str(f, "title"), true), Children: []block{{Kind: "slack", Text: mrkdwn(str(f, "value"), false)}}})
	}
	if len(fields.Children) > 0 {
		b.Children = append(b.Children, fields)
	}
	b.Children = append(b.Children, kit(children(o, "blocks"), channels)...)
	if link := safeLink(str(o, "image_url")); link != "" {
		b.Children = append(b.Children, block{Kind: "image", Text: "Image", URL: link})
	}
	if len(b.Children) == 0 {
		add("slack", str(o, "fallback"))
	}
	footer := str(o, "footer")
	if ts, e := strconv.ParseFloat(fmt.Sprint(o["ts"]), 64); e == nil && ts > 0 {
		if footer != "" {
			footer += " · "
		}
		footer += time.Unix(int64(ts), 0).UTC().Format("2006-01-02 15:04 UTC")
	}
	add("note", footer)
	return b
}

func summarize(bs []block) string {
	var lines []string
	for _, b := range bs {
		text := b.Text
		if b.Kind == "slack" || b.Kind == "quote" {
			// Previews resolve handles later. Preserve literal angle brackets
			// as entities until then, including in rich_text text nodes.
			text = strings.TrimSpace(formatMarkup(text, true))
		}
		if b.Kind == "field" || b.Kind == "wide" {
			text = strings.TrimSpace(text + " " + summarize(b.Children))
		} else if nested := summarize(b.Children); nested != "" {
			if text != "" {
				text += "\n"
			}
			text += nested
		}
		if text != "" {
			lines = append(lines, text)
		}
	}
	return strings.Join(lines, "\n")
}
func (m message) content() (string, *p.MessageCard) {
	if systemEvent(m.Subtype) {
		if m.Subtype == "huddle_thread" {
			return "A huddle started", nil
		}
		summary := strings.Join(strings.Fields(mrkdwn(m.Text, true)), " ")
		return first(summary, strings.ReplaceAll(m.Subtype, "_", " ")), nil
	}
	top := mrkdwn(m.Text, false)
	channels := map[string]string{}
	for _, tok := range markup.FindAllString(m.Text, -1) {
		if strings.HasPrefix(tok, "<#") {
			id, name, _ := strings.Cut(tok[2:len(tok)-1], "|")
			channels[id] = strings.TrimPrefix(name, "#")
		}
	}
	blocks := kit(m.Blocks, channels)
	// Slack also supplies a single rich_text_section on ordinary human messages.
	if len(m.Attachments) == 0 {
		if len(blocks) == 0 {
			return top, nil
		}
		if len(blocks) == 1 && blocks[0].Kind == "slack" && len(m.Blocks) == 1 && m.Blocks[0]["type"] == "rich_text" && top != "" && mrkdwn(top, true) == mrkdwn(blocks[0].Text, true) {
			return blocks[0].Text, nil
		}
	}
	card := &p.MessageCard{Blocks: blocks, Theme: "blue"}
	if len(blocks) > 0 && blocks[0].Kind == "heading" {
		card.Title = blocks[0].Text
		card.Blocks = blocks[1:]
	}
	for i, o := range m.Attachments {
		b := legacy(o, channels)
		if i == 0 {
			card.Theme = b.Theme
		}
		if len(b.Children) > 0 {
			card.Blocks = append(card.Blocks, b)
		}
	}
	summary := strings.TrimSpace(card.Title + "\n" + summarize(card.Blocks))
	if summary == "" {
		return top, nil
	}
	fallback := strings.TrimSpace(formatMarkup(m.Text, true))
	normalize := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(entities.Replace(s)), " ")) }
	label := normalize(fallback)
	payload := (strings.HasPrefix(fallback, "{") || strings.HasPrefix(fallback, "[")) && json.Valid([]byte(fallback))
	if label != "" && label != "attachment" && !payload && !strings.Contains(normalize(summary), label) {
		card.Blocks = append([]block{{Kind: "slack", Text: top}}, card.Blocks...)
		summary = fallback + "\n" + summary
	}
	return summary, card
}
