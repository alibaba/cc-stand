import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react"
import { createPortal } from "react-dom"
import { CalendarClock, ChevronLeft, ChevronRight, Clock, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

const WEEKDAYS = ["一", "二", "三", "四", "五", "六", "日"]
const QUICK_TIMES = ["09:30", "14:00", "18:00", "20:00"]

function clampInt(n: number, min: number, max: number): number {
  return Math.max(min, Math.min(max, n))
}

function pad(n: number): string {
  return String(n).padStart(2, "0")
}

function sameDay(a: Date, b: Date): boolean {
  return a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate()
}

function parseLocalValue(value: string): Date | null {
  if (!value) return null
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? null : d
}

function toLocalValue(d: Date): string {
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

function formatTriggerLabel(value: string): string {
  const d = parseLocalValue(value)
  if (!d) return ""
  const now = new Date()
  const tomorrow = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1)
  const timeStr = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  if (sameDay(d, now)) return `今天 ${timeStr}`
  if (sameDay(d, tomorrow)) return `明天 ${timeStr}`
  const yearPrefix = d.getFullYear() !== now.getFullYear() ? `${d.getFullYear()}年` : ""
  return `${yearPrefix}${d.getMonth() + 1}月${d.getDate()}日 ${timeStr}`
}

function buildMonthGrid(year: number, monthIndex: number): Date[] {
  const first = new Date(year, monthIndex, 1)
  const leading = (first.getDay() + 6) % 7
  const daysInMonth = new Date(year, monthIndex + 1, 0).getDate()
  const totalCells = Math.ceil((leading + daysInMonth) / 7) * 7
  return Array.from({ length: totalCells }, (_, idx) => new Date(year, monthIndex, idx - leading + 1))
}

function buildPresets(): { label: string; value: string }[] {
  const now = new Date()
  const today18 = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 18, 0)
  const firstPreset =
    now.getTime() < today18.getTime()
      ? { label: "今天 18:00", value: toLocalValue(today18) }
      : {
          label: "1小时后",
          value: toLocalValue(new Date(now.getTime() + 60 * 60 * 1000)),
        }
  const tomorrow10 = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 10, 0)
  const dayOfWeek = (now.getDay() + 6) % 7 // 0=Mon..6=Sun
  const daysUntilNextMon = 7 - dayOfWeek
  const nextMon10 = new Date(now.getFullYear(), now.getMonth(), now.getDate() + daysUntilNextMon, 10, 0)
  return [
    firstPreset,
    { label: "明天 10:00", value: toLocalValue(tomorrow10) },
    { label: "下周一 10:00", value: toLocalValue(nextMon10) },
  ]
}

