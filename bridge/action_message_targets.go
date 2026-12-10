package bridge

import (
	"fmt"
	"strings"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// actionPlanMessages resolves committed targets without consulting mutable
// history. Older plans retain their round-message fallback. These references
// never become round inputs or participate in trigger deduplication.
func actionPlanMessages(item *InboxItem, plan *ActionPlan) map[string]platformapi.Message {
	messages := make(map[string]platformapi.Message)
	if item != nil {
		for _, message := range item.AllMessages() {
			messages[strings.TrimSpace(message.ID)] = message
		}
		if compatibility := item.Message; compatibility.ID != "" {
			if message, exists := messages[compatibility.ID]; exists {
				if compatibility.Sender != "" {
					message.Sender = compatibility.Sender
				}
				if compatibility.SenderOpenID != "" {
					message.SenderOpenID = compatibility.SenderOpenID
				}
				if compatibility.SenderUserID != "" {
					message.SenderUserID = compatibility.SenderUserID
				}
				if compatibility.ConversationID != "" {
					message.ConversationID = compatibility.ConversationID
				}
				if compatibility.OpenMessageID != "" {
					message.OpenMessageID = compatibility.OpenMessageID
				}
				messages[compatibility.ID] = message
			}
		}
	}
	if plan != nil {
		for _, message := range plan.MessageTargets {
			messages[message.ID] = message
		}
	}
	delete(messages, "")
	return messages
}

// lookupActionMessages is only used before committing a plan, outside Store.mu.
// History is scoped to this subscription; callers cannot supply platform IDs or
// choose another account/conversation by inventing a message reference.
func (e *Engine) lookupActionMessages(item *InboxItem, ids []string) map[string]platformapi.Message {
	messages := actionPlanMessages(item, item.ActionPlan)
	var missing []string
	for _, id := range ids {
		if _, exists := messages[id]; !exists {
			missing = append(missing, id)
		}
	}
	for id, message := range e.store.StoredMessages(item.SubscriptionID, missing) {
		messages[id] = message
	}
	return messages
}

func (e *Engine) resolveActionMessage(item *InboxItem, messageID string) (platformapi.Message, error) {
	messageID = strings.TrimSpace(messageID)
	if message, exists := e.lookupActionMessages(item, []string{messageID})[messageID]; exists {
		return message, nil
	}
	return platformapi.Message{}, fmt.Errorf("message_id %q not found in subscription %q", messageID, item.SubscriptionID)
}

func (e *Engine) resolveReactionTarget(item *InboxItem, messageID string) (platformapi.Message, error) {
	if strings.TrimSpace(messageID) == "" {
		return resolveReactionMessage(item, messageID)
	}
	return e.resolveActionMessage(item, messageID)
}

// bindActionPlanMessageTargets records only the routing/identity fields needed
// by referenced actions. Approval and restart must not retarget a plan when the
// bounded history archive is pruned or refreshed. The model cannot set this
// server-owned field through ActionPlanRequest.
func (e *Engine) bindActionPlanMessageTargets(item *InboxItem, plan *ActionPlan) {
	var ids []string
	seen := make(map[string]bool)
	add := func(raw string) {
		if id := strings.TrimSpace(raw); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, action := range plan.Actions {
		add(action.AnchorMessageID)
		for _, id := range action.MentionSenderMessageIDs {
			add(id)
		}
		if action.Assignee != nil && action.Assignee.Kind == TodoAssigneeMessageSender {
			add(action.Assignee.MessageID)
		}
	}
	messages := e.lookupActionMessages(item, ids)
	plan.MessageTargets = nil
	for _, id := range ids {
		if message, exists := messages[id]; exists {
			plan.MessageTargets = append(plan.MessageTargets, platformapi.Message{
				ID: id, Platform: message.Platform, Profile: message.Profile,
				OpenMessageID: message.OpenMessageID, ConversationID: message.ConversationID,
				Sender: message.Sender, SenderUserID: message.SenderUserID,
				SenderOpenID: message.SenderOpenID, IsSelf: message.IsSelf,
			})
		}
	}
}
