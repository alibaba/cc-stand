package larkcli

import (
	"context"
	"slices"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

const clockSkew = 5 * time.Minute

// The list endpoint marks recalled and edited messages itself, so an absent
// message is never read as a recalled one.
func recheckDone(r p.ReadRequest, oldest int64, pages int) bool {
	if oldest > r.From.UnixMilli() {
		return false
	}
	return r.RecheckFrom.IsZero() || oldest <= r.RecheckFrom.UnixMilli() || pages >= 4
}

// Every thread costs at least one CLI process. A bounded read takes threads
// found in this pass first and then continues the durable queue.
func threadQueue(r p.ReadRequest, threads map[string]string, recheck bool) []string {
	var queue []string
	for id := range threads {
		if !slices.Contains(r.Threads, id) {
			queue = append(queue, id)
		}
	}
	slices.SortFunc(queue, func(a, b string) int { return strings.Compare(threads[b], threads[a]) })
	for _, id := range r.Threads {
		if _, ok := threads[id]; ok && !slices.Contains(queue, id) {
			queue = append(queue, id)
		}
	}
	if recheck && r.ThreadLimit != 0 {
		queue = queue[:min(len(queue), max(0, r.ThreadLimit))]
	}
	return queue
}

// Each request starts a lark-cli process, so the budget guards this computer
// more than Lark's own limits.
func (a *Adapter) Allowance(kind string) int {
	return map[string]int{p.HistoryRequests: 30, p.ThreadRequests: 20, p.ChangeRequests: 12}[kind]
}
func (a *Adapter) Spent(kind string) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.spent[kind]
}
func (a *Adapter) RetryAt(string) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.historyRetry
}

// spend is called with mu held.
func (a *Adapter) spend(args []string) {
	kind := ""
	line := strings.Join(args[:min(len(args), 3)], " ")
	switch {
	case strings.HasPrefix(line, "im +threads-messages-list"), strings.HasSuffix(line, "/im/v1/messages") && strings.Contains(strings.Join(args, " "), `"container_id_type":"thread"`):
		kind = p.ThreadRequests
	case strings.HasPrefix(line, "im +chat-list"):
		kind = p.ChangeRequests
	case strings.HasSuffix(line, "/im/v1/messages"):
		kind = p.HistoryRequests
	default:
		return
	}
	if a.spent == nil {
		a.spent = map[string]int64{}
	}
	a.spent[kind]++
}

// Changes compares the first page of the directory, which Lark orders by
// activity, with the previous one. A conversation that overtook another has
// news. The first in the list may have news without moving.
func (a *Adapter) Changes(ctx context.Context) ([]p.Change, error) {
	a.mu.Lock()
	profile, previous := a.active, a.order
	a.mu.Unlock()
	if profile == "" {
		return nil, cli.Reject()
	}
	var page struct {
		Chats []struct {
			ID   string `json:"chat_id"`
			Mode string `json:"chat_mode"`
		}
	}
	if err := a.call(ctx, profile, "", &page, "im", "+chat-list", "--as", "user", "--types", "group,p2p", "--page-size", "100", "--sort", "active_time"); err != nil {
		return nil, err
	}
	var order []string
	direct := map[string]bool{}
	for _, c := range page.Chats {
		order = append(order, c.ID)
		direct[c.ID] = c.Mode == "p2p"
	}
	a.mu.Lock()
	a.order = order
	a.mu.Unlock()
	var out []p.Change
	for _, id := range overtaking(previous, order) {
		out = append(out, p.Change{Conversation: id, Direct: direct[id]})
	}
	return out, nil
}

// overtaking returns the shortest head of now after which the old order holds.
func overtaking(before, now []string) []string {
	if len(before) == 0 || len(now) == 0 {
		return nil
	}
	rank := map[string]int{}
	for i, id := range before {
		rank[id] = i
	}
	head, last := 0, len(before)
	for i := len(now) - 1; i >= 0; i-- {
		at, known := rank[now[i]]
		if !known && i >= len(before) {
			continue // Entered at the tail because the page has a fixed size.
		}
		if !known || at > last {
			head = i + 1
			break
		}
		last = at
	}
	return now[:max(head, 1)]
}
