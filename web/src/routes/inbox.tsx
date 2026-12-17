import * as React from "react"
import { useNavigate, useParams, useSearch } from "@tanstack/react-router"
import {
  CheckCheck,
  Ellipsis,
  Inbox as InboxIcon,
  PanelRightClose,
  PanelRightOpen,
  RefreshCw,
  Sparkles,
} from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { notifyMemoryInitResult } from "@/lib/memory-init-toast"
import { useConfig, useDismissSubscription, useInbox, useInitMemory, useSubscriptions, useSyncSubscriptionMessages } from "@/api/queries"
import { useMissionDetail, useMissionRecords } from "@/api/missions"
import { MissionPanelBody, type MissionPanelView } from "@/components/missions/mission-panel"
import type { InboxItem, Subscription } from "@/types/api"
import { isOpenItem, modeLabel, sendPolicyLabel } from "@/lib/labels"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import { Sidebar } from "@/components/sidebar/sidebar"
import {
  CrossOrgAuthorizeBar,
  ExternalOrgBadge,
  ExternalOrgSecurityNotice,
} from "@/components/inbox/cross-org-notice"
import { Timeline } from "@/components/timeline/timeline"
import { SubscriptionInspector } from "@/components/inspector/subscription-inspector"
import { EmptyState } from "@/components/ui/empty-state"
import { SubscriptionName } from "@/components/subscription-name"
import { pageFrame, pageTitle } from "@/stand/layout"
import { ConversationStandButton, ConversationStandPanel } from "@/stand/ConversationStandControl"
import { ConversationSidePanel, type ConversationSideTab } from "@/stand/ConversationSidePanel"
import { ConversationActivity } from "@/stand/ConversationActivity"
import type { ActivityKind } from "@/stand/activity"
import { useStandRounds, useStands } from "@/stand/api"
import { ConversationMark, StandSignature } from "@/stand/CcStand"

