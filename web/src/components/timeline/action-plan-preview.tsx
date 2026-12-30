import { ReviewBasis } from "./review-basis"
import { RecoveryConfirmation, type RecoveryAction } from "./recovery-confirmation"
import { useState } from "react"
import { AlertTriangle, CheckCircle2, ListChecks, Loader2, MessageSquare, PencilLine, RotateCcw, Trash2, X } from "lucide-react"
import type {
  ActionAttempt,
  ActionDeliveryStatus,
  ActionPlan,
  ActionPlanAction,
  ActionSubstep,
  TodoAssignee,
  TodoRecurrence,
  TodoReminder,
} from "@/types/api"
import { cn } from "@/lib/utils"
import { CopyButton } from "@/components/ui/copy-button"
import { Textarea } from "@/components/ui/input"

interface ActionPlanPreviewProps {
  plan: ActionPlan
  attempts: ActionAttempt[]
  onApprove?: () => void
  onReject?: () => void
  onRetry?: () => void
  onConfirmExecuted?: () => void
  onConfirmNotExecuted?: () => void
  pendingAction?: "approve" | "reject" | "retry" | "confirm_executed" | "confirm_not_executed"
  onEditReply?: (action: ActionPlanAction, content: string) => Promise<void>
  onEditingChange?: (editing: boolean) => void
  onRecall?: (action: ActionPlanAction, attempt: ActionAttempt) => void
  recallingActionID?: string
}

export function ActionPlanPreview({
  plan,
  attempts,
  onApprove,
  onReject,
  onRetry,
  onConfirmExecuted,
  onConfirmNotExecuted,
  pendingAction,
  onEditReply,
  onEditingChange,
  onRecall,
  recallingActionID,
}: ActionPlanPreviewProps) {
  const [editingActionID, setEditingActionID] = useState<string>()
  const [editContent, setEditContent] = useState("")
  const [savingReply, setSavingReply] = useState(false)
  const attemptsByID = new Map(attempts.map((attempt) => [attempt.action_id, attempt]))
  const hasUnknown = attempts.some(attempt => attempt.delivery_uncertain || attempt.status === "unknown")
  const sending = attempts.some(attempt => attempt.status === "sending" || attempt.recall_status === "recalling")
  const hasFailure = attempts.some((attempt) => attempt.status === "failed" || attempt.status === "partial_failed")
  const replyOnly = plan.actions.length === 1 && plan.actions[0].type === "reply"
  const HeadingIcon = replyOnly ? MessageSquare : ListChecks
  const isPending = pendingAction !== undefined || savingReply || Boolean(editingActionID)
  const canApprove = !hasUnknown && !sending && !hasFailure && attempts.some((attempt) => attempt.status === "pending")
  const saveReply = async (action: ActionPlanAction) => {
    const content = editContent.trim()
    if (!onEditReply || !content || content === action.content?.trim()) return
    setSavingReply(true)
    try {
      await onEditReply(action, content)
      setEditingActionID(undefined)
      setEditContent("")
      onEditingChange?.(false)
    } catch {
      // 调用方提示原因。保留用户输入，避免失败时清掉编辑框。
    } finally {
      setSavingReply(false)
    }
  }

  return (
    <section className="space-y-2" aria-label={replyOnly ? "回复草稿" : "整组行动方案"}>
      <div className="flex items-center justify-between gap-3">
        <p className="flex items-center gap-1.5 text-xs font-semibold text-text-primary">
          <HeadingIcon className="h-3.5 w-3.5 text-primary" aria-hidden />
          {replyOnly ? "回复草稿" : `行动方案 · ${plan.actions.length} 项`}
        </p>
        {!replyOnly && <span className="max-w-[45%] truncate font-mono text-[10px] text-text-subtle" title={plan.plan_id}>{plan.plan_id}</span>}
      </div>

      <ol className="space-y-2">
        {plan.actions.map((action, index) => (
          <ActionCard
            key={action.action_id}
            action={action}
            attempt={attemptsByID.get(action.action_id)}
            index={index}
            onRecall={onRecall}
            recalling={recallingActionID === action.action_id}
            editing={editingActionID === action.action_id}
            editContent={editContent}
            saving={savingReply}
            onStartEdit={onEditReply && !isPending && !hasUnknown && !sending && attempts.every(step => step.status === "pending") &&
              action.type === "reply" && attemptsByID.get(action.action_id)?.status === "pending" ? () => {
              onEditingChange?.(true)
              setEditingActionID(action.action_id)
              setEditContent(action.content ?? "")
            } : undefined}
            onEditContent={setEditContent}
            onSave={() => void saveReply(action)}
            onCancel={() => {
              setEditingActionID(undefined)
              setEditContent("")
              onEditingChange?.(false)
            }}
          />
        ))}
      </ol>

      {hasUnknown && (
        <div className="rounded-md border border-warning/40 bg-warning-soft px-2.5 py-2 text-xs text-text-secondary">
          <p className="flex items-center gap-1.5 font-medium text-warning">
            <AlertTriangle className="h-3.5 w-3.5" aria-hidden />结果待核对
          </p>
          <p className="mt-1 leading-relaxed">请先在钉钉确认动作是否已经执行，系统不会自动重试。</p>
        </div>
      )}

      <div className="flex flex-wrap justify-end gap-1.5 pt-0.5">
        {canApprove && onReject && (
          <PlanButton label={replyOnly ? "无需回复" : "整组忽略"} pending={pendingAction === "reject"} disabled={isPending} onClick={onReject} muted>
            <X className="h-3.5 w-3.5" aria-hidden />
          </PlanButton>
        )}
        {canApprove && onApprove && (
          <PlanButton label={replyOnly ? "发送" : "批准并执行"} pending={pendingAction === "approve"} disabled={isPending} onClick={onApprove}>
            <CheckCircle2 className="h-3.5 w-3.5" aria-hidden />
          </PlanButton>
        )}
        {hasFailure && !hasUnknown && !sending && onRetry && (
          <PlanButton key={plan.plan_id} recovery="retry" label="重试失败步骤" pending={pendingAction === "retry"} disabled={isPending} onClick={onRetry}>
            <RotateCcw className="h-3.5 w-3.5" aria-hidden />
          </PlanButton>
        )}
        {hasUnknown && !sending && onConfirmExecuted && (
          <PlanButton key={plan.plan_id + "/executed"} recovery="executed" label="已核对并继续" pending={pendingAction === "confirm_executed"} disabled={isPending} onClick={onConfirmExecuted} muted>
            <CheckCircle2 className="h-3.5 w-3.5" aria-hidden />
          </PlanButton>
        )}
        {hasUnknown && !sending && onConfirmNotExecuted && (
          <PlanButton key={plan.plan_id + "/not-executed"} recovery="retryUnknown" label="确认未执行后重试" pending={pendingAction === "confirm_not_executed"} disabled={isPending} onClick={onConfirmNotExecuted}>
            <RotateCcw className="h-3.5 w-3.5" aria-hidden />
          </PlanButton>
        )}
      </div>
    </section>
  )
}

