// 与 specs/backend-api-contract.md 对齐的类型定义。

export type SourceType = "user" | "group"

export type SubscriptionMode =
  | "transparent"
  | "translate_with_source"
  | "translate_private"

export type SendPolicy = "approval" | "auto" | "always"

export type AgentRole = "standard" | "global"
export type PromptRole = "general" | "operations" | "hr" | "engineering" | "handoff"
export type PromptRisk = "permissive" | "balanced" | "conservative"
export type ExecutionPolicy = "required" | "auto" | "disabled"

export type ReplyMode = "full" | "result_only"

export type ReactionScope = "triggered" | "mentions"


export type InboxStatus =
  | "queued"
  | "processing"
  | "draft"
  | "sent"
  | "ignored"
  | "failed"
  | "superseded"
  | "pending_reply"

export interface SubscriptionSource {
  type: SourceType
  target: string
  target_open_id?: string
  conversation_id?: string
  profile?: string
}

export interface AgentConfig {
  api_protocol?: "openai" | "anthropic" | "jev"
  base_url?: string
  api_key?: string
  type: string
  work_dir: string
  permission_mode: string
  system_prompt: string
  model: string
  options: Record<string, unknown>
}

export interface PromptProfile {
  role?: PromptRole
  risk?: PromptRisk
  source?: string
  role_instructions?: string
  risk_instructions?: string
}

export interface Subscription {
  id: string
  name: string
  owner_name?: string
  agent_role?: AgentRole
  prompt_profile?: PromptProfile
  platform: string
  source: SubscriptionSource
  mode: SubscriptionMode
  send_policy: SendPolicy
  execution_policy?: ExecutionPolicy
  rules: string
  execution_rules: string
  reply_rules: string
  reply_disclaimer?: boolean | null
  reply_disclaimer_text?: string
  reply_mode?: ReplyMode
  proxy_agent?: string
  execution_agent?: string
  proxy?: Partial<AgentConfig>
  execution?: Partial<AgentConfig>
  enabled?: boolean | null
  dream_enabled?: boolean
  last_active_at?: string
  session_id?: string
  session_work_dir?: string
  session_agent_type?: string
  execution_session?: ExecutionSessionInfo
  trigger_scope?: "all" | "others" | "me" | "none"
  trigger_keywords?: string[] | null
  reaction_emoji?: string
  reaction_scope?: ReactionScope
  allow_extended_send?: boolean
  allow_cross_subscription_coordination?: boolean | null
  skip_if_owner_replied?: boolean | null
  /**
   * pre-round 闸：agent 启动前就判定“已回复”并直接忽略该轮（省 token）。
   * 缺省继承 skip_if_owner_replied；显式设置后两者独立。
   */
  skip_pre_round_if_owner_replied?: boolean | null
  created_by?: string
  default_subscription_kind?: "direct" | "group_mentions" | (string & {})
  /** 只读运行态：会话属于外部组织；授权成功后仍保留。 */
  external_org?: boolean
  /** 只读运行态：仍未解决的摄取问题，健康时缺省。 */
  ingest_issue?: SubscriptionIngestIssue
}

export type SubscriptionIngestIssueKind = "cross_org_unauthorized" | (string & {})

export interface SubscriptionIngestIssue {
  kind: SubscriptionIngestIssueKind
  profile?: string
  message?: string
  external_org?: boolean
  failures?: number
  first_seen_at: string
  last_seen_at: string
  next_attempt_at?: string
  resolved_at?: string
}

export type CrossOrgGrantType = "timed" | "permanent"

export interface DWSCrossOrgAuthorizationInput {
  subscription_id?: string
  profile?: string
  grant_type: CrossOrgGrantType
  ttl?: string
  confirmed: boolean
}

export interface DWSCrossOrgAuthorizationResponse {
  status: string
  profile: string
  organization?: string
  grant_type: CrossOrgGrantType
  ttl?: string
  expires_at?: string
  message?: string
  resolved_subscriptions: string[]
  /** 是否排队了一次后台回补轮询；已有回补在跑时为 false，窗口仍会被后续轮询补齐。 */
  replay_scheduled: boolean
}

export interface ReactionEmojiOptions {
  random_value: "random"
  emojis: string[]
}

