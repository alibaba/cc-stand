import * as React from "react"
import { useNavigate, useParams, useSearch } from "@tanstack/react-router"
import { Inbox as InboxIcon } from "lucide-react"
import { useSubscriptions } from "@/api/queries"
import { useMissionDetail, useMissionRecords } from "@/api/missions"
import { MissionPanelBody, type MissionPanelView } from "@/components/missions/mission-panel"
import type { Subscription } from "@/types/api"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import { Sidebar } from "@/components/sidebar/sidebar"
import {
  CrossOrgAuthorizeBar,
  ExternalOrgBadge,
  ExternalOrgSecurityNotice,
} from "@/components/inbox/cross-org-notice"
import { Timeline } from "@/components/timeline/timeline"
import { EmptyState } from "@/components/ui/empty-state"
import { SubscriptionName } from "@/components/subscription-name"
import { pageFrame, pageTitle } from "@/stand/layout"
import { ConversationStandButton, ConversationStandPanel } from "@/stand/ConversationStandControl"
import { ConversationSidePanel, isWidePanel, type ConversationSideTab } from "@/stand/ConversationSidePanel"
import { ConversationActivity } from "@/stand/ConversationActivity"
import { ConversationSettings, ConversationSummary, ConversationTools } from "@/stand/ConversationTools"
import type { ActivityKind } from "@/stand/activity"
import { useBubbleIdentity } from "@/stand/bubble-identity"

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
  const standIdentity = useBubbleIdentity()
  const soleRecord = records.data?.records.length === 1 && records.data.next_offset === undefined ? records.data.records[0] : undefined
  const selectedRecord = mission ? selectedDetail.data?.record ?? records.data?.records.find((record) => record.id === mission) : soleRecord
  const visibleRecord = selectedRecord?.participants.includes(params.subscriptionId ?? "") ? selectedRecord : undefined

  // 对话侧栏：CC 与动态共用右侧停靠位置，切换对话时收起；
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
  // 从动态进入关联事项时 URL 会去掉 side，仍须保留详情面板。
  const lastSideParam = React.useRef(sideParam)
  React.useEffect(() => {
    if (sideParam) {
      setSide(sideParam === "activity" ? "missions" : "delegation")
      if (sideParam === "activity") setActivityKind(undefined)
    } else if (lastSideParam.current && !mission && !rule) setSide(null)
    lastSideParam.current = sideParam
  }, [sideParam, mission, rule])

  const openMission = (id: string) => {
    if (!params.subscriptionId) return
    void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: params.subscriptionId }, search: { mission: id }, replace: true })
    setMissionPanel({ kind: "detail", id })
    setSide("missions")
  }

  const delegationBack = React.useRef<(() => void) | null>(null)
  const [delegationEditing, setDelegationEditing] = React.useState(false)
  const sideBack = side === "delegation" && delegationEditing ? { label: "返回CC 列表", run: () => delegationBack.current?.() }
    : side === "missions" && missionPanel ? { label: "返回动态", run: () => setMissionPanel(null) }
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
            />
            {/* 和标题、时间线同一栏宽 */}
            <div className={pageFrame}>
              <ExternalOrgSecurityNotice subscription={subscription} className="mt-3" />
              <CrossOrgAuthorizeBar subscription={subscription} className="mt-3" />
            </div>
            <Timeline subscription={subscription} focusedInboxId={focusedInboxId} onOpenMission={openMission}
              bubbleIdentity={standIdentity} />
          </div>
          {side && (
            <ConversationSidePanel key={subscription.id} tab={side} back={sideBack} onClose={() => setSide(null)}
              onTab={(tab) => {
                setSide(tab)
                if (tab === "missions") setActivityKind(undefined)
              }}>
              {side === "settings" ? (
                <ConversationSettings subscription={subscription} onRules={() => setSide("delegation")} />
              ) : side === "delegation" ? (
                <ConversationStandPanel bare subscription={subscription} initialRuleId={rule}
                  backRef={delegationBack} onEditingChange={setDelegationEditing}
                  onReturnToList={rule ? () => {
                    void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: subscription.id }, search: { mission, side: sideParam }, replace: true })
                  } : undefined} />
              ) : missionPanel ? (
                <MissionPanelBody subscriptionId={subscription.id} view={missionPanel} selectedId={visibleRecord?.id} onSelect={openMission} />
              ) : (
                <ConversationActivity key={activityKind ?? "all"} subscriptionId={subscription.id} initialKind={activityKind} onOpenMission={openMission}
                  onListMissions={() => setMissionPanel({ kind: "list" })}
                  onRevealReply={() => { if (!isWidePanel()) setSide(null) }} />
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
  actions,
}: {
  subscription: Subscription
  displayName?: string
  /** 标题行右侧的操作：CC */
  actions?: React.ReactNode
}) {
  return (
    <div className="@container relative z-10 shrink-0 border-b border-border/70 bg-surface">
      <div className={cn(pageFrame, "pb-1.5 pt-3 @min-[520px]:pt-5")}>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <SubscriptionName as="h1" name={displayName ?? (subscription.name || subscription.source.target)}
            className={cn("min-w-16 max-w-full", pageTitle)} />
          {subscription.external_org && <ExternalOrgBadge />}
          {subscription.enabled === false && <span className="text-xs text-warning">暂停</span>}
          <div className="ml-auto max-w-full">{actions}</div>
        </div>
        <ConversationSummary subscription={subscription} />
        <ConversationTools subscription={subscription} />
      </div>
    </div>
  )
}
