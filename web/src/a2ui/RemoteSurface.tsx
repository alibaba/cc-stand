import { lazy, Suspense, useEffect, useRef, useState } from "react"
import { QueryClient, useQuery } from "@tanstack/react-query"
import { ArrowUpRight, Copy, Radio } from "lucide-react"
import { copyToClipboard } from "@/lib/clipboard"
import { Button } from "@/components/ui/button"
import { ReceiptActions } from "./ReceiptActions"
import { useSurfaceAction } from "./action"
import type { SurfaceSnapshot } from "./form"

const SurfaceContent = lazy(() => import("./A2UISurface").then(mod => ({ default: mod.SurfaceContent })))
type Snapshot = SurfaceSnapshot & { participant?: string; guest_id: string }

// 同一邀请在多个窗格共用快照，独立于控制台查询，最后一个视图卸载即清理。
const guests = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0, refetchOnWindowFocus: false } } })

function participantFor(origin: string, guestID: string) {
  const key = "cc-stand:a2ui:participant:" + origin + ":" + guestID
  try {
    const stored = localStorage.getItem(key)
    if (stored && /^[a-f0-9]{32}$/.test(stored)) return stored
    const bytes = crypto.getRandomValues(new Uint8Array(16))
    const id = Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("")
    localStorage.setItem(key, id)
    return id
  } catch {
    return ""
  }
}

function request(invite: URL, operation: string, init: RequestInit, participant?: string) {
  return fetch(invite.origin + invite.pathname + operation, {
    ...init, mode: "cors", credentials: "omit", referrerPolicy: "no-referrer", redirect: "error", cache: "no-store",
    headers: {
      Authorization: "Bearer " + invite.hash.slice(1), "Content-Type": "application/json",
      ...(participant && { "X-CC-Participant": participant }),
    },
  })
}

async function read(invite: URL, previous: Snapshot | null | undefined, signal: AbortSignal,
  participant = previous?.participant): Promise<Snapshot | null> {
  const response = await request(invite, "surface" + (previous ? "?version=" + previous.version : ""), { signal }, participant)
  if (response.status === 410) return null
  if (!response.ok) throw new Error("无法读取共享界面")
  const data = await response.json()
  if (data.unchanged && previous) return previous
  const first = data.messages?.[0]
  if (!Number.isInteger(data.version) || first?.version !== "1.0" || !first.createSurface) throw new Error("无法识别共享界面")
  // 先识别公开界面的类型。只有表单需要按分享来源取凭据，并完整读取自己的回执。
  if (data.submit_actions?.length && participant === undefined) {
    participant = data.guest_id && data.instance_id ? participantFor(invite.origin, data.guest_id) : ""
    if (participant) return read(invite, undefined, signal, participant)
  }
  // 只带入受邀的界面定义。调用渲染器函数和回执属于分享人的会话。
  return {
    version: data.version, summary: typeof data.summary === "string" ? data.summary : "", messages: [first],
    guest_id: data.guest_id, instance_id: data.instance_id, submit_actions: data.submit_actions,
    submission: participant ? data.submission : undefined, participant,
  }
}

export function RemoteSurface({ invite, inline = false }: { invite: URL; inline?: boolean }) {
  const container = useRef<HTMLElement>(null)
  const [visible, setVisible] = useState(!inline || typeof IntersectionObserver === "undefined")
  const [paused, setPaused] = useState(false)
  const [submitted, setSubmitted] = useState(false)
  useEffect(() => {
    if (!inline || !container.current || typeof IntersectionObserver === "undefined") return
    const observer = new IntersectionObserver(([entry]) => setVisible(entry.isIntersecting))
    observer.observe(container.current)
    return () => observer.disconnect()
  }, [inline])

  const queryKey = [invite.href]
  const { data, isError, refetch } = useQuery({
    queryKey,
    queryFn: ({ signal }) => read(invite, guests.getQueryData(queryKey), signal),
    enabled: query => visible && !paused && query.state.data !== null && !query.state.error,
    refetchInterval: query => query.state.data?.submission ? 10_000 : 1000,
  }, guests)

  const send = useSurfaceAction(data?.version ?? 0, async body => {
    if (!data || isError || !("action" in body.message)) throw new Error("此邀请只接受界面操作")
    setSubmitted(false)
    const response = await request(invite, "action", {
      method: "POST", body: JSON.stringify(body),
    }, data.participant).catch(async error => {
      await refetch()
      throw error
    })
    if (response.status === 410) {
      await guests.cancelQueries({ queryKey })
      guests.setQueryData(queryKey, null)
      return
    }
    // 即使公共版本没变，已提交者的私有读取也会返回完整回执。
    if (response.ok || response.status === 409) await refetch()
    if (response.status === 409) throw new Error("界面已更新，请重新选择")
    if (!response.ok) throw new Error("操作未被接受，请检查输入后重试")
    setSubmitted(true)
  })
  const editor = data?.participant && [invite.origin, data.guest_id, data.participant].join(":")

  return <section ref={container} aria-label={"外部共享 " + invite.host}
    className="my-2 min-w-0 space-y-3 whitespace-normal [overflow-wrap:anywhere] rounded-xl border border-border bg-surface p-3 text-text-primary shadow-sm sm:p-4">
    <header className="flex flex-wrap items-center gap-2 text-xs text-text-muted">
      <span className="inline-flex items-center gap-1 rounded-md bg-primary-soft px-2 py-1 font-medium text-primary">
        <Radio className="size-3.5" aria-hidden />外部共享
      </span>
      <span className="min-w-0 flex-1 break-all">{invite.host}</span>
      {inline && <a className="rounded p-1 hover:bg-surface-muted hover:text-primary" aria-label="单独打开共享界面"
        title="单独打开" href={"/a2ui/join#" + encodeURIComponent(invite.href)} target="_blank" rel="noreferrer">
        <ArrowUpRight className="size-4" />
      </a>}
      <button type="button" className="rounded p-1 hover:bg-surface-muted hover:text-primary" aria-label="复制邀请链接" title="复制邀请链接"
        onClick={() => void copyToClipboard(invite.href)}><Copy className="size-3.5" /></button>
      {data !== null && !paused && <button type="button" className="hover:text-text-primary" onClick={() => setPaused(true)}>退出共享</button>}
    </header>
    {data === null ? <p role="status" className="py-2 text-sm text-text-muted">邀请已失效，请向分享人索取新链接。</p>
      : paused ? <Button variant="secondary" size="sm" onClick={() => setPaused(false)}>重新加入</Button>
      : <>
        {isError && <div role="alert" className="flex items-center justify-between gap-2 text-sm text-text-secondary">
          <span>暂时无法连接分享人的设备，请检查网络。</span>
          <Button variant="secondary" size="sm" onClick={() => void refetch()}>重试</Button>
        </div>}
        {data ? <fieldset disabled={isError} className="min-w-0 space-y-2">
          {data.summary && <legend className="mb-2 break-words text-sm font-medium">{data.submission?.summary || data.summary}</legend>}
          <Suspense fallback={<p className="text-xs text-text-muted">正在载入界面…</p>}>
            <SurfaceContent snapshot={data} participant={editor ?? ""} onMessage={send} />
          </Suspense>
          {data.submission && <ReceiptActions invite={invite} />}
          {!data.submit_actions?.length && <p role="status" className="text-xs text-text-muted">
            {submitted ? "操作已提交" : "访客模式 · 操作将提交给分享人"}
          </p>}
        </fieldset> : !isError && <p className="py-2 text-xs text-text-muted">正在连接共享界面…</p>}
      </>}
  </section>
}
