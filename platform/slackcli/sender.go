package slackcli

import (
	"regexp"

	"context"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

// sender attributes one message. Slack adds bot_id and bot_profile to every
// message that went through an app, also when a person sent it with their own
// token, so only the user object tells an app from a person. is_app_user says
// that somebody authorized the calling app and is no sign of a bot.
func (a *Adapter) sender(x message, m *p.Message, nameFor func(string) string) {
	switch {
	case systemEvent(x.Subtype):
		m.System = true
	case a.user != "" && x.User == a.user:
		m.IsSelf = true
		m.ClientMessageID = x.ClientMessageID
		m.SenderOpenID = x.User
		m.SenderUserID = x.User
		m.Avatar = a.members[x.User].avatar()
		if x.BotID == "" {
			m.AgentSent = p.AgentSentNo // Typed in Slack, so no app sent it.
		}
	case x.Subtype == "bot_message" || x.User == "USLACKBOT" || x.User == "" && x.BotID != "":
		appSender(x, m, "")
	case x.User == "":
		m.System = true
	default:
		name := nameFor(x.User)
		u, known := a.members[x.User]
		if u.Bot {
			appSender(x, m, name)
			m.Avatar = first(m.Avatar, u.avatar())
			m.Inactive = u.Deleted
			return
		}
		m.SenderKind = p.SenderPerson
		if !known && x.BotID != "" {
			m.SenderKind = p.SenderUnverified
		}
		m.SenderOpenID = x.User
		m.SenderUserID = x.User
		m.Sender = first(name, x.Username, x.User)
		m.Inactive = u.Deleted
		m.Timezone = first(u.TZ, u.TZLabel)
		m.Avatar = u.avatar()
	}
}

func appSender(x message, m *p.Message, name string) {
	m.IsBot = true
	m.Avatar = x.BotProfile.Icons.avatar()
	m.SenderUserID = "bot:" + first(x.BotID, x.User, x.Username, "unknown")
	m.Sender = first(x.BotProfile.Name, x.Username, name, "Slack Bot")
}

// Senders attributes stored messages again. IDs are message timestamps of one
// conversation, or of one thread in it. A message that Slack no longer returns
// is missing from the result, and complete tells whether that is certain.
func (a *Adapter) Senders(ctx context.Context, s p.Source, thread string, ids []string) (found []p.Message, complete bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.bound(s) || len(ids) == 0 {
		return nil, false, cli.Reject()
	}
	wanted := map[string]bool{}
	oldest, latest := ids[0], ids[0]
	for _, id := range ids {
		if _, e := parseTS(id); e != nil {
			return nil, false, e
		}
		wanted[id] = true
		oldest, latest = min(oldest, id), max(latest, id)
	}
	method, query := "conversations.history", object{"channel": s.ConversationID, "oldest": oldest, "latest": latest, "inclusive": true, "limit": 200}
	if thread != "" {
		method = "conversations.replies"
		query["ts"] = thread
	}
	a.ensureUsers()
	generation := a.generation
	var d page
	if err = a.apiLocked(ctx, method, query, &d); err != nil {
		return nil, false, err
	}
	if d.Messages == nil {
		return nil, false, cli.Unknown()
	}
	lookups := map[string]bool{}
	lookup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, x := range d.Messages {
		if !wanted[x.TS] {
			continue
		}
		m := p.Message{Platform: "slack", Profile: s.Profile, ID: x.TS, OpenMessageID: x.TS, ConversationID: s.ConversationID, Deleted: x.Subtype == "tombstone"}
		a.sender(x, &m, func(id string) string {
			if name := a.names[id]; name != "" || lookups[id] || len(lookups) >= 20 {
				return name
			}
			lookups[id] = true
			return a.userName(lookup, id)
		})
		if generation != a.generation {
			return nil, false, cli.Reject()
		}
		found = append(found, m)
	}
	return found, !d.More && d.Meta.Next == "", nil
}

type icons struct {
	Image192 string `json:"image_192"`
	Image512 string `json:"image_512"`
	Image72  string `json:"image_72"`
	Image64  string `json:"image_64"`
	Image48  string `json:"image_48"`
	Image32  string `json:"image_32"`
	Image24  string `json:"image_24"`
	Image36  string `json:"image_36"`
	URL      string `json:"image_url"`
}

func (i icons) avatar() string {
	return first(i.Image192, i.Image512, i.Image72, i.Image64, i.Image48, i.Image36, i.Image32, i.Image24, i.URL)
}

var standTag = regexp.MustCompile(`(?i)(?:^|\s)[—-]\s*\[cc-stand\](?:\([^\n]*\))?\s*$`)
var askedBy = regexp.MustCompile(`(?i)\basked by\s+(?:<@([UW][A-Z0-9]+)(?:\|[^>]+)?>|@?([^\n]{1,80}?))\s+via\s+\S+`)

func Delegated(text string) bool { return standTag.MatchString(text) || askedBy.MatchString(text) }

// Display hints never confer self/owner authority or change bot reply policy.
// One app may post for many members, so custom icons belong to the message.
func (x message) sender(a *Adapter, m *p.Message, nameFor func(string) string) {
	bot := x.BotID != "" || x.Subtype == "bot_message" || x.User == "USLACKBOT" || x.BotProfile.ID != "" || x.BotProfile.Name != "" || x.BotProfile.Icons.avatar() != "" || x.Icons.avatar() != "" || x.Username != ""
	m.ViaBot = bot || Delegated(x.Text)
	switch {
	case systemEvent(x.Subtype):
		m.System = true
		m.ViaBot = false
	case a.user != "" && x.User == a.user:
		m.IsSelf = true
		m.ClientMessageID = x.ClientMessageID
		m.SenderOpenID, m.SenderUserID = x.User, x.User
		m.Avatar = a.members[x.User].avatar()
	case bot:
		m.IsBot = true
		if x.BotID != "" && x.BotID == a.installationBot {
			m.ClientMessageID = x.ClientMessageID
		}
		m.Avatar = x.BotProfile.Icons.avatar()
		m.SenderUserID = "bot:" + first(x.BotID, x.BotProfile.ID, x.User, x.Username, "unknown")
		m.Sender = first(x.BotProfile.Name, x.Username, "Slack Bot")
		m.BotName, m.BotAvatar = x.Username, x.Icons.avatar()
		id := x.Metadata.Payload.User
		if match := askedBy.FindStringSubmatch(x.Text); match != nil {
			id = first(match[1], id)
			m.BotName = first(match[2], m.BotName)
		}
		// A bot's user field normally identifies the app. Never spend
		// the history lookup budget on it unless we have a human hint.
		if _, known := a.members[x.User]; id == "" && (known || x.BotID == "" || Delegated(x.Text)) {
			id = x.User
		}
		if userRef.MatchString(id) && id != "USLACKBOT" {
			name := nameFor(id)
			if u, ok := a.members[id]; ok && !u.Bot && !u.App {
				m.BotName = first(name, m.BotName)
				m.BotAvatar = first(m.BotAvatar, u.avatar())
			}
		}
	case x.User == "":
		m.System = true
		m.ViaBot = false
	default:
		m.SenderOpenID, m.SenderUserID = x.User, x.User
		m.Sender = first(nameFor(x.User), x.User)
		u := a.members[x.User]
		m.IsBot = u.Bot || u.App
		m.ViaBot = m.ViaBot || m.IsBot
		m.Inactive = u.Deleted
		m.Timezone = first(u.TZ, u.TZLabel)
		m.Avatar = u.avatar()
	}
}

// MemberAvatar reuses the workspace cache, including negative profile results.
func (a *Adapter) MemberAvatar(ctx context.Context, profile, id string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.team != profile || !userRef.MatchString(id) {
		return ""
	}
	generation := a.generation
	a.userName(ctx, id)
	if generation != a.generation || a.authInvalid {
		return ""
	}
	return a.members[id].avatar()
}

// SenderPage recovers lost display fields without replaying content or threads.
func (a *Adapter) SenderPage(ctx context.Context, source p.Source, latest, thread string) ([]p.Message, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := parseTS(latest); err != nil || !a.bound(source) {
		return nil, cli.Reject()
	}
	generation := a.generation
	method := "conversations.history"
	params := object{"channel": source.ConversationID, "inclusive": true, "latest": latest, "limit": 100}
	if thread != "" && thread != latest {
		method = "conversations.replies"
		params["ts"] = thread
		params["oldest"] = latest
	}
	var result page
	if err := a.apiLocked(ctx, method, params, &result); err != nil {
		return nil, err
	}
	a.ensureUsers()
	var out []p.Message
	for _, x := range result.Messages {
		m := p.Message{ID: x.TS}
		x.sender(a, &m, func(id string) string { return a.names[id] })
		out = append(out, m)
	}
	if generation != a.generation || result.Messages == nil {
		return nil, cli.Unknown()
	}
	return out, nil
}
