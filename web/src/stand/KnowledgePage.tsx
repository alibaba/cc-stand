import { Fragment, useCallback, useEffect, useRef, useState } from "react"
import { Link, useNavigate, useSearch } from "@tanstack/react-router"
import { ChevronRight, FilePlus, FileText, History, Import } from "lucide-react"
import { ApiError } from "@/api/client"
import { useTreeDir, useTreeFile, useTreeRecent, type TreeFile } from "@/api/stands"
import { StandAvatar } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { MenuButton } from "@/components/ui/menu"
import { cn } from "@/lib/utils"
import { GlobalBadge } from "./CcStand"
import { KnowledgeActionDialog, type KnowledgeAction } from "./KnowledgeDialogs"
import { KnowledgeHistoryDialog } from "./KnowledgeHistoryDialog"
import { KnowledgeTree, documentTitle, entryName, EntryIcon, foldersFirst, useEntryMenu, type TreeActions, type TreeEdit } from "./KnowledgeTree"
import type { Heading } from "./livePreview"
import { MarkdownEditor, type MarkdownEditorHandle } from "./MarkdownEditor"
import { useStandLauncherControl } from "./StandLauncher"
import { folderLabel, whenLabel } from "./knowledge"
import { ABOUT_YOU_PATH, ancestorPaths, baseName, isMarkdownPath, parentPath, rebasePath } from "./paths"
import { useAutosave, type SaveStatus } from "./useAutosave"
import type { Stand } from "./stands"
import { useStands } from "./api"
import { pageFrame, pageBody, pageTitle } from "./layout"

// 知识库就是 workspace 这棵树：Stand 的目录、普通文件夹和 Markdown 文档。左边管文件（新建、改名、移动、删除），
// 右边看和写；首页是「最近」改过的文档。选中项放在 URL 的 path 参数里（相对 workspace 根目录，"/" 是根目录），
// 以 .md 结尾的是文档。

/** 路径所在的 Stand：目录最深的那个 */
function owningStand(path: string, stands: Stand[]) {
  return stands.filter(stand => stand.path === "" || path === stand.path || path.startsWith(`${stand.path}/`))
    .sort((a, b) => b.path.length - a.path.length)[0]
}

const launcherShown = "cc-stand-knowledge-launcher"

/** 每次打开应用后第一次进知识库时，把右下角的全局 Stand 亮出来：告诉人可以直接让它整理。窄屏会盖住正文，不弹 */
function useIntroduceLauncher() {
  const show = useStandLauncherControl(state => state.openForStand)
  useEffect(() => {
    if (window.innerWidth < 1024 || sessionStorage.getItem(launcherShown)) return
    sessionStorage.setItem(launcherShown, "1")
    show(undefined, true)
  }, [show])
}

export function KnowledgePage() {
  const search = useSearch({ strict: false }) as { path?: string }
  const navigate = useNavigate()
  const recent = search.path === undefined
  const path = (search.path ?? "").replace(/^\/+|\/+$/g, "")
  const here = isMarkdownPath(path) ? parentPath(path) : path
  const [action, setAction] = useState<KnowledgeAction | null>(null)
  const [edit, setEdit] = useState<TreeEdit | null>(null)
  // 刚新建的文档打开就能写。用 ref：路由更新可能先于 state 生效，那时新页面已经按「不是新建」挂上了
  const fresh = useRef<string>(undefined)
  const finishEdit = useCallback(() => setEdit(null), [])
  useIntroduceLauncher()

  const open = (next: string, isFresh = false) => {
    fresh.current = isFresh ? next : undefined
    void navigate({ to: "/knowledge", search: { path: next || "/" } })
  }
  const relocated = (from: string, to: string) => {
    const next = rebasePath(path, from, to)
    if (next !== path) open(next)
  }
  const actions: TreeActions = {
    edit: setEdit, dialog: setAction, open, relocated,
    // 删掉的正开着，或开着的在它里面：回到上一层
    removed: (gone) => { if (path === gone || path.startsWith(`${gone}/`)) open(parentPath(gone)) },
  }
  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background sm:flex-row">
      <KnowledgeTree selected={recent ? undefined : path} here={here} edit={edit} onEditDone={finishEdit} actions={actions} />
      {recent ? <KnowledgeRecent />
        : isMarkdownPath(path) ? <KnowledgeDocumentView key={path} path={path} fresh={fresh.current === path} actions={actions} />
          : <KnowledgeFolderView key={path} path={path} actions={actions} />}
      <KnowledgeActionDialog action={action} onClose={() => setAction(null)} onCreated={open} onRelocated={relocated} />
    </section>
  )
}

