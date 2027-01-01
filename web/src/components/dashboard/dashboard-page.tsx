import * as React from "react"
import { CheckCheck, ChevronDown, Inbox as InboxIcon, X } from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { useInbox, useSubscriptions, useDismissAll, useBlockedInbox } from "@/api/queries"
import { matchesFilter, isOpenItem, isVisibleStatusFilter, isVisibleSendPolicyFilter, STATUS_FILTERS, SEND_POLICY_FILTERS, type StatusFilter } from "@/lib/labels"
import { toMillis } from "@/lib/time"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import { EmptyState } from "@/components/ui/empty-state"
import { SubscriptionCard } from "@/components/dashboard/inbox-card"
import { BlockedPanel } from "@/components/dashboard/blocked-panel"
import { OnboardingPanel } from "@/components/dashboard/onboarding-panel"
import { Sidebar } from "@/components/sidebar/sidebar"
import { SendPolicyFilter } from "@/components/send-policy-filter"
import type { InboxItem, Subscription } from "@/types/api"

const URGENCY: StatusFilter[] = ["failed", "draft", "running"]

function urgencyOf(item: InboxItem): number {
  for (let i = 0; i < URGENCY.length; i++) {
    if (matchesFilter(item.status, URGENCY[i])) return i
  }
  return URGENCY.length
}

interface SubGroup {
  subscription: Subscription
  items: InboxItem[]
  urgency: number
  latestTime: number
}

const FILTER_TABS = STATUS_FILTERS

function useColumnCount() {
  const [cols, setCols] = React.useState(3)
  React.useEffect(() => {
    const update = () => {
      const w = window.innerWidth
      setCols(w >= 1024 ? 3 : w >= 768 ? 2 : 1)
    }
    update()
    window.addEventListener("resize", update)
    return () => window.removeEventListener("resize", update)
  }, [])
  return cols
}

function MasonryColumns({ groups }: { groups: SubGroup[] }) {
  const colCount = useColumnCount()
  const columns = React.useMemo(() => {
    const cols: SubGroup[][] = Array.from({ length: colCount }, () => [])
    for (let i = 0; i < groups.length; i++) {
      cols[i % colCount].push(groups[i])
    }
    return cols
  }, [groups, colCount])

  return (
    <div className="grid grid-cols-1 items-end gap-3 md:grid-cols-2 lg:grid-cols-3">
      {columns.map((col, ci) => (
        <div key={ci} className="flex flex-col-reverse gap-3">
          {col.map((g, i) => (
            <SubscriptionCard
              key={g.subscription.id}
              subscription={g.subscription}
              items={g.items}
              temporary={g.items.some((item) => !!item.talk_id)}
              autoExpandFirst={ci === 0 && i === 0}
            />
          ))}
        </div>
      ))}
    </div>
  )
}

