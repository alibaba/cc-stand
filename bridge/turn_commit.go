package bridge

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type staleToolResultAuditContextKey struct{}
type proxyTurnCapabilityContextKey struct{}

func withStaleToolResultAudit(ctx context.Context) context.Context {
	return context.WithValue(ctx, staleToolResultAuditContextKey{}, true)
}

func deferStaleInterruptFromContext(ctx context.Context) bool {
	value, _ := ctx.Value(staleToolResultAuditContextKey{}).(bool)
	return value
}

func withProxyTurnCapability(ctx context.Context, capability string) context.Context {
	return context.WithValue(ctx, proxyTurnCapabilityContextKey{}, strings.TrimSpace(capability))
}

func proxyTurnCapabilityFromContext(ctx context.Context) string {
	value, _ := ctx.Value(proxyTurnCapabilityContextKey{}).(string)
	return strings.TrimSpace(value)
}

// TurnOutcome describes how a Proxy finishes its current subscription turn.
// It is deliberately independent from send_policy: policy only decides whether
// a persisted action group waits for approval or executes immediately.
type TurnOutcome string

const (
	TurnOutcomeContinue TurnOutcome = "continue"
	TurnOutcomeComplete TurnOutcome = "complete"
	TurnOutcomeIgnore   TurnOutcome = "ignore"
)

// TurnCommit is the internal seam shared by every normal Proxy terminal
// command. The current item identity is resolved by bridge and is not part of
// the model-authored payload.
type TurnCommit struct {
	Revision         int64
	Outcome          TurnOutcome
	Actions          []ActionRequest
	Reason           string
	ForceDraft       bool
	SupersedesPlanID string
}

// CommitTurn persists one Proxy outcome. Action-bearing outcomes become an
// immutable Action Plan; ignore remains the existing Decision/status terminal
// and intentionally does not introduce another durable plan type.
func (e *Engine) CommitTurn(ctx context.Context, itemID string, commit TurnCommit, authorization ActionPlanAuthorization) (ActionPlanResult, error) {
	commit.Reason = strings.TrimSpace(commit.Reason)
	authorization.DeferStaleInterrupt = authorization.DeferStaleInterrupt || deferStaleInterruptFromContext(ctx)
	authorization.TurnCapability = firstNonEmpty(authorization.TurnCapability, proxyTurnCapabilityFromContext(ctx))
	switch commit.Outcome {
	case TurnOutcomeContinue:
	case TurnOutcomeComplete:
		if len(commit.Actions) == 0 {
			return ActionPlanResult{}, fmt.Errorf("complete turn commit requires at least one action")
		}
	case TurnOutcomeIgnore:
		if len(commit.Actions) != 0 {
			return ActionPlanResult{}, fmt.Errorf("ignore turn commit cannot contain actions")
		}
		return e.commitIgnoredTurn(ctx, itemID, commit, authorization)
	default:
		return ActionPlanResult{}, fmt.Errorf("unsupported turn outcome %q", commit.Outcome)
	}

	return e.submitActionPlan(ctx, itemID, ActionPlanRequest{
		Revision:         commit.Revision,
		ForceDraft:       commit.ForceDraft,
		ContinueTurn:     commit.Outcome == TurnOutcomeContinue,
		SupersedesPlanID: commit.SupersedesPlanID,
		Actions:          append([]ActionRequest(nil), commit.Actions...),
	}, authorization, commit.Outcome == TurnOutcomeContinue)
}

