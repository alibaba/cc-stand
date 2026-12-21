package bridge

import (
	"fmt"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// lockCurrentExecutionProgressRound holds the completion fence from the stale
// check through plan commit and automatic send. If the origin has already
// advanced to a terminal state, the obsolete progress round closes without
// persisting a draft or outbound action.
func (e *Engine) lockCurrentExecutionProgressRound(itemID string) (*InboxItem, func(), bool, error) {
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return nil, nil, false, fmt.Errorf("inbox item %q not found", itemID)
	}
	if _, ok := executionProgressRoundEvent(item); !ok {
		return item, nil, false, nil
	}

	e.executionProgressMu.Lock()
	item = e.store.ItemSnapshot(itemID)
	if item == nil {
		e.executionProgressMu.Unlock()
		return nil, nil, false, fmt.Errorf("inbox item %q not found", itemID)
	}
	if isTerminalStatus(item.Status) || e.executionProgressRoundCurrent(item) {
		return item, e.executionProgressMu.Unlock, false, nil
	}
	updated, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if !isTerminalStatus(i.Status) {
			i.Status = StatusSuperseded
			i.UpdatedAt = time.Now()
		}
	})
	e.executionProgressMu.Unlock()
	if err != nil {
		return nil, nil, false, fmt.Errorf("supersede stale execution progress round: %w", err)
	}
	e.emit("inbox_updated", updated)
	return updated, nil, true, nil
}

func appendPendingEpisodeInputs(item *InboxItem, msgs []platformapi.Message, reactions []TriggerReaction, triggerIDs []string, instr []UserInstruction) {
	if len(item.Messages) == 0 && (item.Message.ID != "" || item.Message.Content != "") {
		item.Messages = []platformapi.Message{item.Message}
	}
	item.Messages = append(item.Messages, msgs...)
	item.TriggerReactions = appendUniqueTriggerReactions(item.TriggerReactions, reactions)
	item.TriggeredMessageIDs = appendUniqueStrings(item.TriggeredMessageIDs, triggerIDs...)
	item.Instructions = append(item.Instructions, instr...)
	item.Revision = item.CurrentRevision() + int64(len(msgs)+len(instr))
	item.UpdatedAt = time.Now()
}

func (w *subWorker) clearPendingEpisodeLocked() {
	w.pendingMsgs = nil
	w.pendingReactions = nil
	for _, id := range w.pendingTriggerIDs {
		delete(w.pendingBindings, id)
	}
	w.pendingTriggerIDs = nil
	w.pendingInstr = nil
	w.hasTrigger = false
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if len(w.pendingExecResults) > 0 {
		w.resetTimerLocked()
	}
}

// adoptPendingForPlanLocked persists pending inputs while the caller holds
// w.mu. Keeping the lock through the subsequent plan CAS orders message ingest
// and plan submission without depending on goroutine completion timing.
func (w *subWorker) adoptPendingForPlanLocked(itemID string) (*InboxItem, bool, error) {
	if item := w.engine.store.Item(itemID); item != nil && blocksAutomaticInput(item) {
		return item, false, nil
	}
	w.dropInvalidRoutesLocked()
	if w.pendingReactionAdds > 0 {
		return w.engine.store.Item(itemID), false, nil
	}
	if len(w.pendingMsgs) == 0 && len(w.pendingReactions) == 0 && len(w.pendingInstr) == 0 {
		return w.engine.store.Item(itemID), false, nil
	}
	for _, id := range w.pendingTriggerIDs {
		if target, ok := w.pendingBindings[id]; ok {
			current := w.engine.store.ItemSnapshot(itemID)
			_, found := w.engine.liveCandidate(semanticRule{target.CCID, target.Version}, w.subID)
			if current == nil || current.CCID != target.CCID || !found || current.CCVersion != "" && current.CCVersion != target.Version {
				return current, false, nil
			}
		}
	}
	msgs := append([]platformapi.Message(nil), w.pendingMsgs...)
	reactions := append([]TriggerReaction(nil), w.pendingReactions...)
	triggerIDs := append([]string(nil), w.pendingTriggerIDs...)
	instr := append([]UserInstruction(nil), w.pendingInstr...)
	adopted := false
	item, err := w.engine.store.MutateItem(itemID, func(i *InboxItem) {
		if !canAdoptPendingInputs(i) {
			return
		}
		w.bindPendingLocked(i, triggerIDs)
		appendPendingEpisodeInputs(i, msgs, reactions, triggerIDs, instr)
		adopted = true
	})
	if err != nil {
		return nil, false, fmt.Errorf("adopt pending inputs before turn commit: %w", err)
	}
	if adopted {
		w.clearPendingEpisodeLocked()
		// 领养的消息已经落到这个轮次上：结束它们在事件收件箱里的事件。
		w.settleRoundInputs(msgs, item)
	}
	return item, adopted, nil
}

func canAdoptPendingInputs(item *InboxItem) bool {
	if item == nil || item.UserInterrupted || isTerminalStatus(item.Status) {
		return false
	}
	return item.ActionPlan == nil || replaceableContinuedActionPlan(item)
}

func turnMessages(item *InboxItem) []TurnMessage {
	if item == nil {
		return nil
	}
	refs := make(map[string]string)
	var result []TurnMessage
	for _, message := range item.AllMessages() {
		key := strings.TrimSpace(message.SenderOpenID)
		if key == "" {
			key = strings.TrimSpace(message.SenderUserID)
		}
		if key == "" {
			key = "name:" + strings.TrimSpace(message.Sender)
		}
		ref := refs[key]
		if ref == "" {
			ref = fmt.Sprintf("sender-%d", len(refs)+1)
			refs[key] = ref
		}
		result = append(result, TurnMessage{
			MessageID: message.ID,
			SenderRef: ref,
			Sender:    message.Sender,
			Content:   message.Content,
		})
	}
	return result
}
