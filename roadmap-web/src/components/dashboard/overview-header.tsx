import type { ReactNode } from "react"
import { roadmapFrame, roadmapTitle } from "@/demo/roadmap/session-triggers/layout"

export function OverviewHeader({ count, action, roadmap = false }: { count: number; action?: ReactNode; roadmap?: boolean }) {
  return (
    <div className="shrink-0 bg-surface">
      <div className={`flex items-center gap-2 ${roadmap ? `${roadmapFrame} pb-3 pt-6 sm:pt-8` : "mx-auto max-w-6xl px-4 py-4 sm:px-6"}`}>
        <h1 className={roadmapTitle}>待处理</h1>
        <span className="text-sm tabular-nums text-text-muted">{count}</span>
        {action && <div className="ml-auto">{action}</div>}
      </div>
    </div>
  )
}
