import type { GlobalSettings } from "@/api/queries"
import type { CCDefault, CCDefaultKind, CCRule } from "@/api/stands"
import { folderFromName } from "@/stand/cc"
import type {
  ActionPlanAction,
  AgentEvent,
  DingMessage,
  InboxItem,
  Subscription,
} from "@/types/api"
import type { DemoState } from "./types"

export const demoNow = () => new Date().toISOString()
export const demoAgo = (minutes: number) => new Date(Date.now() - minutes * 60000).toISOString()
export const demoLater = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
export const demoSelf = { nick: "林岚", name: "林岚", userId: "demo-user-001", openId: "demo-open-001" }

export function demoMessage(id: string, sender: string, content: string, minutes = 0): DingMessage {
  return {
    id: `msg-${id}`,
    open_message_id: `open-${id}`,
    conversation_id: "cid-product",
    sender,
    sender_user_id: `demo-${sender}`,
    sender_open_id: `open-${sender}`,
    is_self: sender === demoSelf.name,
    content,
    create_time: demoAgo(minutes),
    create_time_unix_milli: Date.now() - minutes * 60000,
    profile: "",
  }
}

export function demoEvent(type: string, content: string, extra: Partial<AgentEvent> = {}): AgentEvent {
  return { at: demoNow(), role: "execution", type, content, done: true, ...extra }
}

export function demoItem(state: DemoState, id: string): InboxItem {
  const entry = state.inbox.find((item) => item.id === id)
  if (!entry) throw new Error(`Unknown demo inbox item: ${id}`)
  return entry
}

export function createReplyPlan(entry: InboxItem, content: string, extraActions: ActionPlanAction[] = []) {
  entry.reply_draft = content
  entry.action_plan = {
    item_id: entry.id,
    revision: entry.revision + 1,
    plan_id: `${entry.id}-plan`,
    plan_hash: `${entry.id}-hash`,
    force_draft: true,
    actions: [
      {
        action_id: `${entry.id}-reply`,
        ref: "reply",
        type: "reply",
        anchor_message_id: entry.message.id,
        quote: true,
        content,
        review_basis: "项目计划、视觉走查记录与依赖检查结果",
      },
      ...extraActions,
    ],
  }
  const actions = entry.action_plan.actions
  const todos = extraActions.filter(action => action.type.startsWith("todo_"))
  if (todos.length) {
    actions[0].depends_on = todos.map(action => action.ref)
    entry.action_plan.actions = [...todos, ...actions.filter(action => !action.type.startsWith("todo_"))]
  }
  entry.action_attempts = entry.action_plan.actions.map((action) => ({
    plan_id: entry.action_plan!.plan_id,
    action_id: action.action_id,
    type: action.type,
    payload_hash: `${action.action_id}-payload`,
    status: "pending",
  }))
}

export function markDemoSent(entry: InboxItem) {
  entry.status = "sent"
  entry.sent_at = demoNow()
  entry.error = undefined
  entry.action_attempts?.forEach((attempt) => {
    attempt.status = "sent"
    attempt.sent_at = demoNow()
    attempt.remote_message_id = `${attempt.action_id}-remote`
    if (attempt.todo) Object.values(attempt.todo).forEach((step) => { step.status = "sent" })
  })
}

export function createSubscription(id: string, name: string, owner = false): Subscription {
  return {
    id,
    name,
    owner_name: owner ? demoSelf.name : undefined,
    platform: "dingtalkdws",
    source: owner
      ? { type: "user", target: demoSelf.name, target_open_id: demoSelf.openId, conversation_id: "cid-direct", profile: "" }
      : { type: "group", target: name, target_open_id: "demo-group-product", conversation_id: "cid-product", profile: "" },
    mode: "transparent",
    // 怎么处理都写在对话的接管 CC 上；这里的发送策略只给对话列表的筛选用，和接管 CC 的「外发」保持一致。
    send_policy: "approval",
    rules: "",
    execution_rules: "",
    reply_rules: "",
    enabled: true,
    last_active_at: demoAgo(4),
    created_by: demoSelf.name,
  }
}

type Takeover = Pick<CCRule, "when" | "prompt" | "boundary">

// 与后端一致：系统给对话建的接管 CC 交给对话自己的 Stand，触发器、要求和边界照这类对话的默认规则；
// 「我自己」这个对话谁发的都触发，外发替我决定。
export function demoTakeover(state: DemoState, subscription: Subscription, id = `cc-${subscription.id}`): CCRule {
  const base = {
    id, stand_id: `stand-${subscription.id}`, folder: folderFromName(subscription.name), takeover: true, state: "active" as const,
    source: { kind: "conversation" as const, ref: subscription.id }, created_by: "system",
  }
  if (subscription.owner_name) return { ...base, when: { trigger_scope: "all" }, boundary: { allowed_actions: null, send_policy: "auto" } }
  const defaults = state.config.runtime.default_subscriptions as Record<CCDefaultKind, CCDefault>
  const { when, prompt, boundary } = structuredClone(defaults[subscription.source.type === "group" ? "group_mentions" : "direct"])
  return { ...base, when, prompt: prompt || undefined, boundary }
}

