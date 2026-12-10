package bridge

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// 出站尝试日志的结果判据。事实在 Store；这些值只说明该结果是按哪条既有判据写下的。
const (
	outboundResultSent            = "sent"
	outboundResultPendingApproval = "pending_approval"
	outboundResultFailed          = "failed"
	outboundResultUnknown         = "unknown"

	outboundBasisAwaitingApproval = "awaiting_approval"
	outboundBasisPlatformAccepted = "platform_send_accepted"
	outboundBasisPlatformRejected = "platform_rejected"
	outboundBasisTimeout          = "timeout_unconfirmed"
	outboundBasisUnconfirmed      = "delivery_unconfirmed"
)

// 出站审计标识。事实仍在投递记录里；这三项只标明「当前能对上的最强标识是哪一种」。
// open_message_id 才是平台消息 id。另外两种不得写入 message.open_message_id。
const (
	platformAuditKindOpenMessage  = "open_message_id"
	platformAuditKindOpenTask     = "open_task_id"
	platformAuditKindDeliveryUUID = "delivery_uuid"
)

// noteProvisionalSendAudit 在发送前记下调用方自己的投递 uuid。
// 平台若随后返回更强的标识，applySendReceiptAudit 会覆盖它。
func noteProvisionalSendAudit(item *InboxItem, attempt *ActionAttempt) {
	if attempt == nil || attempt.PlatformAuditRefKind != "" {
		return
	}
	uuid := strings.TrimSpace(attempt.DeliveryUUID)
	if uuid == "" {
		return
	}
	attempt.PlatformAuditRef = uuid
	attempt.PlatformAuditRefKind = platformAuditKindDeliveryUUID
	backfillProgramNotifyMessageIDs(item, "", attempt.RemoteConversationID)
}

// applySendReceiptAudit 按发送返回体实际含有的字段升级审计标识。
// 没有平台消息 id 时不写入 RemoteMessageID，也不改程序通知消息项的 open_message_id。
func applySendReceiptAudit(item *InboxItem, attempt *ActionAttempt, receipt platformapi.SendReceipt) {
	if attempt == nil {
		return
	}
	openMessageID := strings.TrimSpace(receipt.OpenMessageID)
	openTaskID := strings.TrimSpace(receipt.OpenTaskID)
	openConversationID := strings.TrimSpace(receipt.OpenConversationID)
	if openMessageID != "" && strings.TrimSpace(attempt.RemoteMessageID) == "" {
		attempt.RemoteMessageID = openMessageID
	}
	if openConversationID != "" && strings.TrimSpace(attempt.RemoteConversationID) == "" {
		attempt.RemoteConversationID = openConversationID
	}
	switch {
	case openMessageID != "":
		attempt.PlatformAuditRef = openMessageID
		attempt.PlatformAuditRefKind = platformAuditKindOpenMessage
	case openTaskID != "":
		attempt.PlatformAuditRef = openTaskID
		attempt.PlatformAuditRefKind = platformAuditKindOpenTask
	default:
		noteProvisionalSendAudit(item, attempt)
	}
	conversationID := openConversationID
	if conversationID == "" {
		conversationID = strings.TrimSpace(attempt.RemoteConversationID)
	}
	backfillProgramNotifyMessageIDs(item, openMessageID, conversationID)
}

// backfillProgramNotifyMessageIDs 只补程序通知自己的占位消息。
// 入站触发消息已有平台 id，不能被出站标识覆盖。空 openMessageID 保持空串。
func backfillProgramNotifyMessageIDs(item *InboxItem, openMessageID, conversationID string) {
	if item == nil || !strings.HasPrefix(item.Message.ID, programNotifyMessageIDPrefix) {
		return
	}
	fill := func(msg *platformapi.Message) {
		if msg == nil || msg.ID != item.Message.ID {
			return
		}
		if strings.TrimSpace(msg.OpenMessageID) == "" && strings.TrimSpace(openMessageID) != "" {
			msg.OpenMessageID = strings.TrimSpace(openMessageID)
		}
		if strings.TrimSpace(msg.ConversationID) == "" && strings.TrimSpace(conversationID) != "" {
			msg.ConversationID = strings.TrimSpace(conversationID)
		}
	}
	fill(&item.Message)
	for index := range item.Messages {
		fill(&item.Messages[index])
	}
}

// logOutboundDelivery 记录一次回复或附件外发尝试。只写标识、枚举和耗时。
func logOutboundDelivery(item *InboxItem, actionID, result, basis string, elapsed time.Duration) {
	if item == nil || !isOutboundDeliveryAction(item, actionID) {
		return
	}
	requestID := ""
	if item.ProgramNotification != nil {
		requestID = item.ProgramNotification.RequestID
	}
	attrs := []any{
		"delivery_id", item.ID,
		"request_id", requestID,
		"subscription_id", item.SubscriptionID,
		"duration_ms", elapsed.Milliseconds(),
		"result", result,
		"result_basis", basis,
	}
	if attempt, ok := outboundAttempt(item, actionID); ok && strings.TrimSpace(attempt.PlatformAuditRef) != "" {
		attrs = append(attrs,
			"platform_ref", attempt.PlatformAuditRef,
			"platform_ref_kind", attempt.PlatformAuditRefKind,
		)
	}
	slog.Info("outbound delivery attempt", attrs...)
}

func logPendingOutboundDeliveries(item *InboxItem, elapsed time.Duration) {
	if item == nil || item.ActionPlan == nil {
		return
	}
	for _, action := range item.ActionPlan.Actions {
		logOutboundDelivery(item, action.ActionID, outboundResultPendingApproval, outboundBasisAwaitingApproval, elapsed)
	}
}

func outboundFailureBasis(ctx context.Context, err error, status ActionDeliveryStatus) (result, basis string) {
	if status != ActionDeliveryUnknown {
		return outboundResultFailed, outboundBasisPlatformRejected
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return outboundResultUnknown, outboundBasisTimeout
	}
	return outboundResultUnknown, outboundBasisUnconfirmed
}

func isOutboundDeliveryAction(item *InboxItem, actionID string) bool {
	if item == nil || item.ActionPlan == nil {
		return false
	}
	for _, action := range item.ActionPlan.Actions {
		if action.ActionID != actionID {
			continue
		}
		return action.Type == ActionTypeReply || action.Type == ActionTypeAttachment
	}
	return false
}

func outboundAttempt(item *InboxItem, actionID string) (ActionAttempt, bool) {
	index := actionAttemptIndex(item, actionID)
	if item == nil || index < 0 || index >= len(item.ActionAttempts) {
		return ActionAttempt{}, false
	}
	return item.ActionAttempts[index], true
}
