import { Fragment, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react"
import { Link, useNavigate, useSearch } from "@tanstack/react-router"
import { ChevronRight, Clock, FilePlus, FileText, Folder, FolderInput, FolderPlus, LibraryBig, Pencil, Plus, UserRound } from "lucide-react"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { toast } from "sonner"
import { ApiError } from "@/api/client"
import { useSaveTreeFile, useTreeDir, useTreeFile, useTreeRecent, type TreeEntry } from "@/api/stands"
import { StandAvatar } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { FullscreenRuleEditor } from "@/components/fullscreen-rule-editor"
import { errorToast } from "@/lib/error-toast"
import { cn } from "@/lib/utils"
import { GlobalBadge } from "./CcStand"
import { ConversationMemoryNav, ConversationMemoryView } from "./ConversationMemory"
import { KnowledgeActionDialog, type KnowledgeAction } from "./KnowledgeDialogs"
import { folderLabel, whenLabel } from "./knowledge"
import { ABOUT_YOU_PATH, ancestorPaths, baseName, entryLabel, isMarkdownPath, parentPath, rebasePath } from "./paths"
import type { Stand } from "./stands"
import { useStands } from "./api"
import { pageFrame, pageBody, sidebarRow, pageTitle } from "./layout"

// 知识库就是 workspace 这棵树：Stand 的目录、普通文件夹和 Markdown 文档。左边逐层浏览，首页是「最近」改过的文档；
// 选中项放在 URL 的 path 参数里（相对 workspace 根目录，"/" 是根目录），以 .md 结尾的是文档。
// 对话的记忆不在树里，单独一组「对话」（ConversationMemory.tsx）。

const documentTitle = (path: string) => entryLabel(path, baseName(path).replace(/\.md$/i, ""))

/** 路径所在的 Stand：目录最深的那个 */
function owningStand(path: string, stands: Stand[]) {
  return stands.filter(stand => stand.path === "" || path === stand.path || path.startsWith(`${stand.path}/`))
    .sort((a, b) => b.path.length - a.path.length)[0]
}

export function KnowledgePage() {
  const search = useSearch({ strict: false }) as { path?: string; conversation?: string; file?: string }
  const navigate = useNavigate()
  const recent = search.path === undefined && !search.conversation
  const path = (search.path ?? "").replace(/^\/+|\/+$/g, "")
  const [action, setAction] = useState<KnowledgeAction | null>(null)
  const open = (next: string) => void navigate({ to: "/knowledge", search: { path: next || "/" } })

  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background sm:flex-row">
      <nav aria-label="知识库目录" className="max-h-[40dvh] shrink-0 overflow-y-auto bg-surface-muted/35 px-2 pb-2 pt-3 sm:max-h-none sm:w-app-sidebar sm:pb-24">
        {/* 路由默认把不带参数的链接当成任何参数的前缀：要求参数完全一致才算当前页 */}
        <Link to="/knowledge" search={{}} activeOptions={{ exact: true, includeSearch: true }} className={sidebarRow}>
          <Clock className="size-4 shrink-0 text-text-muted" aria-hidden />最近
        </Link>
        <Link to="/knowledge" search={{ path: "/" }} className={`mb-2 ${sidebarRow}`}>
          <LibraryBig className="size-4 shrink-0 text-text-muted" aria-hidden />全部
        </Link>
        <KnowledgeTree selected={recent || search.conversation ? undefined : path} />
        <ConversationMemoryNav conversationId={search.conversation} file={search.file} />
      </nav>
      {search.conversation ? <ConversationMemoryView conversationId={search.conversation} file={search.file} />
        : recent ? <KnowledgeRecent />
        : isMarkdownPath(path) ? <KnowledgeDocumentView key={path} path={path} onAction={setAction} />
          : <KnowledgeFolderView key={path} path={path} onAction={setAction} />}
      <KnowledgeActionDialog action={action} onClose={() => setAction(null)} onCreated={open}
        onRelocated={(from, to) => {
          const next = rebasePath(path, from, to)
          if (next !== path) open(next)
        }} />
    </section>
  )
}