// 与后端一致：对话一建立就有一个还没起名的 Stand（目录在 conversations/ 下）和一条接管 CC；「我自己」交给全局 Stand。
// takeover 是剧本给这个对话定的触发器、要求和边界，没写的照默认规则。
export function addDemoConversation(state: DemoState, subscription: Subscription, takeover: Takeover & { stand_id?: string } = {}) {
  const folder = folderFromName(subscription.name)
  const stand = { id: `stand-${subscription.id}`, name: folder, path: `conversations/${folder}`, parent_id: "root", conversation_id: subscription.id, placeholder: true }
  state.subscriptions.push(subscription)
  state.messages[subscription.id] = { messages: [], pending: [], has_more: false }
  state.stands.push(stand)
  state.files[`${stand.path}/AGENTS.md`] = { content: `# ${subscription.name}\n\n负责处理「${subscription.name}」这个对话。\n`, modified_at: demoAgo(60 * 24) }
  const rule = { ...demoTakeover(state, subscription), ...(subscription.owner_name ? { stand_id: "root" } : {}), ...takeover }
  state.cc.push(rule)
  subscription.send_policy = rule.boundary?.send_policy || "approval"
  return rule
}

// 与后端一致：删除对话时连同它的 CC 一起删；它自己的 Stand 还没起名就连目录一起删，起过名的留着。
export function removeDemoConversation(state: DemoState, id: string) {
  state.subscriptions = state.subscriptions.filter((entry) => entry.id !== id)
  state.inbox = state.inbox.filter((entry) => entry.subscription_id !== id)
  state.missions = state.missions.filter((entry) => entry.origin_subscription_id !== id)
  state.executionSessions = state.executionSessions.filter((entry) => !entry.subscriptions?.includes(id))
  delete state.messages[id]
  state.cc = state.cc.filter((rule) => rule.source.ref !== id)
  const own = state.stands.find((stand) => stand.conversation_id === id && stand.placeholder)
  if (!own || state.cc.some((rule) => rule.stand_id === own.id)) return
  state.stands = state.stands.filter((stand) => stand !== own)
  state.files = Object.fromEntries(Object.entries(state.files).filter(([path]) => !path.startsWith(`${own.path}/`)))
}

// 每一轮都由对话的接管 CC 交给的 Stand 处理，轮次上记着是哪个 Stand、哪条 CC。
export function createRound(state: DemoState, subscription: Subscription, id: string, sender: string, content: string, minutes: number): InboxItem {
  const first = demoMessage(id, sender, content, minutes)
  const rule = state.cc.find((entry) => entry.takeover && entry.source.ref === subscription.id)
  return {
    id,
    revision: 1,
    subscription_id: subscription.id,
    subscription: subscription.name,
    stand_id: rule?.stand_id,
    cc_id: rule?.id,
    status: "queued",
    created_at: demoAgo(minutes),
    updated_at: demoAgo(minutes),
    message: first,
    messages: [first],
    triggered_message_ids: [first.id],
    source: structuredClone(subscription.source),
    mode: subscription.mode,
    send_policy: subscription.send_policy,
    instructions: [],
    events: [],
    exec_results: [],
    action_attempts: [],
  }
}

