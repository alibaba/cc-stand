import { useMemo, useState, type FormEvent } from "react"
import { Link } from "@tanstack/react-router"
import { ChevronLeft, ChevronRight, MapPin, Pencil, Plus, RefreshCw, Trash2, Users, Video } from "lucide-react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { CopyableError } from "@/components/ui/copyable-error"
import { cn } from "@/lib/utils"
import { pageBody, pageTitle } from "./layout"
import type { CalendarEvent } from "./plugins"
import { useCalendarEvents, useCreateCalendarEvent, useDeleteCalendarEvent, usePlugins, useUpdateCalendarEvent } from "./api"

const weekdays = ["一", "二", "三", "四", "五", "六", "日"]
const monthFormat = new Intl.DateTimeFormat("zh-CN", { year: "numeric", month: "long" })
const dateFormat = new Intl.DateTimeFormat("zh-CN", { month: "long", day: "numeric", weekday: "long" })
const timeFormat = new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit", hour12: false })

function startOfDay(date: Date) {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate())
}

function startOfMonth(date: Date) {
  return new Date(date.getFullYear(), date.getMonth(), 1)
}

function dateKey(date: Date) {
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`
}

function toRFC3339(date: Date) {
  const offsetMin = -date.getTimezoneOffset()
  const sign = offsetMin >= 0 ? "+" : "-"
  const abs = Math.abs(offsetMin)
  const hh = String(Math.floor(abs / 60)).padStart(2, "0")
  const mm = String(abs % 60).padStart(2, "0")
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}${sign}${hh}:${mm}`
}

function calendarDays(month: Date) {
  const year = month.getFullYear()
  const index = month.getMonth()
  const leading = (month.getDay() + 6) % 7
  const lastDay = new Date(year, index + 1, 0).getDate()
  const cellCount = Math.ceil((leading + lastDay) / 7) * 7
  return Array.from({ length: cellCount }, (_, cell) => new Date(year, index, cell - leading + 1))
}

function eventDayKey(ev: CalendarEvent): string {
  if (!ev.start) return ""
  if (/^\d{4}-\d{2}-\d{2}$/.test(ev.start)) return ev.start
  const d = new Date(ev.start)
  return Number.isNaN(d.getTime()) ? ev.start.slice(0, 10) : dateKey(d)
}

function eventTimeLabel(ev: CalendarEvent): string {
  if (ev.is_all_day || (/^\d{4}-\d{2}-\d{2}$/.test(ev.start) && /^\d{4}-\d{2}-\d{2}$/.test(ev.end))) {
    return "全天"
  }
  const s = new Date(ev.start)
  const e = new Date(ev.end)
  if (Number.isNaN(s.getTime())) return ev.start
  if (Number.isNaN(e.getTime())) return timeFormat.format(s)
  return `${timeFormat.format(s)} - ${timeFormat.format(e)}`
}

function eventShortTime(ev: CalendarEvent): string {
  if (ev.is_all_day || /^\d{4}-\d{2}-\d{2}$/.test(ev.start)) return "全天"
  const s = new Date(ev.start)
  return Number.isNaN(s.getTime()) ? "" : timeFormat.format(s)
}

