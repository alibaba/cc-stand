/** 解析 DingMessage / InboxItem 中的时间字段为毫秒时间戳 */
export function toMillis(value?: string | number): number {
  if (value === undefined || value === null || value === "") return 0
  if (typeof value === "number") return value
  const numeric = Number(value)
  if (Number.isFinite(numeric) && numeric > 0) return numeric

  const local = parseLocalDateTime(value)
  if (local) return local

  const n = Date.parse(value)
  return Number.isNaN(n) ? 0 : n
}

function parseLocalDateTime(value: string): number {
  const match = value
    .trim()
    .match(
      /^(\d{4})-(\d{1,2})-(\d{1,2})[ T](\d{1,2}):(\d{1,2})(?::(\d{1,2}))?$/,
    )
  if (!match) return 0
  const [, y, mo, d, h, mi, s = "0"] = match
  return new Date(
    Number(y),
    Number(mo) - 1,
    Number(d),
    Number(h),
    Number(mi),
    Number(s),
  ).getTime()
}

export function dingMessageMillis(message: {
  create_time_unix_milli?: number
  create_time?: string
}): number {
  return message.create_time_unix_milli && message.create_time_unix_milli > 0
    ? message.create_time_unix_milli
    : toMillis(message.create_time)
}

const timeFmt = new Intl.DateTimeFormat("zh-CN", {
  hour: "2-digit",
  minute: "2-digit",
})

const dateTimeFmt = new Intl.DateTimeFormat("zh-CN", {
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
})

const fullFmt = new Intl.DateTimeFormat("zh-CN", {
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
})

/** 当天显示 HH:mm，跨天显示 MM-dd HH:mm */
export function formatTime(value?: string | number): string {
  const ms = toMillis(value)
  if (!ms) return ""
  const d = new Date(ms)
  const now = new Date()
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  return sameDay ? timeFmt.format(d) : dateTimeFmt.format(d)
}

export function formatFullTime(value?: string | number): string {
  const ms = toMillis(value)
  if (!ms) return ""
  return fullFmt.format(new Date(ms))
}

/** 事件流时间：HH:mm:ss */
export function formatClock(value?: string | number): string {
  const ms = toMillis(value)
  if (!ms) return ""
  const d = new Date(ms)
  const p = (n: number) => String(n).padStart(2, "0")
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

/** 相对时间："刚刚"、"X 分钟前"、"X 小时前"、"昨天 HH:mm"、"MM-dd HH:mm" */
export function formatRelativeTime(value?: string | number): string {
  const ms = toMillis(value)
  if (!ms) return ""
  const now = Date.now()
  const diff = now - ms
  if (diff < 0) return timeFmt.format(new Date(ms))

  const sec = Math.floor(diff / 1000)
  if (sec < 60) return "刚刚"
  const min = Math.floor(sec / 60)
  if (min < 60) return `${min} 分钟前`
  const hr = Math.floor(min / 60)
  if (hr < 24) return `${hr} 小时前`
  const d = new Date(ms)
  const today = new Date()
  const isYesterday =
    today.getFullYear() === d.getFullYear() &&
    today.getMonth() === d.getMonth() &&
    today.getDate() - d.getDate() === 1
  if (isYesterday) return `昨天 ${timeFmt.format(d)}`
  return dateTimeFmt.format(d)
}
