import { useState, type ReactNode } from "react"
import { ArrowRightLeft, ChevronRight, Clock3, MessageSquare, Puzzle, Target } from "lucide-react"
import { useApproveItem, useIgnoreItem } from "@/api/queries"
import { StandAvatar } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { formatTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import { activityKinds, activityStatusLabel, useConversationActivity, type ActivityEntry, type ActivityKind, type ContinuationActivity } from "./activity"
import { ConversationMark } from "./CcStand"
import { useApprovePluginAction, useCancelWake, useRejectPluginAction, useResolvePluginAction, useStands } from "./api"
import { usePluginOverlayStore } from "./plugin-ui"
import { standChatId, type Stand } from "./stands"

// 动态：Stand 做的一切。待你处理的置顶，其余按时间倒序；对话侧栏是单列，全局页的待你处理用卡片、可以直接处理。

const kindIcon: Record<ActivityKind, typeof MessageSquare> = {
  reply: MessageSquare,
  mission: Target,
  continuation: ArrowRightLeft,
  plugin_action: Puzzle,
  plugin_install: Puzzle,
}

type OpenReply = (entry: { inboxId: string; subscriptionId: string }) => void
type OpenMission = (entry: { missionId: string; subscriptionId: string }) => void

export function ConversationActivity({ subscriptionId, initialKind, onOpenMission }: {
  subscriptionId: string
  initialKind?: ActivityKind
  onOpenMission: (id: string) => void
}) {
  const entries = useConversationActivity(subscriptionId)
  const focusRound = useAppStore((state) => state.setFocusedInboxId)
  return <ActivityList entries={entries} initialKind={initialKind} className="px-4 py-4 sm:px-5"
    onOpenReply={entry => focusRound(entry.inboxId)} onOpenMission={entry => onOpenMission(entry.missionId)} />
}

/** 动态列表：对话侧栏与全局「动态」页共用。conversationName 存在时注明来自哪个对话；pendingCards 时待你处理用卡片（singleColumn：窄处一列排）。 */
export function ActivityList({ entries, initialKind, onOpenReply, onOpenMission, conversationName, pendingCards = false, singleColumn = false, className }: {
  entries: ActivityEntry[]
  initialKind?: ActivityKind
  onOpenReply: OpenReply
  onOpenMission: OpenMission
  conversationName?: (subscriptionId: string) => string
  pendingCards?: boolean
  singleColumn?: boolean
  className?: string
}) {
  const [kind, setKind] = useState<ActivityKind | undefined>(initialKind)
  // 只列有内容的类型；只有一种时不显示筛选
  const kinds = activityKinds.filter(option => entries.some(entry => entry.kind === option.value))
  const visible = entries.filter(entry => !kind || entry.kind === kind)
  const pending = visible.filter(entry => entry.status === "pending")
  const rest = visible.filter(entry => entry.status !== "pending")
  const rowProps = { onOpenReply, onOpenMission, conversationName }

  return (
    <div className={cn("space-y-4", className)}>
      {kinds.length > 1 && (
        <div role="group" aria-label="按类型筛选" className="flex flex-wrap gap-1.5">
          {[{ value: undefined, label: "全部" }, ...kinds].map(option => (
            <button key={option.value ?? "all"} type="button" aria-pressed={kind === option.value}
              onClick={() => setKind(option.value)}
              className={cn("rounded-full px-2.5 py-1 text-xs ring-1 transition-colors",
                kind === option.value ? "bg-primary-soft text-primary ring-primary/40" : "text-text-secondary ring-border hover:text-text-primary")}>
              {option.label}
            </button>
          ))}
        </div>
      )}
      {!visible.length && <p className="py-2 text-sm text-text-muted">还没有动态。</p>}
      {pending.length > 0 && (
        <section aria-label="待你处理" className="space-y-2">
          <h3 className="text-xs font-semibold text-text-secondary">待你处理 · {pending.length}</h3>
          {pendingCards ? (
            <ul className={cn("grid gap-3", !singleColumn && "sm:grid-cols-2 xl:grid-cols-3")}>{pending.map(entry => <ActivityCard key={entry.id} entry={entry} {...rowProps} />)}</ul>
          ) : (
            <ul className="space-y-0.5">{pending.map(entry => <ActivityRow key={entry.id} entry={entry} {...rowProps} />)}</ul>
          )}
        </section>
      )}
      {rest.length > 0 && (
        <section aria-label="最近" className="space-y-1">
          {pending.length > 0 && <h3 className="text-xs font-semibold text-text-secondary">最近</h3>}
          <ul className="space-y-0.5">{rest.map(entry => <ActivityRow key={entry.id} entry={entry} {...rowProps} />)}</ul>
        </section>
      )}
    </div>
  )
}

/** 谁做的：第一个 Stand 的头像（本对话的 Stand 用虚线头像；没记下 Stand 的旧轮次用对话图标），角上标出动态的类型 */
function useEntryStands(entry: ActivityEntry) {
  return useStands().filter(stand => entry.standIds.includes(stand.id))
}

function EntryAvatar({ entry, stands }: { entry: ActivityEntry; stands: Stand[] }) {
  const Icon = kindIcon[entry.kind]
  return (
    <span className="relative shrink-0">
      {stands[0] ? <StandAvatar name={stands[0].name} character={stands[0].character} placeholder={stands[0].placeholder} className="size-8" /> : <ConversationMark />}
      <span className="absolute -bottom-0.5 -right-0.5 grid size-3.5 place-items-center rounded-full bg-surface ring-1 ring-border">
        <Icon className="size-2.5 text-text-muted" aria-hidden />
      </span>
    </span>
  )
}

/** 说明：哪个对话（全局页）· 谁 · 时间；不带触发条件 */
function entryMeta(entry: ActivityEntry, stands: Stand[], conversationName?: (subscriptionId: string) => string) {
  const who = stands.length
    ? stands.map(stand => stand.name).join("、")
    : entry.kind === "mission"
      ? "事项"
      : entry.kind === "plugin_action" || entry.kind === "plugin_install"
        ? "插件"
        : undefined
  const conv = entry.subscriptionId && !entry.subscriptionId.startsWith("standchat_") ? conversationName?.(entry.subscriptionId) : undefined
  return [conv, who, formatTime(entry.at)].filter(Boolean).join(" · ")
}

function EntryLink({ entry, onOpenReply, onOpenMission, className, children }: {
  entry: ActivityEntry
  onOpenReply: OpenReply
  onOpenMission: OpenMission
  className: string
  children: ReactNode
}) {
  const target = entry.target
  if ("continuation" in target) return <span className={className}>{children}</span>
  if ("inboxId" in target) return <button type="button" className={className} onClick={() => onOpenReply({ inboxId: target.inboxId, subscriptionId: entry.subscriptionId })}>{children}</button>
  if ("missionId" in target) return <button type="button" className={className} onClick={() => onOpenMission({ missionId: target.missionId, subscriptionId: entry.subscriptionId })}>{children}</button>
  if ("pluginInstallId" in target) {
    return (
      <button
        type="button"
        className={className}
        onClick={() => usePluginOverlayStore.getState().openPermissionModal(target.pluginInstallId)}
      >
        {children}
      </button>
    )
  }
  return <div className={className}>{children}</div>
}

function ContinuationRow({ continuation, stands, title, conversationName, onOpenMission }: {
  onOpenMission: OpenMission
  continuation: ContinuationActivity
  stands: Stand[]
  title: string
  conversationName?: (id: string) => string
}) {
  const cancel = useCancelWake()
  const ignore = useIgnoreItem()
  const conversation = [continuation.from_scope, continuation.to_scope].find(scope => !standChatId(scope))
  const missionId = continuation.mission_id
  const blockedId = continuation.blocked_item_id
  const [confirm, setConfirm] = useState(false)
  const name = (id: string) => stands.find(s => s.id === id)?.name ?? "已移除的 Stand"
  const where = (scope: string) => standChatId(scope) ? "独立对话" : conversationName?.(scope)
  const wake = continuation.kind === "wake"
  const waiting = continuation.status === "scheduled"
  const label = continuation.blocked ? "接力已暂停" : continuation.status === "failed" ? "未交付" : continuation.status === "cancelled" ? "已取消"
    : waiting ? "待唤醒" : continuation.returned ? "已回传" : continuation.round_status === "failed" ? "处理失败"
      : continuation.round_status === "processing" ? "处理中" : continuation.round_status === "queued" || continuation.status === "pending" ? "排队中"
        : continuation.kind === "result" ? "结果已交付" : wake ? "已唤醒" : "已交办"
  const Icon = wake ? Clock3 : ArrowRightLeft
  const route = wake ? name(continuation.to_stand) : `${name(continuation.from_stand)} → ${name(continuation.to_stand)}`
  const when = continuation.not_before_ms && (waiting || continuation.status === "cancelled")
    ? `${waiting ? "将于" : "原定"} ${formatTime(continuation.not_before_ms)} 唤醒` : formatTime(continuation.updated_at)
  return (
    <li className="flex min-w-0 flex-wrap items-center gap-x-2 rounded-md px-1 py-2">
      <details className="group min-w-0 flex-1 basis-48">
        <summary className="flex cursor-pointer list-none items-center gap-2 rounded-md text-sm hover:bg-surface-muted/60 [&::-webkit-details-marker]:hidden">
          <Icon className="size-4 shrink-0 text-text-secondary" aria-hidden />
          <span className="min-w-0 flex-1">
            <span className="block truncate font-medium group-open:whitespace-normal group-open:break-words">{title}</span>
            <span className="block truncate text-xs text-text-secondary">{route} · {when}</span>
          </span>
          <span className={cn("shrink-0 text-xs", continuation.status === "failed" || continuation.blocked ? "text-destructive" : "text-text-muted")}>{label}</span>
          <ChevronRight className="size-3.5 text-text-muted group-open:rotate-90" aria-hidden />
        </summary>
        <div className="ml-6 mt-2 space-y-1 break-words text-xs text-text-secondary">
          {!wake && <p>发起方 · {[name(continuation.from_stand), where(continuation.from_scope)].filter(Boolean).join(" · ")}</p>}
          <p>{wake ? "唤醒" : continuation.kind === "result" ? "回传给" : "交给"} · {[name(continuation.to_stand), where(continuation.to_scope)].filter(Boolean).join(" · ")}</p>
          {continuation.reason && <p>{continuation.reason}</p>}
          {continuation.blocked && !continuation.reason && <p>达到接力次数上限，自动处理已停止，请核对后重新交办。</p>}
          {missionId && conversation && (
            <button type="button" className="text-primary hover:underline"
              onClick={() => onOpenMission({ missionId, subscriptionId: conversation })}>查看关联事项</button>
          )}
          <details className="text-[11px] text-text-muted">
            <summary className="cursor-pointer">关联标识</summary>
            <p>记录 · {continuation.id}</p>
            {continuation.parent_id && <p>来自 · {continuation.parent_id}</p>}
            {missionId && <p>事项 · {missionId}</p>}
            <p>CC · {wake ? continuation.to_cc : `${continuation.from_cc} → ${continuation.to_cc}`}</p>
          </details>
        </div>
      </details>
      {blockedId && <Button size="sm" variant="ghost" disabled={ignore.isPending} onClick={() => ignore.mutate({ id: blockedId, subscriptionId: continuation.to_scope })}>结束接力</Button>}
      {waiting && (confirm ? <div className="flex items-center gap-1">
        <Button variant="ghost" size="sm" onClick={() => setConfirm(false)}>保留</Button>
        <Button size="sm" disabled={cancel.isPending} onClick={() => cancel.mutate(continuation.id)}>确认取消</Button>
      </div> : <Button size="sm" variant="ghost" onClick={() => setConfirm(true)}>取消唤醒</Button>)}
    </li>
  )
}

function ActivityRow({ entry, onOpenReply, onOpenMission, conversationName }: {
  entry: ActivityEntry
  onOpenReply: OpenReply
  onOpenMission: OpenMission
  conversationName?: (subscriptionId: string) => string
}) {
  const stands = useEntryStands(entry)
  const [expanded, setExpanded] = useState(false)
  if ("continuation" in entry.target) {
    return <ContinuationRow continuation={entry.target.continuation} title={entry.title} stands={stands} conversationName={conversationName} onOpenMission={onOpenMission} />
  }
  const isPluginAction = "pluginApprovalId" in entry.target
  const hasExpandableDetail = isPluginAction && Boolean(
    entry.pluginApprovalDetail && (
      (entry.pluginApprovalDetail.params && Object.keys(entry.pluginApprovalDetail.params).length > 0) ||
      entry.pluginApprovalDetail.result !== undefined ||
      entry.pluginApprovalDetail.error
    ),
  )

  const rowContent = (
    <>
      <EntryAvatar entry={entry} stands={stands} />
      <span className="min-w-0 flex-1">
        <span className="block truncate text-sm font-medium">{entry.title}</span>
        {entry.detail && <span className="block truncate text-xs text-text-secondary">{entry.detail}</span>}
        <span className="block truncate text-[11px] text-text-muted">{entryMeta(entry, stands, conversationName)}</span>
      </span>
      {/* 待你处理已由分组表达，不再重复写状态 */}
      {entry.status !== "pending" && (
        <span className={cn("shrink-0 text-xs", entry.status === "failed" ? "text-destructive" : "text-text-muted")}>{activityStatusLabel[entry.status]}</span>
      )}
      {(!isPluginAction || hasExpandableDetail) && (
        <ChevronRight className={cn("size-3.5 shrink-0 text-text-muted/70 transition-transform group-hover:text-text-primary", expanded && "rotate-90")} aria-hidden />
      )}
    </>
  )

  if (isPluginAction) {
    return (
      <li>
        {hasExpandableDetail ? (
          <button
            type="button"
            aria-expanded={expanded}
            onClick={() => setExpanded(v => !v)}
            className="group flex w-full min-w-0 items-center gap-2.5 rounded-md px-1 py-2 text-left hover:bg-surface-muted/60"
          >
            {rowContent}
          </button>
        ) : (
          <div className="flex w-full min-w-0 items-center gap-2.5 rounded-md px-1 py-2 text-left">
            {rowContent}
          </div>
        )}
        {expanded && entry.pluginApprovalDetail && (
          <div className="mb-2 ml-10 space-y-1.5 rounded-lg border border-border/60 bg-surface-muted/40 p-2.5 text-xs">
            {entry.pluginApprovalDetail.params && Object.keys(entry.pluginApprovalDetail.params).length > 0 && (
              <div>
                <span className="text-text-muted">参数：</span>
                <pre className="mt-0.5 overflow-x-auto whitespace-pre-wrap break-all font-mono text-[11px] text-text-secondary">
                  {JSON.stringify(entry.pluginApprovalDetail.params, null, 2)}
                </pre>
              </div>
            )}
            {entry.pluginApprovalDetail.result !== undefined && (
              <div>
                <span className="text-text-muted">执行结果：</span>
                <pre className="mt-0.5 overflow-x-auto whitespace-pre-wrap break-all font-mono text-[11px] text-text-secondary">
                  {JSON.stringify(entry.pluginApprovalDetail.result, null, 2)}
                </pre>
              </div>
            )}
            {entry.pluginApprovalDetail.error && (
              <p className="text-destructive">错误：{entry.pluginApprovalDetail.error}</p>
            )}
          </div>
        )}
      </li>
    )
  }
  return (
    <li>
      <EntryLink entry={entry} onOpenReply={onOpenReply} onOpenMission={onOpenMission}
        className="group flex w-full min-w-0 items-center gap-2.5 rounded-md px-1 py-2 text-left hover:bg-surface-muted/60">
        {rowContent}
      </EntryLink>
    </li>
  )
}

/** 待你处理的卡片：内容完整显示；回复草稿可以直接发送或无需回复，不用回到对话 */
function ActivityCard({ entry, onOpenReply, onOpenMission, conversationName }: {
  entry: ActivityEntry
  onOpenReply: OpenReply
  onOpenMission: OpenMission
  conversationName?: (subscriptionId: string) => string
}) {
  const stands = useEntryStands(entry)
  const approve = useApproveItem()
  const ignore = useIgnoreItem()
  const approvePlugin = useApprovePluginAction()
  const rejectPlugin = useRejectPluginAction()
  const resolvePlugin = useResolvePluginAction()
  const openPermissionModal = usePluginOverlayStore((s) => s.openPermissionModal)
  const target = entry.target
  if ("continuation" in target) return <ContinuationRow continuation={target.continuation} title={entry.title} stands={stands} conversationName={conversationName} onOpenMission={onOpenMission} />
  const inboxId = "inboxId" in target ? target.inboxId : undefined
  const pluginApprovalId = "pluginApprovalId" in target ? target.pluginApprovalId : undefined
  const isUnknownPluginApproval = entry.pluginApprovalDetail?.status === "unknown"
  const pluginInstallTarget = "pluginInstallId" in target ? target : undefined
  return (
    <li className="flex flex-col gap-3 rounded-xl bg-surface-muted/50 p-3.5">
      <EntryLink entry={entry} onOpenReply={onOpenReply} onOpenMission={onOpenMission}
        className="flex min-w-0 flex-1 flex-col gap-2.5 text-left">
        <span className="flex min-w-0 items-center gap-2">
          <EntryAvatar entry={entry} stands={stands} />
          <span className="min-w-0 flex-1 truncate text-[11px] text-text-muted">{entryMeta(entry, stands, conversationName)}</span>
        </span>
        <span className="line-clamp-4 text-sm">{entry.title}</span>
        {entry.detail && <span className="text-xs text-text-secondary">{entry.detail}</span>}
      </EntryLink>
      {inboxId && entry.kind === "reply" && (
        <div className="flex justify-end gap-1">
          <Button variant="ghost" size="sm" disabled={ignore.isPending}
            onClick={() => ignore.mutate({ id: inboxId, subscriptionId: entry.subscriptionId })}>无需回复</Button>
          <Button size="sm" disabled={approve.isPending}
            onClick={() => approve.mutate({ id: inboxId, subscriptionId: entry.subscriptionId, body: { plan_id: entry.planId } })}>发送</Button>
        </div>
      )}
      {pluginApprovalId && entry.kind === "plugin_action" && entry.status === "pending" && !isUnknownPluginApproval && (
        <div className="flex justify-end gap-1">
          <Button variant="ghost" size="sm" disabled={rejectPlugin.isPending || approvePlugin.isPending}
            onClick={() => rejectPlugin.mutate(pluginApprovalId)}>拒绝</Button>
          <Button size="sm" disabled={approvePlugin.isPending || rejectPlugin.isPending}
            onClick={() => approvePlugin.mutate(pluginApprovalId)}>批准执行</Button>
        </div>
      )}
      {pluginApprovalId && entry.kind === "plugin_action" && isUnknownPluginApproval && (
        <div className="flex justify-end gap-1">
          <Button variant="ghost" size="sm" disabled={resolvePlugin.isPending}
            onClick={() => resolvePlugin.mutate({ approvalId: pluginApprovalId, outcome: "failed", note: "人工核对确认未生效" })}>确认未生效</Button>
          <Button size="sm" disabled={resolvePlugin.isPending}
            onClick={() => resolvePlugin.mutate({ approvalId: pluginApprovalId, outcome: "executed", note: "人工核对已生效" })}>已核对生效</Button>
        </div>
      )}
      {pluginInstallTarget && entry.kind === "plugin_install" && entry.status === "pending" && (
        <div className="flex justify-end gap-1">
          <Button size="sm" onClick={() => openPermissionModal(pluginInstallTarget.pluginInstallId)}>
            {pluginInstallTarget.mode === "reapproval" ? "重新确认" : "查看权限并安装"}
          </Button>
        </div>
      )}
    </li>
  )
}