export function CalendarPage() {
  const plugins = usePlugins()
  const calPlugin = plugins.find(({ id }) => id === "calendar")
  const pluginActive = Boolean(calPlugin?.installed && calPlugin?.enabled && (!calPlugin.status || calPlugin.status === "active"))

  const [today] = useState(() => startOfDay(new Date()))
  const [month, setMonth] = useState(() => startOfMonth(today))
  const [selectedDay, setSelectedDay] = useState(today)

  const [createOpen, setCreateOpen] = useState(false)
  const [editing, setEditing] = useState<CalendarEvent | null>(null)
  const [deleting, setDeleting] = useState<CalendarEvent | null>(null)
  const [title, setTitle] = useState("")
  const [isAllDay, setIsAllDay] = useState(false)
  const [eventDate, setEventDate] = useState(() => dateKey(today))
  const [startTime, setStartTime] = useState("10:00")
  const [endTime, setEndTime] = useState("11:00")
  const [location, setLocation] = useState("")
  const [description, setDescription] = useState("")
  const [addOnlineMeeting, setAddOnlineMeeting] = useState(false)

  const days = useMemo(() => calendarDays(month), [month])
  const rangeStart = useMemo(() => toRFC3339(days[0]), [days])
  const rangeEnd = useMemo(() => {
    const last = days[days.length - 1]
    return toRFC3339(new Date(last.getFullYear(), last.getMonth(), last.getDate(), 23, 59, 59))
  }, [days])

  const eventsQuery = useCalendarEvents(rangeStart, rangeEnd, pluginActive)
  const createEvent = useCreateCalendarEvent()
  const updateEvent = useUpdateCalendarEvent()
  const deleteEvent = useDeleteCalendarEvent()

  const eventsByDay = useMemo(() => {
    const map = new Map<string, CalendarEvent[]>()
    for (const ev of eventsQuery.events) {
      const key = eventDayKey(ev)
      if (!key) continue
      const list = map.get(key) ?? []
      list.push(ev)
      map.set(key, list)
    }
    for (const list of map.values()) {
      list.sort((a, b) => a.start.localeCompare(b.start))
    }
    return map
  }, [eventsQuery.events])

  if (!pluginActive) {
    return (
      <section className="min-h-0 min-w-0 flex-1 overflow-y-auto bg-background">
        <div className={cn("space-y-4", pageBody)}>
          <h1 className={pageTitle}>日历</h1>
          <div className="rounded-xl border border-border/60 bg-surface-muted/40 p-6 text-sm text-text-secondary">
            <p>「日历」插件尚未安装或已停用。</p>
            <Link
              to="/plugins"
              className="mt-3 inline-flex h-8 items-center rounded-md bg-primary px-3 text-xs font-medium text-primary-foreground hover:opacity-90"
            >
              前往插件页安装
            </Link>
          </div>
        </div>
      </section>
    )
  }

  const selectDay = (date: Date) => {
    setSelectedDay(date)
    setMonth(startOfMonth(date))
  }

  const moveMonth = (offset: number) => {
    selectDay(new Date(month.getFullYear(), month.getMonth() + offset, 1))
  }

  const openCreateForSelected = () => {
    setEditing(null)
    setTitle("")
    setIsAllDay(false)
    setEventDate(dateKey(selectedDay))
    setStartTime("10:00")
    setEndTime("11:00")
    setLocation("")
    setDescription("")
    setAddOnlineMeeting(false)
    setCreateOpen(true)
  }

  const openEditEvent = (ev: CalendarEvent) => {
    setEditing(ev)
    setTitle(ev.title)
    const allDay = Boolean(ev.is_all_day || /^\d{4}-\d{2}-\d{2}$/.test(ev.start))
    setIsAllDay(allDay)
    setEventDate(eventDayKey(ev) || dateKey(selectedDay))
    if (!allDay) {
      const s = new Date(ev.start)
      const e = new Date(ev.end)
      const pad = (n: number) => String(n).padStart(2, "0")
      setStartTime(Number.isNaN(s.getTime()) ? "10:00" : `${pad(s.getHours())}:${pad(s.getMinutes())}`)
      setEndTime(Number.isNaN(e.getTime()) ? "11:00" : `${pad(e.getHours())}:${pad(e.getMinutes())}`)
    }
    setLocation(ev.location ?? "")
    setDescription(ev.description ?? "")
    setAddOnlineMeeting(false)
    setCreateOpen(true)
  }

  const handleCreate = (event: FormEvent) => {
    event.preventDefault()
    const cleanTitle = title.trim()
    if (!cleanTitle || !eventDate) return

    let start = ""
    let end = ""
    if (isAllDay) {
      start = eventDate
      const [y, m, d] = eventDate.split("-").map(Number)
      const nextDay = new Date(y, m - 1, d + 1)
      end = dateKey(nextDay)
    } else {
      const s = new Date(`${eventDate}T${startTime}:00`)
      const e = new Date(`${eventDate}T${endTime}:00`)
      if (Number.isNaN(s.getTime()) || Number.isNaN(e.getTime()) || e <= s) {
        toast.error("结束时间必须晚于开始时间")
        return
      }
      start = toRFC3339(s)
      end = toRFC3339(e)
    }

    if (editing) {
      updateEvent.mutate(
        {
          eventId: editing.id,
          title: cleanTitle,
          start,
          end,
          is_all_day: isAllDay,
          location: location.trim() || undefined,
          description: description.trim() || undefined,
        },
        {
          onSuccess: () => {
            toast.success("已更新钉钉日程")
            setEditing(null)
            setCreateOpen(false)
          },
        },
      )
      return
    }

    createEvent.mutate(
      {
        title: cleanTitle,
        start,
        end,
        is_all_day: isAllDay,
        location: location.trim() || undefined,
        description: description.trim() || undefined,
        add_online_meeting: isAllDay ? false : addOnlineMeeting,
      },
      {
        onSuccess: () => {
          toast.success("已创建钉钉日程")
          setTitle("")
          setLocation("")
          setDescription("")
          setCreateOpen(false)
        },
      },
    )
  }

  const handleConfirmDelete = () => {
    if (!deleting) return
    const target = deleting
    deleteEvent.mutate(target.id, {
      onSuccess: () => {
        toast.success(`已取消日程「${target.title}」`)
        setDeleting(null)
      },
    })
  }

  const selectedKey = dateKey(selectedDay)
  const agenda = eventsByDay.get(selectedKey) ?? []

  return (
    <section aria-labelledby="calendar-title" className="min-h-0 min-w-0 flex-1 overflow-y-auto bg-background">
      <div className={cn("space-y-6", pageBody)}>
        <header className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h1 id="calendar-title" className={cn("tabular-nums", pageTitle)} aria-live="polite">
              {monthFormat.format(month)}
            </h1>
            <p className="mt-0.5 text-xs text-text-muted">实时同步你的钉钉主日历，支持查看、新建、改时间与取消日程。</p>
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            <Button type="button" variant="ghost" size="icon" aria-label="上个月" onClick={() => moveMonth(-1)}>
              <ChevronLeft className="size-4" aria-hidden />
            </Button>
            <Button type="button" variant="ghost" size="sm" onClick={() => selectDay(today)}>
              今天
            </Button>
            <Button type="button" variant="ghost" size="icon" aria-label="下个月" onClick={() => moveMonth(1)}>
              <ChevronRight className="size-4" aria-hidden />
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={eventsQuery.isFetching}
              onClick={() => void eventsQuery.refetch()}
            >
              <RefreshCw className={cn("mr-1 size-3.5", eventsQuery.isFetching && "animate-spin")} aria-hidden />
              刷新
            </Button>
            <Button type="button" size="sm" onClick={openCreateForSelected}>
              <Plus className="mr-1 size-4" aria-hidden />
              新建日程
            </Button>
          </div>
        </header>

        {eventsQuery.error && (
          <CopyableError
            copyText={eventsQuery.error instanceof Error ? eventsQuery.error.message : String(eventsQuery.error)}
            className="rounded-lg border border-danger/30 bg-danger-soft px-3 py-2 text-xs text-danger"
          >
            读取钉钉日程失败：{eventsQuery.error instanceof Error ? eventsQuery.error.message : String(eventsQuery.error)}
          </CopyableError>
        )}

        <div>
          <div className="grid grid-cols-7 pb-2 text-center text-xs font-medium text-text-muted" aria-hidden>
            {weekdays.map((day) => (
              <div key={day}>周{day}</div>
            ))}
          </div>
          <div
            role="group"
            aria-label={`${monthFormat.format(month)}月历`}
            className="grid grid-cols-7 gap-px overflow-hidden rounded-lg bg-border/40 ring-1 ring-border/40"
          >
            {days.map((date) => {
              const key = dateKey(date)
              const dayEvents = eventsByDay.get(key) ?? []
              const inMonth = date.getMonth() === month.getMonth()
              const isToday = key === dateKey(today)
              const selected = key === selectedKey

              return (
                <button
                  key={key}
                  type="button"
                  aria-pressed={selected}
                  aria-current={isToday ? "date" : undefined}
                  aria-label={`${dateFormat.format(date)}${dayEvents.length ? `，${dayEvents.length} 项日程` : ""}`}
                  onClick={() => selectDay(date)}
                  className={cn(
                    "flex min-h-14 min-w-0 cursor-pointer flex-col gap-1 px-1 py-1 text-left transition-colors hover:bg-surface-muted focus-visible:z-10 focus-visible:outline-2 focus-visible:outline-primary sm:min-h-24 sm:px-2 sm:py-1.5",
                    selected ? "bg-primary-soft/80" : "bg-surface",
                    inMonth ? "text-text-primary" : "text-text-muted/60",
                  )}
                >
                  <span
                    className={cn(
                      "grid size-6 place-items-center rounded-full text-xs tabular-nums",
                      isToday && "bg-primary font-medium text-primary-foreground",
                    )}
                  >
                    {date.getDate()}
                  </span>
                  {dayEvents.slice(0, 2).map((ev) => (
                    <span
                      key={ev.id}
                      className="flex w-full min-w-0 items-center gap-1 px-0.5 text-[11px] text-primary"
                    >
                      <span className="size-1.5 shrink-0 rounded-full bg-primary" aria-hidden />
                      <span className="hidden truncate sm:block">
                        {eventShortTime(ev)} {ev.title}
                      </span>
                    </span>
                  ))}
                  {dayEvents.length > 2 && (
                    <span className="hidden px-1 text-[10px] text-text-muted sm:block">+{dayEvents.length - 2} 项</span>
                  )}
                </button>
              )
            })}
          </div>
        </div>

        <section aria-label="当天日程" className="space-y-3">
          <div className="flex items-center justify-between">
            <h2 className="text-sm font-semibold">
              {dateFormat.format(selectedDay)}（{agenda.length}）
            </h2>
            <Button type="button" variant="ghost" size="sm" onClick={openCreateForSelected}>
              <Plus className="mr-1 size-3.5" aria-hidden />
              添加当天日程
            </Button>
          </div>

          {eventsQuery.isLoading ? (
            <div className="space-y-2">
              {[1, 2].map((i) => (
                <div key={i} className="h-14 animate-pulse rounded-lg bg-surface-muted/60" />
              ))}
            </div>
          ) : agenda.length === 0 ? (
            <p className="rounded-lg border border-dashed border-border/60 py-8 text-center text-sm text-text-muted">
              当天没有日程
            </p>
          ) : (
            <ol className="space-y-2">
              {agenda.map((ev) => (
                <li
                  key={ev.id}
                  className="flex items-start justify-between gap-3 rounded-xl border border-border/60 bg-surface px-4 py-3"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
                      <time className="shrink-0 text-xs font-medium tabular-nums text-primary">
                        {eventTimeLabel(ev)}
                      </time>
                      <span className="text-sm font-medium text-text-primary break-words">{ev.title}</span>
                    </div>
                    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-text-muted">
                      {ev.location && (
                        <span className="inline-flex items-center gap-1">
                          <MapPin className="size-3.5" aria-hidden />
                          {ev.location}
                        </span>
                      )}
                      {ev.organizer && <span>组织者：{ev.organizer}</span>}
                      {Boolean(ev.attendee_count && ev.attendee_count > 0) && (
                        <span className="inline-flex items-center gap-1">
                          <Users className="size-3.5" aria-hidden />
                          {ev.attendee_count} 人参与
                        </span>
                      )}
                      {ev.online_meeting_url && (
                        <a
                          href={ev.online_meeting_url}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="inline-flex items-center gap-1 text-primary hover:underline"
                        >
                          <Video className="size-3.5" aria-hidden />
                          入会链接
                        </a>
                      )}
                    </div>
                    {ev.description && (
                      <p className="line-clamp-2 pt-0.5 text-xs text-text-secondary">{ev.description}</p>
                    )}
                  </div>
                  <div className="flex shrink-0 items-center gap-0.5">
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      aria-label={`编辑日程 ${ev.title}`}
                      title="改时间 / 编辑"
                      onClick={() => openEditEvent(ev)}
                    >
                      <Pencil className="size-4 text-text-muted hover:text-primary" aria-hidden />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      aria-label={`取消日程 ${ev.title}`}
                      title="取消日程"
                      onClick={() => setDeleting(ev)}
                    >
                      <Trash2 className="size-4 text-text-muted hover:text-destructive" aria-hidden />
                    </Button>
                  </div>
                </li>
              ))}
            </ol>
          )}
        </section>
      </div>

      {/* 新建 / 编辑日程弹窗 */}
      <Dialog
        open={createOpen}
        onOpenChange={(open) => {
          setCreateOpen(open)
          if (!open) setEditing(null)
        }}
      >
        <DialogContent>
          <DialogTitle>{editing ? "修改钉钉日程" : "新建钉钉日程"}</DialogTitle>
          <DialogDescription>
            {editing ? "修改后会直接更新你的钉钉主日历，并同步重算关联的日程触发器。" : "创建后直接写入你的钉钉主日历。"}
          </DialogDescription>
          <form onSubmit={handleCreate} className="mt-4 space-y-4">
            <div className="space-y-1.5">
              <label htmlFor="cal-title" className="text-xs font-medium text-text-secondary">日程标题</label>
              <Input
                id="cal-title"
                required
                autoFocus
                value={title}
                onChange={(e) => setTitle(e.target.value)}
                placeholder="例如：cc-stand 4.0 插件设计评审"
              />
            </div>
            <div className="flex items-center justify-between">
              <label htmlFor="cal-allday" className="text-xs font-medium text-text-secondary">全天日程</label>
              <Switch id="cal-allday" checked={isAllDay} onCheckedChange={setIsAllDay} />
            </div>
            <div className={cn("grid gap-3", isAllDay ? "grid-cols-1" : "sm:grid-cols-3")}>
              <div className="space-y-1.5">
                <label htmlFor="cal-date" className="text-xs font-medium text-text-secondary">日期</label>
                <Input id="cal-date" type="date" required value={eventDate} onChange={(e) => setEventDate(e.target.value)} />
              </div>
              {!isAllDay && (
                <>
                  <div className="space-y-1.5">
                    <label htmlFor="cal-start" className="text-xs font-medium text-text-secondary">开始时间</label>
                    <Input id="cal-start" type="time" required value={startTime} onChange={(e) => setStartTime(e.target.value)} />
                  </div>
                  <div className="space-y-1.5">
                    <label htmlFor="cal-end" className="text-xs font-medium text-text-secondary">结束时间</label>
                    <Input id="cal-end" type="time" required value={endTime} onChange={(e) => setEndTime(e.target.value)} />
                  </div>
                </>
              )}
            </div>
            <div className="space-y-1.5">
              <label htmlFor="cal-location" className="text-xs font-medium text-text-secondary">地点（可选）</label>
              <Input id="cal-location" value={location} onChange={(e) => setLocation(e.target.value)} placeholder="会议室或线上" />
            </div>
            <div className="space-y-1.5">
              <label htmlFor="cal-desc" className="text-xs font-medium text-text-secondary">备注（可选）</label>
              <Input id="cal-desc" value={description} onChange={(e) => setDescription(e.target.value)} placeholder="会议议题或说明" />
            </div>
            {!isAllDay && !editing && (
              <div className="flex items-center justify-between">
                <label htmlFor="cal-meeting" className="text-xs font-medium text-text-secondary">自动添加钉钉视频会议</label>
                <Switch id="cal-meeting" checked={addOnlineMeeting} onCheckedChange={setAddOnlineMeeting} />
              </div>
            )}
            <div className="flex justify-end gap-2 pt-2">
              <Button type="button" variant="ghost" onClick={() => { setCreateOpen(false); setEditing(null) }}>取消</Button>
              <Button type="submit" disabled={createEvent.isPending || updateEvent.isPending || !title.trim()}>
                {editing
                  ? (updateEvent.isPending ? "保存中..." : "保存修改")
                  : (createEvent.isPending ? "创建中..." : "创建日程")}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* 删除日程二次确认 */}
      <Dialog open={Boolean(deleting)} onOpenChange={(open) => { if (!open) setDeleting(null) }}>
        {deleting && (
          <DialogContent>
            <DialogTitle>取消日程「{deleting.title}」</DialogTitle>
            <DialogDescription>
              将从钉钉日历中删除该日程（若你是组织者，钉钉可能会通知参会人），请确认是否继续。
            </DialogDescription>
            <div className="mt-5 flex justify-end gap-2">
              <Button type="button" variant="ghost" onClick={() => setDeleting(null)}>暂不取消</Button>
              <Button type="button" variant="destructive" disabled={deleteEvent.isPending} onClick={handleConfirmDelete}>
                {deleteEvent.isPending ? "取消中..." : "确认取消日程"}
              </Button>
            </div>
          </DialogContent>
        )}
      </Dialog>
    </section>
  )
}