/** 左侧目录树：每个文件夹展开时才读它的一层；当前选中项的上层自动展开 */
function KnowledgeTree({ selected }: { selected?: string }) {
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set(ancestorPaths(selected ?? "")))
  useEffect(() => {
    setExpanded(current => {
      const missing = ancestorPaths(selected ?? "").filter(path => !current.has(path))
      return missing.length ? new Set([...current, ...missing]) : current
    })
  }, [selected])
  const toggle = useCallback((path: string) => setExpanded(current => {
    const next = new Set(current)
    if (!next.delete(path)) next.add(path)
    return next
  }), [])
  return <TreeChildren path="" selected={selected} expanded={expanded} onToggle={toggle} />
}

function EntryIcon({ entry, className = "size-4" }: { entry: Pick<TreeEntry, "kind" | "path" | "name" | "id">; className?: string }) {
  const stand = useStands().find(({ id }) => id === entry.id)
  if (entry.kind === "stand") return <StandAvatar name={stand?.name ?? entry.name} character={stand?.character} className={cn(className, "size-5")} />
  if (entry.kind === "folder") return <Folder className={cn(className, "shrink-0 text-text-muted")} aria-hidden />
  if (entry.path === ABOUT_YOU_PATH) return <UserRound className={cn(className, "shrink-0 text-text-muted")} aria-hidden />
  return <FileText className={cn(className, "shrink-0 text-text-muted")} aria-hidden />
}

const entryName = (entry: Pick<TreeEntry, "kind" | "path" | "name">) =>
  entry.kind === "file" ? documentTitle(entry.path) : entry.kind === "folder" ? folderLabel(entry.name) : entry.name

function TreeChildren({ path, selected, expanded, onToggle }: {
  path: string; selected?: string; expanded: Set<string>; onToggle: (path: string) => void
}) {
  const dir = useTreeDir(path)
  if (dir.isLoading) return <p className="px-2.5 py-1 text-xs text-text-muted">读取中…</p>
  if (dir.error) return <p className="px-2.5 py-1 text-xs text-destructive">读取失败</p>
  if (!dir.entries.length) return <p className="px-2.5 py-1 text-xs text-text-muted">还没有内容</p>
  return (
    <ul>
      {dir.entries.map(entry => {
        const isOpen = entry.kind !== "file" && expanded.has(entry.path)
        return (
          <li key={entry.path}>
            <div className="flex min-w-0 items-center">
              {entry.kind !== "file" && (
                <button type="button" aria-label={`${isOpen ? "收起" : "展开"}${entry.name}`} aria-expanded={isOpen} onClick={() => onToggle(entry.path)}
                  className="grid size-6 shrink-0 cursor-pointer place-items-center rounded text-text-muted hover:bg-surface-muted">
                  <ChevronRight className={cn("size-3.5", isOpen && "rotate-90")} aria-hidden />
                </button>
              )}
              <Link to="/knowledge" search={{ path: entry.path }} aria-current={selected === entry.path ? "page" : undefined}
                title={entry.path} className={cn(sidebarRow, "flex-1", entry.kind === "file" && "ml-6")}>
                <EntryIcon entry={entry} className="size-3.5" />
                <span className="truncate">{entryName(entry)}</span>
              </Link>
            </div>
            {isOpen && <div className="pl-3"><TreeChildren path={entry.path} selected={selected} expanded={expanded} onToggle={onToggle} /></div>}
          </li>
        )
      })}
    </ul>
  )
}

