package gmail

import (
	"context"
	"slices"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

// Begins tells whether a stored route is that of the first mail of a thread: it
// refers to no mail but its own.
func Begins(route string) bool {
	r, err := parseRoute(route)
	return err == nil && len(r.References) <= 1
}

// Older reads the whole thread. Most are complete from the start. Only the first
// sync over IMAP leaves out what is older than its month when there is a lot of mail.
func (a *Adapter) Older(ctx context.Context, r p.OlderRequest) (out p.OlderPage, err error) {
	b, grant, err := a.current()
	if err != nil || r.Source.Profile != grant.Email || a.HistoryLimited() {
		return out, cli.Reject()
	}
	list, err := b.thread(ctx, r.Source.ConversationID)
	if a.note(b, err) != nil {
		return out, err
	}
	slices.SortFunc(list, byTime)
	for _, m := range list {
		if !m.label("SPAM") && !m.label("TRASH") {
			out.Messages = append(out.Messages, m.message(grant.Email, a.owns))
		}
	}
	out.Start = true
	return out, nil
}