export interface NotificationsConfig {
  enabled: boolean
  reply_sent: boolean
  draft_ready: boolean
  execution_done: boolean
  failed: boolean
  agent_notify: boolean
}

// A2AConfig 与后端 dingconfig.A2AConfig 对齐。仅暴露前端需要感知的字段：
// backend_agent 会按 key 名引用 agents map，settings 页对 agent 做删除/重命名时
// 要一并检查它，避免让 a2a 桥接指向不存在的 agent。
export interface A2AConfig {
  enabled?: boolean
  backend_agent?: string
  card_name?: string
  card_description?: string
  auth_token?: string
}

export interface Config {
  default_proxy_agent?: string
  default_execution_agent?: string
  default_router_agent?: string
  global_execution_rules?: string
  global_reply_rules?: string
  prompt_profile?: PromptProfile
  runtime: Record<string, unknown> & {
    allow_cross_subscription_coordination?: boolean
  }
  agents: Record<string, AgentConfig>
  platforms: Record<string, Record<string, unknown>>
  subscriptions: Subscription[]
  notifications: NotificationsConfig
  a2a?: A2AConfig
}

export interface DingAttachment {
  kind: string
  type?: string
  resource_id?: string
  local_path?: string
  file_name?: string
  mime_type?: string
  error?: string
}

export interface QuotedMessage {
  id?: string
  sender?: string
  content: string
  create_time?: string
}

export interface DingMessage {
  id: string
  open_message_id: string
  conversation_id?: string
  sender?: string
  sender_user_id?: string
  sender_open_id?: string
  is_self?: boolean
  content: string
  attachments?: DingAttachment[]
  create_time?: string
  create_time_unix_milli?: number
  profile?: string
  quoted_message?: QuotedMessage
  raw?: Record<string, unknown>
}

export interface Decision {
  action: "ignore" | "reply" | "execute" | "ask_user" | string
  reasoning: string
  task?: string
  reply_draft?: string
  send_policy_override?: "" | SendPolicy
}

export interface TokenCounts {
  input_tokens: number | null
  output_tokens: number | null
  cache_read_tokens: number | null
  cache_write_tokens: number | null
  reasoning_tokens: number | null
}

export interface AgentEvent {
  token_usage?: TokenCounts
  at: string
  role: "proxy" | "execution" | string
  type: string
  content?: string
  tool_name?: string
  tool_call_id?: string
  tool_input?: string
  tool_result?: string
  tool_status?: string
  session_id?: string
  execution_session_id?: string
  exec_id?: string
  request_id?: string
  done: boolean
  error?: string
  input_tokens?: number
  output_tokens?: number
  metadata?: Record<string, unknown>
  raw_tool_input?: Record<string, unknown>
  questions?: unknown[]
  control?: string
}

export interface UserInstruction {
  owner_authored?: boolean
  attachments?: DingAttachment[]
  at?: string
  content: string
  [key: string]: unknown
}

export interface ExecResultEvent {
  exec_id: string
  item_id: string
  session_id?: string
  name?: string
  workspace?: string
  result: string
  error?: string
}

export type ActionType =
  | "reply"
  | "react"
  | "react_text"
  | "unreact"
  | "todo_create"
  | "todo_update"
  | "todo_done"
  | "recall"
  | "attachment"

export interface RecallTarget {
  target_item_id: string
  target_plan_id: string
  target_action_id: string
}

export interface TodoAssignee {
  kind: "self" | "message_sender" | "contact_query"
  message_id?: string
  query?: string
}

export interface TodoTarget {
  task_id?: string
  title_query?: string
}

export interface TodoReminder {
  kind: "before_due" | "at_time"
  offset_minutes?: number
  at?: string
}

export interface TodoRecurrence {
  frequency: "daily" | "weekly" | "monthly" | (string & {})
  interval?: number
  weekday?: string
  month_day?: number
}

export interface TodoPatch {
  title?: string
  due_at?: string
  priority?: number
  reminder?: TodoReminder
  clear_reminder?: boolean
}