const listRow = "flex min-w-0 items-center gap-3 rounded-lg px-3 py-2.5 hover:bg-surface-muted"

function KnowledgeRecent() {
  const recent = useTreeRecent(30)
  return (
    <section aria-labelledby="knowledge-recent" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <div className={pageBody}>
        <h1 id="knowledge-recent" className={`mb-4 px-3 ${pageTitle}`}>最近</h1>
        {recent.isLoading ? <p className="px-3 text-sm text-text-muted">读取中…</p>
          : recent.files.length === 0 ? <p className="px-3 text-sm text-text-muted">还没有文档。Stand 写下的记忆、你放进来的资料都会出现在这里。</p> : (
            <ul>
              {recent.files.map(file => (
                <li key={file.path}>
                  <Link to="/knowledge" search={{ path: file.path }} className={listRow}>
                    <FileText className="size-4 shrink-0 text-text-muted" aria-hidden />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-sm font-medium">{documentTitle(file.path)}</span>
                      <span className="block truncate text-xs text-text-muted">{parentPath(file.path).split("/").map(folderLabel).join(" / ")}</span>
                    </span>
                    <span className="shrink-0 text-xs tabular-nums text-text-muted">{whenLabel(file.modified_at)}</span>
                  </Link>
                </li>
              ))}
            </ul>
          )}
      </div>
    </section>
  )
}

/** 在哪、属于哪个 Stand：从根到上一层每一级可点。当前这一级是下面的标题，标题不是它时用 current 写在最后 */
function Location({ path, stand, current }: { path: string; stand?: Stand; current?: string }) {
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-xs text-text-muted">
      <nav aria-label="当前位置" className="flex min-w-0 flex-wrap items-center gap-1">
        <Link to="/knowledge" search={{ path: "/" }} className="hover:text-primary">全部</Link>
        {ancestorPaths(parentPath(path)).map(crumb => (
          <Fragment key={crumb}>
            <span aria-hidden className="text-text-subtle">/</span>
            <Link to="/knowledge" search={{ path: crumb }} className="truncate hover:text-primary">{folderLabel(baseName(crumb))}</Link>
          </Fragment>
        ))}
        {current && <><span aria-hidden className="text-text-subtle">/</span><span aria-hidden className="truncate text-text-secondary">{current}</span></>}
      </nav>
      {stand && (
        <Link to="/stands/$standId" params={{ standId: stand.id }} className="inline-flex min-w-0 items-center gap-1 hover:text-primary">
          <StandAvatar name={stand.name} character={stand.character} className="size-4" />
          <span className="truncate">{stand.name}</span>{stand.global && <GlobalBadge />}
        </Link>
      )}
    </div>
  )
}

/** 一个文件夹（或 Stand 的目录）里的一层内容 */
function KnowledgeFolderView({ path, actions }: { path: string; actions: TreeActions }) {
  const dir = useTreeDir(path)
  const stands = useStands()
  const stand = stands.find(item => item.path === path)
  const menuOf = useEntryMenu(actions)
  const missing = dir.error instanceof ApiError && dir.error.status === 404
  const title = path === "" ? "全部" : stand ? stand.name : folderLabel(baseName(path))
  return (
    <section aria-labelledby="knowledge-folder" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <div className={pageBody}>
        <header className="mb-4 space-y-1.5 px-3">
          {path !== "" && <Location path={path} stand={stand ?? owningStand(path, stands)} />}
          <div className="flex items-center justify-between gap-3">
            <h1 id="knowledge-folder" className={cn("truncate", pageTitle)}>{title}</h1>
            {!dir.error && <MenuButton label="这个文件夹的更多操作" items={menuOf({ kind: stand || path === "" ? "stand" : "folder", name: baseName(path), path, id: stand?.id })} />}
          </div>
        </header>
        {dir.isLoading ? <p className="px-3 text-sm text-text-muted">读取中…</p>
          : missing ? <p className="px-3 text-sm text-text-muted">这个文件夹不存在，可能已被改名或移走。</p>
            : dir.error ? <p role="alert" className="px-3 text-sm text-destructive">读取失败：{dir.error instanceof Error ? dir.error.message : String(dir.error)}</p>
              : dir.entries.length === 0 ? (
                <div className="px-3">
                  <p className="mb-3 text-sm text-text-muted">还没有内容</p>
                  <div className="flex gap-2">
                    <Button type="button" variant="secondary" size="sm" onClick={() => actions.edit({ type: "file", parent: path })}><FilePlus className="size-3.5" aria-hidden />写一篇</Button>
                    <Button type="button" variant="secondary" size="sm" onClick={() => actions.dialog({ type: "import", parent: path })}><Import className="size-3.5" aria-hidden />从文件夹导入</Button>
                  </div>
                </div>
              ) : (
                <ul aria-label="文件夹内容">
                  {foldersFirst(dir.entries).map(entry => (
                    <li key={entry.path}>
                      <Link to="/knowledge" search={{ path: entry.path }} className={listRow}>
                        <EntryIcon entry={entry} />
                        <span className="min-w-0 flex-1 truncate text-sm font-medium">{entryName(entry)}</span>
                        {entry.modified_at ? <span className="shrink-0 text-xs tabular-nums text-text-muted">{whenLabel(entry.modified_at)}</span>
                          : entry.kind !== "file" && <ChevronRight className="size-3.5 shrink-0 text-text-subtle" aria-hidden />}
                      </Link>
                    </li>
                  ))}
                </ul>
              )}
      </div>
    </section>
  )
}

