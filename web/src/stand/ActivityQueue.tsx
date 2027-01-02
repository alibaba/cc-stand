import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react"
import { useNavigate } from "@tanstack/react-router"
import { CheckCheck, ChevronRight, ListChecks, ListFilter, Rows2, Rows3, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { SEND_POLICY_OPTIONS } from "@/lib/labels"
import { formatClock, formatTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import type { InboxRow, Subscription } from "@/types/api"
import { useStands } from "./api"
import { activityKinds, type ActivityEntry } from "./activity"
import { ActivityRow } from "./ConversationActivity"
import { pageTitle } from "./layout"
import { DismissButton, RetrySelected, SyncButton } from "./ReviewActions"
import { ReviewBadge, reviewColors } from "./ReviewBadge"
import { ReviewDetail } from "./ReviewDetail"
import { canDismiss, dismissibleRows, entryState, reviewFilters, type ReviewFilter } from "./review"

const pageSize = 60
const emptyFilters = { kind: "", stand: "", conversation: "", policy: "" }
const kindNames = new Map(activityKinds.map(option => [option.value, option.label]))
const filterStyle = "h-8 min-w-0 max-w-44 cursor-pointer rounded-md border border-border bg-surface px-2 text-xs text-text-secondary focus-visible:outline-primary"
const urgent = (entry: ActivityEntry) => ["draft", "unknown", "failed"].includes(entryState(entry))

export function ActivityQueue({ entries, subscriptions }: { entries: ActivityEntry[]; subscriptions: Subscription[] }) {
  const navigate = useNavigate()
  const focusRound = useAppStore(state => state.setFocusedInboxId)
  const stands = useStands()
  const [tab, setTab] = useState<ReviewFilter>("all")
  const [filters, setFilters] = useState(emptyFilters)
  const [showFilters, setShowFilters] = useState(false)
  const [compact, setCompact] = useState(false)
  const [activeId, setActiveId] = useState<string>()
  const [locked, setLocked] = useState(false)
  const [selected, setSelected] = useState<Set<string>>()
  const [synced, setSynced] = useState<Date>()
  const [limit, setLimit] = useState(pageSize)
  const [split, setSplit] = useState(false)
  const frame = useRef<HTMLDivElement>(null)
  const list = useRef<HTMLDivElement>(null)
  const detailPanel = useRef<HTMLDivElement>(null)
  const subMap = useMemo(() => new Map(subscriptions.map(sub => [sub.id, sub])), [subscriptions])
  const standMap = useMemo(() => new Map(stands.map(stand => [stand.id, stand])), [stands])
  const name = (id: string) => subMap.get(id)?.name || id
  const standName = (entry: ActivityEntry) => standMap.get(entry.standIds[0])?.name
  const title = (entry: ActivityEntry) => entry.pluginEvent !== undefined ? standName(entry) || "插件" :
    subMap.get(entry.subscriptionId)?.name || entry.item?.subscription || standName(entry) || kindNames.get(entry.kind) || "动态"

  // 宽度取决于用户拖动过的侧栏。窄屏只挂载一份行内详情，避免重复请求与重复操作。
  useLayoutEffect(() => {
    const node = frame.current
    if (!node) return
    // 跨过布局断点会迁移并重新挂载详情，等编辑或提交结束再切换，保留未保存的输入。
    const measure = () => { if (!locked) setSplit(node.clientWidth >= 730) }
    measure()
    if (typeof ResizeObserver === "undefined") return
    const observer = new ResizeObserver(measure)
    observer.observe(node)
    return () => observer.disconnect()
  }, [locked])

  const scope = useMemo(() => entries.filter(entry =>
    (!filters.kind || entry.kind === filters.kind) &&
    (!filters.stand || entry.standIds.includes(filters.stand)) &&
    (!filters.conversation || entry.subscriptionId === filters.conversation) &&
    (!filters.policy || (entry.item?.send_policy || subMap.get(entry.subscriptionId)?.send_policy) === filters.policy)
  ), [entries, filters, subMap])

  const counts = useMemo(() => {
    const result = { draft: 0, unknown: 0, active: 0, done: 0, failed: 0, all: scope.length }
    for (const entry of scope) result[entryState(entry)]++
    return result
  }, [scope])
  const visible = useMemo(() => {
    if (tab !== "all") return scope.filter(entry => entryState(entry) === tab)
    const attention = scope.filter(urgent)
    return [...attention, ...scope.filter(entry => !urgent(entry))]
  }, [tab, scope])
  const rows = useMemo(() => visible.flatMap(entry => entry.item ? [entry.item] : []), [visible])
  const eligible = useMemo(() => dismissibleRows(rows), [rows])
  const chosen = selected ? eligible.filter(row => selected.has(row.id)) : []
  const active = visible.find(entry => entry.id === activeId) ?? (split ? visible[0] : undefined)
  const scopeLabel = [
    filters.conversation && name(filters.conversation),
    filters.stand && standMap.get(filters.stand)?.name,
    activityKinds.find(k => k.value === filters.kind)?.label,
    SEND_POLICY_OPTIONS.find(p => p.value === filters.policy)?.label,
    tab !== "all" && reviewFilters.find(opt => opt.key === tab)?.label,
  ].filter(Boolean).join(" · ")
  const extraFilters = [filters.stand, filters.conversation, filters.policy].filter(Boolean).length
  const attentionCount = counts.draft + counts.unknown + counts.failed

  // 保持当前选择。后台同步把新轮次插到前面时不抢走正在审核的内容。
  useEffect(() => {
    if (split && active && active.id !== activeId) setActiveId(active.id)
  }, [split, active, activeId])
  useEffect(() => {
    if (detailPanel.current) detailPanel.current.scrollTop = 0
    // 只滚动动态列表，避免行内详情展开时把嵌入演示的页面也拉到选中行。
    const panel = list.current
    if (!split && active?.id && panel) {
      const row = panel.querySelector('[data-current="true"]')
      if (row) panel.scrollTop += row.getBoundingClientRect().top - panel.getBoundingClientRect().top
    }
  }, [active?.id, split])
  const reset = () => {
    setActiveId(undefined)
    setSelected(undefined)
    setLimit(pageSize)
    if (list.current) list.current.scrollTop = 0
  }
  const change = (patch: Partial<typeof filters>) => {
    setFilters({ ...filters, ...patch })
    reset()
  }
  const selectRow = (entry: ActivityEntry) => {
    if (locked) return
    setActiveId(!split && activeId === entry.id ? undefined : entry.id)
  }
  const toggle = (row: InboxRow) => {
    const next = new Set(selected)
    if (next.has(row.id)) next.delete(row.id)
    else next.add(row.id)
    setSelected(next)
  }
  const moveTo = (index: number, focus: boolean) => {
    const next = visible[index]
    if (!next || locked) return
    setActiveId(next.id)
    setLimit(limit => Math.max(limit, index + 1))
    requestAnimationFrame(() => {
      const button = list.current?.querySelector<HTMLButtonElement>('[data-current="true"]')
      button?.scrollIntoView?.({ block: "nearest" })
      if (focus) button?.focus({ preventScroll: true })
    })
  }
  const nextAfterAction = () => {
    const index = active ? visible.indexOf(active) : -1
    const candidates = visible.filter(entry => entry.id !== active?.id && entry.item && urgent(entry))
    const next = visible.slice(index + 1).find(entry => entry.item && urgent(entry)) ?? candidates[0]
    setActiveId(next?.id)
    if (next) setLimit(value => Math.max(value, visible.indexOf(next) + 1))
    requestAnimationFrame(() => list.current?.querySelector('[data-current="true"]')?.scrollIntoView?.({ block: "nearest" }))
  }
  const openReply = ({ inboxId, subscriptionId }: { inboxId: string; subscriptionId: string }) => {
    focusRound(inboxId)
    void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId } })
  }
  const openMission = ({ missionId, subscriptionId }: { missionId: string; subscriptionId: string }) =>
    void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId }, search: { mission: missionId } })

  const detail = active && (active.item ? (
    <ReviewDetail key={active.id} row={active.item} name={title(active)} stand={standName(active)} trigger={active.trigger}
      onLock={setLocked} onHandled={nextAfterAction}
      onOpen={active.pluginEvent !== undefined ? undefined : () => openReply({ inboxId: active.item!.id, subscriptionId: active.subscriptionId })}
      onOpenMission={missionId => openMission({ missionId, subscriptionId: active.subscriptionId })} />
  ) : (
    <section aria-label="动态详情" className="space-y-4 [overflow-wrap:anywhere]">
      <div className="flex items-center gap-2"><ReviewBadge state={entryState(active)} label={active.outcome} /><h2 className="text-sm font-semibold">{kindNames.get(active.kind)}</h2></div>
      <ul><ActivityRow entry={active} conversationName={name} onOpenReply={openReply} onOpenMission={openMission} /></ul>
      {active.kind !== "continuation" && <p className="whitespace-pre-wrap text-sm leading-relaxed">{active.detail || active.title}</p>}
    </section>
  ))

  return (
    <div ref={frame} className="mx-auto flex min-h-0 w-full max-w-[1520px] flex-1 flex-col px-3 pt-3 @min-[540px]:px-6 @min-[540px]:pt-5 @min-[1000px]:px-8">
      <header className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-baseline gap-3">
          <h1 id="activity-title" className={pageTitle}>动态</h1>
          {synced && <span className="text-xs text-text-muted">上次同步 {formatClock(synced.getTime())}</span>}
        </div>
        <div role="group" aria-label="动态操作" className="flex flex-wrap items-center gap-1.5">
          <SyncButton disabled={locked || !!selected} onSynced={setSynced} />
          <Button variant="secondary" size="sm" className="h-8" aria-pressed={!!selected}
            disabled={locked || !selected && !eligible.length} onClick={() => setSelected(selected ? undefined : new Set())}>
            <ListChecks className="size-3.5" aria-hidden />{selected ? "退出多选" : "多选"}
          </Button>
          <DismissButton scope={scopeLabel || "全部动态"} rows={rows} disabled={locked || !!selected} onDone={reset} />
        </div>
      </header>

      <div className="mt-3 flex flex-wrap items-center justify-between gap-x-3 border-b border-border">
        <div role="group" aria-label="动态状态" className="flex max-w-full flex-wrap items-center gap-1 @min-[850px]:gap-3 @max-[490px]:w-full @max-[490px]:justify-between @max-[490px]:gap-0 @max-[335px]:grid @max-[335px]:grid-cols-3">
          {reviewFilters.map(({ key, label }) => (
            <button key={key} type="button" aria-pressed={tab === key} disabled={locked}
              className={cn("flex h-11 shrink-0 items-center justify-center gap-1.5 border-b-2 px-1.5 text-sm transition-colors hover:text-text-primary disabled:cursor-not-allowed @max-[490px]:h-9 @max-[490px]:gap-0.5 @max-[490px]:px-0.5 @max-[490px]:text-[12px]",
                tab === key ? "border-primary font-semibold text-primary" : "border-transparent text-text-secondary")}
              onClick={() => { setTab(key); reset() }}>
              {label}{key !== "all" && key !== "done" && (
                <span className={cn("min-w-5 rounded-md px-1 text-[11px] font-medium tabular-nums leading-5 @max-[490px]:min-w-4 @max-[490px]:leading-4", counts[key] ? reviewColors[key] : "bg-surface-muted text-text-muted")}>{counts[key]}</span>
              )}
            </button>
          ))}
        </div>
        <div className="flex items-center gap-1 py-1.5">
          <select aria-label="动态类型" disabled={locked} className={filterStyle} value={filters.kind} onChange={e => change({ kind: e.target.value })}>
            <option value="">全部类型</option>
            {activityKinds.map(kind => <option value={kind.value} key={kind.value}>{kind.label}</option>)}
          </select>
          <Button variant="ghost" size="sm" disabled={locked} aria-expanded={showFilters} onClick={() => setShowFilters(!showFilters)}>
            <ListFilter className="size-3.5" aria-hidden />筛选{extraFilters || ""}
          </Button>
          <Button variant="ghost" size="icon" aria-label="紧凑列表" title={compact ? "展开列表" : "紧凑列表"} aria-pressed={compact} onClick={() => setCompact(!compact)}>
            {compact ? <Rows2 className="size-4" /> : <Rows3 className="size-4" />}
          </Button>
        </div>
      </div>
      {showFilters && <fieldset disabled={locked} className="flex min-w-0 flex-wrap items-center gap-2 border-b border-border py-2">
        <select className={filterStyle} aria-label="按对话筛选" value={filters.conversation} onChange={e => change({ conversation: e.target.value })}>
          <option value="">全部对话</option>
          {subscriptions.map(sub => <option key={sub.id} value={sub.id}>{sub.name}</option>)}
        </select>
        <select className={filterStyle} aria-label="按 Stand 筛选" value={filters.stand} onChange={e => change({ stand: e.target.value })}>
          <option value="">全部 Stand</option>
          {stands.map(stand => <option key={stand.id} value={stand.id}>{stand.name}</option>)}
        </select>
        <select className={filterStyle} aria-label="按发送策略筛选" value={filters.policy} onChange={e => change({ policy: e.target.value })}>
          <option value="">全部发送策略</option>
          {SEND_POLICY_OPTIONS.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
        </select>
        <Button size="sm" variant="ghost" onClick={() => change(emptyFilters)}>清空筛选</Button>
      </fieldset>}
      {extraFilters > 0 && !showFilters && <div className="flex items-center gap-1 pt-2 text-xs text-text-muted">
        <span className="truncate">{scopeLabel}</span>
        <Button size="icon" className="size-6" variant="ghost" disabled={locked} aria-label="清空筛选" onClick={() => change(emptyFilters)}><X className="size-3.5" /></Button>
      </div>}
      {selected && <div className="mt-2 flex flex-wrap items-center gap-2 rounded-lg bg-primary-soft px-2 py-1.5 text-xs">
        <label className="flex items-center gap-2"><input type="checkbox" className="size-4 accent-primary" checked={chosen.length === eligible.length && !!eligible.length}
          onChange={e => setSelected(new Set(e.target.checked ? eligible.map(row => row.id) : []))} />全选可忽略项</label>
        <span className="mr-auto text-text-secondary">已选 {chosen.length} / {eligible.length}</span>
        <RetrySelected rows={chosen} scope={scopeLabel || "全部动态"} disabled={locked} onDone={reset} />
        <DismissButton rows={chosen} selected scope={scopeLabel || "全部动态"} disabled={locked} onDone={reset} />
      </div>}

      {!visible.length ? <div role="status" className="flex flex-1 flex-col items-center justify-center gap-3 pb-10 text-sm text-text-muted">
        <CheckCheck className="size-7 text-primary" aria-hidden />
        {tab === "draft" ? "没有待审核的动态" : "当前筛选下没有动态"}
        {(tab !== "all" || scopeLabel) && <Button size="sm" variant="secondary" onClick={() => { setTab("all"); change(emptyFilters) }}>查看全部动态</Button>}
      </div> : (
        <div className={cn("min-h-0 flex-1", split && "grid grid-cols-[minmax(0,43fr)_minmax(0,57fr)]")}>
          <div ref={list} className={cn("h-full min-h-0 overflow-y-auto overscroll-contain", split ? "border-r border-border pr-3 pb-6" : "scroll-pb-20 pb-24")}
            onKeyDown={event => {
              if (locked || selected || event.target instanceof HTMLInputElement || event.target instanceof HTMLTextAreaElement ||
                event.target instanceof HTMLSelectElement || event.altKey || event.metaKey || event.ctrlKey) return
              if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return
              event.preventDefault()
              moveTo((active ? visible.indexOf(active) : -1) + (event.key === "ArrowDown" ? 1 : -1), true)
            }}>
            <ol aria-label="动态列表">
              {visible.slice(0, limit).map((entry, index) => {
                const current = active?.id === entry.id
                const state = entryState(entry)
                const heading = tab !== "all" ? index === 0 && reviewFilters.find(item => item.key === tab)?.label :
                  index === 0 && attentionCount ? "需要你处理" : index === attentionCount ? "最近动态" : undefined
                const meta = [entry.item?.message.sender, standName(entry), entry.trigger].filter(Boolean).join(" · ")
                return (
                  <li key={entry.id} className="min-w-0">
                    {heading && <h2 className="flex items-center gap-2 px-2 pb-2 pt-4 text-xs font-semibold text-text-muted">
                      {heading}<span className="font-normal tabular-nums">{tab !== "all" ? visible.length : index === 0 && attentionCount ? attentionCount : visible.length - attentionCount}</span>
                    </h2>}
                    <div className={cn("mb-1 flex min-w-0 items-center rounded-lg border transition-colors",
                      current ? "border-primary/30 bg-primary-soft" : "border-transparent hover:bg-surface-muted/75",
                      selected && entry.item && selected.has(entry.item.id) && "bg-primary-soft")}>
                      {selected && <input type="checkbox" disabled={!entry.item || !canDismiss(entry.item) || locked}
                        checked={!!entry.item && selected.has(entry.item.id)} aria-label={"选择 " + title(entry)}
                        className="ml-2 size-4 shrink-0 accent-primary disabled:opacity-30" onChange={() => entry.item && toggle(entry.item)} />}
                      <button type="button" aria-current={current ? "true" : undefined} data-current={current} disabled={locked}
                        className={cn("min-w-0 flex-1 rounded-lg px-2.5 text-left focus-visible:outline-primary", compact ? "py-2" : "py-2.5")}
                        onClick={() => selected && entry.item && canDismiss(entry.item) ? toggle(entry.item) : selectRow(entry)}>
                        <span className="flex min-w-0 items-center gap-2">
                          <ReviewBadge state={state} item={entry.item} label={entry.kind === "continuation" && entry.status === "pending" ? "接力暂停" : undefined} />
                          <span className="min-w-0 flex-1 truncate text-sm font-medium">{title(entry)}</span>
                          <time className="shrink-0 text-[11px] tabular-nums text-text-muted" dateTime={entry.at}>{formatTime(entry.at)}</time>
                          {!split && <ChevronRight className={cn("size-3.5 text-text-muted", current && "rotate-90")} aria-hidden />}
                        </span>
                        <span className={cn("mt-1 block text-sm leading-[1.55] text-text-secondary [overflow-wrap:anywhere]", compact ? "truncate" : "line-clamp-2")}>
                          {entry.title || entry.detail || "查看详情"}
                        </span>
                        {!compact && <span className="mt-1 block truncate text-xs text-text-muted">
                          {entry.kind === "reply" ? meta || "回复" : [kindNames.get(entry.kind), meta].filter(Boolean).join(" · ")}
                        </span>}
                      </button>
                    </div>
                    {!split && current && <div className="mb-4 rounded-lg border border-border bg-surface p-3">{detail}</div>}
                  </li>
                )
              })}
            </ol>
            {limit < visible.length && <Button variant="ghost" className="mt-3 w-full" onClick={() => setLimit(limit + pageSize)}>加载更多 · 还有 {visible.length - limit} 条</Button>}
          </div>
          {split && <div ref={detailPanel} className="min-h-0 min-w-0 scroll-pb-20 overflow-y-auto overscroll-contain pb-20 pl-5 pt-5 @min-[1000px]:pl-7">{detail}</div>}
        </div>
      )}
    </div>
  )
}
