import * as React from "react"
import { Link, useNavigate, useParams } from "@tanstack/react-router"
import { Activity, AlertTriangle, ChevronDown, LayoutDashboard, ListChecks, ListFilter, MessageSquare, Plus, Settings2, Users, Inbox as InboxIcon, Sparkles, Pause, Play, Search, Square, SquareCheck, X } from "lucide-react"
import type { LucideIcon } from "lucide-react"
import { toast } from "sonner"
import { isDemoMode } from "@/demo/transport"
import { isRoadmapMode } from "@/demo/roadmap/mode"
import { roadmapSidebarRow } from "@/demo/roadmap/session-triggers/layout"
import { dropScriptUi, isNamedStand, useRoadmapView } from "@/demo/roadmap/session-triggers/stands"
import { useStands } from "@/demo/roadmap/session-triggers/api"
import { GlobalBadge } from "@/demo/roadmap/session-triggers/CcStand"
import { NewStandDialog } from "@/demo/roadmap/session-triggers/NewStandDialog"
import { AddConversationDialog } from "@/demo/roadmap/session-triggers/AddConversationDialog"
import { ConversationBatchBar } from "@/demo/roadmap/session-triggers/ConversationBatchBar"
import { ConversationRuleMarks } from "@/demo/roadmap/session-triggers/ConversationRuleMarks"
import { StandAvatar } from "@/components/stand-avatar"
import { errorToast } from "@/lib/error-toast"
import {
  useDwsStatus,
  useActiveProfiles,
  useInbox,
  useSubscriptions,
  useUpdateSubscription,
} from "@/api/queries"
import type { DWSAvailabilityIssue, Subscription } from "@/types/api"
import {
  isOpenItem,
  isVisibleSendPolicyFilter,
  matchesSubscriptionQuery,
} from "@/lib/labels"
import { useAppStore } from "@/stores/app-store"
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
import { Segmented } from "@/components/ui/segmented"
import { SendPolicyFilter } from "@/components/send-policy-filter"