// commitIgnoredTurn uses the same worker mailbox boundary as action-bearing
// commits: pending human inputs are adopted first, then revision, interruption,
// existing-plan and terminal arbitration happen while the worker is still
// locked. A fully delivered continuation is preserved as a sent fact.
func (e *Engine) commitIgnoredTurn(ctx context.Context, itemID string, commit TurnCommit, authorization ActionPlanAuthorization) (ActionPlanResult, error) {
	item, progressUnlock, staleProgress, err := e.lockCurrentExecutionProgressRound(itemID)
	if err != nil {
		return ActionPlanResult{}, err
	}
	if progressUnlock != nil {
		defer progressUnlock()
	}
	if staleProgress {
		return ActionPlanResult{Status: "already_superseded", CurrentRevision: item.CurrentRevision()}, nil
	}
	if item == nil {
		return ActionPlanResult{}, fmt.Errorf("inbox item %q not found", itemID)
	}
	sub, ok := e.subscription(item.SubscriptionID)
	if !ok {
		return ActionPlanResult{}, fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}

	w := e.workerFor(sub)
	if err := w.lockAfterTriggerReactionAdds(ctx); err != nil {
		return ActionPlanResult{}, fmt.Errorf("wait for trigger reactions: %w", err)
	}
	if authorization.DeferStaleInterrupt && !e.proxyTurnCapabilityMatches(sub.ID, itemID, authorization.TurnCapability) {
		w.mu.Unlock()
		return ActionPlanResult{}, fmt.Errorf("stale_turn")
	}
	adoptedItem, adopted, err := w.adoptPendingForPlanLocked(itemID)
	if err != nil {
		w.mu.Unlock()
		return ActionPlanResult{}, fmt.Errorf("adopt pending turn inputs: %w", err)
	}
	var (
		ignored           bool
		closedAsSent      bool
		staleRevision     int64
		interrupted       bool
		terminalStatus    InboxStatus
		committedConflict bool
	)
	updated, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.UserInterrupted {
			interrupted = true
			return
		}
		if isTerminalStatus(i.Status) {
			terminalStatus = i.Status
			return
		}
		if i.CurrentRevision() != commit.Revision {
			staleRevision = i.CurrentRevision()
			return
		}
		if i.ActionPlan != nil && !replaceableContinuedActionPlan(i) {
			committedConflict = true
			return
		}

		now := time.Now()

		if continuedReplyPlan(i) {
			if sentAt := latestPersistedActionAttemptSentAt(i); sentAt != nil {
				i.Status = StatusSent
				i.SentAt = sentAt
				closedAsSent = true
			} else {
				i.Status = StatusIgnored
				ignored = true
			}
		} else {
			i.Status = StatusIgnored
			ignored = true
		}
		i.Decision = &Decision{Action: "ignore", Reasoning: commit.Reason}
		i.Error = ""
		i.UpdatedAt = now
	})
	if staleRevision > 0 {
		e.interruptActiveProxyForStaleTurn(sub.ID, itemID, authorization.TurnCapability, authorization.DeferStaleInterrupt)
	}
	w.mu.Unlock()
	if adopted {
		e.emit("inbox_updated", adoptedItem)
	}
	if err != nil {
		return ActionPlanResult{}, fmt.Errorf("commit ignored turn: %w", err)
	}
	if staleRevision > 0 {
		return ActionPlanResult{
			Status:          "plan_rejected",
			CurrentRevision: staleRevision,
			Errors:          []ActionPlanProblem{{Path: "revision", Reason: "stale_revision"}},
		}, nil
	}
	if interrupted {
		return ActionPlanResult{Status: "already_interrupted", CurrentRevision: updated.CurrentRevision()}, nil
	}
	if terminalStatus != "" {
		return ActionPlanResult{Status: "already_" + string(terminalStatus), CurrentRevision: updated.CurrentRevision()}, nil
	}
	if committedConflict {
		return ActionPlanResult{
			Status:          "plan_rejected",
			CurrentRevision: updated.CurrentRevision(),
			Errors:          []ActionPlanProblem{{Path: "plan", Reason: "different_plan_already_committed"}},
		}, nil
	}

	if !ignored && !closedAsSent {
		return ActionPlanResult{}, fmt.Errorf("inbox item %q could not be closed", itemID)
	}

	e.emit("inbox_updated", updated)

	e.cleanupTriggerReactions(ctx, sub, itemID)
	if ignored {
		e.emit("inbox_ignored", map[string]any{"id": itemID, "reason": commit.Reason})
	}
	if !e.activeProxyWillSummarize(sub.ID, itemID) {
		e.appendSessionSummary(sub.ID, itemID)
	}
	status := "ignored"
	if closedAsSent {
		status = "sent"
	}
	return ActionPlanResult{Status: status, CurrentRevision: updated.CurrentRevision()}, nil
}

func (e *Engine) interruptActiveProxyForStaleTurn(subscriptionID, itemID, capability string, deferUntilToolResult bool) {
	// The caller may already hold subWorker.mu to make revision CAS and marker
	// publication one boundary. Re-reading activeProxy here would self-deadlock;
	// item+capability are atomically revalidated under the runtime turnMu below.
	e.interruptProxyTurnIfCurrent(subscriptionID, itemID, capability, deferUntilToolResult)
}
