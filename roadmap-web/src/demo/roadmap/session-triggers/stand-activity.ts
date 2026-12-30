import { create } from "zustand"
import { useInbox } from "@/api/queries"
import type { InboxItem } from "@/types/api"
import { useStandRounds } from "./api"
import { reviewArtifacts, reviewPreparation, reviewWorkHistory } from "./background"
import { reviewStandId, type StandRound } from "./stands"
import type { StandDateRange } from "./StandActivityCalendar"

export const useStandActivityRange = create<{
  selection: StandDateRange
  setSelection: (selection: StandDateRange) => void
}>((set) => ({
  selection: { start: 0, end: 0 },
  setSelection: (selection) => set((state) => state.selection.start === selection.start && state.selection.end === selection.end
    ? state
    : { selection }),
}))

/** 这个 Stand 最近处理的一轮：按处理记录找 */
export function latestStandRound(standId: string, inbox: InboxItem[], rounds: Record<string, StandRound>) {
  return inbox.filter(item => rounds[item.id]?.standIds.includes(standId))
    .sort((a, b) => b.updated_at.localeCompare(a.updated_at))[0]
}

export function useLatestStandRound(standId: string) {
  return latestStandRound(standId, useInbox().data ?? [], useStandRounds())
}

const roundTitle = (round: InboxItem) => round.status === "draft" ? "起草回复"
  : round.status === "sent" ? "已回复" : round.status === "ignored" ? "整理要点" : "处理消息"

export function standWorkActivity(standId: string, round?: InboxItem) {
  // 背景：评审 Stand 今天做过会前准备
  const hasPreparation = standId === reviewStandId

  return {
    todayRuns: [
      ...(hasPreparation ? [reviewPreparation.title] : []),
      ...(round ? [roundTitle(round)] : []),
    ],
    todayOutputs: (hasPreparation ? Object.keys(reviewArtifacts).length : 0) +
      Number(round?.status === "draft" || round?.status === "sent"),
    history: hasPreparation ? reviewWorkHistory : {},
  }
}

type StandWorkActivity = ReturnType<typeof standWorkActivity>

export function standRunCount(activity: StandWorkActivity, day: number) {
  return day === 0 ? activity.todayRuns.length : activity.history[day]?.runs.length ?? 0
}

export function standWorkInRange(activity: StandWorkActivity, selection: StandDateRange) {
  const historyDays = Object.keys(activity.history).map(Number)
    .filter((day) => day >= selection.start && day <= selection.end)
    .sort((a, b) => b - a)
  const includesToday = selection.end === 0
  const historicalOutputs = historyDays.flatMap((day) =>
    (activity.history[day]?.outputs ?? []).map((output) => ({ ...output, day })),
  )
  const runs = [
    ...(includesToday ? activity.todayRuns.map((title) => ({ title, day: 0 })) : []),
    ...historyDays.flatMap((day) => (activity.history[day]?.runs ?? []).map((title) => ({ title, day }))),
  ]
  return { runs, historicalOutputs, outputCount: historicalOutputs.length + (includesToday ? activity.todayOutputs : 0) }
}
