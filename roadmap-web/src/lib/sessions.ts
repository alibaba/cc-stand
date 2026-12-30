import type { AgentEvent, ExecutionSessionInfo, InboxItem, InboxStatus } from "@/types/api"
import { toMillis, dingMessageMillis } from "@/lib/time"

// Runtime Debugger 分两个维度聚合：
// 1. ConversationSession — 按 subscription_id 聚合 proxy 事件和叙事事件
// 2. ExecutionSession — workspace 下的可复用 execution 任务线

/** 叙事事件类型 —— 从 InboxItem 各字段派生，补全 agent event 前后的上下文 */
export type NarrativeKind =
  | "message_received"  // 对方发来的消息
  | "decision"          // Proxy 决策
  | "instruction"       // 用户引导指令
  | "reply_draft"       // 回复草稿
  | "execution_result"  // 执行结果

export interface RuntimeEvent {
  /** 唯一标识（虚拟列表 key） */
  key: string
  /** 叙事事件：narrative / 代理事件：agent */
  kind: "narrative" | "agent"
  /** 事件发生时间（ISO 字符串或毫秒时间戳） */
  at: string | number
  /** 角色：narrative 用叙事角色，agent 用 proxy/execution */
  role: NarrativeKind | "proxy" | "execution" | string
  /** 事件类型标签 */
  type: string
  /** 事件内容（叙事事件为主要文本，agent 事件为摘要） */
  content?: string
  /** 来源 inbox item ID */
  sourceItemId: string

  // ---- 以下为 agent event 字段（narrative 事件不填） ----
  tool_name?: string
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

  // ---- 叙事事件专用 ----
  /** 决策动作（仅 decision 事件） */
  decisionAction?: string
  /** 发送者名称（仅 message_received 事件） */
  sender?: string
}

export interface RuntimeSession {
  key: string
  subscriptionId: string
  subscriptionName: string
  /** 当前可恢复的底层 agent session id；历史 id 仍保留在事件上 */
  sessionId: string
  events: RuntimeEvent[]
  /** 该 session 关联的 inbox items（按更新时间倒序） */
  items: InboxItem[]
  /** 最新关联 item 的状态，作为 session 状态展示 */
  latestStatus: InboxStatus
  lastEventAt: number
  hasError: boolean
}

/** 对话 Session — 按 subscription 聚合 proxy 事件 + 叙事事件 */
export interface ConversationSession {
  key: string
  subscriptionId: string
  subscriptionName: string
  sessionId: string
  events: RuntimeEvent[]
  items: InboxItem[]
  executionSessionKey?: string
  latestStatus: InboxStatus
  lastEventAt: number
  hasError: boolean
}

/** 执行 Session — workspace 下的可复用 execution 任务线 */
export interface ExecutionRuntimeSession {
  key: string
  name: string
  workspace: string
  workDir: string
  agentWorkDir?: string
  sessionId: string
  agentType?: string
  agentConfigName?: string
  agentSessionId?: string
  kind: "managed" | "external"
  canContinue: boolean
  blockedReason?: string
  providerSource?: string
  currentTask?: string
  summary?: string
  lastResultSummary?: string
  events: RuntimeEvent[]
  subscriptions: string[]
  lastUsedItemId?: string
  status: "idle" | "running" | "failed" | "unknown"
  statusSource?: string
  lastEventAt: number
  hasError: boolean
}

export function sessionKey(subscriptionId: string, sessionId: string): string {
  return `${subscriptionId}::${sessionId || "default"}`
}

function subscriptionSessionKey(subscriptionId: string): string {
  return `${subscriptionId}::proxy`
}

function isRuntimeVisibleEvent(ev: AgentEvent): boolean {
  if (ev.control) return isACPProgressEvent(ev)
  if (ev.role === "user") return false
  if (ev.type === "text" && !ev.content?.trim() && !ev.error && !ev.tool_name) {
    return false
  }
  return true
}