const sidebarRowClass = "flex w-full cursor-pointer items-center gap-2.5 rounded-md px-2.5 py-2 text-left transition-colors duration-150"
const sidebarLinkClass = sidebarRowClass + " group text-sm text-text-secondary hover:bg-surface-muted data-[status=active]:bg-primary-soft data-[status=active]:font-medium data-[status=active]:text-text-primary"
const sidebarLinkIconClass = "size-4 shrink-0 text-text-muted group-data-[status=active]:text-primary"
type ConversationTypeFilter = "all" | "user" | "group"
type SubscriptionStateFilter = "all" | "active" | "paused"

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
  runtimeSessions,
}: {
  addOpen?: boolean
  onAddOpenChange?: (open: boolean) => void
  stackedOnMobile?: boolean
  useGuidedFirstSubscription?: boolean
  runtimeSessions?: React.ReactNode
} = {}) {
  const unifiedConversations = isDemoMode && isRoadmapMode()
  const listLabel = unifiedConversations ? "对话" : "订阅"
  const typeLabel = unifiedConversations ? "对话类型" : "会话类型"
  const params = useParams({ strict: false }) as { subscriptionId?: string; standId?: string }
  const navigate = useNavigate()
  const subscriptions = useSubscriptions()
  const updateSub = useUpdateSubscription()
  const inbox = useInbox()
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
  const sendPolicyFilterRaw = useAppStore((s) => s.sendPolicyFilter)
  const setSendPolicyFilter = useAppStore((s) => s.setSendPolicyFilter)
  const sendPolicyFilter = isVisibleSendPolicyFilter(sendPolicyFilterRaw)
    ? sendPolicyFilterRaw
    : "all"
  const subscriptionQuery = useAppStore((s) => s.subscriptionQuery)
  const setSubscriptionQuery = useAppStore((s) => s.setSubscriptionQuery)
  // 大列表下用 deferredValue 避免每次按键同步重排
  const deferredQuery = React.useDeferredValue(subscriptionQuery)
  const focusedInboxId = useAppStore((s) => s.focusedInboxId)
  const setFocusedInboxId = useAppStore((s) => s.setFocusedInboxId)
  const [uncontrolledAddOpen, setUncontrolledAddOpen] = React.useState(false)
  const [mobileExpanded, setMobileExpanded] = React.useState(isDemoMode)
  const [filtersOpen, setFiltersOpen] = React.useState(false)
  const [conversationType, setConversationType] = React.useState<ConversationTypeFilter>("all")
  const [subscriptionState, setSubscriptionState] = React.useState<SubscriptionStateFilter>("all")
  const filterArea = React.useRef<HTMLDivElement>(null)
  const filterTrigger = React.useRef<HTMLButtonElement>(null)
  const filterPanelId = React.useId()
  const hasFilters = conversationType !== "all" || subscriptionState !== "all" || sendPolicyFilter !== "all"
  const addOpen = controlledAddOpen ?? uncontrolledAddOpen
  const setAddOpen = onAddOpenChange ?? setUncontrolledAddOpen
  const guideOwnsAddAction = useGuidedFirstSubscription &&
    (subscriptions.isLoading || (subscriptions.data?.length ?? 0) === 0)

  React.useEffect(() => {
    if (sendPolicyFilterRaw !== sendPolicyFilter)
      setSendPolicyFilter(sendPolicyFilter)
  }, [setSendPolicyFilter, sendPolicyFilter, sendPolicyFilterRaw])

  React.useEffect(() => {
    if (!filtersOpen) return
    const closeOutside = (event: PointerEvent) => {
      if (event.target instanceof Node && !filterArea.current?.contains(event.target)) setFiltersOpen(false)
    }
    document.addEventListener("pointerdown", closeOutside)
    return () => document.removeEventListener("pointerdown", closeOutside)
  }, [filtersOpen])

  const items = inbox.data ?? []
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
    if (sub.owner_name) return false
    if (sendPolicyFilter !== "all" && sub.send_policy !== sendPolicyFilter)
      return false
    if (conversationType !== "all" && sub.source.type !== conversationType)
      return false
    if (subscriptionState !== "all" && (sub.enabled === false) !== (subscriptionState === "paused"))
      return false
    return true
  }, [conversationType, sendPolicyFilter, subscriptionState])

  const sortedSubs = React.useMemo(() => {
    const subs = subscriptions.data ?? []
    return subs
      .filter(shouldShowSub)
      .filter((s) => matchesSubscriptionQuery(s, deferredQuery))
      .sort((a, b) => {
        const pausedOrder = Number(a.enabled === false) - Number(b.enabled === false)
        return pausedOrder || lastActiveMs(b) - lastActiveMs(a)
      })
  }, [subscriptions.data, shouldShowSub, lastActiveMs, deferredQuery])

  // 路线图：多选对话，批量修改或结束后台进程；null 表示不在多选
  const [selection, setSelection] = React.useState<string[] | null>(null)
  // 剧本这一步要求打开多选
  const scriptUi = useRoadmapView((state) => state.scriptUi)
  React.useEffect(() => {
    if (scriptUi) setSelection(scriptUi.selectedConversations ?? null)
  }, [scriptUi])
  // 筛掉、看不见的不算选中
  const selected = (selection ?? []).filter(id => sortedSubs.some(sub => sub.id === id))
  /** 你自己进出多选、改选中的对话 */
  const select = (ids: string[] | null) => {
    dropScriptUi("selectedConversations")
    setSelection(ids)
  }
  const toggleSelected = (id: string) => select(selected.includes(id) ? selected.filter(item => item !== id) : [...selected, id])

  const stands = useStands()
  // 全局 Stand 排第一（带「全局」），下面是专职 Stand；本对话的 Stand 只在自己的对话里
  const standChats = unifiedConversations ? stands.filter(stand => stand.global || isNamedStand(stand))
    .sort((a, b) => Number(Boolean(b.global)) - Number(Boolean(a.global))) : []
  const [standsCollapsed, setStandsCollapsedState] = React.useState(() => localStorage.getItem("cc-stand-sidebar-stands-collapsed") === "1")
  const setStandsCollapsed = (collapsed: boolean) => {
    localStorage.setItem("cc-stand-sidebar-stands-collapsed", collapsed ? "1" : "0")
    setStandsCollapsedState(collapsed)
  }
  const hasConversations = (subscriptions.data?.length ?? 0) > 0 || (unifiedConversations && stands.length > 0)

  // 再次点击当前订阅时，按时间从晚到早定位待处理消息
  const handleSubClick = (subId: string) => {
    const subItems = itemsBySub.get(subId) ?? []
    const matchingItems = subItems
      .filter(isOpenItem)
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

    // 同一订阅：循环遍历（最新 → ... → 最旧 → 回到最新）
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
    leadingIcon: LucideIcon,
  ) => {
    const selecting = selection !== null
    const picked = selected.includes(sub.id)
    const Icon = !selecting ? leadingIcon : picked ? SquareCheck : Square
    const active = params.subscriptionId === sub.id
    const disabled = sub.enabled === false
    const isSelf = !!sub.owner_name
    const badgeCount = (itemsBySub.get(sub.id) ?? []).filter(isOpenItem).length
    const latestMs = lastActiveMs(sub)
    const name = sub.name || sub.source.target
    const unresolvedIssue = unresolvedBySub.get(sub.id)
    const profile = sub.source.profile?.trim() ?? ""
    const orgName = profile ? orgNameByProfile.get(profile) ?? "" : ""
    return (
      <button
        key={sub.id}
        data-subscription-id={sub.id}
        aria-current={unifiedConversations && active ? "page" : undefined}
        type="button"
        role={selecting ? "checkbox" : undefined}
        aria-checked={selecting ? picked : undefined}
        onClick={() => selecting ? toggleSelected(sub.id) : handleSubClick(sub.id)}
        className={cn(
          "group/row",
          unifiedConversations ? roadmapSidebarRow : sidebarRowClass,
          unifiedConversations && "min-h-13",
          active ? "bg-primary-soft" : "hover:bg-surface-muted",
          disabled && "opacity-50",
        )}
      >
        <span className={unifiedConversations ? "grid size-6 shrink-0 place-items-center" : "contents"}>
        <Icon
          className={cn(
            "h-4 w-4 shrink-0",
            active || picked ? "text-primary" : "text-text-muted",
          )}
          aria-hidden
        />
        </span>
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
          {((!isSelf && latestMs > 0) || sub.external_org) && (
            <p className="flex items-center gap-1 truncate text-[11px] text-text-subtle">
              {!isSelf && latestMs > 0 && <span className="truncate">{formatRelativeTime(latestMs)}</span>}
              {sub.external_org && <ExternalOrgBadge className="px-1 py-0" />}
              {unifiedConversations && <ConversationRuleMarks subscription={sub} />}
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
          {!isSelf && !selecting && (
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
                  aria-label={`${disabled ? "启用" : "暂停"}${listLabel}`}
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
        "flex shrink-0 flex-col bg-surface-muted/35",
        stackedOnMobile
          ? "min-h-0 w-full sm:w-app-sidebar"
          : "w-app-sidebar",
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
            {runtimeSessions && !unifiedConversations ? "会话" : listLabel}
            <span className="text-xs tabular-nums text-text-muted">{subscriptions.data?.length ?? 0}</span>
            <ChevronDown className={cn("h-3.5 w-3.5", mobileExpanded && "rotate-180")} aria-hidden />
          </button>
          {!guideOwnsAddAction && (
            <button type="button" onClick={() => setAddOpen(true)} aria-label={`添加${listLabel}`} className="flex h-11 w-11 items-center justify-center rounded-md text-text-muted hover:bg-surface-muted">
              <Plus className="h-4 w-4" aria-hidden />
            </button>
          )}
        </div>
      )}

      <nav aria-label="快捷入口" className={cn("space-y-1 px-2 py-2", stackedOnMobile && !mobileExpanded && "hidden sm:block")}>
        <Link
          to="/"
          activeOptions={{ exact: true }}
          className={sidebarLinkClass}
        >
          {unifiedConversations ? <Activity className={sidebarLinkIconClass} aria-hidden /> : <LayoutDashboard className={sidebarLinkIconClass} aria-hidden />}
          {unifiedConversations ? "动态" : "总览"}
        </Link>
        {!unifiedConversations && selfSub && renderSubscriptionRow(selfSub, Sparkles)}
        {!unifiedConversations && <Link to="/runtime" className={sidebarLinkClass}>
          <Activity className={sidebarLinkIconClass} aria-hidden />
          运行会话
        </Link>}
      </nav>

      {!unifiedConversations && runtimeSessions && (
        <div className={cn("max-h-[28dvh] min-h-0 shrink-0 overflow-y-auto sm:max-h-[40dvh]", stackedOnMobile && !mobileExpanded && "hidden sm:block")}>
          {runtimeSessions}
        </div>
      )}

      {/* 路线图：Stand 列表在对话之前，可以折叠 */}
      {unifiedConversations && standChats.length > 0 && (
        <div className="shrink-0 px-2 pt-3">
          <div className="flex items-center justify-between pr-2">
            <button type="button" aria-expanded={!standsCollapsed} onClick={() => setStandsCollapsed(!standsCollapsed)}
              className="flex items-center gap-1 px-2 pb-1 text-xs font-medium text-text-subtle hover:text-text-primary">
              Stand
              <ChevronDown className={cn("size-3 transition-transform", standsCollapsed && "-rotate-90")} aria-hidden />
            </button>
            {/* 新建 Stand：建好后到它的概览 */}
            <NewStandDialog compact onCreated={(id) => void navigate({ to: "/stands/$standId", params: { standId: id } })} />
          </div>
          {!standsCollapsed && <div className="space-y-0.5">
            {standChats.map((stand) => (
              <Link key={stand.id} to="/stand-chats/$standId" params={{ standId: stand.id }} activeOptions={{ exact: true }}
                aria-current={params.standId === stand.id ? "page" : undefined}
                className={cn("group", roadmapSidebarRow, "min-h-13")}>
                <StandAvatar name={stand.name} character={stand.character} className="size-9" />
                <span className="min-w-0 flex-1">
                  <span className="flex min-w-0 items-center gap-1.5"><span className="truncate">{stand.name}</span>{stand.global && <GlobalBadge />}</span>
                  <span className="block truncate text-[11px] text-text-subtle">
                    {stand.lastActiveAt ? formatRelativeTime(stand.lastActiveAt) : stand.chat?.length ? "较早" : "暂无消息"}
                  </span>
                </span>
              </Link>
            ))}
          </div>}
        </div>
      )}

      {/* 订阅列表 */}
      <div
        id={stackedOnMobile ? "workbench-subscriptions" : undefined}
        className={cn("min-h-0 flex-1 flex-col", stackedOnMobile ? "max-h-[38dvh] sm:max-h-none" : "flex", stackedOnMobile && (mobileExpanded ? "flex" : "hidden sm:flex"))}
      >
        <div className={cn("shrink-0 items-center justify-between px-4 pb-1 pt-3", stackedOnMobile ? "hidden sm:flex" : "flex")}>
          <p className="text-xs font-medium text-text-subtle">{listLabel}</p>
          <div className="flex items-center">
            {/* 新对话的默认规则：自动建立的对话交给谁、怎么处理；同一页还有对话规则 */}
            {unifiedConversations && (
              <Link to="/conversation-defaults" aria-label="默认规则和对话规则" title="默认规则和对话规则"
                className="rounded p-1 text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary">
                <Settings2 className="h-3.5 w-3.5" />
              </Link>
            )}
            {unifiedConversations && (
              <button type="button" aria-label="多选对话" title="多选对话" aria-pressed={selection !== null}
                onClick={() => select(selection ? null : [])}
                className={cn("cursor-pointer rounded p-1 transition-colors hover:bg-surface-muted hover:text-text-primary", selection ? "text-primary" : "text-text-muted")}>
                <ListChecks className="h-3.5 w-3.5" aria-hidden />
              </button>
            )}
            {!guideOwnsAddAction && (
              <button
                type="button"
                onClick={() => setAddOpen(true)}
                aria-label={`添加${listLabel}`}
                title={`添加${listLabel}`}
                className="cursor-pointer rounded p-1 text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary"
              >
                <Plus className="h-3.5 w-3.5" />
              </button>
            )}
          </div>
        </div>
        {/* 关键词搜索：按名称/用户/群等维度前端过滤 */}
        <div className="shrink-0 px-2 pb-2">
          <div ref={filterArea} className="relative flex items-center gap-1"
            onBlur={(event) => {
              if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget)) setFiltersOpen(false)
            }}
            onKeyDown={(event) => {
              if (event.key !== "Escape" || !filtersOpen) return
              setFiltersOpen(false)
              filterTrigger.current?.focus()
            }}
          >
            <div className="relative min-w-0 flex-1">
              <Search className="pointer-events-none absolute left-2 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-subtle" aria-hidden />
              <Input
                value={subscriptionQuery}
                onChange={(e) => setSubscriptionQuery(e.target.value)}
                placeholder={`搜索${listLabel}…`}
                aria-label={`搜索${listLabel}`}
                className="border-0 bg-surface-muted pl-7 pr-7"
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
            <button
              ref={filterTrigger}
              type="button"
              aria-label={`筛选${listLabel}`}
              aria-expanded={filtersOpen}
              aria-controls={filtersOpen ? filterPanelId : undefined}
              title={`筛选${listLabel}${hasFilters ? " · 已应用" : ""}`}
              onClick={() => setFiltersOpen(!filtersOpen)}
              className={cn("grid size-9 shrink-0 place-items-center rounded-md hover:bg-surface-muted", hasFilters ? "bg-primary-soft text-primary" : "text-text-muted")}
            >
              <ListFilter className="size-4" aria-hidden />
            </button>
            {filtersOpen && (
              <div id={filterPanelId} role="group" aria-label="筛选条件"
                className="absolute top-full right-0 z-30 mt-1 w-full min-w-0 space-y-3 rounded-lg bg-surface p-2 shadow-md ring-1 ring-border/40 sm:w-[244px]">
                <div>
                  <p className="mb-1 px-1 text-xs text-text-muted">{typeLabel}</p>
                  <Segmented<ConversationTypeFilter>
                    aria-label={typeLabel}
                    value={conversationType}
                    onChange={setConversationType}
                    options={[
                      { value: "all", label: "全部" },
                      { value: "user", label: "单聊" },
                      { value: "group", label: "群聊" },
                    ]}
                  />
                </div>
                <>
                    <div>
                      <p className="mb-1 px-1 text-xs text-text-muted">{listLabel}状态</p>
                      <Segmented<SubscriptionStateFilter>
                        aria-label={`${listLabel}状态`}
                        value={subscriptionState}
                        onChange={setSubscriptionState}
                        options={[{ value: "all", label: "全部" }, { value: "active", label: "已启用" }, { value: "paused", label: "已暂停" }]}
                      />
                    </div>
                    <div>
                      <p className="mb-1 px-1 text-xs text-text-muted">发送策略</p>
                      <SendPolicyFilter value={sendPolicyFilter} onChange={setSendPolicyFilter} />
                    </div>
                </>
                {hasFilters && (
                  <button type="button" className="rounded px-1.5 py-1 text-xs text-primary hover:bg-primary-soft" onClick={() => {
                    setConversationType("all")
                    setSubscriptionState("all")
                    setSendPolicyFilter("all")
                    filterTrigger.current?.focus()
                  }}>清除筛选</button>
                )}
              </div>
            )}
          </div>
        </div>
        <div className={cn("min-h-0 flex-1 overflow-y-auto px-2", unifiedConversations ? "pb-24" : "pb-2")}>
          {subscriptions.data && !hasConversations && (
            <EmptyState
              icon={InboxIcon}
              title={`还没有${listLabel}`}
              description={guideOwnsAddAction
                ? "请按页面引导选择工作方式并添加第一个订阅。"
                : "点击右上角 + 搜索人或群，创建第一个订阅。"}
            />
          )}
          {hasConversations && sortedSubs.length === 0 && (
            <EmptyState
              icon={InboxIcon}
              title={`没有匹配的${listLabel}`}
              description={
                hasFilters
                  ? "试试调整筛选条件。"
                  : deferredQuery.trim()
                  ? `没有${listLabel}匹配「${deferredQuery.trim()}」，试试其它关键词或清除搜索。`
                  : `当前没有可显示的${listLabel}。`
              }
            />
          )}
          <div className="space-y-0.5">
            {sortedSubs.map((sub) => renderSubscriptionRow(sub, MessageSquare))}
          </div>
        </div>
        {selection && <ConversationBatchBar ids={selected} listed={sortedSubs.map(({ id }) => id)} onSelect={select} onClose={() => select(null)} />}
      </div>

      {/* 北极星用精简的「添加对话」；正式产品仍是添加订阅 */}
      {unifiedConversations ? <AddConversationDialog open={addOpen} onOpenChange={setAddOpen} /> : <AddSubscriptionDialog open={addOpen} onOpenChange={setAddOpen} />}
    </aside>
  )
}
