import { memo, useMemo, useRef } from "react"
import { cn } from "@/lib/utils"

const weekdayCount = 7
const dateLabel = new Intl.DateTimeFormat("zh-CN", { month: "long", day: "numeric", weekday: "long" })
const monthLabel = new Intl.DateTimeFormat("zh-CN", { month: "short" })
const intensities = ["bg-surface-muted", "bg-primary/25", "bg-primary/50", "bg-primary/75", "bg-primary"] as const
const weekdays = ["一", "", "三", "", "五", "", "日"]

function standActivityDate(today: Date, offset: number) {
  const date = new Date(today)
  date.setDate(date.getDate() + offset)
  return date
}

export function standActivityDateLabel(today: Date, offset: number) {
  return dateLabel.format(standActivityDate(today, offset))
}

export type StandDateRange = { start: number; end: number }

export function standActivityRangeLabel(today: Date, { start, end }: StandDateRange) {
  const endLabel = end === 0 ? "今天" : standActivityDateLabel(today, end)
  return start === end ? endLabel : `${standActivityDateLabel(today, start)} – ${endLabel}`
}

const DayCell = memo(function DayCell({ day, label, level, selected, disabled }: {
  day: number
  label: string
  level: number
  selected: boolean
  disabled: boolean
}) {
  return (
    <button data-day={day} type="button" title={label} aria-label={label} aria-pressed={selected} disabled={disabled}
      className={cn("aspect-square w-full cursor-pointer rounded-[2px] hover:enabled:ring-1 hover:enabled:ring-primary focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-primary aria-pressed:ring-1 aria-pressed:ring-inset aria-pressed:ring-text-primary/75 disabled:cursor-default disabled:opacity-35",
        intensities[Math.max(0, Math.min(level, intensities.length - 1))])} />
  )
})

export function StandActivityCalendar({ today, selection, runCount, onSelectRange,
  title = "运行热力图", describeValue = (_day, count) => `运行 ${count} 次`,
  levelForValue = (value) => value, isAvailable = () => true, year,
}: {
  today: Date
  selection: StandDateRange
  runCount: (day: number) => number
  onSelectRange: (range: StandDateRange) => void
  title?: string
  describeValue?: (day: number, count: number) => string
  levelForValue?: (value: number) => number
  isAvailable?: (day: number) => boolean
  year?: number
}) {
  const { weeks, days } = useMemo(() => {
    const todayStamp = Date.UTC(today.getFullYear(), today.getMonth(), today.getDate())
    const firstDay = year === undefined ? -364 : Math.round((Date.UTC(year, 0, 1) - todayStamp) / 86400000)
    const lastDay = year === undefined ? 0 : Math.round((Date.UTC(year, 11, 31) - todayStamp) / 86400000)
    const start = firstDay - ((standActivityDate(today, firstDay).getDay() + 6) % weekdayCount)
    const weekCount = Math.ceil((lastDay - start + 1) / weekdayCount)
    const weeks = Array.from({ length: weekCount }, (_, week) =>
      standActivityDate(today, Math.min(lastDay, start + week * weekdayCount + weekdayCount - 1)),
    )
    const days = Array.from({ length: weekCount * weekdayCount }, (_, index) => {
      const day = start + index
      const label = day < firstDay || day > lastDay ? null :
        `${standActivityDateLabel(today, day)}${day === 0 ? "（今天）" : ""}`
      return { day, label }
    })
    return { weeks, days }
  }, [today, year])
  const anchor = useRef(selection.start)
  const drag = useRef<{ pointerId: number; day: number; lastDay: number } | null>(null)

  function selectRange(from: number, to: number) {
    onSelectRange({ start: Math.min(from, to), end: Math.max(from, to) })
  }

  function dayAt(target: EventTarget | null) {
    const button = target instanceof Element ? target.closest<HTMLButtonElement>("button[data-day]") : null
    const day = button && !button.disabled ? button.getAttribute("data-day") : null
    return day == null ? undefined : Number(day)
  }

  return (
    <section aria-label={title} className="min-w-0">
      <div className="mb-3 flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <h3 className="text-sm font-semibold">{title}</h3>
        <span className="text-xs text-text-muted">{year === undefined ? "过去一年" : `${year} 年`}</span>
        {selection.start !== 0 && (
          <button type="button" onClick={() => { anchor.current = 0; selectRange(0, 0) }}
            className="ml-auto rounded-sm text-xs text-primary hover:underline">
            回到今天
          </button>
        )}
      </div>
      {/* 一年的格子随容器宽度缩放，不横向滚动 */}
      <div className="px-1 pb-1">
        <div className="grid grid-cols-[1rem_minmax(0,1fr)] gap-x-1.5">
          <div aria-hidden />
          <div className="grid h-5 grid-flow-col auto-cols-fr gap-0.5 text-[10px] tabular-nums text-text-muted" aria-hidden>
            {weeks.map((week, index) => (
              <span key={index} className="whitespace-nowrap">
                {index === 0 || week.getMonth() !== weeks[index - 1].getMonth() ? monthLabel.format(week) : null}
              </span>
            ))}
          </div>
          <div className="grid grid-rows-7 gap-0.5 bg-background text-center text-[9px] text-text-muted" aria-hidden>
            {weekdays.map((day, index) => <span key={index} className="grid place-items-center">{day}</span>)}
          </div>
          <div className="grid select-none grid-flow-col auto-cols-fr grid-rows-7 gap-0.5"
            onClick={(event) => {
              const day = dayAt(event.target)
              if (day === undefined) return
              if (!event.shiftKey) anchor.current = day
              selectRange(anchor.current, day)
            }}
            onPointerDown={(event) => {
              if (event.button !== 0 || event.pointerType === "touch" || event.shiftKey) return
              const day = dayAt(event.target)
              if (day !== undefined) drag.current = { pointerId: event.pointerId, day, lastDay: day }
            }}
            onPointerMove={(event) => {
              const gesture = drag.current
              if (!gesture || gesture.pointerId !== event.pointerId || (event.buttons & 1) === 0) return
              const day = dayAt(document.elementFromPoint(event.clientX, event.clientY))
              if (day === undefined || day === gesture.lastDay) return
              gesture.lastDay = day
              const grid = event.currentTarget
              if (!grid.hasPointerCapture(event.pointerId)) {
                grid.setPointerCapture(event.pointerId)
                anchor.current = gesture.day
              }
              selectRange(gesture.day, day)
            }}
            onPointerUp={() => { drag.current = null }}
            onPointerCancel={() => { drag.current = null }}
            onLostPointerCapture={() => { drag.current = null }}>
            {days.map(({ day, label }) => {
              if (!label) return <span key={day} className="aspect-square w-full" aria-hidden />
              const count = runCount(day)
              return <DayCell key={day} day={day} label={`${label}，${describeValue(day, count)}`}
                level={levelForValue(count)} disabled={!isAvailable(day)} selected={day >= selection.start && day <= selection.end} />
            })}
          </div>
        </div>
      </div>
      <div className="mt-2 flex items-center gap-1 text-[10px] text-text-muted" aria-hidden>
        少
        {intensities.map((color) => <span key={color} className={cn("size-2.5 rounded-[2px]", color)} />)}
        多
      </div>
    </section>
  )
}
