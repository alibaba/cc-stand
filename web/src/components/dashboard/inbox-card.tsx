import * as React from "react"
import { useNavigate } from "@tanstack/react-router"
import {
  AlertCircle,
  Check,
  ChevronDown,
  ChevronRight,
  CircleSlash,
  ExternalLink,
  Loader2,
  MessageSquare,
  RefreshCw,
  Send,
  Square,
  Users,
  User,
  Sparkles,
} from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import {
  useApproveItem,
  useIgnoreItem,
  useReprocessItem,
  useInterruptItem,
  useSubscriptionMessages,
} from "@/api/queries"
import type { InboxItem, Subscription, DingMessage } from "@/types/api"
import { formatRelativeTime } from "@/lib/time"
import { toMillis, formatTime } from "@/lib/time"
import { isOpenItem, statusTone, statusLabel, SEND_POLICY_OPTIONS } from "@/lib/labels"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import { CountBadge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { CopyableError } from "@/components/ui/copyable-error"
import { SubscriptionName } from "@/components/subscription-name"

interface SubscriptionCardProps {
  subscription: Subscription
  items: InboxItem[]
  autoExpandFirst?: boolean
  temporary?: boolean
}

function SubIcon({ subscription }: { subscription: Subscription }) {
  const isSelf = !!subscription.owner_name
  if (isSelf) return <Sparkles className="h-3.5 w-3.5 text-amber-500" aria-hidden />
  if (subscription.source.type === "group")
    return <Users className="h-3.5 w-3.5 text-text-muted" aria-hidden />
  return <User className="h-3.5 w-3.5 text-text-muted" aria-hidden />
}

function truncate(s: string, max: number): string {
  if (!s) return ""
  const trimmed = s.trim()
  return trimmed.length > max ? trimmed.slice(0, max) + "…" : trimmed
}

function incomingSummary(item: InboxItem): string {
  const msgs = item.messages?.length ? item.messages : item.message?.content ? [item.message] : []
  for (let i = msgs.length - 1; i >= 0; i--) {
    const content = (msgs[i].content || "").trim()
    if (content) return content
  }
  return ""
}

function agentSummary(item: InboxItem): string {
  if (item.decision?.reply_draft || item.reply_draft)
    return (item.decision?.reply_draft || item.reply_draft || "").trim()
  if (item.decision?.reasoning) return item.decision.reasoning.trim()
  if (item.execution_result) return item.execution_result.trim()
  if (item.events) {
    for (let i = item.events.length - 1; i >= 0; i--) {
      const c = item.events[i].content
      if (c) return c.trim()
    }
  }
  return ""
}

const CONTEXT_RADIUS = 3

function ContextMessages({ subscriptionId, triggerMessages }: {
  subscriptionId: string
  triggerMessages: DingMessage[]
}) {
  const { data, isLoading } = useSubscriptionMessages(subscriptionId)
  const scrollRef = React.useRef<HTMLDivElement>(null)
  const highlightRef = React.useRef<HTMLDivElement>(null)

  const triggerIds = React.useMemo(
    () => new Set(triggerMessages.map((m) => m.id || m.open_message_id).filter(Boolean)),
    [triggerMessages],
  )

  const contextSlice = React.useMemo(() => {
    if (!data?.messages?.length) return null
    const msgs = data.messages
    let firstIdx = -1
    for (let i = 0; i < msgs.length; i++) {
      if (triggerIds.has(msgs[i].id) || triggerIds.has(msgs[i].open_message_id)) {
        firstIdx = i
        break
      }
    }
    if (firstIdx === -1) return null
    const start = Math.max(0, firstIdx - CONTEXT_RADIUS)
    const end = Math.min(msgs.length, firstIdx + triggerMessages.length + CONTEXT_RADIUS)
    return { msgs: msgs.slice(start, end), highlightStart: firstIdx - start }
  }, [data, triggerIds, triggerMessages.length])

  React.useEffect(() => {
    if (highlightRef.current && scrollRef.current) {
      highlightRef.current.scrollIntoView({ block: "center", behavior: "instant" })
    }
  }, [contextSlice])

  if (isLoading) {
    return (
      <div className="space-y-1.5 rounded-md bg-surface-muted/60 px-2.5 py-2">
        {triggerMessages.map((msg, i) => (
          <p key={msg.id || i} className="whitespace-pre-wrap break-words text-xs leading-relaxed text-text-secondary">
            {msg.sender && <span className="font-medium text-text-primary">{msg.sender}: </span>}
            {msg.content}
          </p>
        ))}
        <p className="text-[11px] text-text-subtle">加载上下文…</p>
      </div>
    )
  }

  if (!contextSlice) {
    return (
      <div className="space-y-1.5 rounded-md bg-surface-muted/60 px-2.5 py-2">
        {triggerMessages.map((msg, i) => (
          <p key={msg.id || i} className="whitespace-pre-wrap break-words text-xs leading-relaxed text-text-secondary">
            {msg.sender && <span className="font-medium text-text-primary">{msg.sender}: </span>}
            {msg.content}
          </p>
        ))}
      </div>
    )
  }

  const { msgs, highlightStart } = contextSlice
  return (
    <div ref={scrollRef} className="space-y-1 overflow-hidden rounded-md bg-surface-muted/60 px-2.5 py-2">
      {msgs.map((msg, i) => {
        const isHighlight = i >= highlightStart && i < highlightStart + triggerMessages.length
        return (
          <div
            key={msg.id || msg.open_message_id || i}
            ref={isHighlight && i === highlightStart ? highlightRef : undefined}
            className={cn(
              "rounded px-1.5 py-0.5 text-xs leading-relaxed",
              isHighlight
                ? "bg-primary-soft/40 text-text-primary"
                : "text-text-muted",
            )}
          >
            <span className={cn("mr-1.5 text-[10px]", isHighlight ? "font-semibold text-primary" : "text-text-subtle")}>{formatTime(msg.create_time || msg.create_time_unix_milli)}</span>
            {msg.sender && <span className={cn("font-medium", isHighlight ? "text-text-primary" : "text-text-secondary")}>{msg.sender}: </span>}
            <span className="whitespace-pre-wrap break-words">{msg.content}</span>
          </div>
        )
      })}
    </div>
  )
}

interface ItemRowProps {
  item: InboxItem
  defaultExpanded?: boolean
  temporary?: boolean
}

function ItemRow({ item, defaultExpanded = false, temporary = false }: ItemRowProps) {
  const isDraft = item.status === "draft"
  const isFailed = item.status === "failed"
  const isRunning = item.status === "queued" || item.status === "processing"
  const isPending = item.status === "pending_reply"
  const [expanded, setExpanded] = React.useState(defaultExpanded || isDraft)

  const navigate = useNavigate()
  const setFocusedInboxId = useAppStore((s) => s.setFocusedInboxId)
  const approve = useApproveItem()
  const ignore = useIgnoreItem()
  const reprocess = useReprocessItem()
  const interrupt = useInterruptItem()
  const tone = statusTone(item.status)

  const incoming = incomingSummary(item)
  const agent = agentSummary(item)

  return (
    <div className="group border-t border-border first:border-t-0">
      {/* 主行：状态点 + 摘要 + 时间 + 内联快捷操作 */}
      <div className="flex w-full items-start gap-2 px-3 py-2">
        <button
          type="button"
          onClick={() => setExpanded(!expanded)}
          className="flex min-w-0 flex-1 cursor-pointer items-start gap-2 text-left transition-colors"
        >
          <span className={cn("mt-1.5 h-2 w-2 shrink-0 rounded-full", tone.dot)} aria-hidden />
          <div className="min-w-0 flex-1">
            <p className="truncate text-sm text-text-primary">
              {incoming ? truncate(incoming, 80) : statusLabel(item.status)}
            </p>
            {!expanded && agent && (
              <p className="truncate text-xs text-text-muted">
                Agent: {truncate(agent, 60)}
              </p>
            )}
          </div>
        </button>

        {/* 收起态：内联快捷操作 */}
        {!expanded && (
          <div className="flex shrink-0 items-center gap-0.5 opacity-0 transition-opacity group-hover:opacity-100">
            {isDraft && (
              <>
                <button
                  type="button"
                  title="批准发送"
                  onClick={(e) => {
                    e.stopPropagation()
                    approve.mutate(
                      {
                        id: item.id,
                        subscriptionId: item.subscription_id,
                        body: { plan_id: item.action_plan?.plan_id },
                      },
                      {
                        onSuccess: () => toast.success("已发送"),
                        onError: (err) => errorToast(`发送失败：${err.message}`),
                      },
                    )
                  }}
                  className="flex h-5 w-5 items-center justify-center rounded text-success transition-colors hover:bg-success-soft"
                >
                  <Check className="h-3 w-3" />
                </button>
                <button
                  type="button"
                  title="忽略"
                  onClick={(e) => {
                    e.stopPropagation()
                    ignore.mutate(
                      { id: item.id, subscriptionId: item.subscription_id },
                      {
                        onSuccess: () => toast.success("已忽略"),
                        onError: (err) => errorToast(`忽略失败：${err.message}`),
                      },
                    )
                  }}
                  className="flex h-5 w-5 items-center justify-center rounded text-text-muted transition-colors hover:bg-surface-muted"
                >
                  <CircleSlash className="h-3 w-3" />
                </button>
              </>
            )}
            {isFailed && (
              <>
                {!temporary && <button
                  type="button"
                  title="重试"
                  onClick={(e) => {
                    e.stopPropagation()
                    reprocess.mutate(
                      { id: item.id, subscriptionId: item.subscription_id },
                      {
                        onSuccess: () => toast.success("已重新处理"),
                        onError: (err) => errorToast(`重试失败：${err.message}`),
                      },
                    )
                  }}
                  className="flex h-5 w-5 items-center justify-center rounded text-text-muted transition-colors hover:bg-surface-muted"
                >
                  <RefreshCw className="h-3 w-3" />
                </button>}
                <button
                  type="button"
                  title="忽略"
                  onClick={(e) => {
                    e.stopPropagation()
                    ignore.mutate(
                      { id: item.id, subscriptionId: item.subscription_id },
                      {
                        onSuccess: () => toast.success("已忽略"),
                        onError: (err) => errorToast(`忽略失败：${err.message}`),
                      },
                    )
                  }}
                  className="flex h-5 w-5 items-center justify-center rounded text-text-muted transition-colors hover:bg-surface-muted"
                >
                  <CircleSlash className="h-3 w-3" />
                </button>
              </>
            )}
            {isPending && !temporary && (
              <button
                type="button"
                title="回复 Agent"
                onClick={(e) => {
                  e.stopPropagation()
                  setFocusedInboxId(item.id)
                  navigate({
                    to: "/subscriptions/$subscriptionId",
                    params: { subscriptionId: item.subscription_id },
                  })
                }}
                className="flex h-5 w-5 items-center justify-center rounded text-primary transition-colors hover:bg-primary-soft"
              >
                <MessageSquare className="h-3 w-3" />
              </button>
            )}
          </div>
        )}

        <div className="flex shrink-0 items-center gap-1.5">
          {isRunning && <Loader2 className="h-3 w-3 animate-spin text-primary" aria-hidden />}
          <time className="text-[11px] text-text-subtle">{formatRelativeTime(item.updated_at)}</time>
          <button
            type="button"
            onClick={() => setExpanded(!expanded)}
            className="flex h-4 w-4 items-center justify-center rounded text-text-subtle transition-colors hover:text-text-primary"
          >
            {expanded ? (
              <ChevronDown className="h-3 w-3" />
            ) : (
              <ChevronRight className="h-3 w-3" />
            )}
          </button>
        </div>
      </div>

      {/* 展开区：可滚动的完整上下文 + 操作按钮 */}
      {expanded && (
        <div className="space-y-2 px-3 pb-2.5">
          <div className="max-h-48 space-y-2 overflow-y-auto overscroll-contain">
            {!temporary && item.messages && item.messages.length > 0 && (
              <ContextMessages
                subscriptionId={item.subscription_id}
                triggerMessages={item.messages}
              />
            )}

            {agent && (
              <div className="rounded-md border border-primary/20 bg-primary-soft/30 px-2.5 py-2">
                <p className="whitespace-pre-wrap break-words text-xs leading-relaxed text-text-secondary">
                  <span className="font-medium text-primary">Agent: </span>
                  {agent}
                </p>
              </div>
            )}
          </div>

          {isFailed && item.error && (
            <CopyableError
              copyText={item.error}
              className="rounded-md bg-destructive-soft/50 px-2.5 py-2"
              contentClassName="flex items-start gap-1.5"
            >
              <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0 text-destructive" aria-hidden />
              <p className="whitespace-pre-wrap break-words text-xs text-destructive">{truncate(item.error, 200)}</p>
            </CopyableError>
          )}

          <div className="flex items-center gap-1.5">
            {isDraft && (
              <>
                <Button
                  size="sm"
                  loading={approve.isPending}
                  onClick={(e) => {
                    e.stopPropagation()
                    approve.mutate(
                      {
                        id: item.id,
                        subscriptionId: item.subscription_id,
                        body: { plan_id: item.action_plan?.plan_id },
                      },
                      {
                        onSuccess: () => toast.success("已发送"),
                        onError: (err) => errorToast(`发送失败：${err.message}`),
                      },
                    )
                  }}
                >
                  <Send className="h-3 w-3" aria-hidden />
                  批准
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  loading={ignore.isPending}
                  onClick={(e) => {
                    e.stopPropagation()
                    ignore.mutate(
                      { id: item.id, subscriptionId: item.subscription_id },
                      {
                        onSuccess: () => toast.success("已忽略"),
                        onError: (err) => errorToast(`忽略失败：${err.message}`),
                      },
                    )
                  }}
                >
                  <CircleSlash className="h-3 w-3" aria-hidden />
                  忽略
                </Button>
              </>
            )}
            {isFailed && (
              <>
                {!temporary && <Button
                  size="sm"
                  variant="secondary"
                  loading={reprocess.isPending}
                  onClick={(e) => {
                    e.stopPropagation()
                    reprocess.mutate(
                      { id: item.id, subscriptionId: item.subscription_id },
                      {
                        onSuccess: () => toast.success("已重新处理"),
                        onError: (err) => errorToast(`重试失败：${err.message}`),
                      },
                    )
                  }}
                >
                  <RefreshCw className="h-3 w-3" aria-hidden />
                  重试
                </Button>}
                <Button
                  size="sm"
                  variant="ghost"
                  loading={ignore.isPending}
                  onClick={(e) => {
                    e.stopPropagation()
                    ignore.mutate(
                      { id: item.id, subscriptionId: item.subscription_id },
                      {
                        onSuccess: () => toast.success("已忽略"),
                        onError: (err) => errorToast(`忽略失败：${err.message}`),
                      },
                    )
                  }}
                >
                  <CircleSlash className="h-3 w-3" aria-hidden />
                  忽略
                </Button>
              </>
            )}
            {isRunning && !temporary && (
              <Button
                size="sm"
                variant="destructive"
                loading={interrupt.isPending}
                onClick={(e) => {
                  e.stopPropagation()
                  interrupt.mutate(
                    { id: item.id, subscriptionId: item.subscription_id },
                    {
                      onSuccess: () => toast.success("已中断"),
                      onError: (err) => errorToast(`中断失败：${err.message}`),
                    },
                  )
                }}
              >
                <Square className="h-3 w-3" aria-hidden />
                中断
              </Button>
            )}
            {isPending && !temporary && (
              <Button
                size="sm"
                onClick={(e) => {
                  e.stopPropagation()
                  setFocusedInboxId(item.id)
                  navigate({
                    to: "/subscriptions/$subscriptionId",
                    params: { subscriptionId: item.subscription_id },
                  })
                }}
              >
                <MessageSquare className="h-3 w-3" aria-hidden />
                回复
              </Button>
            )}

            {!temporary && <Button
              size="sm"
              variant="ghost"
              className="ml-auto"
              onClick={(e) => {
                e.stopPropagation()
                setFocusedInboxId(item.id)
                navigate({
                  to: "/subscriptions/$subscriptionId",
                  params: { subscriptionId: item.subscription_id },
                })
              }}
            >
              <ExternalLink className="h-3 w-3" aria-hidden />
              上下文
            </Button>}
          </div>
        </div>
      )}
    </div>
  )
}

export function SubscriptionCard({ subscription, items, autoExpandFirst, temporary = false }: SubscriptionCardProps) {
  const navigate = useNavigate()
  const approve = useApproveItem()
  const ignore = useIgnoreItem()

  const draftItems = items.filter((i) => i.status === "draft")
  const openItems = items.filter(isOpenItem)
  const hasDrafts = draftItems.length > 1

  const sorted = React.useMemo(
    () => [...items].sort((a, b) => toMillis(b.updated_at) - toMillis(a.updated_at)),
    [items],
  )

  return (
    <div className="min-w-0 overflow-hidden rounded-lg border border-border bg-surface shadow-sm">
      {/* 先展示会话归属，再展示需要处理的事项。 */}
      <div className="flex min-h-11 items-center gap-2 border-b border-border bg-surface px-3 py-2.5">
        <button
          type="button"
          disabled={temporary}
          onClick={() =>
            navigate({
              to: "/subscriptions/$subscriptionId",
              params: { subscriptionId: subscription.id },
            })
          }
          className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 text-left transition-colors hover:opacity-80 disabled:cursor-default disabled:hover:opacity-100"
        >
          <SubIcon subscription={subscription} />
          <SubscriptionName
            as="span"
            name={subscription.name || subscription.source.target}
            className="min-w-0 text-sm font-medium text-text-primary"
          />
          <CountBadge count={openItems.length} />
          {temporary && <span className="shrink-0 text-[11px] font-normal text-text-muted">临时对话</span>}
        </button>

        {!hasDrafts && <span className="shrink-0 text-[11px] text-text-muted">{SEND_POLICY_OPTIONS.find((option) => option.value === subscription.send_policy)?.label}</span>}

        {hasDrafts && (
          <div className="flex shrink-0 items-center gap-1">
            <button
              type="button"
              title={`批准全部 ${draftItems.length} 条`}
              onClick={() => {
                for (const item of draftItems) {
                  approve.mutate({
                    id: item.id,
                    subscriptionId: item.subscription_id,
                    body: { plan_id: item.action_plan?.plan_id },
                  })
                }
                toast.success(`已批准 ${draftItems.length} 条`)
              }}
              className="flex h-6 items-center gap-0.5 rounded px-1.5 text-[11px] text-success transition-colors hover:bg-success-soft"
            >
              <Check className="h-3 w-3" />
              全部批准
            </button>
            <button
              type="button"
              title={`忽略全部 ${draftItems.length} 条`}
              onClick={() => {
                for (const item of draftItems) {
                  ignore.mutate({ id: item.id, subscriptionId: item.subscription_id })
                }
                toast.success(`已忽略 ${draftItems.length} 条`)
              }}
              className="flex h-6 items-center gap-0.5 rounded px-1.5 text-[11px] text-text-muted transition-colors hover:bg-surface-muted"
            >
              <CircleSlash className="h-3 w-3" />
              全部忽略
            </button>
          </div>
        )}
      </div>

      {temporary && (
        <div className="space-y-0.5 border-b border-border px-3 py-2 text-xs text-text-secondary">
          <p className="break-all">联系人：{subscription.source.target_open_id || subscription.source.target}</p>
          <p className="break-all">组织：{subscription.source.profile || "主组织"}</p>
        </div>
      )}

      {/* Item 行列表：最新在顶，最旧在底（从下到上从老到新） */}
      <div>
        {sorted.map((item, i) => (
          <ItemRow
            key={item.id}
            item={item}
            temporary={temporary}
            defaultExpanded={autoExpandFirst && i === 0}
          />
        ))}
      </div>

    </div>
  )
}
