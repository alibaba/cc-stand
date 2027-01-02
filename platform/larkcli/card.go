package larkcli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	p "github.com/alibaba/cc-stand/platform"
)

type block = p.CardBlock

func obj(v any) object { m, _ := v.(object); return m }
func arr(v any) []any  { a, _ := v.([]any); return a }
func str(v any) string { s, _ := v.(string); return s }

func safeLink(values ...any) string {
	for _, v := range values {
		for _, candidate := range []any{v, obj(v)["url"], obj(v)["pc_url"]} {
			s := strings.TrimSpace(str(candidate))
			if s == "" {
				continue
			}
			u, e := url.Parse(s)
			if e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil {
				return s
			}
		}
	}
	return ""
}

// Select a single translation before parsing, preserving structured headers,
// tables and actions. Empty translations must not hide another locale.
func pickLocale(v any) any {
	m := obj(v)
	if len(m) == 0 {
		return nil
	}
	var other []string
	for k := range m {
		if k != "" {
			other = append(other, k)
		}
	}
	sort.Strings(other)
	for _, k := range append([]string{"zh_cn", "zh_hk", "zh_tw", "en_us"}, other...) {
		switch x := m[k].(type) {
		case string:
			if strings.TrimSpace(x) != "" {
				return x
			}
		case object:
			if len(x) > 0 {
				return x
			}
		case []any:
			if len(x) > 0 {
				return x
			}
		}
	}
	return nil
}

// Unknown templates often put user-facing strings under arbitrary variable
// names. Walk those in deterministic order, excluding transport metadata.
func readable(v any, depth int, control bool) string {
	if depth > 32 {
		return ""
	}
	var parts []string
	add := func(x any) {
		if s := strings.TrimSpace(readable(x, depth+1, control)); s != "" {
			parts = append(parts, s)
		}
	}
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
			var inner any
			if json.Unmarshal([]byte(s), &inner) == nil {
				return readable(inner, depth+1, control)
			}
		}
		return s
	case float64, json.Number:
		return fmt.Sprint(x)
	case []any:
		for _, item := range x {
			add(item)
		}
	case object:
		// Options nested in a control can carry callback payloads even when
		// they have no tag of their own. Template variables remain readable.
		control = control || str(x["tag"]) != ""
		local := pickLocale(x["i18n"])
		var keys []string
		for k := range x {
			switch strings.ToLower(k) {
			case "value":
				if control {
					continue
				}
			case "text", "content":
				if local != nil {
					continue
				}
			case "tag", "type", "schema", "template", "template_id", "template_version_name", "color", "size", "width", "height", "style", "layout", "config", "id", "user_id", "open_id", "image_key", "img_key", "url", "pc_url", "default_url", "href", "multi_url", "behaviors", "action_id", "callback", "token", "secret", "access_token", "app_secret", "signature", "icon", "default_value":
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			switch k {
			case "i18n":
				add(local)
			case "i18n_header", "i18n_elements":
				add(pickLocale(x[k]))
			default:
				add(x[k])
			}
		}
	}
	return strings.Join(parts, " · ")
}

