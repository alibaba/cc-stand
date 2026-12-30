import type { CCSchedule } from "@/api/stands"

const runTime = new Intl.DateTimeFormat("zh-CN", {
  month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit",
})

export function timerTime(value: string, schedule?: CCSchedule) {
  const date = new Date(value)
  const year = date.getFullYear() === new Date().getFullYear() ? "" : date.getFullYear() + "/"
  const seconds = schedule?.interval_seconds ? ":" + String(date.getSeconds()).padStart(2, "0") : ""
  return year + runTime.format(date) + seconds
}

export const weekdays = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"]
export const frequencies = { once: "仅一次", interval: "固定间隔", daily: "每天", weekdays: "周一至周五", weekly: "每周", cron: "自定义 Cron" }
export const intervalUnits = { 秒: 1, 分钟: 60, 小时: 3600 }
export type TimerDraft = {
  interval: string
  unit: keyof typeof intervalUnits
  frequency: keyof typeof frequencies
  time: string
  weekday: string
  onceAt: string
  cron: string
}

// 只识别表单能无损表达的简写。其他周期保留原表达式，下一次触发由服务端计算。
export function timerDraft(schedule?: CCSchedule): TimerDraft {
  const seconds = schedule?.interval_seconds ?? 60
  const unit = seconds % 3600 === 0 ? "小时" : seconds % 60 === 0 ? "分钟" : "秒"
  const cron = schedule?.cron_expr ?? ""
  const onceAt = schedule?.once_at ?? ""
  const match = /^(\d{1,2}) (\d{1,2}) \* \* (\*|1-5|[0-6])$/.exec(cron)
  const day = match?.[3]
  let frequency: TimerDraft["frequency"] = "daily"
  if (onceAt) frequency = "once"
  else if (schedule?.interval_seconds) frequency = "interval"
  else if (cron && !match) frequency = "cron"
  else if (day === "1-5") frequency = "weekdays"
  else if (day && day !== "*") frequency = "weekly"
  return {
    frequency, interval: String(seconds / intervalUnits[unit]), unit,
    time: match ? match[2].padStart(2, "0") + ":" + match[1].padStart(2, "0") : "18:00",
    weekday: frequency === "weekly" && day ? day : "1",
    onceAt, cron,
  }
}

export function timerSchedule(draft: TimerDraft): CCSchedule | undefined {
  const { frequency, time, weekday, onceAt, cron } = draft
  if (frequency === "interval") {
    const count = Number(draft.interval)
    if (!Number.isSafeInteger(count) || count <= 0) return
    return { interval_seconds: count * intervalUnits[draft.unit] }
  }
  if (frequency === "once") return onceAt ? { once_at: onceAt } : undefined
  if (frequency === "cron") return cron.trim() ? { cron_expr: cron.trim() } : undefined
  if (!time) return
  const [hour, minute] = time.split(":").map(Number)
  const day = frequency === "weekly" ? weekday : frequency === "weekdays" ? "1-5" : "*"
  return { cron_expr: [minute, hour, "*", "*", day].join(" ") }
}

export function scheduleLabel(schedule: CCSchedule) {
  const { frequency, time, weekday, onceAt, cron, interval, unit } = timerDraft(schedule)
  if (frequency === "interval") return `每隔 ${interval} ${unit}`
  if (frequency === "once") return "仅一次 · " + timerTime(onceAt)
  if (frequency === "cron") return "定时 · " + cron
  return (frequency === "weekly" ? "每" + weekdays[Number(weekday)] : frequencies[frequency]) + " " + time
}
