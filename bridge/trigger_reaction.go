package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const triggerReactionCleanupTimeout = 15 * time.Second

type triggerReactionLockEntry struct {
	token chan struct{}
	refs  int
}

type triggerReactionLifecycle struct {
	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	stopping bool
	stopOnce sync.Once
}

func newTriggerReactionLifecycle(parent context.Context) *triggerReactionLifecycle {
	ctx, cancel := context.WithCancel(parent)
	return &triggerReactionLifecycle{ctx: ctx, cancel: cancel}
}

func (l *triggerReactionLifecycle) begin() (context.Context, context.Context, func(), bool) {
	l.mu.Lock()
	if l.stopping {
		l.mu.Unlock()
		return nil, nil, nil, false
	}
	l.wg.Add(1)
	base := l.ctx
	l.mu.Unlock()
	opCtx, cancel := context.WithTimeout(base, triggerReactionCleanupTimeout)
	return opCtx, base, func() {
		cancel()
		l.wg.Done()
	}, true
}

func (l *triggerReactionLifecycle) stop() {
	l.stopOnce.Do(func() {
		l.mu.Lock()
		l.stopping = true
		l.cancel()
		l.mu.Unlock()
		l.wg.Wait()
	})
}

func (e *Engine) startTriggerReactionLifecycle(parent context.Context) *triggerReactionLifecycle {
	lifecycle := newTriggerReactionLifecycle(parent)
	e.triggerReactionLifeMu.Lock()
	previous := e.triggerReactionLife
	e.triggerReactionLife = lifecycle
	e.triggerReactionLifeMu.Unlock()
	if previous != nil {
		previous.stop()
	}
	e.resumePendingTriggerReactionWorkers()
	return lifecycle
}

func (e *Engine) stopTriggerReactionLifecycle(lifecycle *triggerReactionLifecycle) {
	if lifecycle == nil {
		return
	}
	lifecycle.stop()
	e.triggerReactionLifeMu.Lock()
	suspend := false
	if e.triggerReactionLife == lifecycle {
		e.triggerReactionLife = nil
		suspend = true
	}
	e.triggerReactionLifeMu.Unlock()
	if suspend {
		e.suspendPendingTriggerReactionWorkers()
	}
}

func (e *Engine) beginTriggerReactionOperation() (context.Context, context.Context, func(), bool) {
	e.triggerReactionLifeMu.Lock()
	lifecycle := e.triggerReactionLife
	if lifecycle == nil {
		lifecycle = newTriggerReactionLifecycle(context.Background())
		e.triggerReactionLife = lifecycle
	}
	e.triggerReactionLifeMu.Unlock()
	return lifecycle.begin()
}

func (e *Engine) resumePendingTriggerReactionWorkers() {
	e.mu.Lock()
	workers := make([]*subWorker, 0, len(e.workers))
	for _, worker := range e.workers {
		workers = append(workers, worker)
	}
	e.mu.Unlock()
	for _, worker := range workers {
		worker.mu.Lock()
		deferred := worker.deferredReactionAdds
		worker.deferredReactionAdds = nil
		for _, add := range deferred {
			opCtx, lifecycleCtx, finishOperation, active := e.beginTriggerReactionOperation()
			if !active {
				worker.deferredReactionAdds = append(worker.deferredReactionAdds, add)
				continue
			}
			go worker.addTriggerReaction(add.sub, add.msg, opCtx, lifecycleCtx, finishOperation)
		}
		if worker.pendingReactionAdds == 0 && worker.hasTrigger {
			worker.resetTimerLocked()
		}
		worker.mu.Unlock()
	}
}

func (e *Engine) suspendPendingTriggerReactionWorkers() {
	e.mu.Lock()
	workers := make([]*subWorker, 0, len(e.workers))
	for _, worker := range e.workers {
		workers = append(workers, worker)
	}
	e.mu.Unlock()
	for _, worker := range workers {
		worker.mu.Lock()
		if worker.timer != nil {
			worker.timer.Stop()
			worker.timer = nil
		}
		worker.mu.Unlock()
	}
}

// cleanupTriggerReactions removes only reactions recorded by the automatic
// trigger path. Reply delivery is already committed before this best-effort
// cleanup runs, so cleanup failures are persisted and never fail the reply.
func (e *Engine) cleanupTriggerReactions(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID string) {
	e.cleanupTriggerReactionsForItem(ctx, sub, itemID, map[string]bool{})
}

// cleanupIgnoredTriggerReactions closes the automatic acknowledgement
// lifecycle after an item reaches the ignored terminal state. The status is
// persisted before this best-effort side effect, so a DWS failure never
// reopens the item and can be retried during startup recovery.
func (e *Engine) cleanupIgnoredTriggerReactions(ctx context.Context, itemID string) {
	item := e.store.ItemSnapshot(itemID)
	if item == nil || item.Status != StatusIgnored {
		return
	}
	sub, ok := e.subscription(item.SubscriptionID)
	if !ok {
		slog.Warn("ignored trigger reaction cleanup skipped: subscription unavailable",
			"subscription", item.SubscriptionID, "item", item.ID)
		return
	}
	e.cleanupTriggerReactions(ctx, sub, itemID)
}

