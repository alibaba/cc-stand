package slackcli

import (
	"context"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

// olderNames bounds the people looked up for one page of old messages.
const olderNames = 20

// Older pages by the exact time of the oldest message, which outlives Slack's own
// cursors. One of those only continues a page that came back empty.
func (a *Adapter) Older(ctx context.Context, r p.OlderRequest) (out p.OlderPage, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.bound(r.Source) {
		return out, cli.Reject()
	}
	a.ensureUsers()
	generation := a.generation
	q := object{"channel": r.Source.ConversationID, "limit": 200, "inclusive": true, "latest": ts(r.Before.Add(time.Millisecond))}
	next, paged := strings.CutPrefix(r.Cursor, "next:")
	if paged {
		q["cursor"] = next
	} else if r.Cursor != "" {
		q["latest"] = r.Cursor
	}
	var d page
	if err = a.apiLocked(ctx, "conversations.history", q, &d); err != nil {
		if paged && a.errorCode == "invalid_cursor" {
			err = p.ErrCursor
		}
		return out, err
	}
	if d.Messages == nil {
		return out, cli.Unknown()
	}
	lookups := map[string]bool{}
	nameFor := func(id string) string {
		if value := a.names[id]; value != "" {
			return value
		}
		if lookups[id] || len(lookups) >= olderNames {
			return ""
		}
		lookups[id] = true
		return a.userName(ctx, id)
	}
	for _, x := range d.Messages {
		stamp, e := parseTS(x.TS)
		if e != nil {
			return p.OlderPage{}, e
		}
		m, e := a.convert(x, stamp, r.Source, "", nameFor)
		if e != nil {
			return p.OlderPage{}, e
		}
		if out.Messages = append(out.Messages, m); out.Cursor == "" || x.TS < out.Cursor {
			out.Cursor = x.TS
		}
	}
	if generation != a.generation {
		return p.OlderPage{}, cli.Reject()
	}
	next = strings.TrimSpace(d.Meta.Next)
	if out.Start = !d.More && next == ""; !out.Start && len(out.Messages) == 0 {
		if next == "" || next == r.Cursor {
			return p.OlderPage{}, cli.Unknown()
		}
		out.Cursor = "next:" + next
	}
	return out, nil
}
