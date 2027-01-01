import { ApiError } from "@/api/client"
import { InternalMessageCard } from "@/components/timeline/internal-message-card"
import * as React from "react"
import { AlertTriangle, ArrowDown, Loader2, MessageSquare } from "lucide-react"
import { fetchOlderMessages, usePendingAgentTurns, useSubscriptionInbox, useSubscriptionMessages } from "@/api/queries"
import type { DingAttachment, DingMessage, DWSAvailabilityIssue, InboxItem, Subscription } from "@/types/api"
import { ImagePreviews } from "@/components/composer/image-previews"
import { useCCList } from "@/api/stands"
import { ConversationProgress } from "@/stand/ConversationProgress"
import { ReviewNavigator } from "@/stand/ReviewNavigator"
import { pageFrame } from "@/stand/layout"
import { DraftBubble, replyDraftAction, type BubbleRef } from "@/stand/DraftBubble"
import { RoundBubble } from "@/stand/RoundBubble"
import { dingMessageMillis, toMillis } from "@/lib/time"
import { EmptyState } from "@/components/ui/empty-state"
import { CopyableError } from "@/components/ui/copyable-error"
import {
  MyBubble,
  StatusAnnotation,
  TheirBubble,
  InstructionBar,
} from "@/components/timeline/message-bubble"
import { AgentBubble, PendingAgentBubble, agentOutputTime, hasAgentOutput, shouldShowAgentBubble } from "@/components/timeline/agent-bubble"
import type { QueuedAgentMessage } from "@/components/composer/queued-messages"
import { AgentInputBar } from "@/components/timeline/agent-input-bar"
import { UnifiedComposer } from "@/components/composer/composer"
import { ActionPlanPreview } from "@/components/timeline/action-plan-preview"

type Entry =
  | { kind: "sending"; at: number; key: string; content: string; images?: File[] }
  | {
      kind: "their"
      at: number
      key: string
      message: DingMessage
      annotationItem?: InboxItem
    }
  | {
      kind: "mine"
      at: number
      key: string
      content: string
      time?: string | number
      sender?: string
      viaAgent: boolean
      message?: DingMessage
      annotationItem?: InboxItem
    }
  | { kind: "internal"; at: number; key: string; item: InboxItem }
  | { kind: "agent"; at: number; key: string; item: InboxItem; processItem?: InboxItem }
  | {
      kind: "instruction"
      at: number
      key: string
      content: string
      sender: string
      item: InboxItem
      attachments?: DingAttachment[]
    }

export function isMine(message: DingMessage): boolean {
  return message.is_self === true
}

/**
 * 出站回显去重的内容指纹。
 *
 * 钉钉同步回显自发消息时会归一化空白（例如把段间空行 `\n\n` 变成 markdown 硬换行
 * `  \n`），导致回显内容与本地 reply_draft 仅空白不同。去重若用精确/trim 相等会漏判，
 * 同一条消息在时间线渲染两遍。这里把所有连续空白折叠成单个空格再比较，使去重对
 * 空白归一化不敏感；非空白差异仍会区分开，不会误并不同消息。
 *
 * 注意：`\s` 会匹配所有空白字符，包括全角空格（U+3000）和制表符。这是有意为之的
 * 权衡——去重只关心内容指纹、不保留格式，钉钉消息场景下全角/半角空白差异同样应
 * 视为同一条消息的回显，宁可放宽空白维度也不漏判重复。
 */
export function echoContentKey(content: string | undefined | null): string {
  return (content || "").replace(/\s+/g, " ").trim()
}

/** 距底部小于该阈值视为"贴底"，轮询刷新继续跟随到底部 */
export const TIMELINE_BOTTOM_THRESHOLD = 200

export interface TimelineEntryPoint {
  at: number
}

/**
 * 轮询/SSE 刷新后的滚动策略：
 * - 首次加载或用户贴底：跟随到底部；
 * - 用户上滚浏览历史：不打断，只统计新到达条目用于"新消息"提示。
 */
export function decideTimelineScroll(opts: {
  prevNewest: number
  entries: TimelineEntryPoint[]
  isInitial: boolean
  isAtBottom: boolean
}): { scrollToBottom: boolean; newArrivals: number; newest: number } {
  const newest = opts.entries.length > 0 ? opts.entries[opts.entries.length - 1].at : 0
  if (opts.isInitial) {
    return { scrollToBottom: true, newArrivals: 0, newest }
  }
  // Streaming deltas can extend the same event without changing its timestamp.
  // An updated bubble must still follow the bottom, unless the user scrolled up.
  if (opts.isAtBottom && opts.entries.length > 0) {
    return { scrollToBottom: true, newArrivals: 0, newest }
  }
  if (newest <= opts.prevNewest) {
    return { scrollToBottom: false, newArrivals: 0, newest }
  }
  return {
    scrollToBottom: false,
    newArrivals: opts.entries.filter((e) => e.at > opts.prevNewest).length,
    newest,
  }
}