export interface ActionPlanAction {
  action_id: string
  ref: string
  type: ActionType
  depends_on?: string[]
  anchor_message_id?: string
  mention_sender_message_ids?: string[]
  additional_open_ids?: string[]
  quote?: boolean
  content?: string
  review_basis?: string
  emoji?: string
  media_type?: "file" | "audio" | "video"
  file_path?: string
  sha256?: string
  assignee?: TodoAssignee
  target?: TodoTarget
  title?: string
  background?: string
  due_at?: string
  reminder?: TodoReminder
  recurrence?: TodoRecurrence
  priority?: number
  patch?: TodoPatch
  done?: boolean
  recall_target?: RecallTarget
  resolved_executor_user_id?: string
  todo_intent_key?: string
  reuse_todo_task_id?: string
  resolved_todo_task_id?: string
}

export interface ActionPlan {
  item_id: string
  revision: number
  plan_id: string
  plan_hash: string
  force_draft?: boolean
  supersedes_plan_id?: string
  continue_turn?: boolean
  actions: ActionPlanAction[]
}

export type ActionDeliveryStatus =
  | "pending"
  | "sending"
  | "sent"
  | "failed"
  | "partial_failed"
  | "unknown"
  | "skipped"

export interface ActionSubstep {
  status: "pending" | "sending" | "sent" | "failed" | "unknown" | "skipped"
  error?: string
}

export interface TodoActionProgress {
  create: ActionSubstep
  background_comment: ActionSubstep
  reminder: ActionSubstep
}

export interface ActionAttempt {
  plan_id: string
  action_id: string
  type: ActionType
  payload_hash: string
  status: ActionDeliveryStatus
  delivery_uncertain?: boolean
  started_at?: string
  sent_at?: string
  resource_id?: string
  error?: string
  todo?: TodoActionProgress
  delivery_uuid?: string
  remote_task_id?: string
  remote_message_id?: string
  platform_audit_ref?: string
  platform_audit_ref_kind?: "open_message_id" | "open_task_id" | "delivery_uuid"
  remote_conversation_id?: string
  remote_profile?: string
  remote_profile_tag?: string
  outbound_content_hash?: string
  recall_status?: ActionDeliveryStatus | "recalling" | "recalled"
  recall_started_at?: string
  recalled_at?: string
  recall_error?: string
}

// InboxItem 是一个处理轮次（round）：聚合窗内的一批消息共享一次
// proxy 决策和至多一次 execution。message 为首条消息（兼容旧数据）。
export interface KnowledgeRead {
  path: string
  /** 没有表示当时没能记下版本，回看不了 */
  commit_sha?: string
  version_at: string
  partial?: boolean
}

export interface InboxItem {
  /** 后端验证的 Agent App 临时对话出站记录；不属于 YAML 订阅。 */
  talk_id?: string
  subscription_message?: SubscriptionInternalMessage
  continuation?: { id: string; kind: "delegate" | "result" | "wake"; return_id?: string }
  id: string
  revision: number
  subscription_id: string
  subscription: string
  /** 这一轮由哪个 Stand 按哪条 CC 处理 */
  stand_id?: string
  /** 这一轮查过的资料和当时的版本，只给本人看 */
  knowledge_reads?: KnowledgeRead[]
  /** 这一轮提的资料修改建议 */
  knowledge_proposals?: string[]
  cc_id?: string
  cc_stacked?: boolean
  /** 定时 CC 的原计划时刻，追问和执行回传沿用同一时刻。 */
  timer_due_at?: string
  script_result?: string
  /** 业务命中的可选外部摘要，不参与权限判断。 */
  script_message?: string
  /** 脚本正常命中的原始事件。检查异常的提醒没有该 ID，只向本人展示。 */
  script_hit_event_id?: number
  console_target_task_id?: string
  /** 和 Stand 直接对话的轮次：属于哪一次对话。这类轮次只在和 Stand 的对话里显示 */
  chat_session?: string
  status: InboxStatus
  created_at: string
  updated_at: string
  message: DingMessage
  messages?: DingMessage[]
  triggered_message_ids?: string[]
  /** 直发（绕过 proxy） */
  direct?: boolean
  /** 控制台内部问答；Agent 结果不会自动发送到钉钉 */
  control_only?: boolean
  /** 来自控制台的轮次；仅在明确授权时允许 Agent 提议外发 */
  console_origin?: boolean
  owner_command?: { message_id: string; content: string }
  steered_to?: string
  source: SubscriptionSource
  mode: SubscriptionMode
  send_policy: SendPolicy
  decision?: Decision
  execution_result?: string
  async_exec?: boolean
  delivered_execution_result?: boolean
  delivered_instr_count?: number
  delivered_exec_result_count?: number
  round_event_offset?: number
  reply_draft?: string
  reply_quote?: boolean
  reply_at_open_ids?: string[]
  reply_explicit_at?: boolean
  parent_id?: string
  sent_at?: string
  error?: string
  instructions?: UserInstruction[]
  events?: AgentEvent[]
  user_interrupted?: boolean
  exec_results?: ExecResultEvent[]
  action_plan?: ActionPlan
  action_attempts?: ActionAttempt[]
  action_plan_history?: Array<{ plan: ActionPlan; replaced_at: string }>
}

