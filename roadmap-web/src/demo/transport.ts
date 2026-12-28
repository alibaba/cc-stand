import type { InboxItem, Subscription } from "@/types/api"
import { demoUsage } from "./usage-data"
import { createSubscription, demoEvent, demoMessage, demoNow, demoSelf, markDemoSent } from "./data"
import { getDemoState } from "./store"
import { isRoadmapMode } from "./roadmap/mode"
import { handleRoadmapRequest, harnessConfig, outboundBlock, refreshLastActive, saveHarnessConfig } from "./roadmap/session-triggers/backend"
import { adoptConversation, handleConversationRuleRequest, sendAsOwner, withRuleInfo } from "./roadmap/session-triggers/conversation-rules-backend"

export const isDemoMode = import.meta.env.MODE === "demo" || window.location.pathname === "/help/demo"
let activeDesignCase = new URLSearchParams(location.search).get("case")
const approvalListeners = new Set<(itemId: string) => void>()
export function subscribeDemoApproval(listener: (itemId: string) => void) {
  approvalListeners.add(listener)
  return () => { approvalListeners.delete(listener) }
}
export function setDemoTransportCase(id: string) {
  activeDesignCase = id
}

const clone = <T,>(value: T): T => structuredClone(value)
const json = (body: BodyInit | null | undefined) => {
  if (!body) return {}
  if (typeof body === "string") {
    try { return JSON.parse(body) } catch { return {} }
  }
  if (body instanceof FormData) return Object.fromEntries(body.entries())
  return {}
}
const response = (data: unknown, status = 200, headers: Record<string, string> = {}) => new Promise<Response>((resolve) => {
  setTimeout(() => resolve(new Response(JSON.stringify(data), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  })), 45)
})

function dwsStatus() {
  return {
    installed: true,
    bin: "/usr/local/bin/dws",
    authenticated: true,
    version_ok: true,
    version: { version: "1.8.0-demo" },
    minimum_version: "1.0.0",
    self_ok: true,
    self: demoSelf,
    self_source: "dws",
    identity_count: 1,
    identity_profiles: [{ organization: "示例科技", account: demoSelf.name, profile: "", ready: true, source: "dws", message: "连接正常" }],
    authorization: {
      state: "all_granted", all_granted: true, profile_count: 1, pending_count: 0, blocked_count: 0,
      login: "ready", organization_policy: "allowed", application_permission: "ready", behavior_authorization: "granted",
    },
    subscription_issues: [],
    install_command: "dws install",
    login_command: "dws login",
  }
}

function promptProfiles() {
  return {
    roles: [
      { id: "general", label: "通用助手", description: "处理日常问答与工作协助。", instructions: "保持清晰、可靠。" },
      { id: "operations", label: "运营协作", description: "整理进度、风险与运营信息。", instructions: "关注事实和下一步。" },
      { id: "hr", label: "人事协作", description: "处理人事相关信息。", instructions: "保持谨慎并保护隐私。" },
      { id: "engineering", label: "工程协作", description: "处理研发任务与技术问题。", instructions: "优先提供可验证的结论。" },
      { id: "handoff", label: "交接整理", description: "整理上下文与交接事项。", instructions: "明确背景、现状和待办。" },
    ],
    risks: [
      { id: "permissive", label: "宽松", description: "允许较多自动操作。", instructions: "在授权范围内执行。" },
      { id: "balanced", label: "均衡", description: "兼顾效率与确认。", instructions: "重要动作需要确认。" },
      { id: "conservative", label: "保守", description: "优先只读与人工确认。", instructions: "默认只读。" },
    ],
    defaults: { role: "general", risk: "balanced" },
    hard_boundaries: ["不得伪造发送成功", "不得绕过发送策略", "不得泄露私有数据"],
  }
}

