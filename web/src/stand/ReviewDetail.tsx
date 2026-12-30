import { useEffect, useState } from "react"
import { ArrowUpRight, Check, Loader2, RotateCcw, Send } from "lucide-react"
import { toast } from "sonner"
import { useApproveItem, useEditActionPlanReply, useIgnoreItem, useInboxDetail, useReconcileActionPlan, useReprocessItem, useRetryActionPlan } from "@/api/queries"
import { ActionPlanPreview } from "@/components/timeline/action-plan-preview"
import { RecoveryConfirmation, type RecoveryAction } from "@/components/timeline/recovery-confirmation"
import { Button } from "@/components/ui/button"
import { errorToast } from "@/lib/error-toast"
import { sendPolicyLabel } from "@/lib/labels"
import { formatTime } from "@/lib/time"
import type { InboxItem, InboxRow } from "@/types/api"
import { ReviewBadge } from "./ReviewBadge"
import { ProcessFold } from "./RoundBubble"
import { canDismiss, deliveryState, reviewState } from "./review"

type DetailProps = {
  row: InboxRow
  name: string
  stand?: string
  trigger?: string
  onOpen?: () => void
  onHandled?: () => void
  onLock?: (locked: boolean) => void
  onOpenMission?: (id: string) => void
}

export function ReviewDetail(props: DetailProps) {
  const { row } = props
  const detail = useInboxDetail(row)
  const item = detail.data
  if (detail.isError || (item && (item.id !== row.id || item.subscription_id !== row.subscription_id || item.chat_session))) {
    return <div role="alert" className="p-4 text-sm text-text-secondary">
      无法读取完整轮次，操作已暂停。
      <Button variant="link" onClick={() => void detail.refetch()}>重新加载</Button>
    </div>
  }
  if (!item) return (
    <p role="status" className="flex items-center gap-2 p-4 text-sm text-text-muted">
      <Loader2 className="size-4 animate-spin" aria-hidden />正在加载完整内容…
    </p>
  )
  return <FullReview key={item.id + "/" + item.action_plan?.plan_id} {...props} item={item} />
}

