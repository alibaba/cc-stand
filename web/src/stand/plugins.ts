// 插件与待办/日历能力类型定义，与 docs/plugin-system-design.md 和 /api/plugins* 契约对齐。

export type PluginRisk = "read" | "local_write" | "external_write" | string

export type PluginPermission = {
  id: string
  label: string
  risk?: PluginRisk
}

export type PluginWhenField = {
  type: "integer" | "string" | "string_list" | "boolean" | string
  default?: unknown
  min?: number
  max?: number
}

export type PluginTrigger = {
  id: string
  name: string
  description?: string
  requires_permission?: string
  when_schema?: Record<string, PluginWhenField>
  /** 脚本触发器每次检查在本机运行的命令 */
  command?: string[]
}

/** 一条插件 CC 的检查状态（GET /api/plugins/watches） */
export type PluginWatchStatus = {
  cc_id: string
  last_success?: string
  next_check?: string
  last_error?: string
  backing_off?: boolean
  /** 超出单次上限、等下次检查再处理的命中数 */
  pending_hits?: number
  /** 重试后仍没能交给 Stand 的命中数 */
  failed_hits?: number
  last_hit_error?: string
}

/** 给本人看的检查问题；一切正常时为空 */
export function pluginWatchProblem(status?: PluginWatchStatus): string {
  if (!status) return ""
  if (status.last_error) return `${status.last_error}${status.backing_off ? "，已放慢检查" : ""}`
  if (status.last_hit_error) return `没能交给 Stand：${status.last_hit_error}`
  if (status.pending_hits) return `本次命中较多，还有 ${status.pending_hits} 条等待处理`
  return ""
}

export type PluginAction = {
  id: string
  name: string
  description?: string
  requires_permission?: string
  visibility?: string[]
  side_effect?: PluginRisk
}

export type PluginArtifact = {
  id: string
  name: string
}

export type PluginStatus = "available" | "active" | "disabled" | "error" | "pending_reapproval"

export type PluginEntry = {
  id: string
  name: string
  version?: string
  category?: string
  summary?: string
  author?: string
  author_avatar?: string
  source?: string
  homepage?: string
  repo_url?: string
  recipe_url?: string
  preview_url?: string
  install_prompt?: string
  tags?: string[]
  official?: boolean
  builtin?: boolean
  stars?: number
  updated_at?: string
  runtime_kind?: string
  /** 有页面的插件在导航里占一个入口 */
  page?: string
  page_kind?: string
  nav_icon?: string
  installed: boolean
  enabled: boolean
  status?: PluginStatus
  error?: string
  permissions?: PluginPermission[]
  granted_permissions?: string[]
  skills?: string[]
  triggers?: PluginTrigger[]
  actions?: PluginAction[]
  artifacts?: PluginArtifact[]
  /** null / undefined 表示允许全部 Stand；数组表示仅允许列表内的 Stand */
  stand_ids?: string[] | null
  manifest_path?: string
  data_dir?: string
}

export type TodoTask = {
  id: string
  title: string
  done: boolean
  due_at?: string
  priority?: number
  profile?: string
}

export type CalendarEvent = {
  id: string
  title: string
  start: string
  end: string
  is_all_day?: boolean
  location?: string
  description?: string
  status?: string
  online_meeting_url?: string
  organizer?: string
  attendee_count?: number
  profile?: string
}

export function pluginCCActionId(pluginId: string, actionId: string): `plugin:${string}:${string}` {
  return `plugin:${pluginId}:${actionId}`
}

export function permissionRiskLabel(risk?: string): { text: string; tone: "muted" | "warn" } {
  switch (risk) {
    case "external_write":
    case "high":
      return { text: "对外写入", tone: "warn" }
    case "local_write":
    case "medium":
      return { text: "本地写入", tone: "muted" }
    default:
      return { text: "只读", tone: "muted" }
  }
}
