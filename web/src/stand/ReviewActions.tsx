import { useState } from "react"
import { CircleMinus, RefreshCw, RotateCcw } from "lucide-react"
import { toast } from "sonner"
import { useBatchDismissItems, useBatchRetryActionPlans, usePollOnce } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { ConfirmAction } from "@/components/ui/confirm-action"
import { errorToast } from "@/lib/error-toast"
import type { InboxRow } from "@/types/api"
import { dismissibleRows, reviewState } from "./review"

type Selection = { ids: string[]; description: string }

/** 对话页与动态页共用。确认范围在点击时冻结，任何刷新都不能把新来的轮次塞进来。 */
export function DismissButton({ rows, scope, selected = false, disabled, quiet, onDone }: {
  rows: InboxRow[]
  scope: string
  selected?: boolean
  disabled?: boolean
  quiet?: boolean
  onDone?: () => void
}) {
  const [snapshot, setSnapshot] = useState<Selection>()
  const dismiss = useBatchDismissItems()
  const eligible = dismissibleRows(rows)
  const label = selected ? "忽略所选" : "全部忽略"
  const open = () => {
    const drafts = eligible.filter(row => row.status === "draft").length
    const failures = eligible.length - drafts
    const uncertain = rows.filter(row => reviewState(row) === "unknown").length
    const parts = [drafts && drafts + " 条待审核草稿", failures && failures + " 条失败记录"].filter(Boolean).join("、")
    setSnapshot({
      ids: eligible.map(row => row.id),
      description: "将忽略「" + scope + "」中的" + (selected ? "所选 " : " ") + parts + "。" +
        (uncertain ? uncertain + " 条待核对记录会保留。" : "") +
        "不会发送或删除消息，也不会撤销已执行的操作。历史可在「已处理」中查看。",
    })
  }
  return <>
    <Button variant={quiet ? "ghost" : "secondary"} size="sm" className="h-8" disabled={!eligible.length || disabled || dismiss.isPending}
      title={eligible.length ? "仅忽略当前范围内的草稿和明确失败项" : "当前没有可忽略的草稿或失败项"} onClick={open}>
      <CircleMinus className="size-3.5" aria-hidden />{label}{eligible.length ? <span className="tabular-nums">{eligible.length}</span> : null}
    </Button>
    {snapshot && <ConfirmAction title={label} description={snapshot.description} destructive
      confirm={"确认忽略 " + snapshot.ids.length + " 条"} pending={dismiss.isPending} onCancel={() => setSnapshot(undefined)}
      onConfirm={() => dismiss.mutate(snapshot.ids, {
        onSuccess: result => {
          const skipped = snapshot.ids.length - result.dismissed
          if (skipped) toast.warning("已忽略 " + result.dismissed + " 条，另有 " + skipped + " 条未处理，请核对最新状态")
          else toast.success("已忽略 " + result.dismissed + " 条，可在「已处理」中查看")
          onDone?.()
        },
        onError: () => errorToast("未能确认全部结果，已停止后续操作。请核对刷新后的列表。"),
        onSettled: () => setSnapshot(undefined),
      })} />}
  </>
}

export function SyncButton({ disabled, onSynced }: { disabled?: boolean; onSynced: (time: Date) => void }) {
  const [confirming, setConfirming] = useState(false)
  const poll = usePollOnce()
  return <>
    <Button variant="secondary" size="sm" className="h-8" loading={poll.isPending} disabled={disabled} onClick={() => setConfirming(true)}>
      <RefreshCw className="size-3.5" aria-hidden />同步消息
    </Button>
    {confirming && <ConfirmAction title="同步消息" description="同步所有已启用的订阅，按原有策略处理新消息。开启自动发送的订阅可能直接回复。"
      confirm="开始同步" pending={poll.isPending} onCancel={() => setConfirming(false)}
      onConfirm={() => poll.mutate(undefined, {
        onSuccess: result => {
          onSynced(new Date())
          toast.success(result.new_messages ? "同步完成，新增 " + result.new_messages + " 条消息" : "同步完成，没有新消息")
        },
        onError: error => errorToast("同步失败，" + error.message),
        onSettled: () => setConfirming(false),
      })} />}
  </>
}

/** 只有所选全部是确定失败的计划时才提供批量重试，不把未审核草稿送入重试入口。 */
export function RetrySelected({ rows, scope, disabled, onDone }: {
  rows: InboxRow[]; scope: string; disabled: boolean; onDone: () => void
}) {
  const [snapshot, setSnapshot] = useState<Selection>()
  const retry = useBatchRetryActionPlans()
  const allowed = rows.length > 0 && rows.every(row => reviewState(row) === "failed" && Boolean(row.plan_id || row.action_plan?.plan_id))
  if (!allowed && !snapshot) return null
  return <>
    <Button variant="secondary" size="sm" className="h-8" disabled={disabled || !allowed} onClick={() => setSnapshot({
      ids: rows.map(row => row.id),
      description: "将重试「" + scope + "」中所选的 " + rows.length + " 条失败计划。可能直接发出消息或执行其他操作，请确认已核对失败原因。",
    })}><RotateCcw className="size-3.5" aria-hidden />重试所选</Button>
    {snapshot && <ConfirmAction title="重试所选计划" description={snapshot.description}
      confirm={"确认重试 " + snapshot.ids.length + " 条"} pending={retry.isPending} onCancel={() => setSnapshot(undefined)}
      onConfirm={() => retry.mutate(snapshot.ids, {
        onSuccess: result => {
          const skipped = snapshot.ids.length - result.retried
          if (skipped) toast.warning("已重试 " + result.retried + " 条，另有 " + skipped + " 条未处理，请逐条核对。")
          else toast.success("已重试 " + result.retried + " 条，请查看最新结果")
          onDone()
        },
        onError: () => errorToast("重试结果未完全确认，请先核对最新状态，避免重复发送。"),
        onSettled: () => setSnapshot(undefined),
      })} />}
  </>
}
