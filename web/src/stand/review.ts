import type { InboxRow } from "@/types/api"
import { isOpenItem } from "@/lib/labels"
import type { ActivityEntry } from "./activity"

export const reviewFilters = [
  { key: "all", label: "全部" },
  { key: "draft", label: "待审核" },
  { key: "unknown", label: "待核对" },
  { key: "failed", label: "失败" },
  { key: "active", label: "进行中" },
  { key: "done", label: "已处理" },
] as const

export type ReviewFilter = typeof reviewFilters[number]["key"]
export type ReviewState = Exclude<ReviewFilter, "all">

/** 摘要直接读 bridge 的投递状态。对话的完整轮次保留所有步骤，结果不明优先。 */
export function deliveryState(row: InboxRow) {
  if (row.delivery_state) return row.delivery_state
  if (row.action_attempts?.some(attempt => attempt.delivery_uncertain || attempt.status === "unknown")) return "uncertain"
  if (row.action_attempts?.some(attempt => attempt.status === "sending" || attempt.recall_status === "recalling")) return "sending"
  return row.status === "failed" ? "failed" : undefined
}

export function reviewState(row: InboxRow): ReviewState {
  // 与 bridge 的阻塞视图一致。已结束的历史轮次可能还留有投递失败或
  // 未知回执，只在详情里展示，不能让旧记录重新进入可操作队列。
  if (row.status === "sent" || row.status === "ignored" || row.status === "superseded" || row.status === "pending_reply") return "done"
  const delivery = deliveryState(row)
  if (delivery === "uncertain") return "unknown"
  if (delivery === "sending" || row.status === "processing" || row.status === "queued") return "active"
  if (row.status === "draft" || row.status === "failed") return row.status
  return "done"
}

export function isConversationRound(row: InboxRow) {
  return !row.chat_session && !row.internal_continuation &&
    (!row.continuation || Boolean(row.action_plan || row.reply_draft && !row.continuation.return_id))
}

export function canDismiss(row: InboxRow) {
  if (!isConversationRound(row) || row.can_dismiss === false || !isOpenItem(row)) return false
  const state = reviewState(row)
  return state === "draft" || state === "failed"
}

export function needsReview(row: InboxRow) {
  return isConversationRound(row) && (canDismiss(row) || reviewState(row) === "unknown")
}

export function entryState(entry: ActivityEntry): ReviewState {
  if (entry.kind === "reply" && entry.item) return reviewState(entry.item)
  // 停住的事项等本人看一眼，不是失败
  if (entry.kind === "mission" && entry.status === "pending") return "unknown"
  // 接力暂停需要处理，但没有待批准的外发草稿。
  return entry.status === "pending" ? "failed" : entry.status
}

export function stateLabel(state: ReviewState, item?: InboxRow) {
  if (item) {
    if (state === "active" && deliveryState(item) === "sending") return "投递中"
    if (state === "active" && item.status === "queued") return "排队中"
    if (state === "done") {
      if (item.status === "ignored") return item.no_reply || item.decision?.action === "ignore" ? "无需回复" : "已忽略"
      if (item.status === "superseded") return "已合并"
      if (item.status === "pending_reply") return "对你说"
      if (item.status === "sent") return "已发送"
    }
  }
  return reviewFilters.find(filter => filter.key === state)!.label
}

export function dismissibleRows(rows: InboxRow[]) {
  return [...new Map(rows.filter(canDismiss).map(row => [row.id, row])).values()]
}
