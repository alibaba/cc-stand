package bridge

// Terminal inbox eviction (issue #688576).
//
// State.Inbox used to keep every round resident in memory forever: loadState
// decodes all SQLite inbox rows at startup and no path ever removed terminal
// rounds (sent / ignored / superseded), so RSS grew unboundedly with
// conversation volume until OOM on high-subscription instances.
//
// Eviction drops only the in-memory copy of terminal rounds whose last
// activity is older than runtime.inbox_terminal_retention (default 7 days).
// The SQLite row is untouched and stays the durable archive:
//
//   - Item / ItemSnapshot read evicted rounds back on demand.
//   - Mutate* paths rehydrate the round into memory before mutating it.
//   - ListInboxIncludingArchived merges memory and archive for the console.
//   - writeFullStateTx upserts resident rows and never deletes inbox rows, so
//     a full-state save cannot drop archived rounds.
//
// Eviction verifies each candidate row exists in SQLite before dropping the
// in-memory copy; a round without a durable row is fail-closed kept.

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"
)

// inboxEvictionInterval throttles periodic eviction in the daemon loop. The
// candidate set only grows when rounds turn terminal, so an hourly pass is
// ample; startup runs its own pass.
const inboxEvictionInterval = time.Hour

// inboxTerminalActivityAt returns the newest known activity timestamp of a
// round. Eviction eligibility is based on this "account age": a terminal round
// is only evicted once nothing has touched it for the whole retention window.
func inboxTerminalActivityAt(item *InboxItem) time.Time {
	latest := item.CreatedAt
	if item.UpdatedAt.After(latest) {
		latest = item.UpdatedAt
	}
	if item.SentAt != nil && item.SentAt.After(latest) {
		latest = *item.SentAt
	}
	if item.ReactionSentAt != nil && item.ReactionSentAt.After(latest) {
		latest = *item.ReactionSentAt
	}
	return latest
}