export function isACPProgressEvent(ev: Pick<AgentEvent, "type" | "control">): boolean {
  return ev.type === "control" && ["acp_initialize_retry", "acp_prompt_recovery", "acp_retry_finished"].includes(ev.control ?? "")
}

function isMemoryRunItem(item: InboxItem): boolean {
  return item.id.startsWith("memory-init-") || item.id.startsWith("memory-dream-")
}

/** 从一个 InboxItem 生成叙事事件，与 agent events 混合成完整时间线 */
function buildNarrativeEvents(item: InboxItem): RuntimeEvent[] {
  const narratives: RuntimeEvent[] = []
  if (isMemoryRunItem(item)) {
    return narratives
  }
  const itemMs = toMillis(item.created_at)
  const updatedMs = toMillis(item.updated_at)
  const agentEvents = item.events ?? []

  // 1. 对方消息
  const msgs = item.messages && item.messages.length > 0
    ? item.messages
    : item.message ? [item.message] : []

  for (const msg of msgs) {
    narratives.push({
      key: `narr-msg-${item.id}-${msg.id}`,
      kind: "narrative",
      at: dingMessageMillis(msg) || itemMs,
      role: "message_received",
      type: "message",
      content: msg.content,
      sender: msg.sender,
      sourceItemId: item.id,
      done: true,
    })
  }

  // 2. Proxy 决策（放在 proxy 代理事件之后，作为决策过程的结论）
  if (item.decision) {
    const proxyEvents = agentEvents.filter((ev) => ev.role === "proxy")
    const lastProxyEv = proxyEvents[proxyEvents.length - 1]
    const decisionAt = lastProxyEv
      ? toMillis(lastProxyEv.at) + 1
      : itemMs + 1
    const parts: string[] = []
    if (item.decision.reasoning) parts.push(item.decision.reasoning)
    if (item.decision.task) parts.push(`任务：${item.decision.task}`)
    narratives.push({
      key: `narr-decision-${item.id}`,
      kind: "narrative",
      at: decisionAt,
      role: "decision",
      type: item.decision.action,
      content: parts.join("\n") || undefined,
      decisionAction: item.decision.action,
      sourceItemId: item.id,
      done: true,
    })
  }

  // 3. 用户引导指令（按时间穿插在代理事件中）
  if (item.instructions) {
    for (let i = 0; i < item.instructions.length; i++) {
      const inst = item.instructions[i]
      const instAt = inst.at
        ? toMillis(inst.at)
        // 放在代理事件中间：如果有第 i 个 proxy 事件之后的时间
        : i < agentEvents.length
          ? toMillis(agentEvents[Math.min(i, agentEvents.length - 1)].at) + 0.5
          : updatedMs - 1
      narratives.push({
        key: `narr-inst-${item.id}-${i}`,
        kind: "narrative",
        at: instAt,
        role: "instruction",
        type: "instruction",
        content: inst.content,
        sourceItemId: item.id,
        done: true,
      })
    }
  }

  // 4. 回复草稿（放在最后）
  const draft = item.reply_draft ?? item.decision?.reply_draft
  if (draft) {
    narratives.push({
      key: `narr-draft-${item.id}`,
      kind: "narrative",
      at: updatedMs,
      role: "reply_draft",
      type: "reply_draft",
      content: draft,
      sourceItemId: item.id,
      done: true,
    })
  }

  // 5. 执行结果
  if (item.execution_result) {
    narratives.push({
      key: `narr-exec-${item.id}`,
      kind: "narrative",
      at: updatedMs + 0.1,
      role: "execution_result",
      type: "execution_result",
      content: item.execution_result,
      sourceItemId: item.id,
      done: true,
    })
  }

  // 6. 错误（failed 状态但没有具体 error event 时）
  if (item.status === "failed" && item.error) {
    narratives.push({
      key: `narr-error-${item.id}`,
      kind: "narrative",
      at: updatedMs + 0.2,
      role: "execution_result",
      type: "error",
      content: item.error,
      error: item.error,
      sourceItemId: item.id,
      done: true,
    })
  }

  return narratives
}