// emitIgnoredAndCleanupTriggerReactions publishes the ignored event, then
// closes any automatic acknowledgement reaction. Callers persist their
// path-specific terminal state before invoking it.
func (e *Engine) emitIgnoredAndCleanupTriggerReactions(ctx context.Context, itemID string, payload map[string]any) {
	e.emit("inbox_ignored", payload)
	e.cleanupIgnoredTriggerReactions(ctx, itemID)
}

func (e *Engine) cleanupTriggerReactionsForItem(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID string, visited map[string]bool) {
	if itemID == "" || visited[itemID] || ctx.Err() != nil {
		return
	}
	visited[itemID] = true
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return
	}
	adapter := capabilityFor[platformapi.Reactor](e, sub.Platform)
	if adapter == nil {
		for index := range item.TriggerReactions {
			if item.TriggerReactions[index].RemovedAt != nil || item.TriggerReactions[index].ManualOverride {
				continue
			}
			e.recordTriggerReactionCleanup(itemID, index, nil, "platform unavailable")
		}
	} else {
		for index, reaction := range item.TriggerReactions {
			if ctx.Err() != nil {
				return
			}
			if reaction.RemovedAt != nil || reaction.ManualOverride {
				continue
			}
			message := platformapi.Message{
				ID:             reaction.MessageID,
				OpenMessageID:  reaction.OpenMessageID,
				ConversationID: reaction.ConversationID,
			}
			// Use the same platform/account namespace as the original add and
			// any later manual reaction, including actions from another round.
			if original, exists := actionPlanMessages(item, nil)[reaction.MessageID]; exists {
				message.Platform, message.Profile = original.Platform, original.Profile
			} else {
				message.Platform, message.Profile = sub.Platform, item.Source.Profile
			}
			releaseReaction, ok := e.acquireTriggerReaction(ctx, message)
			if !ok {
				return
			}
			current, ok := e.pendingTriggerReaction(itemID, index)
			if !ok {
				releaseReaction()
				continue
			}
			attemptCtx, cancel := context.WithTimeout(ctx, triggerReactionCleanupTimeout)
			err := adapter.RemoveEmoji(attemptCtx, item.Source, message, current.Emoji)
			cancel()
			if err != nil {
				e.recordTriggerReactionCleanup(itemID, index, nil, err.Error())
				releaseReaction()
				slog.Warn("remove trigger reaction failed",
					"subscription", sub.ID,
					"item", itemID,
					"message_id", reaction.MessageID,
					"emoji", current.Emoji,
					"error", err,
				)
				continue
			}
			now := time.Now()
			e.recordTriggerReactionCleanup(itemID, index, &now, "")
			releaseReaction()
		}
	}
	// Detached execution results form a durable lineage back to the trigger
	// round. An execute-only round keeps its reaction; the later callback reply
	// closes that original lifecycle.
	for _, result := range item.ExecResults {
		e.cleanupTriggerReactionsForItem(ctx, sub, result.ItemID, visited)
	}
}

func (e *Engine) pendingTriggerReaction(itemID string, index int) (TriggerReaction, bool) {
	item := e.store.ItemSnapshot(itemID)
	if item == nil || index < 0 || index >= len(item.TriggerReactions) {
		return TriggerReaction{}, false
	}
	reaction := item.TriggerReactions[index]
	return reaction, reaction.RemovedAt == nil && !reaction.ManualOverride
}

func (e *Engine) acquireTriggerReaction(ctx context.Context, message platformapi.Message) (func(), bool) {
	key := platformapi.AccountKey(platformapi.AccountKey(firstNonEmpty(message.Platform, "dingtalkdws"), message.Profile), triggerReactionStateKey(message.ID, message.OpenMessageID, message.ConversationID))
	e.triggerReactionLocksMu.Lock()
	if e.triggerReactionLocks == nil {
		e.triggerReactionLocks = make(map[string]*triggerReactionLockEntry)
	}
	entry := e.triggerReactionLocks[key]
	if entry == nil {
		entry = &triggerReactionLockEntry{token: make(chan struct{}, 1)}
		entry.token <- struct{}{}
		e.triggerReactionLocks[key] = entry
	}
	entry.refs++
	e.triggerReactionLocksMu.Unlock()

	select {
	case <-ctx.Done():
		e.triggerReactionLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(e.triggerReactionLocks, key)
		}
		e.triggerReactionLocksMu.Unlock()
		return nil, false
	case <-entry.token:
		return func() {
			entry.token <- struct{}{}
			e.triggerReactionLocksMu.Lock()
			entry.refs--
			if entry.refs == 0 {
				delete(e.triggerReactionLocks, key)
			}
			e.triggerReactionLocksMu.Unlock()
		}, true
	}
}

