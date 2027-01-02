import * as React from "react"
import { Link } from "@tanstack/react-router"
import { Archive, ArchiveRestore, ArrowLeft, ArrowUpRight, Check, ChevronRight, Pencil, X } from "lucide-react"
import { MISSION_PAGE_SIZE, useMissionAction, useMissionDetail, useMissionRecords } from "@/api/missions"
import { useSubscriptions } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/input"
import { statusLabel } from "@/lib/labels"
import { missionAttention, missionAttentionLabel, missionStatusLabel } from "@/lib/mission"
import { formatTime } from "@/lib/time"
import { cn } from "@/lib/utils"
import { useStands } from "@/demo/roadmap/session-triggers/api"
import { MissionFollowUp, MissionHistory, MissionStatus, type MissionAct } from "./mission-follow"

export type MissionPanelView = { kind: "list" } | { kind: "detail"; id: string }

export function MissionPanel({ subscriptionId, view, selectedId, onSelect, onList, onClose, roadmap = false }: {
  roadmap?: boolean
  subscriptionId: string
  view: MissionPanelView
  selectedId?: string
  onSelect: (id: string) => void
  onList: () => void
  onClose: () => void
}) {
  return (
    <aside className={cn("flex min-h-0 shrink-0 flex-col bg-surface", roadmap ? "absolute inset-y-0 right-0 z-30 w-full max-w-[380px] shadow-xl" : "w-[380px] border-l border-border")} aria-label="事项面板">
      <div className="flex min-h-12 shrink-0 items-center gap-2 px-4">
        {!roadmap && view.kind === "detail" && <button type="button" onClick={onList} aria-label="返回事项列表" className="rounded p-1 text-text-muted hover:bg-surface-muted"><ArrowLeft className="h-3.5 w-3.5" aria-hidden /></button>}

        <h2 className="flex-1 text-sm font-medium">{view.kind === "detail" ? "事项详情" : "关联事项"}</h2>
        {!roadmap && <button type="button" onClick={onClose} aria-label="关闭事项面板" className="rounded p-1 text-text-muted hover:bg-surface-muted"><X className="h-4 w-4" aria-hidden /></button>}
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto">
        {view.kind === "list" ? (
          <MissionList subscriptionId={subscriptionId} selectedId={selectedId} onSelect={onSelect} />
        ) : (
          <MissionDetail key={view.id} id={view.id} subscriptionId={subscriptionId} />
        )}
      </div>
    </aside>
  )
}

/** 事项面板的内容部分，供路线图的对话侧栏以标签页嵌入。 */
export function MissionPanelBody({ subscriptionId, view, selectedId, onSelect }: {
  subscriptionId: string
  view: MissionPanelView
  selectedId?: string
  onSelect: (id: string) => void
}) {
  return view.kind === "list" ? (
    <MissionList subscriptionId={subscriptionId} selectedId={selectedId} onSelect={onSelect} />
  ) : (
    <MissionDetail key={view.id} id={view.id} subscriptionId={subscriptionId} />
  )
}

