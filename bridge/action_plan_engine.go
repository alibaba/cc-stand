package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type ActionPlanAuthorization struct {
	HumanAuthorized bool
	// DeferStaleInterrupt keeps the active Proxy alive only until its adapter
	// emits the rejected CLI invocation's ToolResult. runAgentTurn persists it
	// as a superseded control record before interrupting, so it remains auditable
	// without becoming a normal tool failure.
	DeferStaleInterrupt bool
	// TurnCapability binds an implicit request to the exact Proxy invocation
	// that resolved it. Empty is reserved for explicit/debug compatibility.
	TurnCapability string
	// ReplaceContinuedPlan authorizes a direct auto/always proxy turn to archive
	// a fully delivered non-terminal plan and submit its next action group.
	ReplaceContinuedPlan bool
	// IndependentItem prevents console-created synthetic items from adopting
	// the subscription worker's pending episode inputs.
	IndependentItem bool
}

// actionPlanValidationItem keeps control_only as a proxy-side protocol fence,
// while allowing an explicit human send (or a plan the human has approved) to
// use the same validation and delivery path. All other validation invariants,
// including stable group targets and message-scoped references, remain active.
func actionPlanValidationItem(item *InboxItem, humanAuthorized bool) *InboxItem {
	if item == nil || !humanAuthorized || !item.ControlOnly {
		return item
	}
	validated := cloneInboxItem(item)
	validated.ControlOnly = false
	return validated
}

func (e *Engine) SubmitActionPlan(ctx context.Context, itemID string, request ActionPlanRequest, authorization ActionPlanAuthorization) (ActionPlanResult, error) {
	outcome := TurnOutcomeComplete
	if request.ContinueTurn {
		outcome = TurnOutcomeContinue
	}
	return e.CommitTurn(ctx, itemID, TurnCommit{
		Revision:         request.Revision,
		Outcome:          outcome,
		Actions:          request.Actions,
		ForceDraft:       request.ForceDraft,
		SupersedesPlanID: request.SupersedesPlanID,
	}, authorization)
}

func (e *Engine) submitActionPlan(ctx context.Context, itemID string, request ActionPlanRequest, authorization ActionPlanAuthorization, continuationCommit bool) (ActionPlanResult, error) {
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
	sub, ok := e.actionPlanOwner(item)
	if !ok {
		return ActionPlanResult{}, fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	adoptedPending := false
	if actionRequestHasTodoCreate(request) {
		e.todoIntentMu.Lock()
		defer e.todoIntentMu.Unlock()
	}
	w := e.workerFor(sub)
	// Lock order is pollMu -> worker mailbox. PollOnce owns pollMu while
	// enqueueing into the mailbox; plan commits must use the same order so a
	// concurrent ingest cannot deadlock while retaining the worker lock.
	e.pollMu.RLock()
	if err := w.lockAfterTriggerReactionAdds(ctx); err != nil {
		e.pollMu.RUnlock()
		return ActionPlanResult{}, fmt.Errorf("wait for trigger reactions: %w", err)
	}
	commitSub, ok := e.actionPlanOwnerLocked(item)
	if !ok {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{}, fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	// Validate continuation under the commit locks so a concurrent config change
	// cannot authorize an approval draft or another forbidden shape. Legacy
	// reaction compatibility calls this helper with continuationCommit=false and
	// remains a separate internal sequence, never reachable through `act`.
	ccActions := make([]ActionType, 0, len(request.Actions))
	for _, action := range request.Actions {
		ccActions = append(ccActions, action.Type)
	}
	if err := e.ccActionAllowed(item, ccActions...); err != nil {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{}, err
	}
	if continuationCommit {
		if len(request.Actions) != 1 || request.Actions[0].Type != ActionTypeReply {
			e.pollMu.RUnlock()
			w.mu.Unlock()
			return ActionPlanResult{}, fmt.Errorf("continue turn commit requires exactly one reply action")
		}
		if request.ForceDraft {
			e.pollMu.RUnlock()
			w.mu.Unlock()
			return ActionPlanResult{}, fmt.Errorf("continue turn commit cannot force a draft")
		}
		if item.ControlOnly || (commitSub.SendPolicy != dingconfig.SendPolicyAuto && commitSub.SendPolicy != dingconfig.SendPolicyAlways) {
			e.pollMu.RUnlock()
			w.mu.Unlock()
			return ActionPlanResult{}, fmt.Errorf("continue turn commit requires an auto or always non-control Proxy subscription")
		}
	}
	// Capability is the authority to mutate this invocation. Check it before
	// adopting pending input: an old helper must be a strict read-only stale.
	if authorization.DeferStaleInterrupt && !e.proxyTurnCapabilityMatches(sub.ID, itemID, authorization.TurnCapability) {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{}, fmt.Errorf("stale_turn")
	}
	if !authorization.IndependentItem {
		item, adoptedPending, err = w.adoptPendingForPlanLocked(itemID)
		if err != nil {
			e.pollMu.RUnlock()
			w.mu.Unlock()
			return ActionPlanResult{}, fmt.Errorf("adopt pending action plan inputs: %w", err)
		}
		if adoptedPending {
			e.emit("inbox_updated", item)
		}
	}
	if item.UserInterrupted {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{Status: "already_interrupted", CurrentRevision: item.CurrentRevision()}, nil
	}
	if isTerminalStatus(item.Status) {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{Status: "already_" + string(item.Status), CurrentRevision: item.CurrentRevision()}, nil
	}

	plan, err := NormalizeActionPlan(itemID, item, request)
	if err != nil {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{}, err
	}
	e.bindActionPlanMessageTargets(item, plan)
	if err := e.linkReplyMission(ctx, item, plan, request, authorization); err != nil {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{}, err
	}
	if validation := ValidateActionPlan(commitSub, actionPlanValidationItem(item, authorization.HumanAuthorized), plan); validation != nil {
		if actionPlanValidationIsStale(validation) {
			if e.beforeStaleMarkerForTest != nil {
				e.beforeStaleMarkerForTest()
			}
			e.interruptActiveProxyForStaleTurn(sub.ID, itemID, authorization.TurnCapability, authorization.DeferStaleInterrupt)
		}
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{Status: "plan_rejected", CurrentRevision: validation.CurrentRevision, CurrentMessages: turnMessages(item), Errors: validation.Problems}, nil
	}
	if problems := e.validateSupersedingPlan(plan); len(problems) > 0 {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{Status: "plan_rejected", CurrentRevision: item.CurrentRevision(), CurrentMessages: turnMessages(item), Errors: problems}, nil
	}
	if !sameFinalReplyAsContinued(item, plan, authorization) {
		if problems := validatePreviouslySentActions(item, plan); len(problems) > 0 {
			e.pollMu.RUnlock()
			w.mu.Unlock()
			return ActionPlanResult{Status: "plan_rejected", CurrentRevision: item.CurrentRevision(), CurrentMessages: turnMessages(item), Errors: problems}, nil
		}
	}
	if problems := e.prepareTodoActions(ctx, commitSub, item, plan); len(problems) > 0 {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{Status: "plan_rejected", CurrentRevision: item.CurrentRevision(), CurrentMessages: turnMessages(item), Errors: problems}, nil
	}
	if problems := e.prepareRecallActions(commitSub, plan); len(problems) > 0 {
		e.pollMu.RUnlock()
		w.mu.Unlock()
		return ActionPlanResult{Status: "plan_rejected", CurrentRevision: item.CurrentRevision(), CurrentMessages: turnMessages(item), Errors: problems}, nil
	}

	var existing *ActionPlan
	var existingFromHistory bool
	var commitValidation *ActionPlanValidationError
	var terminalStatus InboxStatus
	var interrupted bool
	var closedSameFinal bool
	var committed *InboxItem
	committed, err = e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.UserInterrupted {
			interrupted = true
			return
		}
		if isTerminalStatus(i.Status) {
			terminalStatus = i.Status
			return
		}
		if validation := ValidateActionPlan(commitSub, actionPlanValidationItem(i, authorization.HumanAuthorized), plan); validation != nil {
			commitValidation = validation
			return
		}
		for _, record := range i.ActionPlanHistory {
			if record.Plan != nil && record.Plan.PlanHash == plan.PlanHash &&
				record.Plan.ContinueTurn == plan.ContinueTurn && actionAttemptsAllSent(record.Attempts) {
				existing = cloneActionPlan(record.Plan)
				existingFromHistory = true
				return
			}
		}
		if i.ActionPlan != nil {
			if sameFinalReplyAsContinued(i, plan, authorization) {
				sentAt := latestPersistedActionAttemptSentAt(i)
				if sentAt == nil {
					now := time.Now()
					sentAt = &now
				}
				i.Status = StatusSent
				i.SentAt = sentAt
				i.Error = ""
				i.UpdatedAt = time.Now()
				closedSameFinal = true
				return
			}
			if i.ActionPlan.PlanHash == plan.PlanHash && i.ActionPlan.ContinueTurn == plan.ContinueTurn {
				existing = cloneActionPlan(i.ActionPlan)
				return
			}
			if authorization.ReplaceContinuedPlan && replaceableContinuedActionPlan(i) {
				now := time.Now()
				i.ActionPlanHistory = append(i.ActionPlanHistory, ActionPlanRecord{
					Plan: cloneActionPlan(i.ActionPlan), Attempts: cloneActionAttempts(i.ActionAttempts), ReplacedAt: now,
				})
				i.ActionPlan = nil
				i.ActionAttempts = nil
			} else if i.ActionPlan.ContinueTurn && plan.ContinueTurn &&
				!actionPlanHasReply(i.ActionPlan) && actionAttemptsAllSent(i.ActionAttempts) {
				// Preserve the legacy reaction-only sequence: a later manual reaction
				// may replace an already delivered reaction without replaying it. A
				// continued reply must use the explicit archive path above instead.
				i.ActionPlan = nil
				i.ActionAttempts = nil
			} else {
				existing = cloneActionPlan(i.ActionPlan)
				return
			}
		}
		i.ActionPlan = cloneActionPlan(plan)
		i.ActionPlanApproved = authorization.HumanAuthorized
		i.ApprovedByAgent = authorization.HumanAuthorized && approvedByAgent(ctx)
		i.ActionAttempts = make([]ActionAttempt, len(plan.Actions))
		for index, action := range plan.Actions {
			i.ActionAttempts[index] = ActionAttempt{
				PlanID:      plan.PlanID,
				ActionID:    action.ActionID,
				Type:        action.Type,
				PayloadHash: actionPayloadHash(action),
				Status:      ActionDeliveryPending,
			}
			if action.Type == ActionTypeTodoCreate {
				i.ActionAttempts[index].Todo = &TodoActionProgress{
					Create:            TodoActionSubstep{Status: ActionSubstepPending},
					BackgroundComment: TodoActionSubstep{Status: ActionSubstepPending},
					Reminder:          TodoActionSubstep{Status: ActionSubstepPending},
				}
				if action.ReuseTodoTaskID != "" {
					i.ActionAttempts[index].ResourceID = action.ReuseTodoTaskID
					i.ActionAttempts[index].Todo.Create.Status = ActionSubstepSent
					i.ActionAttempts[index].Todo.BackgroundComment.Status = ActionSubstepSent
					i.ActionAttempts[index].Todo.Reminder.Status = ActionSubstepSent
				}
			}
		}
		i.ReplyDraft = actionPlanDraft(plan)
		setReplyDraftView(i, plan)
		i.Error = ""
		if actionPlanNeedsApproval(commitSub.SendPolicy, request.ForceDraft, authorization) {
			i.Status = StatusDraft
		} else {
			i.Status = StatusProcessing
		}
		i.UpdatedAt = time.Now()
	})
	if commitValidation != nil && actionPlanValidationIsStale(commitValidation) {
		if e.beforeStaleMarkerForTest != nil {
			e.beforeStaleMarkerForTest()
		}
		e.interruptActiveProxyForStaleTurn(sub.ID, itemID, authorization.TurnCapability, authorization.DeferStaleInterrupt)
	}
	e.pollMu.RUnlock()
	w.mu.Unlock()
	if err != nil {
		return ActionPlanResult{}, fmt.Errorf("commit action plan: %w", err)
	}
	if commitValidation != nil {
		return ActionPlanResult{Status: "plan_rejected", CurrentRevision: commitValidation.CurrentRevision, CurrentMessages: turnMessages(committed), Errors: commitValidation.Problems}, nil
	}
	if interrupted {
		return ActionPlanResult{Status: "already_interrupted", CurrentRevision: committed.CurrentRevision()}, nil
	}
	if !request.ContinueTurn && authorization.DeferStaleInterrupt && !authorization.HumanAuthorized &&
		committed.ActionPlan != nil && (closedSameFinal || (existing == nil && terminalStatus == "")) {
		e.rememberFinalPlanForReport(sub.ID, itemID, authorization.TurnCapability, committed.ActionPlan.PlanHash)
	}
	if closedSameFinal {
		e.emit("inbox_updated", committed)

		e.cleanupTriggerReactions(ctx, sub, itemID)
		if !e.activeProxyWillSummarize(sub.ID, itemID) {
			e.appendSessionSummary(sub.ID, itemID)
		}
		return ActionPlanResult{Status: "sent", CurrentRevision: committed.CurrentRevision()}, nil
	}
	if existing != nil {
		if existing.PlanHash != plan.PlanHash {
			return ActionPlanResult{
				Status:          "plan_rejected",
				CurrentRevision: committed.CurrentRevision(),
				Errors:          []ActionPlanProblem{{Path: "plan", Reason: "different_plan_already_committed"}},
			}, nil
		}
		if existingFromHistory {
			return ActionPlanResult{Status: "sent", CurrentRevision: committed.CurrentRevision()}, nil
		}
		if committed.ActionPlan != nil && committed.ActionPlan.PlanHash == existing.PlanHash && actionAttemptsAllSent(committed.ActionAttempts) {
			return ActionPlanResult{Status: "sent", CurrentRevision: committed.CurrentRevision()}, nil
		}
		return existingActionPlanResult(committed), nil
	}
	if terminalStatus != "" {
		return ActionPlanResult{Status: "already_" + string(terminalStatus), CurrentRevision: committed.CurrentRevision()}, nil
	}
	e.emit("inbox_updated", committed)
	if committed.Status == StatusDraft {
		e.emit("action_plan_draft_ready", map[string]any{"id": itemID, "plan_id": plan.PlanID, "send_policy": commitSub.SendPolicy})
		e.emit("reply_draft_ready", map[string]any{"id": itemID, "draft": committed.ReplyDraft, "send_policy": commitSub.SendPolicy})
		e.notifyBrowser(commitSub.ID, "draft_ready", "操作待审批", commitSub.Name, "draft-"+itemID)
		logPendingOutboundDeliveries(committed, time.Since(committed.CreatedAt))
		return ActionPlanResult{Status: "draft_created", CurrentRevision: committed.CurrentRevision()}, nil
	}
	if err := e.ExecuteActionPlan(ctx, itemID); err != nil {
		return ActionPlanResult{}, err
	}
	completed := e.store.ItemSnapshot(itemID)
	if completed != nil && completed.Status == StatusIgnored {
		return ActionPlanResult{Status: "ignored", CurrentRevision: completed.CurrentRevision()}, nil
	}
	if completed == nil {
		return ActionPlanResult{}, fmt.Errorf("inbox item %q disappeared after action plan execution", itemID)
	}
	if completed.Status == StatusDraft {
		return ActionPlanResult{Status: "draft_created", CurrentRevision: completed.CurrentRevision()}, nil
	}
	if completed.Decision != nil && completed.Decision.Action == "ignore" && completed.Decision.Reasoning == ownerReplySkipReason {
		return ActionPlanResult{Status: "skipped_owner_replied", CurrentRevision: completed.CurrentRevision()}, nil
	}
	if actionID, blocked := duplicateBlockedReplyAction(completed); blocked {
		return ActionPlanResult{
			Status:          "failed",
			CurrentRevision: completed.CurrentRevision(),
			Errors:          []ActionPlanProblem{{Path: "action:" + actionID, Reason: string(DeliveryBlockedDuplicateSameTurn)}},
		}, nil
	}
	return ActionPlanResult{Status: "sent", CurrentRevision: completed.CurrentRevision()}, nil
}