export function buildSessions(items: InboxItem[]): RuntimeSession[] {
  const map = new Map<string, RuntimeSession>()

  for (const item of items) {
    const agentEvents = (item.events ?? []).filter(isRuntimeVisibleEvent)
    const narratives = buildNarrativeEvents(item)

    // 即使没有 agent events，有叙事事件也要显示
    if (agentEvents.length === 0 && narratives.length === 0) continue

    const key = subscriptionSessionKey(item.subscription_id)
    let session = map.get(key)
    if (!session) {
      session = {
        key,
        subscriptionId: item.subscription_id,
        subscriptionName: item.subscription,
        sessionId: "default",
        events: [],
        items: [],
        latestStatus: item.status,
        lastEventAt: 0,
        hasError: false,
      }
      map.set(key, session)
    }
    session.items.push(item)

    for (const ev of agentEvents) {
      session.events.push({
        ...ev,
        done: ev.done || (isACPProgressEvent(ev) && item.status !== "processing" && item.status !== "queued"),
        key: `agent-${item.id}-${ev.session_id ?? "x"}-${ev.at}-${ev.type}-${ev.tool_name ?? ""}`,
        kind: "agent",
        sourceItemId: item.id,
      })
      if (ev.error) session.hasError = true
      session.lastEventAt = Math.max(session.lastEventAt, toMillis(ev.at))
    }

    for (const nev of narratives) {
      session.events.push(nev)
      session.lastEventAt = Math.max(session.lastEventAt, toMillis(nev.at))
    }
  }

  const sessions = [...map.values()]
  for (const s of sessions) {
    s.events.sort((a, b) => toMillis(a.at) - toMillis(b.at))
    for (let i = s.events.length - 1; i >= 0; i--) {
      const sid = s.events[i].session_id
      if (sid) {
        s.sessionId = sid
        break
      }
    }
    s.items.sort((a, b) => toMillis(b.updated_at) - toMillis(a.updated_at))
    s.latestStatus = s.items[0]?.status ?? "queued"
    if (!s.lastEventAt && s.items[0]) {
      s.lastEventAt = toMillis(s.items[0].updated_at)
    }
  }
  sessions.sort((a, b) => b.lastEventAt - a.lastEventAt)
  return sessions
}

/** 从某条 inbox item 找到它所属的订阅 proxy session key。 */
export function sessionKeyOfItem(item: InboxItem): string {
  return subscriptionSessionKey(item.subscription_id)
}

/** 构建对话 Sessions — 只含 proxy 事件和叙事事件 */
export function buildConversationSessions(items: InboxItem[]): ConversationSession[] {
  const map = new Map<string, ConversationSession>()

  for (const item of items) {
    const proxyEvents = (item.events ?? []).filter(
      (ev) => ev.role !== "execution" && isRuntimeVisibleEvent(ev),
    )
    const narratives = buildNarrativeEvents(item)

    if (proxyEvents.length === 0 && narratives.length === 0) continue

    const key = subscriptionSessionKey(item.subscription_id)
    let session = map.get(key)
    if (!session) {
      session = {
        key,
        subscriptionId: item.subscription_id,
        subscriptionName: item.subscription,
        sessionId: "default",
        events: [],
        items: [],
        latestStatus: item.status,
        lastEventAt: 0,
        hasError: false,
      }
      map.set(key, session)
    }
    session.items.push(item)

    for (const ev of proxyEvents) {
      session.events.push({
        ...ev,
        done: ev.done || (isACPProgressEvent(ev) && item.status !== "processing" && item.status !== "queued"),
        key: `agent-${item.id}-${ev.session_id ?? "x"}-${ev.at}-${ev.type}-${ev.tool_name ?? ""}`,
        kind: "agent",
        sourceItemId: item.id,
      })
      if (ev.error) session.hasError = true
      session.lastEventAt = Math.max(session.lastEventAt, toMillis(ev.at))
    }

    for (const nev of narratives) {
      session.events.push(nev)
      session.lastEventAt = Math.max(session.lastEventAt, toMillis(nev.at))
    }
  }

  const sessions = [...map.values()]
  for (const s of sessions) {
    s.events.sort((a, b) => toMillis(a.at) - toMillis(b.at))
    for (let i = s.events.length - 1; i >= 0; i--) {
      const sid = s.events[i].session_id
      if (sid) {
        s.sessionId = sid
        break
      }
    }
    s.items.sort((a, b) => toMillis(b.updated_at) - toMillis(a.updated_at))
    s.latestStatus = s.items[0]?.status ?? "queued"
    if (!s.lastEventAt && s.items[0]) {
      s.lastEventAt = toMillis(s.items[0].updated_at)
    }
  }
  sessions.sort((a, b) => b.lastEventAt - a.lastEventAt)
  return sessions
}

