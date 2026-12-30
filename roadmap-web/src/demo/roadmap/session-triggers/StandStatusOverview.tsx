import { useState } from "react"
import { Link } from "@tanstack/react-router"
import { ChevronRight } from "lucide-react"
import { StandAvatar } from "@/components/stand-avatar"
import { useInbox } from "@/api/queries"
import { statusLabel } from "@/lib/labels"
import { StandActivityCalendar, standActivityRangeLabel } from "./StandActivityCalendar"
import { latestStandRound, standRunCount, standWorkActivity, standWorkInRange, useStandActivityRange } from "./stand-activity"
import { useStandRounds, useStands } from "./api"
import { isNamedStand } from "./stands"
import { roadmapPage } from "./layout"
import { GlobalBadge } from "./CcStand"

export function StandStatusOverview() {
  const [today] = useState(() => new Date())
  const { selection, setSelection } = useStandActivityRange()
  const stands = useStands()
  const standRounds = useStandRounds()
  const inbox = useInbox()
  // 只列全局 Stand 和专职 Stand，全局 Stand 在第一行；本对话的 Stand 只出现在自己的对话里
  const rows = stands.filter(stand => stand.global || isNamedStand(stand))
    .sort((a, b) => Number(Boolean(b.global)) - Number(Boolean(a.global))).map((stand) => {
    const round = latestStandRound(stand.id, inbox.data ?? [], standRounds)
    const activity = standWorkActivity(stand.id, round)
    const { runs, outputCount } = standWorkInRange(activity, selection)
    const status = round?.status
    const needsAttention = status === "draft"
    const isProcessing = status === "processing" || status === "queued"
    // 叫法和动态一致：要你处理的就是「待你处理」
    const liveStatus = needsAttention ? "待你处理" : isProcessing ? statusLabel(status) : undefined
    return { stand, activity, runCount: runs.length, outputCount, liveStatus, needsAttention }
  })

  // Stand 列表在最上面，一年的热力图在最下面
  return (
    <section aria-label="Stand 动态" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <div className={`space-y-8 ${roadmapPage}`}>
        <section aria-label="Stand 活动列表">
          <header className="mb-3 flex flex-wrap items-baseline justify-between gap-2">
            <h2 className="text-sm font-medium">Stand 列表</h2>
            <span aria-live="polite" className="text-xs text-text-muted">{standActivityRangeLabel(today, selection)}</span>
          </header>
          <ul className="space-y-0.5">
            {rows.map(({ stand, runCount, outputCount, liveStatus, needsAttention }) => (
              <li key={stand.id}>
                <Link to="/stands/$standId" params={{ standId: stand.id }}
                  className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-lg px-2 py-2.5 text-sm hover:bg-surface-muted">
                  <StandAvatar name={stand.name} character={stand.character} className="size-8" />
                  <span className="min-w-0 flex-1">
                    <span className="font-medium">{stand.name}</span>
                    {stand.global && <span className="ml-2 align-middle"><GlobalBadge /></span>}
                    {stand.description && <span className="ml-2 hidden text-xs text-text-muted sm:inline">{stand.description}</span>}
                  </span>
                  {liveStatus && (
                    <span className={needsAttention ? "text-xs text-primary" : "text-xs text-text-muted"}>{liveStatus}</span>
                  )}
                  <span className="flex shrink-0 gap-3 text-xs tabular-nums text-text-muted">
                    <span>运行 {runCount}</span>
                    <span>产出 {outputCount}</span>
                  </span>
                  <ChevronRight className="size-3.5 shrink-0 text-text-muted" aria-hidden />
                </Link>
              </li>
            ))}
          </ul>
        </section>
        <StandActivityCalendar today={today} selection={selection} onSelectRange={setSelection}
          runCount={(day) => rows.reduce((total, { activity }) => total + standRunCount(activity, day), 0)} />
      </div>
    </section>
  )
}