func historicalActionPlanSent(item *InboxItem, plan *ActionPlan) bool {
	if item == nil || plan == nil {
		return false
	}
	for _, record := range item.ActionPlanHistory {
		if record.Plan != nil && record.Plan.PlanHash == plan.PlanHash &&
			record.Plan.ContinueTurn == plan.ContinueTurn && actionAttemptsAllSent(record.Attempts) {
			return true
		}
	}
	return false
}

func currentActionPlanReplayResult(item *InboxItem, plan *ActionPlan) (ActionPlanResult, bool) {
	if item == nil || plan == nil || item.ActionPlan == nil ||
		item.ActionPlan.PlanHash != plan.PlanHash || item.ActionPlan.ContinueTurn != plan.ContinueTurn {
		return ActionPlanResult{}, false
	}
	if actionAttemptsAllSent(item.ActionAttempts) {
		return ActionPlanResult{Status: "sent", CurrentRevision: item.CurrentRevision()}, true
	}
	if item.Decision != nil && item.Decision.Action == "ignore" && item.Decision.Reasoning == ownerReplySkipReason {
		return ActionPlanResult{Status: "skipped_owner_replied", CurrentRevision: item.CurrentRevision()}, true
	}
	return existingActionPlanResult(item), true
}

func replaceableContinuedActionPlan(item *InboxItem) bool {
	return item != nil && item.Status == StatusProcessing && !item.UserInterrupted && item.ActionPlan != nil && item.ActionPlan.ContinueTurn &&
		!item.ActionPlanApproved && actionAttemptsAllSent(item.ActionAttempts)
}

func continuedReplyPlan(item *InboxItem) bool {
	return replaceableContinuedActionPlan(item) && actionPlanHasReply(item.ActionPlan)
}

func sameFinalReplyAsContinued(item *InboxItem, plan *ActionPlan, authorization ActionPlanAuthorization) bool {
	return authorization.ReplaceContinuedPlan && plan != nil && !plan.ContinueTurn && continuedReplyPlan(item) &&
		len(plan.Actions) == 1 && plan.Actions[0].Type == ActionTypeReply &&
		len(item.ActionPlan.Actions) == 1 && item.ActionPlan.Actions[0].Type == ActionTypeReply &&
		externalActionPayloadHash(plan.Actions[0]) == externalActionPayloadHash(item.ActionPlan.Actions[0])
}

func actionRequestHasTodoCreate(request ActionPlanRequest) bool {
	for _, action := range request.Actions {
		if action.Type == ActionTypeTodoCreate {
			return true
		}
	}
	return false
}

