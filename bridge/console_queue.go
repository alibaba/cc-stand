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

// 调整方向复核提交时选中的在办任务。普通规则轮次可以没有绑定版本，
// 但目标仍必须属于同一条 CC。同一把 Store 锁内读取当前 CC，避免改绑后插入旧指令。
func (s *Store) canSteerConsoleLocked(queued, target *InboxItem) bool {
	if target.Continuation != nil || target.UIActor != "" || !sameStandChat(queued, target) || itemLane(queued) != itemLane(target) {
		return false
	}
	if !queued.ConsoleOrigin || queued.CCVersion == "" {
		return true
	}
	if s.db == nil || queued.ConsoleTargetTaskID != target.ID ||
		queued.CCID != target.CCID || queued.StandID != target.StandID {
		return false
	}
	rule, found, err := getCCTx(s.db.db, queued.CCID)
	return err == nil && found && compatibleTarget(queued, rule) && compatibleTarget(target, rule)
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
	if source == nil || w.running[itemID] || w.activeProxy != targetID || !w.running[targetID] {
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
			target == nil || target.SubscriptionID != queued.SubscriptionID || target.Status != StatusProcessing ||
			target.UserInterrupted || !canAdoptPendingInputs(target) || !e.store.canSteerConsoleLocked(queued, target) {
			return false
		}
		now := time.Now()
		start := len(target.Instructions)
		target.Instructions = append(target.Instructions, instructions...)
		if len(queued.ConsoleContext) > 0 {
			target.Instructions[start].ConsoleContext = append([]string(nil), queued.ConsoleContext...)
		}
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
	// 等待已登记的工具回执时沿用现有的延后中断约束。
	_, _ = e.interruptProxyTurnForReentry(sub.ID, targetID)
	return nil
}
