import { lazy, Suspense, useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Copy, Link2Off, Share2 } from "lucide-react"
import { api } from "@/api/client"
import { Button } from "@/components/ui/button"
import { CopyableError } from "@/components/ui/copyable-error"
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { copyToClipboard } from "@/lib/clipboard"
import type { SurfaceSnapshot } from "./form"

const Preview = lazy(() => import("./A2UISurface").then(mod => ({ default: mod.A2UISurface })))

type Share = {
  enabled: boolean
  version: number
  public_paths: string[]
  preview?: SurfaceSnapshot
  guest_id?: string
  url?: string
}

export function invitationText(summary: string, url: string) {
  return [summary.trim(), "请用能访问分享地址的电脑打开，分享人需保持在线。", url].filter(Boolean).join("\n")
}

export function ShareSurface({ instanceID, initiallyOpen = false }: { instanceID: string; initiallyOpen?: boolean }) {
  return <Dialog defaultOpen={initiallyOpen}>
    <DialogTrigger asChild>
      <Button size="sm" variant="ghost" className="-mt-1 -mr-1 shrink-0 text-text-secondary">
        <Share2 size={14} aria-hidden />分享
      </Button>
    </DialogTrigger>
    <DialogContent className="z-[80] w-[calc(100vw-2rem)] overflow-y-auto">
      <DialogTitle>分享这张卡片</DialogTitle>
      <DialogDescription className="mt-1 mb-4">持有链接且能连接分享地址的人都能查看和操作。请只分享非敏感内容。</DialogDescription>
      <SharePanel instanceID={instanceID} />
    </DialogContent>
  </Dialog>
}

function SharePanel({ instanceID }: { instanceID: string }) {
  const client = useQueryClient()
  const path = "/api/ui/share?instance_id=" + encodeURIComponent(instanceID)
  const queryKey = ["ui-share", instanceID]
  const { data, error, isLoading, refetch } = useQuery({
    queryKey, queryFn: () => api.get<Share>(path), gcTime: 0, retry: false, refetchOnWindowFocus: false,
  })
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState("")
  const [revoked, setRevoked] = useState(false)

  async function update(revoke: boolean) {
    if (!data) return
    setProblem("")
    setBusy(true)
    try {
      if (revoke) {
        await api.delete(path)
        setRevoked(true)
        await refetch()
      } else {
        const { version, public_paths } = data
        client.setQueryData(queryKey, await api.post<Share>(path, { version, public_paths: public_paths ?? [] }))
        setRevoked(false)
      }
    } catch (err) {
      setProblem(err instanceof Error ? err.message : "分享设置未保存，请重试")
      await refetch()
    } finally {
      setBusy(false)
    }
  }

  if (isLoading) return <p role="status" className="text-sm text-text-muted">正在读取分享设置…</p>
  if (error || !data) return <>
    <CopyableError copyText={error?.message || "无法读取分享设置"} className="text-sm text-destructive" />
    <Button className="mt-2 self-end" variant="secondary" onClick={() => void refetch()}>重试</Button>
  </>
  const { preview, public_paths, url, enabled } = data
  const active = !!(url || data.guest_id)
  return <div className="space-y-4 text-sm [overflow-wrap:anywhere]">
    {!enabled && <div className="space-y-2 rounded-lg bg-surface-muted p-3 text-text-secondary">
      <p>分享服务未开启。卡片已保留在本机，启用后可从原卡继续分享。</p>
      <details>
        <summary className="cursor-pointer text-primary">怎样开启分享？</summary>
        <p className="my-2">在服务启动参数中指定独立监听地址和可访问的网关。将示例域名换成自己的地址。</p>
        <code className="block whitespace-pre-wrap text-xs">--share-addr 127.0.0.1:8431 --share-url https://forms.example.org</code>
      </details>
      <Button size="sm" variant="secondary" onClick={() => void refetch()}>重新检查</Button>
    </div>}
    {enabled && preview && <>
      <section aria-label="来客预览" className="space-y-2 rounded-xl border border-border p-3">
        <h3 className="text-xs text-text-muted">对方会看到</h3>
        <p className="font-medium">{preview.summary}</p>
        <fieldset disabled className="min-w-0">
          <Suspense fallback="正在加载预览…">
            <Preview messages={preview.messages} onMessage={async () => {}} />
          </Suspense>
        </fieldset>
        <details className="text-xs text-text-muted">
          <summary className="cursor-pointer">查看全部公开组件和初始值</summary>
          <pre className="mt-2 max-h-52 overflow-auto rounded-lg bg-surface-muted p-2 whitespace-pre-wrap">{JSON.stringify(preview.messages[0]?.createSurface, null, 2)}</pre>
        </details>
      </section>
      <div className="space-y-1 text-xs text-text-secondary">
        <p>题面、选项、初始值和按钮将公开。每个人只能查看自己的答卷。</p>
        {public_paths?.length > 0 && <div className="flex flex-wrap items-center gap-1">
          公开字段{public_paths.map(path => <code key={path} className="rounded bg-surface-muted px-1.5 py-1">{path}</code>)}
        </div>}
      </div>
    </>}
    {url && enabled && <div className="space-y-2">
      <label className="block text-xs text-text-muted">邀请正文
        <textarea className="mt-2 block min-h-24 w-full resize-y rounded-lg bg-surface-muted p-2 text-sm text-text-primary"
          value={invitationText(preview?.summary ?? "", url)} readOnly onFocus={e => e.currentTarget.select()} />
      </label>
      <p className="text-xs text-text-muted">撤销后，所有转发的链接一起失效，已收答卷仍保留。</p>
    </div>}
    {revoked && <p role="status">邀请已撤销。</p>}
    {problem && <CopyableError className="text-xs text-destructive" copyText={problem} />}
    <div className="flex flex-wrap justify-end gap-2">
      {active && <Button variant="ghost" disabled={busy} onClick={() => void update(true)}><Link2Off size={14} />撤销邀请</Button>}
      {enabled && (url
        ? <Button disabled={busy} onClick={() => void copyToClipboard(invitationText(preview?.summary ?? "", url))}>
          <Copy size={14} />复制邀请
        </Button>
        : <Button disabled={busy || !preview} onClick={() => void update(false)}>确认分享</Button>)}
    </div>
  </div>
}