func (e *Engine) appendReplyToActionPlan(ctx context.Context, sub dingconfig.SubscriptionConfig, itemID string, request ActionRequest, forceDraft bool) (string, error) {
	w := e.workerForItem(sub, itemID)
	e.pollMu.RLock()
	locked, workerLocked := true, false
	defer func() {
		if locked {
			e.pollMu.RUnlock()
		}
		if workerLocked {
			w.mu.Unlock()
		}
	}()
	if err := w.lockAfterTriggerReactionAdds(ctx); err != nil {
		return "", fmt.Errorf("wait for trigger reactions: %w", err)
	}
	workerLocked = true

	var validation *ActionPlanValidationError
	var invalid string
	var execute bool
	commitSub, ok := e.actionPlanOwnerLocked(e.store.ItemSnapshot(itemID))
	if !ok {
		return "", fmt.Errorf("subscription %q not found", sub.ID)
	}
	// Resolve the added reply's references before taking Store.mu. Existing
	// actions retain their committed targets, including pruned history.
	references := &ActionPlan{Actions: []Action{{ActionRequest: request}}}
	if snapshot := e.store.ItemSnapshot(itemID); snapshot != nil {
		e.bindActionPlanMessageTargets(snapshot, references)
		if err := e.linkReplyMission(ctx, snapshot, references, ActionPlanRequest{Actions: []ActionRequest{request}}, ActionPlanAuthorization{}); err != nil {
			return "", err
		}
	}
	updated, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		if item.ActionPlan == nil || item.ActionPlanApproved {
			invalid = "has no replaceable action plan"
			return
		}
		allPending := actionAttemptsAllPending(item.ActionAttempts)
		allSent := actionAttemptsAllSent(item.ActionAttempts)
		if !allPending && !allSent {
			invalid = "action plan has in-flight or failed delivery"
			return
		}
		previousPlan := cloneActionPlan(item.ActionPlan)
		previousAttempts := cloneActionAttempts(item.ActionAttempts)
		plan := cloneActionPlan(item.ActionPlan)
		if plan.MissionID == "" {
			plan.MissionID, plan.MissionVia = references.MissionID, references.MissionVia
		} else if references.MissionID != "" && references.MissionID != plan.MissionID {
			invalid = "already has a reply linked to another mission"
			return
		}
		plan.MessageTargets = append(plan.MessageTargets, references.MessageTargets...)
		request.Ref = uniqueActionRef(plan, request.Ref)
		plan.Actions = append(plan.Actions, Action{ActionID: fmt.Sprintf("action-%d", len(plan.Actions)+1), ActionRequest: request})
		plan.ContinueTurn = false
		plan.ForceDraft = forceDraft
		canonical := ActionPlanRequest{Revision: plan.Revision, ForceDraft: plan.ForceDraft, SupersedesPlanID: plan.SupersedesPlanID}
		for _, action := range plan.Actions {
			canonical.Actions = append(canonical.Actions, action.ActionRequest)
		}
		hash, hashErr := CanonicalActionPlanHash(canonical)
		if hashErr != nil {
			invalid = hashErr.Error()
			return
		}
		plan.PlanHash = hash
		plan.PlanID = actionPlanID(item.ID, hash)
		validation = ValidateActionPlan(commitSub, item, plan)
		if validation != nil {
			return
		}
		now := time.Now()
		item.ActionPlanHistory = append(item.ActionPlanHistory, ActionPlanRecord{Plan: previousPlan, Attempts: previousAttempts, ReplacedAt: now})
		for index := range item.ActionAttempts {
			item.ActionAttempts[index].PlanID = plan.PlanID
		}
		last := plan.Actions[len(plan.Actions)-1]
		item.ActionAttempts = append(item.ActionAttempts, ActionAttempt{PlanID: plan.PlanID, ActionID: last.ActionID, Type: last.Type, PayloadHash: actionPayloadHash(last), Status: ActionDeliveryPending})
		item.ActionPlan = plan
		item.ActionPlanApproved = false
		item.ReplyDraft = actionPlanDraft(plan)
		setReplyDraftView(item, plan)
		if actionPlanNeedsApproval(commitSub.SendPolicy, forceDraft, ActionPlanAuthorization{}) {
			item.Status = StatusDraft
		} else {
			item.Status = StatusProcessing
			execute = true
		}
		item.Error = ""
		item.UpdatedAt = now
	})
	if err != nil {
		return "", fmt.Errorf("append reply to action plan: %w", err)
	}
	if invalid != "" {
		return "", fmt.Errorf("inbox item %q %s; submit the complete action group with cc-stand act", itemID, invalid)
	}
	if validation != nil {
		return "", validation
	}
	e.emit("inbox_updated", updated)

	e.emit("action_plan_draft_ready", map[string]any{"id": itemID, "plan_id": updated.ActionPlan.PlanID, "send_policy": commitSub.SendPolicy})
	w.mu.Unlock()
	workerLocked = false
	e.pollMu.RUnlock()
	locked = false
	if e.afterLegacyCommit != nil {
		e.afterLegacyCommit()
	}
	if latest, ok := e.actionPlanOwner(e.store.ItemSnapshot(itemID)); ok {
		commitSub = latest
		execute = !actionPlanNeedsApproval(commitSub.SendPolicy, forceDraft, ActionPlanAuthorization{})
		if _, err := e.store.MutateItem(itemID, func(item *InboxItem) {
			if item.ActionPlan == nil || updated.ActionPlan == nil || item.ActionPlan.PlanID != updated.ActionPlan.PlanID || (item.Status != StatusProcessing && item.Status != StatusDraft) {
				execute = false
				return
			}
			pendingReply := false
			replyActionID := ""
			for _, action := range item.ActionPlan.Actions {
				if action.Type == ActionTypeReply {
					replyActionID = action.ActionID
				}
			}
			for _, attempt := range item.ActionAttempts {
				if attempt.PlanID == item.ActionPlan.PlanID && attempt.ActionID == replyActionID && attempt.Type == ActionTypeReply && attempt.Status == ActionDeliveryPending {
					pendingReply = true
					break
				}
			}
			if !pendingReply {
				execute = false
				return
			}
			if execute {
				item.Status = StatusProcessing
			} else {
				item.Status = StatusDraft
			}
		}); err != nil {
			return "", fmt.Errorf("reconcile legacy action policy: %w", err)
		}
	}
	if execute {
		if err := e.ExecuteActionPlan(ctx, itemID); err != nil {
			return "", err
		}
		if latest := e.store.ItemSnapshot(itemID); latest != nil {
			if latest.Status == StatusDraft {
				return "draft_updated", nil
			}
			if _, blocked := duplicateBlockedReplyAction(latest); blocked {
				// Same rule as SubmitActionPlan: an appended reply the gate stopped was
				// not delivered, and answering `sent` here would be the same false
				// report on the other reply entry point.
				return "failed", nil
			}
		}
		return "sent", nil
	}
	return "draft_updated", nil
}

