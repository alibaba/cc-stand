package bridge

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	routeTextLimit     = 4000
	routeHistoryWindow = 5 * time.Minute
	routeHistoryCount  = 10
)

type materialRef struct {
	ID, Hash string
	Limit    int
}

func routingFingerprint(data any) string {
	raw, _ := json.Marshal(data)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// Keep only message references and the exact original truncation limits.
// The current message and quoted text share the same budget as all context.
func newMatchEvent(m platformapi.Message, verified bool) (MatchEvent, int) {
	ev := MatchEvent{Kind: "conversation.message", Mentioned: verified, Text: truncatePromptRunes(m.Content, routeTextLimit)}
	left := routeTextLimit - utf8.RuneCountInString(ev.Text)
	if m.QuotedMessage != nil {
		ev.Quote = truncatePromptRunes(m.QuotedMessage.Content, left)
		left -= utf8.RuneCountInString(ev.Quote)
	}
	return ev, left
}

func (e *Engine) activeRouteInputs(sub dingconfig.SubscriptionConfig) []string {
	e.mu.Lock()
	w := e.workers[processingKey(sub)]
	e.mu.Unlock()
	if w == nil {
		return nil
	}
	w.mu.Lock()
	id := w.activeProxy
	if id == "" {
		for running := range w.running {
			id = running
			break
		}
	}
	w.mu.Unlock()
	if id == "" {
		return nil
	}
	item := e.store.ItemSnapshot(id)
	if item == nil || item.CCID != sub.CCID || item.ConsoleOrigin || item.ParentID != "" || item.UserInterrupted || len(item.TriggeredMessageIDs) == 0 {
		return nil
	}
	ids := item.TriggeredMessageIDs
	return appendUniqueStrings(nil, ids[0], ids[len(ids)-1])
}

func sameRouteSource(a, b platformapi.Message) bool {
	return a.Platform == b.Platform && a.Profile == b.Profile && a.ConversationID == b.ConversationID
}

// A DWS history page can be stored before ingestion adds the platform tag.
// Only restore the default DWS instance on a copy from the bound conversation.
// In particular an empty primary profile must never be replaced by a selector.
func normalizeRoutePlatform(sub dingconfig.SubscriptionConfig, msg platformapi.Message) platformapi.Message {
	if msg.Platform != "" || sub.Platform != "dingtalkdws" || msg.ConversationID == "" {
		return msg
	}
	conversation := sub.Source.ConversationID
	if conversation == "" && sub.Source.Type == "group" {
		conversation = sub.Source.Target
	}
	if msg.ConversationID == conversation {
		msg.Platform = sub.Platform
	}
	return msg
}

// A platform quote can be just an excerpt. Verify it against the local
// original without ever expanding it to the rest of the quoted message.
func routeQuoteMatches(current, original platformapi.Message) bool {
	q := current.QuotedMessage
	return q != nil && q.ID != "" && q.ID == original.ID && q.ID != current.ID &&
		q.Content != "" && strings.Contains(original.Content, q.Content) && sameRouteSource(current, original)
}

// Use the sequence assigned at ingestion as a tie-breaker. A later message
// with an earlier server timestamp is not history for the event being judged.
// The archive is unbounded: read the quote and active inputs by ID, and stop
// after the newest eligible messages in the window.
func (s *Store) routingHistory(sub dingconfig.SubscriptionConfig, current platformapi.Message, active []string, includeHistory bool) ([]platformapi.Message, platformapi.Message, error) {
	type position struct {
		msg platformapi.Message
		seq int64
	}
	ctx := context.Background()
	floor := s.SubscriptionCleanupCutoff(sub.ID)
	var candidates []position
	var quote platformapi.Message
	err := s.archiveRead(ctx, []string{sub.ID}, func(tx *sql.Tx, refs []archiveRef) error {
		p, err := readProgress(ctx, tx, refs[0])
		if err != nil {
			return err
		}
		find := func(id string) (position, error) {
			var raw []byte
			var r position
			err := tx.QueryRowContext(ctx, "SELECT seq,payload FROM messages WHERE stream_id=? AND message_id=?", p.id, id).Scan(&r.seq, &raw)
			if errors.Is(err, sql.ErrNoRows) {
				return r, nil
			}
			if err == nil {
				r.msg, err = decodeArchiveMessage(raw)
			}
			return r, err
		}
		now, err := find(current.ID)
		if err != nil || now.seq == 0 {
			return err
		}
		eligible := func(r *position) bool {
			r.msg = normalizeRoutePlatform(sub, r.msg)
			stamp := r.msg.CreateTimeUnixMilli
			return r.seq > 0 && r.seq < now.seq && r.msg.Content != "" && sameRouteSource(current, r.msg) &&
				(current.CreateTimeUnixMilli <= 0 || stamp <= current.CreateTimeUnixMilli) && cleanupMessageAllowed(floor, r.msg)
		}
		quoted := ""
		if current.QuotedMessage != nil && current.QuotedMessage.ID != "" {
			quoted = current.QuotedMessage.ID
			r, err := find(quoted)
			if err != nil {
				return err
			}
			if eligible(&r) && routeQuoteMatches(current, r.msg) {
				quote = r.msg
			}
		}
		if !includeHistory {
			return nil
		}
		for _, id := range active {
			if id == quoted {
				continue
			}
			r, err := find(id)
			if err != nil {
				return err
			}
			if eligible(&r) && r.msg.CreateTimeUnixMilli > 0 {
				candidates = append(candidates, r)
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT seq,payload FROM messages WHERE stream_id=? AND sent_ms>=? AND sent_ms<=? AND seq<?
 ORDER BY sent_ms DESC,seq DESC`, p.id, current.CreateTimeUnixMilli-routeHistoryWindow.Milliseconds(), current.CreateTimeUnixMilli, now.seq)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for count := 0; count < routeHistoryCount && rows.Next(); {
			var raw []byte
			var r position
			if err := rows.Scan(&r.seq, &raw); err != nil {
				return err
			}
			if r.msg, err = decodeArchiveMessage(raw); err != nil {
				return err
			}
			if r.msg.ID == quoted || slices.Contains(active, r.msg.ID) || !eligible(&r) || r.msg.CreateTimeUnixMilli <= 0 {
				continue
			}
			candidates = append(candidates, r)
			count++
		}
		return rows.Err()
	})
	if err != nil {
		return nil, platformapi.Message{}, err
	}
	slices.SortFunc(candidates, func(a, b position) int {
		return cmp.Or(cmp.Compare(a.msg.CreateTimeUnixMilli, b.msg.CreateTimeUnixMilli), cmp.Compare(a.seq, b.seq))
	})
	history := make([]platformapi.Message, 0, len(candidates))
	for _, r := range candidates {
		history = append(history, r.msg)
	}
	return history, quote, nil
}

// Hash the source and originals alongside the exact projection. A later
// replacement with the same truncated prefix must not pass revalidation.
func routeEventProjection(msg, quote platformapi.Message, verified bool) (MatchEvent, int, string) {
	if quote.ID == "" {
		msg.QuotedMessage = nil
	}
	event, left := newMatchEvent(msg, verified)
	hash := routingFingerprint([]any{msg.Platform, msg.Profile, msg.ConversationID, msg.Content, event, quote.ID, quote.Content})
	return event, left, hash
}

func (e *Engine) freezeContext(r *routeRecord, msg platformapi.Message, sub dingconfig.SubscriptionConfig) error {
	msg = normalizeRoutePlatform(sub, msg)
	includeHistory := r.Stage == "evaluating" && msg.CreateTimeUnixMilli > 0
	var active []string
	if includeHistory {
		active = e.activeRouteInputs(sub)
	}
	var history []platformapi.Message
	var quote platformapi.Message
	if includeHistory || msg.QuotedMessage != nil && !r.Skip {
		var err error
		if history, quote, err = e.store.routingHistory(sub, msg, active, includeHistory); err != nil {
			return fmt.Errorf("read routing history: %w", err)
		}
	}
	_, left, hash := routeEventProjection(msg, quote, r.Verified)
	r.Hash, r.QuoteID = hash, quote.ID
	if !includeHistory || left <= 0 {
		return nil
	}
	selected := map[string]materialRef{}
	// Spend the budget on the current task first, then on the most recent
	// ordinary messages. Reconstruct chronological order after selection.
	take := func(m platformapi.Message) bool {
		if left <= 0 || !e.store.SubscriptionCleanupAllowsMessage(sub.ID, m) {
			return false
		}
		content := truncatePromptRunes(m.Content, left)
		size := utf8.RuneCountInString(content)
		selected[m.ID] = materialRef{ID: m.ID, Hash: routingFingerprint(content), Limit: size}
		left -= size
		return true
	}
	for _, m := range history {
		if slices.Contains(active, m.ID) {
			take(m)
		}
	}
	count := 0
	for i := len(history) - 1; i >= 0 && left > 0 && count < routeHistoryCount; i-- {
		m := history[i]
		if _, ok := selected[m.ID]; !ok && take(m) {
			count++
		}
	}
	for _, m := range history {
		if h, ok := selected[m.ID]; ok {
			r.Material = append(r.Material, h)
			if slices.Contains(active, m.ID) {
				r.Active = append(r.Active, fmt.Sprintf("h%d", len(r.Material)))
			}
		}
	}
	return nil
}

type routeProjection struct {
	message platformapi.Message
	event   MatchEvent
	problem string
	// err：这次没能读出归档，不代表消息不在。
	err              error
	restoredPlatform bool
}

// Revalidate only the frozen inputs. Never re-sample history on retry.
func (e *Engine) readRouteInput(r routeRecord) routeProjection {
	sub, ok := e.rawSubscription(r.SubID)
	if !ok || sub.ID != r.SubID || r.Source != "" && subscriptionRoutingIdentity(sub) != r.Source {
		return routeProjection{problem: "stale"}
	}
	ids := []string{r.MessageID, r.QuoteID}
	for _, h := range r.Material {
		ids = append(ids, h.ID)
	}
	msgs, err := e.store.storedMessages(context.Background(), r.SubID, ids, false)
	if err != nil {
		return routeProjection{problem: "input_unavailable", err: err}
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		m, found := msgs[id]
		if !found {
			return routeProjection{problem: "input_unavailable"}
		}
		if !e.store.SubscriptionCleanupAllowsMessage(r.SubID, m) {
			return routeProjection{problem: "stale"}
		}
	}
	original := msgs[r.MessageID]
	msg := normalizeRoutePlatform(sub, original)
	quote := normalizeRoutePlatform(sub, msgs[r.QuoteID])
	if r.QuoteID != "" && !routeQuoteMatches(msg, quote) {
		return routeProjection{problem: "input_changed"}
	}
	event, _, hash := routeEventProjection(msg, quote, r.Verified)
	if msg.ID == "" || hash != r.Hash || msg.Platform != "" && msg.Platform != sub.Platform {
		return routeProjection{problem: "input_changed"}
	}
	// A takeover retains its existing full conversation. A stacked CC only
	// gets the verified excerpt, limited to the same material as the router.
	if !r.Main {
		if event.Quote == "" {
			msg.QuotedMessage = nil
		} else {
			q := *msg.QuotedMessage
			q.Content = event.Quote
			msg.QuotedMessage = &q
		}
	}
	for i, h := range r.Material {
		m := normalizeRoutePlatform(sub, msgs[h.ID])
		t := truncatePromptRunes(m.Content, h.Limit)
		if !sameRouteSource(msg, m) || routingFingerprint(t) != h.Hash {
			return routeProjection{problem: "input_changed"}
		}
		event.Context = append(event.Context, ContextItem{Ref: fmt.Sprintf("h%d", i+1), Text: t})
	}
	return routeProjection{message: msg, event: event, restoredPlatform: msg.Platform != original.Platform}
}
