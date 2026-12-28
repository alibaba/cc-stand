package bridge

import (
	"slices"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// Use message identity for deduplication, even when two messages have the
// same text. The proxy sees only the selected text on the relevant turn.
type routeBackground struct {
	MessageID string `json:"message_id"`
	TriggerID string `json:"trigger_id"`
	Text      string `json:"text"`
}

func (item *InboxItem) routeBackgroundTexts(msgs []platformapi.Message) []string {
	var texts []string
	for _, b := range item.RoutedContext {
		if slices.ContainsFunc(msgs, func(m platformapi.Message) bool { return m.ID == b.TriggerID }) {
			texts = append(texts, b.Text)
		}
	}
	return texts
}

type routeBinding struct {
	ID, CCID, StandID, Version string
	Context                    []routeBackground
	At                         time.Time
}

// blocksAutomaticInput：轮次只处理交给它的那一件事，不并入对话的新消息。
// 点名交办、接力，以及没有经过匹配的叠加 CC 轮次都是这样。
func blocksAutomaticInput(item *InboxItem) bool {
	return item != nil && (item.UIActor != "" || item.Continuation != nil || (item.ConsoleOrigin && item.CCVersion != "") || item.CCStacked && !routedConversation(item))
}

func routedConversation(item *InboxItem) bool {
	return item != nil && item.Continuation == nil && item.CCStacked && len(item.RouteIDs) > 0 && item.ParentID == "" && item.ChatSession == "" && !item.ConsoleOrigin
}

func (w *subWorker) canMergeRoutesLocked(id string) bool {
	if id == "" || len(w.pendingTriggerIDs) == 0 {
		return false
	}
	item := w.engine.store.ItemSnapshot(id)
	if !routedConversation(item) || !canAdoptPendingInputs(item) {
		return false
	}
	next, ok := w.pendingBindings[w.pendingTriggerIDs[0]]
	return ok && item.CCID == next.CCID && item.CCVersion == next.Version
}

// Both opening a round and adopting a delta call this under the worker lock.
// Only trigger IDs can be consumed or targeted. Background IDs stay internal.
func (w *subWorker) bindPendingLocked(item *InboxItem, ids []string) {
	isTrigger := func(b routeBackground) bool {
		return slices.Contains(item.TriggeredMessageIDs, b.MessageID) || slices.Contains(ids, b.MessageID)
	}
	item.RoutedContext = slices.DeleteFunc(item.RoutedContext, isTrigger)
	for _, id := range ids {
		b, ok := w.pendingBindings[id]
		if !ok {
			continue
		}
		if item.CCVersion != "" && item.CCVersion != b.Version {
			item.CCVersion = "conflicting-bindings"
			continue
		}
		item.CCID, item.StandID, item.CCVersion = b.CCID, b.StandID, b.Version
		item.CCStacked = w.lane != ""
		item.RouteIDs = appendUniqueStrings(item.RouteIDs, b.ID)
		for _, h := range b.Context {
			if !isTrigger(h) && !slices.ContainsFunc(item.RoutedContext, func(old routeBackground) bool { return h.MessageID == old.MessageID }) {
				item.RoutedContext = append(item.RoutedContext, h)
			}
		}
	}
}

// Remove only the invalidated inputs. Independent routes, pending execution
// results, owner instructions and the plain conversation timer must survive.
func (w *subWorker) dropInvalidRoutesLocked() {
	if len(w.pendingBindings) == 0 {
		return
	}
	w.pendingTriggerIDs = slices.DeleteFunc(w.pendingTriggerIDs, func(id string) bool {
		b, ok := w.pendingBindings[id]
		if !ok {
			return false
		}
		if _, valid := w.engine.liveCandidate(semanticRule{b.CCID, b.Version}, w.subID); valid {
			return false
		}
		delete(w.pendingBindings, id)
		w.pendingMsgs = slices.DeleteFunc(w.pendingMsgs, func(m platformapi.Message) bool { return m.ID == id })
		w.pendingReactions = slices.DeleteFunc(w.pendingReactions, func(r TriggerReaction) bool { return r.MessageID == id })
		w.engine.store.cancelRoute(b.ID)
		return true
	})
	w.hasTrigger = len(w.pendingTriggerIDs) > 0
	if !w.hasTrigger && len(w.pendingInstr) == 0 && len(w.pendingExecResults) == 0 && w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
}

func (w *subWorker) settleRoundInputs(msgs []platformapi.Message, item *InboxItem) {
	if w.lane == "" {
		w.engine.settleMessageEvents(w.subID, msgs, item.ID)
	}
	if len(item.RouteIDs) > 0 {
		w.engine.routeChanged(w.subID)
	}
}

func (e *Engine) dropInvalidRoutes() {
	e.mu.Lock()
	workers := make([]*subWorker, 0, len(e.workers))
	for _, w := range e.workers {
		workers = append(workers, w)
	}
	e.mu.Unlock()
	for _, w := range workers {
		w.mu.Lock()
		w.dropInvalidRoutesLocked()
		w.mu.Unlock()
	}
}