// ReplacePendingActionPlanReply replaces one reply payload in an unapproved,
// entirely-pending Action Plan. The old plan is archived and the replacement
// gets a new plan ID so an approval rendered for the old content cannot win.
func (e *Engine) ReplacePendingActionPlanReply(ctx context.Context, itemID, expectedPlanID, actionID, content string) (string, error) {
	expectedPlanID = strings.TrimSpace(expectedPlanID)
	actionID = strings.TrimSpace(actionID)
	content = strings.TrimSpace(content)
	if expectedPlanID == "" {
		return "", fmt.Errorf("plan_id is required")
	}
	if actionID == "" {
		return "", fmt.Errorf("action_id is required")
	}
	if content == "" {
		return "", fmt.Errorf("reply content is required")
	}

	snapshot := e.store.ItemSnapshot(itemID)
	if snapshot == nil {
		return "", fmt.Errorf("inbox item %q not found", itemID)
	}
	sub, ok := e.actionPlanOwner(snapshot)
	if !ok {
		return "", fmt.Errorf("subscription %q not found", snapshot.SubscriptionID)
	}
	w := e.workerFor(sub)
	e.pollMu.RLock()
	pollLocked, workerLocked := true, false
	defer func() {
		if workerLocked {
			w.mu.Unlock()
		}
		if pollLocked {
			e.pollMu.RUnlock()
		}
	}()
	if err := w.lockAfterTriggerReactionAdds(ctx); err != nil {
		return "", fmt.Errorf("wait for trigger reactions: %w", err)
	}
	workerLocked = true
	commitSub, ok := e.actionPlanOwnerLocked(e.store.ItemSnapshot(itemID))
	if !ok {
		return "", fmt.Errorf("subscription %q not found", sub.ID)
	}

	var invalid string
	var validation *ActionPlanValidationError
	var unchanged bool
	updated, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		if item.ActionPlan == nil || item.ActionPlan.PlanID != expectedPlanID {
			invalid = "action plan changed; refresh before editing"
			return
		}
		if item.Status != StatusDraft || item.ActionPlanApproved || !actionAttemptsAllPending(item.ActionAttempts) {
			invalid = "action plan is no longer fully pending"
			return
		}

		targetIndex := -1
		for index := range item.ActionPlan.Actions {
			if item.ActionPlan.Actions[index].ActionID == actionID {
				targetIndex = index
				break
			}
		}
		if targetIndex < 0 {
			invalid = "reply action not found"
			return
		}
		if item.ActionPlan.Actions[targetIndex].Type != ActionTypeReply {
			invalid = "only reply actions can be edited"
			return
		}
		if strings.TrimSpace(item.ActionPlan.Actions[targetIndex].Content) == content {
			unchanged = true
			return
		}

		previousPlan := cloneActionPlan(item.ActionPlan)
		previousAttempts := cloneActionAttempts(item.ActionAttempts)
		plan := cloneActionPlan(item.ActionPlan)
		plan.Actions[targetIndex].Content = content
		// Chaining the exact current plan into the canonical request makes every
		// replacement version unique, even when content is changed back.
		plan.SupersedesPlanID = expectedPlanID
		canonical := ActionPlanRequest{
			Revision:         plan.Revision,
			ForceDraft:       plan.ForceDraft,
			SupersedesPlanID: plan.SupersedesPlanID,
			Actions:          make([]ActionRequest, 0, len(plan.Actions)),
		}
		for _, action := range plan.Actions {
			canonical.Actions = append(canonical.Actions, action.ActionRequest)
		}
		hash, hashErr := CanonicalActionPlanHash(canonical)
		if hashErr != nil {
			invalid = hashErr.Error()
			return
		}
		plan.PlanHash = hash
		plan.PlanID = actionPlanID(item.ID, hash)
		validation = ValidateActionPlan(commitSub, item, plan)
		if validation != nil {
			return
		}

		attemptsByActionID := make(map[string]ActionAttempt, len(item.ActionAttempts))
		for _, attempt := range item.ActionAttempts {
			attemptsByActionID[attempt.ActionID] = attempt
		}
		replacementAttempts := make([]ActionAttempt, 0, len(plan.Actions))
		for _, action := range plan.Actions {
			attempt, exists := attemptsByActionID[action.ActionID]
			if !exists {
				invalid = fmt.Sprintf("action attempt %q not found", action.ActionID)
				return
			}
			attempt.PlanID = plan.PlanID
			attempt.PayloadHash = actionPayloadHash(action)
			replacementAttempts = append(replacementAttempts, attempt)
		}

		now := time.Now()
		item.ActionPlanHistory = append(item.ActionPlanHistory, ActionPlanRecord{
			Plan: previousPlan, Attempts: previousAttempts, ReplacedAt: now,
		})
		item.ActionPlan = plan
		item.ActionAttempts = replacementAttempts
		item.ActionPlanApproved = false
		item.ReplyDraft = actionPlanDraft(plan)
		setReplyDraftView(item, plan)
		item.Status = StatusDraft
		item.Error = ""
		item.UpdatedAt = now
	})
	if err != nil {
		return "", fmt.Errorf("replace action plan reply: %w", err)
	}
	if invalid != "" {
		return "", fmt.Errorf("inbox item %q %s", itemID, invalid)
	}
	if validation != nil {
		return "", validation
	}
	if unchanged {
		return expectedPlanID, nil
	}
	if updated == nil || updated.ActionPlan == nil {
		return "", fmt.Errorf("inbox item %q action plan replacement was not persisted", itemID)
	}
	e.emit("inbox_updated", updated)
	e.emit("action_plan_draft_ready", map[string]any{
		"id": itemID, "plan_id": updated.ActionPlan.PlanID, "send_policy": commitSub.SendPolicy,
	})
	e.emit("reply_draft_ready", map[string]any{
		"id": itemID, "draft": updated.ReplyDraft, "send_policy": commitSub.SendPolicy,
	})
	return updated.ActionPlan.PlanID, nil
}

func uniqueActionRef(plan *ActionPlan, ref string) string {
	base := strings.TrimSpace(ref)
	if base == "" {
		base = "reply"
	}
	seen := make(map[string]struct{}, len(plan.Actions))
	for _, action := range plan.Actions {
		seen[strings.TrimSpace(action.Ref)] = struct{}{}
	}
	if _, exists := seen[base]; !exists {
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", base, suffix)
		if _, exists := seen[candidate]; !exists {
			return candidate
		}
	}
}

func cloneActionAttempts(attempts []ActionAttempt) []ActionAttempt {
	payload, _ := json.Marshal(attempts)
	var cloned []ActionAttempt
	_ = json.Unmarshal(payload, &cloned)
	return cloned
}

func setReplyDraftView(item *InboxItem, plan *ActionPlan) {
	if item == nil || plan == nil {
		return
	}
	for index := len(plan.Actions) - 1; index >= 0; index-- {
		action := plan.Actions[index]
		if action.Type != ActionTypeReply {
			continue
		}
		item.ReplyQuote = action.Quote
		item.ReplyExplicitAt = len(action.AdditionalOpenIDs) > 0
		ids := append([]string(nil), action.AdditionalOpenIDs...)
		messages := actionPlanMessages(item, plan)
		for _, messageID := range action.MentionSenderMessageIDs {
			if openID := strings.TrimSpace(messages[messageID].SenderOpenID); openID != "" {
				ids = append(ids, openID)
			}
		}
		item.ReplyAtOpenIDs = normalizeOpenIDs(ids)
		return
	}
}

func actionAttemptsAllPending(attempts []ActionAttempt) bool {
	if len(attempts) == 0 {
		return false
	}
	for _, attempt := range attempts {
		if attempt.Status != ActionDeliveryPending {
			return false
		}
	}
	return true
}

func (e *Engine) validateSupersedingPlan(plan *ActionPlan) []ActionPlanProblem {
	if plan == nil || strings.TrimSpace(plan.SupersedesPlanID) == "" {
		return nil
	}
	// The durable plan index covers the full archived history; the resident
	// scan it replaced could not see rounds narrowed out of memory (L2, R4).
	previous := e.store.ItemByPlanID(plan.SupersedesPlanID)
	if previous == nil {
		return []ActionPlanProblem{{Path: "supersedes_plan_id", Reason: "unknown_plan"}}
	}
	if !isTerminalStatus(previous.Status) {
		return []ActionPlanProblem{{Path: "supersedes_plan_id", Reason: "plan_not_closed"}}
	}
	for index, action := range plan.Actions {
		for priorIndex, prior := range previous.ActionAttempts {
			if prior.Status == ActionDeliverySent && priorIndex < len(previous.ActionPlan.Actions) && externalActionPayloadHash(previous.ActionPlan.Actions[priorIndex]) == externalActionPayloadHash(action) {
				return []ActionPlanProblem{{Path: fmt.Sprintf("actions[%d]", index), Reason: "superseded_action_already_succeeded"}}
			}
		}
	}
	return nil
}