func label(v any) string { return readable(v, 0, false) }
func listBlocks(v any, depth int) []block {
	var out []block
	for _, item := range arr(v) {
		if b := parseBlock(item, depth+1); b.Kind != "" {
			out = append(out, b)
		}
	}
	return out
}
func parseBlock(v any, depth int) block {
	if depth > 32 {
		return block{}
	}
	if _, ok := v.([]any); ok {
		return block{Kind: "line", Children: listBlocks(v, depth)}
	}
	m := obj(v)
	tag := str(m["tag"])
	text := func() string {
		return firstNonEmpty(label(pickLocale(m["i18n"])), label(m["text"]), label(m["content"]), label(m["label"]))
	}
	children := func(k string) []block {
		if k == "elements" {
			return elementBlocks(m, depth)
		}
		return listBlocks(m[k], depth)
	}
	switch tag {
	case "hr":
		return block{Kind: "divider"}
	case "img", "image":
		return block{Kind: "image", Text: firstNonEmpty(label(m["alt"]), text(), "图片")}
	case "a", "button":
		link := safeLink(m["href"], m["url"], m["multi_url"])
		for _, behavior := range arr(m["behaviors"]) {
			if b := obj(behavior); str(b["type"]) == "open_url" && link == "" {
				link = safeLink(b["default_url"], b["pc_url"], b["url"])
			}
		}
		return block{Kind: tag, Text: firstNonEmpty(text(), link, "在飞书中查看"), URL: link}
	case "at", "person":
		return block{Kind: "person", Text: "@" + strings.TrimPrefix(firstNonEmpty(str(m["user_name"]), str(m["name"]), text(), str(m["user_id"]), str(m["id"]), "成员"), "@")}
	case "person_list":
		b := block{Kind: "line"}
		for _, person := range arr(m["persons"]) {
			x := obj(person)
			b.Children = append(b.Children, block{Kind: "person", Text: "@" + firstNonEmpty(str(x["name"]), str(x["user_name"]), str(x["id"]), str(person), "成员")})
		}
		if len(b.Children) > 0 {
			return b
		}
	case "emotion", "emoji":
		return block{Kind: "text", Text: firstNonEmpty(text(), str(m["emoji_type"]), str(m["type"]), "[表情]")}
	case "markdown", "lark_md", "plain_text", "text":
		kind := "text"
		if tag == "markdown" || tag == "lark_md" {
			kind = "markdown"
		}
		if s := firstNonEmpty(str(pickLocale(m["i18n"])), str(m["text"]), str(m["content"]), text()); s != "" {
			return block{Kind: kind, Text: s}
		}
	case "div", "column", "note", "action", "collapsible_panel", "column_set", "fields":
		b := block{Kind: tag}
		if tag == "collapsible_panel" {
			b.Text = firstNonEmpty(label(obj(m["header"])["title"]), label(m["title"]), "详情")
		}
		if m["text"] != nil {
			if child := parseBlock(m["text"], depth+1); child.Kind != "" {
				b.Children = append(b.Children, child)
			}
		}
		if tag == "column_set" {
			b.Children = children("columns")
		}
		if tag == "action" {
			b.Children = children("actions")
		}
		if fields := children("fields"); len(fields) > 0 {
			b.Children = append(b.Children, block{Kind: "fields", Children: fields})
		}
		b.Children = append(b.Children, children("elements")...)
		if m["extra"] != nil {
			if extra := parseBlock(m["extra"], depth+1); extra.Kind != "" {
				b.Children = append(b.Children, extra)
			}
		}
		if len(b.Children) > 0 {
			return b
		}
	case "table":
		b := block{Kind: "table"}
		var names []string
		for _, col := range arr(m["columns"]) {
			c := obj(col)
			name := firstNonEmpty(str(c["name"]), str(c["key"]), str(col))
			names = append(names, name)
			b.Columns = append(b.Columns, firstNonEmpty(label(c["display_name"]), label(c["title"]), name))
		}
		for _, row := range arr(m["rows"]) {
			var cells []string
			for i, name := range names {
				value := obj(row)[name]
				if values := arr(row); i < len(values) {
					value = values[i]
				}
				cells = append(cells, label(value))
			}
			b.Rows = append(b.Rows, cells)
		}
		if len(names) > 0 {
			return b
		}
	case "":
		if m["text"] != nil && (m["is_short"] != nil || len(m) == 1) {
			return parseBlock(m["text"], depth+1)
		}
	}
	if s := label(v); s != "" {
		return block{Kind: "text", Text: s}
	}
	return block{}
}

var markdownLink = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
var markup = regexp.MustCompile(`</?(?:font|text_tag|at|b|i|s|u|strong|br)(?:\s[^>]*)?/?>|\*\*|~~`)

func blockSummary(b block) string {
	var parts []string
	if b.Text != "" {
		text := b.Text
		if b.Kind == "markdown" {
			text = markup.ReplaceAllString(markdownLink.ReplaceAllString(text, "$1"), "")
		}
		if b.Kind == "image" {
			text = "[" + text + "]"
		}
		parts = append(parts, text)
	}
	if len(b.Columns) > 0 {
		parts = append(parts, strings.Join(b.Columns, " | "))
	}
	for _, r := range b.Rows {
		parts = append(parts, strings.Join(r, " | "))
	}
	for _, c := range b.Children {
		if s := blockSummary(c); s != "" {
			parts = append(parts, s)
		}
	}
	sep := "\n"
	if b.Kind == "line" {
		sep = " "
	}
	return strings.TrimSpace(strings.Join(parts, sep))
}

func elementBlocks(m object, depth int) []block {
	if blocks := listBlocks(pickLocale(m["i18n_elements"]), depth); len(blocks) > 0 {
		return blocks
	}
	return listBlocks(m["elements"], depth)
}

func parseCard(raw string) (*p.MessageCard, string) {
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		value = raw
	}
	m := obj(value)
	header := obj(m["header"])
	local := obj(pickLocale(m["i18n_header"]))
	c := &p.MessageCard{
		Title:    firstNonEmpty(label(local["title"]), label(header["title"]), label(m["title"])),
		Subtitle: firstNonEmpty(label(local["subtitle"]), label(header["subtitle"]), label(m["subtitle"])),
		Theme:    firstNonEmpty(str(local["template"]), str(header["template"])),
		Blocks:   []block{},
	}
	for _, node := range []object{m, obj(m["body"])} {
		c.Blocks = append(c.Blocks, elementBlocks(node, 0)...)
	}
	if len(c.Blocks) == 0 {
		rest := value
		if m != nil {
			delete(m, "title")
			delete(m, "subtitle")
			delete(m, "i18n_header")
			if header != nil {
				delete(header, "title")
				delete(header, "subtitle")
			}
		}
		if s := label(rest); s != "" {
			c.Blocks = append(c.Blocks, block{Kind: "text", Text: s})
		}
	}
	var lines []string
	for _, s := range []string{c.Title, c.Subtitle, blockSummary(block{Children: c.Blocks})} {
		if s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) == 0 {
		c.Title = "飞书卡片"
		lines = append(lines, c.Title)
	}
	return c, strings.Join(lines, "\n")
}
