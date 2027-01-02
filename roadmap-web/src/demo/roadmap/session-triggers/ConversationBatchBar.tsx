import { useEffect, useState } from "react"
import { Button } from "@/components/ui/button"
import { errorToast } from "@/lib/error-toast"
import { useStopProcesses } from "./api"
import { batchLabels, BatchPreviewDialog, ConditionPicker } from "./ConversationBatchDialogs"
import type { BatchOp, StopResult } from "./conversation-rules-backend"
import { dropScriptUi, useRoadmapView, type BatchDialogState } from "./stands"

const resultLabels: Record<StopResult["status"], (count: number) => string> = {
  stopped: count => `已结束 ${count} 个后台进程`,
  busy: count => `${count} 个正在处理，没有打断，稍后再试`,
  idle: count => `${count} 个本来就没有后台进程`,
  not_found: count => `${count} 个对话已经不在了`,
}
const resultKinds = Object.keys(resultLabels) as StopResult["status"][]

/** 要先看预览的四种修改；开始处理默认处理他人发的 */
const ops: BatchOp[] = [{ kind: "hold" }, { kind: "start", scope: "others" }, { kind: "pause" }, { kind: "enable" }]

/** 对话列表多选时底部的操作条；下面留出左下角全局工具的位置 */
export function ConversationBatchBar({ ids, listed, onSelect, onClose }: {
  ids: string[]
  /** 列表里现在看得见的对话 */
  listed: string[]
  onSelect: (ids: string[]) => void
  onClose: () => void
}) {
  const stop = useStopProcesses()
  const [dialog, setDialog] = useState<BatchDialogState | null>(null)
  // 剧本这一步要求打开的对话框
  const scriptUi = useRoadmapView((state) => state.scriptUi)
  useEffect(() => {
    if (scriptUi) setDialog(scriptUi.batchDialog ?? null)
  }, [scriptUi])
  /** 你自己打开或关掉对话框 */
  const show = (next: BatchDialogState | null) => {
    dropScriptUi("batchDialog")
    setDialog(next)
  }
  // 打开预览时选了哪几个就是哪几个：暂停之后列表可能把它们筛掉，结果还要看得到
  const previewing = dialog !== null && "preview" in dialog
  const [targets, setTargets] = useState<string[]>([])
  if (previewing ? !targets.length && ids.length : targets.length) setTargets(previewing ? ids : [])
  // 换了选中的对话，上一次的结果就不再显示
  const results = stop.variables?.join() === ids.join() ? stop.data?.items : undefined
  return (
    <section aria-label="批量操作" className="shrink-0 space-y-2 border-t border-border/60 px-3 pb-24 pt-2.5">
      <div className="flex items-center gap-1 text-xs text-text-secondary">
        <span className="mr-auto whitespace-nowrap">已选 {ids.length} 个</span>
        <Button variant="ghost" size="sm" onClick={() => show({ filter: { kinds: ["group"] } })}>按条件选</Button>
        <Button variant="ghost" size="sm" disabled={ids.length === listed.length} onClick={() => onSelect(listed)}>全选</Button>
        <Button variant="ghost" size="sm" onClick={onClose}>完成</Button>
      </div>
      <div className="grid grid-cols-2 gap-1.5">
        {ops.map(op => <Button key={op.kind} variant="secondary" size="sm" disabled={!ids.length} onClick={() => show({ preview: op })}>{batchLabels[op.kind]}</Button>)}
      </div>
      <Button variant="secondary" size="sm" className="w-full" disabled={!ids.length} loading={stop.isPending}
        onClick={() => stop.mutate(ids, { onError: error => errorToast(`结束后台进程失败：${error.message}`) })}>结束后台进程</Button>
      <p role="status" className="text-[11px] text-text-muted">
        {results
          ? `${resultKinds.map(kind => ({ kind, count: results.filter(({ status }) => status === kind).length }))
            .filter(({ count }) => count).map(({ kind, count }) => resultLabels[kind](count)).join("；")}。上下文都留着。`
          : "只结束进程，上下文留着，下一条消息接着原来的来；正在处理的不打断。"}
      </p>
      {dialog && "filter" in dialog && <ConditionPicker initial={dialog.filter} visible={listed} onPick={onSelect} onClose={() => show(null)} />}
      {dialog && "preview" in dialog && targets.length > 0 && <BatchPreviewDialog ids={targets} initial={dialog.preview} onClose={() => show(null)} />}
    </section>
  )
}
