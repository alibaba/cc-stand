import { useState, type ReactNode } from "react"
import { useExecutionSessions, useInbox } from "@/api/queries"
import { AgentWindow } from "@/components/runtime/event-stream"
import { buildConversationSessions, buildExecutionSessions, groupEventsIntoBlocks } from "@/lib/sessions"
import { formatTime, toMillis } from "@/lib/time"
import type { InboxItem } from "@/types/api"
import { useStandRounds } from "./api"
import { reviewArtifacts, reviewPreparation, reviewWorkHistory } from "./background"
import { replyDraftAction } from "./DraftBubble"
import { StandActivityCalendar, standActivityDateLabel, standActivityRangeLabel } from "./StandActivityCalendar"
import { standRunCount, standWorkActivity, useLatestStandRound, useStandActivityRange } from "./stand-activity"
import { reviewStandId, useRoadmapDebug } from "./stands"

const resultLabel: Partial<Record<InboxItem["status"], string>> = {
  draft: "待你批准", sent: "已回复", ignored: "无需回复", failed: "失败", processing: "处理中", queued: "排队中",
}

/** 距今天几天：0 今天，-1 昨天，与热力图的日期一致 */
function dayOffset(at: string, today: Date) {
  const start = (time: number) => new Date(time).setHours(0, 0, 0, 0)
  return Math.round((start(toMillis(at)) - start(today.getTime())) / 86_400_000)
}

// Stand 的「动态」标签：热力图当日期选择器，下面是选中日期里它做的每一件事；点开一件看触发消息、回复和产出，
// 完整的处理过程只在调试模式下显示。原来的运行记录并在这里。
export function StandActivityTab({ standId }: { standId: string }) {
  const [today] = useState(() => new Date())
  const { selection, setSelection } = useStandActivityRange()
  const activity = standWorkActivity(standId, useLatestStandRound(standId))
  const inRange = (day: number) => day >= selection.start && day <= selection.end

  return (
    <section aria-label="动态" className="space-y-6">
      <StandActivityCalendar today={today} selection={selection} onSelectRange={setSelection}
        runCount={(day) => standRunCount(activity, day)} />
      <section aria-labelledby={`${standId}-runs`}>
        <h3 id={`${standId}-runs`} className="mb-2 text-sm font-semibold" aria-live="polite">{standActivityRangeLabel(today, selection)}</h3>
        <StandRuns standId={standId} today={today} inRange={inRange} multiDay={selection.start !== selection.end} />
      </section>
    </section>
  )
}

function StandRuns({ standId, today, inRange, multiDay }: { standId: string; today: Date; inRange: (day: number) => boolean; multiDay: boolean }) {
  const inbox = useInbox({ includeSystem: true })
  const executionSessions = useExecutionSessions()
  const rounds = useStandRounds()
  const debug = useRoadmapDebug((state) => state.debug)
  const items = (inbox.data ?? []).filter(item => rounds[item.id]?.standIds.includes(standId) && inRange(dayOffset(item.updated_at, today)))
    .sort((a, b) => toMillis(b.updated_at) - toMillis(a.updated_at))
  // 背景：评审 Stand 今天做过会前准备，之前几天也有运行
  const review = standId === reviewStandId
  const preparation = review && inRange(0)
  const history = review ? Object.entries(reviewWorkHistory).map(([day, work]) => ({ day: Number(day), ...work! }))
    .filter(({ day }) => inRange(day)).sort((a, b) => b.day - a.day) : []

  if (!items.length && !preparation && !history.length) {
    return <p className="py-2 text-sm text-text-muted">{inbox.isLoading ? "加载中…" : "这段时间它没有运行"}</p>
  }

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
      {preparation && (
        <RunRow title={reviewPreparation.session} subtitle={`定时计划：${reviewPreparation.title}`} result="已完成" time={reviewPreparation.time}>
          <p>{reviewPreparation.result}</p>
          <Outputs items={[
            { label: "待办", title: reviewArtifacts.todo },
            { label: "日历", title: `${reviewArtifacts.event.time} ${reviewArtifacts.event.title}` },
            { label: "文档", title: reviewArtifacts.document.title },
          ]} />
        </RunRow>
      )}
      {history.flatMap(({ day, runs, outputs }) => runs.map((run, index) => (
        <RunRow key={`${day}:${run}`} title={run} result="已完成" time={multiDay ? standActivityDateLabel(today, day) : ""}>
          {/* 那天的产出挂在那天第一件事下面 */}
          {index === 0 && outputs?.length ? <Outputs items={outputs.map(({ title, label }) => ({ title, label }))} /> : <p className="text-text-muted">没有留下产出。</p>}
        </RunRow>
      )))}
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

function Outputs({ items }: { items: { label: string; title: string }[] }) {
  return (
    <ul aria-label="产出" className="space-y-1">
      {items.map(({ label, title }) => (
        <li key={`${label}:${title}`} className="flex gap-2"><span className="w-8 shrink-0 text-xs leading-5 text-text-muted">{label}</span>{title}</li>
      ))}
    </ul>
  )
}

/** 调试模式：这一轮完整的处理过程 */
function RunTrace({ item, executionSessions }: { item: InboxItem; executionSessions: Parameters<typeof buildExecutionSessions>[1] }) {
  const [conversation] = buildConversationSessions([item])
  const execution = buildExecutionSessions([item], executionSessions)
  const events = [...(conversation?.events ?? []), ...execution.flatMap((session) => session.events)]
    .sort((a, b) => toMillis(a.at) - toMillis(b.at))
  const blocks = groupEventsIntoBlocks(events)
  return blocks.length ? <AgentWindow blocks={blocks} compact fullWidth /> : null
}
