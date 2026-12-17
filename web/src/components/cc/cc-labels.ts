import { type CCActionType, type CCRule, type CCWhen, type StandInfo } from "@/api/stands"
import { sendPolicyLabel } from "@/lib/labels"

export const CC_ACTION_LABELS: Record<CCActionType, string> = {
  reply: "回复消息",
  react: "贴表情",
  react_text: "贴文字表情",
  unreact: "撤下表情",
  todo_create: "建待办",
  todo_update: "改待办",
  todo_done: "完成待办",
  recall: "撤回消息",
  attachment: "发附件",
}

const SCOPE_LABELS: Record<NonNullable<CCWhen["trigger_scope"]>, string> = {
  others: "他人的消息",
  all: "所有人的消息",
  me: "仅自己的消息",
  none: "暂不触发",
}

export function isEmptyWhen(when: CCWhen | undefined): boolean {
  if (!when) return true
  return !when.trigger_scope && !when.trigger_keywords?.length && when.trigger_match == null && !when.reaction_emoji
}

/** 触发条件一句话摘要；when 为空表示沿用对话自己的触发条件 */
export function triggerSummary(when: CCWhen | undefined): string {
  if (isEmptyWhen(when)) return "沿用对话的触发条件"
  const parts: string[] = []
  if (when!.trigger_scope) parts.push(SCOPE_LABELS[when!.trigger_scope])
  if (when!.trigger_keywords?.length) parts.push(`含 ${when!.trigger_keywords.join("、")}`)
  if (when!.trigger_match != null) parts.push("另有结构化条件")
  return parts.join(" · ") || "只设了触发表情"
}

export function ccSendPolicyLabel(rule: Pick<CCRule, "boundary">): string {
  return sendPolicyLabel(rule.boundary?.send_policy || "approval")
}

export function ccActionsSummary(rule: Pick<CCRule, "boundary">): string {
  const allowed = rule.boundary?.allowed_actions
  if (allowed == null) return "动作全部允许"
  if (allowed.length === 0) return "只整理信息"
  return allowed.map((a) => CC_ACTION_LABELS[a] ?? a).join("、")
}

/** 由对话名得到一个可用的工作子目录名 */
export function folderFromName(name: string, fallback = "对话"): string {
  const cleaned = name
    .replace(/[\\/:*?"<>|]+/g, "-")
    .replace(/\s+/g, "-")
    .replace(/^[.\-]+/, "")
    .replace(/-+$/, "")
    .slice(0, 40)
  return cleaned || fallback
}

export function normalizeFolder(folder: string): string {
  return folder.trim().replace(/\/+$/, "")
}

function joinPath(base: string, rel: string): string {
  return base ? `${base}/${rel}` : rel
}

/** 与后端 validateRelativeFolder 同规则，另查是否落进别的 Stand；合法返回 "" */
export function folderError(folder: string, standId: string, stands: StandInfo[]): string {
  const value = normalizeFolder(folder)
  if (!value) return "请填写工作子目录"
  if (value.startsWith("/") || value.includes("\\")) return "工作子目录要写相对路径"
  for (const part of value.split("/")) {
    if (part === "" || part === "." || part === "..") return "工作子目录不能含空段、. 或 .."
    if (part.startsWith(".stand")) return "工作子目录不能以 .stand 开头"
  }
  const stand = stands.find((s) => s.id === standId)
  if (!stand) return ""
  const full = joinPath(stand.path, value)
  const isDescendant = (s: StandInfo) =>
    s.id !== standId && s.path !== "" && (stand.path === "" || s.path.startsWith(`${stand.path}/`))
  const inner = stands.find((s) => isDescendant(s) && (full === s.path || full.startsWith(`${s.path}/`)))
  if (inner) return `这个目录在 Stand「${inner.name}」里，换个子目录或直接交给它`
  return ""
}