/** 全局动态的只读投影。preview 和 message.content 是摘要，不能用于编辑或批准。 */
export type InboxRow = Pick<InboxItem,
  "id" | "revision" | "subscription_id" | "subscription" | "status" | "created_at" | "updated_at" |
  "sent_at" | "stand_id" | "cc_id" | "timer_due_at" | "triggered_message_ids" | "send_policy"> & {
  message: Pick<DingMessage, "id" | "sender" | "content">
  preview?: string
  script?: boolean
  no_reply?: boolean
  plan_id?: string
  action_count?: number
  delivery_state?: BlockedInboxEntry["delivery_state"]
  can_dismiss?: boolean
  internal_continuation?: boolean
} & Pick<InboxItem,
  // 对话时间线、旧版 server 和 demo 返回完整轮次，同一套筛选也适用。
  "chat_session" | "script_result" | "decision" | "continuation" | "reply_draft" | "action_plan" | "action_attempts">

/** 阻塞汇总条目：failed 或 attempt 处于 unknown/sending/不可确认的轮次。 */
export interface BlockedInboxEntry {
  id: string
  subscription_id: string
  subscription: string
  status: InboxStatus
  delivery_state: "failed" | "uncertain" | "sending"
  error?: string
  age_seconds: number
  suggested_action: "retry" | "reconcile" | "restart"
}

export interface BatchActionResult {
  id: string
  ok: boolean
  reason?: string
}

export interface BatchRetryResponse {
  retried: number
  results: BatchActionResult[]
}

export interface BatchDismissResponse {
  dismissed: number
  results: BatchActionResult[]
}

export interface SubscriptionMessages {
  messages: DingMessage[]
  pending: InboxItem[]
  has_more?: boolean
  next_before?: string
  next_cursor?: string
  archive?: { count: number; payload_bytes: number; warning: boolean }
  sync_error?: DWSAvailabilityIssue
}

export interface DWSAvailabilityIssue {
  kind: string
  message: string
  hint?: string
  action?: string
  subscription_id?: string
}

export interface DWSInstallState {
  status: "idle" | "opened" | "installing" | "success" | "failed"
  action?: "installed" | "skipped"
  version?: string
  path?: string
  source?: string
  error?: string
  command?: string
  started_at?: string
  finished_at?: string
}

export interface DWSStatusResponse {
  installed: boolean
  bin: string
  authenticated: boolean
  auth_error?: DWSAvailabilityIssue
  version_ok: boolean
  version?: Record<string, unknown>
  version_error?: DWSAvailabilityIssue
  minimum_version: string
  self_ok: boolean
  // get-self 失败但 fallback 验证认证 OK 时为 true;此时 self 为空,需走 override
  self_degraded?: boolean
  self?: SelfInfo
  self_error?: DWSAvailabilityIssue
  self_source?: "dws" | "conversations" | "manual" | "cache"
  identity_count?: number
  identity_profiles?: DWSIdentityProfile[]
  authorization?: DWSAuthorizationSummary
  subscription_issues?: DWSAvailabilityIssue[]
  install_command: string
  login_command: string
}

export interface DWSIdentityProfile {
  organization?: string
  profile: string
  ready: boolean
  source?: string
  cached?: boolean
  message: string
}

