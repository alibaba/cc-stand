import { openEventStream } from "@/api/transport"
import type { QueryClient } from "@tanstack/react-query"
import { createEventInvalidator } from "./event-invalidation"
import { errorToast } from "@/lib/error-toast"
import { notifyMemoryInitResult } from "@/lib/memory-init-toast"
import { queryKeys, type MemoryInitResult } from "@/api/queries"
import { standKeys } from "@/api/stands"
import { useAppStore } from "@/stores/app-store"
import { showNotification } from "@/lib/notifications"
import type {
  AgentEvent,
  BrowserNotification,
  InboxItem,
  SseEventName,
  Subscription,
} from "@/types/api"

// /api/events 单例连接。SSE 只作为 invalidation trigger：
// 收到事件后重新拉取对应 query，不直接拼局部状态（specs/design.md「SSE」）。

let source: EventSource | null = null
let stopInvalidating: (() => void) | null = null

const INBOX_EVENTS: SseEventName[] = [
  "inbox_created",
  "inbox_updated",
  "proxy_decision",
  "agent_event",
  "reply_draft_ready",
  "reply_sent",
  "inbox_failed",
  "inbox_ignored",
  "user_instruction",
]

function isPausedSubscription(queryClient: QueryClient, subscriptionId?: string): boolean {
  if (!subscriptionId) return false
  const subscriptions = queryClient.getQueryData<Subscription[]>(queryKeys.subscriptions)
  return subscriptions?.some((sub) => sub.id === subscriptionId && sub.enabled === false) ?? false
}