func externalActionPayloadHash(action Action) string {
	payload := action.ActionRequest
	payload.Ref = ""
	payload.DependsOn = nil
	// Internal review notes must never create a distinct external delivery.
	payload.ReviewBasis = ""
	encoded, _ := json.Marshal(payload)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (e *Engine) ExecuteActionPlan(ctx context.Context, itemID string) error {
	if err := e.checkTalkAccount(ctx, e.store.ItemSnapshot(itemID)); err != nil {
		return err
	}
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q has no action plan", itemID)
	}
	if item.ActionPlan == nil {
		return fmt.Errorf("inbox item %q has no action plan", itemID)
	}
	if actionPlanHasUnknownDelivery(item) {
		return fmt.Errorf("inbox item %q has an action with unknown delivery state; confirm in DingTalk before retrying", itemID)
	}
	sub, ok := e.actionPlanOwner(item)
	if !ok {
		return fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	if item.UserInterrupted {
		return fmt.Errorf("inbox item %q was interrupted; refusing to execute its action plan", itemID)
	}
	if validation := ValidateActionPlan(sub, actionPlanValidationItem(item, item.ActionPlanApproved), item.ActionPlan); validation != nil {
		return validation
	}
	ctx = e.pinPlatform(ctx, sub.Platform)
	if err := e.preflightPlatformPlan(ctx, sub, item); err != nil {
		return err
	}
	planID := item.ActionPlan.PlanID

	for _, action := range item.ActionPlan.Actions {
		latest := e.store.ItemSnapshot(itemID)
		if index := actionAttemptIndex(latest, action.ActionID); index >= 0 && latest.ActionAttempts[index].Status == ActionDeliverySkipped {
			continue
		}
		if dependency := skippedActionDependency(latest, action); dependency != "" {
			updated, skipErr := e.store.MutateItem(itemID, func(i *InboxItem) {
				if i.ActionPlan == nil || i.ActionPlan.PlanID != planID || i.UserInterrupted {
					return
				}
				if index := actionAttemptIndex(i, action.ActionID); index >= 0 && i.ActionAttempts[index].Status == ActionDeliveryPending {
					i.ActionAttempts[index].Status = ActionDeliverySkipped
					i.ActionAttempts[index].Error = fmt.Sprintf("dependency %q was skipped", dependency)
					i.UpdatedAt = time.Now()
				}
			})
			if skipErr != nil {
				return fmt.Errorf("skip action %q after dependency %q: %w", action.ActionID, dependency, skipErr)
			}
			e.emit("inbox_updated", updated)
			continue
		}
		if action.Type == ActionTypeReply {
			skipped, err := e.skipActionPlanReplyForOwner(ctx, sub, latest, action)
			if err != nil {
				return err
			}
			if skipped {
				continue
			}
			// Same-turn duplicate gate (G3): the last deterministic line before a
			// second reply for one turn reaches the conversation. Approval state is
			// deliberately not consulted — batch-approving both plans is exactly the
			// incident this gate exists for.
			skipped, err = e.skipActionPlanReplyForDuplicateTurn(ctx, sub, latest, action)
			if err != nil {
				return err
			}
			if skipped {
				continue
			}
			if err := e.preflightReplyAction(ctx, sub, latest, action); err != nil {
				return err
			}
		}
		if action.Type == ActionTypeAttachment {
			if err := e.preflightAttachmentAction(ctx, sub, latest, action); err != nil {
				return err
			}
		}
		claim, claimSub, approvalRequired, err := e.claimActionForDelivery(itemID, action.ActionID)
		if err != nil {
			return err
		}
		if approvalRequired {
			return nil
		}
		if claim == ActionDeliverySent {
			continue
		}
		if claim == "" {
			return nil
		}
		latest = e.store.ItemSnapshot(itemID)
		if err := dependenciesSent(latest, action); err != nil {
			return err
		}
		started := time.Now()
		if err := e.dispatchAction(ctx, claimSub, latest, action); err != nil {
			failureStatus := ActionDeliveryUnknown
			var deliveryErr *actionDeliveryError
			if errors.As(err, &deliveryErr) {
				failureStatus = deliveryErr.Status
			} else if !platformapi.IsUnknownMutation(err) {
				failureStatus = ActionDeliveryFailed
			}
			var retryHistory []SendRetryRecord
			var history platformapi.RetryHistory
			if errors.As(err, &history) {
				retryHistory = history.RetryHistory()
			}

			updated, persistErr := e.store.MutateItem(itemID, func(i *InboxItem) {
				if i.ActionPlan == nil || i.ActionPlan.PlanID != planID {
					return
				}
				if index := actionAttemptIndex(i, action.ActionID); index >= 0 {
					i.ActionAttempts[index].Status = failureStatus
					i.ActionAttempts[index].Error = err.Error()
					if len(retryHistory) > 0 {
						i.ActionAttempts[index].RetryHistory = retryHistory
					}
				}
				if !isUserFinalStatus(i.Status) {
					i.Status = StatusFailed
					i.Error = err.Error()
				}
				i.UpdatedAt = time.Now()
			})
			if persistErr != nil {
				return fmt.Errorf("action %q returned %v; persist unknown delivery state: %w", action.ActionID, err, persistErr)
			}
			e.emit("inbox_updated", updated)
			result, basis := outboundFailureBasis(ctx, err, failureStatus)
			logOutboundDelivery(updated, action.ActionID, result, basis, time.Since(started))

			return fmt.Errorf("execute action %q: %w", action.ActionID, err)
		}
		now := time.Now()
		var persisted bool

		updated, persistErr := e.store.MutateItem(itemID, func(i *InboxItem) {
			if i.ActionPlan == nil || i.ActionPlan.PlanID != planID {
				return
			}
			if index := actionAttemptIndex(i, action.ActionID); index >= 0 {
				if i.ActionAttempts[index].PlanID != planID {
					return
				}
				i.ActionAttempts[index].Status = ActionDeliverySent
				i.ActionAttempts[index].SentAt = &now
				i.ActionAttempts[index].Error = ""
			}

			i.UpdatedAt = now
			persisted = true
		})
		if persistErr != nil {
			return fmt.Errorf("action %q may have completed but sent state could not be persisted: %w", action.ActionID, persistErr)
		}
		if !persisted {
			return fmt.Errorf("action %q completed after action plan %q was replaced; reconcile delivery before continuing", action.ActionID, planID)
		}
		e.emit("inbox_updated", updated)
		logOutboundDelivery(updated, action.ActionID, outboundResultSent, outboundBasisPlatformAccepted, time.Since(started))
	}

	if e.actionPlanBeforeFinalize != nil {
		e.actionPlanBeforeFinalize(itemID, planID)
	}
	now := time.Now()
	var finalized bool

	updated, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.ActionPlan == nil || i.ActionPlan.PlanID != planID {
			return
		}
		if i.UserInterrupted {
			return
		}
		if isUserFinalStatus(i.Status) {
			return
		}
		ownerReplySkipped := i.Decision != nil && i.Decision.Action == "ignore" && i.Decision.Reasoning == ownerReplySkipReason
		_, replyBlocked := duplicateBlockedReplyAction(i)
		if ownerReplySkipped {
			if sentAt := latestPersistedActionAttemptSentAt(i); sentAt != nil {
				i.Status = StatusSent
				i.SentAt = sentAt
			} else {
				i.Status = StatusIgnored
			}
		} else if i.ActionPlan != nil && i.ActionPlan.ContinueTurn && !i.ActionPlanApproved {
			i.Status = StatusProcessing
		} else if i.AsyncExec {
			// A reply action may acknowledge that execution started, but it does
			// not close the Round while that execution still owns the result.
			i.Status = StatusProcessing
			if actionPlanHasReply(i.ActionPlan) && !replyBlocked {
				i.SentAt = &now
			}
		} else if actionPlanHasReply(i.ActionPlan) {
			if replyBlocked {
				// The round's own reply was stopped by the same-turn duplicate gate, so
				// this round delivered nothing and `sent` is not available to it — sent
				// may only follow a platform-accepted delivery. failed is the honest,
				// non-terminal state: the frozen handoff vocabulary calls it 已确认未送达,
				// and it is what keeps the operator's explicit resend reachable
				// (RetryActionPlan). Keying off actionPlanHasReply alone is the defect
				// measured on 2026-09-22: the round reported `sent` for a reply that
				// never left, and the terminal item then answered `already_sent`.
				i.Status = StatusFailed
			} else {
				i.Status = StatusSent
				i.SentAt = &now
			}
		} else {
			i.Status = StatusSent
			i.SentAt = &now
		}
		if replyBlocked {
			i.Error = duplicateOutboundBlockReasonText
		} else {
			i.Error = ""
		}
		i.UpdatedAt = now
		finalized = true
	})
	if err != nil {
		return fmt.Errorf("finalize action plan: %w", err)
	}
	if !finalized {
		return nil
	}
	e.emit("inbox_updated", updated)

	if updated.ActionPlan == nil || !updated.ActionPlan.ContinueTurn || updated.ActionPlanApproved {
		e.cleanupTriggerReactions(ctx, sub, itemID)
	}
	e.emit("action_plan_sent", map[string]any{"id": itemID, "actions": len(updated.ActionPlan.Actions)})
	ownerReplySkipped := updated.Decision != nil && updated.Decision.Action == "ignore" && updated.Decision.Reasoning == ownerReplySkipReason
	if ownerReplySkipped {
		e.emit("inbox_ignored", map[string]any{"id": itemID, "reason": ownerReplySkipReason})
	}
	if actionPlanHasSentReply(updated) {
		e.emit("reply_sent", map[string]any{"id": itemID})
		e.notifyBrowser(sub.ID, "reply_sent", "回复已发送", sub.Name+"："+truncate(updated.ReplyDraft, 50), "reply-"+itemID)
		contextText := "[订阅者已审批/发送给对方] " + updated.ReplyDraft
		if updated.Direct {
			contextText = "[订阅者已亲自直发给对方] " + updated.ReplyDraft
		}
		e.injectUserActionContext(sub, itemID, contextText, now)
	}
	e.appendSessionSummary(sub.ID, itemID)

	return nil
}

func actionPlanValidationOnlyReason(validation *ActionPlanValidationError, reason string) bool {
	return validation != nil && len(validation.Problems) == 1 && validation.Problems[0].Reason == reason
}

func actionPlanHasSentReply(item *InboxItem) bool {
	if item == nil || item.ActionPlan == nil {
		return false
	}
	for index, action := range item.ActionPlan.Actions {
		if action.Type == ActionTypeReply && index < len(item.ActionAttempts) && item.ActionAttempts[index].Status == ActionDeliverySent {
			return true
		}
	}
	return false
}

func validatePreviouslySentActions(item *InboxItem, plan *ActionPlan) []ActionPlanProblem {
	if item == nil || plan == nil {
		return nil
	}
	sentPayloads := make(map[string]struct{})
	collect := func(existing *ActionPlan, attempts []ActionAttempt) {
		if existing == nil || existing.PlanID == plan.PlanID {
			return
		}
		for index, action := range existing.Actions {
			if index < len(attempts) && attempts[index].Status == ActionDeliverySent {
				sentPayloads[externalActionPayloadHash(action)] = struct{}{}
			}
		}
	}
	collect(item.ActionPlan, item.ActionAttempts)
	for _, record := range item.ActionPlanHistory {
		collect(record.Plan, record.Attempts)
	}
	var problems []ActionPlanProblem
	for index, action := range plan.Actions {
		if _, exists := sentPayloads[externalActionPayloadHash(action)]; exists {
			problems = append(problems, ActionPlanProblem{Path: fmt.Sprintf("actions[%d]", index), Reason: "historical_action_already_succeeded"})
		}
	}
	return problems
}

func (e *Engine) approveActionPlan(ctx context.Context, itemID, expectedPlanID string) error {
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q has no action plan", itemID)
	}
	if item.ActionPlan == nil {
		return fmt.Errorf("inbox item %q has no action plan", itemID)
	}
	if actionPlanHasUnknownDelivery(item) {
		return fmt.Errorf("inbox item %q has an action with unknown delivery state; confirm in DingTalk before retrying", itemID)
	}
	if isTerminalStatus(item.Status) {
		return fmt.Errorf("inbox item %q is already %s", itemID, item.Status)
	}
	if item.Status != StatusDraft && item.Status != StatusFailed {
		return fmt.Errorf("inbox item %q cannot be approved while %s", itemID, item.Status)
	}
	if strings.TrimSpace(expectedPlanID) == "" || item.ActionPlan.PlanID != strings.TrimSpace(expectedPlanID) {
		return fmt.Errorf("inbox item %q action plan changed; refresh before approving", itemID)
	}
	if item.LegacyMissionRetired || item.MissionLink != nil {
		return errors.New("旧版事项已停止，请新建内部消息")
	}

	e.pollMu.RLock()
	if err := e.checkTalkSendOrder(item); err != nil {
		e.pollMu.RUnlock()
		return err
	}
	var stale bool

	_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.ActionPlan == nil || i.ActionPlan.PlanID != strings.TrimSpace(expectedPlanID) || i.Status != item.Status ||
			(i.Status != StatusDraft && i.Status != StatusFailed) {
			stale = true
			return
		}
		i.Status = StatusProcessing
		i.ActionPlanApproved, i.ApprovedByAgent = true, approvedByAgent(ctx)
		i.Error = ""
		i.UpdatedAt = time.Now()
	})
	e.pollMu.RUnlock()
	if err != nil {
		return fmt.Errorf("approve action plan: %w", err)
	}
	if stale {
		return fmt.Errorf("inbox item %q action plan changed; refresh before approving", itemID)
	}

	return e.ExecuteActionPlan(ctx, itemID)
}

