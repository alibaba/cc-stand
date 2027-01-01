import * as React from "react"
import { useNavigate, useParams, useSearch } from "@tanstack/react-router"
import {
  CheckCheck,
  Inbox as InboxIcon,
  PanelRightClose,
  PanelRightOpen,
  RefreshCw,
  Sparkles,
} from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { notifyMemoryInitResult } from "@/lib/memory-init-toast"
import { useDismissSubscription, useInboxSidebar, useInitMemory, useSubscriptions, useSyncSubscriptionMessages } from "@/api/queries"
import { useMissionDetail, useMissionRecords } from "@/api/missions"
import { MissionContextBar } from "@/components/missions/mission-context-bar"
import { MissionPanel, type MissionPanelView } from "@/components/missions/mission-panel"
import type { Subscription } from "@/types/api"
import { isOpenItem, modeLabel, sendPolicyLabel } from "@/lib/labels"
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

/** ChatOps Inbox：Sidebar + Conversation Timeline + Subscription Inspector */
export function InboxPage() {
  const params = useParams({ strict: false }) as { subscriptionId?: string }
  const { mission } = useSearch({ strict: false }) as { mission?: string }
  const navigate = useNavigate()
  const subscriptions = useSubscriptions()
  const items = useInboxSidebar().data ?? []
  const records = useMissionRecords(params.subscriptionId ?? "")
  const selectedDetail = useMissionDetail(mission)
  const [missionPanel, setMissionPanel] = React.useState<MissionPanelView | null>(mission ? { kind: "detail", id: mission } : null)
  const inspectorOpen = useAppStore((s) => s.inspectorOpen)
  const setInspectorOpen = useAppStore((s) => s.setInspectorOpen)
  const focusedInboxId = useAppStore((s) => s.focusedInboxId)
  const subscription = subscriptions.data?.find(
    (s) => s.id === params.subscriptionId,
  )
  const soleRecord = records.data?.records.length === 1 && records.data.next_offset === undefined ? records.data.records[0] : undefined
  const selectedRecord = mission ? selectedDetail.data?.record ?? records.data?.records.find((record) => record.id === mission) : soleRecord
  const visibleRecord = selectedRecord?.participants.includes(params.subscriptionId ?? "") ? selectedRecord : undefined

  React.useEffect(() => {
    setMissionPanel(mission ? { kind: "detail", id: mission } : null)
  }, [params.subscriptionId, mission])

  const openMission = (id: string) => {
    if (!params.subscriptionId) return
    void navigate({ to: "/subscriptions/$subscriptionId", params: { subscriptionId: params.subscriptionId }, search: { mission: id }, replace: true })
    setMissionPanel({ kind: "detail", id })
  }

  return (
    <div className="flex min-h-0 min-w-0 flex-1 overflow-hidden">
      <Sidebar items={items} />
      {subscription ? (
        <>
          <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
            <ConversationHeader
              key={subscription.id}
              subscription={subscription}
              openItemCount={items.filter((i) => i.subscription_id === subscription.id && isOpenItem(i)).length}
              configurationOpen={missionPanel === null && inspectorOpen}
              onToggleConfiguration={() => {
                setInspectorOpen(missionPanel !== null || !inspectorOpen)
                setMissionPanel(null)
              }}
            />
            <MissionContextBar
              record={visibleRecord}
              count={records.data?.records.length ?? 0}
              hasMore={records.data?.next_offset !== undefined}
              loading={records.isPending}
              error={records.isError || selectedDetail.isError}
              onList={() => setMissionPanel({ kind: "list" })}
              onOpen={openMission}
            />
            <ExternalOrgSecurityNotice subscription={subscription} className="mx-4 mt-3" />
            <CrossOrgAuthorizeBar subscription={subscription} className="mx-4 mt-3" />
            <Timeline subscription={subscription} focusedInboxId={focusedInboxId} onOpenMission={openMission} />
          </div>
          {/* Preserve unsaved configuration while inspecting a Mission. */}
          <div hidden={missionPanel !== null} className={missionPanel ? "hidden" : "flex min-h-0 shrink-0"}>
            <SubscriptionInspector subscription={subscription} />
          </div>
          {missionPanel && <MissionPanel
            key={subscription.id}
            subscriptionId={subscription.id}
            view={missionPanel}
            selectedId={visibleRecord?.id}
            onSelect={openMission}
            onList={() => setMissionPanel({ kind: "list" })}
            onClose={() => setMissionPanel(null)}
          />}
        </>
      ) : (
        <div className="flex flex-1 items-center justify-center">
          <EmptyState
            icon={InboxIcon}
            title={
              subscriptions.isLoading ? "加载订阅中…" : "选择一个订阅开始"
            }
            description={
              subscriptions.data?.length === 0
                ? "左侧还没有订阅，点击「+」搜索人或群创建第一个订阅。"
                : "从左侧选择一个订阅，查看消息时间线和待审批项。"
            }
          />
        </div>
      )}
    </div>
  )
}

