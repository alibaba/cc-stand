package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const replyBindingWindow = 15 * time.Minute

type RecallableAction struct {
	ItemID       string               `json:"item_id"`
	PlanID       string               `json:"plan_id"`
	ActionID     string               `json:"action_id"`
	Content      string               `json:"content"`
	SentAt       *time.Time           `json:"sent_at,omitempty"`
	RecallReady  bool                 `json:"recall_ready"`
	RecallStatus ActionDeliveryStatus `json:"recall_status,omitempty"`
	RecallError  string               `json:"recall_error,omitempty"`
	Direct       bool                 `json:"direct,omitempty"`
}

func actionDeliveryUUID(itemID, planID, actionID string) string {
	sum := sha256.Sum256([]byte(itemID + "\x00" + planID + "\x00" + actionID))
	hexValue := hex.EncodeToString(sum[:16])
	return fmt.Sprintf("%s-%s-%s-%s-%s", hexValue[:8], hexValue[8:12], hexValue[12:16], hexValue[16:20], hexValue[20:32])
}

func outboundContentHash(content string) string {
	sum := sha256.Sum256([]byte(normalizeContent(content)))
	return hex.EncodeToString(sum[:])
}

// replyAttemptMatchesContent also accepts the platform-rendered mention form,
// but only when the persisted intent hash still matches the reconstructed wire
// text. It cannot associate edited plans or bare reply bodies with a send.
func (e *Engine) replyAttemptMatchesContent(sub dingconfig.SubscriptionConfig, item *InboxItem, attempt ActionAttempt, content string) bool {
	if attempt.OutboundContentHash == outboundContentHash(content) {
		return true
	}
	if item == nil || item.ActionPlan == nil {
		return false
	}
	for _, action := range item.ActionPlan.Actions {
		if action.ActionID != attempt.ActionID || action.Type != ActionTypeReply {
			continue
		}
		out, err := e.replyOutbound(sub, item, action)
		if err != nil || len(out.Mentions) == 0 {
			return false
		}
		disclosure := e.aiDisclosureFor(sub).text
		wire := formatOutboundContent(sub, out.Original, out.Text, out.Mentions, disclosure)
		if outboundContentHash(wire) != attempt.OutboundContentHash {
			return false
		}
		return isOutboundEcho(content, responseActionEchoes(wire, action.Content, out.Mentions, actionPlanMessages(item, item.ActionPlan), disclosure))
	}
	return false
}

func (e *Engine) persistReplyBindingIntent(itemID, actionID, deliveryUUID, conversationID, profile, profileTag, content string) error {
	_, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		if index := actionAttemptIndex(item, actionID); index >= 0 {
			attempt := &item.ActionAttempts[index]
			attempt.DeliveryUUID = strings.TrimSpace(deliveryUUID)
			attempt.RemoteConversationID = strings.TrimSpace(conversationID)
			attempt.RemoteProfile = strings.TrimSpace(profile)
			attempt.RemoteProfileTag = strings.TrimSpace(profileTag)
			attempt.OutboundContentHash = outboundContentHash(content)
			noteProvisionalSendAudit(item, attempt)
		}
	})
	if err != nil {
		return fmt.Errorf("persist reply binding intent: %w", err)
	}
	return nil
}

func (e *Engine) persistReplyReceipt(itemID, actionID string, receipt platformapi.SendReceipt) error {
	_, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		if index := actionAttemptIndex(item, actionID); index >= 0 {
			attempt := &item.ActionAttempts[index]
			attempt.RemoteTaskID = strings.TrimSpace(receipt.OpenTaskID)
			if attempt.RemoteConversationID == "" {
				attempt.RemoteConversationID = strings.TrimSpace(receipt.ConversationID)
			}
			attempt.RemoteProfile = strings.TrimSpace(receipt.Profile)
			applySendReceiptAudit(item, attempt, receipt)
		}
	})
	if err != nil {
		return fmt.Errorf("persist reply receipt: %w", err)
	}
	return nil
}