/** ChatOps Inbox：Sidebar + Conversation Timeline + Subscription Inspector */
export function InboxPage() {
  const params = useParams({ strict: false }) as { subscriptionId?: string }
  const { mission, rule, side: sideParam } = useSearch({ strict: false }) as { mission?: string; rule?: string; side?: "cc" | "activity" }
  const navigate = useNavigate()
  const subscriptions = useSubscriptions()
  const records = useMissionRecords(params.subscriptionId ?? "")
  const selectedDetail = useMissionDetail(mission)
  const [missionPanel, setMissionPanel] = React.useState<MissionPanelView | null>(mission ? { kind: "detail", id: mission } : null)
  const focusedInboxId = useAppStore((s) => s.focusedInboxId)
  const subscription = subscriptions.data?.find(
    (s) => s.id === params.subscriptionId,
  )
  const stands = useStands()
  const standRounds = useStandRounds()
  const runtimeConfig = useConfig().data?.runtime
  const standIdentity = (item: InboxItem) => {
    const round = standRounds[item.id]
    if (!round) return undefined
    const roundStands = stands.filter(({ id }) => round.standIds.includes(id))
      .sort((a, b) => round.standIds.indexOf(a.id) - round.standIds.indexOf(b.id))
    return {
      // 没有交给 Stand 的轮次：由这个对话直接处理
      signature: roundStands.length ? <StandSignature stands={roundStands} />
        : <span className="flex items-center gap-1.5 text-xs"><ConversationMark className="size-5" /><span className="font-medium text-text-primary">这个对话直接处理</span></span>,
      name: roundStands[0]?.name,
      // 参考：草稿不对时直接跳到该调整的地方
      refs: [
        ...(round.ruleId ? [{ label: round.trigger ? `CC：${round.trigger}` : "这条 CC",
          open: () => void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: item.subscription_id }, search: { rule: round.ruleId }, replace: true }) }] : []),
        ...roundStands.slice(0, 1).map(stand => (
          { label: `${stand.name} 的工作指南`,
            open: () => void navigate({ to: "/stands/$standId/knowledge", params: { standId: stand.id }, search: { file: "AGENTS.md" } }) }
        )),
      ],
      // 发出的回复末尾的署名：全局设置里的那一份
      outboundSignature: runtimeConfig?.reply_disclaimer ? String(runtimeConfig.reply_disclaimer_text ?? "") || undefined : undefined,
    }
  }
  const soleRecord = records.data?.records.length === 1 && records.data.next_offset === undefined ? records.data.records[0] : undefined
  const selectedRecord = mission ? selectedDetail.data?.record ?? records.data?.records.find((record) => record.id === mission) : soleRecord
  const visibleRecord = selectedRecord?.participants.includes(params.subscriptionId ?? "") ? selectedRecord : undefined

  // 对话侧栏：CC、动态与对话设置共用右侧停靠位置，切换对话时收起；
  // 链接里带事项或 CC时直接打开对应标签页。
  const initialSide = (): ConversationSideTab | null => mission || sideParam === "activity" ? "missions"
    : rule || sideParam === "cc" ? "delegation" : null
  const [side, setSide] = React.useState<ConversationSideTab | null>(initialSide)

  React.useEffect(() => {
    setMissionPanel(mission ? { kind: "detail", id: mission } : null)
  }, [params.subscriptionId, mission])

  // 切换对话时收起侧栏；链接里带事项或 CC时打开对应标签页，参数被清掉时不收起。
  React.useEffect(() => {
    setSide(initialSide())
  }, [params.subscriptionId])
  React.useEffect(() => {
    if (mission) setSide("missions")
    else if (rule) setSide("delegation")
  }, [mission, rule])
  // 链接里的 side 参数打开 CC 或动态；换到不带它的地址时收起
  const lastSideParam = React.useRef(sideParam)
  React.useEffect(() => {
    if (sideParam) {
      setSide(sideParam === "activity" ? "missions" : "delegation")
      if (sideParam === "activity") setActivityKind(undefined)
    } else if (lastSideParam.current) setSide(null)
    lastSideParam.current = sideParam
  }, [sideParam])

  const openMission = (id: string) => {
    if (!params.subscriptionId) return
    void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: params.subscriptionId }, search: { mission: id }, replace: true })
    setMissionPanel({ kind: "detail", id })
    setSide("missions")
  }

  const delegationBack = React.useRef<(() => void) | null>(null)
  const [delegationEditing, setDelegationEditing] = React.useState(false)
  const sideBack = side === "delegation" && delegationEditing ? { label: "返回CC 列表", run: () => delegationBack.current?.() }
    : side === "missions" && missionPanel?.kind === "detail" ? { label: "返回动态", run: () => setMissionPanel(null) }
    : { label: "返回对话", run: () => setSide(null) }

  // 动态可以只看某一类；从别处打开时回到全部
  const [activityKind, setActivityKind] = React.useState<ActivityKind | undefined>()

  return (
    <div className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden sm:flex-row">
      <Sidebar stackedOnMobile />
      {subscription ? (
        <div className="flex min-h-0 min-w-0 flex-1 flex-col lg:flex-row">
          <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
            <ConversationHeader
              key={subscription.id}
              subscription={subscription}
              displayName={subscription.owner_name ? "我自己" : undefined}
              actions={
                <ConversationStandButton subscription={subscription} tab={side} onOpen={(tab) => {
                  setSide(tab)
                  if (tab === "missions") setActivityKind(undefined)
                }} />
              }
              configurationOpen={side === "settings"}
              onToggleConfiguration={() => setSide(side === "settings" ? null : "settings")}
            />
            <ExternalOrgSecurityNotice subscription={subscription} className="mx-4 mt-3" />
            <CrossOrgAuthorizeBar subscription={subscription} className="mx-4 mt-3" />
            <Timeline subscription={subscription} standView focusedInboxId={focusedInboxId} onOpenMission={openMission}
              bubbleIdentity={standIdentity} />
          </div>
          {side && (
            <ConversationSidePanel key={subscription.id} tab={side} back={sideBack} onClose={() => setSide(null)}
              onTab={(tab) => {
                setSide(tab)
                if (tab === "missions") setActivityKind(undefined)
              }}>
              {side === "delegation" ? (
                <ConversationStandPanel bare subscription={subscription} initialRuleId={rule}
                  backRef={delegationBack} onEditingChange={setDelegationEditing}
                  onOpenSettings={() => setSide("settings")}
                  onReturnToList={rule ? () => {
                    void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: subscription.id }, search: { mission, side: sideParam }, replace: true })
                  } : undefined} />
              ) : side === "settings" ? (
                // 对话自己的设置：没交给 Stand 时按这里处理；记忆、规则也在这里
                <SubscriptionInspector subscription={subscription} />
              ) : missionPanel?.kind === "detail" ? (
                <MissionPanelBody subscriptionId={subscription.id} view={missionPanel} selectedId={visibleRecord?.id} onSelect={openMission} />
              ) : (
                <ConversationActivity key={activityKind ?? "all"} subscriptionId={subscription.id} initialKind={activityKind} onOpenMission={openMission} />
              )}
            </ConversationSidePanel>
          )}
        </div>
      ) : (
        <div className="flex flex-1 items-center justify-center">
          <EmptyState
            icon={InboxIcon}
            title={subscriptions.isLoading ? "加载中…" : "选择一个对话"}
            description="选择左侧的对话，查看时间线和待审批项。"
          />
        </div>
      )}
    </div>
  )
}