function ActionCard({
  action,
  attempt,
  index,
  onRecall,
  recalling,
  editing,
  editContent,
  saving,
  onStartEdit,
  onEditContent,
  onSave,
  onCancel,
}: {
  action: ActionPlanAction
  attempt?: ActionAttempt
  index: number
  onRecall?: (action: ActionPlanAction, attempt: ActionAttempt) => void
  recalling?: boolean
  editing?: boolean
  editContent?: string
  saving?: boolean
  onStartEdit?: () => void
  onEditContent?: (content: string) => void
  onSave?: () => void
  onCancel?: () => void
}) {
  const details = actionDetails(action)
  return (
    <li className="rounded-md border border-border/60 bg-surface-muted/40 px-2.5 py-2">
      <div className="flex items-center gap-2 text-[11px]">
        <span className="flex h-4 w-4 shrink-0 items-center justify-center rounded-full bg-primary-soft font-mono text-[9px] font-semibold text-primary">{index + 1}</span>
        <span className="font-medium text-text-secondary">{actionTypeLabel(action.type)}</span>
        {action.type === "reply" && !editing && action.content && <CopyButton text={action.content} />}
        {onStartEdit && (
          <button
            type="button"
            aria-label="编辑回复内容"
            title="编辑回复"
            disabled={saving}
            onClick={onStartEdit}
            className="inline-flex h-7 items-center justify-center gap-1 rounded px-1.5 text-xs text-primary hover:bg-surface-muted disabled:opacity-50"
          >
            <PencilLine className="h-3.5 w-3.5" aria-hidden />编辑
          </button>
        )}
        <span className={cn("ml-auto font-medium", attemptTone(attempt?.status))}>{attemptLabel(attempt?.status)}</span>
      </div>
      {action.type === "reply" && <ReviewBasis basis={action.review_basis} />}
      {editing ? (
        <div className="mt-2 space-y-1.5">
          <Textarea
            aria-label="回复内容"
            autoFocus
            value={editContent}
            disabled={saving}
            onChange={(event) => onEditContent?.(event.target.value)}
            className="min-h-24 resize-y text-sm"
          />
          <div className="flex justify-end gap-1.5">
            <button type="button" disabled={saving} onClick={onCancel} className="h-7 rounded px-2 text-xs text-text-muted hover:bg-surface-muted disabled:opacity-50">
              取消
            </button>
            <button
              type="button"
              disabled={saving || !editContent?.trim() || editContent.trim() === action.content?.trim()}
              onClick={onSave}
              className="inline-flex h-7 items-center gap-1 rounded bg-primary px-2 text-xs font-medium text-white disabled:opacity-50"
            >
              {saving && <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden />}
              保存修改
            </button>
          </div>
        </div>
      ) : (
        <p className="mt-1.5 whitespace-pre-wrap break-words text-sm font-medium leading-relaxed text-text-primary select-text">
          {action.title || action.content || action.emoji || attachmentFileName(action.file_path) || targetLabel(action) || action.ref}
        </p>
      )}
      {details.length > 0 && (
        <dl className="mt-1.5 space-y-1 text-[11px] leading-relaxed text-text-muted">
          {details.map(([label, value]) => (
            <div key={`${label}-${value}`} className="flex gap-1.5">
              <dt className="shrink-0 text-text-subtle">{label}</dt><dd className="break-words">{value}</dd>
            </div>
          ))}
        </dl>
      )}
      {action.depends_on?.length ? <p className="mt-1.5 text-[11px] text-text-muted">依赖：{action.depends_on.join("、")}</p> : null}
      {attempt?.resource_id && <p className="mt-1 font-mono text-[10px] text-text-subtle">任务 ID：{attempt.resource_id}</p>}
      {attempt?.todo && <TodoSubsteps todo={attempt.todo} />}
      {attempt?.error && (
        <p className={cn("mt-1 break-words text-[11px]", attempt.status === "skipped" ? "text-text-muted" : "text-destructive")}>
          {attempt.status === "skipped" ? `原因：${attempt.error}` : attempt.error}
        </p>
      )}
      {attempt?.recall_error && <p className="mt-1 break-words text-[11px] text-destructive">撤回：{attempt.recall_error}</p>}
      {action.type === "reply" && attempt?.status === "sent" && (
        <div className="mt-1.5 flex justify-end">
          {attempt.recall_status === "recalled" ? (
            <span className="text-[11px] font-medium text-text-muted">已撤回</span>
          ) : attempt.recall_status === "unknown" || attempt.recall_status === "recalling" ? (
            <span className="text-[11px] font-medium text-warning">撤回结果待核对</span>
          ) : attempt.remote_message_id && onRecall ? (
            <button type="button" disabled={recalling} onClick={() => onRecall(action, attempt)} className="inline-flex h-7 items-center gap-1 rounded px-2 text-xs font-medium text-destructive hover:bg-destructive/8 disabled:opacity-50">
              {recalling ? <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden /> : <Trash2 className="h-3.5 w-3.5" aria-hidden />}
              撤回
            </button>
          ) : (
            <span className="text-[11px] text-text-subtle">正在关联远端消息</span>
          )}
        </div>
      )}
    </li>
  )
}

