import type { CCRule, TreeEntry } from "@/api/stands"
import type { InboxItem, Subscription } from "@/types/api"
import { demoEvent, demoMessage, demoNow, demoSelf, markDemoSent } from "./data"
import { getDemoState } from "./store"
import type { DemoState } from "./types"

let activeDesignCase = new URLSearchParams(location.search).get("case")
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

// 知识库是内存里的一组文件：目录由文件、Stand 和空文件夹的路径推出来。
const joinPath = (parent: string, name: string) => parent ? `${parent}/${name}` : name
const etagOf = (content: string) => `"demo-${Array.from(content).reduce((hash, char) => (hash * 31 + char.charCodeAt(0)) >>> 0, content.length)}"`
const standAt = (state: DemoState, path: string) => state.stands.find((stand) => stand.path === path)

// 与后端一致：Stand 的简介取 AGENTS.md 的第一行正文。
function standViews(state: DemoState) {
  return state.stands.map((stand) => ({
    ...stand,
    description: (state.files[joinPath(stand.path, "AGENTS.md")]?.content ?? "").split("\n")
      .map((line) => line.trim().replace(/^([-*>] )+/, "").trim()).find((line) => line && !line.startsWith("#")),
    cc_count: state.cc.filter((rule) => rule.stand_id === stand.id).length,
  }))
}

function treeEntry(state: DemoState, path: string): TreeEntry {
  const name = path.slice(path.lastIndexOf("/") + 1)
  const stand = standAt(state, path)
  return stand ? { kind: "stand", name, path, id: stand.id } : { kind: path in state.files ? "file" : "folder", name, path }
}

// 列一层；目录不存在返回 null。
function treeEntries(state: DemoState, dir: string) {
  const prefix = dir && `${dir}/`
  const paths = [...Object.keys(state.files), ...state.folders, ...state.stands.map((stand) => stand.path)]
  if (dir && !paths.some((path) => path === dir || path.startsWith(prefix))) return null
  const children = new Set(paths.filter((path) => path.startsWith(prefix) && path !== dir)
    .map((path) => prefix + path.slice(prefix.length).split("/")[0]))
  return [...children].sort().map((path) => treeEntry(state, path))
}

// 改名和移动：把 from 及其下的路径换到 to 下，Stand 的 id 不变。
function relocate(state: DemoState, from: string, to: string) {
  const rebase = (path: string) => path === from ? to : path.startsWith(`${from}/`) ? to + path.slice(from.length) : path
  state.files = Object.fromEntries(Object.entries(state.files).map(([path, file]) => [rebase(path), file]))
  state.folders = state.folders.map(rebase)
  const moved = state.stands.filter((stand) => stand.path)
  moved.forEach((stand) => { stand.path = rebase(stand.path) })
  moved.forEach((stand) => {
    stand.name = stand.path.slice(stand.path.lastIndexOf("/") + 1)
    stand.parent_id = parentStand(state, stand.path)
  })
  return treeEntry(state, to)
}

// 最近的祖先 Stand；一直找不到就是根。
function parentStand(state: DemoState, path: string): string {
  const parent = path.slice(0, Math.max(0, path.lastIndexOf("/")))
  return standAt(state, parent)?.id ?? parentStand(state, parent)
}

