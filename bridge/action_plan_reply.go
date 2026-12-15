package bridge

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func (e *Engine) skipActionPlanReplyForOwner(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) (bool, error) {
	if item == nil || item.ActionPlan == nil || item.ActionPlanApproved || isUserFinalStatus(item.Status) ||
		(sub.SendPolicy != dingconfig.SendPolicyAuto && sub.SendPolicy != dingconfig.SendPolicyAlways) ||
		!sub.ShouldSkipOwnerReplied() || !e.ownerRepliedSinceTrigger(ctx, sub, item) {
		return false, nil
	}
	planID := item.ActionPlan.PlanID

	committed := false
	updated, err := e.store.MutateItem(item.ID, func(i *InboxItem) {
		if i.ActionPlan == nil || i.ActionPlan.PlanID != planID || i.ActionPlanApproved || i.UserInterrupted || isUserFinalStatus(i.Status) {
			return
		}
		index := actionAttemptIndex(i, action.ActionID)
		if index < 0 || i.ActionAttempts[index].Status != ActionDeliveryPending {
			return
		}
		i.ActionAttempts[index].Status = ActionDeliverySkipped
		i.ActionAttempts[index].Error = ownerReplySkipReason
		i.Decision = &Decision{Action: "ignore", Reasoning: ownerReplySkipReason}
		i.UpdatedAt = time.Now()
		committed = true
	})
	if err != nil {
		return false, fmt.Errorf("apply action plan owner-reply guard: %w", err)
	}
	if !committed {
		return false, nil
	}
	e.appendEvent(item.ID, EventRecord{At: time.Now(), Role: "system", Type: agentruntime.EventText, Content: "skipped_owner_replied: " + ownerReplySkipReason})
	e.emit("inbox_updated", updated)
	return true, nil
}

func latestPersistedActionAttemptSentAt(item *InboxItem) *time.Time {
	if item == nil {
		return nil
	}
	latest := latestActionAttemptSentAt(item.ActionAttempts)
	for _, record := range item.ActionPlanHistory {
		candidate := latestActionAttemptSentAt(record.Attempts)
		if candidate != nil && (latest == nil || candidate.After(*latest)) {
			value := *candidate
			latest = &value
		}
	}
	return latest
}

func (e *Engine) dispatchAction(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	switch action.Type {
	case ActionTypeReply:
		return e.sendReplyAction(ctx, sub, item, action)
	case ActionTypeReact, ActionTypeReactText, ActionTypeUnreact:
		return e.sendReactionAction(ctx, sub, item, action)
	case ActionTypeTodoCreate, ActionTypeTodoUpdate, ActionTypeTodoDone:
		return e.sendTodoAction(ctx, sub, item, action)
	case ActionTypeRecall:
		return e.sendRecallAction(ctx, sub, item, action)
	case ActionTypeAttachment:
		return e.sendAttachmentAction(ctx, sub, item, action)
	default:
		return fmt.Errorf("unsupported action type %q", action.Type)
	}
}

// replyAnchorFromMentions 用 mention_sender_message_ids 找回提问人的原消息。
//
// 群订阅下模型被要求普通 reply 省略 anchor_message_id，多问题同批时用
// mention_sender_message_ids 指向实际提问者。缺 anchor 时若不做这一步，
// 投递层拿不到提问人/问题，多客户同批容易串人。mention 是模型已经指向过的人，
// 优先按它锚定；拿不到可用消息时保持原有空锚点行为。
func replyAnchorFromMentions(item *InboxItem, action Action) (platformapi.Message, bool) {
	if item == nil || len(action.MentionSenderMessageIDs) == 0 {
		return platformapi.Message{}, false
	}
	messages := actionPlanMessages(item, item.ActionPlan)
	for _, rawID := range action.MentionSenderMessageIDs {
		message, exists := messages[strings.TrimSpace(rawID)]
		if !exists || message.IsSelf || strings.TrimSpace(message.Content) == "" {
			continue
		}
		return message, true
	}
	return platformapi.Message{}, false
}