function KnowledgeRecent() {
  const recent = useTreeRecent(30)
  return (
    <section aria-labelledby="knowledge-recent" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <div className={pageBody}>
        <h1 id="knowledge-recent" className={`mb-6 ${pageTitle}`}>最近</h1>
        {recent.isLoading ? <p className="text-sm text-text-muted">读取中…</p>
          : recent.files.length === 0 ? <p className="text-sm text-text-muted">还没有文档。Stand 写下的记忆、你放进来的资料都会出现在这里。</p> : (
            <ul className="space-y-0.5">
              {recent.files.map(file => (
                <li key={file.path}>
                  <Link to="/knowledge" search={{ path: file.path }}
                    className="flex min-w-0 items-center gap-3 rounded-lg px-2 py-2.5 hover:bg-surface-muted">
                    <FileText className="size-4 shrink-0 text-text-muted" aria-hidden />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-sm font-medium">{documentTitle(file.path)}</span>
                      <span className="text-xs text-text-muted">{whenLabel(file.modified_at)}</span>
                    </span>
                    <span className="hidden shrink-0 text-xs text-text-muted sm:inline">{parentPath(file.path).split("/").map(folderLabel).join(" / ")}</span>
                  </Link>
                </li>
              ))}
            </ul>
          )}
      </div>
    </section>
  )
}

/** 在哪：从根到当前位置，每一级可点 */
function Location({ path }: { path: string }) {
  return (
    <nav aria-label="当前位置" className="flex min-w-0 flex-wrap items-center gap-1 text-xs text-text-subtle">
      <Link to="/knowledge" search={{ path: "/" }} className="hover:text-primary">全部</Link>
      {ancestorPaths(path).map(crumb => (
        <Fragment key={crumb}>
          <span aria-hidden>/</span>
          {crumb === path ? <span className="truncate">{baseName(crumb)}</span>
            : <Link to="/knowledge" search={{ path: crumb }} className="truncate hover:text-primary">{baseName(crumb)}</Link>}
        </Fragment>
      ))}
    </nav>
  )
}

/** 属于哪个 Stand：点了到它的页面 */
function StandLine({ stand }: { stand: Stand }) {
  return (
    <Link to="/stands/$standId" params={{ standId: stand.id }} className="inline-flex min-w-0 items-center gap-1.5 text-xs text-text-muted hover:text-primary">
      <StandAvatar name={stand.name} character={stand.character} className="size-5" />
      <span className="truncate">{stand.name}</span>{stand.global && <GlobalBadge />}<span aria-hidden>›</span>
    </Link>
  )
}

function RelocateButtons({ entry, onAction }: { entry: Pick<TreeEntry, "kind" | "name" | "path">; onAction: (action: KnowledgeAction) => void }) {
  return <>
    <Button type="button" variant="ghost" size="sm" onClick={() => onAction({ type: "rename", entry })}><Pencil className="size-3.5" aria-hidden />改名</Button>
    <Button type="button" variant="ghost" size="sm" onClick={() => onAction({ type: "move", entry })}><FolderInput className="size-3.5" aria-hidden />移动</Button>
  </>
}

