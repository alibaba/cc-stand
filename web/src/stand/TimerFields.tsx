import { Clock3 } from "lucide-react"
import { useQuery } from "@tanstack/react-query"
import { previewTimer, type CCRule } from "@/api/stands"
import { formControlClass } from "@/components/ui/styles"
import { Input } from "@/components/ui/input"
import { frequencies, intervalUnits, timerSchedule, timerTime, weekdays, type TimerDraft } from "./timer"

export function useTimerPreview(draft?: TimerDraft, rule?: CCRule, enabled = true) {
  const saved = rule?.when?.schedule
  const schedule = draft && timerSchedule(draft)
  // 未改期也能编辑已结束的单次任务。预览接口只接受未来的时间。
  const changed = schedule && (schedule.once_at !== saved?.once_at || schedule.cron_expr !== saved?.cron_expr ||
    schedule.interval_seconds !== saved?.interval_seconds)
  const ccID = schedule?.interval_seconds ? rule?.id : undefined
  const check = !!changed || (enabled && rule?.state === "paused" && !!schedule)
  const preview = useQuery({
    queryKey: ["timer-preview", schedule, ccID],
    queryFn: () => previewTimer(schedule!, ccID),
    enabled: check, retry: false, staleTime: 0,
  })
  const next = check ? preview.data?.next_at : rule?.next_at
  const error = check ? preview.error?.message : undefined
  const label = schedule?.interval_seconds && !ccID ? "预计下次执行 " : "下次执行 "
  let hint = next ? label + timerTime(next, schedule) : rule?.disabled_reason
  if (!enabled) hint = "已暂停"
  else if (!schedule && draft?.frequency === "interval") hint = "请填写正整数间隔"
  else if (!schedule) hint = draft?.frequency === "cron" ? "请填写表达式" : "请填写执行时间"
  else if (check && preview.isFetching) hint = "正在计算…"
  return { schedule, valid: !!schedule && (!check || (preview.isSuccess && !preview.isFetching)), hint, error }
}

function localDateTime(iso: string) {
  if (!iso) return ""
  const date = new Date(iso)
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16)
}

export function TimerFields({ value, onChange, hint, error }: {
  value: TimerDraft
  onChange: (next: TimerDraft) => void
  hint?: string
  error?: string
}) {
  const { frequency, weekday, time, onceAt, cron } = value
  return (
    <div className="min-w-0 space-y-2">
      <div className="flex items-center gap-2">
        <span className="w-14 shrink-0 text-xs text-text-secondary">重复</span>
        <select aria-label="重复" className={formControlClass + " min-w-0 flex-1"} value={frequency}
          onChange={e => onChange({ ...value, frequency: e.target.value as TimerDraft["frequency"] })}>
          {Object.entries(frequencies).map(([id, name]) => <option key={id} value={id}>{name}</option>)}
        </select>
        {frequency === "weekly" && <select aria-label="星期" className={formControlClass} value={weekday}
          onChange={e => onChange({ ...value, weekday: e.target.value })}>
          {weekdays.map((day, i) => <option key={day} value={i}>{day}</option>)}
        </select>}
      </div>
      {frequency === "interval" ? (
        <div className="flex items-center gap-2">
          <label className="flex min-w-0 flex-1 items-center gap-2">
            <span className="w-14 shrink-0 text-xs text-text-secondary">每隔</span>
            <Input required className="min-w-0 flex-1 tabular-nums" type="number" min={1} step={1} value={value.interval}
              onChange={e => onChange({ ...value, interval: e.target.value })} />
          </label>
          <select aria-label="间隔单位" className={formControlClass} value={value.unit}
            onChange={e => onChange({ ...value, unit: e.target.value as TimerDraft["unit"] })}>
            {Object.keys(intervalUnits).map(unit => <option key={unit}>{unit}</option>)}
          </select>
        </div>
      ) : (
        <label className="flex items-center gap-2">
          <span className="w-14 shrink-0 text-xs text-text-secondary">{frequency === "cron" ? "表达式" : "执行时间"}</span>
          {frequency === "once" ? (
            <Input required className="min-w-0 flex-1 tabular-nums" type="datetime-local" value={localDateTime(onceAt)}
              onChange={e => onChange({ ...value, onceAt: e.target.value ? new Date(e.target.value).toISOString() : "" })} />
          ) : frequency === "cron" ? (
            <Input required className="min-w-0 flex-1 font-mono" placeholder="0 18 * * 1-5" value={cron}
              onChange={e => onChange({ ...value, cron: e.target.value })} />
          ) : (
            <Input required className="min-w-0 flex-1 tabular-nums" type="time" value={time}
              onChange={e => onChange({ ...value, time: e.target.value })} />
          )}
        </label>
      )}
      {frequency === "cron" && <p className="pl-16 text-xs text-text-muted">分　时　日　月　星期</p>}
      <div className="flex items-center gap-1.5 pl-16 text-xs text-text-secondary" aria-live="polite">
        {error ? <span role="alert" className="text-destructive">{error}</span> : <>
          <Clock3 aria-hidden className="size-3.5 shrink-0" />
          {hint}
        </>}
      </div>
    </div>
  )
}