// EvictTerminalInbox removes terminal rounds (sent / ignored / superseded)
// whose last activity is strictly before cutoff from the in-memory
// State.Inbox and its derived message index. It never touches SQLite: the
// rows remain the durable archive and are read back on demand. Candidates
// without a durable row are kept in memory (fail-closed), so eviction can
// never lose data. Returns the number of evicted rounds.
func (s *Store) EvictTerminalInbox(cutoff time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, ErrStoreClosed
	}
	candidates := make([]string, 0, 64)
	for id, item := range s.state.Inbox {
		if item == nil || !isTerminalStatus(item.Status) {
			continue
		}
		if inboxTerminalActivityAt(item).Before(cutoff) {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	persisted, err := s.db.inboxRowsExist(candidates)
	if err != nil {
		return 0, fmt.Errorf("bridge: verify evictable inbox rows: %w", err)
	}
	evicted := 0
	for _, id := range candidates {
		if !persisted[id] {
			slog.Warn("inbox eviction skipped unpersisted terminal round", "item", id)
			continue
		}
		if s.inboxSummaries != nil {
			s.inboxSummaries[id] = summarizeInboxItem(s.state.Inbox[id])
		}
		delete(s.state.Inbox, id)
		s.noteResidentItemLocked(id, nil, 0)
		evicted++
	}
	if evicted > 0 && s.readStats != nil {
		s.readStats.evictions += int64(evicted)
	}
	return evicted, nil
}

// readArchivedItemLocked reads back a round that was evicted from memory.
// Callers must hold s.mu. Returns (nil, nil) when the row does not exist.
func (s *Store) readArchivedItemLocked(id string) (*InboxItem, error) {
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	return s.db.loadInboxItem(id)
}

// rehydrateItemLocked returns the resident round for id, reading an archived
// row back into State.Inbox (and the message index) when necessary so mutation
// paths can operate on evicted rounds transparently. Callers must hold s.mu.
// Returns (nil, nil) when the round is unknown to both memory and archive.
func (s *Store) rehydrateItemLocked(id string) (*InboxItem, error) {
	if item := s.state.Inbox[id]; item != nil {
		return item, nil
	}
	item, err := s.readArchivedItemLocked(id)
	if err != nil || item == nil {
		return nil, err
	}
	s.state.Inbox[id] = item
	delete(s.inboxSummaries, id)
	s.noteResidentItemLocked(id, item, 0)
	if s.readStats != nil {
		s.readStats.rehydrations++
	}
	return item, nil
}

// ListInboxIncludingArchived returns every round: resident in-memory items
// plus archived (evicted) rows read back from SQLite, sorted by CreatedAt
// desc. Memory is authoritative for resident rounds. The archived copies are
// transient request-scoped decodes; they are never aliased into State, so
// steady-state memory stays bounded by the retention window.
func (s *Store) ListInboxIncludingArchived() []*InboxItem {
	return s.ListInboxIncludingArchivedFor(InboxReadPurposeUnspecified)
}

// ListInboxIncludingArchivedFor is ListInboxIncludingArchived with a
// read-purpose tag for residency observability.
func (s *Store) ListInboxIncludingArchivedFor(purpose string) []*InboxItem {
	return s.listInboxMerged("", purpose)
}

// ListInboxForSubscriptionIncludingArchived is the subscription-filtered
// variant of ListInboxIncludingArchived.
func (s *Store) ListInboxForSubscriptionIncludingArchived(subID string) []*InboxItem {
	return s.ListInboxForSubscriptionIncludingArchivedFor(subID, InboxReadPurposeUnspecified)
}

// ListInboxForSubscriptionIncludingArchivedFor is the purpose-tagged variant
// of ListInboxForSubscriptionIncludingArchived.
func (s *Store) ListInboxForSubscriptionIncludingArchivedFor(subID, purpose string) []*InboxItem {
	return s.listInboxMerged(subID, purpose)
}

// listInboxMerged never holds the mutation lock while querying or decoding the
// archive. Resident state captured afterwards wins over the older read snapshot.
func (s *Store) listInboxMerged(subID, purpose string) []*InboxItem {
	items, err := s.listInboxMergedContext(context.Background(), subID, purpose)
	if err != nil {
		slog.Warn("merged inbox listing fell back to resident rounds", "error", err)
		if subID != "" {
			return s.ListInboxForSubscriptionFor(subID, purpose)
		}
		return s.ListInboxFor(purpose)
	}
	return items
}

func (s *Store) listInboxMergedContext(ctx context.Context, subID, purpose string) ([]*InboxItem, error) {
	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	db := s.db
	s.mu.Unlock()
	merged := map[string]*InboxItem{}
	if db != nil {
		archived, err := db.loadInboxItemsContext(ctx, subID)
		if err != nil {
			return nil, err
		} else {
			merged = archived
		}
	}
	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	for id, item := range s.state.Inbox {
		if item == nil {
			continue
		}
		if subID != "" && item.SubscriptionID != subID {
			// A concurrent migration can move a formerly matching archive row.
			delete(merged, id)
			continue
		}
		cp := *item
		merged[id] = &cp
	}
	items := make([]*InboxItem, 0, len(merged))
	for _, item := range merged {
		if subID != "" && item.SubscriptionID != subID {
			continue
		}
		items = append(items, item)
	}
	s.countListReadLocked(purpose, items)
	s.mu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// EvictArchivedInbox evicts terminal rounds older than the configured
// runtime.inbox_terminal_retention window from memory. It is the Engine-level
// entry point used at startup and from the daemon loop. A non-positive
// retention (explicit negative config, or defaults not applied) disables
// eviction. Returns the number of evicted rounds.
func (e *Engine) EvictArchivedInbox(now time.Time) int {
	retention := e.runtimeConfigSnapshot().InboxTerminalRetention
	if retention <= 0 {
		return 0
	}
	evicted, err := e.store.EvictTerminalInbox(now.Add(-retention))
	if err != nil {
		slog.Error("evict terminal inbox rounds failed", "error", err)
		return 0
	}
	if evicted > 0 {
		slog.Info("evicted terminal inbox rounds from memory",
			"count", evicted, "retention", retention.String())
	}
	return evicted
}