function promptPreview(subscriptionId?: string) {
  const state = getDemoState()
  const sub = state.subscriptions.find((entry) => entry.id === subscriptionId) || state.subscriptions[0]
  const sources = [
    { scope: "global", label: "全局规则", order: 1, rules: state.settings.global_execution_rules },
    { scope: "subscription", label: sub.name, order: 2, rules: sub.execution_rules },
  ]
  return {
    subscription_id: sub.id,
    profile: {
      role: { id: "general", label: "通用助手", source: "effective", instructions: "保持清晰、可靠。" },
      risk: { id: "balanced", label: "均衡", source: "effective", instructions: "重要动作需要确认。" },
      sources: [{ scope: "global", label: "全局默认", content: "通用助手 / 均衡" }],
    },
    modules: [{ id: "identity", title: "身份与边界", content: "你是 cc-stand 的工作助手。", editable: true }],
    execution: { sources, effective_rules: sources.map((entry) => entry.rules).join("\n"), system_prompt: "你是 cc-stand 的执行 Agent。", user_prompt: sub.execution_rules },
    reply: { sources: [], effective_rules: state.settings.global_reply_rules, system_prompt: "你是 cc-stand 的回复 Agent。", user_prompt: sub.reply_rules },
  }
}

function createTurn(subscription: Subscription, content: string): InboxItem {
  const itemId = `demo-local-${Date.now()}`
  const message = demoMessage(itemId, demoSelf.name, content)
  return {
    id: itemId,
    revision: 1,
    subscription_id: subscription.id,
    subscription: subscription.name,
    status: "processing",
    created_at: demoNow(),
    updated_at: demoNow(),
    message,
    messages: [message],
    triggered_message_ids: [message.id],
    source: clone(subscription.source),
    mode: subscription.mode,
    send_policy: subscription.send_policy,
    control_only: true,
    console_origin: true,
    decision: { action: "execute", reasoning: "本地 Demo 已受理。", task: content },
    instructions: [],
    events: [demoEvent("text", "本地 Demo 已接收请求，不会调用真实 Agent。", { done: false })],
    exec_results: [],
    action_attempts: [],
  }
}

