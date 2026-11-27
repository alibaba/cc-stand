import { ChevronDown, PanelRightOpen } from "lucide-react"
import type { MissionRecord } from "@/types/api"

export function MissionContextBar({ record, count, hasMore, loading, error, onList, onOpen }: {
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
    <div className="flex min-h-10 shrink-0 items-center gap-3 border-b border-border bg-surface px-4 py-2" aria-label="对话事项上下文">
      <button type="button" onClick={onList} aria-label="切换关联事项" className="flex shrink-0 items-center gap-1.5 rounded text-xs text-violet-600 hover:text-violet-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-violet-400 dark:text-violet-400">
        <span className="h-1.5 w-1.5 rounded-full bg-violet-500" aria-hidden />
        关联事项
        {count > 0 && <span className="font-mono text-[10px] text-text-muted">{count}{hasMore ? "+" : ""}</span>}
        <ChevronDown className="h-3 w-3" aria-hidden />
      </button>
      {record ? (
        <button type="button" onClick={() => onOpen(record.id)} aria-label={`查看事项：${record.goal}`} className="group flex min-w-0 flex-1 items-center gap-3 text-left">
          <span className="min-w-0 flex-1">
            <span className="block truncate text-xs font-medium text-text-primary">{record.goal}</span>
            <span className="mt-0.5 block truncate text-[11px] text-text-muted" title={record.progress}>
              {record.archived_at ? "已归档 · " : ""}{record.progress || "尚未记录进展"}
            </span>
          </span>
          <PanelRightOpen className="h-3.5 w-3.5 shrink-0 text-text-muted group-hover:text-violet-500" aria-hidden />
        </button>
      ) : (
        <button type="button" onClick={onList} className="min-w-0 flex-1 truncate text-left text-xs text-text-muted">
          {error ? "事项加载失败，点击重试" : loading ? "加载事项…" : "选择要查看的事项"}
        </button>
      )}
    </div>
  )
}