function TodoSubsteps({ todo }: { todo: NonNullable<ActionAttempt["todo"]> }) {
  const substeps: Array<[string, ActionSubstep]> = [
    ["创建待办", todo.create],
    ["背景备注", todo.background_comment],
    ["提醒设置", todo.reminder],
  ]
  return (
    <div className="mt-1.5 flex flex-wrap gap-x-2 gap-y-1 text-[10px] text-text-muted">
      {substeps.map(([label, step]) => (
        <span key={label} title={step.error}>{label}：{substepLabel(step.status)}</span>
      ))}
    </div>
  )
}

function actionDetails(action: ActionPlanAction): Array<[string, string]> {
  const details: Array<[string, string]> = []
  if (action.recall_target) details.push(["撤回目标", `${action.recall_target.target_item_id} / ${action.recall_target.target_plan_id} / ${action.recall_target.target_action_id}`])
  if (action.media_type) details.push(["附件类型", action.media_type])
  if (action.sha256) details.push(["SHA-256", action.sha256])
  const assignee = action.assignee ? assigneeLabel(action.assignee) : ""
  if (assignee) details.push(["对象", assignee])
  const target = targetLabel(action)
  if (target) details.push(["目标", target])
  if (action.background) details.push(["背景", action.background])
  if (action.due_at) details.push(["截止", formatDateTime(action.due_at)])
  if (action.reminder) details.push(["提醒", reminderLabel(action.reminder)])
  if (action.recurrence) details.push(["重复", recurrenceLabel(action.recurrence)])
  if (action.priority) details.push(["优先级", priorityLabel(action.priority)])
  if (action.patch) {
    if (action.patch.title) details.push(["新标题", action.patch.title])
    if (action.patch.due_at) details.push(["新截止", formatDateTime(action.patch.due_at)])
    if (action.patch.reminder) details.push(["新提醒", reminderLabel(action.patch.reminder)])
    if (action.patch.clear_reminder) details.push(["提醒", "清除"])
    if (action.patch.priority) details.push(["新优先级", priorityLabel(action.patch.priority)])
  }
  return details
}