export function startEventStream(queryClient: QueryClient): () => void {
  if (source) return stopEventStream

  const invalidator = createEventInvalidator(queryClient)
  const invalidate = invalidator.invalidate
  // Only timelines opt in. Keep activity, detail and Stand chat queries live,
  // and use the broad fallback for events without a reliable subscription.
  function invalidateInbox(subscriptionId?: string, throttled = false) {
    const scoped = typeof subscriptionId === "string" && subscriptionId.trim() !== ""
    invalidate({
      queryKey: queryKeys.inbox,
      predicate: ({ meta }) => !scoped || !meta?.timelineSubscription || meta.timelineSubscription === subscriptionId,
    }, throttled)
  }
  stopInvalidating = invalidator.stop
  source = openEventStream("/api/events")
  let connectedOnce = false

  source.onopen = () => {
    useAppStore.getState().setSseConnected(true)
    // 首次连接时页面 queries 已在拉取当前快照；只有断线重连才需要
    // 整体刷新，以补偿断线期间可能漏掉的事件。
    if (connectedOnce) {
      invalidate()
    } else {
      connectedOnce = true
    }
  }

  source.onerror = () => {
    useAppStore.getState().setSseConnected(false)
  }

  source.addEventListener("mission_updated", () => { invalidate({queryKey: ["missions"]}) })

  source.addEventListener("subscriptions_changed", () => {
    invalidate({ queryKey: queryKeys.subscriptions })
    invalidate({ queryKey: standKeys.ccList({}) }, true)
  })

  // 知识库树和 CC 变化：Stand 列表带 CC 数，也一起刷新
  source.addEventListener("tree_changed", () => {
    invalidate({ queryKey: standKeys.tree })
    invalidate({ queryKey: standKeys.ccList({}) }, true)
    invalidate({ queryKey: standKeys.stands })
  })
  source.addEventListener("knowledge_proposals_changed", () => {
    invalidate({ queryKey: standKeys.proposals })
  })
  source.addEventListener("cc_trigger_pending", (event) => {
    try {
      const { subscription_id } = JSON.parse((event as MessageEvent).data)
      if (subscription_id) invalidate({ queryKey: standKeys.ccList({ source_ref: subscription_id }) })
    } catch {
      // 下次快照刷新时恢复。
    }
  })
  source.addEventListener("cc_routing", () => {
    invalidate({ queryKey: standKeys.cc }, true)
  })
  source.addEventListener("cc_changed", () => {
    invalidate({ queryKey: standKeys.cc })
    invalidate({ queryKey: standKeys.stands })
  })
  source.addEventListener("plugins_changed", () => {
    invalidate({ queryKey: standKeys.plugins })
  })

  source.addEventListener("config_changed", () => {
    invalidate({ queryKey: queryKeys.config })
    invalidate({ queryKey: queryKeys.subscriptions })
    invalidate({ queryKey: standKeys.ccList({}) }, true)
  })

  // DWS 设备码扫码登录进度：成功后刷新登录态（其它客户端/标签页也能感知）
  source.addEventListener("dws_device_login", (event) => {
    try {
      const payload = JSON.parse((event as MessageEvent).data) as {
        status?: string
      }
      if (payload?.status === "success") {
        invalidate({ queryKey: ["dws", "status"] })
        invalidate({ queryKey: ["auth", "check"] })
      }
    } catch {
      // 忽略解析失败
    }
  })

  // 新消息进入聚合窗（轮次尚未创建）：刷新该订阅的消息流
  source.addEventListener("message_received", (event) => {
    let subscriptionId: string | undefined
    try {
      subscriptionId = JSON.parse((event as MessageEvent).data)?.subscription_id
    } catch {
      // Unknown payloads still refresh all Inbox snapshots.
    }
    invalidateInbox(subscriptionId)
    if (subscriptionId) invalidate({ queryKey: queryKeys.subscriptionMessages(subscriptionId) })
  })

  // 后端增量同步完成：刷新对应订阅的消息流
  source.addEventListener("messages_synced", (event) => {
    try {
      const payload = JSON.parse((event as MessageEvent).data) as {
        subscription_id?: string
      }
      if (payload?.subscription_id) {
        invalidate({
          queryKey: queryKeys.subscriptionMessages(payload.subscription_id),
        })
      }
    } catch {
      // ignore
    }
  })

  for (const name of INBOX_EVENTS) {
    source.addEventListener(name, (event) => {
      let item: Partial<InboxItem & AgentEvent> = {}
      try {
        item = JSON.parse((event as MessageEvent).data) ?? {}
      } catch {
        // Unknown payloads still trigger an immediate snapshot refresh.
      }
      const throttled = name === "agent_event" && (item.type === "text" || item.type === "thinking") &&
        !item.done && !item.error && !item.control && !item.request_id &&
        !item.tool_call_id && !item.tool_name && !item.tool_input && !item.tool_result && !item.tool_status &&
        !item.input_tokens && !item.output_tokens && !item.metadata && !item.raw_tool_input && !item.questions?.length
      invalidateInbox(item.subscription_id, throttled)
      invalidate({ queryKey: queryKeys.blockedInbox }, throttled)
      if (name === "agent_event") {
        invalidate({ queryKey: queryKeys.executionSessions }, throttled)
      }
      if (item.continuation && name !== "agent_event") invalidate({ queryKey: ["continuations"] })
      if (item.subscription_message?.mission_id && name !== "agent_event") invalidate({ queryKey: ["missions"] })
      // Agent output changes the round, not the platform message history.
      if (item.subscription_id && name !== "agent_event") {
        if (name === "inbox_created" || name === "inbox_updated") {
          // 定时任务开始时刷新含下次执行时间的列表，普通消息只刷新本对话的进度。
          const filter = item.timer_due_at && name === "inbox_created" ? {} : { source_ref: item.subscription_id }
          invalidate({ queryKey: standKeys.ccList(filter) }, true)
        }
        invalidate({ queryKey: queryKeys.subscriptionMessages(item.subscription_id) }, throttled)
      }
    })
  }

  source.addEventListener("continuation_changed", () => invalidate({ queryKey: ["continuations"] }))

  source.addEventListener("execution_completed", () => {
    invalidate({ queryKey: queryKeys.inbox })
    invalidate({ queryKey: queryKeys.blockedInbox })
    invalidate({ queryKey: queryKeys.executionSessions })
  })

  // ── Browser Notification triggers ──

  source.addEventListener("agent_event", (event) => {
    try {
      const evt = JSON.parse((event as MessageEvent).data) as AgentEvent
      if (evt.type === "permission_request") {
        const tool = evt.tool_name ?? "unknown"
        showNotification("Agent 需要授权", {
          body: `工具 ${tool} 请求执行权限`,
          tag: `perm-${evt.request_id ?? ""}`,
          force: true,
        })
      }
      if (evt.type === "error") {
        showNotification("Agent 执行出错", {
          body: evt.error ?? evt.content ?? "发生未知错误",
          tag: `agent-error-${evt.request_id ?? Date.now()}`,
          force: true,
        })
      }
    } catch {
      // ignore
    }
  })

  source.addEventListener("inbox_failed", (event) => {
    try {
      const data = JSON.parse((event as MessageEvent).data) as {
        id?: string
        subscription_id?: string
        error?: string
      }
      if (isPausedSubscription(queryClient, data.subscription_id)) return
      showNotification("任务处理失败", {
        body: data.error ?? "处理过程中发生错误",
        tag: `failed-${data.id ?? ""}`,
        force: true,
      })
    } catch {
      // ignore
    }
  })

  source.addEventListener("browser_notification", (event) => {
    try {
      const data = JSON.parse(
        (event as MessageEvent).data,
      ) as BrowserNotification
      if (isPausedSubscription(queryClient, data.subscription_id)) return
      showNotification(data.title, {
        body: data.body,
        tag: data.tag,
        force: true,
      })
    } catch {
      // ignore
    }
  })

  source.addEventListener("memory_init_complete", (event) => {
    try {
      const data = JSON.parse((event as MessageEvent).data) as MemoryInitResult
      if (data.subscription_id) {
        invalidate({ queryKey: queryKeys.agentsMd(data.subscription_id) })
        invalidate({ queryKey: queryKeys.memoryFiles(data.subscription_id) })
        invalidate({ queryKey: queryKeys.dreams(data.subscription_id) })
        invalidate({ queryKey: queryKeys.config })
      }
      notifyMemoryInitResult(data)
    } catch {
      // ignore
    }
  })

  source.addEventListener("memory_init_failed", (event) => {
    try {
      const data = JSON.parse((event as MessageEvent).data) as {
        subscription_id?: string
        error?: string
      }
      errorToast(`记忆初始化失败：${data.error ?? "未知错误"}`)
    } catch {
      // ignore
    }
  })

  return stopEventStream
}

export function stopEventStream() {
  stopInvalidating?.()
  stopInvalidating = null
  source?.close()
  source = null
}