/** 构建执行 Sessions — 按 workdir 聚合 execution 角色事件 */
export function buildExecutionSessions(
  items: InboxItem[],
  execSessions: ExecutionSessionInfo[],
): ExecutionRuntimeSession[] {
  // 先从 API 数据构建基础 session map
  const map = new Map<string, ExecutionRuntimeSession>()
  for (const es of execSessions) {
    map.set(es.key, {
      key: es.key,
      name: es.name || es.session_id,
      workspace: es.workspace || parentDir(es.work_dir),
      workDir: es.work_dir,
      agentWorkDir: es.agent_work_dir,
      sessionId: es.session_id,
      agentType: es.agent_type,
      agentConfigName: es.agent_config_name,
      agentSessionId: es.agent_session_id,
      kind: es.kind ?? "managed",
      canContinue: es.can_continue ?? es.status !== "running",
      blockedReason: es.blocked_reason,
      providerSource: es.provider_source,
      currentTask: es.current_task,
      summary: es.summary,
      lastResultSummary: es.last_result_summary,
      events: [],
      subscriptions: es.subscriptions ?? [],
      lastUsedItemId: es.last_used_item_id,
      status: es.status,
      statusSource: es.status_source,
      lastEventAt: es.last_event_at ? toMillis(es.last_event_at) : 0,
      hasError: false,
    })
  }

  const sessions = [...map.values()]

  // 将 inbox items 中的 execution 事件按 bridge-owned local session id
  // 精确归入 session。provider id 是旧记录兼容；subscription fallback 只在
  // 候选唯一时使用，避免同一订阅的多个 Execution 被混到第一行。
  for (const item of items) {
    const execEvents = (item.events ?? []).filter(
      (ev) => ev.role === "execution" && isRuntimeVisibleEvent(ev),
    )
    if (execEvents.length === 0) continue

    for (const ev of execEvents) {
      let session = ev.execution_session_id
        ? sessions.find((candidate) => candidate.sessionId === ev.execution_session_id)
        : undefined
      if (!session && ev.session_id) {
        session = sessions.find((candidate) => candidate.agentSessionId === ev.session_id)
      }
      if (!session) {
        const subscriptionCandidates = sessions.filter((candidate) =>
          candidate.subscriptions.includes(item.subscription_id),
        )
        if (subscriptionCandidates.length === 1) {
          session = subscriptionCandidates[0]
        }
      }
      if (!session) continue
      if (!session.subscriptions.includes(item.subscription_id)) {
        session.subscriptions.push(item.subscription_id)
      }
      session.events.push({
        ...ev,
        done: ev.done || (isACPProgressEvent(ev) && session.status !== "running"),
        key: `agent-${item.id}-${ev.session_id ?? "x"}-${ev.at}-${ev.type}-${ev.tool_name ?? ""}`,
        kind: "agent",
        sourceItemId: item.id,
      })
      if (ev.error) session.hasError = true
      session.lastEventAt = Math.max(session.lastEventAt, toMillis(ev.at))
    }
  }

  for (const s of sessions) {
    s.events.sort((a, b) => toMillis(a.at) - toMillis(b.at))
  }
  sessions.sort((a, b) => b.lastEventAt - a.lastEventAt)
  return sessions
}