export function DueDatePicker({
  value,
  onChange,
  ariaLabel = "截止时间",
}: {
  value: string
  onChange: (next: string) => void
  ariaLabel?: string
}) {
  const [open, setOpen] = useState(false)
  const triggerRef = useRef<HTMLButtonElement | null>(null)
  const popoverRef = useRef<HTMLDivElement | null>(null)
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null)

  const selectedDate = useMemo(() => parseLocalValue(value), [value])
  const [viewMonth, setViewMonth] = useState(() => {
    const base = selectedDate ?? new Date()
    return { year: base.getFullYear(), month: base.getMonth() }
  })

  // 打开面板时同步展示月份到当前已选日期
  useEffect(() => {
    if (!open) return
    const base = parseLocalValue(value) ?? new Date()
    setViewMonth({ year: base.getFullYear(), month: base.getMonth() })
  }, [open, value])

  // 计算浮层位置（通过 Portal 挂载到 body，避免被固定顶栏或滚动容器裁切）
  useLayoutEffect(() => {
    if (!open || !triggerRef.current) return
    const updatePosition = () => {
      const rect = triggerRef.current?.getBoundingClientRect()
      if (!rect) return
      const panelWidth = 284
      const panelHeight = 356
      const gap = 6
      const spaceBelow = window.innerHeight - rect.bottom
      const top =
        spaceBelow >= panelHeight + gap || spaceBelow >= rect.top
          ? Math.min(rect.bottom + gap, window.innerHeight - panelHeight - 8)
          : Math.max(8, rect.top - panelHeight - gap)
      const left = Math.max(8, Math.min(rect.left, window.innerWidth - panelWidth - 8))
      setPos({ top, left })
    }
    updatePosition()
    window.addEventListener("resize", updatePosition)
    window.addEventListener("scroll", updatePosition, true)
    return () => {
      window.removeEventListener("resize", updatePosition)
      window.removeEventListener("scroll", updatePosition, true)
    }
  }, [open])

  // 点击外部或按 Esc 关闭
  useEffect(() => {
    if (!open) return
    const handlePointerDown = (ev: MouseEvent) => {
      const target = ev.target as Node | null
      if (!target) return
      if (triggerRef.current?.contains(target) || popoverRef.current?.contains(target)) return
      setOpen(false)
    }
    const handleKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        ev.stopPropagation()
        setOpen(false)
      }
    }
    document.addEventListener("mousedown", handlePointerDown)
    document.addEventListener("keydown", handleKeyDown)
    return () => {
      document.removeEventListener("mousedown", handlePointerDown)
      document.removeEventListener("keydown", handleKeyDown)
    }
  }, [open])

  const today = useMemo(() => new Date(), [open])
  const presets = useMemo(() => buildPresets(), [open])
  const cells = useMemo(() => buildMonthGrid(viewMonth.year, viewMonth.month), [viewMonth.year, viewMonth.month])

  const currentHour = selectedDate ? pad(selectedDate.getHours()) : "18"
  const currentMinute = selectedDate ? pad(selectedDate.getMinutes()) : "00"

  const [hourDraft, setHourDraft] = useState(currentHour)
  const [minuteDraft, setMinuteDraft] = useState(currentMinute)

  useEffect(() => {
    setHourDraft(currentHour)
    setMinuteDraft(currentMinute)
  }, [currentHour, currentMinute, open])

  const applyDate = (day: Date) => {
    const h = clampInt(Number.parseInt(hourDraft, 10) || 0, 0, 23)
    const m = clampInt(Number.parseInt(minuteDraft, 10) || 0, 0, 59)
    const next = new Date(day.getFullYear(), day.getMonth(), day.getDate(), h, m)
    onChange(toLocalValue(next))
  }

  const applyTime = (hh: string | number, mm: string | number) => {
    const h = clampInt(typeof hh === "number" ? hh : Number.parseInt(hh, 10) || 0, 0, 23)
    const m = clampInt(typeof mm === "number" ? mm : Number.parseInt(mm, 10) || 0, 0, 59)
    const base = selectedDate ?? new Date()
    const next = new Date(base.getFullYear(), base.getMonth(), base.getDate(), h, m)
    setHourDraft(pad(h))
    setMinuteDraft(pad(m))
    onChange(toLocalValue(next))
  }

  const handleHourChange = (raw: string) => {
    const digits = raw.replace(/\D/g, "").slice(0, 2)
    setHourDraft(digits)
    if (digits !== "") {
      const h = clampInt(Number.parseInt(digits, 10), 0, 23)
      const m = clampInt(Number.parseInt(minuteDraft, 10) || 0, 0, 59)
      const base = selectedDate ?? new Date()
      onChange(toLocalValue(new Date(base.getFullYear(), base.getMonth(), base.getDate(), h, m)))
    }
  }

  const handleMinuteChange = (raw: string) => {
    const digits = raw.replace(/\D/g, "").slice(0, 2)
    setMinuteDraft(digits)
    if (digits !== "") {
      const h = clampInt(Number.parseInt(hourDraft, 10) || 0, 0, 23)
      const m = clampInt(Number.parseInt(digits, 10), 0, 59)
      const base = selectedDate ?? new Date()
      onChange(toLocalValue(new Date(base.getFullYear(), base.getMonth(), base.getDate(), h, m)))
    }
  }

  const stepMonth = (delta: number) => {
    setViewMonth((cur) => {
      const d = new Date(cur.year, cur.month + delta, 1)
      return { year: d.getFullYear(), month: d.getMonth() }
    })
  }

  const label = formatTriggerLabel(value)

  return (
    <>
      <div className="inline-flex items-center">
        <button
          ref={triggerRef}
          type="button"
          aria-label={ariaLabel}
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
          className={cn(
            "inline-flex h-7 cursor-pointer items-center gap-1.5 rounded-md px-2 text-xs transition-colors ring-1",
            label
              ? "bg-primary-soft/80 text-primary ring-primary/30 hover:bg-primary-soft"
              : "bg-background/80 text-text-secondary ring-border/60 hover:bg-surface hover:text-text-primary",
          )}
        >
          <CalendarClock className="size-3.5 shrink-0" aria-hidden />
          <span className="tabular-nums">{label || "截止时间"}</span>
          {label && (
            <span
              role="button"
              tabIndex={0}
              aria-label="清除截止时间"
              onClick={(ev) => {
                ev.stopPropagation()
                onChange("")
              }}
              onKeyDown={(ev) => {
                if (ev.key === "Enter" || ev.key === " ") {
                  ev.preventDefault()
                  ev.stopPropagation()
                  onChange("")
                }
              }}
              className="ml-0.5 rounded-sm p-0.5 hover:bg-primary/15"
            >
              <X className="size-3" aria-hidden />
            </span>
          )}
        </button>
      </div>

      {open &&
        pos &&
        createPortal(
          <div
            ref={popoverRef}
            role="dialog"
            aria-label="选择截止时间"
            style={{ top: pos.top, left: pos.left }}
            className="fixed z-50 w-[284px] rounded-xl border border-border bg-surface p-3 shadow-lg"
          >
            {/* 快捷预设 */}
            <div className="mb-2.5 flex flex-wrap gap-1.5">
              {presets.map((preset) => (
                <button
                  key={preset.label}
                  type="button"
                  onClick={() => {
                    onChange(preset.value)
                    setOpen(false)
                  }}
                  className={cn(
                    "cursor-pointer rounded-md px-2 py-1 text-[11px] font-medium transition-colors",
                    value === preset.value
                      ? "bg-primary text-primary-foreground"
                      : "bg-surface-muted/80 text-text-secondary hover:bg-primary-soft hover:text-primary",
                  )}
                >
                  {preset.label}
                </button>
              ))}
            </div>

            {/* 月份切换 */}
            <div className="mb-2 flex items-center justify-between px-1">
              <span className="text-xs font-medium text-text-primary tabular-nums">
                {viewMonth.year}年{viewMonth.month + 1}月
              </span>
              <div className="flex items-center gap-0.5">
                <button
                  type="button"
                  aria-label="上个月"
                  onClick={() => stepMonth(-1)}
                  className="grid size-6 cursor-pointer place-items-center rounded-md text-text-secondary hover:bg-surface-muted hover:text-text-primary"
                >
                  <ChevronLeft className="size-3.5" aria-hidden />
                </button>
                <button
                  type="button"
                  aria-label="下个月"
                  onClick={() => stepMonth(1)}
                  className="grid size-6 cursor-pointer place-items-center rounded-md text-text-secondary hover:bg-surface-muted hover:text-text-primary"
                >
                  <ChevronRight className="size-3.5" aria-hidden />
                </button>
              </div>
            </div>

            {/* 星期标题 + 日期网格 */}
            <div className="grid grid-cols-7 text-center text-[11px] text-text-muted">
              {WEEKDAYS.map((w) => (
                <div key={w} className="py-1 font-medium">{w}</div>
              ))}
            </div>
            <div className="grid grid-cols-7 gap-0.5 text-center">
              {cells.map((day) => {
                const inMonth = day.getMonth() === viewMonth.month
                const isToday = sameDay(day, today)
                const isSelected = selectedDate ? sameDay(day, selectedDate) : false
                return (
                  <button
                    key={day.toISOString()}
                    type="button"
                    onClick={() => applyDate(day)}
                    className={cn(
                      "mx-auto grid size-7 cursor-pointer place-items-center rounded-md text-xs tabular-nums transition-colors",
                      isSelected
                        ? "bg-primary font-medium text-primary-foreground"
                        : isToday
                          ? "font-medium text-primary ring-1 ring-primary/45 hover:bg-primary-soft"
                          : inMonth
                            ? "text-text-primary hover:bg-surface-muted"
                            : "text-text-muted/45 hover:bg-surface-muted/60",
                    )}
                  >
                    {day.getDate()}
                  </button>
                )
              })}
            </div>

            {/* 时间选择区 */}
            <div className="mt-2.5 space-y-2 border-t border-border/60 pt-2.5">
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1 text-[11px] text-text-muted">
                  <Clock className="size-3" aria-hidden />
                  时间
                </span>
                <div className="flex items-center gap-1">
                  <input
                    type="text"
                    inputMode="numeric"
                    maxLength={2}
                    aria-label="小时"
                    value={hourDraft}
                    onFocus={(e) => e.currentTarget.select()}
                    onChange={(e) => handleHourChange(e.target.value)}
                    onBlur={() => applyTime(hourDraft === "" ? 0 : hourDraft, minuteDraft === "" ? 0 : minuteDraft)}
                    onKeyDown={(e) => {
                      if (e.key === "ArrowUp") {
                        e.preventDefault()
                        const nextH = ((Number.parseInt(hourDraft, 10) || 0) + 1) % 24
                        applyTime(nextH, minuteDraft)
                      } else if (e.key === "ArrowDown") {
                        e.preventDefault()
                        const nextH = ((Number.parseInt(hourDraft, 10) || 0) + 23) % 24
                        applyTime(nextH, minuteDraft)
                      }
                    }}
                    className="h-7 w-10 rounded-md bg-surface-muted/70 text-center text-xs font-medium text-text-primary tabular-nums ring-1 ring-border/60 focus:bg-surface focus:outline-none focus:ring-primary/50"
                  />
                  <span className="text-xs font-medium text-text-muted">:</span>
                  <input
                    type="text"
                    inputMode="numeric"
                    maxLength={2}
                    aria-label="分钟"
                    value={minuteDraft}
                    onFocus={(e) => e.currentTarget.select()}
                    onChange={(e) => handleMinuteChange(e.target.value)}
                    onBlur={() => applyTime(hourDraft === "" ? 0 : hourDraft, minuteDraft === "" ? 0 : minuteDraft)}
                    onKeyDown={(e) => {
                      if (e.key === "ArrowUp") {
                        e.preventDefault()
                        const nextM = ((Number.parseInt(minuteDraft, 10) || 0) + 1) % 60
                        applyTime(hourDraft, nextM)
                      } else if (e.key === "ArrowDown") {
                        e.preventDefault()
                        const nextM = ((Number.parseInt(minuteDraft, 10) || 0) + 59) % 60
                        applyTime(hourDraft, nextM)
                      }
                    }}
                    className="h-7 w-10 rounded-md bg-surface-muted/70 text-center text-xs font-medium text-text-primary tabular-nums ring-1 ring-border/60 focus:bg-surface focus:outline-none focus:ring-primary/50"
                  />
                </div>
              </div>

              <div className="flex items-center gap-1">
                {QUICK_TIMES.map((t) => {
                  const [h, m] = t.split(":")
                  const active = selectedDate && currentHour === h && currentMinute === m
                  return (
                    <button
                      key={t}
                      type="button"
                      onClick={() => applyTime(h, m)}
                      className={cn(
                        "flex-1 cursor-pointer rounded-md py-1 text-[11px] tabular-nums transition-colors",
                        active
                          ? "bg-primary-soft font-medium text-primary"
                          : "bg-surface-muted/60 text-text-secondary hover:bg-surface-muted hover:text-text-primary",
                      )}
                    >
                      {t}
                    </button>
                  )
                })}
              </div>
            </div>

            {/* 底栏 */}
            <div className="mt-2.5 flex items-center justify-between border-t border-border/60 pt-2">
              <button
                type="button"
                onClick={() => {
                  onChange("")
                  setOpen(false)
                }}
                className="cursor-pointer text-xs text-text-muted hover:text-text-primary"
              >
                清除
              </button>
              <Button type="button" size="sm" onClick={() => setOpen(false)} className="h-6 px-2.5 text-xs">
                确定
              </Button>
            </div>
          </div>,
          document.body,
        )}
    </>
  )
}
