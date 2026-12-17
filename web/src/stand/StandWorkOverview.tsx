import { useState } from "react"
import { Link, useNavigate } from "@tanstack/react-router"
import { useSubscriptions } from "@/api/queries"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import { useAllActivity } from "./activity"
import { ActivityList } from "./ConversationActivity"
import { StandFollowing } from "./StandFollowing"
import { standWorkInRange, useStandRuns } from "./stand-activity"

const todayOnly = { start: 0, end: 0 }
const recentCount = 3

// Stand 概览：今天的数字、待你处理、CC 给它的事、最近几条动态。按日期回看在「动态」标签里。
export function StandWorkOverview({ standId }: { standId: string }) {
  const [today] = useState(() => new Date())
  const { runs, outputCount } = standWorkInRange(useStandRuns(standId), todayOnly, today)
  const entries = useAllActivity().filter(entry => entry.standIds.includes(standId))
  const pending = entries.filter(entry => entry.status === "pending")
  const recent = entries.filter(entry => entry.status !== "pending").slice(0, recentCount)
  const subscriptions = useSubscriptions()
  const navigate = useNavigate()
  const focusRound = useAppStore((state) => state.setFocusedInboxId)
  const metrics = [
    { label: "运行", value: runs.length, unit: "次" },
    { label: "待你处理", value: pending.length, unit: "项", highlighted: pending.length > 0 },
    { label: "产出", value: outputCount, unit: "项" },
  ]

  return (
    <section aria-label="工作概览" className="space-y-8">
      <div className="rounded-xl bg-surface-muted/45 px-4 pb-4 pt-3 sm:px-5 sm:pb-5">
        <h3 className="mb-3 text-xs font-medium text-text-muted">今天</h3>
        <dl className="grid grid-cols-3 gap-2 sm:gap-5">
          {metrics.map(({ label, value, unit, highlighted }) => (
            <div key={label}>
              <dt className="text-xs text-text-muted">{label}</dt>
              <dd className={cn("mt-0.5 text-2xl font-semibold tabular-nums sm:text-3xl", highlighted && "text-primary")}>
                {value}<span className="ml-1 text-xs font-normal text-text-muted">{unit}</span>
              </dd>
            </div>
          ))}
        </dl>
      </div>

      <StandFollowing standId={standId} />

      <section aria-labelledby={`${standId}-activity`}>
        <header className="mb-2 flex items-baseline justify-between gap-2">
          <h3 id={`${standId}-activity`} className="text-sm font-semibold">最近动态</h3>
          <Link to="/stands/$standId/activity" params={{ standId }} className="text-xs text-text-secondary hover:text-primary">全部 ›</Link>
        </header>
        <ActivityList entries={[...pending, ...recent]} pendingCards
          conversationName={(id) => subscriptions.data?.find(sub => sub.id === id)?.name ?? id}
          onOpenReply={({ inboxId, subscriptionId }) => {
            focusRound(inboxId)
            void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId } })
          }}
          onOpenMission={({ missionId, subscriptionId }) =>
            void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId }, search: { mission: missionId } })} />
      </section>
    </section>
  )
}