function FullReview({ item, row, name, stand, trigger, onOpen, onOpenMission, onHandled, onLock }: DetailProps & { item: InboxItem }) {
  const [editing, setEditing] = useState(false)
  const [confirm, setConfirm] = useState<RecoveryAction>()
  const [handled, setHandled] = useState(false)
  const approve = useApproveItem()
  const edit = useEditActionPlanReply()
  const ignore = useIgnoreItem()
  const retry = useRetryActionPlan()
  const reprocess = useReprocessItem()
  const reconcile = useReconcileActionPlan()
  const busy = approve.isPending || ignore.isPending || retry.isPending || reprocess.isPending || reconcile.isPending || edit.isPending
  const locked = busy || editing
  useEffect(() => {
    onLock?.(locked)
    return () => onLock?.(false)
  }, [locked, onLock])
  const state = reviewState(item)
  const plan = item.action_plan
  const attempts = item.action_attempts ?? []
  const sending = attempts.some(step => step.status === "sending" || step.recall_status === "recalling")
  const messages = item.messages?.length ? item.messages : [item.message]
  const singleReply = !plan || plan.actions.length === 1 && plan.actions[0].type === "reply"
  const stale = item.status !== row.status || item.revision !== row.revision ||
    (row.plan_id ?? row.action_plan?.plan_id) !== plan?.plan_id || state !== reviewState(row)
  const draft = state === "draft" && !stale && !handled
  const canApprove = draft && (plan ? plan.plan_id && plan.actions.length && !attempts.some(step => step.status === "failed" || step.status === "partial_failed") : Boolean(item.reply_draft?.trim()))
  const vars = { id: item.id, subscriptionId: item.subscription_id }
  const complete = (text: string) => ({
    onSuccess: () => {
      toast.success(text)
      setHandled(true)
      onHandled?.()
    },
    onError: (error: Error) => errorToast("操作未完成，请检查最新状态。" + error.message),
    onSettled: () => setConfirm(undefined),
  })
  const proceed = () => {
    if (locked || stale || handled) return
    if (confirm === "reprocess") reprocess.mutate(vars, complete("已重新进入处理队列"))
    else if (confirm === "retry") retry.mutate(vars, complete("已提交重试，请查看最新结果"))
    else if (confirm) reconcile.mutate({ ...vars, body: { executed: confirm === "executed" } }, complete("已提交核对结果"))
  }

  return (
    <article className="flex min-h-0 flex-col text-sm [overflow-wrap:anywhere]" aria-label="动态详情">
      <header className="flex flex-wrap items-center gap-2">
        <ReviewBadge state={state} item={item} />
        <h2 className="min-w-0 flex-1 font-semibold leading-6">{name}</h2>
        {onOpen && <Button size="sm" variant="ghost" disabled={locked} onClick={onOpen}>
          打开对话<ArrowUpRight className="size-3.5" aria-hidden />
        </Button>}
      </header>
      <div className="mt-2 flex flex-wrap items-center gap-y-1 divide-x divide-border text-xs text-text-muted [&>*]:px-2 [&>*:first-child]:pl-0">
        {stand && <span>{stand}</span>}
        {trigger && <span>{trigger}</span>}
        {item.send_policy && <span>{sendPolicyLabel(item.send_policy)}</span>}
        <time dateTime={item.updated_at}>{formatTime(item.updated_at)}</time>
      </div>
      <section className="mt-5 space-y-2" aria-label="原始消息">
        <h3 className="text-xs font-medium text-text-secondary">{onOpen ? "原始消息" : "触发内容"}{messages.length > 1 ? " · " + messages.length : ""}</h3>
        <div className="max-h-56 space-y-3 overflow-y-auto rounded-lg bg-surface-muted/70 px-3.5 py-3">
          {messages.map((msg, index) => <div key={msg.id || index}>
            <p className="mb-1 text-xs font-medium text-text-secondary">{msg.sender || "系统"}{msg.create_time && <span className="ml-2 font-normal text-text-muted">{formatTime(msg.create_time)}</span>}</p>
            {msg.quoted_message?.content && <blockquote className="mb-1 border-l-2 border-border pl-2 text-xs text-text-muted">{msg.quoted_message.content}</blockquote>}
            <p className="whitespace-pre-wrap leading-relaxed">{msg.content || "非文本消息"}</p>
            {msg.attachments?.map((file, i) => <span key={i} className="mr-2 text-xs text-text-secondary">附件 · {file.file_name || file.type || file.kind}</span>)}
          </div>)}
        </div>
      </section>
      {item.error && <p className={"mt-4 rounded-lg px-3 py-2 text-xs leading-relaxed " + (state === "unknown" ?
        "bg-violet-50 text-violet-800 dark:bg-violet-400/10 dark:text-violet-200" : "bg-destructive-soft text-destructive")}>{item.error}</p>}
      <section className="mt-5 space-y-3">
        {plan ? (
          <ActionPlanPreview plan={plan} attempts={attempts} onEditingChange={setEditing}
            onEditReply={draft && !busy ? async (action, content) => {
              await edit.mutateAsync({ ...vars, body: { plan_id: plan.plan_id, action_id: action.action_id, content } }, {
                onSuccess: () => toast.success("草稿已保存，仍需审核"),
                onError: error => errorToast("保存失败，" + error.message),
              })
            } : undefined} />
        ) : item.reply_draft ? (
          <div className="space-y-2">
            <h3 className="text-xs font-medium text-text-secondary">{draft ? "回复草稿" : "回复内容"}</h3>
            <p className="whitespace-pre-wrap leading-relaxed">{item.reply_draft}</p>
          </div>
        ) : null}
        {item.decision?.reasoning && <details className="text-xs leading-relaxed text-text-secondary">
          <summary className="cursor-pointer">处理依据</summary>
          <p className="mt-1 whitespace-pre-wrap">{item.decision.reasoning}</p>
        </details>}
        <ProcessFold item={item} onOpenMission={onOpenMission} />
      </section>
      {state === "active" && <p className="mt-4 text-xs text-text-muted">{deliveryState(item) === "sending" ? "正在等待投递结果，请勿重复发送。" : "正在处理，状态会自动更新。"}</p>}
      {item.status === "ignored" && <p className="mt-4 text-xs text-text-muted">本次处理已结束，原记录已保留。</p>}
      {stale && <p role="status" className="mt-4 text-xs text-warning">这条动态已经变化，等待列表刷新后再操作。</p>}
      {state !== "done" && state !== "active" && !stale && !handled && !editing && (
        <footer className="mt-5 flex scroll-mb-20 flex-wrap items-center justify-start gap-2 border-t border-border bg-surface py-3">
          {canDismiss(item) && <Button variant="secondary" disabled={busy} loading={ignore.isPending}
            onClick={() => ignore.mutate(vars, complete("已忽略，历史记录已保留"))}>
            {state === "failed" ? "忽略本条" : singleReply ? "无需回复" : "整组忽略"}
          </Button>}
          {Boolean(canApprove) && <Button disabled={busy} loading={approve.isPending}
            onClick={() => approve.mutate({ ...vars, body: { plan_id: plan?.plan_id } }, complete("已批准，请查看执行结果"))}>
            {singleReply ? <Send className="size-3.5" aria-hidden /> : <Check className="size-3.5" aria-hidden />}
            {singleReply ? "批准发送" : "批准并执行 " + plan?.actions.length + " 项"}
          </Button>}
          {state === "failed" && <Button disabled={busy} onClick={() => setConfirm(plan ? "retry" : "reprocess")}>
            <RotateCcw className="size-3.5" aria-hidden />{plan ? "重试失败步骤" : "重新处理"}
          </Button>}
          {state === "unknown" && plan && !sending && <>
            <Button variant="secondary" disabled={busy} onClick={() => setConfirm("retryUnknown")}>确认未执行后重试</Button>
            <Button disabled={busy} onClick={() => setConfirm("executed")}>确认已执行</Button>
          </>}
        </footer>
      )}
      {confirm && !stale && <RecoveryConfirmation action={confirm} pending={busy} onCancel={() => setConfirm(undefined)} onConfirm={proceed} />}
    </article>
  )
}
