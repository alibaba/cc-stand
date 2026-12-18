import { ChevronDown, ChevronRight, ListTodo } from "lucide-react"
import { cn } from "@/lib/utils"
import { roadmapFrame } from "@/demo/roadmap/session-triggers/layout"
import type { MissionRecord } from "@/types/api"

export function MissionContextBar({ record, count, hasMore, loading, error, onList, onOpen, roadmap = false }: {
  roadmap?: boolean
  record?: MissionRecord
  count: number
  hasMore?: boolean
  loading?: boolean
  error?: boolean
  onList: () => void
  onOpen: (id: string) => void
}) {
  if (!record && count === 0 && !error) return null

  return (
    <div className={cn("shrink-0 bg-surface", !roadmap && "border-b border-border")} aria-label="对话事项上下文">
      <div className={cn("flex min-h-10 items-center gap-3 py-2", roadmap ? roadmapFrame : "px-4")}>
      <button type="button" onClick={onList} aria-label="切换关联事项" className="flex min-h-8 shrink-0 items-center gap-1.5 rounded-md text-xs text-text-muted hover:text-primary focus-visible:outline-2 focus-visible:outline-primary">
        <ListTodo className="size-4" aria-hidden />
        关联事项
        {count > 0 && <span className="tabular-nums text-xs text-text-muted">{count}{hasMore ? "+" : ""}</span>}
        <ChevronDown className="h-3 w-3" aria-hidden />
      </button>
      {record ? (
        <button type="button" onClick={() => onOpen(record.id)} aria-label={`查看事项：${record.goal}`} className="group flex min-w-0 flex-1 items-center gap-3 rounded-md px-2 py-1 text-left hover:bg-surface-muted">
          <span className="min-w-0 flex-1">
            <span className="block truncate text-sm font-medium text-text-primary">{record.goal}</span>
            <span className="mt-0.5 block truncate text-xs text-text-muted" title={record.progress}>
              {record.archived_at ? "已归档 · " : ""}{record.progress || "尚未记录进展"}
            </span>
          </span>
          <ChevronRight className="size-4 shrink-0 text-text-muted group-hover:text-primary" aria-hidden />
        </button>
      ) : (
        <button type="button" onClick={onList} className="min-w-0 flex-1 truncate text-left text-xs text-text-muted">
          {error ? "事项加载失败，点击重试" : loading ? "加载事项…" : "选择要查看的事项"}
        </button>
      )}
      </div>
    </div>
  )
}
