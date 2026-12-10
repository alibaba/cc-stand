package bridge

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Delivery confirmation: an outbound reply attempt marked sent is only
// provisional until it is confirmed by an authoritative source. Two sources are
// layered, in order of preference:
//
//  1. DWS server-side receipt (#696086): for attempts that stored a RemoteTaskID
//     (the send's openTaskId), the reconcile queries
//     `dws chat +messages-query-send-status --open-task-id`. sendStatus=SUCCESS
//     confirms delivery and binds the returned openMessageId; a definitive failure
//     status degrades the attempt to failed; an inconclusive or unavailable receipt
//     (query error, unsupported command, unrecognized status) falls through.
//     sendStatus=SUCCESS is the server-accepted delivery boundary, NOT a read
//     receipt.
//  2. Echo reconciliation (#692878): the pre-existing fallback that binds the
//     attempt to its self echo observed in stored conversation history.
//
// If neither source confirms the attempt within the window, it is degraded from
// sent to unknown and the operator is alerted instead of trusting the dws CLI exit
// code forever.
//
// 止血边界（#692878）：15 分钟窗口内假 sent 仍不可见。回执查询（#696086）在窗口
// 到期后的对账里提供权威确认源；实测 openTaskId 在 15 分钟之外仍可查询。
//
// 回执失败态枚举说明：探测只能观测到 sendStatus=SUCCESS（同步失败不产生
// openTaskId，到不了回执查询）。因此 receiptFailureStatuses 按常见命名防御性给出，
// 未命中的未知状态一律视为不可判定并回退 echo 对账，宁可 unknown 人工核实也不误判。

const (
	// deliveryConfirmationWindow mirrors replyBindingWindow: after it elapses
	// bindOutboundMessage rejects the echo, so an unbound attempt is
	// permanently unconfirmable by echo. The receipt query remains usable beyond
	// this window, which is why it is consulted during reconciliation.
	deliveryConfirmationWindow = replyBindingWindow
	// deliveryConfirmationLookback grandfathers attempts sent before this
	// mechanism existed (or during long daemon downtime) so an upgrade does
	// not flood the inbox with stale unknown alerts.
	deliveryConfirmationLookback = 24 * time.Hour
	// deliveryReceiptQueryTimeout bounds a single receipt query so a hung DWS call
	// cannot stall the poll-cycle reconciliation.
	deliveryReceiptQueryTimeout = 10 * time.Second
	// promptReceiptBindingWindow bounds how long a freshly sent reply keeps being
	// offered to the receipt query purely to bind its openMessageId — as opposed to
	// the late confirmation pass below, which only runs after
	// deliveryConfirmationWindow (15m) has expired.
	//
	// The echo of our own reply arrives a couple of minutes after sending, so binding
	// has to happen long before the late pass. Measured 2026-09-17 on production build
	// 636c8f008: a reply sent at 22:30:07 was polled back at 22:32:10 while its
	// attempt still had RemoteMessageID = None and no receipt query had run, so the
	// echo filter's ID-level leg had nothing to match and our own reply created a
	// round. ("One or two poll cycles" was the earlier wording; it is only true when
	// listen_interval is about a minute, and the default is one second — the honest
	// statement is the measured +123s.)
	//
	// Cost is bounded per attempt by one query per poll cycle for at most this window,
	// i.e. at most window / (listen_interval + that cycle's own duration) queries —
	// the poll timer is armed after the cycle completes, so the step is not just the
	// interval. No absolute count is written here on purpose: with the 1s default the
	// ideal bound is ~180 and the practical one is far lower, and a deployment whose
	// listen_interval is >= this window runs the pass zero times. Each query is
	// capped by deliveryReceiptQueryTimeout and runs inside the poll cycle, so the
	// window (not a count) is what keeps it off the critical path.
	promptReceiptBindingWindow = 3 * time.Minute
)

const deliveryUnconfirmedError = "投递结果未确认：发送后 15 分钟内未在会话历史中观察到该消息，请在对应平台中人工核实后做对账"

func deliveryReceiptFailureError(sendStatus string) string {
	return "投递失败：平台回执报告发送状态 " + sendStatus + "，消息未送达，请核实后重新发送"
}

