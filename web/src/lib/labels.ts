import { match as pinyinMatch } from "pinyin-pro"
import type {
  ExecutionPolicy,
  InboxItem,
  InboxStatus,
  ReplyMode,
  SendPolicy,
  Subscription,
  SubscriptionMode,
} from "@/types/api"

const AGENT_TYPE_LABELS: Record<string, string> = {
  antigravity: "Antigravity",
  codex: "Codex",
  claudecode: "Claude Code",
  cursor: "Cursor",
  deepseek: "DeepSeek Harness",
  hermes: "Hermes",
  loopat: "Loop.at",
  openclaw: "OpenClaw",
  opencode: "OpenCode",
  pi: "Pi",
  qoder: "Qoder",
  qwenwork: "千问办公",
}

/** Registry IDs stay in API payloads; only operator-facing text uses display names. */
export function agentTypeLabel(agentType: string): string {
  return AGENT_TYPE_LABELS[agentType] || agentType
}

// 状态筛选项 —— 术语规范见 specs/design.md「消息处理状态」
export type StatusFilter =
  | "all"
  | "pending_reply"
  | "draft"
  | "running"
  | "failed"
  | "blocked"
  | "sent"
  | "ignored"

export const STATUS_FILTERS: { key: StatusFilter; label: string }[] = [
  { key: "all", label: "全部" },
  { key: "draft", label: "待审批" },
  { key: "running", label: "执行中" },
  { key: "failed", label: "失败" },
  { key: "blocked", label: "阻塞" },
  { key: "sent", label: "已发送" },
  { key: "ignored", label: "无需回复" },
]

export function isVisibleStatusFilter(filter: StatusFilter): boolean {
  return STATUS_FILTERS.some((f) => f.key === filter)
}

// 发送策略选项 —— 策略文案唯一事实来源（筛选、表单、详情共用）。
export const SEND_POLICY_OPTIONS: {
  value: SendPolicy
  label: string
  description?: string
}[] = [
  { value: "approval", label: "请求批准", description: "生成草稿，等待审批后发送" },
  { value: "auto", label: "替我审批", description: "常规自动发送，不确定时询问" },
  { value: "always", label: "完全自动", description: "全部直接自动发送，不进行拦截" },
]

// 发送策略筛选项 —— 与 STATUS_FILTERS 同构的第二筛选维度，按订阅 send_policy 收窄。
// 语义见 docs/send-policy-design.md「策略语义」；文案从 SEND_POLICY_OPTIONS 派生，避免双份维护。
export type SendPolicyFilter = "all" | SendPolicy

export const SEND_POLICY_FILTERS: {
  key: SendPolicyFilter
  label: string
  description?: string
}[] = [
  { key: "all", label: "全部" },
  ...SEND_POLICY_OPTIONS.map(({ value, label, description }) => ({
    key: value,
    label,
    description,
  })),
]

export function isVisibleSendPolicyFilter(filter: string): boolean {
  return SEND_POLICY_FILTERS.some((f) => f.key === filter)
}

export function matchesFilter(status: InboxStatus, filter: StatusFilter): boolean {
  switch (filter) {
    case "all":
      return true
    case "running":
      return status === "queued" || status === "processing"
    case "blocked":
      // 阻塞按投递动作状态（attempt 维度）判定，数据源是 GET /api/inbox/blocked；
      // 不能用 item.status 简单匹配，调用方应使用该聚合数据集。
      return false
    default:
      return status === filter
  }
}

export function statusLabel(status: InboxStatus): string {
  switch (status) {
    case "draft":
      return "待审批"
    case "queued":
    case "processing":
      return "执行中"
    case "failed":
      return "失败"
    case "sent":
      return "已发送"
    case "ignored":
      return "无需回复"
    case "superseded":
      return "已并入新轮次"
    case "pending_reply":
      return "对你说"
  }
}

/** 状态 → 颜色 class（文本 / 背景 / 边框） */
export function statusTone(status: InboxStatus): {
  text: string
  bg: string
  dot: string
} {
  switch (status) {
    case "draft":
      return { text: "text-warning", bg: "bg-warning-soft", dot: "bg-warning" }
    case "queued":
    case "processing":
      return { text: "text-primary", bg: "bg-primary-soft", dot: "bg-primary" }
    case "failed":
      return {
        text: "text-destructive",
        bg: "bg-destructive-soft",
        dot: "bg-destructive",
      }
    case "sent":
      return { text: "text-success", bg: "bg-success-soft", dot: "bg-success" }
    case "ignored":
    case "superseded":
      return {
        text: "text-text-muted",
        bg: "bg-surface-muted",
        dot: "bg-text-subtle",
      }
    case "pending_reply":
      return {
        text: "text-primary",
        bg: "bg-primary-soft",
        dot: "bg-primary",
      }
  }
}

export const MODE_OPTIONS: { value: SubscriptionMode; label: string }[] = [
  { value: "transparent", label: "透明裸传" },
  { value: "translate_with_source", label: "转译带来源" },
  { value: "translate_private", label: "转译隐藏来源" },
]

