import * as React from "react"
import { Link } from "@tanstack/react-router"
import {
  Activity,
  AlertCircle,
  BookmarkPlus,
  Bot,
  Check,
  ChevronDown,
  ChevronRight,
  CircleSlash,
  CornerDownRight,
  Loader2,
  RotateCcw,
} from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { useReprocessItem } from "@/api/queries"
import { api } from "@/api/client"
import type { DingAttachment, DingMessage, InboxItem, QuotedMessage, Subscription } from "@/types/api"
import { sessionKeyOfItem } from "@/lib/sessions"
import { formatTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import { CopyButton } from "@/components/ui/copy-button"
import { CopyableError } from "@/components/ui/copyable-error"
import { AgentInputBar } from "./agent-input-bar"
import { ImageLightbox } from "@/components/ui/image-lightbox"

/**
 * 时间线只有气泡一种视觉语言（D2）：
 * - 对方气泡：左、白底
 * - 我的气泡：右、浅蓝实心（Agent 代发带机器人角标）
 * - 状态附注：挂在对方气泡下的一行小字（无产出物的决策）
 */

/** 对方气泡，可携带状态附注 */
export function TheirBubble({
  message,
  annotation,
}: {
  message: DingMessage
  annotation?: React.ReactNode
}) {
  const time = formatTime(
    message.create_time_unix_milli && message.create_time_unix_milli > 0
      ? message.create_time_unix_milli
      : message.create_time,
  )
  const images = imageAttachments(message.attachments)
  const body = stripImageMarkers(message.content)
  const content = body.trim()
  return (
    <div data-message-id={message.id} className="flex w-fit max-w-full flex-col items-start">
      <div className="mb-0.5 flex items-center gap-2 px-1 text-[11px] text-text-subtle">
        {message.sender ? (
          <span className="font-medium text-text-muted">{message.sender}</span>
        ) : null}
        {time ? <time>{time}</time> : null}
        <CopyButton text={body} className="-my-1" />
      </div>
      <div className="max-w-[78%] whitespace-pre-wrap break-words rounded-lg border border-border bg-surface px-3 py-2 text-sm leading-relaxed text-text-primary">
        {message.quoted_message ? <QuotedBlock quote={message.quoted_message} /> : null}
        {content ? <div>{content}</div> : null}
        <ImageAttachments images={images} />
      </div>
      {annotation}
    </div>
  )
}

function imageAttachments(attachments?: DingAttachment[]): DingAttachment[] {
  return (attachments ?? []).filter((att) => att.kind === "image" && att.local_path)
}

function attachmentURL(path: string): string {
  return `/api/attachments?path=${encodeURIComponent(path)}`
}

const imageMarkerPattern = /\[图片消息\]\(mediaId=[^)]+\)/g

function stripImageMarkers(content: string): string {
  return content.replace(imageMarkerPattern, "")
}

function QuotedBlock({ quote }: { quote: QuotedMessage }) {
  const text = quote.content
    ? quote.content.length > 120
      ? quote.content.slice(0, 120) + "…"
      : quote.content
    : "原文未展示"
  return (
    <div className="mb-1.5 border-l-2 border-border-strong pl-2 text-xs leading-relaxed text-text-muted">
      {quote.sender ? (
        <span className="mr-1 font-medium text-text-subtle">{quote.sender}</span>
      ) : null}
      <span className={quote.content ? undefined : "italic"}>{text}</span>
    </div>
  )
}

export function ImageAttachments({ images }: { images: DingAttachment[] }) {
  const [lightboxSrc, setLightboxSrc] = React.useState<string | null>(null)

  if (images.length === 0) return null
  return (
    <>
      <div className="mt-2 grid gap-2">
        {images.map((att, i) => (
          <button
            key={`${att.local_path}-${i}`}
            type="button"
            onClick={() => setLightboxSrc(attachmentURL(att.local_path!))}
            className="block cursor-zoom-in overflow-hidden rounded-md border border-border bg-background"
          >
            <img
              src={attachmentURL(att.local_path!)}
              alt={att.file_name || `图片 ${i + 1}`}
              className="max-h-72 max-w-full object-contain"
              loading="eager"
              decoding="async"
            />
          </button>
        ))}
      </div>
      {lightboxSrc && (
        <ImageLightbox src={lightboxSrc} onClose={() => setLightboxSrc(null)} />
      )}
    </>
  )
}