export interface DWSAuthorizationSummary {
  state: "available" | "all_granted" | "partial" | "blocked" | "unavailable"
  all_granted: boolean
  profile_count: number
  pending_count: number
  blocked_count: number
  login: "ready" | "required"
  organization_policy: "allowed" | "denied" | "unknown"
  application_permission: "ready" | "required" | "unknown"
  behavior_authorization: "granted" | "partial" | "blocked" | "unknown"
  message?: string
}

export interface DWSAuthorizationItem {
  scope: string
  product_code: string
  product_name: string
  display_name: string
  risk_level: string
  current_status: string
  grantable: boolean
  plan_status: "selected" | "skipped" | "pending" | "granted" | "unselected"
  grant_type: "permanent"
}

export interface DWSAuthorizationProfile {
  profile: string
  corp_id: string
  organization: string
  account: string
  status: string
  active: boolean
  primary: boolean
  current: boolean
  exact_profile: boolean
  deletable: boolean
  referenced_subscriptions: number
  state: string
  all_granted: boolean
  pending_count: number
  blocked_count: number
  items: DWSAuthorizationItem[]
  selected_scopes: string[]
  skipped_scopes: string[]
  pending_scopes: string[]
  issue?: DWSAvailabilityIssue
}

export interface DWSAuthorizationDetails {
  plan_id?: string
  summary: DWSAuthorizationSummary
  profiles: DWSAuthorizationProfile[]
}

export interface DWSAuthorizationGrantInput {
  profile: string
  grant_type: "permanent"
  confirmed: boolean
}

export interface DWSAuthorizationGrantProfileResult {
  profile: string
  organization: string
  scopes: string[]
  status: "completed" | "pending" | "failed"
  code?: string
  message?: string
  authorization_url?: string
}

export interface DWSAuthorizationGrantResponse {
  status: "completed" | "pending" | "partial"
  results: DWSAuthorizationGrantProfileResult[]
  details: DWSAuthorizationDetails
}

export interface DWSProfileDeleteInput {
  profile: string
  confirmed: boolean
}

export interface DWSProfileDeleteResponse {
  status: "deleted"
  details: DWSAuthorizationDetails
}

export interface DWSProfileRepairEntry {
  subscription_id: string
  subscription_name?: string
  action: "repaired" | "unresolved" | "skipped"
  trigger: string
  profile?: string
  reason?: string
}

export interface DWSProfileRepairResult {
  status: "completed" | "background" | "already_running"
  repaired?: number
  unresolved?: number
  skipped?: number
  repaired_items?: DWSProfileRepairEntry[]
  unresolved_items?: DWSProfileRepairEntry[]
}

// 跨组织批量授权的一个账号结果。status=submitted 表示命令已提交，
// 但钉钉宿主可能仍要求二次确认（命令成功 ≠ 生效）。
export interface UnifiedRepairCrossOrgEntry {
  profile: string
  organization?: string
  status: "submitted" | "failed"
  ttl?: string
  expires_at?: string
  message?: string
  resolved_subscriptions?: string[]
}

export interface UnifiedRepairManualEntry {
  subscription_id: string
  subscription_name?: string
  reason: string
}

// 存量固化预览的一行：一条空 profile 单聊、将钉的组织与依据。
// basis: default=无摄取证据按既有语义钉主组织；evidence=摄取记录表明次组织供数。
export interface StockMigrationEntry {
  subscription_id: string
  subscription_name?: string
  profile: string
  organization?: string
  basis: "default" | "evidence"
  evidence?: string
}

// 存量固化预填清单：entries 可一键确认，manual 为证据冲突/无法判定项。
// 未确认不落盘。
export interface StockMigrationPreview {
  entries: StockMigrationEntry[]
  manual: UnifiedRepairManualEntry[]
}

export interface StockMigrationConfirmEntryResult {
  subscription_id: string
  subscription_name?: string
  profile: string
  status: "confirmed" | "skipped"
  reason?: string
}

export interface StockMigrationConfirmResponse {
  confirmed: StockMigrationConfirmEntryResult[]
  skipped: StockMigrationConfirmEntryResult[]
}

