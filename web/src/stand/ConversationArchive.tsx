import { useEffect, useRef, useState } from "react"
import { skipToken, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Database, TriangleAlert } from "lucide-react"
import { api } from "@/api/client"
import { queryKeys } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import type { SubscriptionMessages } from "@/types/api"

type CleanupJob = {
  id: string
  status: string
  error?: string
  requires_restart: boolean
  categories: string[]
  results?: { category: string; message: string }[]
}

type Preview = {
  subscription_id: string
  preview_token: string
  restart_available: boolean
  warnings: string[]
  blockers: string[]
  latest_job?: CleanupJob
}

function prettyBytes(bytes: number) {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 ** 2) return `${(bytes / 1024).toFixed(1)} KiB`
  return `${(bytes / 1024 ** 2).toFixed(1)} MiB`
}

// Subscribe to the timeline's existing page. Opening this control must not
// trigger another platform read, and closing it must not resubmit a job.
export function ConversationArchive({ id }: { id: string }) {
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [confirmed, setConfirmed] = useState(false)
  const path = `/api/subscriptions/${encodeURIComponent(id)}/cleanup`
  const page = useQuery<SubscriptionMessages>({ queryKey: queryKeys.subscriptionMessages(id), queryFn: skipToken })
  const archive = page.data?.archive
  const key = ["archive-cleanup", id] as const
  const preview = useQuery({
    queryKey: key, queryFn: () => api.get<Preview>(path), enabled: open, staleTime: 0,
    retry: false, refetchOnWindowFocus: false,
    refetchInterval: (query) => query.state.data?.latest_job?.requires_restart ? 2000 : false,
  })
  const job = preview.data?.latest_job
  const observedJob = useRef<string | null>(null)
  const cleanup = useMutation({
    retry: false,
    mutationFn: (token: string) => api.post<CleanupJob>(path, {
      categories: ["messages"], confirmed: true, allow_restart: true,
      preview_token: token, request_id: crypto.randomUUID(),
    }),
    onSuccess: (accepted) => {
      setConfirmed(false)
      observedJob.current = accepted.id
      client.setQueryData<Preview>(key, previous => previous && { ...previous, latest_job: accepted })
    },
    onError: () => { setConfirmed(false); void preview.refetch() },
  })
  useEffect(() => {
    if (!job?.categories.includes("messages")) return
    if (job.requires_restart) { observedJob.current = job.id; return }
    if (observedJob.current !== job.id) return
    observedJob.current = null
    // Clear already rendered pages and fence outstanding requests. An accepted
    // job alone is not evidence that the restart and cleanup have completed.
    if (job.status === "completed" || job.status === "partial") {
      client.setQueryData<number>(queryKeys.subscriptionCleanupVersion(id), n => (n ?? 0) + 1)
      void client.resetQueries({ queryKey: queryKeys.subscriptionMessages(id), exact: true })
    }
  }, [client, id, job])
  if (!archive && !open) return null
  const label = archive ? `本地消息 ${archive.count.toLocaleString()} 条，${prettyBytes(archive.payload_bytes)}` : "本地消息"
  const info = preview.data
  const canSubmit = info && info.subscription_id === id && info.preview_token && info.restart_available
    && !info.blockers?.length && !job?.requires_restart && !preview.isFetching && !preview.isError && !cleanup.isPending
  return (
    <Dialog open={open} onOpenChange={value => {
      setOpen(value)
      setConfirmed(false)
      if (!value) cleanup.reset()
    }}>
      <DialogTrigger asChild>
        <Button variant="ghost" size="icon" title={label} aria-label={label}>
          {archive?.warning ? <TriangleAlert aria-hidden className="size-4 text-warning" /> : <Database aria-hidden className="size-4" />}
        </Button>
      </DialogTrigger>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>本地消息</DialogTitle>
          <DialogDescription>仅统计当前对话的消息数据，不含索引、附件和备份。</DialogDescription>
        </DialogHeader>
        <div className="space-y-3 overflow-y-auto text-sm">
          {archive && <p className="font-medium tabular-nums">{archive.count.toLocaleString()} 条 · {prettyBytes(archive.payload_bytes)}</p>}
          {archive?.warning && <p className="text-warning">此对话的归档已达 256 MiB，请检查磁盘空间。系统不会自动删除旧消息。</p>}
          {job?.requires_restart && <p role="status">已提交清理，等待本地服务重启并确认结果。</p>}
          {job && !job.requires_restart && job.categories.includes("messages") && (
            <p role="status">{job.error || job.results?.find(r => r.category === "messages")?.message || "请刷新查看最近一次清理结果"}</p>
          )}
          {preview.isLoading && <p>正在检查清理条件…</p>}
          {preview.isError && <div className="flex items-center gap-2">
            <span>{job?.requires_restart ? "等待服务恢复" : "无法获取本机清理预览"}</span>
            <Button size="sm" variant="secondary" onClick={() => void preview.refetch()}>刷新</Button>
          </div>}
          {info && !job?.requires_restart && <>
            <p>清理截止时间及之前的消息不会再导入。同步进度和去重记录会保留。</p>
            <p>仅清理本地消息。钉钉原始记录、处理记录、记忆、附件和升级前备份会保留。</p>
            {!!info.warnings?.length && <details className="text-xs text-muted-foreground">
              <summary className="cursor-pointer">查看清理范围与限制</summary>
              <ul className="mt-2 list-disc space-y-1 pl-4">
                {info.warnings.map(text => <li key={text}>{text}</li>)}
              </ul>
            </details>}
            {!info.restart_available && <p className="text-warning">当前服务不支持安全自动重启，无法清理。</p>}
            {info.blockers?.map(text => <p key={text} className="text-warning">{text}</p>)}
            <label className="flex items-start gap-2">
              <input type="checkbox" className="mt-1" checked={confirmed} disabled={!canSubmit}
                onChange={event => setConfirmed(event.currentTarget.checked)} />
              <span>我确认清理此对话的本地消息并重启服务。此操作不可撤销。</span>
            </label>
          </>}
          {cleanup.isError && <p role="alert" className="text-destructive">{cleanup.error.message}</p>}
        </div>
        <div className="mt-5 flex justify-end gap-2">
          <Button variant="secondary" onClick={() => { setOpen(false); setConfirmed(false); cleanup.reset() }}>关闭窗口</Button>
          {!job?.requires_restart && <Button variant="destructive" disabled={!canSubmit || !confirmed}
            onClick={() => { if (info && canSubmit && confirmed) cleanup.mutate(info.preview_token) }}>清理并重启</Button>}
        </div>
      </DialogContent>
    </Dialog>
  )
}
