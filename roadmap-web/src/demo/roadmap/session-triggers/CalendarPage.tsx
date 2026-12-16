import { useState } from "react"
import { Link, useRouterState } from "@tanstack/react-router"
import { ChevronLeft, ChevronRight } from "lucide-react"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"
import { RoadmapCapabilityLayout } from "./RoadmapCapabilityLayout"
import { roadmapPage, roadmapTitle } from "./layout"
import { CcStandMark } from "./CcStand"
import { reviewArtifacts, reviewPreparation } from "./background"
import { reviewStandId } from "./stands"
import { useStands } from "./api"

const weekdays = ["一", "二", "三", "四", "五", "六", "日"]
const monthFormat = new Intl.DateTimeFormat("zh-CN", { year: "numeric", month: "long" })
const dateFormat = new Intl.DateTimeFormat("zh-CN", { month: "long", day: "numeric", weekday: "long" })
const schedule: { time: string; title: string; standId?: string }[] = [
  { time: reviewPreparation.time, title: reviewPreparation.title, standId: reviewStandId },
  reviewArtifacts.event,
]

function startOfMonth(date: Date) {
  return new Date(date.getFullYear(), date.getMonth(), 1)
}

function calendarDays(month: Date) {
  const year = month.getFullYear()
  const index = month.getMonth()
  const leading = (month.getDay() + 6) % 7
  const lastDay = new Date(year, index + 1, 0).getDate()
  const cellCount = Math.ceil((leading + lastDay) / 7) * 7
  return Array.from({ length: cellCount }, (_, cell) => new Date(year, index, cell - leading + 1))
}

export function RoadmapCalendarPage() {
  const overview = useRouterState({ select: ({ location }) => location.pathname === "/calendar" })
  const [today] = useState(() => {
    const now = new Date()
    return new Date(now.getFullYear(), now.getMonth(), now.getDate())
  })
  const [month, setMonth] = useState(() => startOfMonth(today))
  const [selectedDay, setSelectedDay] = useState(today)
  const agendaDate = overview ? today : selectedDay
  const agenda = agendaDate.getTime() === today.getTime() ? schedule : []
  const stands = useStands()

  const selectDay = (date: Date) => {
    setSelectedDay(date)
    setMonth(startOfMonth(date))
  }

  const moveMonth = (offset: number) => {
    selectDay(new Date(month.getFullYear(), month.getMonth() + offset, 1))
  }

  return (
    <RoadmapCapabilityLayout kind="calendar">
      <div className={roadmapPage}>
        {overview ? (
          <header className="mb-6">
            <h1 className={roadmapTitle}>日历动态</h1>
            <p className="mt-2 text-sm text-text-muted">{dateFormat.format(today)}</p>
          </header>
        ) : (
          <>
            <header className="mb-6 flex flex-wrap items-center justify-between gap-2">
              <h1 className={`tabular-nums ${roadmapTitle}`} aria-live="polite">{monthFormat.format(month)}</h1>
              <div className="flex items-center gap-1">
                <Button type="button" variant="ghost" size="icon" aria-label="上个月" onClick={() => moveMonth(-1)}>
                  <ChevronLeft className="size-4" aria-hidden />
                </Button>
                <Button type="button" variant="ghost" size="sm" onClick={() => selectDay(today)}>今天</Button>
                <Button type="button" variant="ghost" size="icon" aria-label="下个月" onClick={() => moveMonth(1)}>
                  <ChevronRight className="size-4" aria-hidden />
                </Button>
              </div>
            </header>

            <div className="grid grid-cols-7 pb-2 text-center text-xs font-medium text-text-muted" aria-hidden>
              {weekdays.map((day) => <div key={day}>周{day}</div>)}
            </div>
            <div role="group" aria-label={`${monthFormat.format(month)}月历`}
              className="grid grid-cols-7 gap-px overflow-hidden rounded-md bg-border/40 ring-1 ring-border/40">
              {calendarDays(month).map((date) => {
                const inMonth = date.getMonth() === month.getMonth()
                const isToday = date.getTime() === today.getTime()
                const selected = date.getTime() === selectedDay.getTime()

                return (
                  <button key={date.getTime()} type="button" aria-pressed={selected} aria-current={isToday ? "date" : undefined}
                    aria-label={`${dateFormat.format(date)}${isToday ? "，2 项日程" : ""}`}
                    onClick={() => selectDay(date)}
                    className={cn(
                      "flex min-h-12 min-w-0 cursor-pointer flex-col gap-1 px-1 py-1 text-left hover:bg-surface-muted focus-visible:z-10 focus-visible:outline-2 focus-visible:outline-primary sm:min-h-20 sm:px-2 sm:py-1.5",
                      selected ? "bg-primary-soft" : "bg-surface",
                      inMonth ? "text-text-primary" : "text-text-muted",
                    )}>
                    <span className={cn(
                      "grid size-6 place-items-center rounded-full text-xs tabular-nums",
                      isToday && "bg-primary font-medium text-primary-foreground",
                    )}>{date.getDate()}</span>
                    {isToday && schedule.map(({ time, title }) => (
                      <span key={time} className="flex w-full min-w-0 items-center gap-1.5 px-1 text-[11px] text-primary">
                        <span className="size-1.5 shrink-0 rounded-full bg-primary" aria-hidden />
                        <span className="hidden truncate sm:block">{time} {title}</span>
                      </span>
                    ))}
                  </button>
                )
              })}
            </div>
          </>
        )}

        <section aria-label="当天日程" className="mt-6">
          <h2 className="mb-2 text-sm font-medium">{overview ? "今日日程" : dateFormat.format(agendaDate)}</h2>
          {agenda.length > 0 ? (
            <ol className="space-y-1">
              {agenda.map(({ time, title, standId }) => (
                <li key={time} className="flex flex-wrap items-baseline gap-x-3 gap-y-1 py-1 text-sm">
                  <time className="shrink-0 tabular-nums text-text-muted">{time}</time>
                  <span>{title}</span>
                  {standId && <Link to="/stands/$standId/following" params={{ standId }} className="rounded hover:underline">
                    <CcStandMark className="text-xs" label={`CC · ${stands.find(({ id }) => id === standId)?.name ?? standId}`} />
                  </Link>}
                </li>
              ))}
            </ol>
          ) : (
            <p className="text-sm text-text-muted">当天没有日程</p>
          )}
        </section>
      </div>
    </RoadmapCapabilityLayout>
  )
}