/** 一个文件夹（或 Stand 的目录）里的一层内容，可以在这里新建 */
function KnowledgeFolderView({ path, onAction }: { path: string; onAction: (action: KnowledgeAction) => void }) {
  const dir = useTreeDir(path)
  const stands = useStands()
  const stand = stands.find(item => item.path === path)
  const missing = dir.error instanceof ApiError && dir.error.status === 404
  const title = path === "" ? "全部" : stand ? stand.name : folderLabel(baseName(path))
  return (
    <section aria-labelledby="knowledge-folder" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <div className={`space-y-4 ${pageBody}`}>
        <header className="space-y-2">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <h1 id="knowledge-folder" className={pageTitle}>{title}</h1>
            <div className="flex shrink-0 flex-wrap gap-1">
              <Button type="button" variant="ghost" size="sm" disabled={!!dir.error} onClick={() => onAction({ type: "file", parent: path })}><FilePlus className="size-3.5" aria-hidden />新建文档</Button>
              <Button type="button" variant="ghost" size="sm" disabled={!!dir.error} onClick={() => onAction({ type: "folder", parent: path })}><FolderPlus className="size-3.5" aria-hidden />新建文件夹</Button>
              <Button type="button" variant="ghost" size="sm" disabled={!!dir.error} onClick={() => onAction({ type: "stand", parent: path })}><Plus className="size-3.5" aria-hidden />新建 Stand</Button>
              {path !== "" && <RelocateButtons entry={{ kind: stand ? "stand" : "folder", name: baseName(path), path }} onAction={onAction} />}
            </div>
          </div>
          {stand && <StandLine stand={stand} />}
          {path !== "" && <Location path={path} />}
        </header>
        {dir.isLoading ? <p className="text-sm text-text-muted">读取中…</p>
          : missing ? <p className="text-sm text-text-muted">这个文件夹不存在，可能已被改名或移走。</p>
            : dir.error ? <p role="alert" className="text-sm text-destructive">读取失败：{dir.error instanceof Error ? dir.error.message : String(dir.error)}</p>
              : dir.entries.length === 0 ? <p className="text-sm text-text-muted">还没有内容</p> : (
                <ul aria-label="文件夹内容" className="space-y-0.5">
                  {dir.entries.map(entry => (
                    <li key={entry.path}>
                      <Link to="/knowledge" search={{ path: entry.path }} className="flex min-w-0 items-center gap-3 rounded-lg px-2 py-2.5 hover:bg-surface-muted">
                        <EntryIcon entry={entry} />
                        <span className="min-w-0 flex-1 truncate text-sm font-medium">{entryName(entry)}</span>
                        <span className="shrink-0 text-xs text-text-muted">{entry.kind === "stand" ? "Stand" : entry.kind === "folder" ? "文件夹" : ""}</span>
                        <ChevronRight className="size-3.5 shrink-0 text-text-muted" aria-hidden />
                      </Link>
                    </li>
                  ))}
                </ul>
              )}
      </div>
    </section>
  )
}

