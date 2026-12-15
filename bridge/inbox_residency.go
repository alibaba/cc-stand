package bridge

// Inbox residency: startup load narrowing (L1b).
//
// loadState decodes every archived row but only keeps a round fully
// resident when the residency rules require it; everything else is reduced
// to a small inboxSummary and its body stays in SQLite, read back on demand
// through the existing rehydrate paths. Startup memory therefore scales
// with the active working set plus the retention window, not with total
// history (issue #688576, docs/inbox-residency-design.md).

import "time"

// inboxSummary is the lightweight projection kept for rounds whose full body
// stays archived in SQLite. It carries exactly what aggregate readers need
// (last-active computation, direct-send guard) plus enough identity to
// rehydrate on demand. Message bodies, events, plans and attempts are
// deliberately absent.
type inboxSummary struct {
	ID             string
	SubscriptionID string
	Status         InboxStatus
	Direct         bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
	SentAt         *time.Time
	// ActivityAt is max(CreatedAt, UpdatedAt, SentAt, newest message time),
	// precomputed at load/eviction so aggregates never need the message list.
	ActivityAt time.Time
}

func summarizeInboxItem(item *InboxItem) inboxSummary {
	summary := inboxSummary{
		ID:             item.ID,
		SubscriptionID: item.SubscriptionID,
		Status:         item.Status,
		Direct:         item.Direct,
		CreatedAt:      item.CreatedAt,
		UpdatedAt:      item.UpdatedAt,
		ActivityAt:     inboxTerminalActivityAt(item),
	}
	if item.SentAt != nil {
		sentAt := *item.SentAt
		summary.SentAt = &sentAt
	}
	for _, msg := range item.AllMessages() {
		if msg.CreateTimeUnixMilli > 0 {
			if t := time.UnixMilli(msg.CreateTimeUnixMilli); t.After(summary.ActivityAt) {
				summary.ActivityAt = t
			}
		}
	}
	return summary
}

// roundHasUnsettledAttempts reports whether any delivery attempt still needs
// bridge attention (sending / unknown / recalling / uncertain). Such rounds
// must stay resident so the blocked view and delivery reconciliation see
// them without archive round-trips.
func roundHasUnsettledAttempts(item *InboxItem) bool {
	for _, attempt := range item.ActionAttempts {
		if attempt.DeliveryUncertain || attempt.RecallStatus == ActionDeliveryRecalling ||
			attempt.Status == ActionDeliverySending || attempt.Status == ActionDeliveryUnknown {
			return true
		}
	}
	return false
}

// roundHasPendingReactionCleanup reports whether the round still owes a
// trigger-reaction removal; startup recovery scans residents for these.
func roundHasPendingReactionCleanup(item *InboxItem) bool {
	for _, reaction := range item.TriggerReactions {
		if reaction.RemovedAt == nil {
			return true
		}
	}
	return false
}

// residencyWanted decides whether a decoded round stays fully resident. The
// rules intentionally match what the runtime eviction safety net preserves,
// so startup and steady state agree:
//
//   - non-terminal rounds (routing, recovery and blocked-view readers);
//   - terminal rounds with unsettled delivery attempts or pending reaction
//     cleanup (delivery reconciliation and startup reaction retry);
//   - Mission-linked rounds (MissionLink idempotency scans the resident set
//     until the L2 mission_link index exists);
//   - terminal rounds inside the retention window (echo / owner-reply guards
//     and prompt context read recent sent rounds).
//
// cutoffZero means "no narrowing" (legacy full load, used by tests).
func residencyWanted(item *InboxItem, cutoff time.Time) bool {
	if item == nil {
		return false
	}
	if !isTerminalStatus(item.Status) {
		return true
	}
	if roundHasUnsettledAttempts(item) || roundHasPendingReactionCleanup(item) || item.MissionLink != nil {
		return true
	}
	if cutoff.IsZero() {
		return true
	}
	return !inboxTerminalActivityAt(item).Before(cutoff)
}

// rehydrateAllSummariesLocked pulls every summary-only round back into the
// resident set. Subscription migration and orphan adoption iterate the whole
// inbox and must see archived history; those paths call this first. Archive
// read errors abort the operation (fail-closed): a migration that cannot see
// every row must not rewrite the ones it can. Callers must hold s.mu.
func (s *Store) rehydrateAllSummariesLocked() error {
	for id := range s.inboxSummaries {
		item, err := s.readArchivedItemLocked(id)
		if err != nil {
			return err
		}
		if item == nil {
			// Summary without a durable row cannot happen through normal
			// paths; drop it rather than failing the migration.
			delete(s.inboxSummaries, id)
			continue
		}
		if item.Revision < 1 {
			item.Revision = 1
		}
		s.state.Inbox[id] = item
		delete(s.inboxSummaries, id)
		s.noteResidentItemLocked(id, item, 0)
	}
	return nil
}