export async function demoFetch(path: string, init?: RequestInit): Promise<Response> {
  const state = getDemoState()
  const url = new URL(path, "http://demo.local")
  const method = init?.method?.toUpperCase() || "GET"
  const body = json(init?.body) as Record<string, string>
  const { pathname } = url

  const roadmapReply = handleConversationRuleRequest(method, pathname, body) ?? handleRoadmapRequest(method, pathname, url.searchParams, body)
  if (roadmapReply) return response(roadmapReply.data, roadmapReply.status)

  if (method === "GET" && pathname === "/api/status") {
    const agentPlugins = [{ type: "qwen", display_name: "Qwen" }, { type: "codex", display_name: "Codex" }]
    if (isRoadmapMode()) agentPlugins.push(
      { type: "claudecode", display_name: "Claude Code" },
      { type: "qwenwork", display_name: "QwenWork" },
    )
    return response({
      app: "cc-stand", pid: 8420, version: "2.6.8", commit: "demo-script", build_time: demoNow(),
      data_dir: "~/Demo/cc-stand", server_addr: "demo.local", config_path: "~/Demo/cc-stand.yaml",
      registered_agents: agentPlugins.map(({ type }) => type), agent_plugins: agentPlugins,
      platform_plugins: [{ type: "dingtalkdws", display_name: "钉钉 DWS" }],
      platform_instances: [{ name: "dingtalkdws", type: "dingtalkdws", display_name: "钉钉 DWS", directory: true }],
    })
  }
  if (method === "GET" && pathname === "/api/self") return response(demoSelf)
  if (method === "GET" && pathname === "/api/version/check") return response({ current_version: "2.6.8", latest_version: "2.6.8", manifest_url: "demo://manifest", has_update: false, runtime_owner: "standalone", web_source: "embedded" })
  if (pathname === "/api/config") {
    const roadmap = isRoadmapMode()
    if (roadmap) Object.assign(state.config, harnessConfig())
    if (method === "GET") return response(state.config, 200, { ETag: '"demo-config"' })
    if (method === "PUT") {
      Object.assign(state.config, body)
      if (roadmap) saveHarnessConfig(state.config)
      return response(state.config, 200, { ETag: '"demo-config-next"' })
    }
  }
  if (method === "GET" && pathname === "/api/usage" && isRoadmapMode()) {
    const agents = harnessConfig()?.agents ?? state.config.agents
    return response(demoUsage(new Date(demoNow()), url.searchParams, agents, state.subscriptions))
  }
  if (method === "GET" && pathname === "/api/v1/settings") return response({ ok: true, data: state.settings })
  if (method === "PATCH" && pathname === "/api/v1/settings") { Object.assign(state.settings, body); return response({ ok: true, data: state.settings }) }
  if (method === "GET" && pathname === "/api/prompt-profiles") return response(promptProfiles())
  if (method === "POST" && pathname === "/api/prompt-preview") return response(promptPreview(body.subscription_id))
  if (method === "GET" && pathname === "/api/reaction-emojis") return response({ random_value: "random", emojis: ["👍", "✅", "👀"] })
  if (method === "GET" && pathname === "/api/subscriptions") {
    if (!isRoadmapMode()) return response(state.subscriptions)
    refreshLastActive()
    return response(state.subscriptions.map(withRuleInfo))
  }
  if (method === "GET" && pathname === "/api/inbox") {
    const subscriptionId = url.searchParams.get("subscription_id")
    return response(state.inbox.filter((entry) => !subscriptionId || entry.subscription_id === subscriptionId))
  }
  if (method === "GET" && pathname === "/api/inbox/blocked") return response([])
  if (method === "GET" && pathname === "/api/execution-sessions") return response(state.executionSessions)
  if (method === "GET" && pathname === "/api/sessions") return response(Object.fromEntries(state.subscriptions.map((entry) => [entry.id, entry.session_id || ""])))
  if (method === "GET" && pathname === "/api/daemon/status") return response(state.daemon)
  if (method === "POST" && pathname === "/api/daemon/start") { state.daemon = { running: true, pid: 8420 }; return response({ status: "ok" }) }
  if (method === "POST" && pathname === "/api/daemon/stop") { state.daemon = { running: false, pid: null }; return response({ status: "ok" }) }
  if (method === "POST" && pathname === "/api/poll-once") return response({ new_messages: 0 })
  if (method === "GET" && pathname === "/api/dws/status") return response(dwsStatus())
  if (method === "GET" && pathname === "/api/dws/authorization") return response({
    plan_id: "demo-auth",
    summary: { state: "all_granted", all_granted: true, profile_count: 1, pending_count: 0, blocked_count: 0, login: "ready", organization_policy: "allowed", application_permission: "ready", behavior_authorization: "granted" },
    profiles: [{ profile: "", corp_id: "demo-corp", organization: "示例科技", account: demoSelf.name, status: "ready", active: true, primary: true, current: true, exact_profile: true, deletable: false, referenced_subscriptions: 1, state: "all_granted", all_granted: true, pending_count: 0, blocked_count: 0, items: [], selected_scopes: [], skipped_scopes: [], pending_scopes: [] }],
  })
  if (method === "GET" && pathname === "/api/dws/repair-preview") return response({ org_unclear_total: 0, org_unclear_resolvable: 0, org_unclear_default: 0, cross_org_unauthorized: 0 })
  if (method === "POST" && pathname === "/api/dws/fix") return response({ status: "online", action: "cache_refresh", health: dwsStatus(), unified_repair: { status: "completed", rebound: 0, cross_org_submitted: [], cross_org_failed: [], manual_required: [] } })
  if (method === "GET" && pathname === "/api/dws/active-profiles") return response([{ profile: "", organization: "示例科技", account: demoSelf.name, primary: true, current: true }])
  if (method === "GET" && pathname === "/api/session-shortcuts") return response(state.executionSessions.map((entry) => ({ key: entry.key, name: entry.name, role: "execution", source: "subscription", agent_type: entry.agent_type, session_id: entry.session_id, work_dir: entry.work_dir, state_dir: "~/.cc-stand/demo", status: entry.status, blocked_reason: "", resume_command: `cc-stand resume ${entry.session_id}` })))
  if (method === "POST" && pathname === "/api/session-shortcuts/open") return response({ status: "ok" })
  if (method === "POST" && pathname === "/api/codex/projects/open") return response({ status: "ok", path: body.path })
  if (method === "GET" && pathname === "/api/missions") {
    const subscriptionId = url.searchParams.get("subscription_id")
    return response({ records: state.missions.filter((entry) => entry.participants.includes(subscriptionId || "")) })
  }
  // 路线图：添加对话能一路走到建好——搜人、搜群、置顶给几条示例，建好的对话进演示数据
  if (isRoadmapMode()) {
    const query = (url.searchParams.get("q") ?? url.searchParams.get("query") ?? url.searchParams.get("keyword") ?? "").trim()
    const people = [
      { name: "周杨", nick: "周杨", userId: "u-zhouyang", openDingTalkId: "demo-open-zhouyang", department: "产品设计部" },
      { name: "陈曦", nick: "陈曦", userId: "u-chenxi", openDingTalkId: "demo-open-chenxi", department: "数据平台部" },
      { name: "许清", nick: "许清", userId: "u-xuqing", openDingTalkId: "demo-open-xuqing", department: "体验设计部" },
      { name: "周敏", nick: "周敏", userId: "u-zhoumin", openDingTalkId: "demo-open-zhoumin", department: "研发效能部" },
    ]
    const groups = [
      { title: "新版登录页评审群", openConversationId: "cid-login-review", memberCount: 8, myRole: "member", groupType: "internal", createAt: "2026-12-01" },
      { title: "产品周报", openConversationId: "cid-weekly", memberCount: 23, myRole: "member", groupType: "internal", createAt: "2026-11-10" },
      { title: "设计走查小组", openConversationId: "cid-walkthrough", memberCount: 5, myRole: "owner", groupType: "internal", createAt: "2026-11-28" },
    ]
    const taken = new Set(state.subscriptions.map(({ name }) => name))
    if (method === "GET" && pathname === "/api/search/person") return response(people.filter(({ name }) => !query || name.includes(query)))
    if (method === "GET" && pathname === "/api/search/group") return response(groups.filter(({ title }) => !query || title.includes(query)))
    if (method === "GET" && pathname === "/api/conversations/top") return response([
      { id: "cid-login-review", title: "新版登录页评审群", type: "group", unread_count: 3, source: { type: "group", target: "新版登录页评审群", conversation_id: "cid-login-review", profile: "" } },
      { id: "cid-xuqing", title: "许清", type: "user", unread_count: 0, source: { type: "user", target: "许清", target_open_id: "demo-open-xuqing", conversation_id: "cid-xuqing", profile: "" } },
    ].filter(({ title }) => !taken.has(title)))
    if (method === "POST" && pathname === "/api/subscriptions") {
      const subscription = createSubscription(`sub-${Date.now().toString(36)}`, String(body.name))
      subscription.source = body.source as unknown as Subscription["source"]
      state.subscriptions = [subscription, ...state.subscriptions]
      state.config.subscriptions = state.subscriptions
      state.messages[subscription.id] = { messages: [], pending: [], has_more: false }
      adoptConversation(subscription)
      return response(withRuleInfo(subscription))
    }
    const initMemory = pathname.match(/^\/api\/subscriptions\/([^/]+)\/init-memory$/)
    if (method === "POST" && initMemory) return response({ status: "accepted" })
  }
  if (method === "GET" && pathname === "/api/search/person") return response([])
  if (method === "GET" && pathname === "/api/search/group") return response([])
  if (method === "GET" && pathname === "/api/conversations/top") return response([])

  let match = pathname.match(/^\/api\/subscriptions\/([^/]+)\/(.+)$/)
  if (match) {
    const subscriptionId = decodeURIComponent(match[1])
    const action = match[2]
    const subscription = state.subscriptions.find((entry) => entry.id === subscriptionId)
    if (!subscription) return response({ error: "Demo 订阅不存在" }, 404)
    if (method === "GET" && action === "messages" && activeDesignCase === "loading-skeleton") return new Promise<Response>(() => {})
    if (method === "GET" && action === "messages" && activeDesignCase === "history-error") return response({ error: "演示：历史消息加载失败，请重试。" }, 500)
    if (method === "GET" && action === "messages") return response({ ...state.messages[subscriptionId], pending: state.inbox.filter((entry) => entry.subscription_id === subscriptionId && ["queued", "processing", "draft"].includes(entry.status)) })
    if (method === "POST" && action === "messages/sync") return response({ subscription_id: subscriptionId, new_messages: 0 })
    if (method === "GET" && action === "prompt-preview") return response(promptPreview(subscriptionId))
    if (method === "POST" && action === "agent") {
      const entry = createTurn(subscription, body.content || "空消息")
      state.inbox.push(entry)
      state.messages[subscriptionId].messages.push(entry.message)
      return response(entry, 201)
    }
    if (method === "POST" && action === "send" && isRoadmapMode()) return response(sendAsOwner(subscriptionId, body.content), 201)
    if (method === "POST" && action === "new-session") { subscription.session_id = `demo-session-${Date.now()}`; return response({ status: "ok", session_id: subscription.session_id, work_dir: subscription.session_work_dir, agent_type: "qwen" }) }
    if (method === "POST" && action === "dismiss-all") { state.inbox.filter((entry) => entry.subscription_id === subscriptionId && ["draft", "failed"].includes(entry.status)).forEach((entry) => { entry.status = "ignored" }); return response({ dismissed: 1 }) }
    if (method === "GET" && action === "agents-md") return response({ content: `# ${subscription.name}\n\n${subscription.rules}\n\n${subscription.execution_rules}` })
    if (method === "GET" && action === "memory") return response(Object.entries(state.memory[subscriptionId] || {}).map(([name, content]) => ({ name, size: content.length, modified: demoNow() })))
    if (method === "GET" && action.startsWith("memory/")) { const name = decodeURIComponent(action.slice(7)); return response({ name, content: state.memory[subscriptionId]?.[name] || "" }) }
    if (method === "GET" && action === "dreams") return response(state.dreams[subscriptionId] || [])
  }

  match = pathname.match(/^\/api\/subscriptions\/([^/]+)$/)
  if (match && (method === "GET" || method === "PUT")) {
    const id = decodeURIComponent(match[1])
    const subscription = state.subscriptions.find((entry) => entry.id === id)
    if (!subscription) return response({ error: "Demo 订阅不存在" }, 404)
    if (method === "PUT") Object.assign(subscription, body)
    return response(isRoadmapMode() ? withRuleInfo(subscription) : subscription)
  }

  match = pathname.match(/^\/api\/inbox\/([^/]+)(?:\/(.+))?$/)
  if (match) {
    const id = decodeURIComponent(match[1])
    const entry = state.inbox.find((item) => item.id === id)
    if (!entry) return response({ error: "Demo 轮次不存在" }, 404)
    const action = match[2]
    if (method === "GET" && !action) return response(entry)
    if (method === "POST" && action === "approve") {
      // 批准的是草稿的内容，不等于本人写的：对话受「不外发」约束时照样不发，草稿留着
      const block = isRoadmapMode() ? outboundBlock(entry.subscription_id) : undefined
      if (block) return response({ error: `${block}。可以忽略这份草稿，或到对话页自己发。` }, 409)
      markDemoSent(entry)
      approvalListeners.forEach((listener) => listener(entry.id))
    }
    if (method === "POST" && action === "reply") { entry.reply_draft = body.content; markDemoSent(entry) }
    if (method === "POST" && action === "ignore") entry.status = "ignored"
    // 改行动方案里的回复草稿
    if (method === "POST" && action === "action-plan/reply") {
      const reply = entry.action_plan?.actions.find((item) => item.action_id === body.action_id)
      if (reply) reply.content = body.content
      entry.reply_draft = body.content
    }
    if (method === "POST" && action === "interrupt") { entry.status = "failed"; entry.error = "本地 Demo 已中断。" }
    if (method === "POST" && action === "instruction") { entry.instructions = [...(entry.instructions || []), { owner_authored: true, at: demoNow(), content: body.content }]; entry.status = "processing" }
    if (method === "POST" && action === "reprocess") entry.status = "processing"
    return response({ status: "ok" })
  }

  match = pathname.match(/^\/api\/execution-sessions\/([^/]+)\/(command|new-session)$/)
  if (match && method === "POST") {
    const id = decodeURIComponent(match[1])
    const execution = state.executionSessions.find((entry) => entry.key === id)
    if (!execution) return response({ error: "Demo Execution 不存在" }, 404)
    if (match[2] === "new-session") { execution.session_id = `demo-session-${Date.now()}`; execution.status = "idle"; return response({ status: "ok" }) }
    const entry = state.inbox.find((item) => item.subscription_id === body.subscription_id)
    if (entry) entry.instructions = [...(entry.instructions || []), { owner_authored: true, at: demoNow(), content: body.content }]
    return response({ status: "ok", item_id: entry?.id })
  }

  match = pathname.match(/^\/api\/missions\/([^/]+)$/)
  if (match && method === "GET") {
    const record = state.missions.find((entry) => entry.id === decodeURIComponent(match[1]))
    return record ? response({ record, messages: state.missionHistory[record.id] ?? [] }) : response({ error: "Demo Mission 不存在" }, 404)
  }

  return response({ error: `Demo 未覆盖：${method} ${pathname}` }, 404)
}