func (e *Engine) bindOutboundMessage(sub dingconfig.SubscriptionConfig, message platformapi.Message) {
	if strings.TrimSpace(message.OpenMessageID) == "" || strings.TrimSpace(message.ConversationID) == "" || !message.IsSelf || message.CreateTimeUnixMilli == 0 {
		return
	}
	messageAt := time.UnixMilli(message.CreateTimeUnixMilli)
	type candidate struct{ itemID, actionID string }
	var candidates []candidate
	for _, item := range e.store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard) {
		for _, attempt := range item.ActionAttempts {
			if attempt.Type != ActionTypeReply || (attempt.Status != ActionDeliverySending && attempt.Status != ActionDeliverySent) || attempt.RemoteMessageID != "" || attempt.RemoteConversationID != message.ConversationID || attempt.RemoteProfileTag != strings.TrimSpace(message.Profile) {
				continue
			}
			referenceAt := attempt.SentAt
			if attempt.Status == ActionDeliverySending {
				referenceAt = attempt.StartedAt
			}
			if referenceAt == nil {
				continue
			}
			if delta := messageAt.Sub(*referenceAt); delta < -replyBindingWindow || delta > replyBindingWindow {
				continue
			}
			if !e.replyAttemptMatchesContent(sub, item, attempt, message.Content) {
				continue
			}
			candidates = append(candidates, candidate{item.ID, attempt.ActionID})
		}
	}
	if len(candidates) != 1 {
		return
	}
	bound, err := e.store.MutateItem(candidates[0].itemID, func(item *InboxItem) {
		if index := actionAttemptIndex(item, candidates[0].actionID); index >= 0 && item.ActionAttempts[index].RemoteMessageID == "" {
			item.ActionAttempts[index].RemoteMessageID = message.OpenMessageID
			item.UpdatedAt = time.Now()
		}
	})
	if err == nil {
		e.emit("inbox_updated", bound)
	}
}

func (e *Engine) prepareRecallActions(sub dingconfig.SubscriptionConfig, plan *ActionPlan) []ActionPlanProblem {
	var problems []ActionPlanProblem
	for index := range plan.Actions {
		action := &plan.Actions[index]
		if action.Type != ActionTypeRecall || action.RecallTarget == nil {
			continue
		}
		base := fmt.Sprintf("actions[%d].recall_target", index)
		targetItem := e.store.ItemSnapshot(strings.TrimSpace(action.RecallTarget.ItemID))
		if targetItem == nil || targetItem.SubscriptionID != sub.ID {
			problems = append(problems, ActionPlanProblem{Path: base, Reason: "target_not_found_in_subscription"})
			continue
		}
		if targetItem.ActionPlan == nil || targetItem.ActionPlan.PlanID != strings.TrimSpace(action.RecallTarget.PlanID) {
			problems = append(problems, ActionPlanProblem{Path: base + ".target_plan_id", Reason: "target_plan_not_found"})
			continue
		}
		attemptIndex := actionAttemptIndex(targetItem, strings.TrimSpace(action.RecallTarget.ActionID))
		if attemptIndex < 0 || attemptIndex >= len(targetItem.ActionPlan.Actions) {
			problems = append(problems, ActionPlanProblem{Path: base + ".target_action_id", Reason: "target_action_not_found"})
			continue
		}
		attempt := targetItem.ActionAttempts[attemptIndex]
		targetAction := targetItem.ActionPlan.Actions[attemptIndex]
		if attempt.Type != ActionTypeReply || targetAction.Type != ActionTypeReply || attempt.Status != ActionDeliverySent {
			problems = append(problems, ActionPlanProblem{Path: base + ".target_action_id", Reason: "target_is_not_sent_reply"})
			continue
		}
		if attempt.RemoteMessageID == "" || attempt.RemoteConversationID == "" {
			problems = append(problems, ActionPlanProblem{Path: base + ".target_action_id", Reason: "remote_message_not_bound"})
			continue
		}
		if attempt.RecallStatus == ActionDeliveryRecalled {
			problems = append(problems, ActionPlanProblem{Path: base + ".target_action_id", Reason: "already_recalled"})
			continue
		}
		if attempt.RecallStatus == ActionDeliveryRecalling || attempt.RecallStatus == ActionDeliveryUnknown {
			problems = append(problems, ActionPlanProblem{Path: base + ".target_action_id", Reason: "recall_requires_reconciliation"})
			continue
		}
		action.ResolvedRecallMessageID = attempt.RemoteMessageID
		action.ResolvedRecallConversationID = attempt.RemoteConversationID
		action.ResolvedRecallProfile = firstNonEmpty(attempt.RemoteProfile, targetItem.Source.Profile)
	}
	return problems
}

