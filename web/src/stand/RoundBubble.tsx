import { useState, type ReactNode } from "react"
import { ChevronRight, Loader2, PencilLine, RotateCcw, Send, Square } from "lucide-react"
import { toast } from "sonner"
import { useIgnoreItem, useInterruptItem, useReplyItem, useReprocessItem } from "@/api/queries"
import { AgentBubble, ProcessTrace } from "@/components/timeline/agent-bubble"
import { RecoveryConfirmation } from "@/components/timeline/recovery-confirmation"
import { AgentMarkdown } from "@/components/ui/agent-markdown"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { errorToast } from "@/lib/error-toast"
import { extractReplyContent, statusLabel } from "@/lib/labels"
import { formatTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import type { InboxItem } from "@/types/api"
import { replyDraftAction, type BubbleRef } from "./DraftBubble"
import { DistillDraftButton, KnowledgeBasis, RoundProposals } from "./KnowledgeReview"
import { useProcessView } from "./stands"
import { ReviewBadge } from "./ReviewBadge"
import { canDismiss, reviewState } from "./review"

/** 行动方案里有几个动作（或外发没成功）：批准、重试、撤回这些在完整的处理记录里做 */
export const hasPlanControls = (item: InboxItem) => Boolean(item.action_plan) && !replyDraftAction(item)

/** 气泡里收着的「处理过程」：外观里选了展开、或要你在里面动手时默认展开 */
export function ProcessFold({ item, processItem, onOpenMission, open, children, label = "处理过程" }: {
  item: InboxItem
  processItem?: InboxItem
  onOpenMission?: (id: string) => void
  open?: boolean
  children?: ReactNode
  label?: string
}) {
  const expanded = useProcessView((state) => state.expanded)
  return (
    <details open={expanded || open || undefined} className="group text-xs text-text-muted">
      <summary className="flex w-fit cursor-pointer list-none items-center gap-1 hover:text-text-primary [&::-webkit-details-marker]:hidden">
        <ChevronRight className="size-3 transition-transform group-open:rotate-90" aria-hidden />{label}
      </summary>
      <div className="mt-2 border-l border-border/70 pl-2">
        {children ?? <ProcessTrace item={item} processItem={processItem} onOpenMission={onOpenMission} />}
      </div>
    </details>
  )
}

/** 参考：一条一行列出来——它的理由、依据，然后是草稿不对时该去调整的地方 */
export function References({ notes, refs }: { notes: string[]; refs: BubbleRef[] }) {
  if (!notes.length && !refs.length) return null
  return (
    <details className="group min-w-14 flex-1 text-xs text-text-muted open:basis-full">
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
  )
}

// 回复草稿以外的每一轮都用这种气泡：Stand 名 · 时间，它说了什么，参考，右下角是这一轮的结果和能做的事
// （处理中可以中断、没处理完可以重跑、对你说的可以改了发给对方）。完整的处理过程收在「处理过程」里；
// 行动方案里有几个动作或外发没成功的，批准、重试在里面的完整处理记录里做，默认展开。
// 对话页里靠右；和 Stand 的对话里它是对方，靠左，也不能把话发给对方。
export function RoundBubble({ item, processItem, signature, agentName, refs = [], onOpenMission, align = "right", bare = false }: {
  item: InboxItem
  /** 不显示头像和名字，只留时间（浮窗里，标题已经说明是谁） */
  bare?: boolean
  processItem?: InboxItem
  signature?: ReactNode
  agentName?: string
  refs?: BubbleRef[]
  onOpenMission?: (id: string) => void
  align?: "left" | "right"
}) {
  const reprocess = useReprocessItem()
  const ignore = useIgnoreItem()
  const state = reviewState(item)
  const interrupt = useInterruptItem()
  const reply = useReplyItem()
  const [editing, setEditing] = useState(false)
  const [confirmRetry, setConfirmRetry] = useState(false)
  const [draft, setDraft] = useState("")
  const working = item.status === "queued" || item.status === "processing"
  const failed = item.status === "failed"
  const toYou = item.status === "pending_reply"
  const planControls = hasPlanControls(item)
  const reasoning = item.decision?.reasoning
  const text = failed ? item.error || "这一轮没有处理完。" : extractReplyContent(item) || reasoning || ""
  const notes = [reasoning].filter((line): line is string => Boolean(line) && line !== text)
  const vars = { id: item.id, subscriptionId: item.subscription_id }
  const canSendOn = align === "right" && toYou && Boolean(text)
  const done = (label: string) => ({ onError: (error: Error) => errorToast(`${label}失败：${error.message}`) })

  if (item.status === "superseded" && !text && !planControls && !refs.length) {
    const trace = processItem ?? item
    if (!trace.events?.length && !trace.instructions?.length) return null
    return (
      <div className={cn("max-w-xl", align === "right" ? "ml-auto" : "mr-auto")}>
        <ProcessFold item={item} processItem={processItem} onOpenMission={onOpenMission} label={statusLabel(item.status)} />
      </div>
    )
  }

  return (
    <article aria-label="Stand 处理气泡" className={cn("w-full max-w-xl space-y-1.5", align === "right" ? "ml-auto" : "mr-auto")}>
      <header className={cn("flex items-center gap-2 text-xs text-text-muted", align === "right" && "justify-end")}>
        {!bare && signature}
        <time dateTime={item.updated_at} className="tabular-nums">{formatTime(item.updated_at)}</time>
      </header>
      <div className={cn("space-y-2 rounded-2xl border px-4 py-3", align === "right" ? "rounded-tr-md" : "rounded-tl-md",
        state === "unknown" ? "border-violet-400/50 bg-surface" : state === "draft" ? "border-amber-400/50 bg-surface" :
          state === "failed" ? "border-destructive/30 bg-surface" : toYou ? "border-primary/25 bg-surface" : "border-border/60 bg-surface-muted/40")}>
        {working ? (
          <p role="status" className="flex items-center gap-1.5 text-sm text-text-muted">
            <Loader2 className="size-3.5 animate-spin" aria-hidden />{text || "正在处理…"}
          </p>
        ) : editing ? (
          <Textarea aria-label="改这句话" rows={3} value={draft} autoFocus onChange={(event) => setDraft(event.target.value)}
            onKeyDown={(event) => { if (event.key === "Escape") setEditing(false) }} />
        ) : text ? (
          <div className={cn("text-sm", failed && "text-destructive")}><AgentMarkdown content={text} itemId={item.id} /></div>
        ) : null}
        <div className="flex flex-wrap items-start gap-1 empty:hidden">
          <References notes={notes} refs={refs} />
          {(!toYou || align === "right") && (
            <span className="ml-auto shrink-0 self-center text-xs text-text-muted">
              {state === "done" ? statusLabel(item.status) : <ReviewBadge state={state} item={item} />}
            </span>
          )}
          {working && (
            <Button variant="ghost" size="sm" className="-my-1 h-7 shrink-0 text-text-muted" disabled={interrupt.isPending}
              onClick={() => interrupt.mutate(vars, done("中断"))}>
              <Square className="size-3" aria-hidden />中断
            </Button>
          )}
          {align === "right" && canDismiss(item) && (failed || !planControls) && (
            <Button variant="ghost" size="sm" className="-my-1 h-7" disabled={reprocess.isPending || ignore.isPending}
              onClick={() => ignore.mutate(vars, { onSuccess: () => toast.success("已忽略"), ...done("忽略") })}>
              {failed ? "忽略本条" : "无需回复"}
            </Button>
          )}
          {state === "failed" && !item.action_plan && (
            <Button size="sm" className="-my-1 ml-1 h-7 shrink-0" loading={reprocess.isPending} disabled={ignore.isPending}
              onClick={() => setConfirmRetry(true)}>
              <RotateCcw className="size-3" aria-hidden />重跑
            </Button>
          )}
          {canSendOn && !editing && (
            <Button variant="ghost" size="sm" className="-my-1 h-7 shrink-0 text-text-muted" aria-label="改这句话" title="改了再发"
              onClick={() => { setDraft(text); setEditing(true) }}>
              <PencilLine className="size-3.5" aria-hidden />
            </Button>
          )}
          {editing && <Button variant="ghost" size="sm" className="-my-1 h-7 shrink-0" onClick={() => setEditing(false)}>取消</Button>}
          {canSendOn && (
            <Button size="sm" className="-my-1 ml-1 h-7 shrink-0" title="把这句话发到对话里" disabled={reply.isPending || (editing && !draft.trim())}
              onClick={() => reply.mutate({ ...vars, body: { content: editing ? draft.trim() : text } }, {
                onSuccess: () => { setEditing(false); toast.success("已发送") }, ...done("发送"),
              })}>
              <Send className="size-3" aria-hidden />发给对方
            </Button>
          )}
        </div>
        {confirmRetry && state === "failed" && !item.action_plan && (
          <RecoveryConfirmation action="reprocess" pending={reprocess.isPending} onCancel={() => setConfirmRetry(false)}
            onConfirm={() => reprocess.mutate(vars, {
              onSuccess: () => toast.success("已重新进入处理队列"), ...done("重跑"), onSettled: () => setConfirmRetry(false),
            })} />
        )}
        <KnowledgeBasis item={item} />
        <DistillDraftButton item={item} />
        <ProcessFold item={item} processItem={processItem} onOpenMission={onOpenMission} open={planControls && (item.status === "draft" || failed)}>
          {planControls ? <AgentBubble item={item} processItem={processItem} onOpenMission={onOpenMission} signature={signature} agentName={agentName} /> : undefined}
        </ProcessFold>
        <RoundProposals item={item} />
      </div>
    </article>
  )
}
