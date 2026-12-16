import { useMemo } from "react"
import { StandActivityCalendar, type StandDateRange } from "@/demo/roadmap/session-triggers/StandActivityCalendar"
import type { UsageResponse } from "@/types/usage"

const formatDay = new Intl.DateTimeFormat("en-CA", { timeZone: "Asia/Shanghai", year: "numeric", month: "2-digit", day: "2-digit" })
const number = new Intl.NumberFormat("zh-CN")

export function UsageHeatmap({ activity, until, selection, onSelectRange }: {
  activity: NonNullable<UsageResponse["activity"]>
  until: string
  selection: StandDateRange
  onSelectRange: (range: StandDateRange) => void
}) {
  const { today, records, maximum } = useMemo(() => {
    const [year, month, day] = formatDay.format(new Date(until)).split("-").map(Number)
    const today = new Date(year, month - 1, day, 12)
    const timestamp = Date.UTC(year, month - 1, day)
    const records = new Map(activity.map(record => {
      const [y, m, d] = record.date.split("-").map(Number)
      return [Math.round((Date.UTC(y, m - 1, d) - timestamp) / 86400000), record]
    }))
    return { today, records, maximum: Math.max(1, ...activity.map(day => day.total ?? 0)) }
  }, [activity, until])

  return <StandActivityCalendar today={today} title="用量热力图" selection={selection} onSelectRange={onSelectRange} year={today.getFullYear()}
    runCount={day => records.get(day)?.total ?? 0}
    isAvailable={day => records.get(day)?.total != null}
    describeValue={(day, count) => records.get(day)?.total == null ? "未采集" : `${number.format(count)} Token · ${records.get(day)!.turns} 轮`}
    levelForValue={value => value === 0 ? 0 : Math.max(1, Math.ceil(value / maximum * 4))} />
}
