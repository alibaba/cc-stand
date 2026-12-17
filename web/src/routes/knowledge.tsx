import * as React from "react"
import { Link, useNavigate, useSearch } from "@tanstack/react-router"
import { BookOpen, ChevronRight, FolderInput, Pencil } from "lucide-react"
import { ROOT_STAND_ID, useStands, type TreeEntry } from "@/api/stands"
import { FolderView } from "@/components/knowledge/folder-view"
import { KnowledgeActionDialog, type KnowledgeAction } from "@/components/knowledge/knowledge-dialogs"
import { EntryIcon, KnowledgeTree } from "@/components/knowledge/knowledge-tree"
import {
  ABOUT_YOU_PATH,
  ancestorPaths,
  baseName,
  entryLabel,
  isMarkdownPath,
  rebasePath,
} from "@/components/knowledge/paths"
import { MarkdownFileEditor } from "@/components/stand/markdown-file-editor"
import { Button } from "@/components/ui/button"

// 知识库就是 workspace 树：左边逐层浏览，右边看选中的目录或 Markdown 文件。
// 选中项放在 URL 的 path 参数里（相对 workspace 根目录，根为空），以 .md 结尾的是文件。

export function KnowledgePage() {
  const search = useSearch({ from: "/knowledge" })
  const navigate = useNavigate({ from: "/knowledge" })
  const path = (search.path ?? "").replace(/^\/+|\/+$/g, "")
  const isFile = isMarkdownPath(path)
  const { stands } = useStands()
  const stand = isFile ? undefined : stands.find((s) => s.path === path)
  const [action, setAction] = React.useState<KnowledgeAction | null>(null)

  const open = (next: string) => void navigate({ search: next ? { path: next } : {} })

  const current: Pick<TreeEntry, "kind" | "name" | "path"> = {
    kind: isFile ? "file" : stand ? "stand" : "folder",
    name: baseName(path),
    path,
  }
  const canRelocate = path !== "" && path !== ABOUT_YOU_PATH

  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden md:flex-row">
      <aside className="max-h-[40dvh] shrink-0 overflow-y-auto border-b border-border bg-surface-muted/40 p-2 md:max-h-none md:w-72 md:border-b-0 md:border-r">
        <KnowledgeTree selected={path} />
      </aside>
      <div className="min-h-0 min-w-0 flex-1 overflow-y-auto p-4 md:p-6">
        <div className="mx-auto max-w-4xl space-y-4">
          <header className="space-y-2">
            <Breadcrumb path={path} />
            <div className="flex flex-wrap items-center gap-2">
              <h1 className="flex min-w-0 items-center gap-2 text-xl font-semibold text-text-primary">
                {path ? <EntryIcon entry={current} className="h-5 w-5" /> : <BookOpen className="h-5 w-5" aria-hidden />}
                <span className="truncate">{path ? entryLabel(path, current.name) : "知识库"}</span>
              </h1>
              {stand && (
                <Link
                  to="/stands/$standId"
                  params={{ standId: stand.id }}
                  className="rounded-full bg-surface-muted px-2 py-0.5 text-xs text-text-secondary hover:text-primary"
                >
                  {stand.id === ROOT_STAND_ID ? "根 Stand" : "Stand"} · 打开 ›
                </Link>
              )}
              {canRelocate && (
                <div className="ml-auto flex items-center gap-1">
                  <Button size="sm" variant="ghost" onClick={() => setAction({ type: "rename", entry: current })}>
                    <Pencil className="h-3.5 w-3.5" aria-hidden />改名
                  </Button>
                  <Button size="sm" variant="ghost" onClick={() => setAction({ type: "move", entry: current })}>
                    <FolderInput className="h-3.5 w-3.5" aria-hidden />移动
                  </Button>
                </div>
              )}
            </div>
            {path === "" && (
              <p className="text-xs text-text-muted">workspace 的全部资料：Stand、普通目录和 Markdown 文件。根目录的 USER.md 就是「关于你」。</p>
            )}
          </header>
          {isFile ? (
            <MarkdownFileEditor
              key={path}
              path={path}
              emptyHint={path === ABOUT_YOU_PATH ? "还没有写关于你的内容" : "还没有内容，点「新建」或「编辑」开始写"}
            />
          ) : (
            <FolderView key={path} path={path} onAction={setAction} />
          )}
        </div>
      </div>
      <KnowledgeActionDialog
        action={action}
        onClose={() => setAction(null)}
        onCreated={open}
        onRelocated={(from, to) => {
          const next = rebasePath(path, from, to)
          if (next !== path) open(next)
        }}
      />
    </section>
  )
}

function Breadcrumb({ path }: { path: string }) {
  const crumbs = ancestorPaths(path)
  return (
    <nav aria-label="当前位置" className="flex min-w-0 flex-wrap items-center gap-1 text-xs text-text-muted">
      <Link to="/knowledge" search={{}} className="hover:text-primary">根</Link>
      {crumbs.map((crumb) => (
        <React.Fragment key={crumb}>
          <ChevronRight className="h-3 w-3 shrink-0" aria-hidden />
          {crumb === path ? (
            <span className="truncate text-text-secondary" aria-current="page">{entryLabel(crumb, baseName(crumb))}</span>
          ) : (
            <Link to="/knowledge" search={{ path: crumb }} className="truncate hover:text-primary">{baseName(crumb)}</Link>
          )}
        </React.Fragment>
      ))}
    </nav>
  )
}