// reconcileUnconfirmedDeliveries runs once per successful poll cycle. For each
// expired-but-unconfirmed sent reply it first tries the authoritative platform receipt
// (when a RemoteTaskID was stored), then re-checks stored history for a late echo,
// and only then degrades to unknown.
func (e *Engine) reconcileUnconfirmedDeliveries(ctx context.Context, now time.Time, subs []dingconfig.SubscriptionConfig) {
	for _, sub := range subs {
		for _, item := range e.store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard) {
			e.reconcileItemUnconfirmedDeliveries(ctx, now, sub, item)
		}
	}
}

func (e *Engine) reconcileItemUnconfirmedDeliveries(ctx context.Context, now time.Time, sub dingconfig.SubscriptionConfig, item *InboxItem) {
	if item == nil {
		return
	}
	for _, attempt := range item.ActionAttempts {
		if needsPromptReceiptBinding(attempt, now) {
			// Bind the openMessageId as soon as the platform can answer, so the echo
			// filter's ID-level leg has evidence before our own reply is polled back.
			//
			// That ordering is a premise, not a guarantee: reconciliation runs AFTER
			// this cycle's collection/ingestion loop (engine.go only calls
			// reconcileUnconfirmedDeliveries once successfulCollectors > 0), so the
			// pass helps only when the receipt was already queryable at least one
			// cycle before the echo is pulled back. If the receipt and the echo land
			// in the same cycle, the echo is ingested first and the ID leg is still
			// empty for that round — the backstop there is the agent-sent rule in
			// enqueueMessage, whose real reach is trigger_scope=all only.
			//
			// Best effort: an inconclusive receipt simply retries on the next poll
			// cycle until promptReceiptBindingWindow closes, and the late confirmation
			// path below still applies afterwards.
			if e.confirmDeliveryFromReceipt(ctx, now, sub, item.ID, attempt) == receiptConfirmed {
				continue
			}
		}
		if !deliveryConfirmationExpired(attempt, now) {
			continue
		}
		if strings.TrimSpace(attempt.RemoteTaskID) != "" {
			switch e.confirmDeliveryFromReceipt(ctx, now, sub, item.ID, attempt) {
			case receiptConfirmed, receiptFailed:
				// The receipt gave a definitive outcome; skip echo/degrade.
				continue
			case receiptInconclusive:
				// Fall through to echo reconciliation below.
			}
		}
		if e.rebindFromStoredHistory(sub, item.ID, attempt) {
			continue
		}
		e.degradeUnconfirmedDelivery(now, sub, item.ID, attempt.ActionID)
	}
}

// receiptConfirmOutcome classifies the receipt query result for one attempt.
type receiptConfirmOutcome int

const (
	// receiptInconclusive: the receipt could not decide (query error, unsupported
	// command, unrecognized status, or missing adapter); fall back to echo.
	receiptInconclusive receiptConfirmOutcome = iota
	// receiptConfirmed: sendStatus=SUCCESS and the openMessageId was bound.
	receiptConfirmed
	// receiptFailed: a definitive failure sendStatus; the attempt was degraded.
	receiptFailed
)

// deliveryReceiptQuerier returns the receipt query function for a subscription:
// the test override when set, otherwise the platform adapter's QuerySendStatus.
// It returns nil when no adapter is available.
func (e *Engine) deliveryReceiptQuerier(sub dingconfig.SubscriptionConfig) func(ctx context.Context, profile, openTaskID string) (platformapi.Delivery, error) {
	if e.deliveryReceiptQuerierForTest != nil {
		return e.deliveryReceiptQuerierForTest
	}
	adapter := capabilityFor[platformapi.ReceiptReader](e, sub.Platform)
	if adapter == nil {
		return nil
	}
	return func(ctx context.Context, profile, handle string) (platformapi.Delivery, error) {
		return adapter.ObserveDelivery(ctx, platformapi.SendReceipt{Profile: profile, OpenTaskID: handle})
	}
}

