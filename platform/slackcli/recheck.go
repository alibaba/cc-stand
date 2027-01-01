package slackcli

import (
	"context"
	"net/url"
	"sort"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

const (
	clockSkew = 5 * time.Minute
	// Pages read only to verify older messages. New messages are never cut off.
	recheckPages = 3
)

// Timestamp returns the server time inside a Slack message ID.
func Timestamp(id string) (time.Time, bool) {
	t, err := parseTS(id)
	return t, err == nil
}

// recheck reads newest first and without a lower bound, so one request returns
// the latest messages in their present state. It stops as soon as the request
// is covered and hands the pages over oldest first.
func (a *Adapter) recheck(ctx context.Context, r p.ReadRequest, consume func(page, *p.Listing) error) error {
	size := r.PageSize
	if size <= 0 {
		size = 200
	}
	// This computer's clock can be behind Slack's.
	q := object{"channel": r.Source.ConversationID, "limit": size, "latest": ts(r.Through.Add(clockSkew)), "inclusive": true}
	var pages []page
	var listed []*p.Listing
	var failure error
	seen := map[string]bool{}
	upper := r.Through
	for {
		var d page
		if failure = a.apiLocked(ctx, "conversations.history", q, &d); failure != nil {
			break
		}
		if d.Messages == nil {
			failure = cli.Unknown()
			break
		}
		next := strings.TrimSpace(d.Meta.Next)
		more := d.More || next != ""
		oldest, span, err := listHistory(d, more, upper, r.Through)
		if err != nil {
			return err
		}
		pages, listed = append(pages, d), append(listed, span)
		if !more || !oldest.After(r.From) && (len(pages) >= recheckPages || r.RecheckFrom.IsZero() || !oldest.After(r.RecheckFrom)) {
			break
		}
		if next == "" || seen[next] {
			a.diagnostic = unreadable.With("page cursor")
			failure = cli.Unknown()
			break
		}
		seen[next] = true
		q["cursor"] = next
		upper = oldest
	}
	for i := len(pages) - 1; i >= 0; i-- {
		if err := consume(pages[i], listed[i]); err != nil {
			return err
		}
	}
	return failure
}

// listHistory states what a page proves. Below its oldest message a page proves
// nothing, because a plan or a retention rule can hide older history. Only the
// last day is safe to call complete when Slack reports that no page follows.
func listHistory(d page, more bool, upper, through time.Time) (time.Time, *p.Listing, error) {
	oldest := upper
	span := &p.Listing{Through: upper}
	for _, x := range d.Messages {
		at, err := parseTS(x.TS)
		if err != nil {
			return oldest, nil, err
		}
		if at.Before(oldest) {
			oldest = at
		}
		span.IDs = append(span.IDs, x.TS)
	}
	span.From = oldest
	if day := through.Add(-24 * time.Hour); !more && day.Before(oldest) {
		span.From = day
	}
	if more && len(d.Messages) == 0 {
		span = nil
	}
	return oldest, span, nil
}

// Replies are oldest first, and every page repeats the root.
func listReplies(d page, root string, from, through time.Time) *p.Listing {
	if d.Messages == nil {
		return nil
	}
	if from.Unix() <= 0 {
		from, _ = parseTS(root)
	}
	span := &p.Listing{Thread: root, From: from, Through: through}
	last := from
	for _, x := range d.Messages {
		if at, err := parseTS(x.TS); err == nil && at.After(last) {
			last = at
		}
		span.IDs = append(span.IDs, x.TS)
	}
	if d.More || d.Meta.Next != "" {
		span.Through = last
	}
	return span
}

// Only a thread whose latest reply changed needs a request. The remaining
// budget continues the durable queue, which finds edits and older threads.
func (a *Adapter) changedThreads(r p.ReadRequest, known []string, activity map[string]string) []string {
	queued := map[string]bool{}
	var queue []string
	add := func(id string) {
		if !queued[id] {
			queued[id] = true
			queue = append(queue, id)
		}
	}
	for _, id := range r.ThreadHints {
		add(id)
	}
	var changed []string
	for id, latest := range activity {
		if last := a.threadLatest[r.Source.ConversationID+"/"+id]; last != "" {
			if last != latest {
				changed = append(changed, id)
			}
			continue
		}
		at, err := parseTS(latest)
		if seen, ok := r.ThreadSeen[id]; !ok || err != nil || at.After(seen.Add(-clockSkew)) {
			changed = append(changed, id)
		}
	}
	sort.Slice(changed, func(i, j int) bool { return activity[changed[i]] > activity[changed[j]] })
	for _, id := range append(changed, known...) {
		add(id)
	}
	return queue
}

func threadStart(r p.ReadRequest, root string) time.Time {
	start := r.ThreadFrom[root]
	if start.IsZero() {
		start = r.ThreadSeen[root]
	}
	if start.IsZero() {
		return start
	}
	start = start.Add(-clockSkew)
	if !r.RecheckFrom.IsZero() && r.RecheckFrom.Before(start) {
		start = r.RecheckFrom
	}
	return start
}

func (a *Adapter) rememberThread(channel, root, latest string) {
	if a.threadLatest == nil || len(a.threadLatest) > 5000 {
		a.threadLatest = map[string]string{}
	}
	a.threadLatest[channel+"/"+root] = latest
}

var requestKinds = map[string]string{
	p.HistoryRequests: "conversations.history",
	p.ThreadRequests:  "conversations.replies",
	p.StateRequests:   "conversations.info",
	p.ChangeRequests:  "search.messages",
}

// Slack allows 50 requests a minute for each of the first three methods and 20
// for search, per workspace and app. What is left serves the owner's own clicks.
func (a *Adapter) Allowance(kind string) int {
	switch kind {
	case p.HistoryRequests:
		return 44
	case p.ThreadRequests:
		return 36
	case p.StateRequests:
		return 30
	case p.ChangeRequests:
		return 12
	}
	return 0
}
func (a *Adapter) Spent(kind string) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.spent[requestKinds[kind]]
}
func (a *Adapter) RetryAt(kind string) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.retry[requestKinds[kind]]
}