// actionAttemptRetryable reports whether RetryActionPlan may re-arm an attempt: a
// definite delivery failure, or a reply the same-turn duplicate gate stopped — the
// blocked round's only operator-visible way back to the conversation. `sending` and
// `unknown` stay out: those go through ReconcileActionPlan first, and skipped
// attempts with any other reason (dependency skipped, owner replied) are not
// deliveries waiting to happen.
func actionAttemptRetryable(attempt ActionAttempt) bool {
	if attempt.Status == ActionDeliveryFailed || attempt.Status == ActionDeliveryPartialFailed {
		return true
	}
	return attempt.Status == ActionDeliverySkipped && attempt.DeliveryBlockedReason == DeliveryBlockedDuplicateSameTurn
}

func (e *Engine) RetryActionPlan(ctx context.Context, itemID string) error {
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q has no action plan", itemID)
	}
	if item.ActionPlan == nil {
		return fmt.Errorf("inbox item %q has no action plan", itemID)
	}
	if actionPlanHasUnknownDelivery(item) {
		return fmt.Errorf("inbox item %q has an action with unknown delivery state; confirm in DingTalk before retrying", itemID)
	}
	sub, ok := e.actionPlanOwner(item)
	if !ok {
		return fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	planID := item.ActionPlan.PlanID
	retryable := false

	updated, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.ActionPlan == nil || i.ActionPlan.PlanID != planID || i.Status != StatusFailed || isUserFinalStatus(i.Status) {
			return
		}
		if !i.ActionPlanApproved && actionPlanNeedsApproval(sub.SendPolicy, i.ActionPlan.ForceDraft, ActionPlanAuthorization{}) {
			return
		}
		hasRetryable := false
		for index := range i.ActionAttempts {
			if actionAttemptRetryable(i.ActionAttempts[index]) {
				hasRetryable = true
				break
			}
		}
		if !hasRetryable {
			return
		}

		overrideAt := time.Now()
		for index := range i.ActionAttempts {
			attempt := &i.ActionAttempts[index]
			if !actionAttemptRetryable(*attempt) {
				continue
			}
			retryable = true
			attempt.Status = ActionDeliveryPending
			attempt.Error = ""
			if attempt.DeliveryBlockedReason == DeliveryBlockedDuplicateSameTurn {
				// An operator asked for exactly this delivery, which is the one thing
				// allowed to override the same-turn gate (DO3). Stamp it on the attempt
				// and clear the block record: the reason describes a reply that was not
				// delivered, and after this retry it is no longer the current truth —
				// the item event log keeps the block itself.
				attempt.DeliveryBlockedReason = ""
				attempt.DeliveryBlockedRef = ""
				attempt.DeliveryBlockedOverrideAt = &overrideAt
			}
			if attempt.Todo != nil {
				resetFailedTodoSubstep(&attempt.Todo.Create)
				resetFailedTodoSubstep(&attempt.Todo.BackgroundComment)
				resetFailedTodoSubstep(&attempt.Todo.Reminder)
			}
		}
		if !retryable {
			return
		}
		i.Status = StatusProcessing
		i.Error = ""
		i.UpdatedAt = time.Now()
	})
	if err != nil {
		return fmt.Errorf("retry action plan: %w", err)
	}

	if !retryable {
		return fmt.Errorf("inbox item %q is not an authorized failed action plan; refresh or approve it before retrying", itemID)
	}
	e.emit("inbox_updated", updated)

	if err := e.ExecuteActionPlan(ctx, itemID); err != nil {
		return err
	}

	return nil
}

// ReconcileActionPlan records the operator's explicit check of an ambiguous
// DWS delivery before execution may continue. executed=true trusts that the
// uncertain side effect happened; false makes only the uncertain step
// retryable. Neither outcome is inferred automatically.
func (e *Engine) ReconcileActionPlan(ctx context.Context, itemID string, executed bool) error {
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return fmt.Errorf("inbox item %q has no action plan", itemID)
	}
	if item.ActionPlan == nil {
		return fmt.Errorf("inbox item %q has no action plan", itemID)
	}
	if !actionPlanHasReconcileableUnknown(item) {
		return fmt.Errorf("inbox item %q has no unknown delivery to reconcile", itemID)
	}
	if executed {
		for _, attempt := range item.ActionAttempts {
			if attempt.Todo == nil || strings.TrimSpace(attempt.ResourceID) != "" ||
				(attempt.Todo.Create.Status != ActionSubstepUnknown && attempt.Todo.Create.Status != ActionSubstepSending) {
				continue
			}
			action := actionByID(item.ActionPlan, attempt.ActionID)
			_, reminderNeeded, reminderErr := todoReminderForCreate(action)
			if reminderErr != nil || strings.TrimSpace(action.Background) != "" || reminderNeeded {
				return fmt.Errorf("todo action %q was confirmed created but has no task id; background or reminder delivery cannot be completed safely", attempt.ActionID)
			}
		}
	}

	now := time.Now()
	reconciled := false
	var recallTargets []RecallTargetRequest
	for _, attempt := range item.ActionAttempts {
		if attempt.Type != ActionTypeRecall || attempt.Status != ActionDeliveryUnknown {
			continue
		}
		if action := actionByID(item.ActionPlan, attempt.ActionID); action.RecallTarget != nil {
			recallTargets = append(recallTargets, *action.RecallTarget)
		}
	}
	relatedIDs := make([]string, 0, len(recallTargets))
	for _, target := range recallTargets {
		relatedIDs = appendUniqueStrings(relatedIDs, target.ItemID)
	}
	reconcileError := ""
	planID := item.ActionPlan.PlanID
	updated, _, err := e.store.MutateItemAndRelated(itemID, relatedIDs, nil, func(i *InboxItem, related map[string]*InboxItem) bool {
		if i.ActionPlan == nil || i.ActionPlan.PlanID != planID || isUserFinalStatus(i.Status) {
			return false
		}
		for _, target := range recallTargets {
			targetItem := related[target.ItemID]
			index := -1
			if targetItem != nil && targetItem.ActionPlan != nil && targetItem.ActionPlan.PlanID == target.PlanID {
				index = actionAttemptIndex(targetItem, target.ActionID)
			}
			if index < 0 || targetItem.ActionAttempts[index].RecallStatus != ActionDeliveryUnknown {
				reconcileError = fmt.Sprintf("recall target %q action %q changed; refresh before reconciling", target.ItemID, target.ActionID)
				return false
			}
		}
		for index := range i.ActionAttempts {
			attempt := &i.ActionAttempts[index]
			if !attempt.DeliveryUncertain && attempt.Status != ActionDeliveryUnknown {
				continue
			}
			reconciled = true
			attempt.DeliveryUncertain = false
			attempt.Error = ""
			attempt.StartedAt = nil
			if attempt.Todo != nil {
				createWasUnknown := attempt.Todo.Create.Status == ActionSubstepUnknown || attempt.Todo.Create.Status == ActionSubstepSending
				reconcileTodoSubstep(&attempt.Todo.Create, executed)
				// If creation itself was ambiguous and the operator confirms it
				// happened, there is no durable task ID with which to continue the
				// comment/reminder substeps. Close those unstarted substeps instead
				// of ever recreating the todo.
				if executed && createWasUnknown && strings.TrimSpace(attempt.ResourceID) == "" {
					skipPendingTodoSubstep(&attempt.Todo.BackgroundComment)
					skipPendingTodoSubstep(&attempt.Todo.Reminder)
				}
				reconcileTodoSubstep(&attempt.Todo.BackgroundComment, executed)
				reconcileTodoSubstep(&attempt.Todo.Reminder, executed)
				if todoProgressHasPending(attempt.Todo) {
					attempt.Status = ActionDeliveryPending
					attempt.SentAt = nil
				} else {
					attempt.Status = ActionDeliverySent
					attempt.SentAt = &now
				}
			} else if executed {
				attempt.Status = ActionDeliverySent
				attempt.SentAt = &now
			} else {
				attempt.Status = ActionDeliveryPending
				attempt.SentAt = nil
			}
		}
		if !reconciled {
			return false
		}
		i.Status = StatusProcessing
		i.Error = ""
		i.UpdatedAt = now
		if i.LegacyMissionRetired || i.MissionLink != nil {
			retireLegacyMissionItem(i, now)
		}
		for _, target := range recallTargets {
			targetItem := related[target.ItemID]
			index := actionAttemptIndex(targetItem, target.ActionID)
			attempt := &targetItem.ActionAttempts[index]
			attempt.RecallError = ""
			if executed {
				attempt.RecallStatus = ActionDeliveryRecalled
				attempt.RecalledAt = &now
			} else {
				attempt.RecallStatus = ActionDeliveryFailed
				attempt.RecallStartedAt = nil
			}
			targetItem.UpdatedAt = now
		}
		return false
	})
	if err != nil {
		return fmt.Errorf("reconcile action plan: %w", err)
	}
	if reconcileError != "" {
		return fmt.Errorf("%s", reconcileError)
	}
	if !reconciled {
		return fmt.Errorf("inbox item %q unknown delivery changed; refresh before reconciling", itemID)
	}
	e.emit("inbox_updated", updated)
	for _, target := range recallTargets {
		if targetUpdated := e.store.ItemSnapshot(target.ItemID); targetUpdated != nil {
			e.emit("inbox_updated", targetUpdated)
		}
	}
	e.emit("action_plan_reconciled", map[string]any{"id": itemID, "executed": executed})
	if updated.TalkID != "" {
		if talk := e.store.Talk(updated.TalkID); talk != nil && !talk.Active() {
			_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
				if executed && actionAttemptsAllSent(i.ActionAttempts) {
					i.Status = StatusSent
				} else {
					i.Status = StatusIgnored
				}
				i.Error = "临时监听已结束，对账只登记事实，不再执行后续动作"
			})
			return err
		}
	}
	if updated.LegacyMissionRetired || updated.MissionLink != nil {
		return nil
	}
	return e.ExecuteActionPlan(ctx, itemID)
}