// confirmDeliveryFromReceipt queries the DWS server-side receipt for the attempt's
// RemoteTaskID and applies the result. It never degrades to unknown on an
// inconclusive receipt; that case returns receiptInconclusive so the caller falls
// back to echo reconciliation.
func (e *Engine) confirmDeliveryFromReceipt(ctx context.Context, now time.Time, sub dingconfig.SubscriptionConfig, itemID string, attempt ActionAttempt) receiptConfirmOutcome {
	query := e.deliveryReceiptQuerier(sub)
	if query == nil {
		return receiptInconclusive
	}
	queryCtx, cancel := context.WithTimeout(ctx, deliveryReceiptQueryTimeout)
	defer cancel()
	result, err := query(queryCtx, attempt.RemoteProfile, attempt.RemoteTaskID)
	if err != nil {
		// Not found / unsupported / transient: let echo reconciliation try.
		return receiptInconclusive
	}
	sendStatus := result.Detail
	switch {
	case result.State == platformapi.DeliveryConfirmed:
		if e.bindDeliveryFromReceipt(itemID, attempt.ActionID, result.MessageID) {
			slog.Info("outbound delivery confirmed from platform receipt", "subscription", sub.ID, "item", itemID, "action", attempt.ActionID, "open_message_id", result.MessageID)
			return receiptConfirmed
		}
		// SUCCESS without a bindable openMessageId: fall back to echo.
		return receiptInconclusive
	case result.State == platformapi.DeliveryRejected:
		e.degradeDeliveryFromReceipt(now, sub, itemID, attempt.ActionID, sendStatus)
		return receiptFailed
	default:
		// Unrecognized status: conservative fallback to echo.
		return receiptInconclusive
	}
}

// bindDeliveryFromReceipt confirms a delivery by binding the receipt's
// openMessageId to the attempt (mirrors rebindFromStoredHistory's binding).
func (e *Engine) bindDeliveryFromReceipt(itemID, actionID, openMessageID string) bool {
	openMessageID = strings.TrimSpace(openMessageID)
	if openMessageID == "" {
		return false
	}
	bound := false
	updated, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		if index := actionAttemptIndex(item, actionID); index >= 0 && item.ActionAttempts[index].RemoteMessageID == "" {
			item.ActionAttempts[index].RemoteMessageID = openMessageID
			item.UpdatedAt = time.Now()
			bound = true
		}
	})
	if err != nil || !bound {
		return false
	}
	e.emit("inbox_updated", updated)
	return true
}

// degradeDeliveryFromReceipt marks an attempt definitively failed when the DWS
// receipt reports a failure sendStatus. Unlike degradeUnconfirmedDelivery
// (unknown), this is a certain negative verdict, so DeliveryUncertain stays false.
func (e *Engine) degradeDeliveryFromReceipt(now time.Time, sub dingconfig.SubscriptionConfig, itemID, actionID, sendStatus string) {
	degraded := false

	errMsg := deliveryReceiptFailureError(sendStatus)
	updated, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		index := actionAttemptIndex(item, actionID)
		if index < 0 {
			return
		}
		attempt := &item.ActionAttempts[index]
		// Re-check under the store lock: a concurrent bind or state change since
		// the snapshot invalidates the degrade decision.
		if attempt.Status != ActionDeliverySent || attempt.RemoteMessageID != "" {
			return
		}
		attempt.Status = ActionDeliveryFailed
		attempt.Error = errMsg
		if item.Status == StatusSent || !isUserFinalStatus(item.Status) {
			item.Status = StatusFailed
			item.Error = errMsg
		}
		item.UpdatedAt = now
		degraded = true
	})
	if err != nil {
		slog.Error("degrade delivery from receipt failed", "subscription", sub.ID, "item", itemID, "action", actionID, "error", err)
		return
	}
	if !degraded {
		return
	}
	slog.Warn("outbound reply delivery failed per platform receipt", "subscription", sub.ID, "item", itemID, "action", actionID, "send_status", sendStatus)
	e.emit("inbox_updated", updated)
	e.emit("delivery_failed", map[string]any{"id": itemID, "action_id": actionID, "subscription_id": sub.ID})
	e.notifyBrowser(sub.ID, "delivery_failed", "回复投递失败", sub.Name+"：平台回执确认该回复未送达，请核实后重新发送", "delivery-"+itemID)
}

// needsPromptReceiptBinding reports whether a sent reply is young enough to be
// worth an immediate receipt query for ID binding. It requires a stored
// RemoteTaskID (the receipt query's only handle) and an unbound RemoteMessageID;
// anything already bound, recalled, or older than the window is left to the late
// confirmation pass.
func needsPromptReceiptBinding(attempt ActionAttempt, now time.Time) bool {
	if attempt.Type != ActionTypeReply || attempt.Status != ActionDeliverySent || attempt.SentAt == nil {
		return false
	}
	if strings.TrimSpace(attempt.RemoteMessageID) != "" || strings.TrimSpace(attempt.RemoteTaskID) == "" {
		return false
	}
	age := now.Sub(*attempt.SentAt)
	return age >= 0 && age <= promptReceiptBindingWindow
}

