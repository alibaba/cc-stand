import * as React from "react"
import { Link } from "@tanstack/react-router"
import { CheckCheck, ChevronDown, Inbox as InboxIcon } from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { useInbox, useSubscriptions, useDismissAll, useBlockedInbox } from "@/api/queries"
import { matchesFilter, isOpenItem, isVisibleSendPolicyFilter, SEND_POLICY_FILTERS, type StatusFilter } from "@/lib/labels"
import { toMillis } from "@/lib/time"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import { EmptyState } from "@/components/ui/empty-state"
import { SubscriptionCard } from "@/components/dashboard/inbox-card"
import { BlockedPanel } from "@/components/dashboard/blocked-panel"
import { OverviewHeader } from "@/components/dashboard/overview-header"
import { OnboardingPanel } from "@/components/dashboard/onboarding-panel"
import { Sidebar } from "@/components/sidebar/sidebar"
import { isRoadmapMode } from "@/demo/roadmap/mode"
import { roadmapFrame } from "@/demo/roadmap/session-triggers/layout"
import { isDemoMode } from "@/demo/transport"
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
    if (sendPolicyFilterRaw !== sendPolicyFilter)
      setSendPolicyFilter(sendPolicyFilter)
  }, [setSendPolicyFilter, sendPolicyFilter, sendPolicyFilterRaw])

  const groups = React.useMemo<SubGroup[]>(() => {
    const bySubId = new Map<string, InboxItem[]>()
    for (const item of items) {
      if (!isOpenItem(item)) continue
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
  }, [items, subMap, sendPolicyFilter])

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

  const visibleCount = groups.reduce((sum, group) => sum + group.items.length, 0)
  const blockedCount = blocked.data?.length ?? 0
  const filtered = sendPolicyFilter !== "all"
  const roadmap = isDemoMode && isRoadmapMode()

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar
        addOpen={addOpen}
        onAddOpenChange={setAddOpen}
        stackedOnMobile
        useGuidedFirstSubscription
      />
      <section aria-label="总览" className="flex min-h-0 min-w-0 flex-1 flex-col bg-background">
        <OverviewHeader count={visibleCount} roadmap={roadmap} action={roadmap && (
          <Link to="/conversation-defaults" className="rounded-md px-2 py-1.5 text-sm text-text-muted hover:bg-surface-muted hover:text-text-primary">
            默认规则
          </Link>
        )} />

        <div ref={scrollRef} className="min-h-0 flex-1 overflow-y-auto">
          <div className={cn("flex min-h-full flex-col py-4 sm:py-5",
            roadmap ? roadmapFrame : "mx-auto max-w-6xl px-4 sm:px-6",
            groups.length || blockedCount ? (roadmap ? "justify-start" : "justify-end") : "items-center justify-center")}>
            {groups.length > 0 ? (
              <>
                <div className="mb-3 flex items-center justify-between gap-2 text-xs text-text-muted">
                  <span>{groups.length} 个会话</span>
                  {items.some(isOpenItem) && (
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
            ) : blockedCount > 0 ? null : hasNoSubscriptions ? (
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
                  <button type="button" onClick={() => setSendPolicyFilter("all")} className="mt-2 min-h-11 rounded-md px-3 text-xs font-medium text-primary hover:bg-primary-soft sm:min-h-8">
                    查看全部待处理
                  </button>
                )}
              </div>
            )}
            {blockedCount > 0 && (
              <details className="group mt-3 rounded-md bg-surface-muted/60">
                <summary className="flex cursor-pointer list-none items-center gap-2 px-3 py-2 text-sm text-text-secondary [&::-webkit-details-marker]:hidden">
                  <ChevronDown className="size-4 -rotate-90 group-open:rotate-0" aria-hidden />
                  {blockedCount} 条发送待核对
                </summary>
                <div className="px-3 pb-3"><BlockedPanel /></div>
              </details>
            )}
          </div>
        </div>
      </section>
    </div>
  )
}
