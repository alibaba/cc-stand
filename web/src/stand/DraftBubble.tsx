import { useState, type ReactNode } from "react"
import { PencilLine, Send } from "lucide-react"
import { toast } from "sonner"
import { useApproveItem, useEditActionPlanReply, useIgnoreItem } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { formatTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import { errorToast } from "@/lib/error-toast"
import { isIMEComposing } from "@/lib/ime"
import { deliveryState, reviewState } from "./review"
import { ReviewBadge } from "./ReviewBadge"
import type { InboxItem } from "@/types/api"
import { DistillDraftButton, KnowledgeBasis, RoundProposals } from "./KnowledgeReview"
import { ProcessFold, References } from "./RoundBubble"

/** 对话页里只有一条回复的轮次（待批准、已发送、无需回复）用这个精简气泡；其余情况仍用产品的 Agent 气泡 */
export function replyDraftAction(item: InboxItem) {
  if (!["draft", "sent", "ignored"].includes(item.status) || !item.action_plan) return undefined
  if (deliveryState(item)) return undefined
  const replies = item.action_plan.actions.filter(action => action.type === "reply")
  return replies.length === 1 && item.action_plan.actions.length === 1 ? replies[0] : undefined
}

/** 参考里能跳到调整入口的一条：哪条 CC、Stand 的身份或工作指南…… */
export type BubbleRef = { label: string; open: () => void }

// 回复气泡中点正文或「编辑」都可以修改，保存修改不会直接发送。
// 已发送时正文下附署名，底部是「已发送 · X 代你发出」。
export function DraftBubble({ item, processItem, onOpenMission, signature, agentName, refs = [], outboundSignature }: {
  item: InboxItem
  processItem?: InboxItem
  onOpenMission?: (id: string) => void
  signature?: ReactNode
  agentName?: string
  /** 参考里可以跳过去调整的条目 */
  refs?: BubbleRef[]
  /** 发出的回复末尾附的署名 */
  outboundSignature?: string
}) {
  const action = replyDraftAction(item)!
  const plan = item.action_plan!
  const approve = useApproveItem()
  const ignore = useIgnoreItem()
  const edit = useEditActionPlanReply()
  const [editingPlan, setEditingPlan] = useState<string>()
  const editing = editingPlan === plan.plan_id && item.status === "draft"
  const busy = approve.isPending || ignore.isPending || edit.isPending
  const startEdit = () => { setDraft(action.content ?? ""); setEditingPlan(plan.plan_id) }
  const [draft, setDraft] = useState(action.content ?? "")
  const vars = { id: item.id, subscriptionId: item.subscription_id }
  const notes = [item.decision?.reasoning, action.review_basis].filter((line): line is string => Boolean(line))
  const cancel = () => { setDraft(action.content ?? ""); setEditingPlan(undefined) }
  const onError = (error: Error) => errorToast("操作未完成，请核对最新状态。" + error.message)
  const pending = item.status === "draft"
  const sent = item.status === "sent"

  return (
    <article aria-label="Agent 处理气泡" className="ml-auto w-full max-w-xl space-y-1.5">
      <header className="flex flex-wrap items-center justify-end gap-2 text-xs text-text-muted">
        {pending && <ReviewBadge state={reviewState(item)} item={item} />}
        {signature}
        <time dateTime={item.updated_at} className="tabular-nums">{formatTime(item.sent_at ?? item.updated_at)}</time>
      </header>
      <div className={cn("space-y-2 rounded-2xl rounded-tr-md border px-4 py-3",
        pending ? "border-amber-300/70 bg-amber-50/40 dark:border-amber-400/35 dark:bg-amber-400/5" : sent ? "border-transparent bg-primary-soft/60" : "border-border/60 bg-surface-muted/40")}>
        {pending && <p className="truncate text-xs font-medium text-text-secondary">回复至 {item.subscription}</p>}
        {editing ? (
          <form className="space-y-2" onSubmit={(event) => {
            event.preventDefault()
            if (busy || !draft.trim() || !editing) return
            edit.mutate({ ...vars, body: { plan_id: plan.plan_id, action_id: action.action_id, content: draft.trim() } },
              { onSuccess: () => { setEditingPlan(undefined); toast.success("已保存，仍需审核") }, onError })
          }}>
            <Textarea aria-label="草稿" rows={3} value={draft} autoFocus onChange={(event) => setDraft(event.target.value)}
              onKeyDown={(event) => {
                if (isIMEComposing(event) || busy) return
                if (event.key === "Escape") cancel()
                if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                  event.preventDefault()
                  event.currentTarget.form?.requestSubmit()
                }
              }} />
            <div className="flex justify-end gap-1">
              <Button type="button" variant="ghost" size="sm" disabled={busy} onClick={cancel}>取消</Button>
              <Button type="submit" size="sm" disabled={!draft.trim() || busy}>保存修改</Button>
            </div>
          </form>
        ) : pending ? (
          // 点正文就能改
          <button type="button" title="点击修改" disabled={busy} onClick={startEdit}
            className="-mx-1.5 block w-[calc(100%+0.75rem)] cursor-text whitespace-pre-wrap break-words rounded-md px-1.5 py-0.5 text-left text-sm hover:bg-surface-muted focus-visible:outline-2 focus-visible:outline-primary">
            {action.content}
          </button>
        ) : (
          <p className={cn("whitespace-pre-wrap break-words text-sm", !sent && "text-text-muted line-through")}>
            {action.content}
            {sent && outboundSignature && <span className="mt-1 block text-xs text-text-muted">{outboundSignature}</span>}
          </p>
        )}
        {!editing && (
          <div className="flex flex-wrap items-center gap-1">
            <References notes={notes} refs={refs} />
            {pending ? (
              <div className="ml-auto flex max-w-full flex-wrap items-center justify-end gap-1 self-start">
                <Button variant="ghost" size="sm" className="h-8 px-2" disabled={busy} onClick={startEdit}>
                  <PencilLine className="size-3.5" aria-hidden />编辑
                </Button>
                <Button variant="secondary" size="sm" className="h-8 px-2" disabled={busy}
                  onClick={() => ignore.mutate(vars, { onSuccess: () => toast.success("已标记为无需回复"), onError })}>无需回复</Button>
                <Button size="sm" className="h-8" disabled={busy || !plan.plan_id} loading={approve.isPending}
                  onClick={() => approve.mutate({ ...vars, body: { plan_id: plan.plan_id } }, { onSuccess: () => toast.success("已批准，请查看发送结果"), onError })}>
                  <Send className="size-3.5" aria-hidden />批准发送
                </Button>
              </div>
            ) : (
              <span className="ml-auto shrink-0 self-start text-xs text-primary">
                {sent ? `已发送${agentName ? ` · ${agentName} 代你发出` : ""}` : "无需回复"}
              </span>
            )}
          </div>
        )}
        {!editing && <KnowledgeBasis item={item} />}
        {!editing && <DistillDraftButton item={item} />}
        {!editing && <ProcessFold item={item} processItem={processItem} onOpenMission={onOpenMission} />}
        <RoundProposals item={item} />
      </div>
    </article>
  )
}