function ConversationHeader({
  subscription,
  displayName,
  configurationOpen,
  onToggleConfiguration,
  actions,
}: {
  subscription: Subscription
  displayName?: string
  /** 标题行右侧的操作：CC */
  actions?: React.ReactNode
  configurationOpen: boolean
  onToggleConfiguration?: () => void
}) {
  const initMemory = useInitMemory(subscription.id)
  const syncMessages = useSyncSubscriptionMessages(subscription.id)
  const inbox = useInbox()
  const dismissSubscription = useDismissSubscription()
  const [actionsOpen, setActionsOpen] = React.useState(false)
  const actionsTrigger = React.useRef<HTMLButtonElement>(null)
  const actionClass = "flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-sm text-text-secondary hover:bg-surface-muted hover:text-text-primary disabled:opacity-50"
  const openItemCount = (inbox.data ?? []).filter(
    (i) => i.subscription_id === subscription.id && isOpenItem(i),
  ).length

  return (
    <div className={cn("relative z-10 flex shrink-0 items-center gap-2 bg-surface", pageFrame, "pb-3 pt-6 sm:pt-8")}>
      <SubscriptionName
        as="h1"
        name={displayName ?? (subscription.name || subscription.source.target)}
        className={cn("min-w-16", pageTitle)}
      />
      {subscription.external_org && <ExternalOrgBadge />}
      {subscription.enabled === false && <span className="text-xs text-warning">暂停</span>}
      {actions && <div className="ml-auto shrink-0">{actions}</div>}
      <div className={cn("relative shrink-0", !actions && "ml-auto")}
        onBlur={(event) => {
          if (!event.currentTarget.contains(event.relatedTarget)) setActionsOpen(false)
        }}
        onKeyDown={(event) => {
          if (event.key === "Escape" && actionsOpen) {
            setActionsOpen(false)
            actionsTrigger.current?.focus()
          }
        }}>
        <button ref={actionsTrigger} type="button" aria-label="会话菜单" aria-expanded={actionsOpen}
          className="grid size-8 place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary"
          onClick={() => setActionsOpen(!actionsOpen)}>
          <Ellipsis className="size-4" aria-hidden />
        </button>
        {actionsOpen && <div role="group" aria-label="会话操作"
          className="absolute right-0 top-full z-20 mt-1 w-max min-w-44 rounded-lg bg-surface p-1 shadow-md ring-1 ring-border/40">
          <p className="px-2.5 py-1.5 text-xs text-text-muted">
            {modeLabel(subscription.mode)} · {sendPolicyLabel(subscription.send_policy)}
          </p>
          <button
            type="button"
            className={actionClass}
            disabled={openItemCount === 0 || dismissSubscription.isPending}
            title={openItemCount > 0 ? "忽略当前对话的待处理消息" : "当前对话没有待处理消息"}
            onClick={() =>
              dismissSubscription.mutate(subscription.id, {
                onSuccess: ({ dismissed }) =>
                  toast.success(dismissed > 0 ? "当前对话已全部忽略" : "当前对话没有待处理消息"),
                onError: (err) => errorToast(`忽略失败：${err.message}`),
              })
            }
          >
            <CheckCheck className="h-3.5 w-3.5" aria-hidden />
            全部忽略
            {openItemCount > 0 && (
              <span className="ml-0.5 rounded bg-surface-muted px-1 font-mono text-[10px] leading-4 text-text-subtle">
                {openItemCount}
              </span>
            )}
          </button>
          <button
            type="button"
            className={actionClass}
            disabled={initMemory.isPending}
            onClick={() =>
              initMemory.mutate(
                { since: defaultMemorySince() },
                {
                  onSuccess: (data) => notifyMemoryInitResult(data),
                  onError: (err) => errorToast(`初始化失败：${err.message}`),
                },
              )
            }
          >
            <Sparkles className="h-3.5 w-3.5" aria-hidden />
            初始化记忆
          </button>
          <button
            type="button"
            className={actionClass}
            disabled={syncMessages.isPending}
            aria-busy={syncMessages.isPending}
            onClick={() =>
              syncMessages.mutate(undefined, {
                onSuccess: ({ new_messages }) =>
                  toast.success(new_messages > 0 ? `新增 ${new_messages} 条消息` : "暂无新消息"),
                onError: (err) => errorToast(`拉取失败：${err.message}`),
              })
            }
          >
            <RefreshCw className={syncMessages.isPending ? "h-3.5 w-3.5 animate-spin" : "h-3.5 w-3.5"} aria-hidden />
            {syncMessages.isPending ? "拉取中" : "拉取消息"}
          </button>
          {onToggleConfiguration && <button
            type="button"
            className={actionClass}
            title={configurationOpen ? "收起对话设置" : "展开对话设置"}
            aria-label={configurationOpen ? "收起对话设置" : "展开对话设置"}
            aria-pressed={configurationOpen}
            onClick={() => {
              setActionsOpen(false)
              onToggleConfiguration()
            }}
          >
            {configurationOpen ? (
              <PanelRightClose className="h-3.5 w-3.5" aria-hidden />
            ) : (
              <PanelRightOpen className="h-3.5 w-3.5" aria-hidden />
            )}
            对话设置
          </button>}
        </div>}
      </div>
    </div>
  )
}

function defaultMemorySince(): string {
  const d = new Date()
  d.setDate(d.getDate() - 7)
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} 00:00:00`
}
