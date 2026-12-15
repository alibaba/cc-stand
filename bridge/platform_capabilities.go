package bridge

import (
	"context"
	"fmt"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func capabilityFor[T any](e *Engine, name string) T {
	value, _ := e.platformFor(name).(T)
	return value
}

// Validate every pending action before the first write. Unsupported later
// actions must not leave a partially delivered plan merely because of ordering.
func (e *Engine) preflightPlatformPlan(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem) error {
	for _, action := range item.ActionPlan.Actions {
		if attempt := itemActionAttempt(item, action.ActionID); attempt != nil && (attempt.Status == ActionDeliverySent || attempt.Status == ActionDeliverySkipped) {
			continue
		}
		var err error
		switch action.Type {
		case ActionTypeReply:
			err = e.preflightReplyAction(ctx, sub, item, action)
		case ActionTypeAttachment:
			err = e.preflightAttachmentAction(ctx, sub, item, action)
		case ActionTypeReact, ActionTypeUnreact, ActionTypeReactText:
			if capabilityForContext[platformapi.Reactor](ctx, e, sub.Platform) == nil {
				err = platformapi.ErrUnsupported
			} else if preparer := capabilityForContext[platformapi.ReactionPreparer](ctx, e, sub.Platform); preparer != nil {
				var message platformapi.Message
				message, err = resolveReactionMessage(item, action.AnchorMessageID)
				if err == nil {
					err = preparer.PrepareReaction(ctx, sub.Source, message, platformapi.Reaction{Emoji: action.Emoji, Text: action.Content, Remove: action.Type == ActionTypeUnreact})
				}
			}
		case ActionTypeRecall:
			if capabilityForContext[platformapi.Recaller](ctx, e, sub.Platform) == nil {
				err = platformapi.ErrUnsupported
			}
		case ActionTypeTodoCreate, ActionTypeTodoUpdate, ActionTypeTodoDone:
			if capabilityForContext[platformapi.Tasks](ctx, e, sub.Platform) == nil {
				err = platformapi.ErrUnsupported
			}
		}
		if err != nil {
			return fmt.Errorf("platform %q action %q: %w", sub.Platform, action.Type, err)
		}
	}
	return nil
}

type platformContextKey struct{}
type platformContextValue struct {
	engine  *Engine
	name    string
	adapter platformapi.Transport
}

func (e *Engine) pinPlatform(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, platformContextKey{}, platformContextValue{e, firstNonEmpty(name, "dingtalkdws"), e.platformFor(name)})
}
func platformForContext(ctx context.Context, e *Engine, name string) platformapi.Transport {
	if pin, ok := ctx.Value(platformContextKey{}).(platformContextValue); ok && pin.engine == e && pin.name == firstNonEmpty(name, "dingtalkdws") {
		return pin.adapter
	}
	return e.platformFor(name)
}
func capabilityForContext[T any](ctx context.Context, e *Engine, name string) T {
	value, _ := platformForContext(ctx, e, name).(T)
	return value
}

func (e *Engine) platformReactionEmojis(name string) []string {
	catalog := capabilityFor[platformapi.ReactionCatalog](e, name)
	if catalog == nil {
		return []string{}
	}
	return catalog.ReactionEmojis()
}