func (e *Engine) sendRecallAction(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	target := action.RecallTarget
	if target == nil {
		return fmt.Errorf("recall target is required")
	}
	adapter := capabilityForContext[platformapi.Recaller](ctx, e, sub.Platform)
	if adapter == nil {
		return fmt.Errorf("platform %q not configured", sub.Platform)
	}
	now := time.Now()
	claimed := false
	alreadyRecalled := false
	claimError := ""
	_, err := e.store.MutateItem(target.ItemID, func(targetItem *InboxItem) {
		index := actionAttemptIndex(targetItem, target.ActionID)
		if index < 0 || targetItem.ActionPlan == nil || targetItem.ActionPlan.PlanID != target.PlanID {
			claimError = "recall target changed after plan validation"
			return
		}
		attempt := &targetItem.ActionAttempts[index]
		switch attempt.RecallStatus {
		case "", ActionDeliveryFailed:
			attempt.RecallStatus = ActionDeliveryRecalling
			attempt.RecallStartedAt = &now
			attempt.RecallError = ""
			targetItem.UpdatedAt = now
			claimed = true
		case ActionDeliveryRecalled:
			alreadyRecalled = true
		case ActionDeliveryRecalling:
			claimError = "message recall is already in progress"
		case ActionDeliveryUnknown:
			claimError = "message recall has unknown result and requires reconciliation"
		default:
			claimError = "message recall has invalid state " + string(attempt.RecallStatus)
		}
	})
	if err != nil {
		return fmt.Errorf("persist recalling state: %w", err)
	}
	if alreadyRecalled {
		return nil
	}
	if !claimed {
		return &actionDeliveryError{Status: ActionDeliveryFailed, Err: fmt.Errorf("%s", claimError)}
	}
	err = adapter.Recall(ctx, action.ResolvedRecallProfile, action.ResolvedRecallConversationID, action.ResolvedRecallMessageID)
	status := ActionDeliveryRecalled
	errorText := ""
	deliveryStatus := ActionDeliveryUnknown
	if err != nil {
		status = ActionDeliveryUnknown
		if !platformapi.IsUnknownMutation(err) {
			status = ActionDeliveryFailed
			deliveryStatus = ActionDeliveryFailed
			errorText = "platform recall was rejected"
		} else if errors.Is(err, context.DeadlineExceeded) {
			errorText = context.DeadlineExceeded.Error()
		} else if errors.Is(err, context.Canceled) {
			errorText = context.Canceled.Error()
		} else {
			errorText = "platform recall result is unknown; verify in the conversation"
		}
		err = errors.New(errorText)
	}
	if item == nil {
		return fmt.Errorf("recall action owner is required")
	}
	updated, _, persistErr := e.store.MutateItemAndRelated(item.ID, []string{target.ItemID}, nil, func(planItem *InboxItem, related map[string]*InboxItem) bool {
		targetItem := related[target.ItemID]
		if targetItem != nil {
			if index := actionAttemptIndex(targetItem, target.ActionID); index >= 0 {
				attempt := &targetItem.ActionAttempts[index]
				attempt.RecallStatus = status
				attempt.RecallError = errorText
				if status == ActionDeliveryRecalled {
					attempt.RecalledAt = &now
				}
				targetItem.UpdatedAt = time.Now()
			}
		}
		if index := actionAttemptIndex(planItem, action.ActionID); index >= 0 {
			attempt := &planItem.ActionAttempts[index]
			attempt.Status = deliveryStatus
			attempt.Error = errorText
			if status == ActionDeliveryRecalled {
				attempt.Status = ActionDeliverySent
				attempt.SentAt = &now
				attempt.Error = ""
			}
		}
		planItem.UpdatedAt = time.Now()
		return false
	})
	if persistErr != nil {
		return fmt.Errorf("recall returned %v; persist recall state: %w", err, persistErr)
	}
	e.emit("inbox_updated", updated)
	targetUpdated := e.store.ItemSnapshot(target.ItemID)
	e.emit("inbox_updated", targetUpdated)
	if targetUpdated != nil {
		e.appendSessionSummary(targetUpdated.SubscriptionID, target.ItemID)
	}
	if err != nil {
		return &actionDeliveryError{Status: deliveryStatus, Err: err}
	}
	return nil
}

