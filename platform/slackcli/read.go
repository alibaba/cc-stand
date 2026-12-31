package slackcli

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

var mpimSuffix = regexp.MustCompile(`-[0-9]+$`)
var userRef = regexp.MustCompile(`^[UW][A-Z0-9]+$`)
var slackMention = regexp.MustCompile(`^<@([UW][A-Z0-9]+)(?:\|[^<>]+)?>$`)

type message struct {
	ClientMessageID     string `json:"client_msg_id"`
	Blocks, Attachments []object
	Files               []fileInfo
	Reactions           []struct {
		Name  string
		Users []string
		Count int
	}

	TS, Text, User, Username, Subtype string
	Icons                             icons
	Metadata                          struct {
		Payload struct {
			User string `json:"user_id"`
		} `json:"event_payload"`
	}
	BotProfile struct {
		ID, Name string
		Icons    icons
	} `json:"bot_profile"`
	Edited      struct{ TS string }
	BotID       string `json:"bot_id"`
	Thread      string `json:"thread_ts"`
	LatestReply string `json:"latest_reply"`
	Replies     int    `json:"reply_count"`
}

// Resolve participants from protocol nodes, never the decoded card summary.
// markup consumes fenced and inline code as one token. In rich_text, Slack
// supplies typed user nodes and the top-level text is only a fallback.
func (m message) mentions() []string {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	scan := func(text string) {
		for _, token := range markup.FindAllString(text, -1) {
			if match := slackMention.FindStringSubmatch(token); match != nil {
				add(match[1])
			}
		}
	}
	var walk func(object, int)
	walk = func(o object, depth int) {
		if depth > 12 {
			return
		}
		switch str(o, "type") {
		case "rich_text_preformatted", "plain_text", "text", "link":
			return
		case "user":
			if id := str(o, "user_id"); userRef.MatchString(id) {
				add(id)
			}
		case "mrkdwn", "markdown":
			scan(str(o, "text"))
		default:
			if text := obj(o, "text"); text != nil {
				walk(text, depth+1)
			}
			for _, key := range []string{"elements", "fields", "blocks"} {
				for _, child := range children(o, key) {
					walk(child, depth+1)
				}
			}
		}
	}
	rich := false
	for _, b := range m.Blocks {
		rich = rich || str(b, "type") == "rich_text"
		walk(b, 0)
	}
	if !rich {
		scan(m.Text)
	}
	for _, a := range m.Attachments {
		walk(a, 0)
		scan(str(a, "pretext"))
		scan(str(a, "text"))
		for _, field := range children(a, "fields") {
			scan(str(field, "value"))
		}
	}
	return ids
}

type member struct {
	App      bool `json:"is_app_user"`
	ID, Name string
	RealName string `json:"real_name"`
	Deleted  bool
	Bot      bool `json:"is_bot"`
	TZ       string
	TZLabel  string `json:"tz_label"`
	Profile  struct {
		Image512 string `json:"image_512"`
		Image192 string `json:"image_192"`
		Image72  string `json:"image_72"`
		Image48  string `json:"image_48"`
		Display  string `json:"display_name"`
		Real     string `json:"real_name"`
	}
}

func (u member) avatar() string {
	return first(u.Profile.Image192, u.Profile.Image512, u.Profile.Image72, u.Profile.Image48)
}
func (u member) display() string {
	return first(u.Profile.Display, u.Profile.Real, u.RealName, u.Name, u.ID)
}

type page struct {
	Meta struct {
		Next string `json:"next_cursor"`
	} `json:"response_metadata"`
	More     bool `json:"has_more"`
	Channels []struct {
		ID, Name, User string
		IM             bool  `json:"is_im"`
		MPIM           bool  `json:"is_mpim"`
		Member         *bool `json:"is_member"`
		Private        bool  `json:"is_private"`
		External       bool  `json:"is_ext_shared"`
	}
	Messages []message
}