// 顶部「刷新连接」一轮结束后的结构化汇总：改绑数、跨组织授权已提交
// 账号列表、仍需手动处理清单。
export interface UnifiedRepairSummary {
  status: "completed" | "background"
  rebound: number
  rebound_pending?: boolean
  cross_org_submitted: UnifiedRepairCrossOrgEntry[]
  cross_org_failed: UnifiedRepairCrossOrgEntry[]
  manual_required: UnifiedRepairManualEntry[]
  stock_migration?: StockMigrationPreview
  // 一键到底：本轮直接落盘的存量固化条数（含歧义归入默认组织）。
  org_bound?: number
  // 本轮已提交授权覆盖（解除隔离）的订阅数；status=background 时给不出。
  cross_org_applied?: number
  note?: string
}

// 修复面板修复前态的两分类计数（只读，不触发修复）。
export interface RepairPreview {
  org_unclear_total: number
  org_unclear_resolvable: number
  org_unclear_default: number
  cross_org_unauthorized: number
}

export interface DWSFixResponse {
  status: "online" | "needs_identity"
  action: "cache_refresh" | "upgrade"
  daemon?: "restarted"
  checks?: Array<"profile" | "search" | "fetch">
  profile_repair?: DWSProfileRepairResult
  unified_repair?: UnifiedRepairSummary
  identity_repair?: DWSIdentityProfile[]
  health: DWSStatusResponse
}

export interface Contact {
  name: string
  nick: string
  userId: string
  openDingTalkId: string
  department: string
  profile?: string
}

export interface Group {
  title: string
  openConversationId: string
  memberCount: number
  myRole: string
  groupType: string
  createAt: string
  profile?: string
}

// ActiveConversation 对应后端 dingtalkdws.ActiveConversation,
// 来自 dws chat list-unread-conversations / list-top-conversations 的解析结果。
// 单聊 source.type="user" 时 target/userId 可能空(resolveUnreadDirect 搜不到),
// 前端据此渲染 disabled 行提示用户走「搜人」tab 手动找。
export interface ActiveConversation {
  id: string
  title: string
  type: string
  unread_count: number
  source: SubscriptionSource
  raw?: Record<string, unknown>
}

export interface SelfInfo {
  nick: string
  name: string
  userId: string
  openId: string
}

// ActiveProfile 对应后端 dingtalkdws.ActiveProfile（GET /api/dws/active-profiles）。
// profile 是轮询 tag（主组织为空串），organization 是当前组织名；
// 添加订阅对话框据此给每个候选显式标注组织。
export interface ActiveProfile {
  profile: string
  organization: string
  primary: boolean
  current: boolean
}

export type DeviceLoginStatus =
  | "idle"
  | "starting"
  | "pending"
  | "success"
  | "error"

export interface DeviceLoginState {
  status: DeviceLoginStatus
  user_code?: string
  verification_uri_complete?: string
  message?: string
}

export interface DaemonStatus {
  running: boolean
  pid: number | string | null
}

export interface StatusResponse {
  app?: string
  pid?: number
  version?: string
  commit?: string
  build_time?: string
  data_dir?: string
  server_addr?: string
  config_path?: string
  registered_agents?: string[]
  agent_plugins?: { type: string; display_name: string }[]
  platform_plugins?: { type: string; display_name: string }[]
  platform_instances?: { name: string; type: string; display_name: string; directory: boolean }[]
  pending_update?: {
    expected_version: string
    requested_at?: string
    confirmed?: boolean
    unconfirmed?: boolean
  }
}

export interface VersionCheckResponse {
  current_version: string
  current_commit?: string
  latest_version: string
  latest_commit?: string
  pub_date?: string
  notes?: string
  download_url?: string
  manifest_url: string
  has_update: boolean
  reason?: string
  update_action?: "apply" | "source_restart" | "desktop_installer" | "manual"
  can_apply_update?: boolean
  update_guidance?: string
  runtime_owner?: "standalone" | "source-launchd" | "desktop" | "custom" | "unknown"
  web_source?: "embedded" | "external" | "unavailable"
  update_token?: string
}

export interface VersionUpdateResponse {
  current_version: string
  latest_version: string
  installed_version?: string
  restarting: boolean
  message: string
}

