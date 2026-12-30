import { useState, type ReactNode } from "react"
import { formatTime } from "@/lib/time"
import { useInboxDetail } from "@/api/queries"
import type { InboxItem, InboxRow } from "@/types/api"
import { replyDraftAction } from "./DraftBubble"
import { StandActivityCalendar, standActivityRangeLabel } from "./StandActivityCalendar"
import { dayOffset, standRunCount, useStandActivityRange, useStandRuns } from "./stand-activity"
import { ProcessFold } from "./RoundBubble"

const resultLabel: Partial<Record<InboxItem["status"], string>> = {
  draft: "待你批准", sent: "已回复", ignored: "无需回复", failed: "失败", processing: "处理中", queued: "排队中",
}

// Stand 的「动态」标签：热力图当日期选择器，下面是选中日期里它做的每一件事；点开一件看触发消息、回复和产出，
// 完整的处理过程收在「处理过程」里，和对话里的气泡一样。原来的运行记录并在这里。
export function StandActivityTab({ standId }: { standId: string }) {
  const [today] = useState(() => new Date())
  const { selection, setSelection } = useStandActivityRange()
  const runs = useStandRuns(standId)
  const inRange = (day: number) => day >= selection.start && day <= selection.end

  return (
    <section aria-label="动态" className="space-y-6">
      <StandActivityCalendar today={today} selection={selection} onSelectRange={setSelection}
        runCount={(day) => standRunCount(runs, day, today)} />
      <section aria-labelledby={`${standId}-runs`}>
        <h3 id={`${standId}-runs`} className="mb-2 text-sm font-semibold" aria-live="polite">{standActivityRangeLabel(today, selection)}</h3>
        <StandRuns runs={runs.filter(item => inRange(dayOffset(item.updated_at, today)))} />
      </section>
    </section>
  )
}

function StandRuns({ runs: items }: { runs: InboxRow[] }) {
  if (!items.length) return <p className="py-2 text-sm text-text-muted">这段时间它没有运行</p>

  return (
    <ul aria-label="运行记录" className="divide-y divide-border/60">
      {items.map(item => {
        const trigger = item.message
        return (
          <RunRow key={item.id} title={item.subscription} subtitle={`${trigger.sender}：${trigger.content}`}
            result={resultLabel[item.status] ?? item.status} time={formatTime(item.sent_at ?? item.updated_at)}>
            <RunDetail row={item} />
          </RunRow>
        )
      })}
    </ul>
  )
}

function RunDetail({ row }: { row: InboxRow }) {
  const detail = useInboxDetail(row)
  if (detail.isError) return <button type="button" onClick={() => void detail.refetch()}>读取失败，重新加载</button>
  const item = detail.data
  if (!item) return <p role="status">正在加载处理记录…</p>
  const reply = replyDraftAction(item)?.content ?? item.reply_draft
  return <>
    <div className="max-w-[85%] whitespace-pre-wrap break-words rounded-xl bg-surface-muted/70 px-3 py-2">
      <span className="mb-0.5 block text-xs text-text-muted">{item.message.sender}</span>
      {item.message.content}
    </div>
    {reply && (
      <div className="ml-auto max-w-[85%] whitespace-pre-wrap break-words rounded-xl bg-primary-soft/60 px-3 py-2">
        <span className="mb-0.5 block text-xs text-text-muted">{resultLabel[item.status]}</span>
        {reply}
      </div>
    )}
    {item.decision?.reasoning && <p className="text-xs text-text-muted">{item.decision.reasoning}</p>}
    <ProcessFold item={item} />
  </>
}

function RunRow({ title, subtitle, result, time, children }: { title: string; subtitle?: string; result: string; time: string; children: ReactNode }) {
  const [open, setOpen] = useState(false)
  return (
    <li>
      <details className="group py-1" onToggle={event => setOpen(event.currentTarget.open)}>
        <summary className="grid cursor-pointer list-none grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-4 rounded-md px-2 py-2 hover:bg-surface-muted/60 [&::-webkit-details-marker]:hidden">
          <span className="min-w-0">
            <span className="block truncate text-sm font-medium">{title}</span>
            {subtitle && <span className="block truncate text-xs text-text-muted">{subtitle}</span>}
          </span>
          <span className="text-xs text-text-muted">{result}</span>
          <span className="text-xs tabular-nums text-text-muted">{time}</span>
        </summary>
        <div className="space-y-3 px-2 pb-3 pt-1 text-sm">{open && children}</div>
      </details>
    </li>
  )
}