const documentHeading = "mt-2 break-words text-2xl font-semibold leading-9 text-text-primary"

function KnowledgeDocumentView({ path, fresh, actions }: { path: string; fresh: boolean; actions: TreeActions }) {
  const file = useTreeFile(path)
  // 文件还不存在：从链接来的新文档，写下内容时建出来。读到过又没了的是刚被改名、移走或删掉，不能当成新文档
  const notFound = file.error instanceof ApiError && file.error.status === 404
  if (notFound ? !file.data : file.data) return <KnowledgeDocument path={path} file={file.data} autoFocus={fresh || !file.data} actions={actions} />
  return (
    <div className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <article aria-labelledby="knowledge-document" className={cn(pageFrame, "pt-5 sm:pt-6")}>
        <Location path={path} />
        <h1 id="knowledge-document" className={cn("mb-5", documentHeading)}>{documentTitle(path)}</h1>
        {file.isLoading ? <p className="text-sm text-text-muted">读取中…</p>
          : notFound ? <p className="text-sm text-text-muted">这份文档不在这里了，可能已被改名、移走或删除。</p>
            : <p role="alert" className="text-sm text-destructive">读取失败：{file.error instanceof Error ? file.error.message : String(file.error)}</p>}
      </article>
    </div>
  )
}

/** 正文自己以大标题开头 */
const startsWithTitle = (markdown: string) => /^\s*# +\S/.test(markdown)

function SaveState({ status, onRetry }: { status: SaveStatus; onRetry: () => void }) {
  return (
    <span role="status" className="mr-1 text-xs text-text-muted">
      {status.state === "saving" ? "保存中…"
        : status.state === "saved" ? (status.warning ? <span title={status.warning}>已保存，没有记下版本</span> : "已保存")
          : status.state === "failed" && (
            <span className="text-destructive">没有保存：{status.reason} <button type="button" onClick={onRetry} className="cursor-pointer underline">再试一次</button></span>
          )}
    </span>
  )
}

