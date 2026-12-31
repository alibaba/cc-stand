import { useRef, useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Copy, Share2 } from "lucide-react"
import { api } from "@/api/client"
import { Button } from "@/components/ui/button"
import { CopyableError } from "@/components/ui/copyable-error"
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Textarea } from "@/components/ui/input"
import { copyToClipboard } from "@/lib/clipboard"
import type { SurfaceSnapshot } from "./form"
import { mcpApps } from "./mcp"

type Share = {
  enabled: boolean
  version: number
  public_paths: string[]
  preview?: Pick<SurfaceSnapshot, "summary" | "messages">
  guest_id?: string
  url?: string
  draft_url?: string
}

export function invitationText(note: string, url: string) {
  return [note.trim(), url].filter(Boolean).join("\n")
}

export function ShareSurface({ instanceID, initiallyOpen = false }: { instanceID: string; initiallyOpen?: boolean }) {
  const [open, setOpen] = useState(initiallyOpen)
  return <Dialog open={open} onOpenChange={setOpen}>
    <DialogTrigger asChild>
      <Button size="sm" variant="ghost" className="surface-share shrink-0 text-text-secondary" aria-label="分享" title="分享">
        <Share2 size={14} aria-hidden /><span>分享</span>
      </Button>
    </DialogTrigger>
    <DialogContent className="z-[80] w-[calc(100vw-2rem)] max-w-[380px] gap-3 overflow-y-auto">
      <DialogTitle className="pr-8 text-base">分享卡片</DialogTitle>
      <SharePanel instanceID={instanceID} close={() => setOpen(false)} />
    </DialogContent>
  </Dialog>
}

function SharePanel({ instanceID, close }: { instanceID: string; close: () => void }) {
  const client = useQueryClient()
  const path = "/api/ui/share?instance_id=" + encodeURIComponent(instanceID)
  const queryKey = ["ui-share", instanceID]
  const { data, error, isLoading, isFetching, refetch } = useQuery({
    queryKey, queryFn: () => api.get<Share>(path + "&draft=1"), gcTime: 0, retry: false, refetchOnWindowFocus: false,
  })
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState("")
  const address = useRef<HTMLParagraphElement>(null)
  const [revoked, setRevoked] = useState<{ addressHeight?: number }>()
  const [edited, setEdited] = useState<string>()
  const note = edited ?? data?.preview?.summary ?? ""

  async function update(revoke: boolean) {
    if (!data || busy) return
    setProblem("")
    setBusy(true)
    try {
      if (revoke) {
        await api.delete(path)
        setRevoked({ addressHeight: address.current?.offsetHeight })
        client.setQueryData(queryKey, { ...data, url: undefined, draft_url: undefined, guest_id: undefined })
        await refetch()
        return
      }
      setRevoked(undefined)
      let share = data
      if (!share.url) {
        const { version, public_paths } = data
        share = await api.post<Share>(path, { version, public_paths })
        client.setQueryData(queryKey, share)
      }
      if (!share.url) throw new Error("未能获取邀请链接，请重试。")
      if (!data.url && data.draft_url && share.url !== data.draft_url) {
        setProblem("链接已更新，请重新复制。")
        return
      }
      const copied = await copyToClipboard(invitationText(note, share.url))
      if (copied.ok) close()
      else setProblem("未能自动复制，请重试。")
    } catch (err) {
      setProblem(err instanceof Error ? err.message : "操作失败，请重试。")
      await refetch()
    } finally {
      setBusy(false)
    }
  }

  if (isLoading) return <DialogDescription role="status">正在读取卡片…</DialogDescription>
  if (error || !data) return <>
    <DialogDescription asChild><div>
      <CopyableError copyText={error?.message || "无法读取卡片"} className="text-sm text-destructive" />
    </div></DialogDescription>
    <Button className="self-end" variant="secondary" onClick={() => void refetch()}>重试</Button>
  </>
  const { preview, url, enabled, guest_id } = data
  const hasPrefill = data.public_paths?.length > 0
  const link = revoked && busy ? data.draft_url : url || data.draft_url
  const hint = url
    ? hasPrefill ? "参与者可见预填内容，请保持在线。" : "有链接就能参与，请保持在线。"
    : hasPrefill ? "复制后共享预填内容，请保持在线。" : "复制邀请后链接生效，请保持在线。"
  return <div className="space-y-3 text-sm [overflow-wrap:anywhere]">
    {enabled ? <div className="rounded-lg border border-border px-3 py-2.5 focus-within:border-primary">
      <Textarea rows={2} aria-label="邀请语" placeholder="写一句邀请语，留空只复制链接"
        className="block max-h-32 min-h-5 resize-none rounded-none border-0 p-0 leading-5 [field-sizing:content] focus:outline-none"
        disabled={busy} value={note} onChange={event => setEdited(event.target.value)} />
      <p ref={address} className="mt-1 break-all font-mono text-xs leading-5 text-primary"
        style={{ minHeight: link ? undefined : revoked?.addressHeight }}>{link}</p>
    </div> : preview && <p className="font-medium">{preview.summary}</p>}
    {mcpApps(preview?.messages).length > 0 &&
      <p className="text-xs text-text-secondary">受邀人可查看这张卡片中的 HTML 和脚本。</p>}
    {enabled ? <DialogDescription className="text-xs leading-5">{hint}</DialogDescription> :
      <details className="text-xs leading-5 text-text-secondary">
        <summary className="cursor-pointer">
          <DialogDescription asChild><span className="text-xs">分享服务未开启。</span></DialogDescription>
          <span className="text-primary">如何开启？</span>
        </summary>
        <p className="mt-2">启动服务时指定分享地址，将示例域名换成你的网关地址。</p>
        <code className="block whitespace-pre-wrap">--share-addr 127.0.0.1:8431 --share-url https://forms.example.org</code>
      </details>}
    {problem && <CopyableError className="text-xs text-destructive" copyText={problem} />}
    <div className="flex items-center justify-end gap-2 pt-1">
      {revoked ? <span role="status" className="mr-auto text-xs text-text-muted">邀请已撤销</span> :
        (url || guest_id) && <Button variant="ghost" className="mr-auto -ml-2 px-2 text-text-muted" disabled={busy}
          onClick={() => void update(true)}>撤销邀请</Button>}
      {enabled
        ? <Button disabled={busy || !preview || !link} onClick={() => void update(false)}><Copy size={14} />复制邀请</Button>
        : <Button variant="secondary" disabled={busy || isFetching} onClick={() => void refetch()}>重新检查</Button>}
    </div>
  </div>
}
