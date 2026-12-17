import { useMemo } from "react"
import { create } from "zustand"
import { useInbox } from "@/api/queries"
import { toMillis } from "@/lib/time"
import type { InboxItem } from "@/types/api"
import { useStandRounds } from "./api"
import type { StandRound } from "./stands"
import type { StandDateRange } from "./StandActivityCalendar"

// Stand 的运行记录：它处理过的收件箱轮次。热力图、今天的数字、按日期回看都从这里算。

export const useStandActivityRange = create<{
  selection: StandDateRange
  setSelection: (selection: StandDateRange) => void
}>((set) => ({
  selection: { start: 0, end: 0 },
  setSelection: (selection) => set((state) => state.selection.start === selection.start && state.selection.end === selection.end
    ? state
    : { selection }),
}))

/** 距今天几天：0 今天，-1 昨天，与热力图的日期一致 */
export function dayOffset(at: string, today: Date) {
  const start = (time: number) => new Date(time).setHours(0, 0, 0, 0)
  return Math.round((start(toMillis(at)) - start(today.getTime())) / 86_400_000)
}

/** 这个 Stand 处理过的轮次，新的在前 */
export function standRuns(standId: string, inbox: InboxItem[], rounds: Record<string, StandRound>) {
  return inbox.filter(item => rounds[item.id]?.standIds.includes(standId))
    .sort((a, b) => toMillis(b.updated_at) - toMillis(a.updated_at))
}

const noInbox: InboxItem[] = []

export function useStandRuns(standId: string) {
  const inbox = useInbox().data ?? noInbox
  const rounds = useStandRounds()
  return useMemo(() => standRuns(standId, inbox, rounds), [standId, inbox, rounds])
}

/** 这一轮有没有留下产出：起草了或发出了回复 */
const hasOutput = (item: InboxItem) => item.status === "draft" || item.status === "sent"

export function standRunCount(runs: InboxItem[], day: number, today: Date) {
  return runs.filter(item => dayOffset(item.updated_at, today) === day).length
}

export function standWorkInRange(runs: InboxItem[], selection: StandDateRange, today: Date) {
  const inRange = runs.filter(item => {
    const day = dayOffset(item.updated_at, today)
    return day >= selection.start && day <= selection.end
  })
  return { runs: inRange, outputCount: inRange.filter(hasOutput).length }
}