function msgAt(m: DingMessage): number {
  return dingMessageMillis(m)
}

function roundMessages(item: InboxItem): DingMessage[] {
  if (item.messages && item.messages.length > 0) return item.messages
  if (item.message && (item.message.id || item.message.content))
    return [item.message]
  return []
}

function dwsIssueCopyText(issue: DWSAvailabilityIssue): string {
  return [issue.message, issue.hint, issue.action]
    .filter(Boolean)
    .join("\n")
}

/** 需要状态附注的轮次（无产出物的决策挂在对方气泡上，D3） */
function needsAnnotation(item: InboxItem): boolean {
  switch (item.status) {
    case "queued":
    case "processing":
      return !shouldShowAgentBubble(item)
    case "ignored":
    case "superseded":
      return true
    case "failed":
      return !shouldShowAgentBubble(item)
    default:
      return false
  }
}

export function Timeline({ subscription, focusedInboxId, onOpenMission, agentOnly, replyContext, renderAfterIncoming, bubbleIdentity, compact }: {
  subscription: Subscription
  compact?: boolean
  focusedInboxId?: string | null
  onOpenMission: (id: string) => void
  agentOnly?: boolean
  /** 按轮次替换 Agent 气泡的身份：头部署名与替身名称 */
  bubbleIdentity?: (item: InboxItem) => { signature: React.ReactNode; name?: string; action?: React.ReactNode; refs?: BubbleRef[]; outboundSignature?: string } | undefined
  renderAfterIncoming?: (message: DingMessage) => React.ReactNode
  replyContext?: { itemId: string; destination: string; author?: string }
}) {
  const messagesQuery = useSubscriptionMessages(subscription.id)
  const refreshMessages = messagesQuery.refetch
  const inboxQuery = useSubscriptionInbox(subscription.id, focusedInboxId)
  const waitingForRounds = inboxQuery.isPending && !inboxQuery.isFetched
  const loadingTimeline = messagesQuery.isPending || waitingForRounds
  const timelineReady = messagesQuery.isSuccess && inboxQuery.isSuccess
  const pendingAgentTurns = usePendingAgentTurns(subscription.id)
  const { rules } = useCCList({ source_ref: subscription.id }, {
    enabled: !!bubbleIdentity && !agentOnly,
    watchTasks: inboxQuery.data?.some(item => item.status === "queued" && !!(item.console_origin || item.owner_command)),
  })
  const scrollRef = React.useRef<HTMLDivElement>(null)
  const rootRef = React.useRef<HTMLDivElement>(null)
  const sentinelRef = React.useRef<HTMLDivElement>(null)
  const [olderMessages, setOlderMessages] = React.useState<DingMessage[]>([])
  const historyGeneration = React.useRef(0)
  const [loadingMore, setLoadingMore] = React.useState(false)
  // The first render that exposes the rows must also expose their exact cursor.
  // Only older responses own a separate position. An empty tail is valid until
  // the next refresh, while a loaded tail keeps its own snapshot across SSEs.
  const [tail, setTail] = React.useState<{ before?: string; more: boolean; headAt: number }>()
  const headAt = messagesQuery.dataUpdatedAt
  const head = messagesQuery.data
  const page = tail && (olderMessages.length > 0 || tail.headAt === headAt) ? tail : undefined
  const hasMore = !waitingForRounds && !!head && (page?.more ?? head.has_more ?? true)
  const nextBefore = page ? page.before : head?.next_cursor || head?.next_before
  const [olderSyncError, setOlderSyncError] = React.useState<DWSAvailabilityIssue | null>(null)
  const [olderLoadError, setOlderLoadError] = React.useState<string | null>(null)
  const [showScrollBottom, setShowScrollBottom] = React.useState(false)
  const [pendingNew, setPendingNew] = React.useState(0)
  const isAtBottomRef = React.useRef(true)
  const syncError = messagesQuery.data?.sync_error
  const messagesLoadError = messagesQuery.isError
    ? `历史消息加载失败：${messagesQuery.error.message}\n若是 DWS 登录态失效，请执行 dws auth login。`
    : ""
  const olderWarning = olderSyncError
    ? `${olderSyncError.hint || olderSyncError.message}${olderSyncError.action ? ` ${olderSyncError.action}` : ""}`
    : olderLoadError
      ? `更早消息加载失败：${olderLoadError}`
      : null

  // 检测滚动位置，决定是否显示"滚到底部"按钮；同时维护"贴底"状态，
  // 轮询刷新只在贴底时跟随，避免打断用户上滚浏览历史。
  const handleScroll = React.useCallback(() => {
    const el = scrollRef.current
    if (!el) return
    const isNearBottom =
      el.scrollHeight - el.scrollTop - el.clientHeight < TIMELINE_BOTTOM_THRESHOLD
    isAtBottomRef.current = isNearBottom
    setShowScrollBottom(!isNearBottom)
    if (isNearBottom) setPendingNew(0)
  }, [])

  const scrollToBottom = React.useCallback(() => {
    const el = scrollRef.current
    if (!el) return
    isAtBottomRef.current = true
    setPendingNew(0)
    el.scrollTo({ top: el.scrollHeight, behavior: "smooth" })
  }, [])

  // 清理后的查询重置也要清掉本地分页正文，并丢弃清理前仍在途的分页响应。
  React.useEffect(() => {
    setOlderMessages([])
    setLoadingMore(false)
    setTail(undefined)
    setOlderSyncError(null)
    setOlderLoadError(null)
    return () => { historyGeneration.current += 1 }
  }, [subscription.id, messagesQuery.cleanupVersion])

  const allMessages = React.useMemo(() => {
    const current = messagesQuery.data?.messages ?? []
    const seen = new Set<string>()
    const merged: DingMessage[] = []
    for (const m of [...olderMessages, ...current]) {
      const key = m.open_message_id || m.id
      if (seen.has(key)) continue
      seen.add(key)
      merged.push(m)
    }
    return merged
  }, [messagesQuery.data?.messages, olderMessages])

  const loadMore = React.useCallback(async () => {
    if (loadingMore || !hasMore) return
    const oldest = allMessages[0]
    const fallbackBeforeTime = oldest
      ? (() => {
          const ms = dingMessageMillis(oldest)
          return ms ? new Date(ms).toISOString() : oldest.create_time
        })()
      : new Date().toISOString()
    const beforeTime = nextBefore || fallbackBeforeTime
    if (!beforeTime) return
    setLoadingMore(true)
    setOlderLoadError(null)
    const el = scrollRef.current
    const prevHeight = el?.scrollHeight ?? 0
    const prevScroll = el?.scrollTop ?? 0
    const generation = historyGeneration.current
    try {
      const data = await fetchOlderMessages(subscription.id, beforeTime)
      if (generation !== historyGeneration.current) return
      setOlderSyncError(data.sync_error ?? null)
      setTail({ more: data.has_more ?? true, before: data.next_cursor || data.next_before, headAt })
      if (data.messages?.length) {
        setOlderMessages((prev) => [...data.messages, ...prev])
        requestAnimationFrame(() => {
          if (el) el.scrollTop = el.scrollHeight - prevHeight + prevScroll
        })
      }
    } catch (err) {
      if (generation !== historyGeneration.current) return
      if (err instanceof ApiError && err.status === 409 && beforeTime.startsWith("page:")) {
        // A timestamp fallback could skip messages from the same millisecond.
        // Start a fresh snapshot and drop the invalidated pages together.
        setOlderMessages([])
        setTail(undefined)
        setOlderSyncError(null)
        const fresh = await refreshMessages()
        if (generation !== historyGeneration.current) return
        if (fresh.isSuccess && fresh.data.next_cursor !== beforeTime) {
          setOlderLoadError("历史页已过期，已刷新时间线。上滑可继续查看。")
        } else {
          setTail({ more: false, headAt: fresh.dataUpdatedAt })
          setOlderLoadError("历史页已过期，请刷新对话。")
        }
      } else {
        setOlderLoadError(err instanceof Error ? err.message : "更早消息加载失败")
      }
    } finally {
      if (generation === historyGeneration.current) setLoadingMore(false)
    }
  }, [loadingMore, hasMore, allMessages, nextBefore, headAt, subscription.id, refreshMessages])

  // 滚动到顶部时自动加载更多
  React.useEffect(() => {
    const sentinel = sentinelRef.current
    if (!sentinel || !hasMore || loadingMore) return
    let active = true
    const observer = new IntersectionObserver(
      ([entry]) => { if (active && entry.isIntersecting) void loadMore() },
      { root: scrollRef.current, rootMargin: "200px 0px 0px 0px" },
    )
    observer.observe(sentinel)
    return () => { active = false; observer.disconnect() }
  }, [loadMore, hasMore, loadingMore])

  const { entries, activeItem, queuedMessages, reviewItems } = React.useMemo(() => {
    // Wait for the initial round snapshot before matching messages to Agent bubbles.
    // If it fails, keep ordinary messages readable with an explicit retry prompt.
    const history = waitingForRounds ? [] : allMessages
    const pending = inboxQuery.data ? messagesQuery.data?.pending ?? [] : []
    const inboxItems = (inboxQuery.data ?? []).filter(
      (i) => i.subscription_id === subscription.id,
    )

    const itemById = new Map<string, InboxItem>()
    for (const item of pending) itemById.set(item.id, item)
    for (const item of inboxItems) itemById.set(item.id, item)
    const items = [...itemById.values()]
    // 每条 CC 独立排队。定向指令只能引导提交时绑定的任务，不能随最新气泡切换。
    const running = items.filter(i => !i.direct && !i.user_interrupted && i.status === "processing")
    const tasks = new Map(rules.map(rule => [rule.id, rule.active_task?.id]))
    const defaultTask = rules.find(rule => rule.takeover)?.active_task?.id
    const active = running.find(i => i.id === defaultTask) ?? running.find(i => !i.cc_stacked || i.chat_session) ?? null
    const queue: QueuedAgentMessage[] = []
    for (const item of items) {
      if (item.direct || item.parent_id || item.steered_to || !(item.console_origin || item.owner_command) ||
        item.status !== "queued" || hasAgentOutput(item) || !(item.owner_command || item.instructions?.length)) continue
      const directed = !item.chat_session && !!(item.cc_id || item.cc_stacked || item.console_target_task_id)
      const taskId = item.console_target_task_id
      const current = directed
        ? running.find(i => i.cc_id === item.cc_id && i.stand_id === item.stand_id && (!taskId || i.id === taskId))
        : active
      if (!current) continue
      const steerable = current.cc_id && !current.chat_session ? tasks.get(current.cc_id) === current.id : !directed
      const targetId = steerable && (!directed || taskId === current.id) ? current.id : undefined
      queue.push({
        key: item.id, item, at: toMillis(item.created_at), targetId,
        standName: bubbleIdentity?.(current)?.name,
        content: item.owner_command?.content || item.instructions!.map((instruction) => instruction.content).join("\n"),
        attachments: item.instructions?.flatMap((instruction) => instruction.attachments ?? []),
      })
    }
    const queuedIds = new Set(queue.map((message) => message.item!.id))

    // 轮次内的消息由轮次渲染（带附注能力），历史里跳过
    const roundMsgKeys = new Set<string>()
    for (const item of items) {
      if (item.direct) continue
      for (const m of roundMessages(item)) {
        if (m.open_message_id) roundMsgKeys.add(m.open_message_id)
        if (m.id) roundMsgKeys.add(m.id)
      }
    }

    // Agent 发送（或直发）的内容会被钉钉同步回显为一条普通消息；
    // 该内容已由 Agent 气泡 / 直发气泡呈现，时间线按内容+时间窗去重。
    const sentEchoes: { content: string; at: number }[] = []
    for (const item of items) {
      const content = item.direct
        ? echoContentKey(item.reply_draft || item.message?.content)
        : item.status === "sent"
          ? echoContentKey(item.decision?.reply_draft || item.reply_draft)
          : ""
      if (content) {
        sentEchoes.push({
          content,
          at: toMillis(item.sent_at || item.updated_at),
        })
      }
    }
    const ECHO_WINDOW_MS = 10 * 60_000
    const isSentEcho = (m: DingMessage): boolean => {
      const c = echoContentKey(m.content)
      if (!c) return false
      const at = msgAt(m)
      return sentEchoes.some(
        (e) =>
          e.content === c &&
          (!at || !e.at || Math.abs(at - e.at) < ECHO_WINDOW_MS),
      )
    }

    const result: Entry[] = []
    const renderedRoundMsgs = new Set<string>()

    for (const m of history) {
      const key = m.open_message_id || m.id
      if (roundMsgKeys.has(key)) continue
      if (isSentEcho(m)) continue
      if (isMine(m)) {
        result.push({
          kind: "mine",
          at: msgAt(m),
          key: `hm-${key}`,
          content: m.content,
          time: dingMessageMillis(m) || m.create_time,
          sender: m.sender || undefined,
          viaAgent: false,
          message: m,
        })
      } else {
        result.push({ kind: "their", at: msgAt(m), key: `h-${key}`, message: m })
      }
    }

    for (const item of items) {
      if (queuedIds.has(item.id) || item.steered_to) continue
      if (item.direct) {
        // 直发：我的气泡，无机器人角标
        result.push({
          kind: "mine",
          at: toMillis(item.sent_at || item.created_at),
          key: `d-${item.id}`,
          content: item.reply_draft || item.message.content,
          time: item.sent_at || item.created_at,
          sender: "你",
          viaAgent: false,
          message: item.message,
          annotationItem: item.status !== "sent" ? item : undefined,
        })
        continue
      }

      // 子草稿 item 延后处理（需要 parent 的 at 已确定）。
      if (item.parent_id) continue

      if (item.subscription_message) {
        result.push({ kind: "internal", at: toMillis(item.created_at), key: `internal-${item.id}`, item })
      }
      // Internal envelopes must never also appear as a contact's chat bubble.
      const msgs = item.subscription_message ? [] : roundMessages(item)
      const proactive = msgs[0]?.id?.startsWith("proactive-")
      let lastAt = toMillis(item.created_at)

      if (proactive) {
        // 主动发起：用户消息用引导条展示，Agent 气泡紧随其后
        const proactiveContent = item.owner_command?.content || msgs[0]?.content
        if (proactiveContent) {
          result.push({
            kind: "instruction",
            at: lastAt,
            key: `pm-${item.id}`,
            content: proactiveContent,
            sender: msgs[0].sender || "主动任务",
            item,
          })
        }
        if (shouldShowAgentBubble(item)) {
          const at = Math.max(toMillis(agentOutputTime(item)), lastAt + 1)
          result.push({ kind: "agent", at, key: `a-${item.id}`, item })
        }
      } else {
        const visibleMsgs = msgs.filter((m) => !isSentEcho(m))
        // 整轮都是已发内容的回显且被忽略：纯噪音轮次，整体隐藏
        if (
          msgs.length > 0 &&
          visibleMsgs.length === 0 &&
          (item.status === "ignored" || item.status === "superseded")
        ) {
          continue
        }
        const lastVisible = visibleMsgs[visibleMsgs.length - 1]
        msgs.forEach((m, idx) => {
          const at = msgAt(m) || lastAt
          lastAt = Math.max(lastAt, at)
          if (isSentEcho(m)) return
          // 对话页：同一条消息触发多个 Stand 时各有一轮，消息只展示一次
          const msgKey = m.open_message_id || m.id
          if (msgKey) {
            if (renderedRoundMsgs.has(msgKey)) return
            renderedRoundMsgs.add(msgKey)
          }
          const annotationItem =
            m === lastVisible && needsAnnotation(item)
              ? item
              : undefined
          if (isMine(m)) {
            result.push({
              kind: "mine",
              at,
              key: `r-${item.id}-${m.id || idx}`,
              content: m.content,
              time: dingMessageMillis(m) || m.create_time,
              sender: m.sender || undefined,
              viaAgent: false,
              message: m,
              annotationItem,
            })
          } else {
            result.push({
              kind: "their",
              at,
              key: `r-${item.id}-${m.id || idx}`,
              message: m,
              annotationItem,
            })
          }
        })

        if (shouldShowAgentBubble(item)) {
          // 用 Agent 产出时间作为气泡锚点。后续审批/忽略只改变状态，
          // 不应让同一张卡片跳到新的 updated_at 位置。
          const at = Math.max(toMillis(agentOutputTime(item)), lastAt + 1)
          result.push({ kind: "agent", at, key: `a-${item.id}`, item })
        }
      }
    }

    // 子草稿 item：只渲染 agent 气泡，锚定到 parent 之后。
    const agentAt = new Map<string, number>()
    for (const e of result) {
      if (e.kind === "agent") agentAt.set(e.key.slice(2), e.at)
    }
    const childItems = items
      .filter((i) => i.parent_id && shouldShowAgentBubble(i))
      .sort((a, b) => toMillis(a.created_at) - toMillis(b.created_at))
    for (let ci = 0; ci < childItems.length; ci++) {
      const item = childItems[ci]
      const parent = itemById.get(item.parent_id!)
      const parentAt = agentAt.get(item.parent_id!) ?? toMillis(item.created_at)
      result.push({ kind: "agent", at: parentAt + 1 + ci, key: `a-${item.id}`, item, processItem: parent })
    }

    // 提取引导作为独立条目
    for (const item of items) {
      if (item.direct || item.parent_id || item.steered_to || queuedIds.has(item.id)) continue
      const instructions = item.instructions || []
      for (let i = 0; i < instructions.length; i++) {
        const inst = instructions[i]
        const at = toMillis(inst.at) || toMillis(item.created_at)
        result.push({
          kind: "instruction",
          at,
          key: `inst-${item.id}-${i}`,
          content: inst.content,
          attachments: inst.attachments,
          sender: inst.owner_authored ? "你" : "引导",
          item,
        })
      }
    }

    for (const pending of pendingAgentTurns) {
      // 快照可能比 POST 响应先到：同一次输入已经可见时，暂不重复展示发送占位。
      // 不按内容合并正式轮次；提交前已存在的同文消息也不能吞掉新占位。
      if (pending.existingIds && items.some((item) =>
        item.console_origin && !pending.existingIds!.includes(item.id) &&
        (!pending.target || item.cc_id === pending.target.cc_id) &&
        item.instructions?.[0]?.content === pending.content &&
        (item.instructions[0].attachments?.length ?? 0) === (pending.images?.length ?? 0) &&
        (pending.images ?? []).every((image, index) => item.instructions![0].attachments![index].file_name === image.name),
      )) continue
      const message = { at: pending.submittedAt, key: `sending-${pending.submittedAt}`, content: pending.content, images: pending.images }
      if (pending.target ? pending.target.task_id : active) queue.push(message)
      else result.push({ kind: "sending", ...message })
    }

    // 纯时间排序。
    // 已发送的 item 用 sent_at 锚定在发送位置，保持历史稳定。
    // 未完成的 item 用 updated_at，反映最新交互时间（含新引导注入）。
    // 这样时间线和 Agent 看到的上下文顺序对齐。
    result.sort((a, b) => a.at - b.at)

    queue.sort((a, b) => a.at - b.at)
    return { entries: result, activeItem: active, queuedMessages: queue, reviewItems: items }
  }, [allMessages, messagesQuery.data, inboxQuery.data, waitingForRounds, subscription, pendingAgentTurns, rules, bubbleIdentity])

  const prevNewestRef = React.useRef<number>(0)
  const isInitialRef = React.useRef(true)
  React.useEffect(() => {
    isInitialRef.current = true
    isAtBottomRef.current = true
    setPendingNew(0)
  }, [subscription.id])
  React.useEffect(() => {
    const el = scrollRef.current
    if (!el) return
    const decision = decideTimelineScroll({
      prevNewest: prevNewestRef.current,
      entries,
      isInitial: isInitialRef.current,
      isAtBottom: isAtBottomRef.current,
    })
    if (decision.scrollToBottom) {
      el.scrollTop = el.scrollHeight
      isAtBottomRef.current = true
    } else if (decision.newArrivals > 0) {
      setPendingNew((n) => n + decision.newArrivals)
    }
    isInitialRef.current = false
    prevNewestRef.current = decision.newest
  }, [entries])

  // 滚动到 focusedInboxId 对应的条目
  // 近距离 smooth，远距离 instant 避免长时间动画
  // 用 ref 记录上次已滚动到的 id，避免 entries 变化时重复滚动
  const lastScrolledFocusRef = React.useRef<string | null>(null)
  const locateRound = React.useCallback((id: string) => {
    if (!scrollRef.current) return
    // 同一个轮次可能同时有原消息、引导和处理气泡，优先定位可操作的气泡。
    const matches = Array.from(rootRef.current?.querySelectorAll<HTMLElement>("[data-inbox-id]") ?? [])
      .filter(node => node.dataset.inboxId === id)
    const el = matches.find(node => node.dataset.round === "agent") ?? matches[0]
    if (!el) return
    lastScrolledFocusRef.current = id
    if (!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches) {
      el.animate?.([{ backgroundColor: "var(--color-primary-soft)" }, { backgroundColor: "transparent" }], { duration: 1500 })
    }
    if (!scrollRef.current.contains(el)) {
      el.scrollIntoView({ behavior: "smooth", block: "nearest" })
      return
    }
    const container = scrollRef.current
    const containerRect = container.getBoundingClientRect()
    const elRect = el.getBoundingClientRect()
    const distance = Math.abs(elRect.top - containerRect.top - containerRect.height / 2)
    const isNear = distance < containerRect.height * 1.5
    const elCenter = elRect.top + elRect.height / 2
    const containerCenter = containerRect.top + containerRect.height / 2
    const useEnd = elCenter > containerCenter
    el.scrollIntoView({
      behavior: isNear ? "smooth" : "instant",
      block: useEnd ? "end" : "center",
    })
  }, [])
  React.useEffect(() => {
    if (!focusedInboxId) lastScrolledFocusRef.current = null
    else if (lastScrolledFocusRef.current !== focusedInboxId) locateRound(focusedInboxId)
  }, [focusedInboxId, entries, queuedMessages, locateRound])

  return (
    <div ref={rootRef} className="@container/timeline flex min-h-0 min-w-0 flex-1 flex-col bg-background">
      {inboxQuery.isPending && inboxQuery.isFetched && (
        <div role="status" className="px-4 py-2 text-xs text-text-muted">正在重新加载处理记录…</div>
      )}
      {inboxQuery.isFetchNextPageError && (
        <div role="alert" className="bg-warning-soft px-4 py-2 text-xs text-warning">更早的处理记录加载失败，请在列表顶部重试。</div>
      )}
      {inboxQuery.isError && !inboxQuery.isFetchNextPageError && (
        <div role="alert" className="flex items-center justify-between gap-2 bg-warning/10 px-4 py-2 text-xs text-warning">
          <span>{inboxQuery.data ? "处理记录刷新失败，当前显示上次的记录。" : "处理记录加载失败。"}</span>
          <button
            type="button"
            className="shrink-0 underline"
            disabled={inboxQuery.isFetching}
            onClick={() => void inboxQuery.refetch()}
          >
            重新加载处理记录
          </button>
        </div>
      )}
      {/* 对话流区域 */}
      <div ref={scrollRef} onScroll={handleScroll} className="min-h-0 flex-1 overflow-y-auto">
        <div className={compact ? "mx-auto flex w-full max-w-4xl px-3 py-2" : `flex py-4 ${pageFrame}`}>
          {/* 消息内容 */}
          <div className="min-w-0 flex-1 @min-[520px]/timeline:pr-2">
            {loadingTimeline && (
              <div role="status" aria-label="正在加载对话" className="space-y-3">
                {[0, 1, 2].map((i) => (
                  <div key={i} className="h-12 w-2/3 animate-pulse rounded-lg bg-surface-muted" />
                ))}
              </div>
            )}
            {messagesQuery.isError && (
              <EmptyState
                icon={MessageSquare}
                title="历史消息加载失败"
                description={`${messagesQuery.error.message}。若是 DWS 登录态失效，请执行 dws auth login。`}
                copyText={messagesLoadError}
              />
            )}
            {!loadingTimeline && !messagesQuery.isError && entries.length > 0 && syncError && (
              <CopyableError
                copyText={dwsIssueCopyText(syncError)}
                className="mb-3 rounded-md border border-warning/30 bg-warning-soft px-3 py-2 text-xs text-warning"
                contentClassName="flex items-start gap-2"
              >
                <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden />
                <span className="whitespace-pre-wrap break-words">
                  {syncError.hint || syncError.message}
                  {syncError.action ? ` ${syncError.action}` : ""}
                </span>
              </CopyableError>
            )}
            {!loadingTimeline && !messagesQuery.isError && entries.length === 0 && syncError && (
              <EmptyState
                icon={AlertTriangle}
                title="DWS 暂不可用"
                description={`${syncError.hint || syncError.message}${syncError.action ? `。${syncError.action}` : ""}`}
                copyText={dwsIssueCopyText(syncError)}
              />
            )}
            {!loadingTimeline && !messagesQuery.isError && entries.length > 0 && olderWarning && (
              <CopyableError
                copyText={olderSyncError ? dwsIssueCopyText(olderSyncError) : olderWarning}
                className="mb-3 rounded-md border border-warning/30 bg-warning-soft px-3 py-2 text-xs text-warning"
                contentClassName="flex items-start gap-2"
              >
                <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden />
                <span className="whitespace-pre-wrap break-words">{olderWarning}</span>
              </CopyableError>
            )}
            {timelineReady && !inboxQuery.hasNextPage && entries.length === 0 && queuedMessages.length === 0 && !syncError && (
              <EmptyState icon={MessageSquare} title="还没有消息" description="发条消息，开始对话。" />
            )}
            <ol className="min-w-0 space-y-3" aria-label="对话时间线">
              {inboxQuery.hasNextPage && (
                <li className="text-center text-xs text-text-muted">
                  <button
                    type="button"
                    className="px-3 py-2 underline"
                    disabled={inboxQuery.isFetching}
                    onClick={() => void inboxQuery.fetchNextPage({ cancelRefetch: false })}
                  >
                    {inboxQuery.isFetchingNextPage ? "正在加载更早的处理记录…" : "加载更早的处理记录"}
                  </button>
                </li>
              )}
              <div ref={sentinelRef} className="h-1" />
              {loadingMore && (
                <li className="flex items-center justify-center gap-2 py-2 text-xs text-text-muted">
                  <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden />
                  加载更早的消息…
                </li>
              )}
              {entries.map((entry) => {
                const inboxId = entry.kind === "agent" ? entry.item.id
                  : entry.kind === "instruction" || entry.kind === "internal" ? entry.item.id
                  : (entry.kind === "their" || entry.kind === "mine") && entry.annotationItem ? entry.annotationItem.id
                  : undefined
                return (
                <li key={entry.key} data-inbox-id={inboxId} data-round={entry.kind}>
                  {entry.kind === "sending" ? (
                    <div className="space-y-3">
                      <AgentInputBar sender="你" kind="交给 Stand" at={entry.at} content={entry.content}>
                        {entry.images && <ImagePreviews images={entry.images} />}
                      </AgentInputBar>
                      <PendingAgentBubble at={entry.at} />
                    </div>
                  ) : entry.kind === "their" ? (
                    <>
                      <TheirBubble message={entry.message} annotation={entry.annotationItem ? <StatusAnnotation item={entry.annotationItem} /> : undefined} />
                      {renderAfterIncoming?.(entry.message)}
                    </>
                  ) : entry.kind === "mine" ? (
                    <MyBubble content={entry.content} at={entry.time} sender={entry.sender} viaAgent={entry.viaAgent} attachments={entry.message?.attachments} quotedMessage={entry.message?.quoted_message} annotation={entry.annotationItem ? entry.annotationItem.direct ? (
                      <div className="mt-2 max-w-full space-y-2 text-xs text-warning" role="status">
                        <p>直发尚未全部完成，请核对发送记录，勿重复提交整组图片。</p>
                        {entry.annotationItem.action_plan && <ActionPlanPreview plan={entry.annotationItem.action_plan} attempts={entry.annotationItem.action_attempts ?? []} />}
                      </div>
                    ) : <StatusAnnotation item={entry.annotationItem} /> : undefined} />
                  ) : entry.kind === "internal" ? (
                    <InternalMessageCard item={entry.item} onOpenMission={onOpenMission} annotation={!shouldShowAgentBubble(entry.item) ? <StatusAnnotation item={entry.item} /> : undefined} />
                  ) : entry.kind === "instruction" ? (
                    <InstructionBar content={entry.content} sender={entry.sender} at={entry.at} subscriptionId={entry.item.subscription_id} attachments={entry.attachments} />
                  ) : bubbleIdentity && replyDraftAction(entry.item) ? (
                    // 对话页：只有一条回复的轮次用回复气泡，其余轮次用 Stand 处理气泡；完整处理过程都收在里面
                    <DraftBubble item={entry.item} processItem={entry.processItem} onOpenMission={onOpenMission}
                      signature={bubbleIdentity(entry.item)?.signature} agentName={bubbleIdentity(entry.item)?.name}
                      refs={bubbleIdentity(entry.item)?.refs} outboundSignature={bubbleIdentity(entry.item)?.outboundSignature} />
                  ) : bubbleIdentity ? (
                    <RoundBubble item={entry.item} processItem={entry.processItem} onOpenMission={onOpenMission}
                      signature={bubbleIdentity(entry.item)?.signature} agentName={bubbleIdentity(entry.item)?.name}
                      refs={bubbleIdentity(entry.item)?.refs} />
                  ) : (
                    <AgentBubble item={entry.item} processItem={entry.processItem} onOpenMission={onOpenMission}
                      replyContext={replyContext?.itemId === entry.item.id ? replyContext : undefined} />
                  )}
                </li>
                )
              })}
            </ol>
          </div>
          {/* Zero height keeps navigation from adding an empty viewport to short conversations. */}
          <div className="sticky top-1/2 flex h-0 w-0 shrink-0 -translate-x-3 flex-col items-center justify-center self-start opacity-30 transition-opacity duration-200 hover:opacity-100 @min-[520px]/timeline:w-12 @min-[520px]/timeline:translate-x-[10px]">
            {showScrollBottom && (
              <button
                type="button"
                onClick={scrollToBottom}
                className={
                  pendingNew > 0
                    ? "mt-2 flex h-8 items-center gap-1 rounded-full bg-primary px-3 text-xs font-medium text-primary-foreground shadow-md transition-all hover:opacity-90 hover:shadow-lg"
                    : "mt-2 flex h-8 w-8 items-center justify-center rounded-full bg-surface shadow-md transition-all hover:bg-surface-muted hover:shadow-lg"
                }
                title={pendingNew > 0 ? "查看新消息" : "滚动到底部"}
              >
                <ArrowDown className="h-4 w-4" aria-hidden />
                {pendingNew > 0 && <span>{pendingNew} 条新消息</span>}
              </button>
            )}
          </div>
        </div>
      </div>

      {bubbleIdentity && !agentOnly && <ConversationProgress subscriptionId={subscription.id} />}
      {bubbleIdentity && !agentOnly && <ReviewNavigator items={reviewItems} onLocate={locateRound} local={compact} />}
      <UnifiedComposer subscription={subscription} activeItem={activeItem} queuedMessages={queuedMessages} agentOnly={agentOnly} compact={compact} />
    </div>
  )
}
