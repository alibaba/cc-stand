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
  /** 会在本机执行的命令 */
  run_commands?: string[]
  /** 会发请求过去的地址 */
  request_urls?: string[]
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

export type PluginActionApprovalStatus = "pending" | "executing" | "executed" | "rejected" | "failed" | "unknown"

export type PluginActionApproval = {
  id: string
  plugin_id: string
  plugin_name: string
  action_id: string
  action_title: string
  stand_id: string
  cc_id?: string
  item_id?: string
  subscription_id?: string
  params: Record<string, unknown>
  summary: string
  status: PluginActionApprovalStatus
  result?: unknown
  error?: string
  created_at: string
  updated_at: string
}

export function pluginCCActionId(pluginId: string, actionId: string): `plugin:${string}:${string}` {
  return `plugin:${pluginId}:${actionId}`
}

/** 动作给不给某一方用：model 是 Stand，app 是插件自己的页面；没写 visibility 时两边都给 */
export function pluginActionFor(action: PluginAction, audience: "model" | "app"): boolean {
  return !action.visibility?.length || action.visibility.includes(audience)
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