/** 我的气泡：真实发出的消息。viaAgent = Agent 代发（机器人角标）。 */
export function MyBubble({
  content,
  at,
  sender,
  viaAgent,
  pending,
  attachments,
  quotedMessage,
  annotation,
}: {
  content: string
  at?: string | number
  /** 发送者名称（「你」或订阅名） */
  sender?: string
  viaAgent?: boolean
  pending?: boolean
  attachments?: DingAttachment[]
  quotedMessage?: QuotedMessage
  annotation?: React.ReactNode
}) {
  const images = imageAttachments(attachments)
  const body = stripImageMarkers(content)
  const displayContent = body.trim()
  return (
    <div className="flex flex-col items-end">
      <div className="mb-0.5 flex items-center gap-1.5 px-1 text-[11px] text-text-subtle">
        <CopyButton text={body} className="-my-1" />
        {sender ? (
          <span className="font-medium text-text-muted">{sender}</span>
        ) : null}
        {viaAgent ? (
          <span className="flex items-center gap-0.5 text-primary" title="由 Agent 代发">
            <Bot className="h-3 w-3" aria-hidden />
          </span>
        ) : null}
        {pending ? (
          <span className="text-warning">发送中…</span>
        ) : formatTime(at) ? (
          <time>{formatTime(at)}</time>
        ) : null}
      </div>
      <div
        className={cn(
          "max-w-[78%] whitespace-pre-wrap break-words rounded-lg bg-primary-soft px-3 py-2 text-sm leading-relaxed text-text-primary",
          pending && "opacity-60",
        )}
      >
        {quotedMessage ? <QuotedBlock quote={quotedMessage} /> : null}
        {displayContent ? <div>{displayContent}</div> : null}
        <ImageAttachments images={images} />
      </div>
      {annotation}
    </div>
  )
}

/** 主动发起标记：右侧虚线气泡，表示我让 Agent 主动处理的输入 */
export function ProactiveBubble({ content, at }: { content: string; at?: string }) {
  return (
    <div className="flex flex-col items-end">
      <div className="mb-0.5 flex items-center gap-1.5 px-1 text-[11px] text-text-subtle">
        <CopyButton text={content} className="-my-1" />
        主动发起 · {formatTime(at)}
      </div>
      <div className="max-w-[78%] whitespace-pre-wrap break-words rounded-lg border border-dashed border-border-strong bg-surface px-3 py-2 text-sm leading-relaxed text-text-secondary">
        {content}
      </div>
    </div>
  )
}

/**
 * 状态附注（D3）：无需回复 / 执行中 / 失败 / 已并入新轮次。
 * 不是时间线条目，是对方气泡上的一行小字。
 */
