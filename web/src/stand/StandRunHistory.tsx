import { useState, type ReactNode } from "react"
import { useExecutionSessions } from "@/api/queries"
import { AgentWindow } from "@/components/runtime/event-stream"
import { buildConversationSessions, buildExecutionSessions, groupEventsIntoBlocks } from "@/lib/sessions"
import { formatTime, toMillis } from "@/lib/time"
import type { InboxItem } from "@/types/api"
import { replyDraftAction } from "./DraftBubble"
import { StandActivityCalendar, standActivityRangeLabel } from "./StandActivityCalendar"
import { dayOffset, standRunCount, useStandActivityRange, useStandRuns } from "./stand-activity"
import { useDebugMode } from "./stands"

const resultLabel: Partial<Record<InboxItem["status"], string>> = {
  draft: "待你批准", sent: "已回复", ignored: "无需回复", failed: "失败", processing: "处理中", queued: "排队中",
}

// Stand 的「动态」标签：热力图当日期选择器，下面是选中日期里它做的每一件事；点开一件看触发消息、回复和产出，
// 完整的处理过程只在打开「展开全部处理过程」时显示。原来的运行记录并在这里。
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

function StandRuns({ runs: items }: { runs: InboxItem[] }) {
  const executionSessions = useExecutionSessions()
  const debug = useDebugMode((state) => state.debug)

  if (!items.length) return <p className="py-2 text-sm text-text-muted">这段时间它没有运行</p>

  return (
    <ul aria-label="运行记录" className="divide-y divide-border/60">
      {items.map(item => {
        const reply = replyDraftAction(item)?.content ?? item.reply_draft
        const trigger = item.message
        return (
          <RunRow key={item.id} title={item.subscription} subtitle={`${trigger.sender}：${trigger.content}`}
            result={resultLabel[item.status] ?? item.status} time={formatTime(item.sent_at ?? item.updated_at)}>
            <div className="max-w-[85%] rounded-xl bg-surface-muted/70 px-3 py-2">
              <span className="mb-0.5 block text-xs text-text-muted">{trigger.sender}</span>
              {trigger.content}
            </div>
            {reply && (
              <div className="ml-auto max-w-[85%] rounded-xl bg-primary-soft/60 px-3 py-2">
                <span className="mb-0.5 block text-xs text-text-muted">{resultLabel[item.status]}</span>
                {reply}
              </div>
            )}
            {item.decision?.reasoning && <p className="text-xs text-text-muted">{item.decision.reasoning}</p>}
            {debug && <RunTrace item={item} executionSessions={executionSessions.data ?? []} />}
          </RunRow>
        )
      })}
    </ul>
  )
}

function RunRow({ title, subtitle, result, time, children }: { title: string; subtitle?: string; result: string; time: string; children: ReactNode }) {
  return (
    <li>
      <details className="group py-1">
        <summary className="grid cursor-pointer list-none grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-4 rounded-md px-2 py-2 hover:bg-surface-muted/60 [&::-webkit-details-marker]:hidden">
          <span className="min-w-0">
            <span className="block truncate text-sm font-medium">{title}</span>
            {subtitle && <span className="block truncate text-xs text-text-muted">{subtitle}</span>}
          </span>
          <span className="text-xs text-text-muted">{result}</span>
          <span className="text-xs tabular-nums text-text-muted">{time}</span>
        </summary>
        <div className="space-y-3 px-2 pb-3 pt-1 text-sm">{children}</div>
      </details>
    </li>
  )
}

/** 打开「展开全部处理过程」时：这一轮完整的处理过程 */
function RunTrace({ item, executionSessions }: { item: InboxItem; executionSessions: Parameters<typeof buildExecutionSessions>[1] }) {
  const [conversation] = buildConversationSessions([item])
  const execution = buildExecutionSessions([item], executionSessions)
  const events = [...(conversation?.events ?? []), ...execution.flatMap((session) => session.events)]
    .sort((a, b) => toMillis(a.at) - toMillis(b.at))
  const blocks = groupEventsIntoBlocks(events)
  return blocks.length ? <AgentWindow blocks={blocks} compact fullWidth /> : null
}