func actionPlanHasReconcileableUnknown(item *InboxItem) bool {
	if item == nil {
		return false
	}
	for _, attempt := range item.ActionAttempts {
		if attempt.DeliveryUncertain || attempt.Status == ActionDeliveryUnknown {
			return true
		}
	}
	return false
}

func actionByID(plan *ActionPlan, actionID string) Action {
	if plan != nil {
		for _, action := range plan.Actions {
			if action.ActionID == actionID {
				return action
			}
		}
	}
	return Action{}
}

func skipPendingTodoSubstep(step *TodoActionSubstep) {
	if step != nil && step.Status == ActionSubstepPending {
		step.Status = ActionSubstepSkipped
		step.Error = "skipped because confirmed todo creation has no durable task id"
	}
}

func reconcileTodoSubstep(step *TodoActionSubstep, executed bool) {
	if step == nil || (step.Status != ActionSubstepUnknown && step.Status != ActionSubstepSending) {
		return
	}
	step.Error = ""
	if executed {
		step.Status = ActionSubstepSent
	} else {
		step.Status = ActionSubstepPending
	}
}

func todoProgressHasPending(progress *TodoActionProgress) bool {
	if progress == nil {
		return false
	}
	return progress.Create.Status == ActionSubstepPending ||
		progress.BackgroundComment.Status == ActionSubstepPending ||
		progress.Reminder.Status == ActionSubstepPending
}

func (e *Engine) recoverActionPlan(itemID string) error {
	before := e.store.ItemSnapshot(itemID)
	autoResumeOwnerSkipped := false
	if before != nil {
		if sub, ok := e.actionPlanOwner(before); ok {
			autoResumeOwnerSkipped = sub.SendPolicy == dingconfig.SendPolicyAuto || sub.SendPolicy == dingconfig.SendPolicyAlways
		}
	}

	updated, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		if item.ActionPlan == nil {
			return
		}
		allSent := len(item.ActionAttempts) == len(item.ActionPlan.Actions) && len(item.ActionAttempts) > 0
		unknown := false
		retryableFailure := false
		hasSkipped := false
		hasPending := false
		allSettled := len(item.ActionAttempts) == len(item.ActionPlan.Actions) && len(item.ActionAttempts) > 0
		var lastSentAt *time.Time
		for index := range item.ActionAttempts {
			attempt := &item.ActionAttempts[index]
			if attempt.Status == ActionDeliverySending && !attempt.DeliveryUncertain {
				attempt.Status = ActionDeliveryUnknown
				attempt.Error = "daemon restarted while action delivery was in progress"
			}
			if attempt.Todo != nil {
				markSendingTodoSubstepUnknown(&attempt.Todo.Create)
				markSendingTodoSubstepUnknown(&attempt.Todo.BackgroundComment)
				markSendingTodoSubstepUnknown(&attempt.Todo.Reminder)
			}
			if attempt.Status != ActionDeliverySent {
				allSent = false
			}
			if attempt.DeliveryUncertain || attempt.Status == ActionDeliveryUnknown {
				unknown = true
			}
			if attempt.Status == ActionDeliverySkipped {
				hasSkipped = true
			}
			if attempt.Status == ActionDeliveryPending {
				hasPending = true
			}
			if !attempt.DeliveryUncertain && (attempt.Status == ActionDeliveryFailed || attempt.Status == ActionDeliveryPartialFailed) {
				retryableFailure = true
			}
			if attempt.Status != ActionDeliverySent && attempt.Status != ActionDeliverySkipped {
				allSettled = false
			}
			if attempt.SentAt != nil && (lastSentAt == nil || attempt.SentAt.After(*lastSentAt)) {
				at := *attempt.SentAt
				lastSentAt = &at
			}
		}
		now := time.Now()
		switch {
		case allSent:
			if continuedReplyPlan(item) {
				item.Status = StatusProcessing
				item.SentAt = nil
			} else {
				item.Status = StatusSent
				item.SentAt = lastSentAt
				if item.SentAt == nil {
					item.SentAt = &now
				}
			}
			item.Error = ""
		case unknown:
			item.Status = StatusFailed
			item.Error = "进程重启时外部操作正在投递，结果未知；请先到钉钉核对，不会自动重试"
		case retryableFailure:
			item.Status = StatusFailed
			item.Error = "进程重启前存在明确失败的步骤；可安全重试未开始或明确失败的步骤"
		case autoResumeOwnerSkipped && hasSkipped && (hasPending || allSettled) && item.Decision != nil && item.Decision.Action == "ignore" && item.Decision.Reasoning == ownerReplySkipReason:
			item.Status = StatusProcessing
			item.Error = ""
		default:
			// No action was in flight, so the remaining pending actions are safe
			// to continue only after an explicit approval. Restoring draft makes
			// that continuation reachable without inventing a retryable failure.
			item.Status = StatusDraft
			item.Error = "进程重启导致操作计划中断；未开始的步骤仍需重新审批后继续"
		}
		item.UpdatedAt = now
	})
	if err != nil {
		return fmt.Errorf("recover action plan: %w", err)
	}
	e.emit("inbox_updated", updated)

	return nil
}

func markSendingTodoSubstepUnknown(substep *TodoActionSubstep) {
	if substep != nil && substep.Status == ActionSubstepSending {
		substep.Status = ActionSubstepUnknown
		substep.Error = "daemon restarted while todo substep was in progress"
	}
}

func (e *Engine) claimAction(itemID, actionID string) (ActionDeliveryStatus, error) {
	status, _, _, err := e.claimActionForDelivery(itemID, actionID)
	return status, err
}