func (a *Adapter) pages(ctx context.Context, method string, params object, visit func(page) error) error {
	return a.readPages(ctx, method, params, false, visit)
}
func (a *Adapter) readPages(ctx context.Context, method string, params object, single bool, visit func(page) error) error {
	seen := map[string]bool{}
	params["limit"] = 200
	for {
		var d page
		if err := a.apiLocked(ctx, method, params, &d); err != nil {
			return err
		}
		if err := visit(d); err != nil {
			return err
		}
		if single {
			return nil
		}
		next := strings.TrimSpace(d.Meta.Next)
		if next == "" && !d.More {
			return nil
		}
		if seen[next] || next == "" {
			a.diagnostic = unreadable.With("page cursor")
			return cli.Unknown()
		}
		seen[next] = true
		params["cursor"] = next
	}
}
func first(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
func (a *Adapter) Conversations(ctx context.Context) ([]p.ActiveConversation, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, e := a.identity(ctx, ""); e != nil {
		return nil, e
	}
	if time.Now().Before(a.expires) {
		return a.cache, nil
	}
	// Query membership first. A workspace-wide users.list can dwarf the
	// directory. Fetch only active DM peers and message authors on demand.
	a.ensureUsers()
	generation := a.generation
	var rows []p.ActiveConversation
	err := a.pages(ctx, "users.conversations", object{"types": "public_channel,private_channel,im,mpim", "exclude_archived": true}, func(d page) error {
		if d.Channels == nil {
			a.diagnostic = unreadable.With("conversation directory")
			return cli.Unknown()
		}
		for _, c := range d.Channels {
			c.MPIM = c.MPIM || strings.HasPrefix(c.Name, "mpdm-")
			if c.ID == "" || !c.IM && !c.MPIM && c.Member != nil && !*c.Member {
				continue
			}
			s := p.Source{Type: "channel", Target: c.ID, ConversationID: c.ID, Profile: a.team}
			name := c.Name
			if c.IM {
				s.Type = "user"
				s.TargetOpenID = c.User
				name = first(a.names[c.User], c.User)
			} else if c.MPIM {
				s.Type = "group"
			}
			rows = append(rows, p.ActiveConversation{ID: c.ID, Title: first(name, c.ID), Source: s, Raw: object{"external": c.External}})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Bound all optional name lookups together, including a stalled first peer.
	var missing []int
	for i, c := range rows {
		if id := c.Source.TargetOpenID; id != "" && a.names[id] == "" {
			missing = append(missing, i)
		}
	}
	lookup, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for i := 0; i < min(5, len(missing)) && lookup.Err() == nil; i++ {
		index := (i + a.peerCursor) % len(missing)
		row := &rows[missing[index]]
		name := a.userName(lookup, row.Source.TargetOpenID)
		if generation != a.generation {
			return nil, cli.Reject()
		}
		if name != "" {
			row.Title = name
		} else {
			a.peerCursor++
			break
		}
	}
	for i := range rows {
		row := &rows[i]
		if id := row.Source.TargetOpenID; id != "" {
			u, known := a.members[id]
			if known || id == "USLACKBOT" {
				row.Raw["bot"] = u.Bot || id == "USLACKBOT"
			}
			row.Raw["avatar"] = u.avatar()
			row.Raw["inactive"] = u.Deleted
			row.Raw["timezone"] = first(u.TZ, u.TZLabel)
		}
		if row.Source.Type == "group" {
			row.Title = a.groupTitle(lookup, row.ID, row.Title)
		}
		if generation != a.generation || row.Source.Profile != a.team {
			return nil, cli.Reject()
		}
	}
	a.cache = rows
	a.expires = time.Now().Add(3 * time.Minute)
	if len(missing) > 0 {
		a.expires = time.Now().Add(20 * time.Second)
	}
	return rows, nil
}
func ts(t time.Time) string { return fmt.Sprintf("%d.%06d", t.Unix(), t.Nanosecond()/1000) }
func parseTS(s string) (time.Time, error) {
	whole, frac, ok := strings.Cut(s, ".")
	n, e := strconv.ParseInt(whole, 10, 64)
	if !ok || e != nil || n <= 0 || len(frac) > 6 || frac == "" {
		return time.Time{}, cli.Unknown()
	}
	us, e := strconv.Atoi((frac + "000000")[:6])
	if e != nil {
		return time.Time{}, cli.Unknown()
	}
	return time.Unix(n, int64(us)*1000), nil
}
func (a *Adapter) groupTitle(ctx context.Context, id, raw string) string {
	var d struct{ Members []string }
	var names []string
	generation := a.generation
	loaded := ctx.Err() == nil && a.apiLocked(ctx, "conversations.members", object{"channel": id, "limit": 200}, &d) == nil
	if generation != a.generation {
		return ""
	}
	if loaded {
		for _, peer := range d.Members {
			if peer == a.user {
				continue
			}
			if len(names) < 3 && ctx.Err() == nil {
				a.userName(ctx, peer)
				if generation != a.generation {
					return ""
				}
			}
			if a.names[peer] == "" && strings.HasPrefix(raw, "mpdm-") && len(names) < 3 {
				names = nil
				break
			}
			names = append(names, first(a.names[peer], peer))
		}
	}
	if len(names) == 0 && strings.HasPrefix(raw, "mpdm-") {
		for _, part := range strings.Split(mpimSuffix.ReplaceAllString(strings.TrimPrefix(raw, "mpdm-"), ""), "--") {
			if part != "" && !strings.EqualFold(part, a.verified.Name) {
				names = append(names, part)
			}
		}
	}
	if len(names) > 3 {
		return fmt.Sprintf("%s +%d", strings.Join(names[:2], ", "), len(names)-2)
	}
	if len(names) == 0 && raw != id && !strings.HasPrefix(raw, "mpdm-") {
		return raw
	}
	return first(strings.Join(names, ", "), "Group conversation")
}
func (a *Adapter) ensureUsers() {
	if a.names == nil || a.members == nil || !time.Now().Before(a.usersUntil) {
		a.names = map[string]string{}
		a.members = map[string]member{}
		a.usersUntil = time.Now().Add(12 * time.Hour)
	}
}
func (a *Adapter) userName(ctx context.Context, id string) string {
	a.ensureUsers()
	if name := a.names[id]; name != "" {
		return name
	}
	var d struct{ User member }
	generation := a.generation
	if !idPattern.MatchString(id) || a.apiLocked(ctx, "users.info", object{"user": id}, &d) != nil || generation != a.generation || d.User.ID != id {
		return ""
	}
	a.ensureUsers()
	a.members[id] = d.User
	a.names[id] = d.User.display()
	return a.names[id]
}
func (a *Adapter) Read(ctx context.Context, r p.ReadRequest, onPage func(p.ReadPage) error) (p.ReadResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := r.Source
	if s.Profile == "" || s.Profile != a.team || a.user == "" || s.ConversationID == "" || r.Through.Unix() <= 0 {
		return p.ReadResult{}, cli.Reject()
	}
	a.ensureUsers()
	generation := a.generation
	publish := func(page p.ReadPage) error {
		if a.generation != generation {
			return cli.Reject()
		}
		var err error
		a.unlocked(func() { err = onPage(page) })
		if a.generation != generation {
			return cli.Reject()
		}
		return err
	}
	lookups := map[string]bool{}
	nameFor := func(id string) string {
		if value := a.names[id]; value != "" {
			return value
		}
		if lookups[id] || len(lookups) >= 5 {
			return ""
		}
		lookups[id] = true
		return a.userName(ctx, id)
	}
	cold := (r.ColdStart || r.From.Unix() <= 0) && !r.ThreadOnly
	seen := map[string]bool{}
	roots := map[string]bool{}
	var known, discovered []string
	activity := map[string]string{}
	// Revisit known threads and recent roots, even when no new top-level message arrives.
	for _, id := range r.Threads {
		if !roots[id] {
			known = append(known, id)
		}
		roots[id] = true
	}
	through := r.Through
	if r.Recheck {
		// This computer's clock may run behind Slack's.
		through = through.Add(clockSkew)
	}
	consume := func(d page, root string, start time.Time, listed *p.Listing) error {
		if d.Messages == nil {
			return cli.Unknown()
		}
		if root == "" {
			// History is newest first. Store in order, or every message of a
			// batch but the last would miss its unread count and Inbox item.
			d.Messages = slices.Clone(d.Messages)
			slices.SortStableFunc(d.Messages, func(a, b message) int { return strings.Compare(a.TS, b.TS) })
		}
		var messages []p.Message
		for _, x := range d.Messages {
			if root == "" && cold && len(seen) >= 200 {
				break
			}
			stamp, e := parseTS(x.TS)
			if e != nil {
				return e
			}
			if root != "" && x.Thread != "" && x.Thread != root {
				return cli.Unknown()
			}
			if root == "" && (x.Replies > 0 || x.Thread != "" && x.Thread != x.TS) {
				thread := first(x.Thread, x.TS)
				if !roots[thread] && activity[thread] == "" {
					discovered = append(discovered, thread)
				}
				activity[thread] = max(activity[thread], first(x.LatestReply, x.TS))
			}
			if seen[x.TS] || stamp.After(through) || stamp.Before(start) {
				continue
			}
			seen[x.TS] = true
			m, e := a.convert(x, stamp, s, root, nameFor)
			if e != nil {
				return e
			}
			messages = append(messages, m)
		}
		if len(messages) > 0 || listed != nil {
			return publish(p.ReadPage{Messages: messages, Listed: listed})
		}
		return nil
	}
	from := r.From
	if !r.Probe && from.After(r.Through.Add(-24*time.Hour)) {
		from = r.Through.Add(-24 * time.Hour)
	}
	params := func(start time.Time) object {
		q := object{"channel": s.ConversationID, "latest": ts(r.Through), "inclusive": true}
		// The hub uses the Unix epoch for a bounded first sync. Slack
		// rejects an explicit "0.000000" with invalid_ts_oldest.
		if start.Unix() > 0 {
			q["oldest"] = ts(start)
		}
		return q
	}
	var err error
	var start bool
	var skipped time.Time
	recheck := r.Recheck && !cold && !r.Probe && !r.ThreadOnly
	if recheck {
		if err = a.recheck(ctx, r, func(d page, listed *p.Listing) error { return consume(d, "", time.Time{}, listed) }); err != nil {
			return p.ReadResult{}, err
		}
	} else if !r.ThreadOnly {
		var more bool
		err = a.readPages(ctx, "conversations.history", params(from), cold || r.Probe, func(d page) error {
			more = d.More || d.Meta.Next != ""
			for _, x := range d.Messages {
				if stamp, e := parseTS(x.TS); cold && more && e == nil && (skipped.IsZero() || stamp.Before(skipped)) {
					skipped = stamp
				}
			}
			return consume(d, "", r.From, nil)
		})
		if r.Probe {
			// A full active read will discover threads and drain any remaining pages.
			return p.ReadResult{Complete: err == nil && !more && len(discovered) == 0}, err
		}
		if err != nil {
			return p.ReadResult{}, err
		}
		start = !more && r.From.Unix() <= 0
	}
	// Remember even roots found only in the 24-hour lookback. The durable
	// queue gets first pick so repeated discoveries cannot starve old roots.
	sort.SliceStable(discovered, func(i, j int) bool { return activity[discovered[i]] > activity[discovered[j]] })
	if len(discovered) > 0 {
		if err := publish(p.ReadPage{DiscoveredThreads: discovered}); err != nil {
			return p.ReadResult{}, err
		}
	}
	queue, limit := append(known, discovered...), ThreadBudget
	if recheck {
		queue = a.changedThreads(r, known, activity)
	}
	if r.ThreadLimit != 0 {
		limit = max(0, r.ThreadLimit)
	}
	for i, root := range queue {
		if i >= limit {
			break
		}
		start := r.ThreadFrom[root]
		q := params(start)
		if recheck {
			start = threadStart(r, root)
			q = params(start)
			q["latest"] = ts(r.Through.Add(clockSkew))
		}
		q["ts"] = root
		covered := start
		// replies is oldest-first. A single cold page cannot prove coverage.
		err = a.pages(ctx, "conversations.replies", q, func(d page) error {
			listed := listReplies(d, root, covered, r.Through)
			if listed != nil {
				covered = listed.Through
			}
			return consume(d, root, start, listed)
		})
		if recheck && err != nil {
			if a.errorCode == "thread_not_found" {
				err = nil // Gone or outside the plan's history. Nothing is left to read.
			} else if time.Now().Before(a.retry["conversations.replies"]) {
				// The conversation itself is covered. Its threads wait for their turn.
				break
			}
		}
		if err == nil && activity[root] != "" {
			a.rememberThread(s.ConversationID, root, activity[root])
		}
		if !r.ThreadOnly {
			checkpoint := p.ReadPage{ThreadID: root}
			if err == nil {
				checkpoint.ThreadCoveredThrough = r.Through
			}
			if saveErr := publish(checkpoint); saveErr != nil {
				return p.ReadResult{}, saveErr
			}
		}
		if err != nil {
			return p.ReadResult{}, err
		}
	}
	if r.ThreadOnly {
		return p.ReadResult{Complete: true}, nil
	}
	err = publish(p.ReadPage{CoveredThrough: r.Through})
	return p.ReadResult{Complete: err == nil, Start: start && err == nil, Skipped: skipped}, err
}

const ThreadBudget = 15

func systemEvent(subtype string) bool {
	switch subtype {
	case "huddle_thread", "topic", "channel_join", "channel_leave", "channel_name", "channel_purpose", "channel_topic", "channel_archive", "channel_unarchive", "group_join", "group_leave", "group_name", "group_purpose", "group_topic", "group_archive", "group_unarchive", "message_deleted", "tombstone", "pinned_item", "unpinned_item":
		return true
	}
	return false
}
