import { useMemo } from "react"
import { useActivity } from "./api"

// 动态：Stand 做了什么、在做什么、在等你什么。对话侧栏、全局动态页、各处动态看的是同一份，只是筛选不同。
// 条目由 api.ts 从收件箱轮次和事项现场拼好。

export type ActivityKind = "reply" | "mission" | "continuation" | "plugin_action" | "plugin_install"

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
  at: string
  subscriptionId: string
  /** 谁做的；空数组表示由这个对话直接处理 */
  standIds: string[]
  /** 因为哪条 CC */
  trigger?: string
  /** 回复草稿的行动方案 id：在动态里直接发送时用 */
  planId?: string
  /** 插件动作审批单的参数与执行结果，供列表行展开查看 */
  pluginApprovalDetail?: {
    status?: string
    params?: Record<string, unknown>
    result?: unknown
    error?: string
  }
  target:
    | { inboxId: string }
    | { missionId: string }
    | { continuation: ContinuationActivity }
    | { pluginApprovalId: string }
    | { pluginInstallId: string; mode: "install" | "reapproval" }
}

export const activityKinds: { value: ActivityKind; label: string }[] = [
  { value: "reply", label: "回复" },
  { value: "mission", label: "事项" },
  { value: "continuation", label: "接力" },
  { value: "plugin_action", label: "插件动作" },
  { value: "plugin_install", label: "插件授权" },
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

/** 这个对话里待你处理的件数：处理了（发送、无需回复、批准）才减少，看一眼不算 */
export function usePendingActivityCount(subscriptionId: string): number {
  return useConversationActivity(subscriptionId).filter(entry => entry.status === "pending").length
}

/** 全部对话的动态：同一份条目，只是不按对话筛选 */
export function useAllActivity(): ActivityEntry[] {
  return useActivity().entries
}