export function createDemoState(): DemoState {
  const settings: GlobalSettings = {
    language: "zh-CN",
    attachment_send: "auto",
    log_level: "info",
    idle_timeout_mins: 30,
    thinking_messages: true,
    thinking_max_len: 1200,
    tool_messages: true,
    tool_max_len: 1600,
    stream_preview_enabled: true,
    stream_preview_interval_ms: 800,
    rate_limit_max_messages: 8,
    rate_limit_window_secs: 60,
    queue_max_depth: 50,
    reply_disclaimer_enabled: true,
    reply_disclaimer_text: "由 cc-stand 辅助生成",
    global_execution_rules: "不得执行破坏性操作；外发前遵循对话的 CC 里设的边界。",
    global_reply_rules: "使用中文，结论先行，不编造事实。",
    prompt_profile: { role: "general", risk: "balanced" },
  }
  // 新对话的默认规则：新私聊、新群聊各一份，形状和 CC 一样。
  const defaults: Record<CCDefaultKind, CCDefault> = {
    direct: { enabled: true, stand_id: "", when: { trigger_scope: "others" }, prompt: "直接回答。", boundary: { allowed_actions: null, send_policy: "approval" } },
    group_mentions: { enabled: true, stand_id: "", when: { trigger_scope: "others", trigger_keywords: ["{me}"] }, prompt: "被提及时简洁回复。", boundary: { allowed_actions: null, send_policy: "approval" } },
  }
  const state: DemoState = {
    subscriptions: [],
    inbox: [],
    messages: {},
    executionSessions: [],
    missions: [],
    settings,
    config: {
      default_proxy_agent: "qwen",
      default_execution_agent: "qwen",
      global_execution_rules: settings.global_execution_rules,
      global_reply_rules: settings.global_reply_rules,
      prompt_profile: settings.prompt_profile,
      runtime: { default_subscriptions: defaults, allow_cross_subscription_coordination: true },
      agents: {
        qwen: { type: "qwen", work_dir: "~/GitProjects/product-demo", permission_mode: "default", system_prompt: "你是 cc-stand 的工作助手。", model: "qwen3-coder-plus", options: {} },
        codex: { type: "codex", work_dir: "~/GitProjects/product-demo", permission_mode: "read-only", system_prompt: "只执行只读检查。", model: "gpt-5-codex", options: {} },
      },
      platforms: { dingtalkdws: { enabled: true } },
      subscriptions: [],
      notifications: { enabled: false, reply_sent: true, draft_ready: true, execution_done: true, failed: true, agent_notify: true },
      a2a: { enabled: false, backend_agent: "qwen", card_name: "cc-stand", card_description: "个人工作助手", auth_token: "" },
    },
    daemon: { running: true, pid: 8420 },
    // 全局 Stand 是根目录；各对话自己的 Stand 由 addDemoConversation 建在 conversations/ 下。
    stands: [{ id: "root", name: "root", path: "", parent_id: "" }],
    cc: [],
    standChats: {},
    folders: [],
    files: {
      "AGENTS.md": { content: "# 工作指南\n\n- 先核对事实，再起草回复；没有依据的事不承诺。\n- 外发前遵循对话的 CC 里设的边界，不执行破坏性操作。", modified_at: demoAgo(60 * 24) },
      "MEMORY.md": { content: "# 长期记忆\n\n- 回复偏好：先给结论，再列风险。", modified_at: demoAgo(90) },
      "USER.md": { content: "# 关于你\n\n林岚，在示例科技负责产品评审。", modified_at: demoAgo(60 * 48) },
    },
  }
  state.config.subscriptions = state.subscriptions

  const product = createSubscription("sub-product", "产品共创群")
  addDemoConversation(state, product, {
    when: { trigger_scope: "all", trigger_keywords: ["评审", "依赖"], reaction_emoji: "👍" },
    prompt: "关注产品讨论、评审安排和需要我参与的工程事项。结论先行，明确时间和风险。",
  })
  state.files["conversations/产品共创群/MEMORY.md"] = { content: "# 产品共创群记忆\n\n- 当前重点：新版登录页评审。\n- 回复偏好：先给结论，再列风险。", modified_at: demoAgo(120) }
  addDemoConversation(state, createSubscription("sub-direct", "林岚（单聊）", true))

  const review = createRound(state, product, "round-review", "周杨", "@林岚 请确认新版登录页今天能否进入评审？", 6)
  review.status = "draft"
  review.decision = { action: "execute", reasoning: "需要核对项目计划和工程依赖后给出明确答复。", task: "确认登录页评审安排" }
  review.execution_result = "项目计划显示登录页已完成视觉走查，最终时间仍需结合工程检查确认。"
  review.events = [demoEvent("text", "我先核对项目计划，再给出明确答复。", { role: "proxy" })]
  createReplyPlan(review, "可以，登录页已完成走查，今天 16:00 进入评审。")

  const dependencies = createRound(state, product, "round-dependencies", "周杨", "评审前请检查演示项目依赖是否有更新，只做只读检查。", 5)
  dependencies.status = "processing"
  dependencies.decision = { action: "execute", reasoning: "需要执行只读依赖检查。", task: "检查演示项目依赖" }
  dependencies.events = [demoEvent("thinking", "先读取 package.json，确认依赖范围。")]
  state.inbox = [review, dependencies]

  const history = demoMessage("history-review", "许清", "视觉走查已完成，两处间距问题也修好了。", 58)
  const historyReply = demoMessage("history-reply", demoSelf.name, "收到，评审时间确认后我同步给大家。", 54)
  state.messages[product.id] = { messages: [history, historyReply, review.message, dependencies.message], pending: [review, dependencies], has_more: false }
  state.executionSessions = [{
    key: "exec-product",
    id: "exec-product",
    kind: "managed",
    work_dir: "~/GitProjects/product-demo",
    agent_work_dir: "~/GitProjects/product-demo",
    session_id: "session-exec-product",
    agent_session_id: "provider-exec-product",
    name: "产品共创执行会话",
    workspace: "product-demo",
    agent_type: "qwen",
    agent_config_name: "qwen",
    status: "running",
    status_source: "provider",
    can_continue: true,
    provider_source: "qwen",
    current_task: "检查演示项目的依赖更新",
    summary: "产品评审与工程检查",
    last_result_summary: "等待依赖检查结果",
    subscriptions: [product.id],
    last_used_item_id: dependencies.id,
    last_event_at: demoNow(),
  }]
  state.missions = [{
    id: "mission-login-review",
    origin_subscription_id: product.id,
    participants: [product.id],
    goal: "确认新版登录页评审安排",
    context: "来自产品共创群的评审确认，需要结合视觉走查和工程检查。",
    progress: "等待工程依赖检查结果。",
    source_message_ids: [review.message.id, dependencies.message.id],
    created_at: demoAgo(60),
    updated_at: demoAgo(5),
  }]
  return state
}
