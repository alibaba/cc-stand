import type { GlobalSettings } from "@/api/queries"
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
    agent_role: "standard",
    prompt_profile: { role: "general", risk: "balanced" },
    platform: "dingtalkdws",
    source: owner
      ? { type: "user", target: demoSelf.name, target_open_id: demoSelf.openId, conversation_id: "cid-direct", profile: "" }
      : { type: "group", target: name, target_open_id: "demo-group-product", conversation_id: "cid-product", profile: "" },
    mode: "transparent",
    send_policy: "approval",
    execution_policy: "auto",
    rules: "关注产品讨论、评审安排和需要我参与的工程事项。",
    execution_rules: "优先读取项目资料；未经本人确认不修改文件或执行写操作。",
    reply_rules: "结论先行，明确时间和风险，不做没有依据的承诺。",
    reply_disclaimer: true,
    reply_disclaimer_text: "由 cc-stand 辅助生成",
    reply_mode: "full",
    proxy_agent: "qwen",
    execution_agent: "qwen",
    enabled: true,
    dream_enabled: true,
    last_active_at: demoAgo(4),
    session_id: `session-${id}`,
    session_work_dir: "~/GitProjects/product-demo",
    session_agent_type: "qwen",
    trigger_scope: "all",
    trigger_keywords: ["评审", "依赖"],
    reaction_emoji: "👍",
    reaction_scope: "triggered",
    allow_extended_send: true,
    allow_cross_subscription_coordination: true,
    skip_if_owner_replied: true,
    skip_pre_round_if_owner_replied: false,
    created_by: demoSelf.name,
  }
}

export function createRound(subscription: Subscription, id: string, sender: string, content: string, minutes: number): InboxItem {
  const first = demoMessage(id, sender, content, minutes)
  return {
    id,
    revision: 1,
    subscription_id: subscription.id,
    subscription: subscription.name,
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
  const product = createSubscription("sub-product", "产品共创群")
  const direct = createSubscription("sub-direct", "林岚（单聊）", true)
  const subscriptions = [product, direct]
  const review = createRound(product, "round-review", "周杨", "@林岚 请确认新版登录页今天能否进入评审？", 6)
  review.status = "draft"
  review.decision = { action: "execute", reasoning: "需要核对项目计划和工程依赖后给出明确答复。", task: "确认登录页评审安排" }
  review.execution_result = "项目计划显示登录页已完成视觉走查，最终时间仍需结合工程检查确认。"
  review.events = [demoEvent("text", "我先核对项目计划，再给出明确答复。", { role: "proxy" })]
  createReplyPlan(review, "可以，登录页已完成走查，今天 16:00 进入评审。")

  const dependencies = createRound(product, "round-dependencies", "周杨", "评审前请检查演示项目依赖是否有更新，只做只读检查。", 5)
  dependencies.status = "processing"
  dependencies.decision = { action: "execute", reasoning: "需要执行只读依赖检查。", task: "检查演示项目依赖" }
  dependencies.events = [demoEvent("thinking", "先读取 package.json，确认依赖范围。")]

  const execution = {
    key: "exec-product",
    id: "exec-product",
    kind: "managed" as const,
    work_dir: "~/GitProjects/product-demo",
    agent_work_dir: "~/GitProjects/product-demo",
    session_id: "session-exec-product",
    agent_session_id: "provider-exec-product",
    name: "产品共创执行会话",
    workspace: "product-demo",
    agent_type: "qwen",
    agent_config_name: "qwen",
    status: "running" as const,
    status_source: "provider",
    can_continue: true,
    provider_source: "qwen",
    current_task: "检查演示项目的依赖更新",
    summary: "产品评审与工程检查",
    last_result_summary: "等待依赖检查结果",
    subscriptions: [product.id],
    last_used_item_id: dependencies.id,
    last_event_at: demoNow(),
  }
  product.execution_session = execution

  const history = demoMessage("history-review", "许清", "视觉走查已完成，两处间距问题也修好了。", 58)
  const historyReply = demoMessage("history-reply", demoSelf.name, "收到，评审时间确认后我同步给大家。", 54)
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
    global_execution_rules: "不得执行破坏性操作；外发前遵循对话的发送策略。",
    global_reply_rules: "使用中文，结论先行，不编造事实。",
    prompt_profile: { role: "general", risk: "balanced" },
  }

  return {
    subscriptions,
    inbox: [review, dependencies],
    messages: {
      [product.id]: {
        messages: [history, historyReply, review.message, dependencies.message],
        pending: [review, dependencies],
        has_more: false,
      },
      [direct.id]: { messages: [], pending: [], has_more: false },
    },
    executionSessions: [execution],
    missions: [{
      id: "mission-login-review",
      origin_subscription_id: product.id,
      participants: [product.id],
      goal: "确认新版登录页评审安排",
      context: "来自产品共创群的评审确认，需要结合视觉走查和工程检查。",
      progress: "等待工程依赖检查结果。",
      source_message_ids: [review.message.id, dependencies.message.id],
      created_at: demoAgo(60),
      updated_at: demoAgo(5),
    }],
    settings,
    config: {
      default_proxy_agent: "qwen",
      default_execution_agent: "qwen",
      global_execution_rules: settings.global_execution_rules,
      global_reply_rules: settings.global_reply_rules,
      prompt_profile: settings.prompt_profile,
      runtime: {
        default_subscriptions: {
          direct: { enabled: true, first_match: "create_and_process", send_policy: "approval", reply_rules: "直接回答。" },
          group_mentions: { enabled: true, first_match: "create_and_process", send_policy: "approval", reply_rules: "被提及时简洁回复。" },
        },
        allow_cross_subscription_coordination: true,
      },
      agents: {
        qwen: { type: "qwen", work_dir: "~/GitProjects/product-demo", permission_mode: "default", system_prompt: "你是 cc-stand 的工作助手。", model: "qwen3-coder-plus", options: {} },
        codex: { type: "codex", work_dir: "~/GitProjects/product-demo", permission_mode: "read-only", system_prompt: "只执行只读检查。", model: "gpt-5-codex", options: {} },
      },
      platforms: { dingtalkdws: { enabled: true } },
      subscriptions,
      notifications: { enabled: false, reply_sent: true, draft_ready: true, execution_done: true, failed: true, agent_notify: true },
      a2a: { enabled: false, backend_agent: "qwen", card_name: "cc-stand", card_description: "个人工作助手", auth_token: "" },
    },
    daemon: { running: true, pid: 8420 },
    memory: { [product.id]: { "MEMORY.md": "# 产品共创群记忆\n\n- 当前重点：新版登录页评审。\n- 回复偏好：先给结论，再列风险。" }, [direct.id]: {} },
    dreams: { [product.id]: [], [direct.id]: [] },
    // 只有根 Stand，没有 CC：每个对话都按自己的设置直接处理。
    stands: [{ id: "root", name: "root", path: "", parent_id: "" }],
    cc: [],
    folders: [],
    files: {
      "AGENTS.md": { content: "# 工作指南\n\n- 先核对事实，再起草回复；没有依据的事不承诺。\n- 外发前遵循对话的发送策略，不执行破坏性操作。", modified_at: demoAgo(60 * 24) },
      "MEMORY.md": { content: "# 长期记忆\n\n- 回复偏好：先给结论，再列风险。", modified_at: demoAgo(90) },
      "USER.md": { content: "# 关于你\n\n林岚，在示例科技负责产品评审。", modified_at: demoAgo(60 * 48) },
    },
  }
}
