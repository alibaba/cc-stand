import { Button } from "@/components/ui/button"
import { errorToast } from "@/lib/error-toast"
import { useStopProcesses } from "./api"
import type { StopResult } from "./conversation-rules-backend"

const resultLabels: Record<StopResult["status"], (count: number) => string> = {
  stopped: count => `已结束 ${count} 个后台进程`,
  busy: count => `${count} 个正在处理，没有打断，稍后再试`,
  idle: count => `${count} 个本来就没有后台进程`,
  not_found: count => `${count} 个对话已经不在了`,
}
const resultKinds = Object.keys(resultLabels) as StopResult["status"][]

/** 对话列表多选时底部的操作条；下面留出左下角全局工具的位置 */
export function ConversationBatchBar({ ids, total, onSelectAll, onClose }: {
  ids: string[]
  /** 列表里现在有几个对话 */
  total: number
  onSelectAll: () => void
  onClose: () => void
}) {
  const stop = useStopProcesses()
  // 换了选中的对话，上一次的结果就不再显示
  const results = stop.variables?.join() === ids.join() ? stop.data?.items : undefined
  return (
    <section aria-label="批量操作" className="shrink-0 space-y-2 border-t border-border/60 px-3 pb-24 pt-2.5">
      <div className="flex items-center gap-1 text-xs text-text-secondary">
        <span className="mr-auto">已选 {ids.length} 个对话</span>
        <Button variant="ghost" size="sm" disabled={ids.length === total} onClick={onSelectAll}>全选</Button>
        <Button variant="ghost" size="sm" onClick={onClose}>完成</Button>
      </div>
      <Button variant="secondary" size="sm" className="w-full" disabled={!ids.length} loading={stop.isPending}
        onClick={() => stop.mutate(ids, { onError: error => errorToast(`结束后台进程失败：${error.message}`) })}>结束后台进程</Button>
      <p role="status" className="text-[11px] text-text-muted">
        {results
          ? `${resultKinds.map(kind => ({ kind, count: results.filter(({ status }) => status === kind).length }))
            .filter(({ count }) => count).map(({ kind, count }) => resultLabels[kind](count)).join("；")}。上下文都留着。`
          : "只结束进程，上下文留着，下一条消息接着原来的来；正在处理的不打断。"}
      </p>
    </section>
  )
}
