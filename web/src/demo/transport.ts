import type { CCDefault, CCDefaultKind, CCRule, TreeEntry } from "@/api/stands"
import { canDismiss, reviewState } from "@/stand/review"
import type { InboxItem, Subscription } from "@/types/api"
import { createRound, demoEvent, demoNow, demoSelf, demoTakeover, markDemoSent } from "./data"
import { approveExhibitTodo } from "./eventTodos"
import { semanticCcRouting } from "./conceptChat"
import { getDemoState } from "./store"
import { registrationScript, scenarios, syncPersonalTodo } from "./scenarios"
import type { DemoState } from "./types"

let activeDesignCase = new URLSearchParams(location.search).get("case")
export function setDemoTransportCase(id: string) {
  activeDesignCase = id
}

const clone = <T,>(value: T): T => structuredClone(value)
const demoRepo = { repo_slug: "alibaba/cc-stand", repo_url: "https://github.com/alibaba/cc-stand" }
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

function createTurn(state: DemoState, subscription: Subscription, content: string): InboxItem {
  const itemId = `demo-local-${Date.now()}`
  const rule = takeoverOf(state, subscription.id)
  return {
    id: itemId,
    revision: 1,
    subscription_id: subscription.id,
    subscription: subscription.name,
    stand_id: rule?.stand_id,
    cc_id: rule?.id,
    status: "processing",
    created_at: demoNow(),
    updated_at: demoNow(),
    // 时间线在 messages 为空时还会读取 message。私下交代只在 instructions 展示。
    message: { id: "", open_message_id: "", content: "" },
    messages: [],
    triggered_message_ids: [],
    source: clone(subscription.source),
    mode: subscription.mode,
    send_policy: subscription.send_policy,
    control_only: true,
    console_origin: true,
    decision: { action: "execute", reasoning: "本地 Demo 已受理。" },
    instructions: content ? [{ at: demoNow(), content, owner_authored: true }] : [],
    events: [demoEvent("text", "本地 Demo 已接收请求，不会调用真实 Agent。", { done: false })],
    exec_results: [],
    action_attempts: [],
  }
}

function privateInstruction(state: DemoState, subscription: Subscription, content: string) {
  const id = subscription.id
  const latest = state.inbox.at(-1)
  // 手动提交也走原剧本的拟稿步骤，跳过编辑、批准和发送步骤。
  if (id === "sub-registration" && !latest) {
    registrationScript.steps[1].apply(state)
    const draft = state.inbox[0]
    draft.instructions![0].content = content
    return draft
  }
  if (latest?.subscription_id === id && latest.status === "processing" && !latest.instructions?.length) {
    const script = scenarios.find(scene => "sub-" + scene.id === id && latest.id === scene.id + "-0")
    const step = script?.steps.findIndex(frame => frame.focus === "instruction") ?? -1
    if (script && step >= 0 && script.steps[step + 1]?.draft) {
      script.steps[step].apply(state)
      script.steps[step + 1].apply(state)
      latest.instructions![0].content = content
      latest.updated_at = demoNow()
      return latest
    }
  }
  const active = state.inbox.find(item => item.subscription_id === id && !item.cc_stacked && item.status === "processing")
  if (active) {
    active.updated_at = demoNow()
    active.instructions = [...(active.instructions ?? []), { at: active.updated_at, owner_authored: true, content }]
    return active
  }
  const entry = createTurn(state, subscription, content)
  state.inbox.push(entry)
  return entry
}

const takeoverOf = (state: DemoState, subscriptionId: string) => state.cc.find((rule) => rule.takeover && rule.source.ref === subscriptionId)

// 接管 CC 被删、被改成不接管或改到别的对话时，原来的对话立刻得到一条新的，交回它自己的 Stand。
function ensureTakeover(state: DemoState, subscriptionId: string) {
  const subscription = state.subscriptions.find((entry) => entry.id === subscriptionId)
  if (subscription && !takeoverOf(state, subscriptionId)) state.cc.push(demoTakeover(state, subscription, `cc_${Date.now().toString(16)}`))
}

// 没写触发条件时存成这一类的出厂值：群聊只处理别人的 @。
const factoryWhen = (kind: CCDefaultKind): CCDefault["when"] =>
  ({ trigger_scope: "others", ...(kind === "group_mentions" ? { trigger_keywords: ["{me}"] } : {}) })

