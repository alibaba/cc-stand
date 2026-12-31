import { lazy, Suspense, type ReactNode } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { PanelsTopLeft } from "lucide-react"
import { api } from "@/api/client"
import { Button } from "@/components/ui/button"
import { useSurfaceAction } from "./action"
import { mcpApps, mcpOrigin } from "./mcp"
import { ShareSurface } from "./ShareSurface"
import type { SurfaceSnapshot } from "./form"

const SurfaceContent = lazy(() => import("./A2UISurface").then(mod => ({ default: mod.SurfaceContent })))

type Snapshot = SurfaceSnapshot & {
  item_id: string
  chat_session: string
}
type Scope = { stand_id: string } | { subscription_id: string }

function SurfaceCard({ snapshot, paused }: { snapshot: Snapshot; paused: boolean }) {
  const client = useQueryClient()
  const { instance_id, version } = snapshot
  const summary = snapshot.submission?.summary || snapshot.summary
  const refresh = () => client.invalidateQueries({ queryKey: ["ui-surfaces"] })
  const send = useSurfaceAction(version, async body => {
    if (paused) throw new Error("界面暂时无法刷新，操作已暂停。")
    try {
      await api.post("/api/ui/action", { instance_id, ...body })
    } finally {
      await refresh()
    }
  })
  const warning = paused && <div role="alert" className="flex items-center justify-between gap-2 text-xs text-destructive">
    界面暂时无法刷新，操作已暂停。
    <Button size="sm" variant="ghost" onClick={() => void refresh()}>重试</Button>
  </div>
  return (
    <section aria-label={summary} className="my-2 min-w-0 space-y-3 rounded-xl border border-border bg-surface p-3.5 shadow-sm [overflow-wrap:anywhere]">
      <header className="flex items-start gap-2 text-sm font-medium text-text-primary">
        <PanelsTopLeft aria-hidden className="mt-0.5 size-4 shrink-0 text-primary" />
        <span className="min-w-0 flex-1 whitespace-pre-wrap">{summary}</span>
        {mcpOrigin(mcpApps(snapshot.messages))
          ? <span className="shrink-0 text-xs text-text-muted" title="连接外部服务的应用仅在本机运行">仅本机</span>
          : !paused && <ShareSurface instanceID={instance_id} />}
      </header>
      {warning}
      <fieldset disabled={paused} className="min-w-0">
        <Suspense fallback={<p className="text-xs text-text-muted">正在载入界面…</p>}>
          <SurfaceContent snapshot={snapshot} onMessage={send} />
        </Suspense>
      </fieldset>
    </section>
  )
}

// 每个对话只拉一次快照。CLI 直接发布的界面和未加载到创建轮次的界面放在末尾。
export function useSurfaceCards(scope: Scope, itemIds: string[], sessionId?: string, enabled = true) {
  const { data, isError } = useQuery({
    queryKey: ["ui-surfaces", scope, sessionId],
    queryFn: () => api.get<{ surfaces: Snapshot[] }>("/api/ui/surfaces?" + new URLSearchParams(scope)),
    refetchInterval: 30_000,
    enabled,
  })
  const cards = new Map<string, ReactNode[]>()
  if (!data?.surfaces?.length) return cards
  const loaded = new Set(itemIds)
  for (const snapshot of data.surfaces) {
    if (sessionId && snapshot.chat_session !== sessionId) continue
    const target = loaded.has(snapshot.item_id) ? snapshot.item_id : ""
    const group = cards.get(target) ?? []
    group.push(<SurfaceCard key={snapshot.instance_id} snapshot={snapshot} paused={isError} />)
    cards.set(target, group)
  }
  return cards
}