type Listener = EventListenerOrEventListenerObject
let activeSource: DemoEventSource | null = null

class DemoEventSource {
  onopen: ((event: Event) => void) | null = null
  onerror: ((event: Event) => void) | null = null
  onmessage: ((event: MessageEvent) => void) | null = null
  readyState = 1
  private listeners = new Map<string, Listener[]>()

  constructor(public url: string) {
    activeSource = this
    setTimeout(() => this.onopen?.(new Event("open")), 0)
  }

  addEventListener(name: string, listener: Listener) {
    this.listeners.set(name, [...(this.listeners.get(name) || []), listener])
  }

  removeEventListener(name: string, listener: Listener) {
    this.listeners.set(name, (this.listeners.get(name) || []).filter((entry) => entry !== listener))
  }

  close() {
    this.readyState = 2
    if (activeSource === this) activeSource = null
  }

  emit(name: string, payload: Record<string, unknown>) {
    const event = new MessageEvent(name, { data: JSON.stringify(payload) })
    for (const listener of this.listeners.get(name) || []) {
      if (typeof listener === "function") listener(event)
      else listener.handleEvent(event)
    }
  }
}

export function demoAwareFetch(path: string, init?: RequestInit): Promise<Response> {
  return isDemoMode ? demoFetch(path, init) : fetch(path, init)
}

export function createDemoAwareEventSource(url: string): EventSource {
  if (!isDemoMode) return new EventSource(url)
  return new DemoEventSource(url) as unknown as EventSource
}

export function emitDemoSnapshot(subscriptionId = "sub-zhou") {
  if (!activeSource) return
  activeSource.emit("subscriptions_changed", {})
  activeSource.emit("config_changed", {})
  activeSource.emit("inbox_updated", { subscription_id: subscriptionId })
  activeSource.emit("agent_event", { type: "demo_state", subscription_id: "sub-zhou" })
  activeSource.emit("execution_completed", {})
  activeSource.emit("mission_updated", {})
  activeSource.emit("roadmap_changed", {})
}