export const MODE_DESCRIPTIONS: Record<SubscriptionMode, string> = {
  transparent: "原样转发消息，不做任何处理",
  translate_with_source: "Agent 处理后转发，保留原始发送者信息",
  translate_private: "Agent 处理后转发，隐藏原始发送者",
}

export function modeLabel(mode: SubscriptionMode): string {
  return MODE_OPTIONS.find((o) => o.value === mode)?.label ?? mode
}

export const EXECUTION_POLICY_OPTIONS: {
  value: ExecutionPolicy
  label: string
  description?: string
}[] = [
  { value: "auto", label: "自主选择", description: "Proxy 直接处理或按需委派" },
  { value: "required", label: "始终委派", description: "工程任务交给 Execution Session" },
  { value: "disabled", label: "仅 Proxy", description: "禁用 Execution Session" },
]

export const REPLY_MODE_OPTIONS: { value: ReplyMode; label: string }[] = [
  { value: "result_only", label: "仅回复" },
  { value: "full", label: "完整透传" },
]

export function replyModeLabel(mode: ReplyMode): string {
  return REPLY_MODE_OPTIONS.find((o) => o.value === mode)?.label ?? mode
}

export function sendPolicyLabel(policy: SendPolicy): string {
  return SEND_POLICY_OPTIONS.find((o) => o.value === policy)?.label ?? policy
}

export function decisionActionLabel(action: string): string {
  switch (action) {
    case "ignore":
      return "无需回复"
    case "reply":
      return "直接回复"
    case "execute":
      return "执行任务"
    case "ask_user":
      return "通知主人"
    default:
      return action
  }
}

/** 从 InboxItem 中提取最终回复内容作为气泡摘要 */
export function extractReplyContent(item: InboxItem): string {
  if (item.reply_draft) return item.reply_draft
  if (item.decision?.reply_draft) return item.decision.reply_draft
  if (item.execution_result) return item.execution_result
  if (item.events) {
    for (let i = item.events.length - 1; i >= 0; i--) {
      const c = item.events[i].content
      if (c) return c
    }
  }
  return ""
}

/**
 * 未完成（仍需关注）的 inbox item。
 *
 * 权威定义在 Go 侧 `bridge.InboxStatus.IsOpen()`（紧邻状态常量，见 `bridge/types.go`），
 * 本函数是它的 TypeScript 镜像。两侧的**同步**由 `web/scripts/inbox-status-parity.test.mjs`
 * 校验：它从 `bridge/types.go` 扫出全部状态声明与 `openClass()` 判为开放的集合，再与本
 * 函数的白名单比对，任一侧单独加状态或改判定都会让它失败。
 * ⚠️ **执行面要说清**：该守卫由 `cd web && pnpm test`（即 `make test-web-ci`，已进
 * `pre-test` / `test-full`）执行，**但不在 Aone 强制门禁上**——该门禁的 runner 镜像里没有
 * node/pnpm（实测：run 73301298 日志 `WARN: no pnpm/npm on this runner - web guards NOT
 * executed`）。所以它是「本地/开发流程会响」而不是「合入前必然响」；详情见
 * `docs/testing.md` 的 AoneCI 节。（Go 侧的 `bridge/types_open_status_test.go` 只钉 Go 的
 * 穷尽性、不读本文件，但它**在** Aone 门禁的 `./bridge` 包列表里。）
 *
 * 这里用**白名单**而非排除法：状态集合将来扩项时，未表态的新状态在两侧都落到
 * “不算待办”，而不是 Go 侧不算、前端算——那正是 P9 报的口径分歧。
 * pending_reply 是 Agent 在旁边嘀咕两句（“对你说”），queued/processing 是系统仍在
 * 处理，都不是等待用户清理的待办。
 */
export function isOpenItem(item: InboxItem): boolean {
  return item.status === "draft" || item.status === "failed"
}

/**
 * 订阅关键词过滤（前端纯函数）。
 * 按空格拆 token，全部命中才算匹配（AND 语义，便于多关键词收窄）。
 * 命中维度：名称、owner_name、平台、触发关键词（支持拼音）。
 * target / target_open_id 仅在 token 长度 ≥8 时参与匹配，避免短查询命中随机 ID 字符。
 */
export function matchesSubscriptionQuery(sub: Subscription, query: string): boolean {
  const trimmed = query.trim().toLowerCase()
  if (trimmed === "") return true

  const displayParts = [
    sub.name,
    sub.owner_name,
    sub.platform,
    (sub.trigger_keywords ?? []).join(" "),
  ].filter((v): v is string => typeof v === "string" && v.length > 0)

  const idParts = [
    sub.source?.target,
    sub.source?.target_open_id,
  ].filter((v): v is string => typeof v === "string" && v.length > 0)

  const displayHaystack = displayParts.join(" ").toLowerCase()
  const idHaystack = idParts.join(" ").toLowerCase()

  return trimmed.split(/\s+/).every(
    (token) =>
      displayHaystack.includes(token) ||
      (token.length >= 8 && idHaystack.includes(token)) ||
      displayParts.some((part) => pinyinMatch(part, token, { insensitive: true }) !== null),
  )
}