function attachmentFileName(filePath?: string): string {
  return filePath?.split(/[\\/]/).filter(Boolean).at(-1) ?? ""
}

function targetLabel(action: ActionPlanAction): string {
  return action.target?.task_id || action.target?.title_query || ""
}

function assigneeLabel(assignee: TodoAssignee): string {
  if (assignee.kind === "self") return "自己"
  if (assignee.kind === "message_sender") return "消息发送者"
  return assignee.query ? `联系人：${assignee.query}` : "指定联系人"
}

function reminderLabel(reminder: TodoReminder): string {
  if (reminder.kind === "at_time") return reminder.at ? formatDateTime(reminder.at) : "指定时间"
  const minutes = Math.abs(reminder.offset_minutes ?? -30)
  if (minutes % 1440 === 0) return `截止前 ${minutes / 1440} 天`
  if (minutes % 60 === 0) return `截止前 ${minutes / 60} 小时`
  return `截止前 ${minutes} 分钟`
}

function recurrenceLabel(recurrence: TodoRecurrence): string {
  const interval = recurrence.interval && recurrence.interval > 1 ? `每 ${recurrence.interval} 个` : "每"
  if (recurrence.frequency === "daily") return `${interval}天`
  if (recurrence.frequency === "weekly") return `${interval}周${recurrence.weekday ? ` · ${recurrence.weekday}` : ""}`
  if (recurrence.frequency === "monthly") return `${interval}月${recurrence.month_day ? ` · ${recurrence.month_day} 日` : ""}`
  return recurrence.frequency
}

function formatDateTime(value: string): string {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return new Intl.DateTimeFormat("zh-CN", { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hour12: false }).format(date)
}

function priorityLabel(priority: number): string {
  return ({ 10: "低（10）", 20: "普通（20）", 30: "高（30）", 40: "紧急（40）" } as Record<number, string>)[priority] ?? String(priority)
}

function actionTypeLabel(type: ActionPlanAction["type"]): string {
  return ({ reply: "回复", react: "添加表情", react_text: "文字表态", unreact: "移除表情", recall: "撤回消息", attachment: "发送附件", todo_create: "创建待办", todo_update: "更新待办", todo_done: "完成待办" } as Record<string, string>)[type] ?? type
}

function attemptLabel(status?: ActionDeliveryStatus): string {
  return ({ pending: "待执行", sending: "执行中", sent: "已完成", failed: "失败", partial_failed: "部分失败", unknown: "结果待核对", skipped: "已跳过" } as Record<string, string>)[status ?? "pending"]
}

function attemptTone(status?: ActionDeliveryStatus): string {
  if (status === "sent") return "text-success"
  if (status === "failed" || status === "partial_failed") return "text-destructive"
  if (status === "unknown" || status === "sending") return "text-warning"
  return "text-text-muted"
}

function substepLabel(status: ActionSubstep["status"]): string {
  return ({ pending: "待执行", sending: "执行中", sent: "完成", failed: "失败", unknown: "待核对", skipped: "跳过" } as Record<string, string>)[status]
}

function PlanButton({ label, pending, disabled, onClick, muted, recovery, children }: {
  label: string
  pending: boolean
  disabled: boolean
  onClick: () => void
  muted?: boolean
  recovery?: RecoveryAction
  children: React.ReactNode
}) {
  const [confirm, setConfirm] = useState(false)
  return <>
    <button type="button" aria-label={label} disabled={disabled} onClick={recovery ? () => setConfirm(true) : onClick} className={cn("inline-flex h-7 items-center justify-center gap-1.5 rounded px-2 text-xs font-semibold transition-colors disabled:pointer-events-none disabled:opacity-50", muted ? "text-text-muted hover:bg-surface-muted hover:text-text-primary" : "text-primary hover:bg-primary/8")}>
      {pending ? <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden /> : children}
      {label}
    </button>
    {confirm && recovery && !disabled && <RecoveryConfirmation action={recovery} pending={false}
      onCancel={() => setConfirm(false)} onConfirm={() => { setConfirm(false); onClick() }} />}
  </>
}