export function DashboardPage() {
  const inbox = useInbox()
  const subscriptions = useSubscriptions()
  const dismissAll = useDismissAll()
  const blocked = useBlockedInbox()
  const statusFilterRaw = useAppStore((s) => s.statusFilter)
  const setStatusFilter = useAppStore((s) => s.setStatusFilter)
  const statusFilter = isVisibleStatusFilter(statusFilterRaw) ? statusFilterRaw : "all"
  const sendPolicyFilterRaw = useAppStore((s) => s.sendPolicyFilter)
  const setSendPolicyFilter = useAppStore((s) => s.setSendPolicyFilter)
  const sendPolicyFilter = isVisibleSendPolicyFilter(sendPolicyFilterRaw)
    ? sendPolicyFilterRaw
    : "all"
  const scrollRef = React.useRef<HTMLDivElement>(null)
  const hasScrolled = React.useRef(false)
  const [addOpen, setAddOpen] = React.useState(false)

  const items = inbox.data ?? []
  const subMap = React.useMemo(() => {
    const result = new Map((subscriptions.data ?? []).map((s) => [s.id, s]))
    for (const item of inbox.data ?? []) {
      // 仅信任后端验证的 talk 标记；普通未知订阅仍不进入工作台。
      if (!item.talk_id || result.has(item.subscription_id)) continue
      result.set(item.subscription_id, {
        id: item.subscription_id,
        name: item.subscription || item.source.target,
        platform: "dingtalkdws",
        source: item.source,
        mode: item.mode,
        send_policy: item.send_policy,
        rules: "",
        execution_rules: "",
        reply_rules: "",
      })
    }
    return result
  }, [subscriptions.data, inbox.data])
  const hasNoSubscriptions = !subscriptions.isLoading && subMap.size === 0

  React.useEffect(() => {
    if (statusFilterRaw !== statusFilter) setStatusFilter(statusFilter)
  }, [setStatusFilter, statusFilter, statusFilterRaw])

  React.useEffect(() => {
    if (sendPolicyFilterRaw !== sendPolicyFilter)
      setSendPolicyFilter(sendPolicyFilter)
  }, [setSendPolicyFilter, sendPolicyFilter, sendPolicyFilterRaw])

	const counts = React.useMemo(() => {
		const m: Record<string, number> = {}
		for (const { key } of FILTER_TABS) m[key] = 0
		for (const item of items) {
			if (isOpenItem(item)) m.all++
			for (const { key } of FILTER_TABS) {
				if (key === "all" || key === "blocked") continue
				if (matchesFilter(item.status, key)) m[key]++
      }
    }
    // 阻塞按投递动作状态判定，计数来自 GET /api/inbox/blocked 聚合。
    m.blocked = blocked.data?.length ?? 0
    return m
  }, [items, blocked.data])

  // 发送策略筛选计数：按订阅 send_policy 归属统计未关闭 item 数。
  // subscription 是权威来源；item 自带 send_policy 是同一份快照，仅作兜底。
  const policyCounts = React.useMemo(() => {
    const m: Record<string, number> = {}
    for (const { key } of SEND_POLICY_FILTERS) m[key] = 0
    for (const item of items) {
      if (!isOpenItem(item)) continue
      const sub = subMap.get(item.subscription_id)
      const policy = sub?.send_policy ?? item.send_policy
      if (policy && m[policy] !== undefined) m[policy]++
      m.all++
    }
    return m
  }, [items, subMap])

  const showAll = statusFilter === "all"
  const showBlocked = statusFilter === "blocked"

  const groups = React.useMemo<SubGroup[]>(() => {
    const bySubId = new Map<string, InboxItem[]>()
    for (const item of items) {
      if (showAll && !isOpenItem(item)) continue
      if (!showAll && !matchesFilter(item.status, statusFilter)) continue
      const list = bySubId.get(item.subscription_id) ?? []
      list.push(item)
      bySubId.set(item.subscription_id, list)
    }

    const result: SubGroup[] = []
    for (const [subId, subItems] of bySubId) {
      const subscription = subMap.get(subId)
      if (!subscription) continue
      if (sendPolicyFilter !== "all" && subscription.send_policy !== sendPolicyFilter)
        continue
      let bestUrgency = URGENCY.length
      let latestTime = 0
      for (const item of subItems) {
        const u = urgencyOf(item)
        if (u < bestUrgency) bestUrgency = u
        const t = toMillis(item.updated_at)
        if (t > latestTime) latestTime = t
      }
      result.push({ subscription, items: subItems, urgency: bestUrgency, latestTime })
    }

    result.sort((a, b) => {
      if (a.urgency !== b.urgency) return a.urgency - b.urgency
      return b.latestTime - a.latestTime
    })

    return result
  }, [items, subMap, statusFilter, showAll, sendPolicyFilter])

  React.useEffect(() => {
    const el = scrollRef.current
    if (!el || groups.length === 0) return
    if (!hasScrolled.current) {
      hasScrolled.current = true
      el.scrollTop = el.scrollHeight
    } else {
      const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 80
      if (atBottom) el.scrollTop = el.scrollHeight
    }
  }, [groups])

  const visibleCount = showBlocked ? (blocked.data?.length ?? 0) : groups.reduce((sum, group) => sum + group.items.length, 0)
  const filtered = statusFilter !== "all" || sendPolicyFilter !== "all"
  const title = showAll ? "待处理" : FILTER_TABS.find((filter) => filter.key === statusFilter)?.label ?? "工作台"

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar
        items={items}
        addOpen={addOpen}
        onAddOpenChange={setAddOpen}
        stackedOnMobile
        useGuidedFirstSubscription
        showSendPolicyFilter={false}
      />
      <section aria-label="工作台" className="flex min-h-0 min-w-0 flex-1 flex-col bg-background">
        <div className="shrink-0 border-b border-border bg-surface">
          <div className="mx-auto max-w-6xl px-4 pb-4 pt-5 sm:px-6">
            <div className="mb-4 flex items-center justify-between gap-3">
              <div className="flex min-w-0 items-baseline gap-2">
                <h1 className="whitespace-nowrap text-lg font-semibold tracking-tight text-text-primary">{title}</h1>
                <span className="text-sm tabular-nums text-text-muted">{visibleCount}</span>
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                <div className="relative">
                  <select
                    aria-label="消息处理状态筛选"
                    value={statusFilter}
                    onChange={(event) => setStatusFilter(event.target.value as StatusFilter)}
                    className="h-11 max-w-40 appearance-none rounded-md border border-border bg-surface pl-3 pr-8 text-xs text-text-secondary hover:bg-surface-muted sm:h-9"
                  >
                    {FILTER_TABS.map(({ key, label }) => (
                      <option key={key} value={key}>{key === "all" ? "全部状态" : label}{counts[key] > 0 ? ` · ${counts[key]}` : ""}</option>
                    ))}
                  </select>
                  <ChevronDown className="pointer-events-none absolute right-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" aria-hidden />
                </div>
                {filtered && (
                  <button
                    type="button"
                    aria-label="清除筛选"
                    title="清除筛选"
                    onClick={() => { setStatusFilter("all"); setSendPolicyFilter("all") }}
                    className="flex h-11 w-11 items-center justify-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary sm:h-9 sm:w-9"
                  >
                    <X className="h-4 w-4" aria-hidden />
                  </button>
                )}
              </div>
            </div>
            <p className="mb-2 text-xs font-medium text-text-secondary">发送策略</p>
            <SendPolicyFilter value={sendPolicyFilter} onChange={setSendPolicyFilter} counts={policyCounts} disabled={subscriptions.isLoading} />
          </div>
        </div>

        <div ref={scrollRef} className="min-h-0 flex-1 overflow-y-auto">
          <div className={cn("mx-auto flex min-h-full max-w-6xl flex-col px-4 py-4 sm:px-6 sm:py-5", !showBlocked && (groups.length > 0 ? "justify-end" : "items-center justify-center"))}>
            {showBlocked ? (
              <BlockedPanel />
            ) : groups.length > 0 ? (
              <>
                <div className="mb-3 flex items-center justify-between gap-2 text-xs text-text-muted">
                  <span>{groups.length} 个会话</span>
                  {counts.all > 0 && (
                    <button
                      type="button"
                      onClick={() => dismissAll.mutate(undefined, {
                        onSuccess: () => toast.success("全部已忽略"),
                        onError: (err) => errorToast(`操作失败：${err.message}`),
                      })}
                      disabled={dismissAll.isPending}
                      className="flex min-h-8 items-center gap-1.5 whitespace-nowrap rounded-md px-2 hover:bg-surface-muted hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-50"
                    >
                      <CheckCheck className="h-3.5 w-3.5" aria-hidden />
                      全部忽略
                    </button>
                  )}
                </div>
                {/* 独立分列并从底部向上堆叠，保持原有瀑布流的浏览顺序。 */}
                <MasonryColumns groups={groups} />
              </>
            ) : hasNoSubscriptions ? (
              <OnboardingPanel onAddSubscription={() => setAddOpen(true)} />
            ) : (
              <div className="w-full max-w-md text-center">
                <EmptyState
                  icon={InboxIcon}
                  title={sendPolicyFilter !== "all" ? "没有匹配的消息" : "一切正常"}
                  description={
                    sendPolicyFilter !== "all"
                      ? `当前发送策略筛选为「${SEND_POLICY_FILTERS.find((f) => f.key === sendPolicyFilter)?.label ?? sendPolicyFilter}」，没有需要处理的消息；其它策略下可能仍有待办。`
                      : "当前没有需要处理的消息。"
                  }
                />
                {filtered && (
                  <button type="button" onClick={() => { setStatusFilter("all"); setSendPolicyFilter("all") }} className="mt-2 min-h-11 rounded-md px-3 text-xs font-medium text-primary hover:bg-primary-soft sm:min-h-8">
                    查看全部待处理
                  </button>
                )}
              </div>
            )}
          </div>
        </div>
      </section>
    </div>
  )
}