func (a *Adapter) LastRead(ctx context.Context, s p.Source) (time.Time, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.bound(s) {
		return time.Time{}, cli.Reject()
	}
	var d struct {
		Channel struct {
			LastRead string `json:"last_read"`
		}
	}
	if err := a.apiLocked(ctx, "conversations.info", object{"channel": s.ConversationID}, &d); err != nil {
		return time.Time{}, err
	}
	at, err := parseTS(d.Channel.LastRead)
	if err != nil {
		return time.Time{}, nil // Never read, or marked unread again.
	}
	return at, nil
}

// Changes searches the whole workspace for the newest messages. Direct
// messages get every second request, so a busy public channel cannot hide them.
func (a *Adapter) Changes(ctx context.Context) ([]p.Change, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.team == "" {
		return nil, cli.Reject()
	}
	// The date is exclusive and follows the time zone of the Slack account.
	query := "after:" + time.Now().Add(-48*time.Hour).Format(time.DateOnly)
	a.searchDirect = !a.searchDirect
	if a.searchDirect {
		query = "is:dm " + query
	}
	var d struct {
		Messages struct {
			Matches []struct {
				TS, Permalink string
				Channel       struct{ ID string }
			}
		}
	}
	if err := a.apiLocked(ctx, "search.messages", object{"query": query, "sort": "timestamp", "sort_dir": "desc", "count": 100}, &d); err != nil {
		return nil, err
	}
	var out []p.Change
	for _, m := range d.Messages.Matches {
		if m.Channel.ID == "" || m.TS == "" {
			continue
		}
		c := p.Change{Conversation: m.Channel.ID, ID: m.TS, Direct: strings.HasPrefix(m.Channel.ID, "D")}
		if link, err := url.Parse(m.Permalink); err == nil {
			if _, err = parseTS(link.Query().Get("thread_ts")); err == nil {
				c.Thread = link.Query().Get("thread_ts")
			}
		}
		out = append(out, c)
	}
	return out, nil
}
