package bridge

import (
	"errors"
	"strings"
	"time"
)

var errQueuedInstructionChanged = errors.New("消息或当前轮次状态已变化，请刷新后重试")

// queuedOwnerInstructions accepts only operator input proven by its ingress.
// Proactive/scheduled messages without IM-command provenance are not eligible.
func queuedOwnerInstructions(item *InboxItem) []UserInstruction {
	if item.ConsoleOrigin && len(item.AllMessages()) == 0 {
		for _, instruction := range item.Instructions {
			if !instruction.OwnerAuthored {
				return nil
			}
		}
		return item.Instructions
	}
	command := item.OwnerCommand
	messages := item.AllMessages()
	if command == nil || command.MessageID == "" || strings.TrimSpace(command.Content) == "" ||
		len(messages) != 1 || len(item.Instructions) != 0 ||
		!strings.HasPrefix(messages[0].ID, "proactive-") ||
		messages[0].Content != withCCStandDingTalkCommandSource(command.Content) {
		return nil
	}
	return []UserInstruction{{At: item.CreatedAt, Content: messages[0].Content, OwnerAuthored: true}}
}

// SteerQueuedConsoleInstruction transfers a queued owner input to the exact
// active Proxy round selected in the console. The source's retirement and the
// destination's revision change commit together, before interrupting the turn.
func (e *Engine) SteerQueuedConsoleInstruction(itemID, targetID string) error {
	source := e.store.ItemSnapshot(itemID)
	if source == nil || targetID == "" || itemID == targetID {
		return errQueuedInstructionChanged
	}
	sub, ok := e.subscriptionForItem(source)
	if !ok {
		return errQueuedInstructionChanged
	}
	w := e.workerFor(sub)
	w.mu.Lock()
	// A retry after a lost HTTP response must not inject or interrupt twice.
	source = e.store.ItemSnapshot(itemID)
	if source != nil && source.SteeredTo == targetID {
		w.mu.Unlock()
		return nil
	}
	if w.running[itemID] || w.activeProxy != targetID || !w.running[targetID] {
		w.mu.Unlock()
		return errQueuedInstructionChanged
	}
	var changed bool
	updated, _, err := e.store.MutateItemAndRelated(itemID, []string{targetID}, nil, func(queued *InboxItem, related map[string]*InboxItem) bool {
		target := related[targetID]
		instructions := queuedOwnerInstructions(queued)
		if queued.Status != StatusQueued || len(instructions) == 0 || queued.Direct || queued.UserInterrupted ||
			queued.SteeredTo != "" ||
			queued.DeliveredInstrCount != 0 || len(queued.Events) != 0 || queued.ActionPlan != nil ||
			target == nil || target.SubscriptionID != queued.SubscriptionID || !sameStandChat(queued, target) || target.Status != StatusProcessing ||
			target.UserInterrupted || !canAdoptPendingInputs(target) {
			return false
		}
		now := time.Now()
		target.Instructions = append(target.Instructions, instructions...)
		for _, instruction := range instructions {
			appendEventRecord(target, EventRecord{At: now, Role: "user", Type: "text", Content: "[引导] " + instruction.Content})
		}
		target.Revision = target.CurrentRevision() + 1
		target.UpdatedAt = now
		queued.Status = StatusSuperseded
		queued.SteeredTo = targetID
		queued.Revision = queued.CurrentRevision() + 1
		queued.UpdatedAt = now
		changed = true
		return false
	})
	w.mu.Unlock()
	if err != nil {
		return err
	}
	if !changed {
		return errQueuedInstructionChanged
	}
	// endRound skips the retired source in its existing FIFO waiting queue.
	e.emit("inbox_updated", updated)
	e.emit("inbox_updated", e.store.ItemSnapshot(targetID))
	e.interruptTurnForItem(sub.ID, "proxy", targetID)
	return nil
}