function parentDir(path: string): string {
  const trimmed = path.replace(/\/+$/, "")
  const idx = trimmed.lastIndexOf("/")
  return idx > 0 ? trimmed.slice(0, idx) : ""
}

// ---- Block 分组模型（Cursor 风格 Agent Window） ----

export type Block =
  | { kind: "harness"; key: string; content: string; done: boolean; at: string | number }
  | { kind: "text"; key: string; content: string; role: string; sourceItemId?: string; at: string | number }
  | { kind: "thinking"; key: string; content: string; at: string | number }
  | { kind: "tool_group"; key: string; tools: RuntimeEvent[]; at: string | number }
  | { kind: "narrative"; key: string; event: RuntimeEvent }
  | { kind: "result"; key: string; content: string; status?: string; sourceItemId?: string; at: string | number }
  | { kind: "error"; key: string; error: string; at: string | number }

/** 将扁平 RuntimeEvent[] 分组为 Block[]，用于 Cursor 风格渲染 */
export function groupEventsIntoBlocks(events: RuntimeEvent[]): Block[] {
  const blocks: Block[] = []
  let i = 0

  while (i < events.length) {
    const ev = events[i]

    if (ev.control) {
      if (isACPProgressEvent(ev)) {
        const done = ev.done || events.slice(i + 1).some((next) => next.role === ev.role && (next.type === "error" || next.type === "result" || next.control === "acp_retry_finished"))
        blocks.push({ kind: "harness", key: `blk-harness-${ev.key}`, content: ev.content ?? "", done: Boolean(done), at: ev.at })
      }
      i++
      continue
    }

    if (ev.kind === "narrative") {
      blocks.push({ kind: "narrative", key: `blk-narr-${ev.key}`, event: ev })
      i++
      continue
    }

    if (ev.error) {
      blocks.push({ kind: "error", key: `blk-err-${ev.key}`, error: ev.error, at: ev.at })
      i++
      continue
    }

    if (ev.type === "thinking") {
      const parts: string[] = []
      const startAt = ev.at
      while (i < events.length && events[i].kind === "agent" && events[i].type === "thinking") {
        if (events[i].content) parts.push(events[i].content!)
        i++
      }
      blocks.push({
        kind: "thinking",
        key: `blk-think-${i}`,
        content: parts.join("\n"),
        at: startAt,
      })
      continue
    }

    if (ev.tool_name) {
      const tools: RuntimeEvent[] = []
      const startAt = ev.at
      while (i < events.length && events[i].kind === "agent" && events[i].tool_name && !events[i].error) {
        tools.push(events[i])
        i++
      }
      // tool_use events from Claude Code agent arrive with done=false and no
      // separate tool_result event. If subsequent events exist the agent has
      // moved on, so mark all tools in the group as done.
      const groupDone = i < events.length
      if (groupDone) {
        for (const t of tools) {
          if (!t.done) t.done = true
        }
      }
      blocks.push({
        kind: "tool_group",
        key: `blk-tools-${i}`,
        tools,
        at: startAt,
      })
      continue
    }

    if (ev.type === "text" && ev.content?.trim()) {
      blocks.push({
        kind: "text",
        key: `blk-text-${ev.key}`,
        content: ev.content,
        role: ev.role,
        sourceItemId: ev.sourceItemId,
        at: ev.at,
      })
      i++
      continue
    }

    if (ev.type === "result" || ev.done) {
      blocks.push({
        kind: "result",
        key: `blk-res-${ev.key}`,
        content: ev.content ?? "",
        status: ev.tool_status,
        sourceItemId: ev.sourceItemId,
        at: ev.at,
      })
      i++
      continue
    }

    i++
  }

  return blocks
}