func (e *Engine) replyOutbound(sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) (platformapi.Outbound, error) {
	messages := actionPlanMessages(item, item.ActionPlan)
	anchor, ok := messages[action.AnchorMessageID]
	allowAnchorless := strings.TrimSpace(action.AnchorMessageID) == ""
	if !ok && !allowAnchorless {
		return platformapi.Outbound{}, fmt.Errorf("reply action %q anchor message %q not found", action.ActionID, action.AnchorMessageID)
	}
	if !ok {
		if mentioned, found := replyAnchorFromMentions(item, action); found {
			anchor, ok = mentioned, true
		}
	}
	if sub.Source.Type == "user" {
		if openID := resolveDirectReplyOpenID(sub, item, anchor, ok); openID != "" {
			anchor.SenderOpenID = openID
			anchor.IsSelf = false
		}
	}
	atOpenIDs := make([]string, 0, len(action.MentionSenderMessageIDs)+len(action.AdditionalOpenIDs))
	for _, messageID := range action.MentionSenderMessageIDs {
		message, exists := messages[messageID]
		if !exists || strings.TrimSpace(message.SenderOpenID) == "" {
			return platformapi.Outbound{}, fmt.Errorf("reply action %q mention message %q has no sender", action.ActionID, messageID)
		}
		atOpenIDs = append(atOpenIDs, message.SenderOpenID)
	}
	atOpenIDs = append(atOpenIDs, action.AdditionalOpenIDs...)
	atOpenIDs = normalizeOpenIDs(atOpenIDs)

	disclosure := e.aiDisclosureFor(sub)
	return platformapi.Outbound{Source: sub.Source, Original: anchor, Text: action.Content, Mentions: atOpenIDs, Quote: action.Quote, AITag: disclosure.enabled, DisclosureText: disclosure.text}, nil
}
func (e *Engine) prepareReply(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) (platformapi.Outbound, error) {
	return e.prepareReplyWith(ctx, platformForContext(ctx, e, sub.Platform), sub, item, action)
}
func (e *Engine) prepareReplyWith(ctx context.Context, adapter platformapi.Transport, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) (platformapi.Outbound, error) {
	if adapter == nil {
		return platformapi.Outbound{}, fmt.Errorf("platform %q not configured", sub.Platform)
	}
	out, err := e.replyOutbound(sub, item, action)
	if err != nil {
		return out, err
	}
	return adapter.Prepare(ctx, out)
}
func (e *Engine) sendReplyAction(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	adapter := platformForContext(ctx, e, sub.Platform)
	out, err := e.prepareReplyWith(ctx, adapter, sub, item, action)
	if err != nil {
		return &actionDeliveryError{Status: ActionDeliveryFailed, Err: err}
	}
	out.OperationID = actionDeliveryUUID(item.ID, item.ActionPlan.PlanID, action.ActionID)
	conversationID := out.Original.ConversationID
	if conversationID == "" {
		conversationID = out.Source.ConversationID
	}
	if conversationID == "" && out.Source.Type == "group" {
		conversationID = out.Source.Target
	}
	if err := e.persistReplyBindingIntent(item.ID, action.ActionID, out.OperationID, conversationID, out.Source.Profile, sub.Source.Profile, out.Text); err != nil {
		return err
	}
	result, err := adapter.Deliver(ctx, out)
	if failure := deliveryOutcomeError(result, err); failure != nil {
		return failure
	}
	e.recordOutboundEcho(sub.ID, out.Text)
	if err := e.persistReplyReceipt(item.ID, action.ActionID, result.Receipt); err != nil {
		return fmt.Errorf("reply action %q may have completed but sent state could not be persisted: %w", action.ActionID, err)
	}
	if result.State == platformapi.DeliveryConfirmed && result.MessageID != "" {
		e.bindDeliveryFromReceipt(item.ID, action.ActionID, result.MessageID)
	}
	return nil
}
func deliveryOutcomeError(result platformapi.Delivery, err error) error {
	switch result.State {
	case platformapi.DeliveryRejected:
		if err == nil {
			err = fmt.Errorf("platform rejected delivery: %s", result.Detail)
		}
		return &actionDeliveryError{Status: ActionDeliveryFailed, Err: err}
	case platformapi.DeliveryAccepted, platformapi.DeliveryConfirmed:
		if err == nil {
			return nil
		}
	}
	if err == nil {
		err = fmt.Errorf("platform delivery outcome is unknown")
	}
	return &actionDeliveryError{Status: ActionDeliveryUnknown, Err: err}
}