export interface ExecutionSessionInfo {
  key: string
  id?: string
  /** Optional only for compatibility with servers predating the unified catalog. */
  kind?: "managed" | "external"
  work_dir: string
  agent_work_dir?: string
  session_id: string
  agent_session_id?: string
  name?: string
  workspace?: string
  agent_type?: string
  agent_config_name?: string
  status: "idle" | "running" | "failed" | "unknown"
  status_source?: "registry" | "provider" | "unavailable" | string
  /** Optional only for compatibility with servers predating continuation gating. */
  can_continue?: boolean
  blocked_reason?: string
  provider_source?: string
  current_task?: string
  summary?: string
  last_result_summary?: string
  subscriptions: string[]
  last_used_item_id?: string
  last_event_at?: string
}

export interface BrowserNotification {
  title: string
  body?: string
  tag?: string
  subscription_id?: string
  url?: string
}

export type SseEventName =
  | "subscriptions_changed"
  | "config_changed"
  | "message_received"
  | "messages_synced"
  | "inbox_created"
  | "inbox_updated"
  | "proxy_decision"
  | "agent_event"
  | "reply_draft_ready"
  | "reply_sent"
  | "inbox_failed"
  | "inbox_ignored"
  | "user_instruction"
  | "browser_notification"
  | "dws_device_login"
  | "memory_init_complete"
  | "memory_init_failed"

/** 事项台账里抄下的一条群消息：引用内容，不是指令 */
export interface MissionQuote {
  message_id?: string
  user_id?: string
  name?: string
  sent_at?: string
  /** 平台标的是不是 Agent 代发；没有标明时不带 */
  agent_sent?: "yes" | "no"
  /** 本人账号发的 */
  self?: boolean
  text?: string
}
export interface MissionPerson { user_id?: string; name?: string }
export type MissionWaitWho = "requester" | "member" | "owner" | "external"
/** 台账里的一条记录；后端会加新的种类，不认识的照常列出 */
export interface MissionLedgerEntry {
  seq: number
  kind: string
  created_at: string
  by?: "stand" | "owner" | "bridge"
  stand_id?: string
  by_round?: string
  part?: string
  text?: string
  baseline?: boolean
  state?: string
  reason?: string
  ref?: number
  expects?: string
  purpose?: string
  wait_for?: MissionPerson & { who: MissionWaitWho }
  message?: MissionQuote
  person?: MissionPerson
  reminder_days?: number
}
export interface MissionWait extends MissionPerson { seq: number; who: MissionWaitWho; text: string; since: string; by: string }
export type MissionStopReason = "no_progress" | "listen_stopped" | "end_proposed"
/** 一件事此刻的样子，后端现算 */
export interface MissionWork {
  status: "following" | "waiting" | "ended"
  waiting?: MissionWait[]
  stopped?: { reason: MissionStopReason; entry?: MissionLedgerEntry }[]
  feedback?: { seq: number; message: MissionQuote }
  behind?: Record<string, number>
}
/** 来源 CC 此刻的归属；没有来源 CC 的旧事项没有 */
export interface MissionAssignment {
  state: "active" | "unconfirmed" | "cc_missing"
  /** 来源 CC 现在交给的 Stand，确认时原样带回 */
  stand_id?: string
  confirmed_stand_id?: string
}
export interface MissionRecord {
  id: string
  origin_subscription_id: string
  origin_cc_id?: string
  origin_stand_id?: string
  requester?: { user_id?: string; name?: string; source_message_id?: string; sent_at?: string; text?: string }
  participants: string[]
  goal: string
  context?: string
  progress?: string
  source_message_ids?: string[]
  created_at: string
  updated_at: string
  archived_at?: string
  assignment?: MissionAssignment
  /** 没有就是没开长期跟进 */
  follow?: { since: string; reminder_days: number }
  /** 关注成员 */
  members?: MissionPerson[]
  work?: MissionWork
}
export interface SubscriptionInternalMessage {
  id: string
  from_stand_id?: string
  to_stand_id?: string
  from: string
  to: string
  content: string
  mission_id?: string
  in_reply_to?: string
  created_at: string
  status?: InboxStatus
}
export interface MissionRecordPage { records: MissionRecord[]; next_offset?: number }
export interface MissionRecordDetail { record: MissionRecord; ledger?: MissionLedgerEntry[]; ledger_more?: boolean; messages: SubscriptionInternalMessage[]; next_offset?: number }
