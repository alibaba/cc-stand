package larkcli

import (
	"context"
	"strconv"
	"strings"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

// Older pages by time. Lark counts whole seconds, so only a page that lies within
// one second needs the token of the service to go on.
func (a *Adapter) Older(ctx context.Context, r p.OlderRequest) (out p.OlderPage, err error) {
	s := r.Source
	if s.Profile == "" || a.profile != "" && a.profile != s.Profile || !strings.HasPrefix(s.ConversationID, "oc_") {
		return out, cli.Reject()
	}
	if a.HistoryLimited() {
		return out, cli.Reject()
	}
	a.mu.Lock()
	self := a.self[s.Profile]
	a.mu.Unlock()
	params := object{"container_id_type": "chat", "container_id": s.ConversationID, "page_size": 50, "sort_type": "ByCreateTimeDesc", "end_time": strconv.FormatInt(r.Before.Unix()+1, 10)}
	if r.Cursor != "" {
		params["page_token"] = r.Cursor
	}
	var page messagePage
	if err = a.call(ctx, s.Profile, "", &page, "api", "GET", "/open-apis/im/v1/messages", "--as", "user", "--params", cli.JSON(params)); err != nil {
		if r.Cursor != "" && ctx.Err() == nil && !a.HistoryLimited() {
			err = p.ErrCursor
		}
		return out, err
	}
	items := page.Items
	if items == nil {
		items = page.Messages
	}
	if items == nil || page.More && page.Token == "" {
		return out, cli.Unknown()
	}
	var members *memberCache
	oldest := r.Before.UnixMilli()
	for _, x := range items {
		if !strings.HasPrefix(x.MessageID, "om_") || x.ChatID != "" && x.ChatID != s.ConversationID {
			return p.OlderPage{}, cli.Unknown()
		}
		if x.RootID == "" && x.ParentID == "" && (x.ThreadID != "" || x.ReplyCount > 0) {
			x.ThreadID = firstNonEmpty(x.ThreadID, x.MessageID)
		}
		m := a.convert(x, s, self, "")
		if m.CreateTimeUnixMilli <= 0 {
			return p.OlderPage{}, cli.Unknown()
		}
		m.ReplyCount = x.ReplyCount
		a.nameSender(ctx, s, self, &members, &m)
		oldest = min(oldest, m.CreateTimeUnixMilli)
		out.Messages = append(out.Messages, m)
	}
	out.Start = !page.More
	if page.More && oldest/1000 >= r.Before.Unix() {
		out.Cursor = page.Token
	}
	return out, nil
}
