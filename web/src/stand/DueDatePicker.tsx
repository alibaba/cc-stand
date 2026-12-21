import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react"
import { createPortal } from "react-dom"
import { CalendarClock, ChevronLeft, ChevronRight, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

const WEEKDAYS = ["一", "二", "三", "四", "五", "六", "日"]
const HOURS = Array.from({ length: 24 }, (_, i) => String(i).padStart(2, "0"))
const MINUTES = Array.from({ length: 60 }, (_, i) => String(i).padStart(2, "0"))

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
  const dayOfWeek = (now.getDay() + 6) % 7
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
  const hourListRef = useRef<HTMLDivElement | null>(null)
  const minuteListRef = useRef<HTMLDivElement | null>(null)
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null)

  const selectedDate = useMemo(() => parseLocalValue(value), [value])
  const [viewMonth, setViewMonth] = useState(() => {
    const base = selectedDate ?? new Date()
    return { year: base.getFullYear(), month: base.getMonth() }
  })

  const currentHour = selectedDate ? pad(selectedDate.getHours()) : "18"
  const currentMinute = selectedDate ? pad(selectedDate.getMinutes()) : "00"

  // 打开面板时同步展示月份，并将当前选中时/分滚入可视区
  useEffect(() => {
    if (!open) return
    const base = parseLocalValue(value) ?? new Date()
    setViewMonth({ year: base.getFullYear(), month: base.getMonth() })
    const raf = window.requestAnimationFrame(() => {
      const hEl = hourListRef.current?.querySelector<HTMLElement>(`[data-hour="${currentHour}"]`)
      const mEl = minuteListRef.current?.querySelector<HTMLElement>(`[data-minute="${currentMinute}"]`)
      hEl?.scrollIntoView?.({ block: "center" })
      mEl?.scrollIntoView?.({ block: "center" })
    })
    return () => window.cancelAnimationFrame(raf)
  }, [open])

  // 计算浮层位置（通过 Portal 挂载到 body，避免被顶栏或滚动容器裁切）
  useLayoutEffect(() => {
    if (!open || !triggerRef.current) return
    const updatePosition = () => {
      const rect = triggerRef.current?.getBoundingClientRect()
      if (!rect) return
      const panelWidth = 388
      const panelHeight = 336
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

  const applyDate = (day: Date) => {
    const next = new Date(day.getFullYear(), day.getMonth(), day.getDate(), Number(currentHour), Number(currentMinute))
    onChange(toLocalValue(next))
  }

  const applyTime = (hh: string, mm: string) => {
    const base = selectedDate ?? new Date()
    const next = new Date(base.getFullYear(), base.getMonth(), base.getDate(), Number(hh), Number(mm))
    onChange(toLocalValue(next))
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
            className="fixed z-50 w-[388px] overflow-hidden rounded-xl border border-border bg-surface shadow-lg"
          >
            {/* 顶部快捷预设 */}
            <div className="flex flex-wrap items-center gap-1.5 border-b border-border/60 bg-surface-muted/30 px-3 py-2">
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
                      : "bg-surface text-text-secondary ring-1 ring-border/60 hover:border-primary/40 hover:bg-primary-soft hover:text-primary",
                  )}
                >
                  {preset.label}
                </button>
              ))}
            </div>

            {/* 主体：左侧月历 + 右侧可滚动 00-23 时 / 00-59 分双列选择器 */}
            <div className="flex">
              <div className="w-[252px] shrink-0 p-3">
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
              </div>

              {/* 右侧时/分双列下拉滚动选择（00-23 / 00-59 全覆盖） */}
              <div className="flex min-w-0 flex-1 flex-col border-l border-border/60">
                <div className="grid grid-cols-2 border-b border-border/50 py-1.5 text-center text-[11px] font-medium text-text-muted">
                  <span>时</span>
                  <span>分</span>
                </div>
                <div className="grid h-[218px] grid-cols-2 divide-x divide-border/40">
                  <div
                    ref={hourListRef}
                    role="listbox"
                    aria-label="选择小时"
                    className="overflow-y-auto overscroll-contain p-1"
                  >
                    {HOURS.map((h) => {
                      const active = currentHour === h && Boolean(selectedDate)
                      return (
                        <button
                          key={h}
                          type="button"
                          role="option"
                          aria-selected={active}
                          data-hour={h}
                          onClick={() => applyTime(h, currentMinute)}
                          className={cn(
                            "flex h-7 w-full cursor-pointer items-center justify-center rounded-md text-xs tabular-nums transition-colors",
                            active
                              ? "bg-primary font-medium text-primary-foreground"
                              : currentHour === h
                                ? "bg-primary-soft/70 font-medium text-primary"
                                : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
                          )}
                        >
                          {h}
                        </button>
                      )
                    })}
                  </div>
                  <div
                    ref={minuteListRef}
                    role="listbox"
                    aria-label="选择分钟"
                    className="overflow-y-auto overscroll-contain p-1"
                  >
                    {MINUTES.map((m) => {
                      const active = currentMinute === m && Boolean(selectedDate)
                      return (
                        <button
                          key={m}
                          type="button"
                          role="option"
                          aria-selected={active}
                          data-minute={m}
                          onClick={() => applyTime(currentHour, m)}
                          className={cn(
                            "flex h-7 w-full cursor-pointer items-center justify-center rounded-md text-xs tabular-nums transition-colors",
                            active
                              ? "bg-primary font-medium text-primary-foreground"
                              : currentMinute === m
                                ? "bg-primary-soft/70 font-medium text-primary"
                                : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
                          )}
                        >
                          {m}
                        </button>
                      )
                    })}
                  </div>
                </div>
              </div>
            </div>

            {/* 底栏：清除 / 此刻 / 确定 */}
            <div className="flex items-center justify-between border-t border-border/60 bg-surface-muted/25 px-3 py-2">
              <div className="flex items-center gap-3 text-xs">
                <button
                  type="button"
                  onClick={() => {
                    onChange("")
                    setOpen(false)
                  }}
                  className="cursor-pointer text-text-muted hover:text-text-primary"
                >
                  清除
                </button>
                <button
                  type="button"
                  onClick={() => {
                    onChange(toLocalValue(new Date()))
                    setOpen(false)
                  }}
                  className="cursor-pointer text-primary hover:underline"
                >
                  此刻
                </button>
              </div>
              <Button type="button" size="sm" onClick={() => setOpen(false)} className="h-6 px-3 text-xs">
                确定
              </Button>
            </div>
          </div>,
          document.body,
        )}
    </>
  )
}