func appendUniqueTriggerReactions(dst, src []TriggerReaction) []TriggerReaction {
	for _, candidate := range src {
		found := false
		for _, existing := range dst {
			if existing.MessageID == candidate.MessageID && existing.OpenMessageID == candidate.OpenMessageID && existing.Emoji == candidate.Emoji {
				found = true
				break
			}
		}
		if !found {
			dst = append(dst, candidate)
		}
	}
	return dst
}

// recordExplicitReactionOutcome persists successful explicit reactions and
// transfers ownership of any matching automatic reaction. A later reply must
// not undo that manual choice; an explicit unreact resolves the automatic
// lifecycle without recording a new completion marker.
func (e *Engine) recordExplicitReactionOutcome(itemID string, message platformapi.Message, emoji string, removed bool) error {
	now := time.Now()
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if !removed {
			reactionSentAt := now
			i.ReactionSentAt = &reactionSentAt
			i.UpdatedAt = now
		}
		for index := range i.TriggerReactions {
			reaction := &i.TriggerReactions[index]
			if reaction.Emoji != emoji || !triggerReactionMatchesMessage(*reaction, message) || reaction.RemovedAt != nil {
				continue
			}
			reaction.ManualOverride = true
			reaction.LastError = ""
			if removed {
				reaction.RemovedAt = &now
			}
			i.UpdatedAt = now
		}
	})
	if err != nil {
		slog.Warn("persist explicit reaction outcome failed", "item", itemID, "error", err)
		return fmt.Errorf("persist explicit reaction outcome: %w", err)
	}
	e.emit("inbox_updated", item)
	// A manual action may now target a historical message owned by another
	// round. Release that round's automatic reaction ownership as well, while
	// the caller still holds the message reaction lock. Otherwise a later
	// approval/recovery cleanup could silently undo the user's choice.
	for _, pendingID := range e.store.ReactionPendingItemIDs() {
		if pendingID == itemID {
			continue
		}
		pending := e.store.ItemSnapshot(pendingID)
		if pending == nil || pending.SubscriptionID != item.SubscriptionID {
			continue
		}
		matches := func(reaction TriggerReaction) bool {
			return reaction.RemovedAt == nil && !reaction.ManualOverride && reaction.Emoji == emoji && triggerReactionMatchesMessage(reaction, message)
		}
		found := false
		for _, reaction := range pending.TriggerReactions {
			found = found || matches(reaction)
		}
		if !found {
			continue
		}
		updated, err := e.store.MutateItem(pendingID, func(i *InboxItem) {
			for index := range i.TriggerReactions {
				reaction := &i.TriggerReactions[index]
				if !matches(*reaction) {
					continue
				}
				reaction.ManualOverride = true
				reaction.LastError = ""
				if removed {
					reaction.RemovedAt = &now
				}
				i.UpdatedAt = now
			}
		})
		if err != nil {
			return fmt.Errorf("persist historical reaction override: %w", err)
		}
		e.emit("inbox_updated", updated)
	}
	return nil
}

// finalizeReactionOnly closes a round after an explicit react/react-text was
// the last successful external response. Terminal state is committed before
// automatic trigger-reaction cleanup, so cleanup failures never reopen the
// round and startup recovery can retry them via SentAt.
func (e *Engine) finalizeReactionOnly(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID string) (bool, error) {
	finalized := false
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.Status != StatusProcessing || i.ReactionSentAt == nil {
			return
		}
		sentAt := *i.ReactionSentAt
		i.Status = StatusSent
		i.SentAt = &sentAt
		i.Error = ""
		i.UpdatedAt = time.Now()
		finalized = true
	})
	if err != nil {
		return false, fmt.Errorf("persist reaction-only terminal state: %w", err)
	}
	if !finalized {
		return false, nil
	}
	e.emit("inbox_updated", item)
	cleanupCtx, cancel := context.WithTimeout(ctx, triggerReactionCleanupTimeout)
	defer cancel()
	e.cleanupTriggerReactions(cleanupCtx, sub, itemID)
	return true, nil
}

func triggerReactionMatchesMessage(reaction TriggerReaction, message platformapi.Message) bool {
	if reaction.OpenMessageID != "" && message.OpenMessageID != "" {
		return reaction.OpenMessageID == message.OpenMessageID
	}
	return reaction.MessageID != "" && reaction.MessageID == message.ID
}

func (e *Engine) recordTriggerReactionCleanup(itemID string, index int, removedAt *time.Time, lastError string) {
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if index < 0 || index >= len(i.TriggerReactions) || i.TriggerReactions[index].RemovedAt != nil {
			return
		}
		reaction := &i.TriggerReactions[index]
		reaction.RemoveAttempts++
		reaction.LastError = lastError
		if removedAt != nil {
			reaction.RemovedAt = removedAt
		}
		i.UpdatedAt = time.Now()
	})
	if err != nil {
		slog.Warn("persist trigger reaction cleanup state failed", "item", itemID, "error", err)
		return
	}
	e.emit("inbox_updated", item)
}
