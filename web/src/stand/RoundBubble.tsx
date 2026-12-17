import type { ReactNode } from "react"
import { ChevronRight, Loader2, RotateCcw } from "lucide-react"
import { toast } from "sonner"
import { useReprocessItem } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { errorToast } from "@/lib/error-toast"
import { AgentBubble } from "@/components/timeline/agent-bubble"
import { AgentMarkdown } from "@/components/ui/agent-markdown"
import { extractReplyContent, statusLabel } from "@/lib/labels"
import { formatTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import type { InboxItem } from "@/types/api"
import type { BubbleRef } from "./DraftBubble"

/** 要你在处理过程里动手的轮次（批准几个动作、重试没发出去的动作）：默认展开 */
const needsYou = (item: InboxItem) => item.status === "draft" || (item.status === "failed" && Boolean(item.action_plan))

// 对话页里，回复草稿以外的每一轮也用同一种气泡：Stand 名 · 时间，它说了什么，参考（折叠的列表），
// 右下角是这一轮的结果。完整的处理过程收在「处理过程」里；没处理完的直接给「重跑」，要你批准几个动作或重试外发的默认展开。
// 设置里打开「展开全部处理过程」时不用它，直接显示完整的那种。
export function RoundBubble({ item, processItem, signature, agentName, refs = [], onOpenMission }: {
  item: InboxItem
  processItem?: InboxItem
  signature?: ReactNode
  agentName?: string
  refs?: BubbleRef[]
  onOpenMission?: (id: string) => void
}) {
  const reprocess = useReprocessItem()
  const working = item.status === "queued" || item.status === "processing"
  const failed = item.status === "failed"
  const reasoning = item.decision?.reasoning
  const text = failed ? item.error || "这一轮没有处理完。" : extractReplyContent(item) || reasoning || ""
  const notes = [reasoning].filter((line): line is string => Boolean(line) && line !== text)

  return (
    <article aria-label="Stand 处理气泡" className="ml-auto w-full max-w-xl space-y-1.5">
      <header className="flex items-center justify-end gap-2 text-xs text-text-muted">
        {signature}
        <time dateTime={item.updated_at} className="tabular-nums">{formatTime(item.updated_at)}</time>
      </header>
      <div className={cn("space-y-2 rounded-2xl rounded-tr-md border px-4 py-3",
        failed ? "border-destructive/30 bg-surface" : "border-border/60 bg-surface-muted/40")}>
        {working ? (
          <p role="status" className="flex items-center gap-1.5 text-sm text-text-muted">
            <Loader2 className="size-3.5 animate-spin" aria-hidden />{text || "正在处理…"}
          </p>
        ) : text ? (
          <div className={cn("text-sm", failed && "text-destructive")}><AgentMarkdown content={text} itemId={item.id} /></div>
        ) : null}
        <div className="flex items-start gap-1">
          {(notes.length > 0 || refs.length > 0) && (
            <details className="group min-w-0 flex-1 text-xs text-text-muted">
              <summary className="flex w-fit cursor-pointer list-none items-center gap-1 hover:text-text-primary [&::-webkit-details-marker]:hidden">
                <ChevronRight className="size-3 transition-transform group-open:rotate-90" aria-hidden />参考
              </summary>
              <ul className="mt-1.5 list-disc space-y-1 pl-8">
                {notes.map((line, index) => <li key={index} className="whitespace-pre-wrap break-words">{line}</li>)}
                {refs.map(ref => (
                  <li key={ref.label}>
                    <button type="button" className="text-primary hover:underline" onClick={ref.open}>{ref.label} ›</button>
                  </li>
                ))}
              </ul>
            </details>
          )}
          <span className={cn("ml-auto shrink-0 text-xs", failed ? "text-destructive" : item.status === "draft" ? "text-primary" : "text-text-muted")}>
            {item.status === "draft" ? "待你处理" : statusLabel(item.status)}
          </span>
          {failed && !item.action_plan && (
            <Button size="sm" className="-my-1 ml-1 h-7 shrink-0" loading={reprocess.isPending}
              onClick={() => reprocess.mutate({ id: item.id, subscriptionId: item.subscription_id }, {
                onSuccess: () => toast.success("已重新进入处理队列"),
                onError: (error) => errorToast(`重跑失败：${error.message}`),
              })}>
              <RotateCcw className="size-3" aria-hidden />重跑
            </Button>
          )}
        </div>
        <details open={needsYou(item) || undefined} className="group text-xs text-text-muted">
          <summary className="flex w-fit cursor-pointer list-none items-center gap-1 hover:text-text-primary [&::-webkit-details-marker]:hidden">
            <ChevronRight className="size-3 transition-transform group-open:rotate-90" aria-hidden />处理过程
          </summary>
          <div className="mt-2">
            <AgentBubble item={item} processItem={processItem} onOpenMission={onOpenMission} signature={signature} agentName={agentName} />
          </div>
        </details>
      </div>
    </article>
  )
}