export async function fetchResponse(path: string, init?: RequestInit): Promise<Response> {
  const state = getDemoState()
  const url = new URL(path, "http://demo.local")
  const method = init?.method?.toUpperCase() || "GET"
  const body = json(init?.body) as Record<string, string>
  const { pathname } = url

  if (method === "GET" && pathname === "/api/status") return response({ app: "cc-stand", pid: 8420, version: "2.6.8", commit: "demo-script", build_time: demoNow(), data_dir: "~/Demo/cc-stand", server_addr: "demo.local", config_path: "~/Demo/cc-stand.yaml", registered_agents: ["qwen", "codex"], agent_plugins: [{ type: "qwen", display_name: "Qwen" }, { type: "codex", display_name: "Codex" }], platform_plugins: [{ type: "dingtalkdws", display_name: "钉钉 DWS" }], platform_instances: [{ name: "dingtalkdws", type: "dingtalkdws", display_name: "钉钉 DWS", directory: true }] })
  if (method === "GET" && pathname === "/api/self") return response(demoSelf)
  if (method === "GET" && pathname === "/api/version/check") return response({ current_version: "2.6.8", latest_version: "2.6.8", manifest_url: "demo://manifest", has_update: false, runtime_owner: "standalone", web_source: "embedded" })
  if (method === "GET" && pathname === "/api/config") return response(state.config, 200, { ETag: '"demo-config"' })
  if (method === "PUT" && pathname === "/api/config") { Object.assign(state.config, body); return response(state.config, 200, { ETag: '"demo-config-next"' }) }
  if (method === "GET" && pathname === "/api/v1/settings") return response({ ok: true, data: state.settings })
  if (method === "PATCH" && pathname === "/api/v1/settings") { Object.assign(state.settings, body); return response({ ok: true, data: state.settings }) }
  if (method === "GET" && pathname === "/api/prompt-profiles") return response(promptProfiles())
  if (method === "POST" && pathname === "/api/prompt-preview") return response(promptPreview(body.subscription_id))
  if (method === "GET" && pathname === "/api/reaction-emojis") return response({ random_value: "random", emojis: ["👍", "✅", "👀"] })
  if (method === "GET" && pathname === "/api/subscriptions") return response(state.subscriptions)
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
  if (method === "GET" && pathname === "/api/usage") {
    // 演示不调用真实 Agent，用量始终为空。
    const none = { value: 0, reported: 0, missing: 0 }
    return response({
      activity: [], retention_days: 90, days: Number(url.searchParams.get("days")) || 1, timezone: "Asia/Shanghai", from: demoNow(), to: demoNow(),
      agent_types: Object.values(state.config.agents).map((agent) => ({ type: agent.type, supported: true, reason: "", instances: [] })),
      totals: { turns: 0, sessions: 0, partial: 0, running: 0, input: none, output: none, cache_read: none, cache_write: none, reasoning: none, total: none, non_cached_input: none, cache_read_percent: null },
      recent: [], subscriptions: state.subscriptions.map(({ id, name }) => ({ id, name })),
    })
  }
  if (method === "GET" && pathname === "/api/plugins") return response({ plugins: [] })
  if (method === "GET" && pathname === "/api/stands") return response({ stands: standViews(state) })
  if (method === "GET" && pathname === "/api/cc") {
    const { source_ref, stand_id, takeover } = Object.fromEntries(url.searchParams)
    return response({ cc: state.cc.filter((rule) => (!source_ref || rule.source.ref === source_ref)
      && (!stand_id || rule.stand_id === stand_id) && (!takeover || !!rule.takeover === (takeover === "true"))) })
  }
  if (pathname.startsWith("/api/tree")) {
    const target = url.searchParams.get("path") ?? ""
    if (method === "GET" && pathname === "/api/tree") {
      const entries = treeEntries(state, target)
      return entries ? response({ entries }) : response({ error: "tree: not found" }, 404)
    }
    if (method === "GET" && pathname === "/api/tree/recent") {
      // 与后端一致：根目录的 USER.md 不算在最近的文档里。
      const files = Object.entries(state.files).filter(([file]) => file !== "USER.md")
        .map(([file, { modified_at }]) => ({ path: file, name: file.slice(file.lastIndexOf("/") + 1), modified_at }))
        .sort((a, b) => b.modified_at.localeCompare(a.modified_at))
      return response({ files: files.slice(0, Number(url.searchParams.get("limit")) || 20) })
    }
    if (pathname === "/api/tree/file") {
      const file = state.files[target]
      if (method === "GET") {
        if (!file) return response({ error: "tree: not found" }, 404)
        return response({ path: target, content: file.content, etag: etagOf(file.content) }, 200, { ETag: etagOf(file.content) })
      }
      if (method === "PUT") {
        const expected = new Headers(init?.headers).get("If-Match")
        if (expected && expected !== etagOf(file?.content ?? "")) return response({ error: "tree: content changed (etag mismatch)" }, 409)
        state.files[target] = { content: body.content ?? "", modified_at: demoNow() }
        return response({ path: target, etag: etagOf(body.content ?? "") }, 200, { ETag: etagOf(body.content ?? "") })
      }
    }
    if (method === "POST" && pathname === "/api/tree/nodes") {
      const created = joinPath(body.parent ?? "", body.name)
      if (treeEntries(state, created)) return response({ error: "tree: already exists" }, 409)
      if (body.kind === "folder") {
        state.folders.push(created)
        return response(treeEntry(state, created))
      }
      const stand = { id: `stand-${Date.now().toString(36)}`, name: body.name, path: created, parent_id: parentStand(state, created) }
      state.stands.push(stand)
      state.files[joinPath(created, "AGENTS.md")] = { content: body.agents || `# ${body.name}\n`, modified_at: demoNow() }
      return response(stand)
    }
    if (method === "POST" && (pathname === "/api/tree/move" || pathname === "/api/tree/rename")) {
      const name = body.new_name ?? body.path.slice(body.path.lastIndexOf("/") + 1)
      const parent = body.new_parent ?? body.path.slice(0, Math.max(0, body.path.lastIndexOf("/")))
      const moved = joinPath(parent, name)
      if (!(body.path in state.files) && !treeEntries(state, body.path)) return response({ error: "tree: not found" }, 404)
      if (moved in state.files || treeEntries(state, moved)) return response({ error: "tree: already exists" }, 409)
      return response(relocate(state, body.path, moved))
    }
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
    const index = state.subscriptions.findIndex((entry) => entry.id === id)
    if (index < 0) return response({ error: "Demo 订阅不存在" }, 404)
    // 设置页整份写回对话配置。
    if (method === "PUT") state.subscriptions[index] = json(init?.body) as Subscription
    return response(state.subscriptions[index])
  }

  match = pathname.match(/^\/api\/stands\/([^/]+)$/)
  if (match && method === "PATCH") {
    const stand = state.stands.find((entry) => entry.id === decodeURIComponent(match![1]))
    if (!stand) return response({ error: "tree: not found" }, 404)
    // 字段不传表示不改。
    for (const key of ["proxy_agent", "execution_agent", "character"] as const) if (key in body) stand[key] = body[key]
    return response(stand)
  }

  match = pathname.match(/^\/api\/cc\/([^/]+)$/)
  if (match && (method === "PUT" || method === "DELETE")) {
    const id = decodeURIComponent(match[1])
    state.cc = state.cc.filter((rule) => rule.id !== id)
    if (method === "DELETE") return response({ status: "ok" })
    const rule = { ...(json(init?.body) as CCRule), id }
    state.cc.push(rule)
    return response(rule)
  }

  match = pathname.match(/^\/api\/inbox\/([^/]+)(?:\/(.+))?$/)
  if (match) {
    const id = decodeURIComponent(match[1])
    const entry = state.inbox.find((item) => item.id === id)
    if (!entry) return response({ error: "Demo 轮次不存在" }, 404)
    const action = match[2]
    if (method === "GET" && !action) return response(entry)
    if (method === "POST" && action === "approve") markDemoSent(entry)
    if (method === "POST" && action === "reply") { entry.reply_draft = body.content; markDemoSent(entry) }
    if (method === "POST" && action === "action-plan/reply") {
      const reply = entry.action_plan?.actions.find((item) => item.action_id === body.action_id)
      if (reply) reply.content = entry.reply_draft = body.content
    }
    if (method === "POST" && action === "ignore") entry.status = "ignored"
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
    return record ? response({ record, messages: [] }) : response({ error: "Demo Mission 不存在" }, 404)
  }

  // 没覆盖的接口在控制台留一条记录，产品新增接口时能及时发现。
  console.warn(`Demo 未覆盖：${method} ${pathname}${url.search}`)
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

export function openEventStream(url: string): EventSource {
  return new DemoEventSource(url) as unknown as EventSource
}

export function emitDemoSnapshot() {
  if (!activeSource) return
  activeSource.emit("subscriptions_changed", {})
  activeSource.emit("config_changed", {})
  // 每一幕都从头搭数据，自由操作时改过的 Stand、CC 和知识库一并复原。
  activeSource.emit("tree_changed", {})
  activeSource.emit("cc_changed", {})
  const subscription_id = getDemoState().inbox.at(-1)?.subscription_id ?? "sub-zhou"
  activeSource.emit("inbox_updated", { subscription_id })
  activeSource.emit("agent_event", { type: "demo_state", subscription_id })
  activeSource.emit("execution_completed", {})
  activeSource.emit("mission_updated", {})
}