function ConversationHeader({
  subscription,
  openItemCount,
  configurationOpen,
  onToggleConfiguration,
}: {
  subscription: Subscription
  openItemCount: number
  configurationOpen: boolean
  onToggleConfiguration: () => void
}) {
  const initMemory = useInitMemory(subscription.id)
  const syncMessages = useSyncSubscriptionMessages(subscription.id)
  const dismissSubscription = useDismissSubscription()

  return (
    <div className="flex h-11 shrink-0 items-center gap-2 overflow-x-auto whitespace-nowrap border-b border-border bg-surface px-4 [&>button]:shrink-0">
      <SubscriptionName
        as="h1"
        name={subscription.name || subscription.source.target}
        className="min-w-16 text-sm font-semibold text-text-primary"
      />
      <span className="text-xs text-text-muted">
        {subscription.source.type === "user" ? "单聊" : "群聊"}
      </span>
      {subscription.external_org && <ExternalOrgBadge />}
      <span className="rounded bg-surface-muted px-1.5 py-0.5 text-[11px] text-text-secondary">
        {modeLabel(subscription.mode)}
      </span>
      <span className="rounded bg-surface-muted px-1.5 py-0.5 text-[11px] text-text-secondary">
        {sendPolicyLabel(subscription.send_policy)}
      </span>
      {subscription.enabled === false && (
        <span className="rounded bg-warning-soft px-1.5 py-0.5 text-[11px] text-warning">
          暂停
        </span>
      )}
      <button
        type="button"
        className="ml-auto inline-flex h-7 items-center gap-1.5 rounded-md border border-border bg-surface px-2.5 text-xs font-medium text-text-secondary transition-colors hover:bg-surface-muted hover:text-text-primary disabled:pointer-events-none disabled:opacity-50"
        disabled={openItemCount === 0 || dismissSubscription.isPending}
        title={openItemCount > 0 ? "忽略当前订阅的待处理消息" : "当前订阅没有待处理消息"}
        onClick={() =>
          dismissSubscription.mutate(subscription.id, {
            onSuccess: ({ dismissed }) =>
              toast.success(dismissed > 0 ? "当前订阅已全部忽略" : "当前订阅没有待处理消息"),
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
        className="inline-flex h-7 items-center gap-1.5 rounded-md border border-border bg-surface px-2.5 text-xs font-medium text-text-secondary transition-colors hover:bg-surface-muted hover:text-text-primary disabled:pointer-events-none disabled:opacity-50"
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
        className="inline-flex h-7 items-center gap-1.5 rounded-md border border-border bg-surface px-2.5 text-xs font-medium text-text-secondary transition-colors hover:bg-surface-muted hover:text-text-primary disabled:pointer-events-none disabled:opacity-50"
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
      <button
        type="button"
        className="inline-flex h-7 items-center gap-1.5 rounded-md border border-border bg-surface px-2.5 text-xs font-medium text-text-secondary transition-colors hover:bg-surface-muted hover:text-text-primary"
        title={configurationOpen ? "收起订阅配置" : "展开订阅配置"}
        aria-label={configurationOpen ? "收起订阅配置" : "展开订阅配置"}
        aria-pressed={configurationOpen}
        onClick={onToggleConfiguration}
      >
        {configurationOpen ? (
          <PanelRightClose className="h-3.5 w-3.5" aria-hidden />
        ) : (
          <PanelRightOpen className="h-3.5 w-3.5" aria-hidden />
        )}
        订阅配置
      </button>
    </div>
  )
}

function defaultMemorySince(): string {
  const d = new Date()
  d.setDate(d.getDate() - 7)
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} 00:00:00`
}