func (e *Engine) RecallableActions(subscriptionID string) []RecallableAction {
	var result []RecallableAction
	for _, item := range e.store.ListInboxForSubscriptionFor(subscriptionID, InboxReadPurposeUIList) {
		if item.ActionPlan == nil {
			continue
		}
		for index, attempt := range item.ActionAttempts {
			if attempt.Type != ActionTypeReply || attempt.Status != ActionDeliverySent || index >= len(item.ActionPlan.Actions) {
				continue
			}
			result = append(result, RecallableAction{ItemID: item.ID, PlanID: attempt.PlanID, ActionID: attempt.ActionID, Content: item.ActionPlan.Actions[index].Content, SentAt: attempt.SentAt, RecallReady: attempt.RemoteMessageID != "" && attempt.RemoteConversationID != "", RecallStatus: attempt.RecallStatus, RecallError: attempt.RecallError, Direct: item.Direct})
		}
	}
	return result
}

func (e *Engine) RecallSentAction(ctx context.Context, target RecallTargetRequest) (*InboxItem, error) {
	targetItem := e.store.ItemSnapshot(strings.TrimSpace(target.ItemID))
	if targetItem == nil {
		return nil, fmt.Errorf("target inbox item %q not found", target.ItemID)
	}
	sub, ok := e.subscription(targetItem.SubscriptionID)
	if !ok {
		return nil, fmt.Errorf("subscription %q not found", targetItem.SubscriptionID)
	}
	now := time.Now()
	item := newRoundItem(sub, nil, []UserInstruction{{At: now, Content: "用户在 Web 控制台确认撤回已发送回复"}})
	item.ID = sub.ID + "-recall-" + fmt.Sprintf("%x", now.UnixNano())
	item.ConsoleOrigin = true
	item.Direct = true
	request := ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{Ref: "console-recall", Type: ActionTypeRecall, RecallTarget: &target}}}
	plan, err := NormalizeActionPlan(item.ID, item, request)
	if err != nil {
		return nil, err
	}
	if validation := ValidateActionPlan(sub, item, plan); validation != nil {
		return nil, validation
	}
	if problems := e.prepareRecallActions(sub, plan); len(problems) > 0 {
		return nil, &ActionPlanValidationError{CurrentRevision: item.CurrentRevision(), Problems: problems}
	}
	if err := e.store.UpsertItem(item); err != nil {
		return nil, err
	}
	e.emit("inbox_created", item)
	result, err := e.SubmitActionPlan(ctx, item.ID, request, ActionPlanAuthorization{HumanAuthorized: true, IndependentItem: true})
	if err != nil {
		return nil, err
	}
	if result.Status != "sent" {
		return nil, fmt.Errorf("recall action plan returned %s", result.Status)
	}
	return e.store.ItemSnapshot(item.ID), nil
}