func deliveryConfirmationExpired(attempt ActionAttempt, now time.Time) bool {
	if attempt.Type != ActionTypeReply || attempt.Status != ActionDeliverySent ||
		attempt.RemoteMessageID != "" || attempt.RecallStatus != "" || attempt.SentAt == nil {
		return false
	}
	age := now.Sub(*attempt.SentAt)
	return age > deliveryConfirmationWindow && age <= deliveryConfirmationLookback
}

// rebindFromStoredHistory is the last confirmation chance before degrading:
// it relaxes the real-time bind by dropping the profile-tag equality (stored
// messages already routed to this subscription) while keeping the content
// hash, conversation, self-flag and uniqueness requirements.
func (e *Engine) rebindFromStoredHistory(sub dingconfig.SubscriptionConfig, itemID string, attempt ActionAttempt) bool {
	if attempt.OutboundContentHash == "" || attempt.SentAt == nil {
		return false
	}
	after := attempt.SentAt.Add(-time.Minute).UnixMilli()
	before := attempt.SentAt.Add(deliveryConfirmationWindow).UnixMilli()
	item := e.store.ItemSnapshot(itemID)
	historyID := sub.ID
	if item != nil && item.TalkID != "" {
		if talk := e.store.Talk(item.TalkID); talk != nil {
			historyID = talk.HistorySubscriptionID
		}
	}
	var matched []platformapi.Message
	for _, msg := range e.store.LoadMessages(historyID, before, after, 500) {
		if !msg.IsSelf || strings.TrimSpace(msg.OpenMessageID) == "" {
			continue
		}
		if attempt.RemoteConversationID != "" && msg.ConversationID != attempt.RemoteConversationID {
			continue
		}
		if !e.replyAttemptMatchesContent(sub, item, attempt, msg.Content) {
			continue
		}
		matched = append(matched, msg)
	}
	if len(matched) != 1 {
		return false
	}
	bound := false
	updated, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		if index := actionAttemptIndex(item, attempt.ActionID); index >= 0 && item.ActionAttempts[index].RemoteMessageID == "" {
			item.ActionAttempts[index].RemoteMessageID = matched[0].OpenMessageID
			item.UpdatedAt = time.Now()
			bound = true
		}
	})
	if err != nil || !bound {
		return false
	}
	slog.Info("outbound delivery confirmed from stored history", "subscription", sub.ID, "item", itemID, "action", attempt.ActionID)
	e.emit("inbox_updated", updated)
	return true
}

func (e *Engine) degradeUnconfirmedDelivery(now time.Time, sub dingconfig.SubscriptionConfig, itemID, actionID string) {
	degraded := false

	updated, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		index := actionAttemptIndex(item, actionID)
		if index < 0 {
			return
		}
		attempt := &item.ActionAttempts[index]
		// Re-check under the store lock: a concurrent bind or recall since the
		// snapshot invalidates the degrade decision.
		if !deliveryConfirmationExpired(*attempt, now) {
			return
		}
		attempt.Status = ActionDeliveryUnknown
		attempt.DeliveryUncertain = true
		attempt.Error = deliveryUnconfirmedError
		if item.Status == StatusSent || !isUserFinalStatus(item.Status) {
			item.Status = StatusFailed
			item.Error = deliveryUnconfirmedError
		}
		item.UpdatedAt = now
		degraded = true
	})
	if err != nil {
		slog.Error("degrade unconfirmed delivery failed", "subscription", sub.ID, "item", itemID, "action", actionID, "error", err)
		return
	}
	if !degraded {
		return
	}
	slog.Warn("outbound reply delivery unconfirmed; degraded sent to unknown", "subscription", sub.ID, "item", itemID, "action", actionID)
	e.emit("inbox_updated", updated)
	e.emit("delivery_unconfirmed", map[string]any{"id": itemID, "action_id": actionID, "subscription_id": sub.ID})
	e.notifyBrowser(sub.ID, "delivery_unconfirmed", "回复投递未确认", sub.Name+"：一条已标记发送的回复未能在会话历史中确认，请人工核实", "delivery-"+itemID)
}
