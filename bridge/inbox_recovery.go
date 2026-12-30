package bridge

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// BlockedInboxEntry 是阻塞汇总视图的一行：某个订阅里阻止 Round 推进、
// 需要人工恢复的条目投影。
type BlockedInboxEntry struct {
	ID              string      `json:"id"`
	SubscriptionID  string      `json:"subscription_id"`
	Subscription    string      `json:"subscription"`
	Status          InboxStatus `json:"status"`
	DeliveryState   string      `json:"delivery_state"`
	Error           string      `json:"error,omitempty"`
	AgeSeconds      int64       `json:"age_seconds"`
	SuggestedAction string      `json:"suggested_action"`
}

// BatchActionResult 是批量恢复操作中单个条目的结果。
type BatchActionResult struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

const (
	blockedDeliveryFailed    = "failed"
	blockedDeliveryUncertain = "uncertain"
	blockedDeliverySending   = "sending"

	blockedSuggestRetry     = "retry"
	blockedSuggestReconcile = "reconcile"
	blockedSuggestRestart   = "restart"
)

// BlockedInboxItems 聚合所有订阅中阻塞 Round 推进的条目：item 为 failed，
// 或任一 attempt 处于 unknown/sending/不可确认状态。终态条目不出现。
// 结果按账龄从长到短排序。
func (e *Engine) BlockedInboxItems(now time.Time) []BlockedInboxEntry {
	items := e.store.ListInboxFor(InboxReadPurposeUIList)
	entries := make([]BlockedInboxEntry, 0, len(items))
	for _, item := range items {
		if isTerminalStatus(item.Status) {
			continue
		}
		if isMemoryRunItemID(item.ID) {
			continue
		}
		if _, ok := e.subscriptionForItem(item); !ok {
			continue
		}
		state, ok := blockedDeliveryState(item)
		if !ok {
			continue
		}
		entries = append(entries, BlockedInboxEntry{
			ID:              item.ID,
			SubscriptionID:  item.SubscriptionID,
			Subscription:    item.Subscription,
			Status:          item.Status,
			DeliveryState:   state,
			Error:           blockedErrorSummary(item),
			AgeSeconds:      blockedAgeSeconds(item, now),
			SuggestedAction: blockedSuggestedAction(state),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].AgeSeconds != entries[j].AgeSeconds {
			return entries[i].AgeSeconds > entries[j].AgeSeconds
		}
		return entries[i].ID < entries[j].ID
	})
	return entries
}

// blockedDeliveryState 判定条目的阻塞投递状态。uncertain 优先于 sending：
// 只要存在不可确认的 attempt，就必须先核对而不是重试或等待。
// 非 failed 且投递无异常时返回 ok=false。
func blockedDeliveryState(item *InboxItem) (string, bool) {
	hasSending := false
	for _, attempt := range item.ActionAttempts {
		if attempt.DeliveryUncertain || attempt.Status == ActionDeliveryUnknown {
			return blockedDeliveryUncertain, true
		}
		if attempt.Status == ActionDeliverySending || attempt.RecallStatus == ActionDeliveryRecalling {
			hasSending = true
		}
	}
	if hasSending {
		return blockedDeliverySending, true
	}
	if item.Status == StatusFailed {
		return blockedDeliveryFailed, true
	}
	return "", false
}

func blockedSuggestedAction(state string) string {
	switch state {
	case blockedDeliveryUncertain:
		return blockedSuggestReconcile
	case blockedDeliverySending:
		return blockedSuggestRestart
	default:
		return blockedSuggestRetry
	}
}

func blockedErrorSummary(item *InboxItem) string {
	if msg := strings.TrimSpace(item.Error); msg != "" {
		return msg
	}
	for _, attempt := range item.ActionAttempts {
		if msg := strings.TrimSpace(attempt.Error); msg != "" {
			return msg
		}
	}
	return ""
}

func blockedAgeSeconds(item *InboxItem, now time.Time) int64 {
	age := now.Sub(item.CreatedAt)
	if age < 0 {
		age = 0
	}
	return int64(age.Seconds())
}

// DismissInboxItems 按 ID 批量忽略条目，复用 DismissAllContext 的单条语义：
// 只接受 draft/failed 的条目，其余逐条拒绝并给出原因。
func (e *Engine) DismissInboxItems(ctx context.Context, ids []string) []BatchActionResult {
	seen := make(map[string]bool, len(ids))
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	results := make([]BatchActionResult, 0, len(unique))
	reject := func(id, reason string) {
		results = append(results, BatchActionResult{ID: id, Reason: reason})
	}
	now := time.Now()
	dismissedBySub := map[string]int{}
	for _, id := range unique {
		item := e.store.ItemSnapshot(id)
		if item == nil {
			reject(id, "inbox item not found")
			continue
		}

		if !isBulkDismissibleItem(item) {
			reject(id, fmt.Sprintf("inbox item %q status %q is not dismissible; check conversation and delivery state", id, item.Status))
			continue
		}
		itemDismissed := false

		_, err := e.store.MutateItem(id, func(i *InboxItem) {
			if !isBulkDismissibleItem(i) {
				return
			}
			i.Status = StatusIgnored
			i.UpdatedAt = now
			itemDismissed = true
		})
		if err != nil {
			reject(id, err.Error())
			continue
		}
		if !itemDismissed {
			reject(id, fmt.Sprintf("inbox item %q state changed; refresh before dismissing", id))
			continue
		}
		dismissedBySub[item.SubscriptionID]++
		e.emitIgnoredAndCleanupTriggerReactions(ctx, id, map[string]any{"id": id})
		e.appendSessionSummary(item.SubscriptionID, id)

		results = append(results, BatchActionResult{ID: id, OK: true})
	}
	for subID, count := range dismissedBySub {
		sub, ok := e.subscription(subID)
		if !ok || count == 0 {
			continue
		}
		e.injectUserActionContext(sub, "", fmt.Sprintf("[订阅者已批量拒绝/忽略 %d 个待处理轮次]", count), now)
	}
	return results
}
