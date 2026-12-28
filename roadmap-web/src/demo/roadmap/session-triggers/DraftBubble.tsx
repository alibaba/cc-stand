import { useState, type ComponentProps, type ReactNode } from "react"
import { ChevronRight, X } from "lucide-react"
import { useApproveItem, useEditActionPlanReply, useIgnoreItem } from "@/api/queries"
import { AgentBubble } from "@/components/timeline/agent-bubble"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { formatTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import type { InboxItem } from "@/types/api"
import { useOutboundBlock } from "./ConversationRuleMarks"

/** 路线图里只有一条回复的轮次（待批准、已发送、无需回复）用这个精简气泡；其余情况仍用产品的 Agent 气泡 */
export function replyDraftAction(item: InboxItem) {
  if (!["draft", "sent", "ignored"].includes(item.status) || !item.action_plan) return undefined
  const replies = item.action_plan.actions.filter(action => action.type === "reply")
  return replies.length === 1 && item.action_plan.actions.length === 1 ? replies[0] : undefined
}

/** 路线图里用的完整气泡（调试模式、多个动作）：和精简气泡一样，对话规则不让外发时批准不了 */
export function FullBubble(props: ComponentProps<typeof AgentBubble>) {
  const block = useOutboundBlock(props.item.subscription_id)
  return <AgentBubble {...props} approveBlock={block && `${block}，这份草稿发不出去。可以忽略它，或者自己写一条直发。`} />
}

/** 参考里能跳到调整入口的一条：哪条 CC、Stand 的身份或工作指南…… */
export type BubbleRef = { label: string; open: () => void }

// 精简的回复气泡：Stand 名 · 时间、回复正文、参考（折叠）。待批准时正文点击即可修改，无需回复是图标、发送是主按钮；
// 已发送时正文下附署名，底部是「已发送 · X 代你发出」。
// 对话规则不让外发时，草稿改不了也发不出去：写明是哪条规则，出口是忽略和自己写。
export function DraftBubble({ item, signature, agentName, refs = [], outboundSignature, onWriteOwn }: {
  item: InboxItem
  signature?: ReactNode
  agentName?: string
  /** 参考里可以跳过去调整的条目 */
  refs?: BubbleRef[]
  /** 发出的回复末尾附的署名 */
  outboundSignature?: string
  /** 自己写一条：到这个对话的输入框 */
  onWriteOwn?: () => void
}) {
  const action = replyDraftAction(item)!
  const plan = item.action_plan!
  const approve = useApproveItem()
  const ignore = useIgnoreItem()
  const edit = useEditActionPlanReply()
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState(action.content ?? "")
  const vars = { id: item.id, subscriptionId: item.subscription_id }
  const notes = [item.decision?.reasoning, action.review_basis].filter(Boolean)
  const cancel = () => { setDraft(action.content ?? ""); setEditing(false) }
  const pending = item.status === "draft"
  const sent = item.status === "sent"
  const block = useOutboundBlock(item.subscription_id)
  const blocked = pending ? block : undefined

  return (
    <article aria-label="Agent 处理气泡" className="ml-auto w-full max-w-xl space-y-1.5">
      <header className="flex items-center justify-end gap-2 text-xs text-text-muted">
        {signature}
        <time dateTime={item.updated_at} className="tabular-nums">{formatTime(item.sent_at ?? item.updated_at)}</time>
      </header>
      <div className={cn("space-y-2 rounded-2xl rounded-tr-md border px-4 py-3",
        pending ? "border-primary/25 bg-surface shadow-sm" : sent ? "border-transparent bg-primary-soft/60" : "border-border/60 bg-surface-muted/40")}>
        {editing && !blocked ? (
          <form className="space-y-2" onSubmit={(event) => {
            event.preventDefault()
            edit.mutate({ ...vars, body: { plan_id: plan.plan_id, action_id: action.action_id, content: draft.trim() } },
              { onSuccess: () => setEditing(false) })
          }}>
            <Textarea aria-label="草稿" rows={3} value={draft} autoFocus onChange={(event) => setDraft(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Escape") cancel()
                if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) event.currentTarget.form?.requestSubmit()
              }} />
            <div className="flex justify-end gap-1">
              <Button type="button" variant="ghost" size="sm" onClick={cancel}>取消</Button>
              <Button type="submit" size="sm" disabled={!draft.trim() || edit.isPending}>保存</Button>
            </div>
          </form>
        ) : pending && !blocked ? (
          // 点正文就能改
          <button type="button" title="点击修改" onClick={() => setEditing(true)}
            className="-mx-1.5 block w-[calc(100%+0.75rem)] cursor-text whitespace-pre-wrap break-words rounded-md px-1.5 py-0.5 text-left text-sm hover:bg-surface-muted focus-visible:outline-2 focus-visible:outline-primary">
            {action.content}
          </button>
        ) : (
          <p className={cn("whitespace-pre-wrap break-words text-sm", blocked ? "text-text-secondary" : !sent && "text-text-muted line-through")}>
            {action.content}
            {sent && outboundSignature && <span className="mt-1 block text-xs text-text-muted">{outboundSignature}</span>}
          </p>
        )}
        {blocked && <p className="rounded-md bg-warning-soft px-2.5 py-1.5 text-xs text-warning">{blocked}，这份草稿发不出去。可以忽略它，或者自己写一条直发。</p>}
        {(!editing || blocked) && (
          <div className="flex items-center gap-1">
            {(notes.length > 0 || refs.length > 0) && (
              <details className="group min-w-0 flex-1 text-xs text-text-muted">
                <summary className="flex w-fit cursor-pointer list-none items-center gap-1 hover:text-text-primary [&::-webkit-details-marker]:hidden">
                  <ChevronRight className="size-3 transition-transform group-open:rotate-90" aria-hidden />参考
                </summary>
                <div className="mt-1.5 space-y-1 pl-4">
                  {notes.map((line, index) => <p key={index}>{line}</p>)}
                  {/* 草稿不对时，直接跳到该调整的地方 */}
                  {refs.length > 0 && (
                    <div className="flex flex-wrap gap-x-3 gap-y-1 pt-0.5">
                      {refs.map(ref => (
                        <button key={ref.label} type="button" className="text-primary hover:underline" onClick={ref.open}>{ref.label} ›</button>
                      ))}
                    </div>
                  )}
                </div>
              </details>
            )}
            {pending ? (
              <div className="ml-auto flex shrink-0 items-center gap-1 self-start">
                {blocked ? <>
                  {onWriteOwn && <Button variant="ghost" size="sm" className="h-8" onClick={onWriteOwn}>自己写一条</Button>}
                  <Button variant="secondary" size="sm" className="h-8" disabled={ignore.isPending} onClick={() => ignore.mutate(vars)}>忽略</Button>
                </> : (
                  <Button variant="ghost" size="icon" className="size-8 text-text-muted hover:text-text-primary" aria-label="无需回复" title="无需回复" disabled={ignore.isPending} onClick={() => ignore.mutate(vars)}>
                    <X className="size-3.5" aria-hidden />
                  </Button>
                )}
                <Button size="sm" className="ml-1 h-8 px-3.5" disabled={approve.isPending || !!blocked} onClick={() => approve.mutate({ ...vars, body: { plan_id: plan.plan_id } })}>发送</Button>
              </div>
            ) : (
              <span className="ml-auto shrink-0 self-start text-xs text-primary">
                {sent ? `已发送${agentName ? ` · ${agentName} 代你发出` : ""}` : "无需回复"}
              </span>
            )}
          </div>
        )}
      </div>
    </article>
  )
}
