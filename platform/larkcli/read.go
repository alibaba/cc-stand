package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

func (a *Adapter) SearchPeople(ctx context.Context, q string, n int) ([]p.Contact, error) {
	profiles, e := a.ActiveProfileSelectors(ctx)
	if e != nil {
		return nil, e
	}
	if n <= 0 || n > 30 {
		n = 30
	}
	args := []string{"contact", "+search-user", "--as", "user", "--page-size", strconv.Itoa(n)}
	if q != "" {
		args = append(args, "--query", q)
	} else {
		args = append(args, "--has-chatted")
	}
	var result struct {
		Users []struct {
			Name, Nickname string
			ID             string `json:"open_id"`
		}
	}
	if e = a.call(ctx, profiles[0], "", &result, args...); e != nil {
		return nil, e
	}
	var contacts []p.Contact
	for _, u := range result.Users {
		contacts = append(contacts, p.Contact{Name: u.Name, Nick: u.Nickname, UserID: u.ID, Profile: profiles[0]})
	}
	return contacts, nil
}

func timestamp(s string) int64 {
	if n, e := strconv.ParseInt(s, 10, 64); e == nil {
		return n
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, e := time.ParseInLocation(layout, s, time.Local); e == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

func (a *Adapter) convert(x feishuMessage, s p.Source, self, root string) p.Message {
	x.MsgType = firstNonEmpty(x.MsgType, x.MessageType)
	x.Sender.SenderType = firstNonEmpty(x.Sender.SenderType, x.Sender.Type)
	text, files, card := a.renderContent(x)
	if x.Content != "" && x.MsgType != "sticker" && !x.Deleted && card == nil && !structuredMedia(x) {
		text = normalizeMentions(x.Content)
		if x.MsgType == "post" {
			var media []p.Attachment
			if text, media = parsePostTokens(text); len(files) == 0 {
				files = media
			}
		}
		if label, media, ok := parseMediaTag(x.Content); ok {
			text = label
			if len(files) == 0 || files[0].ResourceID == "" {
				files = media
			}
		}
	}
	m := p.Message{Card: card, Avatar: firstNonEmpty(x.Sender.Avatar, x.Sender.Photo), Platform: "lark", Profile: s.Profile, ID: x.MessageID, OpenMessageID: x.MessageID, ConversationID: s.ConversationID, Sender: firstNonEmpty(x.Sender.Name, x.Sender.SenderName, x.Sender.ID), MentionNames: map[string]string{}, Attachments: files, CreateTime: x.CreateTime, CreateTimeUnixMilli: timestamp(x.CreateTime), ThreadID: x.ThreadID}
	m.Deleted = x.Deleted
	if x.Updated {
		m.EditedAt = max(timestamp(x.UpdateTime), m.CreateTimeUnixMilli)
	}
	switch {
	case x.Deleted || x.MsgType == "system" || x.Sender.SenderType == "system":
		m.System = true
	case (x.Sender.SenderType == "" || x.Sender.SenderType == "user") && (x.Sender.IDType == "" || x.Sender.IDType == "open_id") && openID.MatchString(x.Sender.ID):
		m.SenderOpenID = x.Sender.ID
		m.IsSelf = self == x.Sender.ID
	case x.Sender.SenderType == "app" || x.Sender.SenderType == "bot" || x.Sender.IDType == "app_id" || card != nil:
		m.IsBot = true
		m.SenderUserID = "app:" + firstNonEmpty(x.Sender.ID, "unknown")
		m.Sender = firstNonEmpty(x.Sender.Name, x.Sender.SenderName)
	default:
		m.System = true
	}
	for _, match := range xmlMention.FindAllStringSubmatch(x.Content+" "+x.Body.Content, -1) {
		m.MentionNames[match[1]] = match[2]
	}
	m.ThreadRootID = firstNonEmpty(root, x.RootID)

	for _, at := range x.Mentions {
		id := at.ID.OpenID
		if at.Name != "" && openID.MatchString(id) {
			m.MentionNames[id] = at.Name
		}
		if id != "" && id == self {
			m.MentionsMe = true
		}
		if at.Key != "" && id != "" {
			text = strings.ReplaceAll(text, at.Key, "<@"+id+">")
		}
	}
	m.Content = text
	if self != "" && strings.Contains(text, "<@"+self+">") {
		m.MentionsMe = true
	}
	if parent := firstNonEmpty(x.ParentID, x.ReplyTo, x.RootID, root); parent != "" && parent != x.MessageID {
		m.QuotedMessage = &p.QuotedMessage{ID: parent}
	}
	return m
}

// nameSender adds a group member's name and picture. members is loaded once.
func (a *Adapter) nameSender(ctx context.Context, s p.Source, self string, members **memberCache, m *p.Message) {
	needsName := m.SenderOpenID != "" && (m.Sender == m.SenderOpenID || m.Avatar == "") || m.IsBot && m.Sender == ""
	if s.Type == "user" || !needsName {
		return
	}
	if *members == nil {
		cache := a.memberNames(ctx, s, self)
		*members = &cache
	}
	m.Avatar = firstNonEmpty(m.Avatar, (*members).avatars[m.SenderOpenID])
	if m.Sender == "" || m.Sender == m.SenderOpenID {
		m.Sender = firstNonEmpty((*members).names[firstNonEmpty(m.SenderOpenID, m.SenderUserID)], m.Sender)
	}
}

type messagePage struct {
	pagination
	Items    []feishuMessage
	Messages []feishuMessage
	Thread   string `json:"thread_id"`
}

func isMediaMessage(x feishuMessage) bool {
	switch firstNonEmpty(x.MsgType, x.MessageType) {
	case "post", "image", "media", "audio":
		return true
	}
	return false
}

func structuredMedia(x feishuMessage) bool {
	if !isMediaMessage(x) {
		return false
	}
	body := strings.TrimSpace(firstNonEmpty(x.Body.Content, x.Content))
	return strings.HasPrefix(body, "{") && json.Valid([]byte(body))
}

// Raw message bodies carry resource keys and paragraph structure. Shortcut
// markdown is display text, never a trusted source of download identifiers.
func (a *Adapter) rawMessages(ctx context.Context, s p.Source, ids []string) (map[string]feishuMessage, error) {
	if s.Profile == "" || !strings.HasPrefix(s.ConversationID, "oc_") {
		return nil, cli.Reject()
	}
	result := make(map[string]feishuMessage, len(ids))
	for len(ids) > 0 {
		// Shortcut hydration can also reach mget during a manual history read.
		if a.HistoryLimited() {
			return nil, errors.New("history rate limited")
		}
		n := min(len(ids), 20)
		batch := ids[:n]
		ids = ids[n:]
		requested := make(map[string]bool, n)
		for _, id := range batch {
			if !strings.HasPrefix(id, "om_") {
				return nil, cli.Reject()
			}
			requested[id] = true
		}
		var page messagePage
		if err := a.call(ctx, s.Profile, "", &page, "api", "GET", "/open-apis/im/v1/messages/mget", "--as", "user", "--params", cli.JSON(object{"message_ids": batch})); err != nil {
			return nil, err
		}
		for _, x := range page.Items {
			if !requested[x.MessageID] || x.ChatID != s.ConversationID {
				return nil, cli.Unknown()
			}
			result[x.MessageID] = x
		}
	}
	return result, nil
}

// ReadMedia distinguishes confirmed non-image or deleted messages (nil files) from
// missing or malformed records, which must remain eligible for retry.
func (a *Adapter) ReadMedia(ctx context.Context, s p.Source, ids []string) (map[string][]p.Attachment, error) {
	raw, err := a.rawMessages(ctx, s, ids)
	if err != nil {
		return nil, err
	}
	out := map[string][]p.Attachment{}
	for id, x := range raw {
		if x.Deleted {
			out[id] = nil
			continue
		}
		var body object
		if json.Unmarshal([]byte(firstNonEmpty(x.Body.Content, x.Content)), &body) != nil || body == nil {
			continue
		}
		switch kind := firstNonEmpty(x.MsgType, x.MessageType); kind {
		case "text":
			if _, ok := body["text"].(string); ok {
				out[id] = nil
			}
		case "post":
			if _, files, complete := flattenPost(body); complete {
				out[id] = files
			}
		case "image":
			if files := imageFiles(body); len(files) > 0 {
				out[id] = files
			}
		case "media":
			if files := mediaFiles(body); len(files) > 0 {
				out[id] = files
			}
		default:
			if kind != "" {
				out[id] = nil
			}
		}
	}
	return out, nil
}

func (a *Adapter) hydrateShortcut(ctx context.Context, s p.Source, items []feishuMessage) error {
	var ids []string
	for _, x := range items {
		if !x.Deleted && isMediaMessage(x) && !structuredMedia(x) {
			ids = append(ids, x.MessageID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	raw, err := a.rawMessages(ctx, s, ids)
	if err != nil {
		return err
	}
	for i, x := range items {
		if detail, ok := raw[x.MessageID]; ok {
			if !detail.Deleted && !structuredMedia(detail) {
				return cli.Unknown()
			}
			items[i].Body = detail.Body
			items[i].Deleted = detail.Deleted
			items[i].Mentions = detail.Mentions
			items[i].MsgType = detail.MsgType
			items[i].Content = detail.Content
		}
	}
	if len(raw) != len(ids) {
		return cli.Unknown()
	}
	return nil
}

// ErrThreadUnavailable preserves the checkpoint and blocks automation while
// the UI can still show the chat pages received before a restricted root.
var ErrThreadUnavailable = errors.New("thread history unavailable in Lark")

func (a *Adapter) Read(ctx context.Context, r p.ReadRequest, onPage func(p.ReadPage) error) (p.ReadResult, error) {
	s := r.Source
	if s.Profile == "" || (a.profile != "" && a.profile != s.Profile) || !strings.HasPrefix(s.ConversationID, "oc_") {
		return p.ReadResult{}, cli.Reject()
	}
	a.mu.Lock()
	self := a.self[s.Profile]
	a.mu.Unlock()
	if self == "" {
		who, e := a.Identity(ctx, s.Profile)
		if e != nil {
			return p.ReadResult{}, e
		}
		self = who.OpenID
	}
	cold := (r.ColdStart || r.From.Unix() <= 0) && !r.ThreadOnly
	recheck := r.Recheck && !cold && !r.Probe && !r.ThreadOnly
	seen := map[string]bool{}
	threads := map[string]string{}
	for _, thread := range r.Threads {
		if strings.HasPrefix(thread, "omt_") || strings.HasPrefix(thread, "om_") {
			threads[thread] = r.ThreadRoots[thread]
		}
	}
	// An old root-only bookmark can coexist with a real thread ID. Prefer
	// the mapping in the directory or in this pass over another lookup.
	for thread, root := range threads {
		if strings.HasPrefix(thread, "omt_") && strings.HasPrefix(root, "om_") {
			delete(threads, root)
		}
	}
	var members *memberCache
	consume := func(page messagePage, thread, root string) error {
		items := page.Items
		if items == nil {
			items = page.Messages
		}
		if items == nil {
			return cli.Unknown()
		}
		var messages []p.Message
		for _, x := range items {
			if !strings.HasPrefix(x.MessageID, "om_") || x.ChatID != "" && x.ChatID != s.ConversationID {
				return cli.Unknown()
			}
			if thread != "" && strings.HasPrefix(thread, "omt_") && (page.Thread != "" && thread != page.Thread || x.ThreadID != "" && thread != x.ThreadID) {
				return cli.Unknown()
			}
			if seen[x.MessageID] {
				continue
			}
			if thread == "" && x.RootID == "" && x.ParentID == "" && (x.ThreadID != "" || x.ReplyCount > 0) {
				if strings.HasPrefix(x.ThreadID, "omt_") {
					delete(threads, x.MessageID)
				}
				x.ThreadID = firstNonEmpty(x.ThreadID, x.MessageID)
				threads[x.ThreadID] = x.MessageID
			}
			if thread == "" && strings.HasPrefix(x.ThreadID, "omt_") && strings.HasPrefix(x.RootID, "om_") {
				delete(threads, x.RootID)
				threads[x.ThreadID] = x.RootID
			}
			m := a.convert(x, s, self, root)
			m.ReplyCount = x.ReplyCount
			if thread != "" {
				m.ThreadID = firstNonEmpty(x.ThreadID, page.Thread, thread)
			}
			a.nameSender(ctx, s, self, &members, &m)
			if m.CreateTimeUnixMilli <= 0 {
				return cli.Unknown()
			}
			// The shortcut rounds timestamps to minutes. Include the boundary minute.
			start, through := r.From, r.Through
			if thread != "" {
				start = r.ThreadFrom[thread]
			}
			if recheck {
				through = through.Add(clockSkew)
				start = time.Time{}
			}
			if m.CreateTimeUnixMilli > through.UnixMilli() || (m.CreateTimeUnixMilli < start.Truncate(time.Minute).UnixMilli() && (thread != "" || x.ThreadID == "")) {
				continue
			}
			seen[x.MessageID] = true
			messages = append(messages, m)
		}
		if len(messages) > 0 {
			return onPage(p.ReadPage{Messages: messages})
		}
		return nil
	}
	var e error
	var start bool
	var skipped time.Time
	if !r.ThreadOnly {
		// Accumulate at most four newest-first pages, then ingest oldest
		// first so reply binding and latest-message decisions remain ordered.
		var recent []feishuMessage
		pageCount := 0
		var needsFullRead, more bool
		e = pages(func(token string) (pagination, error) {
			params := object{"container_id_type": "chat", "container_id": s.ConversationID, "page_size": 50, "sort_type": "ByCreateTimeAsc", "end_time": strconv.FormatInt(r.Through.Unix()+1, 10)}
			if cold || recheck {
				params["sort_type"] = "ByCreateTimeDesc"
			}
			if recheck {
				delete(params, "end_time")
			}
			from := r.From
			if recent := r.Through.Add(-24 * time.Hour); !r.Probe && from.After(recent) {
				from = recent
			}
			if from.Unix() > 0 && !recheck {
				params["start_time"] = strconv.FormatInt(from.Unix(), 10)
			}
			if token != "" {
				params["page_token"] = token
			}
			var page messagePage
			if e := a.call(ctx, s.Profile, "", &page, "api", "GET", "/open-apis/im/v1/messages", "--as", "user", "--params", cli.JSON(params)); e != nil {
				return pagination{}, e
			}
			if r.Probe {
				err := consume(page, "", "")
				// Never advance past unseen messages or newly discovered threads.
				needsFullRead = page.More || len(threads) > 0
				return pagination{}, err
			}
			if cold || recheck {
				items := page.Items
				if items == nil {
					items = page.Messages
				}
				if items == nil {
					return pagination{}, cli.Unknown()
				}
				recent = append(recent, items...)
				pageCount++
				more = page.More || len(recent) > 200
				start = cold && r.From.Unix() <= 0 && !more
				if recheck {
					if len(items) > 0 && recheckDone(r, timestamp(items[len(items)-1].CreateTime), pageCount) {
						return pagination{}, nil
					}
					return page.pagination, nil
				}
				if pageCount >= 4 || len(recent) >= 200 {
					return pagination{}, nil
				}
				return page.pagination, nil
			}
			return page.pagination, consume(page, "", "")
		})
		if r.Probe {
			return p.ReadResult{Complete: e == nil && !needsFullRead}, e
		}
		if (cold || recheck) && e == nil && len(recent) > 0 {
			if cold {
				recent = recent[:min(len(recent), 200)]
			}
			sort.SliceStable(recent, func(i, j int) bool { return timestamp(recent[i].CreateTime) < timestamp(recent[j].CreateTime) })
			if cold && more {
				skipped = time.UnixMilli(timestamp(recent[0].CreateTime))
			}
			e = consume(messagePage{Items: recent}, "", "")
		}
		if e != nil {
			return p.ReadResult{}, e
		}
	}
	unresolved := false
	for _, thread := range threadQueue(r, threads, recheck) {
		root := threads[thread]
		// Both thread endpoints return oldest first. Drain every page
		// independently of the top-level cold window.
		bookmark := thread
		shortcutFailed := false
		e = pages(func(token string) (pagination, error) {
			args := []string{"im", "+threads-messages-list", "--as", "user", "--thread", thread, "--order", "asc", "--page-size", "50", "--no-reactions"}
			if token != "" {
				args = append(args, "--page-token", token)
			}
			var page messagePage
			if e := a.call(ctx, s.Profile, "", &page, args...); e != nil {
				shortcutFailed = true
				return pagination{}, e
			}
			items := page.Items
			if items == nil {
				items = page.Messages
			}
			if err := a.hydrateShortcut(ctx, s, items); err != nil {
				shortcutFailed = true
				return pagination{}, err
			}
			err := consume(page, thread, root)
			return page.pagination, err
		})
		// Some CLI versions require reactions:read even with --no-reactions.
		if shortcutFailed && (strings.HasPrefix(thread, "omt_") || strings.HasPrefix(thread, "om_")) {
			if strings.HasPrefix(thread, "om_") {
				// Resolve as the native shortcut does. Some read-only wrappers
				// permit only the exact list endpoint, so also try it directly
				// with the root when the detail operation is unavailable.
				root = thread
				var detail messagePage
				if err := a.call(ctx, s.Profile, "", &detail, "api", "GET", "/open-apis/im/v1/messages/"+url.PathEscape(thread), "--as", "user"); err == nil {
					if len(detail.Items) != 1 || detail.Items[0].MessageID != thread || detail.Items[0].ChatID != "" && detail.Items[0].ChatID != s.ConversationID {
						return p.ReadResult{}, cli.Unknown()
					}
					if r.ThreadOnly && r.MissingRoot && !seen[root] {
						if detail.Items[0].ChatID != s.ConversationID || detail.Items[0].Deleted {
							return p.ReadResult{}, ErrThreadUnavailable
						}
						if err := consume(detail, thread, root); err != nil {
							return p.ReadResult{}, err
						}
					}
					thread = detail.Items[0].ThreadID
					if thread == "" {
						continue
					}
					if !strings.HasPrefix(thread, "omt_") {
						return p.ReadResult{}, cli.Unknown()
					}
				}
			}
			e = pages(func(token string) (pagination, error) {
				params := object{"container_id_type": "thread", "container_id": thread, "page_size": 50, "sort_type": "ByCreateTimeAsc"}
				if token != "" {
					params["page_token"] = token
				}
				var page messagePage
				if err := a.call(ctx, s.Profile, "", &page, "api", "GET", "/open-apis/im/v1/messages", "--as", "user", "--params", cli.JSON(params)); err != nil {
					if strings.HasPrefix(thread, "om_") && ctx.Err() == nil {
						unresolved = true
						return pagination{}, nil
					}
					return pagination{}, err
				}
				if strings.HasPrefix(thread, "om_") {
					for _, x := range page.Items {
						if x.RootID != "" && x.RootID != root {
							return pagination{}, cli.Unknown()
						}
					}
				}
				err := consume(page, thread, root)
				return page.pagination, err
			})
		}
		if e != nil {
			return p.ReadResult{}, e
		}
		if r.ThreadOnly && r.MissingRoot && !seen[root] {
			// The thread list may contain replies only. Check the chat and
			// message before accepting a root from the message detail endpoint.
			if !strings.HasPrefix(root, "om_") {
				return p.ReadResult{}, ErrThreadUnavailable
			}
			var detail messagePage
			if err := a.call(ctx, s.Profile, "", &detail, "api", "GET", "/open-apis/im/v1/messages/"+url.PathEscape(root), "--as", "user"); err != nil {
				return p.ReadResult{}, err
			}
			if len(detail.Items) != 1 || detail.Items[0].MessageID != root || detail.Items[0].ChatID != s.ConversationID || detail.Items[0].Deleted {
				return p.ReadResult{}, ErrThreadUnavailable
			}
			if err := consume(detail, thread, root); err != nil {
				return p.ReadResult{}, err
			}
		}
		if !r.ThreadOnly && !unresolved {
			if err := onPage(p.ReadPage{ThreadID: bookmark, ThreadCoveredThrough: r.Through}); err != nil {
				return p.ReadResult{}, err
			}
		}
	}
	if unresolved {
		return p.ReadResult{}, ErrThreadUnavailable
	}
	if r.ThreadOnly {
		return p.ReadResult{Complete: true}, nil
	}
	e = onPage(p.ReadPage{CoveredThrough: r.Through})
	return p.ReadResult{Complete: e == nil, Start: start && e == nil, Skipped: skipped}, e
}
