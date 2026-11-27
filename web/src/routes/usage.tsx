import * as React from "react"
import { useQuery } from "@tanstack/react-query"
import { BarChart3, RefreshCw } from "lucide-react"
import { api } from "@/api/client"
import { Button } from "@/components/ui/button"
import { agentTypeLabel } from "@/lib/labels"
import { cn } from "@/lib/utils"
import type { UsageMetric, UsageResponse } from "@/types/usage"

const count = (value: number | null | undefined) => value == null ? "未提供" : new Intl.NumberFormat("zh-CN").format(value)
const time = (value: string) => new Intl.DateTimeFormat("zh-CN", { timeZone: "Asia/Shanghai", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" }).format(new Date(value))
const status: Record<string, string> = { running: "进行中", completed: "已完成", failed: "失败", interrupted: "中断 / 未完整结束" }
const roles: Record<string, string> = { proxy: "Proxy", execution: "Execution", memory: "记忆整理", a2a: "A2A 委派" }

function Metric({ label, metric, note }: { label: string; metric: UsageMetric; note?: string }) {
  return <div className="rounded-lg border border-border bg-surface p-4">
    <div className="text-xs text-text-muted">{label}</div>
    <div className="my-2 text-2xl font-semibold tabular-nums text-text-primary">{count(metric.value)}</div>
    <div className="text-xs text-text-muted">{note ?? "token"}</div>
    {metric.missing > 0 && <div className="mt-2 text-xs text-warning">{metric.reported} 条已上报 · {metric.missing} 条未提供</div>}
  </div>
}

export function UsagePage() {
  const [agentType, setAgentType] = React.useState("codex")
  const [instance, setInstance] = React.useState("all")
  const [days, setDays] = React.useState(1)
  const [subscription, setSubscription] = React.useState("")
  const [tab, setTab] = React.useState<"summary" | "recent">("summary")
  const metadataQuery = useQuery({ queryKey: ["usage-config"], queryFn: () => api.get<UsageResponse>("/api/usage?view=config"), staleTime: 60_000 })
  const params = `days=${days}${subscription ? `&subscription_id=${encodeURIComponent(subscription)}` : ""}&agent_type=${encodeURIComponent(agentType)}${instance === "all" ? "" : `&agent_name=${encodeURIComponent(instance.slice(5))}`}`
  const query = useQuery({
    queryKey: ["usage", tab, days, subscription, agentType, instance],
    queryFn: () => api.get<UsageResponse>(`/api/usage?${params}&view=${tab}`),
    refetchInterval: 30_000,
  })
  const metadata = metadataQuery.data
  const data = query.data
  const selectedType = metadata?.agent_types.find(agent => agent.type === agentType)
  return <div className="min-h-0 flex-1 overflow-auto p-4 md:p-6">
    <div className="mx-auto max-w-5xl space-y-5">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 text-xl font-semibold"><BarChart3 className="h-5 w-5" />用量统计</h1>
          <p className="mt-1 text-xs text-text-muted">仅统计本工作台通过 App Server 管理的任务；Desktop IPC 暂未支持。不含历史补录、账号额度或费用。</p>
        </div>
        <Button variant="secondary" size="sm" onClick={() => void query.refetch()} disabled={query.isFetching}><RefreshCw className="mr-1 h-3.5 w-3.5" />刷新</Button>
      </div>
      <div className="flex flex-wrap items-center gap-3">
        <label className="flex items-center gap-2 text-sm">Agent 类型
          <select aria-label="Agent 类型" className="rounded-md border border-border bg-surface px-2 py-1.5" value={agentType} onChange={e => { setAgentType(e.target.value); setInstance("all"); setSubscription("") }}>
            {(metadata?.agent_types ?? [{ type: "codex", supported: true }]).map(agent => <option key={agent.type} value={agent.type} disabled={!agent.supported}>{agentTypeLabel(agent.type)}{agent.supported ? "" : " · 未接入"}</option>)}
          </select>
        </label>
        <UsageFilterMenu kind="instances" agentType={agentType} value={instance} onChange={setInstance} current={(selectedType?.instances ?? []).map(i => ({ value: `name:${i.name}`, label: i.name || "未记录配置实例" }))} />
        <span className="text-xs text-text-muted">{selectedType?.reason}</span>
      </div>
      {metadata && <p className="text-xs text-text-muted">用量记录保留 {metadata.retention_days} 天，可通过配置调整；每天自动清理过期的已结束记录，仅清理用量，不影响会话、订阅、消息或记忆。</p>}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div role="tablist" aria-label="用量视图" className="flex gap-1 rounded-lg bg-surface-muted p-1">
          {([['summary', '汇总'], ['recent', '单次记录']] as const).map(([value, label]) => <button key={value} role="tab" id={`usage-tab-${value}`} aria-controls="usage-panel" aria-selected={tab === value} onClick={() => setTab(value)} className={cn("rounded-md px-4 py-2 text-sm", tab === value ? "bg-primary-soft font-medium text-primary" : "text-text-muted")}>{label}</button>)}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <UsageFilterMenu kind="subscriptions" agentType={agentType} value={subscription} onChange={setSubscription} current={(metadata?.subscriptions ?? []).map(s => ({ value: s.id, label: s.name || s.id }))} />
          <div role="group" aria-label="时间范围" className="flex gap-1">
            {([1, 7, 30] as const).map(n => <Button key={n} size="sm" variant={days === n ? "default" : "secondary"} aria-pressed={days === n} onClick={() => setDays(n)}>{n === 1 ? "今天" : `${n} 天`}</Button>)}
          </div>
        </div>
      </div>
      <p className="text-xs text-text-muted">北京时间自然日，包含今天；跨日模型轮次归首次采集当天。缺失显示「未提供」，不按零计算。</p>
      {query.isPending && <p role="status" className="text-text-muted">正在读取用量…</p>}
      {metadataQuery.isError && <p role="alert" className="text-destructive">筛选配置读取失败：{metadataQuery.error.message}</p>}
      {data?.collection && (data.collection.pending > 0 || data.collection.dropped > 0) && <p className="text-xs text-warning">用量异步更新：{data.collection.pending} 条待写入；本次服务运行累计 {data.collection.dropped} 条采集更新未保存，统计可能不完整。</p>}
      {query.isError && <p role="alert" className="rounded-md bg-destructive-soft p-3 text-sm text-destructive">用量读取失败：{query.error.message}。请刷新重试。</p>}
      {data && <section role="tabpanel" id="usage-panel" aria-labelledby={`usage-tab-${tab}`} className="space-y-4">
        {(tab === "summary" ? data.totals.turns === 0 : data.recent.length === 0) && <div className="rounded-lg border border-border p-6 text-sm text-text-muted">所选范围暂无计量记录。启用后产生的 Codex App Server 用量会显示在这里。</div>}
        {tab === "summary" ? <>
          <div className="rounded-xl border border-border bg-primary-soft p-5">
            <p className="text-sm text-text-muted">已知消耗 Token</p>
            <p className="my-2 text-4xl font-semibold tabular-nums">{count(data.totals.total.value)}</p>
            <p className="text-sm text-text-secondary">{data.totals.sessions} 个会话 · {data.totals.turns} 个模型轮次</p>
            <p className="mt-2 text-xs text-text-muted">输入总量 + 输出总量；缓存与推理不重复相加。</p>
            {(data.totals.partial > 0 || data.totals.running > 0 || data.totals.total.missing > 0) && <p className="mt-2 text-xs text-warning">{data.totals.partial} 条不完整 · {data.totals.running} 条进行中 · {data.totals.total.missing} 条总量未提供。已知合计可能低于实际消耗。</p>}
          </div>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <Metric label="非缓存输入" metric={data.totals.non_cached_input} note="输入总量减去缓存读取" />
            <Metric label="输出" metric={data.totals.output} note="包含推理 token" />
            <Metric label="缓存读取" metric={data.totals.cache_read} note={`占输入总量 ${data.totals.cache_read_percent == null ? "—" : `${data.totals.cache_read_percent.toFixed(1)}%`}`} />
            <Metric label="输入总量" metric={data.totals.input} note="包含缓存读取" />
            <Metric label="缓存写入" metric={data.totals.cache_write} note="仅展示明确上报的值" />
            <Metric label="推理" metric={data.totals.reasoning} note="已包含在输出中" />
          </div>
        </> : <>
          <p className="text-sm text-text-muted">所选范围最近 10 个处理轮次；每条可展开查看内部模型轮次，重试和执行任务也保留已知用量。</p>
          {data.recent.map(round => <UsageRoundDetails key={`${params}:${round.item_id}`} round={round} params={params} />)}
        </>}
      </section>}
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
  const historical: FilterOption[] = kind === "instances" ? (history.data?.agent_types.find(a => a.type === agentType)?.instances ?? []).map(i => ({ value: `name:${i.name}`, label: i.name || "未记录配置实例" })) : (history.data?.subscriptions ?? []).map(s => ({ value: s.id, label: s.name || s.id }))
  const removed = historical.filter(h => !current.some(c => c.value === h.value))
  const all = kind === "instances" ? "all" : ""
  const allLabel = kind === "instances" ? `全部 ${agentTypeLabel(agentType)} 实例` : "全部订阅"
  const label = kind === "instances" ? "配置实例" : "用量订阅"
  const selected = value === all ? allLabel : [...current, ...historical].find(o => o.value === value)?.label || (kind === "instances" ? value.slice(5) || "未记录配置实例" : value)
  function choose(v: string) { onChange(v); setOpen(false); trigger.current?.focus() }
  function option(o: FilterOption, old = false) { return <button key={o.value} type="button" className="flex w-full items-center justify-between gap-3 rounded px-3 py-2 text-left text-sm hover:bg-primary-soft focus-visible:bg-primary-soft" aria-pressed={value === o.value} onClick={() => choose(o.value)}><span className="min-w-0 break-all">{o.label}</span><span className="shrink-0 text-xs text-text-muted">{value === o.value ? "✓" : old ? "历史记录" : ""}</span></button> }
  return <div className="relative flex items-center gap-2 text-sm" ref={root} onKeyDown={e => { if (e.key === "Escape") { setOpen(false); trigger.current?.focus() } }}>
    {kind === "instances" && <span>配置实例</span>}
    <button ref={trigger} type="button" aria-label={label} aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)} className="flex max-w-64 items-center gap-3 rounded-md border border-border bg-surface px-3 py-1.5"><span className="truncate">{selected}</span><span aria-hidden>⌄</span></button>
    {open && <div id={id} role="group" aria-label={`${label}选项`} className="absolute right-0 top-full z-20 mt-2 max-h-80 w-72 overflow-auto rounded-lg border border-border bg-surface p-2 shadow-xl">
      {option({ value: all, label: allLabel })}
      <p className="px-3 py-2 text-xs text-text-muted">{kind === "instances" ? "当前配置" : "当前订阅"}</p>
      {current.map(o => option(o))}
      <div className="my-1 border-t border-border" />
      <p className="px-3 py-2 text-xs text-text-muted">{kind === "instances" ? "历史实例" : "历史订阅"}</p>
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
  return <details className="rounded-lg border border-border bg-surface p-4" onToggle={e => setOpen(e.currentTarget.open)}>
    <summary className="cursor-pointer text-sm font-medium">{time(round.at)} · {round.subscription || "未命名订阅"} · {round.count ?? round.records.length} 个模型轮次</summary>
    {open && <>
      <p className="mt-2 break-all text-xs text-text-muted">处理轮次：{round.item_id}</p>
      {detail.isPending && <p role="status">正在读取详情…</p>}
      {detail.isError && <button className="text-sm text-destructive" onClick={() => void detail.refetch()}>详情读取失败，点击重试</button>}
      {detail.isSuccess && !records?.records.length && <p className="text-xs text-text-muted">该轮记录已过期或不在当前筛选范围。</p>}
      {records?.truncated && <p className="text-xs text-warning">详情仅显示最近 1,000 个模型轮次；汇总包含全部已知用量。</p>}
      <div className="mt-3 space-y-3">{records?.records.map(record => <div key={`${record.source}:${record.session_id}:${record.turn_id}`} className="rounded-md bg-surface-muted p-3 text-xs">
        <p className="font-medium">{record.agent_name || "未记录配置实例"} · {roles[record.role] || record.role} · {record.model || "模型未提供"} · {status[record.status] || record.status}{record.partial ? " · 用量不完整" : ""}</p>
        <dl className="my-3 grid grid-cols-2 gap-2 sm:grid-cols-3">{([['输入总量', record.tokens.input_tokens], ['输出', record.tokens.output_tokens], ['缓存读取', record.tokens.cache_read_tokens], ['缓存写入', record.tokens.cache_write_tokens], ['推理', record.tokens.reasoning_tokens]] as const).map(([label, value]) => <div key={label}><dt className="text-text-muted">{label}</dt><dd className="mt-1 tabular-nums">{count(value)}</dd></div>)}</dl>
        <p className="break-all text-text-muted">会话：{record.session_id}<br />模型轮次：{record.turn_id}<br />开始：{time(record.at)} · 更新：{time(record.updated_at)}</p>
      </div>)}</div>
    </>}
  </details>
}
