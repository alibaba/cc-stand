import * as React from "react"
import { useNavigate, useParams } from "@tanstack/react-router"
import { AlertTriangle, ChevronDown, ChevronRight, Folder, Pin, Plus, RefreshCw, Users, User, Inbox as InboxIcon, CheckCheck, Sparkles, Pause, Play, Search, X } from "lucide-react"
import type { LucideIcon } from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import {
  useBlockedInbox,
  useDwsStatus,
  useActiveProfiles,
  useInbox,
  useSubscriptionCategories,
  useRefreshSubscriptionCategories,
  useSubscriptions,
  useUpdateSubscription,
  useDismissAll,
} from "@/api/queries"
import type { DWSAvailabilityIssue, Subscription } from "@/types/api"
import {
  STATUS_FILTERS,
  SEND_POLICY_FILTERS,
  isOpenItem,
  isVisibleStatusFilter,
  isVisibleSendPolicyFilter,
  matchesFilter,
  matchesSubscriptionQuery,
} from "@/lib/labels"
import type { StatusFilter } from "@/lib/labels"
import { useAppStore } from "@/stores/app-store"
import { buildDingtalkSubscriptionGroups } from "@/lib/subscription-groups"
import { toMillis, formatRelativeTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import { EmptyState } from "@/components/ui/empty-state"
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"
import { AddSubscriptionDialog } from "@/components/sidebar/add-subscription-dialog"
import { ExternalOrgBadge } from "@/components/inbox/cross-org-notice"
import { SubscriptionName } from "@/components/subscription-name"
import { Input } from "@/components/ui/input"
import { SendPolicyFilter } from "@/components/send-policy-filter"

/** 状态紧急度：值越小越优先 */
const URGENCY: Record<string, number> = {
  failed: 0,
  draft: 1,
  queued: 2,
  processing: 2,
  sent: 3,
  ignored: 4,
  superseded: 5,
}

function mostUrgentStatus(items: { status: string }[]): string {
  let best = "ignored"
  let bestScore = 99
  for (const item of items) {
    const score = URGENCY[item.status] ?? 99
    if (score < bestScore) {
      bestScore = score
      best = item.status
    }
  }
  return best
}

function UnreadCount({ count, active }: { count: number; active: boolean }) {
  if (count <= 0) return null
  return (
    <span
      className={cn(
        "inline-flex h-4 min-w-4 items-center justify-center rounded px-1 font-mono text-[10px] font-medium leading-none tabular-nums",
        active
          ? "bg-primary/15 text-primary"
          : "bg-surface-muted text-text-subtle group-hover/row:bg-border",
      )}
    >
      {count > 99 ? "99+" : count}
    </span>
  )
}

export function Sidebar({
  addOpen: controlledAddOpen,
  onAddOpenChange,
  stackedOnMobile = false,
  useGuidedFirstSubscription = false,
  showSendPolicyFilter = true,
}: {
  addOpen?: boolean
  onAddOpenChange?: (open: boolean) => void
  stackedOnMobile?: boolean
  useGuidedFirstSubscription?: boolean
  showSendPolicyFilter?: boolean
} = {}) {
  const params = useParams({ strict: false }) as { subscriptionId?: string }
  const navigate = useNavigate()
  const subscriptions = useSubscriptions()
  const updateSub = useUpdateSubscription()
  const inbox = useInbox()
  const blocked = useBlockedInbox()
  const dismissAll = useDismissAll()
  const dwsStatus = useDwsStatus()
  // D1 修复引擎未决提示：按订阅归属展示（blank_profile_unresolved）。
  const unresolvedBySub = React.useMemo(() => {
    const map = new Map<string, DWSAvailabilityIssue>()
    for (const issue of dwsStatus.data?.subscription_issues ?? []) {
      if (issue.kind === "blank_profile_unresolved" && issue.subscription_id) {
        map.set(issue.subscription_id, issue)
      }
    }
    return map
  }, [dwsStatus.data])
  // 订阅绑定的组织用组织名展示，不暴露原始 profile id（如 dingd8e11…）。
  const activeProfiles = useActiveProfiles()
  const orgNameByProfile = React.useMemo(() => {
    const map = new Map<string, string>()
    for (const p of activeProfiles.data ?? []) {
      const name = p.organization?.trim()
      if (name) map.set(p.profile?.trim() ?? "", name)
    }
    return map
  }, [activeProfiles.data])
  const statusFilterRaw = useAppStore((s) => s.statusFilter)
  const setStatusFilter = useAppStore((s) => s.setStatusFilter)
  const statusFilter = isVisibleStatusFilter(statusFilterRaw) ? statusFilterRaw : "all"
  const sendPolicyFilterRaw = useAppStore((s) => s.sendPolicyFilter)
  const setSendPolicyFilter = useAppStore((s) => s.setSendPolicyFilter)
  const sendPolicyFilter = isVisibleSendPolicyFilter(sendPolicyFilterRaw)
    ? sendPolicyFilterRaw
    : "all"
  const subscriptionQuery = useAppStore((s) => s.subscriptionQuery)
  const setSubscriptionQuery = useAppStore((s) => s.setSubscriptionQuery)
  const subscriptionGrouping = useAppStore((s) => s.subscriptionGrouping)
  const setSubscriptionGrouping = useAppStore((s) => s.setSubscriptionGrouping)
  const dingtalkMode = subscriptionGrouping === "dingtalk"
  const categoriesQuery = useSubscriptionCategories(dingtalkMode)
  const refreshCategories = useRefreshSubscriptionCategories()
  const dingtalkData = categoriesQuery.data
  // 大列表下用 deferredValue 避免每次按键同步重排
  const deferredQuery = React.useDeferredValue(subscriptionQuery)
  const focusedInboxId = useAppStore((s) => s.focusedInboxId)
  const setFocusedInboxId = useAppStore((s) => s.setFocusedInboxId)
  const [uncontrolledAddOpen, setUncontrolledAddOpen] = React.useState(false)
  const [collapsedGroups, setCollapsedGroups] = React.useState<Record<string, boolean>>({})
  const [mobileExpanded, setMobileExpanded] = React.useState(false)
  const addOpen = controlledAddOpen ?? uncontrolledAddOpen
  const setAddOpen = onAddOpenChange ?? setUncontrolledAddOpen
  const guideOwnsAddAction = useGuidedFirstSubscription &&
    (subscriptions.isLoading || (subscriptions.data?.length ?? 0) === 0)

  React.useEffect(() => {
    if (statusFilterRaw !== statusFilter) setStatusFilter(statusFilter)
  }, [setStatusFilter, statusFilter, statusFilterRaw])

  React.useEffect(() => {
    if (sendPolicyFilterRaw !== sendPolicyFilter)
      setSendPolicyFilter(sendPolicyFilter)
  }, [setSendPolicyFilter, sendPolicyFilter, sendPolicyFilterRaw])

  const items = inbox.data ?? []
  const openCount = items.filter(isOpenItem).length

  // 阻塞按投递动作状态判定：计数与订阅可见性都来自 GET /api/inbox/blocked。
  const blockedEntries = blocked.data ?? []
  const blockedBySub = React.useMemo(() => {
    const map = new Map<string, number>()
    for (const entry of blockedEntries) {
      map.set(entry.subscription_id, (map.get(entry.subscription_id) ?? 0) + 1)
    }
    return map
  }, [blockedEntries])

  // 每个筛选的总计数（用于筛选按钮右侧数字）
  const countByFilter = (key: StatusFilter) => {
    if (key === "all") return items.filter(isOpenItem).length
    if (key === "blocked") return blockedEntries.length
    return items.filter((i) => matchesFilter(i.status, key)).length
  }

  // 按订阅分组 inbox items（memoized）
  const itemsBySub = React.useMemo(() => {
    const map = new Map<string, typeof items>()
    for (const item of items) {
      const list = map.get(item.subscription_id) ?? []
      list.push(item)
      map.set(item.subscription_id, list)
    }
    return map
  }, [items])

  // 每个订阅的当前筛选状态下的匹配计数
  const filterCountBySub = (subId: string, filter: StatusFilter): number => {
    if (filter === "blocked") return blockedBySub.get(subId) ?? 0
    const subItems = itemsBySub.get(subId) ?? []
    if (filter === "all") return subItems.filter(isOpenItem).length
    return subItems.filter((i) => matchesFilter(i.status, filter)).length
  }

  // 自己的订阅（owner_name 有值）
  const selfSub = React.useMemo(
    () => (subscriptions.data ?? []).find((s) => !!s.owner_name) ?? null,
    [subscriptions.data],
  )

  const lastActiveMs = React.useCallback((sub: Subscription): number => {
    const fromSub = toMillis(sub.last_active_at)
    if (fromSub > 0) return fromSub
    const subItems = itemsBySub.get(sub.id) ?? []
    return Math.max(...subItems.map((i) => toMillis(i.updated_at)), 0)
  }, [itemsBySub])

  const shouldShowSub = React.useCallback((sub: Subscription): boolean => {
    if (!!sub.owner_name) return false
    if (sendPolicyFilter !== "all" && sub.send_policy !== sendPolicyFilter)
      return false
    if (statusFilter === "all") return true
    if (statusFilter === "blocked") return (blockedBySub.get(sub.id) ?? 0) > 0
    const subItems = itemsBySub.get(sub.id) ?? []
    return subItems.some((i) => matchesFilter(i.status, statusFilter))
  }, [itemsBySub, statusFilter, sendPolicyFilter, blockedBySub])

  const sortedSubs = React.useMemo(() => {
    const subs = subscriptions.data ?? []
    return subs
      .filter(shouldShowSub)
      .filter((s) => matchesSubscriptionQuery(s, deferredQuery))
      .sort((a, b) => {
        const aItems = itemsBySub.get(a.id) ?? []
        const bItems = itemsBySub.get(b.id) ?? []
        const aUrgency = URGENCY[mostUrgentStatus(aItems)] ?? 99
        const bUrgency = URGENCY[mostUrgentStatus(bItems)] ?? 99
        if (aUrgency !== bUrgency) return aUrgency - bUrgency
        return lastActiveMs(b) - lastActiveMs(a)
      })
  }, [subscriptions.data, shouldShowSub, itemsBySub, lastActiveMs, deferredQuery])

  const subscriptionGroups = React.useMemo(() => {
    const groups = [
      { key: "user", label: "单聊", icon: User, items: [] as Subscription[] },
      { key: "group", label: "群聊", icon: Users, items: [] as Subscription[] },
      { key: "other", label: "其它消息", icon: InboxIcon, items: [] as Subscription[] },
      { key: "paused", label: "已暂停", icon: Pause, items: [] as Subscription[] },
    ]
    const byKey = new Map(groups.map((group) => [group.key, group]))
    for (const sub of sortedSubs) {
      const key = sub.enabled === false
        ? "paused"
        : sub.source.type === "group"
          ? "group"
          : sub.source.type === "user"
            ? "user"
            : "other"
      byKey.get(key)?.items.push(sub)
    }
    for (const group of groups) {
      group.items.sort((a, b) => lastActiveMs(b) - lastActiveMs(a))
    }
    return groups.filter((group) => group.items.length > 0)
  }, [sortedSubs, lastActiveMs])

  const displayGroups: { key: string; label: string; icon: LucideIcon; items: Subscription[] }[] = React.useMemo(() => {
    if (!dingtalkMode || !dingtalkData) return subscriptionGroups
    return buildDingtalkSubscriptionGroups(sortedSubs, dingtalkData, lastActiveMs).map((group) => ({
      key: group.key,
      label: group.label,
      icon: group.kind === "pinned"
        ? Pin
        : group.kind === "direct"
          ? User
          : group.kind === "group"
            ? Users
            : group.kind === "paused"
              ? Pause
              : group.kind === "ungrouped"
                ? InboxIcon
                : Folder,
      items: group.items,
    }))
  }, [dingtalkMode, dingtalkData, subscriptionGroups, sortedSubs, lastActiveMs])

  const toggleGroup = (key: string) => {
    setCollapsedGroups((prev) => ({ ...prev, [key]: !prev[key] }))
  }

  // 点击订阅：有筛选时在当前订阅内按时间从晚到早跳转 inbox
  const handleSubClick = (subId: string) => {
    const subItems = itemsBySub.get(subId) ?? []
    const matchingItems = subItems
      .filter((i) => statusFilter === "all" ? isOpenItem(i) : matchesFilter(i.status, statusFilter))
      .sort((a, b) => toMillis(b.updated_at) - toMillis(a.updated_at))

    if (matchingItems.length === 0) {
      if (params.subscriptionId !== subId) {
        navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: subId } })
      }
      return
    }

    const isSameSub = params.subscriptionId === subId

    if (!isSameSub) {
      // 切换到不同订阅：清空浮标，时间线自动滚到底部
      setFocusedInboxId(null)
      navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: subId } })
      return
    }

    // 同一订阅 + 有筛选：循环遍历（最新 → ... → 最旧 → 回到最新）
    const currentIdx = focusedInboxId
      ? matchingItems.findIndex((i) => i.id === focusedInboxId)
      : -1

    let nextIdx: number
    if (currentIdx < 0) {
      // 没找到当前项 → 从最新开始
      nextIdx = 0
    } else {
      // 循环到下一个（最旧之后回到最新）
      nextIdx = (currentIdx + 1) % matchingItems.length
    }
    setFocusedInboxId(matchingItems[nextIdx].id)
  }

  const renderSubscriptionRow = (
    sub: Subscription,
    Icon: LucideIcon,
  ) => {
    const active = params.subscriptionId === sub.id
    const disabled = sub.enabled === false
    const isSelf = !!sub.owner_name
    const badgeCount = filterCountBySub(sub.id, statusFilter)
    const latestMs = lastActiveMs(sub)
    const name = sub.name || sub.source.target
    const unresolvedIssue = unresolvedBySub.get(sub.id)
    const profile = sub.source.profile?.trim() ?? ""
    const orgName = profile ? orgNameByProfile.get(profile) ?? "" : ""
    return (
      <button
        key={sub.id}
        data-subscription-id={sub.id}
        type="button"
        onClick={() => handleSubClick(sub.id)}
        className={cn(
          "group/row flex w-full cursor-pointer items-center gap-2.5 rounded-md px-2.5 py-2 text-left transition-colors duration-150",
          active ? "bg-primary-soft" : "hover:bg-surface-muted",
          disabled && "opacity-50",
        )}
      >
        <Icon
          className={cn(
            "h-4 w-4 shrink-0",
            isSelf
              ? "text-amber-500"
              : active
                ? "text-primary"
                : "text-text-muted",
          )}
          aria-hidden
        />
        <div className="min-w-0 flex-1">
          <div className="flex min-w-0 items-center gap-1.5">
            {isSelf ? (
              <p className={cn(
                "truncate text-sm",
                active ? "font-medium text-text-primary" : "text-text-secondary",
              )}>
                我自己
              </p>
            ) : (
              <SubscriptionName
                as="p"
                name={name}
                className={cn(
                  "min-w-0 truncate text-sm",
                  active ? "font-medium text-text-primary" : "text-text-secondary",
                )}
              />
            )}
            {orgName && !isSelf && (
              <Tooltip>
                <TooltipTrigger asChild>
                  <span className="max-w-16 shrink-0 truncate rounded bg-surface-muted px-1 text-[10px] leading-4 text-text-subtle">
                    {orgName}
                  </span>
                </TooltipTrigger>
                <TooltipContent side="right">已绑定组织：{orgName}</TooltipContent>
              </Tooltip>
            )}
          </div>
          {(latestMs > 0 || sub.external_org) && (
            <p className="flex items-center gap-1 truncate text-[11px] text-text-subtle">
              {latestMs > 0 && <span className="truncate">{formatRelativeTime(latestMs)}</span>}
              {sub.external_org && <ExternalOrgBadge className="px-1 py-0" />}
            </p>
          )}
        </div>
        <span className="ml-auto flex shrink-0 items-center gap-1">
          {unresolvedIssue && (
            <Tooltip>
              <TooltipTrigger asChild>
                <span aria-label={unresolvedIssue.message} className="flex items-center">
                  <AlertTriangle className="h-3.5 w-3.5 text-warning" aria-hidden />
                </span>
              </TooltipTrigger>
              <TooltipContent side="right">
                <p>{unresolvedIssue.message}</p>
                {unresolvedIssue.action && <p>{unresolvedIssue.action}</p>}
              </TooltipContent>
            </Tooltip>
          )}
          <UnreadCount count={badgeCount} active={active} />
          {!isSelf && (
            <Tooltip>
              <TooltipTrigger asChild>
                <span
                  role="button"
                  tabIndex={0}
                  onClick={(e) => {
                    e.preventDefault()
                    e.stopPropagation()
                    updateSub.mutate(
                      { id: sub.id, patch: { enabled: disabled } },
                      {
                        onSuccess: () =>
                          toast.success(
                            `${name} 已${disabled ? "启用" : "暂停"}`,
                          ),
                        onError: (err) =>
                          errorToast(`更新失败：${err.message}`),
                      },
                    )
                  }}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === " ") {
                      e.preventDefault()
                      e.stopPropagation()
                      e.currentTarget.click()
                    }
                  }}
                  aria-label={disabled ? "启用订阅" : "暂停订阅"}
                  className="flex h-5 w-5 items-center justify-center rounded transition-colors group-hover/row:bg-surface-muted group-hover/row:shadow-[inset_0_0_0_1px_var(--color-border)] hover:!bg-primary-soft"
                >
                  {disabled
                    ? <>
                        <span className="block h-1.5 w-1.5 rounded-full bg-text-muted group-hover/row:hidden" />
                        <Play className="hidden h-3.5 w-3.5 text-primary group-hover/row:block" />
                      </>
                    : <Pause className="hidden h-3.5 w-3.5 text-text-secondary group-hover/row:block" />
                  }
                </span>
              </TooltipTrigger>
              <TooltipContent side="right">
                {disabled
                  ? "当前已暂停，点击启用"
                  : "当前已启用，点击暂停"}
              </TooltipContent>
            </Tooltip>
          )}
        </span>
      </button>
    )
  }

  return (
    <aside
      className={cn(
        "flex shrink-0 flex-col border-border bg-surface",
        stackedOnMobile
          ? "min-h-0 w-full border-b sm:w-[260px] sm:border-b-0 sm:border-r"
          : "w-[260px] border-r",
      )}
    >
      {stackedOnMobile && (
        <div className="flex h-12 shrink-0 items-center justify-between px-3 sm:hidden">
          <button
            type="button"
            aria-expanded={mobileExpanded}
            aria-controls="workbench-subscriptions"
            onClick={() => setMobileExpanded((expanded) => !expanded)}
            className="flex h-11 items-center gap-2 whitespace-nowrap rounded-md px-1 text-sm text-text-secondary"
          >
            <Users className="h-4 w-4 text-text-muted" aria-hidden />
            订阅
            <span className="text-xs tabular-nums text-text-muted">{subscriptions.data?.length ?? 0}</span>
            <ChevronDown className={cn("h-3.5 w-3.5", mobileExpanded && "rotate-180")} aria-hidden />
          </button>
          {!guideOwnsAddAction && (
            <button type="button" onClick={() => setAddOpen(true)} aria-label="添加订阅" className="flex h-11 w-11 items-center justify-center rounded-md text-text-muted hover:bg-surface-muted">
              <Plus className="h-4 w-4" aria-hidden />
            </button>
          )}
        </div>
      )}

      {/* 工作台窄屏由主工具栏提供状态筛选，订阅列表按需展开。 */}
      <div className={cn("shrink-0 border-b border-border p-2", stackedOnMobile && "hidden sm:block")}>
        <div className="flex items-center justify-between px-2 pb-1 pt-1">
          <p className="text-xs font-medium text-text-subtle">状态筛选</p>
          <button
            type="button"
            onClick={() =>
              dismissAll.mutate(undefined, {
                onSuccess: ({ dismissed }) =>
                  toast.success(dismissed > 0 ? "全部已忽略" : "没有待处理消息"),
                onError: (err) => errorToast(`忽略失败：${err.message}`),
              })
            }
            disabled={openCount === 0 || dismissAll.isPending}
            title={openCount > 0 ? "忽略全部订阅的待处理消息" : "没有待处理消息"}
            className="flex cursor-pointer items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-50"
          >
            <CheckCheck className="h-3 w-3" />
            <span>全部忽略</span>
          </button>
        </div>
        <div role="radiogroup" aria-label="消息处理状态筛选">
          {STATUS_FILTERS.map(({ key, label }) => {
            const active = statusFilter === key
            const count = countByFilter(key)
            return (
              <button
                key={key}
                type="button"
                role="radio"
                aria-checked={active}
                onClick={() => setStatusFilter(key)}
                className={cn(
                  "flex h-7 w-full cursor-pointer items-center justify-between rounded-md px-2 text-sm transition-colors duration-150",
                  active
                    ? "bg-primary-soft font-medium text-primary"
                    : "text-text-secondary hover:bg-surface-muted",
                )}
              >
                <span>{label}</span>
                {count > 0 && (
                  <span
                    className={cn(
                      "font-mono text-xs",
                      active ? "text-primary" : "text-text-subtle",
                    )}
                  >
                    {count}
                  </span>
                )}
              </button>
            )
          })}
        </div>
      </div>

      {/* 我自己：固定快捷入口，永远不暂停 */}
      {selfSub && (
        <div className={cn("border-b border-border px-2 py-2", stackedOnMobile && !mobileExpanded && "hidden sm:block")}>
          {renderSubscriptionRow(selfSub, Sparkles)}
        </div>
      )}

      {/* 订阅列表 */}
      <div
        id={stackedOnMobile ? "workbench-subscriptions" : undefined}
        className={cn("min-h-0 flex-1 flex-col", stackedOnMobile ? "max-h-[38dvh] sm:max-h-none" : "flex", stackedOnMobile && (mobileExpanded ? "flex" : "hidden sm:flex"))}
      >
        <div className={cn("shrink-0 items-center justify-between px-4 pb-1 pt-3", stackedOnMobile ? "hidden sm:flex" : "flex")}>
          <p className="text-xs font-medium text-text-subtle">订阅</p>
          {!guideOwnsAddAction && (
            <button
              type="button"
              onClick={() => setAddOpen(true)}
              aria-label="添加订阅"
              title="添加订阅"
              className="cursor-pointer rounded p-1 text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary"
            >
              <Plus className="h-3.5 w-3.5" />
            </button>
          )}
        </div>
        {/* 关键词搜索：按名称/用户/群等维度前端过滤 */}
        <div className="shrink-0 px-2 pb-2">
          <div className="relative">
            <Search className="pointer-events-none absolute left-2 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-subtle" aria-hidden />
            <Input
              value={subscriptionQuery}
              onChange={(e) => setSubscriptionQuery(e.target.value)}
              placeholder="搜索订阅…"
              aria-label="搜索订阅"
              className="pl-7 pr-7"
            />
            {subscriptionQuery && (
              <button
                type="button"
                onClick={() => setSubscriptionQuery("")}
                aria-label="清除搜索"
                title="清除搜索"
                className="absolute right-1.5 top-1/2 -translate-y-1/2 cursor-pointer rounded p-0.5 text-text-subtle transition-colors hover:bg-surface-muted hover:text-text-primary"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            )}
          </div>
        </div>
        <div className="shrink-0 px-2 pb-2">
          <div className="flex items-center gap-1">
            <div
              role="group"
              aria-label="订阅分组方式"
              className="flex min-w-0 flex-1 rounded-md border border-border p-0.5"
            >
              <button
                type="button"
                aria-pressed={!dingtalkMode}
                onClick={() => setSubscriptionGrouping("default")}
                className={cn(
                  "flex-1 cursor-pointer rounded px-2 py-1 text-[11px] transition-colors",
                  !dingtalkMode
                    ? "bg-primary-soft font-medium text-primary"
                    : "text-text-secondary hover:bg-surface-muted",
                )}
              >
                类型
              </button>
              <button
                type="button"
                aria-pressed={dingtalkMode}
                onClick={() => setSubscriptionGrouping("dingtalk")}
                className={cn(
                  "flex-1 cursor-pointer rounded px-2 py-1 text-[11px] transition-colors",
                  dingtalkMode
                    ? "bg-primary-soft font-medium text-primary"
                    : "text-text-secondary hover:bg-surface-muted",
                )}
              >
                钉钉分组
              </button>
            </div>
            {dingtalkMode && (
              <Tooltip>
                <TooltipTrigger asChild>
                  <button
                    type="button"
                    aria-label="刷新钉钉分组"
                    title="刷新钉钉分组"
                    onClick={() =>
                      refreshCategories.mutate(undefined, {
                        onSuccess: () => toast.success("钉钉分组已刷新"),
                        onError: (err) => errorToast(`刷新钉钉分组失败：${err.message}`),
                      })
                    }
                    disabled={refreshCategories.isPending}
                    className="flex h-6 w-6 shrink-0 cursor-pointer items-center justify-center rounded-md text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    <RefreshCw className={cn("h-3.5 w-3.5", refreshCategories.isPending && "animate-spin")} aria-hidden />
                  </button>
                </TooltipTrigger>
                <TooltipContent side="right">刷新钉钉分组（重新读取钉钉会话分组）</TooltipContent>
              </Tooltip>
            )}
          </div>
          {dingtalkMode && categoriesQuery.isFetching && !dingtalkData && (
            <p className="mt-1 px-1 text-[11px] text-text-subtle">正在读取钉钉分组…</p>
          )}
          {dingtalkMode && categoriesQuery.isError && (
            <p role="alert" className="mt-1 flex items-center gap-1 px-1 text-[11px] text-destructive">
              <span className="min-w-0 flex-1 truncate">钉钉分组读取失败，已回退到类型分组</span>
              <button type="button" onClick={() => void categoriesQuery.refetch()} className="underline">重试</button>
            </p>
          )}
          {dingtalkMode && dingtalkData?.warning && (
            <p role="status" className="mt-1 flex items-center gap-1 px-1 text-[11px] text-warning">
              <span className="min-w-0 flex-1 truncate">{dingtalkData.warning}</span>
              <button
                type="button"
                onClick={() =>
                  refreshCategories.mutate(undefined, {
                    onSuccess: () => toast.success("钉钉分组已刷新"),
                    onError: (err) => errorToast(`刷新钉钉分组失败：${err.message}`),
                  })
                }
                className="underline"
              >
                刷新
              </button>
            </p>
          )}
        </div>
        {showSendPolicyFilter && (
          <div className="shrink-0 px-2 pb-2">
            <SendPolicyFilter compact value={sendPolicyFilter} onChange={setSendPolicyFilter} />
          </div>
        )}
        <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-2">
          {subscriptions.data?.length === 0 && (
            <EmptyState
              icon={InboxIcon}
              title="还没有订阅"
              description={guideOwnsAddAction
                ? "请按页面引导选择工作方式并添加第一个订阅。"
                : "点击右上角 + 搜索人或群，创建第一个订阅。"}
            />
          )}
          {(subscriptions.data?.length ?? 0) > 0 && sortedSubs.length === 0 && (
            <EmptyState
              icon={InboxIcon}
              title="没有匹配的订阅"
              description={
                deferredQuery.trim()
                  ? `没有订阅匹配「${deferredQuery.trim()}」，试试其它关键词或清除搜索。`
                  : sendPolicyFilter !== "all"
                    ? `当前发送策略筛选为「${SEND_POLICY_FILTERS.find((f) => f.key === sendPolicyFilter)?.label ?? sendPolicyFilter}」，没有匹配的订阅。`
                    : `当前没有「${STATUS_FILTERS.find((f) => f.key === statusFilter)?.label ?? statusFilter}」状态的消息。`
              }
            />
          )}
          <div className="space-y-1.5">
            {displayGroups.map((group) => {
              const GroupIcon = group.icon
              const collapsed = collapsedGroups[group.key] === true
              const Chevron = collapsed ? ChevronRight : ChevronDown
              return (
                <section key={group.key} className="space-y-0.5">
                  <button
                    type="button"
                    onClick={() => toggleGroup(group.key)}
                    aria-expanded={!collapsed}
                    className="flex h-7 w-full cursor-pointer items-center gap-1.5 rounded-md px-2 text-left text-xs font-medium text-text-secondary transition-colors hover:bg-surface-muted hover:text-text-primary"
                  >
                    <Chevron className="h-3.5 w-3.5 shrink-0 text-text-subtle" aria-hidden />
                    <GroupIcon className="h-3.5 w-3.5 shrink-0 text-text-muted" aria-hidden />
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <span className="min-w-0 flex-1 truncate">{group.label}</span>
                      </TooltipTrigger>
                      <TooltipContent side="right" className="max-w-[420px] break-all">
                        {group.label}
                      </TooltipContent>
                    </Tooltip>
                    <span className="font-mono text-[11px] text-text-subtle">{group.items.length}</span>
                  </button>
                  {!collapsed && (
                    <div className="space-y-0.5">
                      {group.items.map((sub) => {
                        const Icon = sub.source.type === "group"
                          ? Users
                          : sub.source.type === "user"
                            ? User
                            : InboxIcon
                        return renderSubscriptionRow(sub, Icon)
                      })}
                    </div>
                  )}
                </section>
              )
            })}
          </div>
        </div>
      </div>

      <AddSubscriptionDialog open={addOpen} onOpenChange={setAddOpen} />
    </aside>
  )
}
