package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func (e *Engine) prepareAttachment(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) (platformapi.Outbound, error) {
	return e.prepareAttachmentWith(ctx, platformForContext(ctx, e, sub.Platform), sub, item, action)
}
func (e *Engine) prepareAttachmentWith(ctx context.Context, adapter platformapi.Transport, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) (platformapi.Outbound, error) {
	if err := verifyAttachmentFile(action); err != nil {
		return platformapi.Outbound{}, err
	}
	if adapter == nil {
		return platformapi.Outbound{}, fmt.Errorf("platform %q not configured", sub.Platform)
	}
	return adapter.Prepare(ctx, platformapi.Outbound{Source: sub.Source, Original: attachmentOriginalMessage(item), MediaType: action.MediaType, FilePath: action.FilePath})
}
func (e *Engine) preflightAttachmentAction(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	_, err := e.prepareAttachment(ctx, sub, item, action)
	return err
}
func (e *Engine) sendAttachmentAction(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	adapter := platformForContext(ctx, e, sub.Platform)
	out, err := e.prepareAttachmentWith(ctx, adapter, sub, item, action)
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
	if err := e.persistAttachmentBindingIntent(item.ID, action.ActionID, out.OperationID, conversationID, out.Source.Profile, sub.Source.Profile); err != nil {
		return &actionDeliveryError{Status: ActionDeliveryFailed, Err: err}
	}
	result, err := adapter.Deliver(ctx, out)
	if failure := deliveryOutcomeError(result, err); failure != nil {
		return failure
	}
	if err := e.persistAttachmentReceipt(item.ID, action.ActionID, result.Receipt); err != nil {
		return fmt.Errorf("attachment action %q may have completed but sent state could not be persisted: %w", action.ActionID, err)
	}
	return nil
}

func verifyAttachmentFile(action Action) error {
	file, err := os.Open(strings.TrimSpace(action.FilePath))
	if err != nil {
		return fmt.Errorf("open attachment %q: %w", action.FilePath, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat attachment %q: %w", action.FilePath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("attachment %q is not a regular file", action.FilePath)
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return fmt.Errorf("hash attachment %q: %w", action.FilePath, err)
	}
	got := hex.EncodeToString(digest.Sum(nil))
	want := strings.ToLower(strings.TrimSpace(action.SHA256))
	if got != want {
		return fmt.Errorf("attachment %q sha256 mismatch: got %s, want %s", action.FilePath, got, want)
	}
	return nil
}

func attachmentOriginalMessage(item *InboxItem) platformapi.Message {
	if item == nil {
		return platformapi.Message{}
	}
	return item.Message
}

func (e *Engine) persistAttachmentBindingIntent(itemID, actionID, deliveryUUID, conversationID, profile, profileTag string) error {
	_, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		if index := actionAttemptIndex(item, actionID); index >= 0 {
			attempt := &item.ActionAttempts[index]
			attempt.DeliveryUUID = strings.TrimSpace(deliveryUUID)
			attempt.RemoteConversationID = strings.TrimSpace(conversationID)
			attempt.RemoteProfile = strings.TrimSpace(profile)
			attempt.RemoteProfileTag = strings.TrimSpace(profileTag)
			noteProvisionalSendAudit(item, attempt)
		}
	})
	if err != nil {
		return fmt.Errorf("persist attachment binding intent: %w", err)
	}
	return nil
}

func (e *Engine) persistAttachmentReceipt(itemID, actionID string, receipt platformapi.SendReceipt) error {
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
		return fmt.Errorf("persist attachment receipt: %w", err)
	}
	return nil
}