/** 一份文档：看和改是同一个页面，改动自动保存 */
function KnowledgeDocument({ path, file, autoFocus, actions }: { path: string; file?: TreeFile; autoFocus: boolean; actions: TreeActions }) {
  const editor = useRef<MarkdownEditorHandle>(null)
  const stand = owningStand(path, useStands())
  const menuOf = useEntryMenu(actions)
  // 工作指南写到一半就存，Stand 会照着半句话做事：等离开编辑框再存
  const { text, status, change, flush, resolve, accept } = useAutosave(path, file, baseName(path) !== "AGENTS.md")
  const title = documentTitle(path)
  const [headings, setHeadings] = useState<Heading[]>([])
  const [active, setActive] = useState(0)
  const [outlineOpen, setOutlineOpen] = useState(false)
  const [historyOpen, setHistoryOpen] = useState(false)
  // 正文有大标题时就用它，文件名放到上面的路径里。写的时候不变，免得页面跳
  const [titled, setTitled] = useState(() => startsWithTitle(text))
  const editing = useRef(false)
  useEffect(() => { if (!editing.current) setTitled(startsWithTitle(text)) }, [text])

  // 大纲不列当标题用的那一个；不到两个小标题时不显示
  const outline = titled && headings[0]?.level === 1 ? headings.slice(1) : headings
  const showOutline = outline.length >= 2
  const topLevel = Math.min(...outline.map(({ level }) => level))

  return (
    <div className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <div className={cn(pageFrame, "grid", showOutline && "lg:grid-cols-[minmax(0,1fr)_12rem] lg:gap-x-8")}>
        <article aria-labelledby="knowledge-document" className="row-start-2 min-w-0 lg:col-start-1 lg:row-start-1">
          <div className="pb-36 pt-5 sm:pt-6">
            <header className="mb-5">
              <div className="flex min-h-8 items-center justify-between gap-3">
                {path === ABOUT_YOU_PATH ? <p className="text-xs text-text-muted">所有 Stand 共用</p> : <Location path={path} stand={stand} current={titled ? title : undefined} />}
                <div className="flex shrink-0 items-center gap-1">
                  <SaveState status={status} onRetry={flush} />
                  {path !== ABOUT_YOU_PATH && !file?.unversioned && <Button type="button" variant="ghost" size="sm" disabled={!file} onClick={() => setHistoryOpen(true)}><History className="size-3.5" aria-hidden />历史</Button>}
                  {file && <MenuButton label="这份文档的更多操作" items={menuOf({ kind: "file", name: baseName(path), path })} />}
                </div>
              </div>
              <h1 id="knowledge-document" className={titled ? "sr-only" : documentHeading}>{title}</h1>
              {status.state === "conflict" && (
                <div role="alert" className="mt-3 flex flex-wrap items-center gap-2 rounded-lg bg-warning-soft px-3 py-2 text-sm">
                  <span className="mr-auto">这份文档刚被别处改过，你的改动还没有保存。</span>
                  <Button type="button" variant="ghost" size="sm" onClick={() => resolve(false)}>用别处的</Button>
                  <Button type="button" variant="secondary" size="sm" onClick={() => resolve(true)}>保留我的</Button>
                </div>
              )}
            </header>
            <div onFocus={() => { editing.current = true }}>
              <MarkdownEditor handle={editor} value={text} onChange={change} onSave={flush} onHeadings={setHeadings} autoFocus={autoFocus} ariaLabel={`${title}的正文`}
                onBlur={() => { editing.current = false; setTitled(startsWithTitle(text)); flush() }} />
            </div>
          </div>
          {historyOpen && file && <KnowledgeHistoryDialog path={path} current={file} onRestored={accept} onClose={() => setHistoryOpen(false)} />}
        </article>
        {showOutline && (
          <aside className="row-start-1 min-w-0 pt-3 lg:sticky lg:top-0 lg:col-start-2 lg:max-h-[calc(100dvh-3rem)] lg:self-start lg:overflow-y-auto lg:pb-24 lg:pt-8">
            <h2 className="mb-2 hidden px-1.5 text-xs font-medium text-text-muted lg:block">本页大纲</h2>
            <button type="button" aria-expanded={outlineOpen} aria-controls="knowledge-outline"
              onClick={() => setOutlineOpen((open) => !open)}
              className="inline-flex items-center gap-1.5 rounded py-1 text-sm text-text-muted hover:text-primary lg:hidden">
              <ChevronRight className={`size-3.5 ${outlineOpen ? "rotate-90" : ""}`} aria-hidden />本页大纲
            </button>
            <nav id="knowledge-outline" aria-label="本页大纲" className={outlineOpen ? "block" : "hidden lg:block"}>
              <ol className="space-y-0.5 pb-2">
                {outline.map((heading, index) => (
                  <li key={index} style={{ paddingInlineStart: `${Math.min(heading.level - topLevel, 3) * 0.65}rem` }}>
                    <button type="button" aria-current={active === index ? "location" : undefined}
                      onClick={() => {
                        editor.current?.goTo(heading)
                        setActive(index)
                        setOutlineOpen(false)
                      }}
                      className="block w-full cursor-pointer rounded-md px-1.5 py-1 text-left text-xs leading-5 text-text-muted hover:text-primary aria-[current=location]:font-medium aria-[current=location]:text-primary">
                      {heading.title}
                    </button>
                  </li>
                ))}
              </ol>
            </nav>
          </aside>
        )}
      </div>
    </div>
  )
}
