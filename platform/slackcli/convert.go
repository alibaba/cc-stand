package slackcli

import (
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

// convert maps one Slack message, whether a page or an event brought it.
// Callers hold mu. nameFor may look up a name and releases mu meanwhile.
func (a *Adapter) convert(x message, stamp time.Time, s p.Source, root string, nameFor func(string) string) (p.Message, error) {
	generation := a.generation
	m := p.Message{Platform: "slack", Profile: s.Profile, ID: x.TS, OpenMessageID: x.TS, ConversationID: s.ConversationID, Content: x.Text, CreateTime: x.TS, CreateTimeUnixMilli: stamp.UnixMilli(), ThreadID: first(x.Thread, root)}
	a.unlocked(func() { m.Content, m.Card = x.content() })
	if generation != a.generation {
		return m, cli.Reject()
	}
	if at, e := parseTS(x.Edited.TS); e == nil {
		m.EditedAt = at.UnixMilli()
	}
	m.Deleted = x.Subtype == "tombstone"
	m.ReplyCount = x.Replies
	for _, f := range x.Files {
		m.Attachments = append(m.Attachments, a.attachment(f))
		if m.Content == "" {
			m.Content = first(f.Name, f.Title, "Attachment")
		}
	}
	for _, reaction := range x.Reactions {
		m.Reactions = append(m.Reactions, p.MessageReaction{Emoji: glyph(reaction.Name), Users: reaction.Users, Count: reaction.Count})
	}
	a.sender(x, &m, nameFor)
	if a.generation != generation {
		return m, cli.Reject()
	}
	if !m.System {
		m.MentionIDs = x.mentions()
		for _, id := range m.MentionIDs {
			if id == a.user {
				m.MentionsMe = true
				continue
			}
			name := nameFor(id)
			if generation != a.generation {
				return m, cli.Reject()
			}
			if name != "" {
				if m.MentionNames == nil {
					m.MentionNames = map[string]string{}
				}
				m.MentionNames[id] = name
			}
		}
	}
	if x.Replies > 0 {
		m.ThreadID = x.TS
	}
	if m.ThreadID != "" && m.ThreadID != x.TS {
		m.QuotedMessage = &p.QuotedMessage{ID: m.ThreadID}
	}
	return m, nil
}
