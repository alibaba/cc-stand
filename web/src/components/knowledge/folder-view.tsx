import { Link } from "@tanstack/react-router"
import { FilePlus, FolderInput, FolderOpen, FolderPlus, Loader2, Pencil, Plus } from "lucide-react"
import { ApiError } from "@/api/client"
import { useTreeDir, type TreeEntry } from "@/api/stands"
import { Button } from "@/components/ui/button"
import { EmptyState } from "@/components/ui/empty-state"
import type { KnowledgeAction } from "./knowledge-dialogs"
import { EntryIcon } from "./knowledge-tree"
import { ABOUT_YOU_PATH, entryLabel } from "./paths"

const kindLabel: Record<TreeEntry["kind"], string> = { stand: "Stand", folder: "目录", file: "文件" }

/** 右侧：一个目录（或 Stand）的一层内容，带新建和逐项改名、移动 */
export function FolderView({ path, onAction }: { path: string; onAction: (action: KnowledgeAction) => void }) {
  const dir = useTreeDir(path)
  const missing = dir.error instanceof ApiError && dir.error.status === 404

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-1.5">
        <Button size="sm" variant="secondary" onClick={() => onAction({ type: "folder", parent: path })} disabled={!!dir.error}>
          <FolderPlus className="h-3.5 w-3.5" aria-hidden />新建目录
        </Button>
        <Button size="sm" variant="secondary" onClick={() => onAction({ type: "file", parent: path })} disabled={!!dir.error}>
          <FilePlus className="h-3.5 w-3.5" aria-hidden />新建文件
        </Button>
        <Button size="sm" variant="secondary" onClick={() => onAction({ type: "stand", parent: path })} disabled={!!dir.error}>
          <Plus className="h-3.5 w-3.5" aria-hidden />新建 Stand
        </Button>
      </div>
      {dir.isLoading ? (
        <p className="flex items-center gap-2 text-sm text-text-muted"><Loader2 className="h-4 w-4 animate-spin" aria-hidden />读取中…</p>
      ) : missing ? (
        <EmptyState icon={FolderOpen} title="目录不存在" description="可能已被改名、移动或删除，从左侧重新选择。" />
      ) : dir.error ? (
        <p role="alert" className="rounded-md border border-border p-3 text-sm text-destructive">
          读取失败：{dir.error instanceof Error ? dir.error.message : String(dir.error)}
        </p>
      ) : dir.entries.length === 0 ? (
        <EmptyState icon={FolderOpen} title="这个目录还是空的" description="可以新建目录、文件或 Stand。" className="rounded-lg border border-dashed border-border" />
      ) : (
        <ul aria-label="目录内容" className="divide-y divide-border rounded-lg border border-border bg-surface">
          {dir.entries.map((entry) => (
            <li key={entry.path} className="flex items-center gap-2 px-3 py-2">
              <Link to="/knowledge" search={{ path: entry.path }} className="flex min-w-0 flex-1 items-center gap-2 text-sm text-text-primary hover:text-primary">
                <EntryIcon entry={entry} />
                <span className="truncate">{entryLabel(entry.path, entry.name)}</span>
              </Link>
              <span className="shrink-0 text-xs text-text-muted">{kindLabel[entry.kind]}</span>
              {entry.kind === "stand" && entry.id && (
                <Link to="/stands/$standId" params={{ standId: entry.id }} className="shrink-0 text-xs text-text-muted hover:text-primary">打开 Stand ›</Link>
              )}
              {entry.path !== ABOUT_YOU_PATH && <>
              <Button size="icon" variant="ghost" className="h-7 w-7" aria-label={`改名 ${entry.name}`} title="改名" onClick={() => onAction({ type: "rename", entry })}>
                <Pencil className="h-3.5 w-3.5" aria-hidden />
              </Button>
              <Button size="icon" variant="ghost" className="h-7 w-7" aria-label={`移动 ${entry.name}`} title="移动" onClick={() => onAction({ type: "move", entry })}>
                <FolderInput className="h-3.5 w-3.5" aria-hidden />
              </Button>
              </>}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
