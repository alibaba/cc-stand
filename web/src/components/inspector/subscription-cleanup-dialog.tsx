import * as React from "react"
import { AlertTriangle, CheckCircle2, Eraser, Loader2 } from "lucide-react"
import { ApiError } from "@/api/client"
import {
  isCleanupJobActive,
  useStartSubscriptionCleanup,
  useSubscriptionCleanupJob,
  useSubscriptionCleanupPreview,
} from "@/api/queries"
import type { CleanupJob, SubscriptionCleanupCategory } from "@/types/api"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

const categoryLabels: Record<string, string> = {
  messages: "消息记录",
  processing: "处理记录",
  memory: "记忆",
  attachments: "附件",
  agent_sessions: "Agent 会话",
  backups: "备份",
}
const jobLabels: Record<CleanupJob["status"], string> = {
  queued: "清理任务已排队",
  running: "正在后台清理",
  completed: "清理完成",
  partial: "部分清理完成",
  failed: "清理失败",
}
const resultLabels = { completed: "已清理", partial: "部分清理", skipped: "已保留", failed: "清理失败" }

type Props = {
  subscription: { id: string; name: string }
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function SubscriptionCleanupDialog(props: Props) {
  // 切换订阅时销毁表单和任务观察者，旧请求只能更新其自己的缓存。
  return <CleanupDialog key={props.subscription.id} {...props} />
}

function CleanupDialog({ subscription, open, onOpenChange }: Props) {
  const preview = useSubscriptionCleanupPreview(subscription.id, open)
  const start = useStartSubscriptionCleanup(subscription.id)
  const [selected, setSelected] = React.useState<SubscriptionCleanupCategory[]>([])
  const [allowRestart, setAllowRestart] = React.useState(false)
  const [submittedJob, setSubmittedJob] = React.useState<CleanupJob>()
  const [dismissedJobId, setDismissedJobId] = React.useState<string>()
  const [submitError, setSubmitError] = React.useState("")
  const submitting = React.useRef(false)
  const latest = preview.data?.latest_job
  // 未确认的 POST 不能被更早的终态任务遮住；新任务即使已完成也应直接恢复。
  const restoredJob = latest && latest.id !== dismissedJobId &&
    (!start.request || latest.id !== start.previousJobId || isCleanupJobActive(latest))
    ? latest : undefined
  const jobQuery = useSubscriptionCleanupJob(subscription.id, submittedJob ?? restoredJob)
  const job = jobQuery.data
  const active = !!job && isCleanupJobActive(job)
  const categories = start.request?.categories ?? selected
  const consent = start.request?.allow_restart ?? allowRestart
  const locked = start.isPending || !!start.request
  const previewExpired = start.error instanceof ApiError && start.error.details?.code === "cleanup_preview_expired"
  const data = preview.data
  const canSubmit = !!data?.preview_token && !preview.isFetching && !preview.isError &&
    data.subscription_id === subscription.id && data.blockers.length === 0 && data.restart_available &&
    categories.length > 0 && (!data.requires_restart || consent) && !job && !start.isPending

  React.useEffect(() => {
    if (!open) {
      setSelected([])
      setAllowRestart(false)
      setSubmitError("")
    }
  }, [open])

  const submit = async () => {
    if (!canSubmit || submitting.current || !data) return
    submitting.current = true
    setSubmitError("")
    try {
      const input = start.request ?? {
        categories: [...categories],
        confirmed: true as const,
        allow_restart: consent,
        preview_token: data.preview_token,
        request_id: crypto.randomUUID(),
      }
      const result = await start.mutateAsync(input)
      setSubmittedJob(result)
    } catch (error) {
      setSubmitError(error instanceof Error ? error.message : "请求未完成")
    } finally {
      submitting.current = false
    }
  }

  const newTask = () => {
    if (!job || active) return
    setDismissedJobId(job.id)
    setSubmittedJob(undefined)
    setSelected([])
    setAllowRestart(false)
    setSubmitError("")
    start.reset()
    start.clearRequest()
    void preview.refetch()
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Eraser className="h-4 w-4" aria-hidden />
            清理记录
          </DialogTitle>
          <DialogDescription className="break-all pr-4 text-xs">
            订阅：{subscription.name || subscription.id}
          </DialogDescription>
        </DialogHeader>
        <div className="min-h-0 space-y-3 overflow-y-auto text-xs">
          <div className="rounded-md border border-border bg-surface-muted/50 p-2.5 leading-5 text-text-secondary">
            不会删除订阅或钉钉原始记录。清理不可恢复，共享外部资料将保留。
          </div>
          {job ? (
            <div className="space-y-3" aria-live="polite">
              <div className="flex items-center gap-2 font-medium text-text-primary" role="status">
                {active ? <Loader2 className="h-4 w-4 animate-spin" aria-hidden />
                  : job.status === "completed" ? <CheckCircle2 className="h-4 w-4 text-emerald-600" aria-hidden />
                    : <AlertTriangle className="h-4 w-4 text-destructive" aria-hidden />}
                {jobLabels[job.status]}
              </div>
              <p className="break-all text-text-muted">任务：{job.id}</p>
              <p className="text-text-secondary">
                清理范围：{job.categories.map((id) => data?.categories.find((category) => category.id === id)?.label ?? categoryLabels[id] ?? id).join("、")}
              </p>
              {active && <p className="text-text-muted">任务在后台执行，可关闭此窗口；重新打开可查看进度。</p>}
              {active && jobQuery.isError && (
                <p role="status" className="rounded-md bg-surface-muted p-2.5 text-text-secondary">
                  连接恢复中，将继续查询后台任务；不会重复提交清理请求。
                </p>
              )}
              {!!job.results?.length && (
                <ul className="divide-y divide-border rounded-md border border-border">
                  {job.results.map((result, index) => (
                    <li key={`${result.category}-${index}`} className="space-y-1 p-2.5">
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-medium text-text-primary">
                          {data?.categories.find((category) => category.id === result.category)?.label ?? categoryLabels[result.category] ?? result.category}
                        </span>
                        <span className={result.status === "failed" ? "text-destructive" : "text-text-secondary"}>
                          {resultLabels[result.status]}
                        </span>
                      </div>
                      <p className="whitespace-pre-wrap break-words leading-5 text-text-muted">{result.message}</p>
                    </li>
                  ))}
                </ul>
              )}
              {job.error && <p role="alert" className="whitespace-pre-wrap break-words text-destructive">{job.error}</p>}
              {!!job.warnings?.length && <Notices messages={job.warnings} />}
            </div>
          ) : (
            <>
              {preview.isFetching && <p role="status" className="text-text-muted">正在读取清理预检…</p>}
              {preview.isError && (
                <p role="alert" className="whitespace-pre-wrap break-words text-destructive">预检失败：{preview.error.message}</p>
              )}
              {data && (
                <>
                  <div className="flex items-center justify-between">
                    <span className="font-medium text-text-secondary">选择清理范围（已选 {categories.length} 项）</span>
                    <div className="flex gap-1">
                      <Button size="sm" variant="ghost" aria-label="全选清理类别" disabled={locked} onClick={() => setSelected(data.categories.map((category) => category.id))}>全选</Button>
                      <Button size="sm" variant="ghost" aria-label="反选清理类别" disabled={locked} onClick={() => setSelected(data.categories.filter((category) => !selected.includes(category.id)).map((category) => category.id))}>反选</Button>
                    </div>
                  </div>
                  <fieldset disabled={locked} className="divide-y divide-border rounded-md border border-border">
                    <legend className="sr-only">清理类别</legend>
                    {data.categories.map((category) => (
                      <label key={category.id} className="flex cursor-pointer items-start gap-2.5 p-2.5">
                        <input
                          type="checkbox"
                          className="mt-0.5 h-3.5 w-3.5 shrink-0 accent-primary"
                          aria-label={category.label}
                          checked={categories.includes(category.id)}
                          onChange={(event) => setSelected((current) => event.target.checked
                            ? [...current, category.id] : current.filter((id) => id !== category.id))}
                        />
                        <span className="space-y-1">
                          <span className="block font-medium text-text-primary">{category.label}</span>
                          <span className="block leading-4 text-text-muted">{category.description}</span>
                        </span>
                      </label>
                    ))}
                  </fieldset>
                  {data.requires_restart && (
                    <div className="space-y-2 rounded-md bg-destructive-soft p-2.5 leading-5">
                      <p className="flex items-start gap-1.5 text-destructive">
                        <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden />
                        清理需要重启本机服务，全部订阅将短暂中断。
                      </p>
                      <label className="flex cursor-pointer items-start gap-2 text-text-primary">
                        <input type="checkbox" className="mt-1 accent-primary" checked={consent} disabled={locked} onChange={(event) => setAllowRestart(event.target.checked)} />
                        我同意必要的服务重启及全部订阅短暂中断
                      </label>
                    </div>
                  )}
                  {!data.restart_available && <p role="alert" className="text-destructive">当前无法自动重启；清理需要支持自动重启的本机服务。</p>}
                  {!!data.blockers.length && <Notices messages={data.blockers} blocking />}
                </>
              )}
              {!start.isPending && (submitError || start.error || start.request) && (
                <div role="alert" className="space-y-1 rounded-md bg-destructive-soft p-2.5 leading-5 text-destructive">
                  {previewExpired ? <p>预检已失效，请刷新后重新确认</p> : (
                    <>
                      <p className="whitespace-pre-wrap break-words">提交结果待确认{submitError || start.error ? `：${submitError || start.error?.message}` : ""}</p>
                      <p>未自动重试。可刷新预检查看后台任务；手动重试将复用同一请求 ID 和清理范围。</p>
                    </>
                  )}
                </div>
              )}
            </>
          )}
          {!!data?.warnings.length && <Notices messages={data.warnings} />}
        </div>
        <div className="mt-4 flex shrink-0 items-center justify-end gap-2 border-t border-border pt-3">
          <Button size="sm" variant="ghost" onClick={() => onOpenChange(false)}>{active ? "关闭（后台继续）" : "关闭窗口"}</Button>
          {!job && <Button size="sm" variant="secondary" loading={preview.isFetching} disabled={start.isPending} onClick={() => void preview.refetch()}>刷新预检</Button>}
          {job ? !active && <Button size="sm" variant="secondary" onClick={newTask}>开始新的清理</Button> : (
            <Button size="sm" variant="destructive" disabled={!canSubmit} loading={start.isPending} onClick={() => void submit()}>
              {start.request ? "重试提交" : "确认清理"}
            </Button>
          )}
        </div>
      </DialogContent>
    </Dialog>
  )
}

function Notices({ messages, blocking = false }: { messages: string[]; blocking?: boolean }) {
  return (
    <div role={blocking ? "alert" : "note"} className={`rounded-md p-2.5 leading-5 ${blocking ? "bg-destructive-soft text-destructive" : "bg-surface-muted text-text-secondary"}`}>
      <p className="mb-1 font-medium">{blocking ? "暂不能清理" : "注意事项"}</p>
      <ul className="list-disc space-y-1 pl-4">
        {messages.map((message, index) => <li key={index} className="whitespace-pre-wrap break-words">{message}</li>)}
      </ul>
    </div>
  )
}
