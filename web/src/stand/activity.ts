import { useMemo } from "react"
import type { InboxRow } from "@/types/api"
import { needsReview } from "./review"
import { useActivity } from "./api"

// 动态：Stand 做了什么、在做什么、在等你什么。对话侧栏、全局动态页、各处动态看的是同一份，只是筛选不同。
// 条目由 api.ts 从收件箱轮次和事项现场拼好。

export type ActivityKind = "reply" | "mission" | "continuation" | "routing"

export interface ContinuationActivity {
  id: string
  kind: "delegate" | "result" | "wake"
  status: "scheduled" | "pending" | "done" | "failed" | "cancelled"
  from_scope: string
  from_stand: string
  from_cc: string
  to_scope: string
  to_stand: string
  to_cc: string
  title?: string
  updated_at: string
  not_before_ms?: number
  parent_id?: string
  mission_id?: string
  round_status?: string
  returned?: boolean
  blocked?: boolean
  blocked_item_id?: string
  reason?: string
}
export type ActivityStatus = "pending" | "active" | "done" | "failed"

export type ActivityEntry = {
  id: string
  kind: ActivityKind
  status: ActivityStatus
  title: string
  detail?: string
  outcome?: string
  at: string
  subscriptionId: string
  /** 谁做的；空数组表示由这个对话直接处理 */
  standIds: string[]
  /** 因为哪条 CC */
  trigger?: string
  /** 回复草稿的行动方案 id：在动态里直接发送时用 */
  planId?: string
  /** 只读的轮次摘要，路由即使关联到同一条消息也不带回复操作。 */
  item?: InboxRow
  /** 插件触发的轮次：触发它的外部内容。它不属于任何对话，没有可跳转的页面，在动态里展开看 */
  pluginEvent?: string
  target: { inboxId: string } | { missionId: string } | { continuation: ContinuationActivity }
    | { routeId: string; ccId: string; retryable: boolean; retryAt?: number }
}

export const activityKinds: { value: ActivityKind; label: string }[] = [
  { value: "reply", label: "回复" },
  { value: "mission", label: "事项" },
  { value: "continuation", label: "接力" },
  { value: "routing", label: "语义匹配" },
]

export const activityStatusLabel: Record<ActivityStatus, string> = {
  pending: "待你处理",
  active: "进行中",
  done: "完成",
  failed: "失败",
}

/** 这个对话的动态，按时间倒序 */
export function useConversationActivity(subscriptionId: string): ActivityEntry[] {
  const scope = useMemo(() => [subscriptionId], [subscriptionId])
  return useActivity(scope).entries
}

/** 打开对话不会减少待处理数。回复与动态页、侧栏使用相同口径；停住的事项也等本人定，一并算上。 */
export function usePendingActivityCount(subscriptionId: string): number {
  return useConversationActivity(subscriptionId).filter(entry => entry.item ? needsReview(entry.item) : entry.kind === "mission" && entry.status === "pending").length
}

/** 全部对话的动态：同一份条目，只是不按对话筛选 */
export function useAllActivity(): ActivityEntry[] {
  return useActivity().entries
}
