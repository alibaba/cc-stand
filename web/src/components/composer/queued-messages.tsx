import { useState } from "react"
import { CornerDownRight, ListEnd } from "lucide-react"
import { toast } from "sonner"
import { useSteerQueuedInstruction } from "@/api/queries"
import { errorToast } from "@/lib/error-toast"
import type { DingAttachment, InboxItem } from "@/types/api"
import { ImageAttachments } from "@/components/timeline/message-bubble"
import { ImagePreviews } from "./image-previews"
import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

export interface QueuedAgentMessage {
  key: string
  content: string
  at: number
  /** 尚未收到受理结果的消息没有可操作的轮次 ID。 */
  item?: InboxItem
  targetId?: string
  standName?: string
  attachments?: DingAttachment[]
  images?: File[]
}

function QueuedMessage({ message }: { message: QueuedAgentMessage }) {
  const steer = useSteerQueuedInstruction()
  const [expanded, setExpanded] = useState(false)
  const { item, targetId } = message
  return (
    <li data-inbox-id={item?.id} className="flex flex-wrap items-start gap-2 px-3">
      <ListEnd className="mt-3.5 h-4 w-4 shrink-0 text-text-muted" aria-hidden />
      <button
        type="button" aria-expanded={expanded}
        title={expanded ? "收起消息" : "展开查看完整消息"}
        onClick={() => setExpanded((value) => !value)}
        className={`min-h-11 min-w-0 flex-1 rounded-md py-2.5 text-left text-sm leading-6 text-text-primary transition-colors hover:text-text-secondary active:bg-surface-muted ${expanded ? "whitespace-pre-wrap break-words [overflow-wrap:anywhere]" : "truncate"}`}
      >
        {message.standName && <span className="mr-2 text-primary">@{message.standName}</span>}
        {message.content || "图片"}
        {(message.attachments?.length || message.images?.length) ? <span className="ml-2 text-xs text-text-muted">[{message.attachments?.length || message.images?.length} 张图片]</span> : null}
      </button>
      {!item ? (
        <span role="status" className="shrink-0 py-3.5 text-xs text-text-muted">正在加入队列…</span>
      ) : targetId && targetId !== item.id ? (
        <Tooltip delayDuration={800}>
          <TooltipTrigger asChild>
            <Button
              size="sm" variant="ghost"
              className="h-11 shrink-0 gap-1.5 rounded-lg px-2 text-text-muted active:bg-surface-muted"
              loading={steer.isPending}
              onClick={() => steer.mutate({ id: item.id, subscriptionId: item.subscription_id, body: { target_id: targetId } }, {
                onSuccess: () => toast.success("已加入当前轮次"),
                onError: (err) => errorToast(`干预失败：${err.message}`),
              })}
            >
              {!steer.isPending && <CornerDownRight className="h-3.5 w-3.5" aria-hidden />}
              调整方向
            </Button>
          </TooltipTrigger>
          <TooltipContent>立即将这条消息加入{message.standName ? ` ${message.standName} 的` : ""}当前轮次</TooltipContent>
        </Tooltip>
      ) : null}
      {expanded && <div className="min-w-0 basis-full pb-2 pl-6">
        <ImageAttachments images={(message.attachments ?? []).filter((att) => att.kind === "image" && att.local_path)} />
        {message.images && <ImagePreviews images={message.images} />}
      </div>}
    </li>
  )
}

/** 固定在输入框上方；排队消息进入当前轮次或开始执行后由时间线接管。 */
export function QueuedMessages({ messages }: { messages: QueuedAgentMessage[] }) {
  if (messages.length === 0) return null
  return (
    <section aria-label="待处理消息" className="mx-3 -mb-4 overflow-hidden rounded-t-2xl border border-border bg-surface-muted/30 pb-4 pt-1">
      <span className="sr-only">排队中，共 {messages.length} 条消息</span>
      <ol aria-label="排队消息" className="max-h-[min(30dvh,200px)] overflow-y-auto overscroll-contain">
        {messages.map((message) => <QueuedMessage key={message.key} message={message} />)}
      </ol>
    </section>
  )
}
