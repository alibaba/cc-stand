import * as React from "react"
import { useQuery } from "@tanstack/react-query"
import { Check, ChevronDown, RefreshCw } from "lucide-react"
import { api } from "@/api/client"
import { formControlClass, floatingPanelClass, pageTabClass } from "@/components/ui/styles"
import { Button } from "@/components/ui/button"
import { ComboboxSelect } from "@/components/combobox-select"
import type { StandDateRange } from "@/demo/roadmap/session-triggers/StandActivityCalendar"
import { UsageHeatmap } from "@/components/usage-heatmap"
import { cn } from "@/lib/utils"
import type { UsageMetric, UsageResponse } from "@/types/usage"

const count = (value: number | null | undefined) => value == null ? "未提供" : new Intl.NumberFormat("zh-CN").format(value)
const time = (value: string) => new Intl.DateTimeFormat("zh-CN", { timeZone: "Asia/Shanghai", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" }).format(new Date(value))
const status: Record<string, string> = { running: "进行中", completed: "已完成", failed: "失败", interrupted: "中断 / 未完整结束" }
const agentLabels: Record<string, string> = { codex: "Codex", claudecode: "Claude Code", cursor: "Cursor", hermes: "Hermes", loopat: "Loopat", openclaw: "OpenClaw", opencode: "OpenCode", qoder: "Qoder", qwenwork: "千问办公" }
const roles: Record<string, string> = { proxy: "Proxy", execution: "Execution", memory: "记忆整理", a2a: "A2A 委派" }

function Metric({ label, metric, note }: { label: string; metric: UsageMetric; note?: string }) {
  return <div className="min-w-0" title={note}>
    <div className="text-xs text-text-muted">{label}</div>
    <div className={cn("mt-1.5 text-2xl font-medium leading-tight tabular-nums", metric.value == null ? "text-base font-normal text-text-muted" : "text-text-primary")}>{count(metric.value)}</div>
    {metric.missing > 0 && <div className="mt-1 text-xs text-warning">{metric.missing} 条未提供</div>}
  </div>
}

export function UsagePage({ embedded = false }: { embedded?: boolean } = {}) {
  const agentTypeId = React.useId()
  const [agentType, setAgentType] = React.useState("codex")
  const [instance, setInstance] = React.useState("all")
  const [range, setRange] = React.useState<StandDateRange>({ start: 0, end: 0 })
  const days = range.end - range.start + 1
  const [subscription, setSubscription] = React.useState("")
  const [tab, setTab] = React.useState<"summary" | "recent">("summary")
  const metadataQuery = useQuery({ queryKey: ["usage-config"], queryFn: () => api.get<UsageResponse>("/api/usage?view=config"), staleTime: 60_000 })
  const params = `days=${days}${subscription ? `&subscription_id=${encodeURIComponent(subscription)}` : ""}&agent_type=${encodeURIComponent(agentType)}${instance === "all" ? "" : `&agent_name=${encodeURIComponent(instance.slice(5))}`}${range.end === 0 ? "" : `&start_day=${range.start}&end_day=${range.end}`}`
  const query = useQuery({
    queryKey: ["usage", tab, range.start, range.end, subscription, agentType, instance],
    queryFn: () => api.get<UsageResponse>(`/api/usage?${params}&view=${tab}`),
    refetchInterval: 30_000,
  })
  const metadata = metadataQuery.data
  const data = query.data
  const selectedType = metadata?.agent_types.find(agent => agent.type === agentType)
  const types = (metadata?.agent_types ?? [{ type: "codex", supported: true }]).map(agent => ({
    value: agent.type, label: `${agentLabels[agent.type] || agent.type}${agent.supported ? "" : " · 暂不支持"}`, disabled: !agent.supported,
  }))
  return <div className="min-h-0 min-w-0 flex-1 overflow-y-auto px-5 pb-6 pt-2 sm:px-6">
    <div className="mx-auto max-w-5xl space-y-6">
      {!embedded && <h1 className="text-xl font-medium leading-7">用量</h1>}
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <div className="min-w-0 space-y-1.5" title={selectedType?.reason}>
          <label htmlFor={agentTypeId} className="text-xs text-text-muted">Agent 类型</label>
          <ComboboxSelect id={agentTypeId} value={agentType} entries={types}
            renderButton={() => agentLabels[agentType] || agentType} renderEntry={entry => entry.label}
            onChange={value => { setAgentType(value); setInstance("all"); setSubscription("") }} />
        </div>
        <UsageFilterMenu kind="instances" agentType={agentType} value={instance} onChange={setInstance} current={(selectedType?.instances ?? []).map(i => ({ value: `name:${i.name}`, label: i.name || "未记录 Agent 配置" }))} />
        <UsageFilterMenu kind="subscriptions" agentType={agentType} value={subscription} onChange={setSubscription} current={(metadata?.subscriptions ?? []).map(s => ({ value: s.id, label: s.name || s.id }))} />
      </div>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div role="tablist" aria-label="用量视图" className="flex gap-4">
          {([['summary', '汇总'], ['recent', '单次记录']] as const).map(([value, label]) => <button key={value} role="tab" id={`usage-tab-${value}`} aria-controls="usage-panel" aria-selected={tab === value} onClick={() => setTab(value)} data-active={tab === value} className={pageTabClass}>{label}</button>)}
        </div>
        <div className="flex items-center gap-3">
          <div role="group" aria-label="时间范围" className="flex gap-1">
            {([1, 7, 30] as const).map(n => <Button key={n} size="sm" variant="ghost" className={cn("font-normal", range.end === 0 && days === n ? "bg-primary-soft text-primary" : "text-text-muted")} aria-pressed={range.end === 0 && days === n} onClick={() => setRange({ start: 1 - n, end: 0 })}>{n === 1 ? "今天" : `${n} 天`}</Button>)}
          </div>
          <Button variant="ghost" size="icon" aria-label="刷新用量" title="刷新用量" onClick={() => void query.refetch()} disabled={query.isFetching}><RefreshCw className={cn("size-3.5 text-text-muted", query.isFetching && "motion-safe:animate-spin")} aria-hidden /></Button>
        </div>
      </div>
      {query.isPending && <p role="status" className="py-6 text-sm text-text-muted">正在读取用量…</p>}
      {metadataQuery.isError && <p role="alert" className="text-sm text-destructive">筛选配置读取失败：{metadataQuery.error.message}</p>}
      {data?.collection && (data.collection.pending > 0 || data.collection.dropped > 0) && <p className="text-xs text-warning">{data.collection.pending} 条待写入 · {data.collection.dropped} 条未保存，统计可能不完整。</p>}
      {query.isError && <p role="alert" className="py-4 text-sm text-destructive">用量读取失败：{query.error.message}。请刷新重试。</p>}
      {data && <section role="tabpanel" id="usage-panel" aria-labelledby={`usage-tab-${tab}`} className="space-y-6">
        {tab === "summary" ? <>
          {data.activity && <UsageHeatmap activity={data.activity} until={data.to} selection={range} onSelectRange={setRange} />}
          <div className="flex flex-wrap items-end justify-between gap-3 py-1">
            <div title="仅统计已采集用量。输入总量加输出总量，缓存与推理不重复相加。">
              <p className="text-xs text-text-muted">已知消耗 Token</p>
              <p className="mt-2 text-4xl font-medium leading-none tabular-nums">{count(data.totals.total.value)}</p>
            </div>
            <p className="text-xs text-text-muted">{data.totals.sessions} 个会话 · {data.totals.turns} 个模型轮次</p>
          </div>
          {(data.totals.partial > 0 || data.totals.running > 0 || data.totals.total.missing > 0) && <p className="text-xs text-warning">{data.totals.partial} 条不完整 · {data.totals.running} 条进行中 · {data.totals.total.missing} 条总量未提供</p>}
          <div className="grid grid-cols-2 gap-x-6 gap-y-5 sm:grid-cols-3">
            <Metric label="非缓存输入" metric={data.totals.non_cached_input} note="输入总量减去缓存读取" />
            <Metric label="输出" metric={data.totals.output} note="包含推理 token" />
            <Metric label="缓存读取" metric={data.totals.cache_read} note={`占输入总量 ${data.totals.cache_read_percent == null ? "—" : `${data.totals.cache_read_percent.toFixed(1)}%`}`} />
            <Metric label="输入总量" metric={data.totals.input} note="包含缓存读取" />
            <Metric label="缓存写入" metric={data.totals.cache_write} note="仅展示明确上报的值" />
            <Metric label="推理" metric={data.totals.reasoning} note="已包含在输出中" />
          </div>
          {data.totals.turns === 0 && <p className="text-xs text-text-muted">所选范围暂无用量记录。</p>}
        </> : <>
          {data.recent.length === 0 ? <p className="py-6 text-sm text-text-muted">所选范围暂无用量记录。</p> : <p className="text-xs text-text-muted">最近 10 个处理轮次</p>}
          {data.recent.map(round => <UsageRoundDetails key={`${params}:${round.item_id}`} round={round} params={params} />)}
        </>}
      </section>}
      <footer className="flex flex-wrap items-center justify-between gap-2 pt-1 text-xs text-text-muted">
        <span>北京时间</span>
        {metadata && <span>用量记录保留 {metadata.retention_days} 天</span>}
      </footer>
    </div>
  </div>
}



type FilterOption = { value: string; label: string }
function UsageFilterMenu({ kind, agentType, value, onChange, current }: { kind: "instances" | "subscriptions"; agentType: string; value: string; onChange: (v: string) => void; current: FilterOption[] }) {
  const [open, setOpen] = React.useState(false)
  const root = React.useRef<HTMLDivElement>(null)
  const trigger = React.useRef<HTMLButtonElement>(null)
  const id = React.useId()
  const history = useQuery({ queryKey: ["usage-options", kind, agentType], queryFn: () => api.get<UsageResponse>(`/api/usage?view=${kind}&agent_type=${encodeURIComponent(agentType)}`), enabled: open, staleTime: 5 * 60_000, refetchOnWindowFocus: false })
  React.useEffect(() => {
    if (!open) return
    const close = (e: MouseEvent) => { if (!root.current?.contains(e.target as Node)) setOpen(false) }
    document.addEventListener("mousedown", close)
    return () => document.removeEventListener("mousedown", close)
  }, [open])
  React.useEffect(() => { setOpen(false) }, [agentType])
  const historical: FilterOption[] = kind === "instances" ? (history.data?.agent_types.find(a => a.type === agentType)?.instances ?? []).map(i => ({ value: `name:${i.name}`, label: i.name || "未记录 Agent 配置" })) : (history.data?.subscriptions ?? []).map(s => ({ value: s.id, label: s.name || s.id }))
  const removed = historical.filter(h => !current.some(c => c.value === h.value))
  const all = kind === "instances" ? "all" : ""
  const allLabel = kind === "instances" ? `全部 ${agentLabels[agentType] || agentType} 实例` : "全部对话"
  const label = kind === "instances" ? "Agent 配置" : "用量对话"
  const selected = value === all ? allLabel : [...current, ...historical].find(o => o.value === value)?.label || (kind === "instances" ? value.slice(5) || "未记录 Agent 配置" : value)
  function choose(v: string) { onChange(v); setOpen(false); trigger.current?.focus() }
  function option(o: FilterOption, old = false) { return <button key={o.value} type="button" className={cn("flex w-full items-center justify-between gap-3 rounded px-2.5 py-2 text-left text-sm hover:bg-surface-muted focus-visible:bg-primary-soft", value === o.value && "bg-primary-soft text-primary")} aria-pressed={value === o.value} onClick={() => choose(o.value)}><span className="min-w-0 break-all">{o.label}</span>{value === o.value ? <Check className="size-3.5 shrink-0" aria-hidden /> : old && <span className="shrink-0 text-xs text-text-muted">历史记录</span>}</button> }
  return <div className="relative min-w-0 space-y-1.5 text-sm" data-usage-filter-open={open} ref={root} onKeyDown={e => { if (e.key === "Escape" && open) { e.preventDefault(); e.stopPropagation(); setOpen(false); trigger.current?.focus() } }}>
    <label htmlFor={id} className="text-xs text-text-muted">{kind === "instances" ? "Agent 配置" : "对话"}</label>
    <button id={id} ref={trigger} type="button" aria-label={label} aria-expanded={open} aria-controls={`${id}-options`} onClick={() => setOpen(!open)} className={`${formControlClass} flex w-full min-w-0 items-center justify-between gap-2 text-left`}><span className="truncate">{selected}</span><ChevronDown className={cn("size-4 shrink-0 text-text-muted transition-transform", open && "rotate-180")} aria-hidden /></button>
    {open && <div id={`${id}-options`} role="group" aria-label={`${label}选项`} className={`${floatingPanelClass} absolute left-0 top-full z-20 mt-1 max-h-80 w-full min-w-48 max-w-[calc(100vw-3rem)] overflow-auto p-1`}>
      {option({ value: all, label: allLabel })}
      <p className="px-3 py-2 text-xs text-text-muted">{kind === "instances" ? "当前配置" : "当前对话"}</p>
      {current.map(o => option(o))}
      <div className="h-2" aria-hidden />
      <p className="px-3 py-2 text-xs text-text-muted">{kind === "instances" ? "历史实例" : "历史对话"}</p>
      {history.isPending && <p role="status" className="px-3 py-2 text-xs">正在加载历史选项…</p>}
      {history.isError && <button className="px-3 py-2 text-xs text-destructive" onClick={() => void history.refetch()}>历史选项加载失败，点击重试</button>}
      {removed.map(o => option(o, true))}
      {history.isSuccess && removed.length === 0 && <p className="px-3 py-2 text-xs text-text-muted">暂无其他历史选项</p>}
    </div>}
  </div>
}

function UsageRoundDetails({ round, params }: { round: UsageResponse["recent"][number]; params: string }) {
  const [open, setOpen] = React.useState(false)
  const detail = useQuery({ queryKey: ["usage-detail", params, round.item_id], queryFn: () => api.get<UsageResponse>(`/api/usage?${params}&view=detail&item_id=${encodeURIComponent(round.item_id)}`), enabled: open, staleTime: 30_000, refetchInterval: open ? 30_000 : false })
  const records = detail.data?.recent[0]
  return <details className="min-w-0 py-2" onToggle={e => setOpen(e.currentTarget.open)}>
    <summary className="cursor-pointer text-sm font-medium">{time(round.at)} · {round.subscription || "未命名对话"} · {round.count ?? round.records.length} 个模型轮次</summary>
    {open && <>
      <p className="mt-2 break-all text-xs text-text-muted">处理轮次：{round.item_id}</p>
      {detail.isPending && <p role="status">正在读取详情…</p>}
      {detail.isError && <button className="text-sm text-destructive" onClick={() => void detail.refetch()}>详情读取失败，点击重试</button>}
      {detail.isSuccess && !records?.records.length && <p className="text-xs text-text-muted">该轮记录已过期或不在当前筛选范围。</p>}
      {records?.truncated && <p className="text-xs text-warning">详情仅显示最近 1,000 个模型轮次；汇总包含全部已知用量。</p>}
      <div className="mt-3 space-y-3">{records?.records.map(record => <div key={`${record.source}:${record.session_id}:${record.turn_id}`} className="py-3 text-xs">
        <p className="font-medium">{record.agent_name || "未记录 Agent 配置"} · {roles[record.role] || record.role} · {record.model || "模型未提供"} · {status[record.status] || record.status}{record.partial ? " · 用量不完整" : ""}</p>
        <dl className="my-3 grid grid-cols-2 gap-2 sm:grid-cols-3">{([['输入总量', record.tokens.input_tokens], ['输出', record.tokens.output_tokens], ['缓存读取', record.tokens.cache_read_tokens], ['缓存写入', record.tokens.cache_write_tokens], ['推理', record.tokens.reasoning_tokens]] as const).map(([label, value]) => <div key={label}><dt className="text-text-muted">{label}</dt><dd className="mt-1 tabular-nums">{count(value)}</dd></div>)}</dl>
        <p className="break-all text-text-muted">会话：{record.session_id}<br />模型轮次：{record.turn_id}<br />开始：{time(record.at)} · 更新：{time(record.updated_at)}</p>
      </div>)}</div>
    </>}
  </details>
}