function MissionList({ subscriptionId, selectedId, onSelect }: {
  subscriptionId: string
  selectedId?: string
  onSelect: (id: string) => void
}) {
  const [scope, setScope] = React.useState("")
  const [archived, setArchived] = React.useState(false)
  const [offset, setOffset] = React.useState(0)
  const list = useMissionRecords(subscriptionId, scope, archived, offset)
  return (
    <div className="p-4">
      <div className="mb-4 flex flex-wrap items-center justify-between gap-2 text-xs">
        <select aria-label="事项范围" value={scope} onChange={(e) => { setScope(e.target.value); setOffset(0) }} className="h-8 rounded-md border border-border bg-surface px-2.5 text-sm">
          <option value="">全部事项</option>
          <option value="originated">我发起的</option>
          <option value="received">我参与的</option>
        </select>
        <label className="flex items-center gap-1.5 text-text-muted">
          <input type="checkbox" checked={archived} onChange={(e) => { setArchived(e.target.checked); setOffset(0) }} />
          包含已结束
        </label>
      </div>
      {list.isPending && <p className="text-xs text-text-muted">加载事项…</p>}
      {list.error && <div role="alert" className="text-xs text-destructive">{list.error.message}<Button size="sm" variant="ghost" onClick={() => list.refetch()}>重试</Button></div>}
      {list.data?.records.length === 0 && <p className="py-6 text-center text-xs leading-6 text-text-muted">{archived ? "没有符合条件的事项" : "没有进行中的事项，可以勾选已结束的再看"}</p>}
      <div className="space-y-2">
        {list.data?.records.map((record) => (
          <button type="button" key={record.id} onClick={() => onSelect(record.id)} aria-label={`选择事项：${record.goal}`} className={cn("block w-full rounded-md px-2 py-3 text-left transition-colors hover:bg-surface-muted", record.id === selectedId && "bg-primary-soft")}>
            <span className="flex items-start gap-2">
              <span className="min-w-0 flex-1 break-words text-sm font-medium">{record.goal}</span>
              {record.id === selectedId ? <Check className="mt-0.5 h-3.5 w-3.5 shrink-0 text-primary" aria-hidden /> : <ChevronRight className="mt-0.5 h-3.5 w-3.5 shrink-0 text-text-muted" aria-hidden />}
            </span>
            {record.progress && <span className="mt-1.5 block line-clamp-2 break-words text-xs leading-5 text-text-secondary">{record.progress}</span>}
            <span className="mt-2 block text-[11px] text-text-muted">{record.origin_subscription_id === subscriptionId ? "我发起的" : "我参与的"} · {record.participants.length} 个对话 · {missionStatusLabel[record.archived_at ? "ended" : record.work?.status ?? "following"]}{record.follow ? " · 长期跟进" : ""}</span>
            {missionAttention(record).map(reason => <span key={reason} className="mt-1 block text-[11px] text-warning">{missionAttentionLabel[reason]}</span>)}
          </button>
        ))}
      </div>
      {(offset > 0 || list.data?.next_offset !== undefined) && <div className="mt-4 flex justify-end gap-2">
        <Button size="sm" variant="ghost" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - MISSION_PAGE_SIZE))}>上一页</Button>
        <Button size="sm" variant="ghost" disabled={list.data?.next_offset === undefined} onClick={() => setOffset(list.data?.next_offset ?? offset)}>下一页</Button>
      </div>}
    </div>
  )
}