export function StatusAnnotation({ item }: { item: InboxItem }) {
  const [expanded, setExpanded] = React.useState(false)
  const reprocess = useReprocessItem()

  switch (item.status) {
    case "queued":
    case "processing":
      return (
        <span className="mt-1 flex items-center gap-1.5 px-1 text-xs text-primary">
          <Loader2 className="h-3 w-3 animate-spin" aria-hidden />
          处理中
        </span>
      )
    case "ignored":
      return (
        <div className="mt-1 px-1">
          <button
            type="button"
            onClick={() => setExpanded((v) => !v)}
            className="flex cursor-pointer items-center gap-1 text-xs text-text-subtle transition-colors hover:text-text-muted"
            aria-expanded={expanded}
          >
            <CircleSlash className="h-3 w-3" aria-hidden />
            无需回复
            {item.decision?.reasoning &&
              (expanded ? (
                <ChevronDown className="h-3 w-3" aria-hidden />
              ) : (
                <ChevronRight className="h-3 w-3" aria-hidden />
              ))}
          </button>
          {expanded && item.decision?.reasoning && (
            <p className="mt-0.5 max-w-md text-xs text-text-muted">
              {item.decision.reasoning}
            </p>
          )}
        </div>
      )
    case "superseded":
      return (
        <span className="mt-1 flex items-center gap-1 px-1 text-xs text-text-subtle">
          <CornerDownRight className="h-3 w-3" aria-hidden />
          已并入新轮次
        </span>
      )
    case "failed":
      return (
        <CopyableError
          copyText={item.error || "处理失败"}
          className="mt-1 px-1 text-xs"
          contentClassName="flex flex-wrap items-center gap-2"
        >
          <span className="flex items-center gap-1 text-destructive">
            <AlertCircle className="h-3 w-3" aria-hidden />
            {item.error || "处理失败"}
          </span>
          <button
            type="button"
            disabled={reprocess.isPending}
            onClick={() =>
              reprocess.mutate(
                { id: item.id, subscriptionId: item.subscription_id },
                {
                  onSuccess: () => toast.success("已重新进入处理队列"),
                  onError: (err) => errorToast(`重跑失败：${err.message}`),
                },
              )
            }
            className="flex cursor-pointer items-center gap-1 text-text-muted transition-colors hover:text-text-primary disabled:opacity-50"
          >
            <RotateCcw className="h-3 w-3" aria-hidden />
            重跑
          </button>
          <Link
            to="/runtime/$sessionKey"
            params={{ sessionKey: sessionKeyOfItem(item) }}
            className="flex items-center gap-1 text-text-muted transition-colors hover:text-text-primary"
          >
            <Activity className="h-3 w-3" aria-hidden />
            调试
          </Link>
        </CopyableError>
      )
    default:
      return null
  }
}

/** 操作者引导与订阅内部消息共用横向输入条，来源仍分别标明。 */
export function InstructionBar({
  content,
  sender,
  at,
  subscriptionId,
  attachments,
}: {
  content: string
  sender: string
  at?: string | number
  subscriptionId?: string
  attachments?: DingAttachment[]
}) {
  const [expanded, setExpanded] = React.useState(false)
  const [saving, setSaving] = React.useState(false)
  const [saved, setSaved] = React.useState(false)

  const saveAsRule = async (target: "reply_rules" | "execution_rules") => {
    if (!subscriptionId) return
    setSaving(true)
    try {
      const sub = await api.get<Subscription>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}`,
      )
      const existing = sub[target] || ""
      const next = existing ? existing.replace(/\n*$/, "\n") + content : content
      await api.put<Subscription>(
        `/api/subscriptions/${encodeURIComponent(subscriptionId)}`,
        { ...sub, [target]: next },
      )
      setSaved(true)
      setTimeout(() => setSaved(false), 3000)
      toast.success(
        `已追加到${target === "reply_rules" ? "回复规则" : "执行规则"}`,
      )
    } catch (err) {
      errorToast(`保存失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setSaving(false)
    }
  }

  return (
    <AgentInputBar
      sender={sender}
      kind="给 Agent"
      at={at}
      content={content}
      children={<ImageAttachments images={imageAttachments(attachments)} />}
      action={subscriptionId && content.trim() && (
        <button
          type="button"
          onClick={() => setExpanded(!expanded)}
          className="inline-flex items-center gap-0.5 rounded text-text-muted hover:text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/30"
          aria-expanded={expanded}
        >
          <BookmarkPlus className="h-3 w-3" aria-hidden />
          存为规则
        </button>
      )}
      footer={expanded && subscriptionId && (
        <div className="mt-1 flex flex-wrap items-center gap-3 px-4 text-[11px] text-text-muted">
          {saved ? (
            <span className="flex items-center gap-0.5 text-success"><Check className="h-3 w-3" aria-hidden />已保存</span>
          ) : (
            <>
              <button type="button" disabled={saving} onClick={() => saveAsRule("reply_rules")} className="rounded hover:text-primary hover:underline disabled:opacity-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/30">存为回复规则</button>
              <button type="button" disabled={saving} onClick={() => saveAsRule("execution_rules")} className="rounded hover:text-primary hover:underline disabled:opacity-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/30">存为执行规则</button>
            </>
          )}
        </div>
      )}
    />
  )
}