function KnowledgeDocumentView({ path, onAction }: { path: string; onAction: (action: KnowledgeAction) => void }) {
  const article = useRef<HTMLElement>(null)
  const file = useTreeFile(path)
  const save = useSaveTreeFile()
  const stand = owningStand(path, useStands())
  // 文件还不存在：刚定下路径的新文档，直接进编辑，第一次保存时建出来
  const missing = file.error instanceof ApiError && file.error.status === 404
  const markdown = file.data?.content ?? ""
  const title = documentTitle(path)
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState("")
  const [headings, setHeadings] = useState<{ title: string; level: number; element: HTMLHeadingElement }[]>([])
  const [active, setActive] = useState(0)
  const [outlineOpen, setOutlineOpen] = useState(false)
  if (missing && !editing) setEditing(true)

  useLayoutEffect(() => {
    // 只看正文里的小标题；不到两个时不显示大纲
    const elements = article.current?.querySelectorAll<HTMLHeadingElement>("[data-doc-body] :is(h1, h2, h3, h4, h5, h6)")
    if (!elements) return
    setHeadings(Array.from(elements, element => {
      element.tabIndex = -1
      return { title: element.textContent ?? "", level: Math.max(0, Number(element.tagName.slice(1)) - 2), element }
    }))
  }, [markdown, editing])
  const showOutline = !editing && headings.length >= 2

  const saveDraft = () => save.mutate({ path, content: draft, ifMatch: file.data?.etag }, {
    onSuccess: () => {
      setEditing(false)
      toast.success("已保存")
    },
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        errorToast("文档已被别处修改，已重新读取；你的改动还在编辑框里，请合并后再保存")
        void file.refetch()
        return
      }
      errorToast(error instanceof Error ? error.message : "保存失败")
    },
  })

  return (
    <div className={`${pageFrame} grid min-h-0 min-w-0 flex-1 grid-rows-[auto_minmax(0,1fr)] ${showOutline ? "lg:grid-cols-[minmax(0,1fr)_12rem]" : ""} lg:grid-rows-1 lg:gap-x-8`}>
      <article ref={article} aria-labelledby="knowledge-document" className="row-start-2 min-h-0 min-w-0 overflow-y-auto lg:col-start-1 lg:row-start-1">
        <div className="space-y-4 pb-36 pt-6 sm:pt-8">
          <header className="space-y-2">
            <div className="flex items-start justify-between gap-3">
              <h1 id="knowledge-document" className={pageTitle}>{title}</h1>
              {editing ? (
                <div className="flex shrink-0 gap-1">
                  {!missing && <Button type="button" variant="ghost" size="sm" onClick={() => setEditing(false)}>取消</Button>}
                  <Button type="button" size="sm" disabled={save.isPending} onClick={saveDraft}>保存</Button>
                </div>
              ) : (
                <div className="flex shrink-0 flex-wrap justify-end gap-1">
                  {path !== ABOUT_YOU_PATH && <RelocateButtons entry={{ kind: "file", name: baseName(path), path }} onAction={onAction} />}
                  <Button type="button" variant="ghost" size="sm" disabled={file.isLoading || !!file.error}
                    onClick={() => { setDraft(markdown); setEditing(true) }}>
                    <Pencil className="size-3.5" aria-hidden />编辑
                  </Button>
                </div>
              )}
            </div>
            {path === ABOUT_YOU_PATH ? <p className="text-xs text-text-muted">所有 Stand 共用</p> : stand && <StandLine stand={stand} />}
            <Location path={path} />
          </header>
          {editing ? (
            <FullscreenRuleEditor key={path} label={title} ariaLabel={`编辑${title}`} value={draft} onChange={setDraft} rows={14} />
          ) : file.isLoading ? (
            <p className="text-sm text-text-muted">读取中…</p>
          ) : file.error ? (
            <p role="alert" className="text-sm text-destructive">读取失败：{file.error instanceof Error ? file.error.message : String(file.error)}</p>
          ) : markdown.trim() ? (
            <div data-doc-body className="prose prose-sm break-words text-text-secondary dark:prose-invert [&_table]:block [&_table]:overflow-x-auto">
              <Markdown remarkPlugins={[remarkGfm]}>{markdown}</Markdown>
            </div>
          ) : <p className="text-sm text-text-muted">还没写</p>}
        </div>
      </article>
      {showOutline && (
        <aside className="row-start-1 min-w-0 pt-3 lg:col-start-2 lg:overflow-y-auto lg:pb-24 lg:pt-8">
          <h2 className="mb-3 hidden text-xs font-semibold lg:block">本页大纲</h2>
          <button type="button" aria-expanded={outlineOpen} aria-controls="knowledge-outline"
            onClick={() => setOutlineOpen((open) => !open)}
            className="inline-flex items-center gap-1.5 rounded py-1 text-sm text-text-muted hover:text-primary lg:hidden">
            <ChevronRight className={`size-3.5 ${outlineOpen ? "rotate-90" : ""}`} aria-hidden />本页大纲
          </button>
          <nav id="knowledge-outline" aria-label="本页大纲" className={outlineOpen ? "block" : "hidden lg:block"}>
            <ol className="space-y-0.5 pb-2">
              {headings.map(({ title: heading, level, element }, index) => (
                <li key={index} style={{ paddingInlineStart: `${Math.min(level, 3) * 0.65}rem` }}>
                  <button type="button" aria-current={active === index ? "location" : undefined}
                    onClick={() => {
                      element.scrollIntoView({ block: "start" })
                      element.focus({ preventScroll: true })
                      setActive(index)
                      setOutlineOpen(false)
                    }}
                    className="block w-full cursor-pointer rounded-md px-1.5 py-1 text-left text-xs leading-5 text-text-muted hover:text-primary aria-[current=location]:font-medium aria-[current=location]:text-primary">
                    {heading}
                  </button>
                </li>
              ))}
            </ol>
          </nav>
        </aside>
      )}
    </div>
  )
}