export function MissionDetail({ id, subscriptionId }: { id: string; subscriptionId: string }) {
  const [offset, setOffset] = React.useState(0)
  const [progress, setProgress] = React.useState<string | null>(null)
  const detail = useMissionDetail(id, offset)
  const subscriptions = useSubscriptions()
  const name = (id: string) => subscriptions.data?.find((sub) => sub.id === id)?.name || id
  const stands = useStands()
  const action = useMissionAction(id)
  const act: MissionAct = (op, body, onSuccess) => action.mutate({ op, body }, { onSuccess })
  const standName = (standId?: string) => stands.find(s => s.id === standId)?.name ?? "已删除的 Stand"
  const record = detail.data?.record
  if (detail.isPending) return <p className="p-4 text-xs text-text-muted">加载事项详情…</p>
  if (detail.error) return <div role="alert" className="p-4 text-xs text-destructive">{detail.error.message}<Button size="sm" variant="ghost" onClick={() => detail.refetch()}>重试</Button></div>
  if (!record?.participants.includes(subscriptionId)) return <p className="p-4 text-xs text-text-muted">此事项未关联当前订阅，请从关联事项中重新选择。</p>
  const parts = { record, act, busy: action.isPending }
  return (
    <div data-mission-id={id}>
      <section className="space-y-3 px-4 pb-4 pt-4">
        <div className="flex items-center justify-between gap-2 text-[11px] text-text-muted">
          <span className="font-mono font-semibold text-primary">Mission</span>
          <span>{record.origin_subscription_id === subscriptionId ? "我发起的" : "我参与的"}</span>
        </div>
        <h3 className="break-words text-base font-semibold leading-6">{record.goal}</h3>
        <p className="text-[11px] text-text-muted">{name(record.origin_subscription_id)} 发起 · {formatTime(record.created_at)}</p>
        {record.context && <p className="whitespace-pre-wrap break-words text-xs leading-6 text-text-secondary">{record.context}</p>}
      </section>
      <MissionStatus {...parts} standName={standName} />
      <section className="space-y-2 px-4 pb-6">
        <div className="flex items-center justify-between gap-2">
          <h3 className="text-xs font-semibold">最新进展</h3>
          {progress === null && <button type="button" onClick={() => setProgress(record.progress ?? "")} aria-label="编辑进展" className="rounded p-1 text-text-muted hover:bg-surface-muted"><Pencil className="h-3.5 w-3.5" aria-hidden /></button>}
        </div>
        {progress === null ? <p className="whitespace-pre-wrap break-words rounded-md border-l-2 border-violet-400 bg-violet-50/50 px-3 py-2 text-xs leading-6 text-text-secondary dark:bg-primary/10">{record.progress || "尚未记录进展"}</p> : <>
          <Textarea aria-label="进展摘要" rows={4} value={progress} onChange={(e) => setProgress(e.target.value)} className="text-xs" />
          <div className="flex justify-end gap-2">
            <Button size="sm" variant="ghost" disabled={action.isPending} onClick={() => setProgress(null)}>取消</Button>
            <Button size="sm" loading={action.isPending} onClick={() => act("update", { progress }, () => setProgress(null))}>保存</Button>
          </div>
        </>}
        <p className="text-[11px] text-text-muted">更新于 {formatTime(record.updated_at)}</p>
      </section>
      <MissionFollowUp {...parts} />
      <MissionHistory {...parts} ledger={detail.data?.ledger ?? []} more={detail.data?.ledger_more} standName={standName} />
      <section className="space-y-2 px-4 pb-6">
        <h3 className="text-xs font-semibold">参与订阅 <span className="ml-1 font-normal text-text-muted">{record.participants.length}</span></h3>
        <div className="space-y-1" aria-label="参与订阅">
          {record.participants.map((participantId) => (
            <Link key={participantId} to="/subscriptions/$subscriptionId" params={{ subscriptionId: participantId }} search={{ mission: id }} className="flex items-center gap-2 rounded-md px-2 py-1.5 text-xs hover:bg-surface-muted">
              <span className={cn("h-1.5 w-1.5 shrink-0 rounded-full", participantId === subscriptionId ? "bg-primary" : "bg-text-subtle")} aria-hidden />
              <span className="min-w-0 flex-1 truncate">{name(participantId)}</span>
              <span className="text-[10px] text-text-muted">{participantId === subscriptionId ? "当前对话" : participantId === record.origin_subscription_id ? "发起方" : ""}</span>
              <ArrowUpRight className="h-3 w-3 text-text-muted" aria-hidden />
            </Link>
          ))}
        </div>
      </section>
      <section className="space-y-4 p-4">
        <h3 className="text-xs font-semibold">关联往来</h3>
        {detail.data?.messages.length === 0 && <p className="text-xs text-text-muted">尚无内部消息</p>}
        {detail.data?.messages.map((message) => (
          <article key={message.id} className="border-l border-violet-200 pl-3 dark:border-violet-500/30">
            <p className="break-words text-[11px] font-medium">{name(message.from)} → {name(message.to)}</p>
            <p className="mt-1 whitespace-pre-wrap break-words text-xs leading-6 text-text-secondary">{message.content}</p>
            <div className="mt-1 flex items-center gap-2 text-[10px] text-text-muted"><time>{formatTime(message.created_at)}</time>{message.status && <span>{statusLabel(message.status)}</span>}</div>
          </article>
        ))}
        {(offset > 0 || detail.data?.next_offset !== undefined) && <div className="flex justify-end gap-2">
          <Button size="sm" variant="ghost" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - 10))}>更早往来</Button>
          <Button size="sm" variant="ghost" disabled={detail.data?.next_offset === undefined} onClick={() => setOffset(detail.data?.next_offset ?? offset)}>后续往来</Button>
        </div>}
      </section>
      <div className="space-y-2 border-t border-border p-4">
        {record.archived_at
          ? <Button size="sm" variant="ghost" disabled={action.isPending} onClick={() => act("reopen")}><ArchiveRestore className="h-3 w-3" aria-hidden />重新打开</Button>
          : <Button size="sm" variant="ghost" disabled={action.isPending} onClick={() => act("archive")}><Archive className="h-3 w-3" aria-hidden />结束事项</Button>}
        <p className="text-[11px] leading-5 text-text-muted">{record.archived_at ? "重新打开之后，长期跟进要你再开一次。" : "结束不会撤回发出去的消息，也不会停下正在跑的处理。"}</p>
      </div>
    </div>
  )
}
