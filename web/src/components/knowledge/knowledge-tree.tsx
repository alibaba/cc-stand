import * as React from "react"
import { Link } from "@tanstack/react-router"
import { ChevronRight, FileText, Folder, FolderOpen, ExternalLink, UserRound, Box } from "lucide-react"
import { useTreeDir, type TreeEntry } from "@/api/stands"
import { cn } from "@/lib/utils"
import { ABOUT_YOU_PATH, ancestorPaths, entryLabel } from "./paths"

const rowClass =
  "flex min-w-0 flex-1 items-center gap-1.5 rounded-md px-1.5 py-1 text-sm text-text-secondary hover:bg-surface-muted hover:text-text-primary"
const activeClass = "bg-surface-muted font-medium text-text-primary"

export function EntryIcon({ entry, open = false, className }: { entry: Pick<TreeEntry, "kind" | "path">; open?: boolean; className?: string }) {
  const cls = cn("h-4 w-4 shrink-0", className)
  if (entry.kind === "stand") return <Box className={cn(cls, "text-primary")} aria-label="Stand" />
  if (entry.kind === "folder") return open ? <FolderOpen className={cn(cls, "text-text-muted")} aria-hidden /> : <Folder className={cn(cls, "text-text-muted")} aria-hidden />
  if (entry.path === ABOUT_YOU_PATH) return <UserRound className={cn(cls, "text-text-muted")} aria-hidden />
  return <FileText className={cn(cls, "text-text-muted")} aria-hidden />
}

/**
 * 左侧目录树：每个目录展开时才读它的一层；当前选中项的祖先自动展开。
 */
export function KnowledgeTree({ selected }: { selected: string }) {
  const [expanded, setExpanded] = React.useState<Set<string>>(() => new Set(ancestorPaths(selected)))

  React.useEffect(() => {
    setExpanded((prev) => {
      const missing = ancestorPaths(selected).filter((p) => !prev.has(p))
      return missing.length ? new Set([...prev, ...missing]) : prev
    })
  }, [selected])

  const toggle = React.useCallback((path: string) => {
    setExpanded((prev) => {
      const next = new Set(prev)
      if (next.has(path)) next.delete(path)
      else next.add(path)
      return next
    })
  }, [])

  return (
    <nav aria-label="知识库目录" className="space-y-1">
      <Link
        to="/knowledge"
        search={{ path: ABOUT_YOU_PATH }}
        aria-current={selected === ABOUT_YOU_PATH ? "page" : undefined}
        className={cn(rowClass, "pl-2", selected === ABOUT_YOU_PATH && activeClass)}
      >
        <UserRound className="h-4 w-4 shrink-0 text-text-muted" aria-hidden />关于你
      </Link>
      <Link
        to="/knowledge"
        search={{}}
        aria-current={selected === "" ? "page" : undefined}
        className={cn(rowClass, "pl-2", selected === "" && activeClass)}
      >
        <Box className="h-4 w-4 shrink-0 text-primary" aria-hidden />根
      </Link>
      <TreeChildren path="" depth={1} selected={selected} expanded={expanded} onToggle={toggle} />
    </nav>
  )
}

function TreeChildren({
  path,
  depth,
  selected,
  expanded,
  onToggle,
}: {
  path: string
  depth: number
  selected: string
  expanded: Set<string>
  onToggle: (path: string) => void
}) {
  const dir = useTreeDir(path)
  const indent = { paddingLeft: depth * 12 }
  if (dir.isLoading) return <p className="py-1 text-xs text-text-muted" style={indent}>读取中…</p>
  if (dir.error) {
    return (
      <p className="py-1 text-xs text-destructive" style={indent}>
        读取失败：{dir.error instanceof Error ? dir.error.message : String(dir.error)}
      </p>
    )
  }
  // 根目录的 USER.md 已在顶部作为「关于你」
  const entries = path ? dir.entries : dir.entries.filter((entry) => entry.path !== ABOUT_YOU_PATH)
  if (!entries.length) return <p className="py-1 text-xs text-text-muted" style={indent}>空目录</p>
  return (
    <ul role="group">
      {entries.map((entry) => (
        <TreeNode key={entry.path} entry={entry} depth={depth} selected={selected} expanded={expanded} onToggle={onToggle} />
      ))}
    </ul>
  )
}

function TreeNode({
  entry,
  depth,
  selected,
  expanded,
  onToggle,
}: {
  entry: TreeEntry
  depth: number
  selected: string
  expanded: Set<string>
  onToggle: (path: string) => void
}) {
  const isDir = entry.kind !== "file"
  const open = isDir && expanded.has(entry.path)
  const active = selected === entry.path
  const label = entryLabel(entry.path, entry.name)
  return (
    <li>
      <div className="group flex items-center gap-0.5" style={{ paddingLeft: (depth - 1) * 12 }}>
        {isDir ? (
          <button
            type="button"
            aria-label={`${open ? "收起" : "展开"} ${label}`}
            aria-expanded={open}
            onClick={() => onToggle(entry.path)}
            className="grid h-5 w-5 shrink-0 cursor-pointer place-items-center rounded text-text-muted hover:bg-surface-muted"
          >
            <ChevronRight className={cn("h-3.5 w-3.5 transition-transform", open && "rotate-90")} aria-hidden />
          </button>
        ) : (
          <span className="w-5 shrink-0" />
        )}
        <Link
          to="/knowledge"
          search={{ path: entry.path }}
          aria-current={active ? "page" : undefined}
          title={entry.path}
          className={cn(rowClass, active && activeClass)}
        >
          <EntryIcon entry={entry} open={open} />
          <span className="truncate">{label}</span>
        </Link>
        {entry.kind === "stand" && entry.id && (
          <Link
            to="/stands/$standId"
            params={{ standId: entry.id }}
            aria-label={`打开 Stand ${entry.name}`}
            title="打开 Stand"
            className="grid h-6 w-6 shrink-0 place-items-center rounded text-text-muted opacity-0 hover:bg-surface-muted hover:text-primary focus-visible:opacity-100 group-hover:opacity-100"
          >
            <ExternalLink className="h-3.5 w-3.5" aria-hidden />
          </Link>
        )}
      </div>
      {open && <TreeChildren path={entry.path} depth={depth + 1} selected={selected} expanded={expanded} onToggle={onToggle} />}
    </li>
  )
}
