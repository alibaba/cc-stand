import * as React from "react"
import { Link } from "@tanstack/react-router"
import { Plus, Users } from "lucide-react"
import { standLabel, useStands, type StandInfo } from "@/api/stands"
import { NewStandDialog } from "@/components/stand/new-stand-dialog"
import { StandAvatar } from "@/components/stand/stand-avatar"
import { Button } from "@/components/ui/button"

/** 按 parent_id 排成树，返回带层级的平铺列表；找不到上级的当作顶层 */
export function standTreeRows(stands: StandInfo[]): { stand: StandInfo; depth: number }[] {
  const ids = new Set(stands.map((s) => s.id))
  const children = new Map<string, StandInfo[]>()
  for (const s of stands) {
    const key = s.parent_id && ids.has(s.parent_id) ? s.parent_id : ""
    children.set(key, [...(children.get(key) ?? []), s])
  }
  const rows: { stand: StandInfo; depth: number }[] = []
  const walk = (key: string, depth: number) => {
    const list = [...(children.get(key) ?? [])].sort((a, b) => a.path.localeCompare(b.path, "zh-CN"))
    for (const s of list) {
      rows.push({ stand: s, depth })
      walk(s.id, depth + 1)
    }
  }
  walk("", 0)
  return rows
}

function agentsText(stand: StandInfo): string | null {
  const parts = [
    stand.proxy_agent && `Proxy ${stand.proxy_agent}`,
    stand.execution_agent && `Execution ${stand.execution_agent}`,
  ].filter(Boolean)
  return parts.length ? parts.join(" · ") : null
}

export function StandsPage() {
  const { stands, isLoading, error } = useStands()
  const [creating, setCreating] = React.useState(false)
  const rows = React.useMemo(() => standTreeRows(stands), [stands])

  return (
    <div className="min-h-0 flex-1 overflow-auto p-4 md:p-6">
      <div className="mx-auto max-w-4xl space-y-5">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h1 className="flex items-center gap-2 text-xl font-semibold"><Users className="h-5 w-5" />Stand</h1>
            <p className="mt-1 text-xs text-text-muted">workspace 里带 .stand/ 标记的目录。对话通过 CC 交给 Stand 处理。</p>
          </div>
          <Button size="sm" onClick={() => setCreating(true)}><Plus className="h-3.5 w-3.5" />新建 Stand</Button>
        </div>

        {isLoading && <p role="status" className="text-sm text-text-muted">读取中…</p>}
        {error && (
          <p role="alert" className="rounded-md bg-destructive-soft p-3 text-sm text-destructive">
            读取失败：{error instanceof Error ? error.message : String(error)}
          </p>
        )}
        {!isLoading && !error && rows.length === 0 && (
          <p className="rounded-lg border border-border p-6 text-sm text-text-muted">还没有 Stand。</p>
        )}

        {rows.length > 0 && (
          <ul className="divide-y divide-border rounded-lg border border-border bg-surface">
            {rows.map(({ stand, depth }) => {
              const agents = agentsText(stand)
              return (
                <li key={stand.id}>
                  <Link
                    to="/stands/$standId"
                    params={{ standId: stand.id }}
                    className="flex items-center gap-3 px-3 py-2.5 hover:bg-surface-muted"
                    style={{ paddingLeft: `${12 + depth * 24}px` }}
                  >
                    <StandAvatar stand={stand} size="sm" />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-sm font-medium text-text-primary">{standLabel(stand)}</div>
                      <div className="truncate font-mono text-xs text-text-muted">{stand.path || "/"}</div>
                    </div>
                    {agents && <span className="hidden truncate text-xs text-text-muted md:inline">{agents}</span>}
                    <span className="shrink-0 text-xs tabular-nums text-text-secondary">{stand.cc_count} 条 CC</span>
                  </Link>
                </li>
              )
            })}
          </ul>
        )}
      </div>
      <NewStandDialog open={creating} onOpenChange={setCreating} />
    </div>
  )
}
