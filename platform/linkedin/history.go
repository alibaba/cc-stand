package linkedin

import (
	"context"

	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

// Older reads one page further back. The connector knows no time, only its
// cursor, so without one it starts at the newest message. The owner asked, so it
// need not wait for the clock, but it spends from the same share as opening a chat.
func (a *Adapter) Older(ctx context.Context, r p.OlderRequest) (out p.OlderPage, err error) {
	id, err := a.bound(r.Source)
	if err == nil {
		err = a.paused()
	}
	if err != nil {
		return out, err
	}
	if !a.spend("messages", openReads, false) {
		if a.Used()["messages"] >= openReads {
			return out, refuse(usedUp)
		}
		return out, refuse(owner.Say("linkedin.minute", "LinkedIn takes only a few reads a minute. Try again in a minute."))
	}
	rows, next, err := a.api.messages(ctx, id, r.Source.ConversationID, 50, r.Cursor)
	if err != nil {
		switch status(err) {
		case 400, 404, 410, 422:
			if r.Cursor != "" {
				return out, p.ErrCursor
			}
		}
		a.failed(ctx, err)
		return out, err
	}
	a.update(func(s *state) {
		for _, m := range rows {
			s.learn(m.Sender.V.person())
		}
	})
	for _, m := range rows {
		out.Messages = append(out.Messages, a.message(r.Source, m))
	}
	out.Cursor, out.Start = next, next == ""
	return out, nil
}