// 对话自己的 Stand 没起名时放在这个保留目录里，根目录的列表和最近的文档都不显示它。
const conversationsDir = "conversations"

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
  return [...children].filter((path) => path !== conversationsDir).sort().map((path) => treeEntry(state, path))
}

// 重命名和移动：把 from 及其下的路径换到 to 下，Stand 的 id 不变。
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

  if (method === "GET" && pathname === "/api/status") return response({ app: "cc-stand", pid: 8420, version: "4.0.0", commit: "demo-script", build_time: demoNow(), data_dir: "~/Demo/cc-stand", server_addr: "demo.local", config_path: "~/Demo/cc-stand.yaml", registered_agents: ["qwen", "codex"], agent_plugins: [{ type: "qwen", display_name: "Qwen" }, { type: "codex", display_name: "Codex" }], platform_plugins: [{ type: "dingtalkdws", display_name: "钉钉 DWS" }], platform_instances: [{ name: "dingtalkdws", type: "dingtalkdws", display_name: "钉钉 DWS", directory: true }] })
  if (method === "GET" && pathname === "/api/self") return response(demoSelf)
  if (method === "GET" && pathname === "/api/star-prompt") return response({ ...demoRepo, eligible: false, mode: "web", completed: false, never_ask: false })
  if (method === "POST" && pathname === "/api/star-prompt/star") return response({ ok: true, starred: true, mode: "gh", repo_url: demoRepo.repo_url })
  if (method === "POST" && pathname === "/api/star-prompt/dismiss") return response({ ok: true })
  if (method === "GET" && pathname === "/api/version/check") return response({ current_version: "4.0.0", latest_version: "4.0.0", manifest_url: "demo://manifest", has_update: false, runtime_owner: "standalone", web_source: "embedded" })
  if (method === "GET" && pathname === "/api/config") return response(state.config, 200, { ETag: '"demo-config"' })
  if (method === "PUT" && pathname === "/api/config") { Object.assign(state.config, body); return response(state.config, 200, { ETag: '"demo-config-next"' }) }
  if (method === "GET" && pathname === "/api/v1/settings") return response({ ok: true, data: state.settings })
  if (method === "PATCH" && pathname === "/api/v1/settings") { Object.assign(state.settings, body); return response({ ok: true, data: state.settings }) }
  if (method === "GET" && pathname === "/api/prompt-profiles") return response(promptProfiles())
  if (method === "GET" && pathname === "/api/reaction-emojis") return response({ random_value: "random", emojis: ["👍", "✅", "👀"] })
  if (method === "GET" && pathname === "/api/subscriptions") return response(state.subscriptions)
  if (method === "GET" && pathname === "/api/continuations") return response({ entries: [] })
  if (method === "GET" && pathname === "/api/inbox") {
    const subscriptionId = url.searchParams.get("subscription_id")
    return response(state.inbox.filter((entry) => !subscriptionId || entry.subscription_id === subscriptionId))
  }
  if (method === "GET" && pathname === "/api/inbox/blocked") return response([])
  if (method === "POST" && pathname === "/api/poll-once") return response({ new_messages: 0 })
  if (method === "POST" && (pathname === "/api/inbox/batch-dismiss" || pathname === "/api/inbox/batch-retry")) {
    const dismiss = pathname.endsWith("batch-dismiss")
    const ids = Array.isArray(body.ids) ? [...new Set<string>(body.ids)] : []
    const results = ids.map(id => {
      const item = state.inbox.find(entry => entry.id === id)
      if (!item || !canDismiss(item) || (!dismiss && (!item.action_plan || reviewState(item) !== "failed"))) {
        return { id, ok: false, reason: "此演示轮次不支持该操作" }
      }
      if (dismiss) item.status = "ignored"
      else markDemoSent(item)
      item.updated_at = demoNow()
      return { id, ok: true }
    })
    return response({ [dismiss ? "dismissed" : "retried"]: results.filter(result => result.ok).length, results })
  }
  if (method === "GET" && pathname === "/api/execution-sessions") return response(state.executionSessions)
  if (method === "GET" && pathname === "/api/daemon/status") return response(state.daemon)
  if (method === "POST" && pathname === "/api/daemon/start") { state.daemon = { running: true, pid: 8420 }; return response({ status: "ok" }) }
  if (method === "POST" && pathname === "/api/daemon/stop") { state.daemon = { running: false, pid: null }; return response({ status: "ok" }) }
  if (method === "GET" && pathname === "/api/dws/status") return response(dwsStatus())
  if (method === "GET" && pathname === "/api/dws/authorization") return response({
    plan_id: "demo-auth",
    summary: { state: "all_granted", all_granted: true, profile_count: 1, pending_count: 0, blocked_count: 0, login: "ready", organization_policy: "allowed", application_permission: "ready", behavior_authorization: "granted" },
    profiles: [{ profile: "", corp_id: "demo-corp", organization: "示例科技", account: demoSelf.name, status: "ready", active: true, primary: true, current: true, exact_profile: true, deletable: false, referenced_subscriptions: 1, state: "all_granted", all_granted: true, pending_count: 0, blocked_count: 0, items: [], selected_scopes: [], skipped_scopes: [], pending_scopes: [] }],
  })
  if (method === "GET" && pathname === "/api/dws/repair-preview") return response({ org_unclear_total: 0, org_unclear_resolvable: 0, org_unclear_default: 0, cross_org_unauthorized: 0 })
  if (method === "POST" && pathname === "/api/dws/fix") return response({ status: "online", action: "cache_refresh", health: dwsStatus(), unified_repair: { status: "completed", rebound: 0, cross_org_submitted: [], cross_org_failed: [], manual_required: [] } })
  if (method === "GET" && pathname === "/api/dws/active-profiles") return response([{ profile: "", organization: "示例科技", account: demoSelf.name, primary: true, current: true }])
  if (method === "GET" && pathname === "/api/missions") {
    const subscriptionId = url.searchParams.get("subscription_id")
    return response({ records: state.missions.filter((entry) => !subscriptionId || entry.participants.includes(subscriptionId)) })
  }
  const todos = state.todoDemo
  if (method === "GET" && pathname === "/api/plugins") return response({ plugins: todos ? [todos.plugin] : [] })
  if (todos) {
    if (method === "GET" && pathname === "/api/plugins/watches") return response({ watches: [] })
    if (pathname === "/api/plugins/todos") {
      if (method === "GET") {
        const done = url.searchParams.get("done")
        return response({ tasks: todos.tasks.filter(task => !done || done === "all" || String(task.done) === done) })
      }
      if (method === "PUT") {
        const plugin = todos.plugin
        if (Array.isArray(body.stand_ids)) plugin.stand_ids = body.stand_ids
        if (body.reset_stand_ids) plugin.stand_ids = null
        if (typeof body.enabled === "boolean") {
          plugin.enabled = body.enabled
          plugin.status = body.enabled ? "active" : "disabled"
        }
        return response(plugin)
      }
      if (method === "POST") {
        const task = { id: `todo-${Date.now()}`, title: body.title, due_at: body.due_at, done: false }
        todos.tasks.push(task)
        return response(task, 201)
      }
    }
    const update = pathname.match(/^\/api\/plugins\/todos\/([^/]+)\/done$/)
    if (method === "POST" && update) {
      const task = todos.tasks.find(entry => entry.id === decodeURIComponent(update[1]))
      if (!task) return response({ error: "没有找到这条待办。" }, 404)
      task.done = Boolean(body.done)
      return response({ ok: true, id: task.id, done: task.done })
    }
  }
  if (method === "POST" && pathname === "/api/cc/timer/preview" && body.once_at) return response({ next_at: body.once_at })
  if (method === "GET" && pathname === "/api/stands") return response({ stands: standViews(state) })
  if (method === "GET" && pathname === "/api/cc") {
    const { source_kind, source_ref, stand_id, takeover } = Object.fromEntries(url.searchParams)
    return response({ ...semanticCcRouting(state), cc: state.cc.filter((rule) => (!source_kind || rule.source.kind === source_kind)
      && (!source_ref || rule.source.ref === source_ref)
      && (!stand_id || rule.stand_id === stand_id) && (!takeover || !!rule.takeover === (takeover === "true"))) })
  }
  // 新对话的默认规则和 /api/config 里的 runtime.default_subscriptions 是同一份数据。
  if (pathname.startsWith("/api/cc-defaults")) {
    const defaults = state.config.runtime.default_subscriptions as Record<CCDefaultKind, CCDefault>
    if (method === "GET" && pathname === "/api/cc-defaults") return response(defaults)
    const kind = pathname.slice("/api/cc-defaults/".length) as CCDefaultKind
    if (method === "PUT" && kind in defaults) {
      const rule = json(init?.body) as Partial<CCDefault>
      if (rule.stand_id && !state.stands.some((stand) => stand.id === rule.stand_id)) return response({ error: "stand not found" }, 400)
      defaults[kind] = {
        enabled: rule.enabled ?? defaults[kind].enabled,
        stand_id: rule.stand_id ?? "",
        when: rule.when && Object.keys(rule.when).length ? rule.when : factoryWhen(kind),
        prompt: rule.prompt?.trim() ?? "",
        boundary: { allowed_actions: rule.boundary?.allowed_actions ?? null, send_policy: rule.boundary?.send_policy ?? "" },
      }
      activeSource?.emit("config_changed", {})
      return response(defaults[kind])
    }
  }
  if (pathname.startsWith("/api/tree")) {
    const target = url.searchParams.get("path") ?? ""
    if (method === "GET" && pathname === "/api/tree") {
      const entries = treeEntries(state, target)
      return entries ? response({ entries }) : response({ error: "tree: not found" }, 404)
    }
    if (method === "GET" && pathname === "/api/tree/recent") {
      // 与后端一致：根目录的 USER.md 和各对话没起名的 Stand 里的文件不算在最近的文档里。
      const files = Object.entries(state.files).filter(([file]) => file !== "USER.md" && !file.startsWith(`${conversationsDir}/`))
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
      if (created.toLowerCase() === conversationsDir || body.parent === conversationsDir) return response({ error: "tree: reserved name" }, 400)
      if (treeEntries(state, created)) return response({ error: "tree: already exists" }, 409)
      if (body.kind === "folder") {
        state.folders.push(created)
        return response(treeEntry(state, created))
      }
      if (body.kind === "file") {
        if (created in state.files) return response({ error: "tree: already exists" }, 409)
        state.files[created] = { content: "", modified_at: demoNow() }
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
  if (method === "POST" && pathname === "/api/knowledge/import") {
    const { target, files: sent } = json(init?.body) as { target: string; files: { path: string; content: string }[] }
    const files = sent.map((file) => ({ ...file, path: joinPath(target, file.path) }))
    const imported = files.filter((file) => !(file.path in state.files))
    for (const file of imported) state.files[file.path] = { content: file.content, modified_at: demoNow() }
    return response({ imported: imported.map((file) => file.path), skipped: files.filter((file) => !imported.includes(file)).map((file) => ({ path: file.path, reason: "exists" })) })
  }
  if (method === "POST" && ["/api/knowledge/open", "/api/knowledge/remove", "/api/knowledge/unremove"].includes(pathname)) return response({ error: "演示里不能打开本地文件，也不能删除" }, 409)
  // 演示里不记版本，历史总是空的。
  if (method === "GET" && pathname === "/api/knowledge/history") return response({ path: url.searchParams.get("path"), versioned: true, versions: [] })
  if (method === "GET" && pathname === "/api/knowledge/shared") return response({ refs: [], auto_send: false })
  if (method === "GET" && pathname === "/api/knowledge/origin") return response({ created: null, updated: null })
  if (method === "GET" && pathname === "/api/knowledge/recent-changes") return response({ changes: {} })
  if (method === "GET" && pathname === "/api/knowledge/proposals") return response({ proposals: [] })
  if (method === "GET" && pathname === "/api/knowledge/doc-cc") return response({ cc: [], statuses: [] })
  if (pathname === "/api/knowledge/doc-cc" || pathname.startsWith("/api/knowledge/doc-cc/")) return response({ error: "演示里不支持修改文档变化触发" }, 409)
  if (method === "POST" && pathname === "/api/knowledge/distill-draft") return response({ status: "queued", stand_id: "root", item_id: `demo-distill-${Date.now()}` })
  if (method === "GET" && /^\/api\/stands\/[^/]+\/knowledge$/.test(pathname)) return response({ docs: [], refs: [], shared: [], auto_send: false })
  if (method === "GET" && pathname === "/api/search/person") return response([])
  if (method === "GET" && pathname === "/api/search/group") return response([])
  if (method === "GET" && pathname === "/api/conversations/top") return response([])

  let match = pathname.match(/^\/api\/subscriptions\/([^/]+)\/(.+)$/)
  if (match) {
    const subscriptionId = decodeURIComponent(match[1])
    const action = match[2]
    const subscription = state.subscriptions.find((entry) => entry.id === subscriptionId)
    if (!subscription) return response({ error: "Demo 对话不存在" }, 404)
    if (method === "GET" && action === "messages" && activeDesignCase === "loading-skeleton") return new Promise<Response>(() => {})
    if (method === "GET" && action === "messages" && activeDesignCase === "history-error") return response({ error: "演示：历史消息加载失败，请重试。" }, 500)
    if (method === "GET" && action === "messages") return response({ ...state.messages[subscriptionId], pending: state.inbox.filter((entry) => entry.subscription_id === subscriptionId && ["queued", "processing", "draft"].includes(entry.status)) })
    if (method === "POST" && action === "messages/sync") return response({ subscription_id: subscriptionId, new_messages: 0 })
    if (method === "POST" && action === "init-memory") {
      const result = { subscription_id: subscriptionId, status: "completed", message_count: state.messages[subscriptionId]?.messages.length ?? 0 }
      if (!body.async) return response(result)
      const source = activeSource
      setTimeout(() => source?.emit("memory_init_complete", result), 500)
      return response({ subscription_id: subscriptionId, status: "started" })
    }
    if (method === "POST" && action === "agent") {
      return response(privateInstruction(state, subscription, body.content || "空消息"), 201)
    }
    if (method === "POST" && action === "send") {
      const content = body.content?.trim()
      if (!content) return response({ error: "请输入直发内容" }, 400)
      const item = createRound(state, subscription, `demo-direct-${Date.now()}`, demoSelf.name, content, 0)
      item.message.conversation_id = subscription.source.conversation_id
      item.triggered_message_ids = []
      item.direct = true
      item.reply_draft = content
      markDemoSent(item)
      // 只取消该对话里还没开始的自动回复，其他对话和本人主动交办的轮次不受影响。
      for (const pending of state.inbox) {
        if (pending.subscription_id !== subscriptionId || pending.status !== "queued" || pending.cc_stacked ||
          pending.console_origin || pending.owner_command || pending.instructions?.length) continue
        pending.status = "ignored"
        pending.decision = { action: "ignore", reasoning: "本人已直发回复。" }
        pending.updated_at = item.updated_at
      }
      state.messages[subscriptionId].messages.push(item.message)
      state.inbox.push(item)
      return response(item, 201)
    }
  }

  match = pathname.match(/^\/api\/subscriptions\/([^/]+)$/)
  if (match && (method === "GET" || method === "PUT")) {
    const id = decodeURIComponent(match[1])
    const index = state.subscriptions.findIndex((entry) => entry.id === id)
    if (index < 0) return response({ error: "Demo 对话不存在" }, 404)
    // 暂停、恢复对话时整份写回。
    if (method === "PUT") state.subscriptions[index] = json(init?.body) as Subscription
    return response(state.subscriptions[index])
  }

  match = pathname.match(/^\/api\/stands\/([^/]+)$/)
  if (match && method === "PATCH") {
    const stand = state.stands.find((entry) => entry.id === decodeURIComponent(match![1]))
    if (!stand) return response({ error: "tree: not found" }, 404)
    // 字段不传表示不改。
    for (const key of ["proxy_agent", "execution_agent", "character"] as const) if (key in body) stand[key] = body[key]
    const name = body.name?.trim()
    if ("name" in body && (stand.placeholder || name !== stand.name)) {
      if (!name || name.includes("/") || name.startsWith(".") || name.toLowerCase() === conversationsDir || stand.id === "root") return response({ error: "tree: invalid name" }, 400)
      // 给对话自己的 Stand 起名：目录从 conversations/ 移到根目录下，成为正式 Stand；其余 Stand 原地改名。
      const target = stand.placeholder ? name : joinPath(stand.path.slice(0, Math.max(0, stand.path.lastIndexOf("/"))), name)
      if (target in state.files || treeEntries(state, target)) return response({ error: "tree: already exists" }, 409)
      relocate(state, stand.path, target)
      delete stand.placeholder
    }
    return response(stand)
  }

  // 和 Stand 直接对话（右下角的浮标、对话整页）：一次对话是一个会话，轮次记着所属会话，不进任何对话的时间线。
  // 演示不调用真实 Agent，它只回一句固定的话。
  match = pathname.match(/^\/api\/stands\/([^/]+)\/chat(\/new)?$/)
  if (match && (method === "GET" || method === "POST")) {
    const standId = decodeURIComponent(match[1])
    if (!state.stands.some((entry) => entry.id === standId)) return response({ error: "stand not found" }, 404)
    const session = () => ({ session_id: `chat_${Date.now().toString(16)}`, started_at: demoNow() })
    if (method === "POST" && match[2]) return response(state.standChats[standId] = session())
    const chat = state.standChats[standId] ??= session()
    if (method === "GET" && !match[2]) return response({ ...chat, items: state.inbox.filter((entry) => entry.chat_session === chat.session_id) })
    if (method === "POST") {
      // Stand 的对话是独立的范围（standchat_<stand id>），不记在任何钉钉对话名下，没有「我自己」对话也能说；
      // 对外发送沿用「我自己」对话的账号。说的话在 instructions 里，答复只在控制台显示。
      const self = state.subscriptions.find((entry) => entry.owner_name)
      const scope = {
        ...(self ?? { source: { type: "user", target: "", target_open_id: "" }, mode: "translate_private", send_policy: "approval" }),
        id: `standchat_${standId}`,
        name: "Stand 对话",
      } as Subscription
      const turn = createTurn(state, scope, "")
      const entry: InboxItem = Object.assign(turn, {
        stand_id: standId, cc_id: `cc-chat-${standId}`, cc_stacked: true, chat_session: chat.session_id, send_policy: "approval" as const,
        status: "pending_reply" as const, messages: [], triggered_message_ids: [], decision: undefined, events: [],
        instructions: [{ owner_authored: true, at: demoNow(), content: body.content || "空消息" }],
        reply_draft: "这是本地演示，不会调用真实 Agent。",
      })
      state.inbox.push(entry)
      return response(entry)
    }
  }

  match = pathname.match(/^\/api\/cc\/([^/]+)$/)
  if (match && (method === "GET" || method === "PUT" || method === "DELETE")) {
    const id = decodeURIComponent(match[1])
    const stored = state.cc.find((rule) => rule.id === id)
    if (method !== "PUT" && !stored) return response({ error: "cc: not found" }, 404)
    if (method === "GET") return response(stored)
    const rule = method === "PUT" ? { ...(json(init?.body) as CCRule), id } : undefined
    if (rule) {
      const sourceExists = rule.source?.kind === "plugin"
        ? todos?.plugin.triggers?.some(trigger => rule.source.ref === `${todos.plugin.id}:${trigger.id}`)
        : state.subscriptions.some(entry => entry.id === rule.source?.ref)
      if (!state.stands.some((stand) => stand.id === rule.stand_id) || !sourceExists) return response({ error: "cc: unknown stand or source" }, 400)
      if (rule.source.kind === "timer") rule.next_at = rule.when?.schedule?.once_at
      // 每个对话只有一条接管 CC：换人处理是用它的 id 整体替换。
      const takeover = takeoverOf(state, rule.source.ref)
      if (rule.takeover && takeover && takeover.id !== id) return response({ error: "cc: takeover already exists" }, 409)
    }
    state.cc = state.cc.filter((entry) => entry.id !== id)
    if (rule) state.cc.push(Object.assign(rule, { created_by: stored?.created_by ?? demoSelf.name }))
    if (stored?.takeover) ensureTakeover(state, stored.source.ref)
    return response(rule ?? { status: "ok" })
  }

  match = pathname.match(/^\/api\/inbox\/([^/]+)(?:\/(.+))?$/)
  if (match) {
    const id = decodeURIComponent(match[1])
    const entry = state.inbox.find((item) => item.id === id)
    if (!entry) return response({ error: "Demo 轮次不存在" }, 404)
    const action = match[2]
    if (method === "GET" && !action) return response(entry)
    if (method === "POST" && action === "approve") {
      if (todos && entry.id === "exhibit-todo") approveExhibitTodo(state, entry)
      else {
        markDemoSent(entry)
        syncPersonalTodo(state, entry)
      }
    }
    if (method === "POST" && (action === "action-plan/retry" || action === "action-plan/reconcile")) {
      if (reviewState(entry) !== (action === "action-plan/retry" ? "failed" : "unknown")) {
        return response({ error: "演示轮次状态已变化" }, 409)
      }
      entry.action_attempts?.forEach(step => { step.delivery_uncertain = false })
      markDemoSent(entry)
    }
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
  activeSource.emit("plugins_changed", {})
  // 多幕共用同一个对话。即使本帧只有群消息、还没有 Stand 轮次，也刷新所在对话。
  const subscription_id = location.hash.match(/^#\/subscriptions\/([^?#]+)/)?.[1] ?? getDemoState().inbox.at(-1)?.subscription_id
  activeSource.emit("inbox_updated", { subscription_id })
  activeSource.emit("agent_event", { type: "demo_state", subscription_id })
  activeSource.emit("execution_completed", {})
  activeSource.emit("mission_updated", {})
}
