package bridge

import (
	"context"
	"fmt"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func (e *Engine) sendReactionAction(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	adapter := capabilityForContext[platformapi.Reactor](ctx, e, sub.Platform)
	if adapter == nil {
		return fmt.Errorf("platform %q not configured", sub.Platform)
	}
	message, err := resolveReactionMessage(item, action.AnchorMessageID)
	if err != nil {
		return err
	}
	releaseReaction, ok := e.acquireTriggerReaction(ctx, message)
	if !ok {
		return ctx.Err()
	}
	defer releaseReaction()

	removed := false
	value := strings.TrimSpace(action.Emoji)
	switch action.Type {
	case ActionTypeReact:
		err = adapter.AddEmoji(ctx, sub.Source, message, value)
	case ActionTypeUnreact:
		removed = true
		err = adapter.RemoveEmoji(ctx, sub.Source, message, value)
	case ActionTypeReactText:
		value = strings.TrimSpace(action.Content)
		err = adapter.AddTextEmotion(ctx, sub.Source, message, value)
	default:
		return fmt.Errorf("unsupported reaction action type %q", action.Type)
	}
	if err != nil {
		return err
	}
	if err := e.recordExplicitReactionOutcome(item.ID, message, value, removed); err != nil {
		return err
	}
	event := "reacted"
	if removed {
		event = "unreacted"
	} else if action.Type == ActionTypeReactText {
		event = "text_reacted"
	}
	payload := map[string]any{"id": item.ID, "message_id": message.ID}
	if action.Type != ActionTypeReactText {
		payload["emoji"] = value
	}
	e.emit(event, payload)
	return nil
}

func legacyReactionStatus(actionType ActionType, planStatus string) string {
	if planStatus != "sent" {
		return planStatus
	}
	switch actionType {
	case ActionTypeUnreact:
		return "unreacted"
	case ActionTypeReactText:
		return "text_reacted"
	default:
		return "reacted"
	}
}