// claimActionForDelivery is the policy/action linearization point. The config
// read lease spans the durable pending->sending transition, so a config PUT
// that has already returned must be observed before any external side effect
// can be claimed. Once sending is claimed, that exact snapshot travels with
// the dispatch instead of being re-read mid-action.
func (e *Engine) claimActionForDelivery(itemID, actionID string) (ActionDeliveryStatus, dingconfig.SubscriptionConfig, bool, error) {
	if e.beforeOutboundActionClaim != nil {
		e.beforeOutboundActionClaim("action_plan", itemID, actionID)
	}
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return "", dingconfig.SubscriptionConfig{}, false, fmt.Errorf("inbox item %q not found", itemID)
	}
	e.pollMu.RLock()
	sub, ok := e.actionPlanOwnerLocked(item)
	if !ok {
		e.pollMu.RUnlock()

		return "", dingconfig.SubscriptionConfig{}, false, fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	if err := e.checkTalkSendOrder(item); err != nil {
		e.pollMu.RUnlock()
		return "", sub, false, err
	}

	if policyErr := e.subscriptionMessagePolicy(item); policyErr != nil {
		e.pollMu.RUnlock()
		_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
			if !isTerminalStatus(i.Status) {
				i.Status = StatusDraft
				i.Error = policyErr.Error()
			}
		})
		if err != nil {
			return "", sub, false, err
		}
		return "", sub, true, nil
	}
	if reason, err := e.missionDeliveryRefusal(item, actionID); err != nil || reason != "" {
		e.pollMu.RUnlock()
		if err != nil {
			return "", sub, false, fmt.Errorf("check mission before delivery: %w", err)
		}
		blocked, err := e.store.blockMissionDelivery(context.Background(), itemID, reason)
		if err != nil {
			return "", sub, false, fmt.Errorf("block mission delivery: %w", err)
		}
		e.emit("inbox_updated", blocked)
		return "", sub, true, nil
	}
	var claimed ActionDeliveryStatus
	var terminal bool
	var interrupted bool
	var approvalRequired bool
	var newlyGated bool
	var validation *ActionPlanValidationError
	// A talk starts listening before sending. Fix the first attempt's lower
	// boundary only when this claim is authorized to leave approval.
	if item.TalkID != "" && item.ActionPlan != nil && (item.ActionPlanApproved || !actionPlanNeedsApproval(sub.SendPolicy, item.ActionPlan.ForceDraft, ActionPlanAuthorization{})) {
		_, boundaryErr := e.store.MutateTalk(item.TalkID, func(t *TalkRecord) error {
			if t.StartItemID == itemID && t.SendStartedAt == 0 {
				t.SendStartedAt = time.Now().UnixMilli()
			}
			return nil
		})
		if boundaryErr != nil {
			e.pollMu.RUnlock()
			return "", sub, false, boundaryErr
		}
	}

	updated, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.UserInterrupted {
			interrupted = true
			return
		}
		if isUserFinalStatus(i.Status) {
			terminal = true
			return
		}
		if i.ActionPlan == nil {
			return
		}
		index := actionAttemptIndex(i, actionID)
		if index < 0 {
			return
		}
		claimed = i.ActionAttempts[index].Status
		switch claimed {
		case ActionDeliveryPending:

			validation = ValidateActionPlan(sub, i, i.ActionPlan)
			if validation != nil {
				return
			}
			if !i.ActionPlanApproved && actionPlanNeedsApproval(sub.SendPolicy, i.ActionPlan.ForceDraft, ActionPlanAuthorization{}) {
				approvalRequired = true
				claimed = ""
				if i.Status != StatusDraft {
					newlyGated = true
					i.Status = StatusDraft
					i.Error = ""
					i.UpdatedAt = time.Now()
				}
				return
			}
			now := time.Now()
			i.ActionAttempts[index].Status = ActionDeliverySending
			i.ActionAttempts[index].StartedAt = &now
			i.ActionAttempts[index].Error = ""
		case ActionDeliverySent:
		default:
			return
		}
		i.UpdatedAt = time.Now()
	})

	e.pollMu.RUnlock()
	if err != nil {
		return "", dingconfig.SubscriptionConfig{}, false, fmt.Errorf("claim action %q: %w", actionID, err)
	}
	if validation != nil {
		return "", dingconfig.SubscriptionConfig{}, false, validation
	}

	if approvalRequired {
		if newlyGated && updated != nil && updated.Status == StatusDraft {
			e.emit("inbox_updated", updated)
			e.emit("action_plan_draft_ready", map[string]any{"id": itemID, "plan_id": updated.ActionPlan.PlanID, "send_policy": sub.SendPolicy})
			e.emit("reply_draft_ready", map[string]any{"id": itemID, "draft": updated.ReplyDraft, "send_policy": sub.SendPolicy})
			e.notifyBrowser(sub.ID, "draft_ready", "操作待审批", sub.Name, "draft-"+itemID)
		}

		return "", sub, true, nil
	}
	if terminal {
		return "", sub, false, nil
	}
	if interrupted {
		return "", dingconfig.SubscriptionConfig{}, false, fmt.Errorf("inbox item %q was interrupted; refusing to claim action %q", itemID, actionID)
	}
	switch claimed {
	case ActionDeliveryPending:
		return ActionDeliverySending, sub, false, nil
	case ActionDeliverySent:
		return ActionDeliverySent, sub, false, nil
	case ActionDeliveryUnknown:
		return "", dingconfig.SubscriptionConfig{}, false, fmt.Errorf("action %q has unknown delivery state", actionID)
	case ActionDeliverySending:
		return "", dingconfig.SubscriptionConfig{}, false, fmt.Errorf("action %q is already sending", actionID)
	case ActionDeliveryFailed:
		return "", dingconfig.SubscriptionConfig{}, false, fmt.Errorf("action %q failed and requires an explicit retry", actionID)
	default:
		return "", dingconfig.SubscriptionConfig{}, false, fmt.Errorf("action %q attempt not found", actionID)
	}
}

func actionPlanNeedsApproval(sendPolicy string, forceDraft bool, authorization ActionPlanAuthorization) bool {
	if authorization.HumanAuthorized {
		return false
	}
	return sendPolicy == dingconfig.SendPolicyApproval || (sendPolicy == dingconfig.SendPolicyAuto && forceDraft)
}

func existingActionPlanResult(item *InboxItem) ActionPlanResult {
	result := ActionPlanResult{CurrentRevision: item.CurrentRevision()}
	for _, attempt := range item.ActionAttempts {
		if attempt.DeliveryUncertain {
			result.Status = "reconcile_required"
			return result
		}
		switch attempt.Status {
		case ActionDeliverySending, ActionDeliveryUnknown:
			result.Status = "reconcile_required"
			return result
		case ActionDeliveryFailed, ActionDeliveryPartialFailed:
			result.Status = "failed"
			return result
		case ActionDeliverySkipped:
			// A reply this gate stopped was never delivered, whatever the round's
			// status says: records written before the 2026-09-22 fix carry `sent`
			// here, and this mapping feeds the program-notification face, whose
			// frozen contract reserves `sent` for platform-accepted deliveries.
			// Only the gate's own reason counts — a reply skipped because a
			// dependency was skipped is a different story with its own outcome.
			if attempt.DeliveryBlockedReason == DeliveryBlockedDuplicateSameTurn {
				result.Status = "failed"
				return result
			}
		}
	}
	switch item.Status {
	case StatusDraft:
		result.Status = "draft_created"
	case StatusSent:
		result.Status = "sent"
	case StatusIgnored:
		result.Status = "ignored"
	case StatusFailed:
		result.Status = "failed"
	default:
		result.Status = "accepted"
	}
	return result
}

func actionPlanValidationIsStale(validation *ActionPlanValidationError) bool {
	if validation == nil {
		return false
	}
	for _, problem := range validation.Problems {
		if problem.Path == "revision" || problem.Reason == "stale_revision" || problem.Reason == "stale_plan" {
			return true
		}
	}
	return false
}

func actionPlanDraft(plan *ActionPlan) string {
	if plan == nil {
		return ""
	}
	var parts []string
	for _, action := range plan.Actions {
		if action.Type == ActionTypeReply && strings.TrimSpace(action.Content) != "" {
			parts = append(parts, strings.TrimSpace(action.Content))
		}
	}
	return strings.Join(parts, "\n\n")
}

func actionPlanHasReply(plan *ActionPlan) bool {
	if plan == nil {
		return false
	}
	for _, action := range plan.Actions {
		if action.Type == ActionTypeReply {
			return true
		}
	}
	return false
}

func actionPlanHasUnknownDelivery(item *InboxItem) bool {
	if item == nil {
		return false
	}
	for _, attempt := range item.ActionAttempts {
		if attempt.DeliveryUncertain || attempt.Status == ActionDeliveryUnknown || attempt.Status == ActionDeliverySending {
			return true
		}
	}
	return false
}

func actionPlanHasSendingDelivery(item *InboxItem) bool {
	if item == nil {
		return false
	}
	for _, attempt := range item.ActionAttempts {
		if attempt.Status == ActionDeliverySending {
			return true
		}
	}
	return false
}

func actionPlanHasDefiniteFailure(item *InboxItem) bool {
	if item == nil || item.ActionPlan == nil {
		return false
	}
	for _, attempt := range item.ActionAttempts {
		if !attempt.DeliveryUncertain && (attempt.Status == ActionDeliveryFailed || attempt.Status == ActionDeliveryPartialFailed) {
			return true
		}
	}
	return false
}

func actionAttemptIndex(item *InboxItem, actionID string) int {
	if item == nil {
		return -1
	}
	for index := range item.ActionAttempts {
		if item.ActionAttempts[index].ActionID == actionID {
			return index
		}
	}
	return -1
}

func actionAttemptsAllSent(attempts []ActionAttempt) bool {
	if len(attempts) == 0 {
		return false
	}
	for _, attempt := range attempts {
		if attempt.Status != ActionDeliverySent {
			return false
		}
	}
	return true
}

func dependenciesSent(item *InboxItem, action Action) error {
	if item == nil || item.ActionPlan == nil {
		return fmt.Errorf("action plan is unavailable")
	}
	refToActionID := make(map[string]string, len(item.ActionPlan.Actions))
	for _, candidate := range item.ActionPlan.Actions {
		refToActionID[candidate.Ref] = candidate.ActionID
	}
	for _, dependency := range action.DependsOn {
		actionID := refToActionID[dependency]
		index := actionAttemptIndex(item, actionID)
		if index < 0 || item.ActionAttempts[index].Status != ActionDeliverySent {
			return fmt.Errorf("action %q dependency %q is not sent", action.ActionID, dependency)
		}
	}
	return nil
}

// preflightReplyAction resolves the write profile before the durable
// pending->sending claim. Profile selection is a prerequisite, not an
// uncertain delivery result: an ambiguous or unavailable profile must leave
// the attempt pending so it can be retried after configuration is corrected.
func (e *Engine) preflightReplyAction(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	_, err := e.prepareReply(ctx, sub, item, action)
	if err != nil {
		return fmt.Errorf("prepare reply: %w", err)
	}
	return nil
}

func skippedActionDependency(item *InboxItem, action Action) string {
	if item == nil || item.ActionPlan == nil {
		return ""
	}
	refToActionID := make(map[string]string, len(item.ActionPlan.Actions))
	for _, candidate := range item.ActionPlan.Actions {
		refToActionID[candidate.Ref] = candidate.ActionID
	}
	for _, dependency := range action.DependsOn {
		if index := actionAttemptIndex(item, refToActionID[dependency]); index >= 0 && item.ActionAttempts[index].Status == ActionDeliverySkipped {
			return dependency
		}
	}
	return ""
}

func actionPayloadHash(action Action) string {
	payload, _ := json.Marshal(action.ActionRequest)
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}

func cloneActionPlan(plan *ActionPlan) *ActionPlan {
	if plan == nil {
		return nil
	}
	payload, err := json.Marshal(plan)
	if err != nil {
		return nil
	}
	var cloned ActionPlan
	if err := json.Unmarshal(payload, &cloned); err != nil {
		return nil
	}
	return &cloned
}
