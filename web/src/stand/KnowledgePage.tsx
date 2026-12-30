import { createContext, Fragment, useCallback, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { ResizeHandle, SidebarWidthHandle } from "@/components/sidebar/resize-handle"
import { Link, useNavigate, useSearch } from "@tanstack/react-router"
import { Activity, ChevronRight, CopyX, FilePlus, FileText, Folder, FolderPlus, History, Import, ListTree, PanelRightClose, Pencil, Plus, UserRound, X } from "lucide-react"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { toast } from "sonner"
import { ApiError, api } from "@/api/client"
import { standKeys, useMoveTreeNode, useRemoveKnowledge, useRenameTreeNode, useSaveTreeFile, useTreeDir, useTreeFile, useTreeRecent, useUnremoveKnowledge, type TreeEntry, type TreeFile } from "@/api/stands"
import { StandAvatar } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { errorToast } from "@/lib/error-toast"
import { isIMEComposing } from "@/lib/ime"
import { cn } from "@/lib/utils"
import { usePaneEditor } from "@/workspace/editing"
import { GlobalBadge } from "./CcStand"
import { KnowledgeActionDialog, type KnowledgeAction } from "./KnowledgeDialogs"
import { KnowledgeHistoryDialog } from "./KnowledgeHistoryDialog"
import { folderLabel, whenLabel } from "./knowledge"
import { ABOUT_YOU_PATH, ancestorPaths, baseName, changedToast, entryLabel, isMarkdownPath, parentPath, rebasePath, treeErrorToast, withMarkdownExt } from "./paths"
import type { Stand } from "./stands"
import { useKnowledgeTreeView, useOpenDocs, useOutlineDock } from "./stands"
import { KnowledgeEditor, type KnowledgeEditorHandle } from "./KnowledgeEditor"
import { useStands } from "./api"

// 知识库就是 workspace 这棵树：Stand 的目录、普通文件夹和 Markdown 文档。左边逐层浏览，首页是「动态」：最近改过的文档；
// 选中项放在 URL 的 path 参数里（相对 workspace 根目录，"/" 是根目录），以 .md 结尾的是文档。

const documentTitle = (path: string) => entryLabel(path, baseName(path).replace(/\.md$/i, ""))

export function KnowledgePage() {
  const search = useSearch({ strict: false }) as { path?: string }
  const navigate = useNavigate()
  const recent = search.path === undefined
  const path = (search.path ?? "").replace(/^\/+|\/+$/g, "")
  const [action, setAction] = useState<KnowledgeAction | null>(null)
  const remove = useRemoveKnowledge()
  const unremove = useUnremoveKnowledge()
  const open = (next: string) => void navigate({ to: "/knowledge", search: { path: next || "/" } })
  // 重命名（点标题）、拖动移动之后，当前看的东西跟着换到新路径
  const relocated = (from: string, to: string) => {
    useOpenDocs.getState().rebase(from, to)
    const next = rebasePath(path, from, to)
    if (next !== path) open(next)
  }
  const removeEntry = async (entry: Pick<TreeEntry, "kind" | "name" | "path">) => {
    try {
      const res = await remove.mutateAsync(entry.path)
      useOpenDocs.getState().removePrefix(entry.path)
      if (!recent && (path === entry.path || path.startsWith(`${entry.path}/`))) open(parentPath(entry.path))
      const undo = async () => {
        try {
          const restored = await unremove.mutateAsync(res.trash_id)
          changedToast("已撤销删除", restored)
          open(restored.path)
        } catch (error) {
          treeErrorToast("撤销", error)
        }
      }
      if (res.version_recorded === false) errorToast(`已删除「${entryName(entry)}」，但没有记下版本：${res.commit_error}`)
      toast.success(`已删除「${entryName(entry)}」`, { duration: 10_000, action: { label: "撤销", onClick: () => void undo() } })
    } catch (error) {
      if (error instanceof ApiError && error.status === 400) errorToast("里面有 Stand 或它在用的文件，不能在这里删除")
      else treeErrorToast("删除", error)
    }
  }
  const treeCollapsed = useKnowledgeTreeView((state) => state.collapsed)
  const setTreeCollapsed = useKnowledgeTreeView((state) => state.setCollapsed)
  // 打开的文件记进「已打开」
  const addOpen = useOpenDocs((state) => state.add)
  useEffect(() => { if (!recent && isMarkdownPath(path)) addOpen(path) }, [recent, path, addOpen])

  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background sm:flex-row">
      <nav aria-label="知识库目录" className="flex max-h-[40dvh] shrink-0 flex-col bg-surface-muted/35 px-2 pt-3 sm:max-h-none sm:w-app-sidebar">
        {/* 路由默认把不带参数的链接当成任何参数的前缀：要求参数完全一致才算当前页 */}
        {/* 和下面的条目一样整行高亮 */}
        <Link to="/knowledge" search={{}} activeOptions={{ exact: true, includeSearch: true }}
          className="-mx-2 mb-1 flex min-h-8 items-center gap-2 px-4 text-sm text-text-secondary hover:bg-surface-muted aria-[current=page]:bg-primary-soft aria-[current=page]:font-medium aria-[current=page]:text-text-primary">
          <Activity className="size-4 shrink-0 text-text-muted" aria-hidden />动态
        </Link>
        {/* 像 VS Code 资源管理器：「已打开」和「全部」是两个带标题的分区，中间一条分隔线 */}
        <OpenEditors current={recent ? undefined : path} onOpen={open} />
        <div className="-mx-2 flex min-h-0 flex-1 flex-col border-t border-border/70">
          {/* 目录树的标题就是「全部」：点名字看整个知识库，右边新建，建在当前选中的文件夹里 */}
          <div className="px-2">
            <SectionHeader label="全部" collapsed={treeCollapsed} onToggle={() => setTreeCollapsed(!treeCollapsed)}
              actions={<NewButtons parent={recent ? "" : isMarkdownPath(path) ? parentPath(path) : path} onAction={setAction} />}>
              <Link to="/knowledge" search={{ path: "/" }} className="hover:text-text-primary aria-[current=page]:text-text-primary">全部</Link>
            </SectionHeader>
          </div>
          {!treeCollapsed && <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-2 sm:pb-24">
            <KnowledgeTree selected={recent ? undefined : path} onRelocated={relocated} onAction={setAction} onDelete={(entry) => void removeEntry(entry)} />
          </div>}
        </div>
      </nav>
      {/* 左侧栏宽度拖动条，和对话页共用一个宽度 */}
      <div className="relative hidden w-0 shrink-0 sm:block"><SidebarWidthHandle /></div>
      {recent ? <KnowledgeRecent />
        : isMarkdownPath(path) ? <KnowledgeDocumentView key={path} path={path} onAction={setAction} onRelocated={relocated} />
          : <KnowledgeFolderView key={path} path={path} onAction={setAction} onRelocated={relocated} />}
      <KnowledgeActionDialog action={action} onClose={() => setAction(null)} onCreated={open} onRelocated={relocated} />
    </section>
  )
}

/** 左侧目录树：每个文件夹展开时才读它的一层；当前选中项的上层自动展开 */
function KnowledgeTree({ selected, onRelocated, onAction, onDelete }: {
  selected?: string; onRelocated: (from: string, to: string) => void
  onAction: (action: KnowledgeAction) => void
  onDelete: (entry: Pick<TreeEntry, "kind" | "name" | "path">) => void
}) {
  // 展开了哪些文件夹记在窗口里：切到别的 tab 再回来，树还是原样
  const stored = useKnowledgeTreeView((state) => state.expanded)
  const setStored = useKnowledgeTreeView((state) => state.setExpanded)
  const expanded = useMemo(() => new Set(stored), [stored])
  // 只在换到另一项时展开它的上层；之后手动收起上层不会被立刻又展开
  useEffect(() => {
    const current = new Set(useKnowledgeTreeView.getState().expanded)
    const missing = ancestorPaths(selected ?? "").filter(path => !current.has(path))
    if (missing.length) setStored([...current, ...missing])
  }, [selected, setStored])
  const toggle = useCallback((path: string) => {
    const next = new Set(useKnowledgeTreeView.getState().expanded)
    if (!next.delete(path)) next.add(path)
    setStored([...next])
  }, [setStored])
  const move = useMoveTreeNode()
  // 和 VS Code 一样把文件、文件夹拖到另一个文件夹（或 Stand）上就移过去；多选了就一起移。
  // 放到自己、自己里面或原处的跳过
  const drop = useCallback(async (froms: string[], to: string) => {
    const moving = froms.filter(from => from && from !== to && parentPath(from) !== to && !to.startsWith(`${from}/`)
      && !froms.some(other => other !== from && from.startsWith(`${other}/`)))
    let moved = 0
    let lastReceipt
    for (const from of moving) {
      try {
        const res = await move.mutateAsync({ path: from, new_parent: to })
        lastReceipt = res
        onRelocated(from, res.path)
        moved++
      } catch (error) {
        errorToast(`移动 ${baseName(from)} 失败：${error instanceof Error ? error.message : String(error)}`)
      }
    }
    if (moved) changedToast(`已移到${to ? folderLabel(baseName(to)) : "全部"}${moved > 1 ? `（${moved} 项）` : ""}`, lastReceipt)
    setPicked([])
  }, [move, onRelocated])

  // 多选：Cmd/Ctrl 点选加减，Shift 从上次点的那项连选到这项（按树上看得到的顺序），Esc 取消
  const [picked, setPicked] = useState<string[]>([])
  const anchor = useRef<string | undefined>(selected)
  const root = useRef<HTMLDivElement>(null)
  const pick = useCallback((path: string, event: React.MouseEvent) => {
    const multi = event.metaKey || event.ctrlKey
    if (!multi && !event.shiftKey) {
      setPicked([])
      anchor.current = path
      return false
    }
    event.preventDefault()
    if (event.shiftKey) {
      const order = Array.from(root.current?.querySelectorAll<HTMLElement>("[data-tree-path]") ?? [], el => el.dataset.treePath!)
      const from = order.indexOf(anchor.current ?? path)
      const to = order.indexOf(path)
      const range = from < 0 ? [path] : order.slice(Math.min(from, to), Math.max(from, to) + 1)
      setPicked(current => multi ? [...new Set([...current, ...range])] : range)
      return true
    }
    setPicked(current => {
      const base = current.length ? current : selected && selected !== path ? [selected] : []
      return base.includes(path) ? base.filter(item => item !== path) : [...base, path]
    })
    anchor.current = path
    return true
  }, [selected])
  // 右键菜单：点在哪一项上就对那一项，点在空白处就对整个知识库
  const [menu, setMenu] = useState<{ x: number; y: number; entry: Pick<TreeEntry, "kind" | "name" | "path"> } | null>(null)
  const openMenu = useCallback((event: React.MouseEvent, entry: Pick<TreeEntry, "kind" | "name" | "path">) => {
    event.preventDefault()
    event.stopPropagation()
    setMenu({ x: event.clientX, y: event.clientY, entry })
  }, [])
  const [renaming, setRenaming] = useState<string>()
  const selection = useMemo(() => ({ picked: new Set(picked), pick, openMenu, renaming, setRenaming, onRelocated }),
    [picked, pick, openMenu, renaming, onRelocated])
  return (
    <TreeSelection.Provider value={selection}>
      <div ref={root} className="min-h-24" onKeyDown={(event) => { if (event.key === "Escape") setPicked([]) }}
        onContextMenu={(event) => openMenu(event, { kind: "folder", name: "", path: "" })}>
        <TreeChildren path="" selected={selected} expanded={expanded} onToggle={toggle} onDrop={drop} />
      </div>
      {menu && <TreeMenu {...menu} onAction={onAction} onRename={setRenaming} onDelete={onDelete} onClose={() => setMenu(null)} />}
    </TreeSelection.Provider>
  )
}

/** 目录里「已打开」「全部」两个分区的标题：同一个高度、同一种样式，左边折叠箭头和名字，右边是这个分区的操作（悬停时出现） */
function SectionHeader({ label, collapsed, onToggle, children, actions }: {
  label: string; collapsed: boolean; onToggle: () => void; children?: React.ReactNode; actions?: React.ReactNode
}) {
  return (
    <div className="group/section flex h-8 shrink-0 items-center gap-1 pl-1 pr-1">
      <button type="button" aria-expanded={!collapsed} aria-label={`${collapsed ? "展开" : "收起"}${label}`} onClick={onToggle}
        className="grid size-5 shrink-0 place-items-center text-text-subtle hover:text-text-primary">
        <ChevronRight className={cn("size-3 transition-transform", !collapsed && "rotate-90")} aria-hidden />
      </button>
      <div className="flex min-w-0 flex-1 items-center gap-1.5 text-xs font-medium text-text-subtle">{children ?? label}</div>
      {actions && <div className="flex shrink-0 items-center opacity-60 group-hover/section:opacity-100 focus-within:opacity-100">{actions}</div>}
    </div>
  )
}

/** 「已打开」：本窗口打开过的文件，像 VS Code 的「打开的编辑器」；可折叠，单个关掉，或全部关掉 */
function OpenEditors({ current, onOpen }: { current?: string; onOpen: (path: string) => void }) {
  const { paths, collapsed, close, closeAll, setCollapsed, height, setHeight } = useOpenDocs()
  const list = useRef<HTMLUListElement>(null)
  const closeOne = (path: string) => {
    close(path)
    if (path !== current) return
    // 关掉的是正在看的：跳到旁边一个，都关了就回到它所在的文件夹
    const rest = paths.filter(item => item !== path)
    const index = paths.indexOf(path)
    onOpen(rest[Math.min(index, rest.length - 1)] ?? parentPath(path))
  }
  return (
    // 常驻：没有打开的文件时也留着标题，位置不变
    <section aria-label="已打开" className="-mx-2 flex min-h-0 shrink-0 flex-col border-t border-border/70 px-2">
      <SectionHeader label="已打开" collapsed={collapsed} onToggle={() => setCollapsed(!collapsed)}
        actions={paths.length > 0 && (
          <button type="button" title="全部关闭" aria-label="全部关闭" onClick={() => { closeAll(); if (current && isMarkdownPath(current)) onOpen(parentPath(current)) }}
            className="grid size-6 place-items-center rounded text-text-muted hover:bg-surface-muted hover:text-text-primary">
            <CopyX className="size-3.5" aria-hidden />
          </button>
        )}>
        已打开{paths.length > 0 && <span className="tabular-nums">{paths.length}</span>}
      </SectionHeader>
      {!collapsed && !paths.length && <p className="px-7 pb-2 text-xs text-text-subtle">没有打开的文件</p>}
      {!collapsed && paths.length > 0 && <ul ref={list} style={height ? { height } : undefined}
        className={cn("-mx-2 min-h-0 overflow-y-auto px-2", !height && "max-h-[30dvh]")}>
        {paths.map(path => (
          <li key={path} className={cn("group/doc -mx-2 flex min-h-8 items-center pr-2", current === path ? "bg-primary-soft" : "hover:bg-surface-muted")}>
            <Link to="/knowledge" search={{ path }} aria-current={current === path ? "page" : undefined} title={path}
              onAuxClick={(event) => { if (event.button === 1) { event.preventDefault(); closeOne(path) } }}
              className="flex min-h-8 min-w-0 flex-1 items-center gap-2 pl-7 text-sm text-text-secondary outline-none aria-[current=page]:font-medium aria-[current=page]:text-text-primary">
              <FileText className="size-3.5 shrink-0 text-text-muted" aria-hidden />
              <span className="truncate">{documentTitle(path)}</span>
              <span className="truncate text-[11px] text-text-subtle">{parentPath(path) ? folderLabel(baseName(parentPath(path))) : ""}</span>
            </Link>
            <button type="button" title="关闭" aria-label={`关闭${documentTitle(path)}`} onClick={() => closeOne(path)}
              className={cn("rounded p-0.5 text-text-muted hover:text-text-primary group-hover/doc:opacity-100 focus-visible:opacity-100",
                current === path ? "opacity-100" : "opacity-0")}>
              <X className="size-3.5" aria-hidden />
            </button>
          </li>
        ))}
      </ul>}
      {/* 「已打开」和目录树之间的分割线：上下拖，双击还原 */}
      {!collapsed && paths.length > 0 && <ResizeHandle orientation="horizontal" label="调整已打开的高度" className="-mb-1 h-2 shrink-0 px-1"
        onResize={(delta) => setHeight(Math.max(32, Math.min(window.innerHeight * 0.7, (height ?? list.current?.offsetHeight ?? 0) + delta)))}
        onReset={() => setHeight(null)} />}
    </section>
  )
}

/** 新建文件、文件夹、Stand 与导入文档小图标 */
function NewButtons({ parent, onAction }: { parent: string; onAction: (action: KnowledgeAction) => void }) {
  const where = parent ? `在 ${folderLabel(baseName(parent))} 里` : ""
  const icon = "grid size-6 shrink-0 place-items-center rounded text-text-muted hover:bg-surface-muted hover:text-text-primary"
  return (
    <div className="flex shrink-0 items-center">
      <button type="button" className={icon} title={`${where}新建文件`} aria-label="新建文件" onClick={() => onAction({ type: "file", parent })}><FilePlus className="size-3.5" aria-hidden /></button>
      <button type="button" className={icon} title={`${where}新建文件夹`} aria-label="新建文件夹" onClick={() => onAction({ type: "folder", parent })}><FolderPlus className="size-3.5" aria-hidden /></button>
      <button type="button" className={icon} title={`${where}新建 Stand`} aria-label="新建 Stand" onClick={() => onAction({ type: "stand", parent })}><Plus className="size-3.5" aria-hidden /></button>
      <button type="button" className={icon} title={`${where}导入文档`} aria-label="导入文档" onClick={() => onAction({ type: "import", parent })}><Import className="size-3.5" aria-hidden /></button>
    </div>
  )
}

/** 目录树的右键菜单 */
function TreeMenu({ x, y, entry, onAction, onRename, onDelete, onClose }: {
  x: number; y: number; entry: Pick<TreeEntry, "kind" | "name" | "path">
  onAction: (action: KnowledgeAction) => void
  onRename: (path: string) => void
  onDelete: (entry: Pick<TreeEntry, "kind" | "name" | "path">) => void
  onClose: () => void
}) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    ref.current?.querySelector<HTMLButtonElement>("button")?.focus()
    const close = (event: Event) => { if (!ref.current?.contains(event.target as Node)) onClose() }
    window.addEventListener("pointerdown", close, true)
    window.addEventListener("scroll", onClose, true)
    window.addEventListener("blur", onClose)
    return () => {
      window.removeEventListener("pointerdown", close, true)
      window.removeEventListener("scroll", onClose, true)
      window.removeEventListener("blur", onClose)
    }
  }, [onClose])
  const reveal = async () => {
    onClose()
    try { await api.post("/api/tree/reveal", { path: entry.path }) } catch (error) { errorToast(error instanceof Error ? error.message : "打不开") }
  }
  const openInApp = async () => {
    onClose()
    try { await api.post("/api/knowledge/open", { path: entry.path, reveal: false }) } catch (error) { errorToast(error instanceof Error ? error.message : "打不开") }
  }
  const folder = entry.kind !== "file"
  const fixed = entry.path === "" || entry.path === ABOUT_YOU_PATH
  const items: ({ label: string; destructive?: boolean; run: () => void } | "-")[] = [
    ...(folder ? [
      { label: "新建文件", run: () => onAction({ type: "file", parent: entry.path }) },
      { label: "新建文件夹", run: () => onAction({ type: "folder", parent: entry.path }) },
      { label: "新建 Stand", run: () => onAction({ type: "stand", parent: entry.path }) },
      { label: "导入文档…", run: () => onAction({ type: "import", parent: entry.path }) },
      "-" as const,
    ] : []),
    ...(!folder ? [{ label: "用本地应用打开", run: () => void openInApp() }] : []),
    { label: "在访达中显示", run: () => void reveal() },
    { label: "复制路径", run: () => { void navigator.clipboard?.writeText(entry.path || "/"); toast.success("已复制路径") } },
    ...(fixed ? [] : [
      "-" as const,
      { label: "重命名", run: () => onRename(entry.path) },
      { label: "移动到…", run: () => onAction({ type: "move", entry }) },
      ...(entry.kind === "stand" ? [] : ["-" as const, { label: "删除", destructive: true, run: () => onDelete(entry) }]),
    ]),
  ]
  return (
    <div ref={ref} role="menu" aria-label="目录操作"
      style={{ left: Math.min(x, window.innerWidth - 200), top: Math.min(y, window.innerHeight - items.length * 32 - 16) }}
      onKeyDown={(event) => {
        if (event.key === "Escape") { event.preventDefault(); onClose(); return }
        if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return
        event.preventDefault()
        const buttons = Array.from(ref.current?.querySelectorAll<HTMLButtonElement>("button") ?? [])
        const index = buttons.indexOf(document.activeElement as HTMLButtonElement)
        buttons[(index + (event.key === "ArrowDown" ? 1 : buttons.length - 1)) % buttons.length]?.focus()
      }}
      className="fixed z-50 min-w-44 rounded-lg bg-surface p-1 shadow-lg ring-1 ring-border/50">
      {items.map((item, index) => item === "-" ? <div key={index} role="separator" className="my-1 h-px bg-border/60" /> : (
        <button key={item.label} type="button" role="menuitem" onClick={() => { onClose(); item.run() }}
          className={cn("block w-full rounded-md px-3 py-1.5 text-left text-sm outline-none hover:bg-surface-muted focus:bg-surface-muted",
            item.destructive ? "text-destructive" : "text-text-secondary")}>
          {item.label}
        </button>
      ))}
    </div>
  )
}

const TreeSelection = createContext<{
  picked: Set<string>
  pick: (path: string, event: React.MouseEvent) => boolean
  openMenu: (event: React.MouseEvent, entry: Pick<TreeEntry, "kind" | "name" | "path">) => void
  /** 正在目录上就地重命名的那一项 */
  renaming?: string
  setRenaming: (path?: string) => void
  onRelocated: (from: string, to: string) => void
}>({ picked: new Set(), pick: () => false, openMenu: () => {}, setRenaming: () => {}, onRelocated: () => {} })

const DRAG_TYPE = "application/x-cc-stand-tree-path"



function EntryIcon({ entry, className = "size-4" }: { entry: Pick<TreeEntry, "kind" | "path" | "name" | "id">; className?: string }) {
  const stand = useStands().find(({ id }) => id === entry.id)
  if (entry.kind === "stand") return <StandAvatar name={stand?.name ?? entry.name} character={stand?.character} className={cn(className, "size-5")} />
  if (entry.kind === "folder") return <Folder className={cn(className, "shrink-0 text-text-muted")} aria-hidden />
  if (entry.path === ABOUT_YOU_PATH) return <UserRound className={cn(className, "shrink-0 text-text-muted")} aria-hidden />
  return <FileText className={cn(className, "shrink-0 text-text-muted")} aria-hidden />
}

const entryName = (entry: Pick<TreeEntry, "kind" | "path" | "name">) =>
  entry.kind === "file" ? documentTitle(entry.path) : entry.kind === "folder" ? folderLabel(entry.name) : entry.name

type TreeDrop = (froms: string[], to: string) => void

function TreeChildren({ path, selected, expanded, onToggle, onDrop, depth = 0 }: {
  path: string; selected?: string; expanded: Set<string>; onToggle: (path: string) => void; onDrop: TreeDrop; depth?: number
}) {
  const dir = useTreeDir(path)
  if (dir.isLoading) return <p className="px-2.5 py-1 text-xs text-text-muted">读取中…</p>
  if (dir.error) return <p className="px-2.5 py-1 text-xs text-destructive">读取失败</p>
  // 和 VS Code 一样：文件夹展开后发现是空的，就不再显示箭头、也不能再展开；只有最外层空着时说一句
  if (!dir.entries.length) return path ? null : <p className="px-2.5 py-1 text-xs text-text-muted">还没有内容</p>
  return (
    <ul>
      {dir.entries.map(entry => <TreeRow key={entry.path} entry={entry} selected={selected} expanded={expanded} onToggle={onToggle} onDrop={onDrop} depth={depth} />)}
    </ul>
  )
}

function TreeRow({ entry, selected, expanded, onToggle, onDrop, depth }: {
  entry: TreeEntry; selected?: string; expanded: Set<string>; onToggle: (path: string) => void; onDrop: TreeDrop; depth: number
}) {
  const [over, setOver] = useState(false)
  const { picked, pick, openMenu, renaming, setRenaming, onRelocated } = useContext(TreeSelection)
  const isPicked = picked.has(entry.path)
  const folder = entry.kind !== "file"
  // 没展开过不去读；读过一次（展开过）就知道是不是空的
  const children = useTreeDir(entry.path, false)
  const empty = entry.kind !== "file" && children.isSuccess && children.entries.length === 0
  const isOpen = entry.kind !== "file" && !empty && expanded.has(entry.path)
  return (
    <li>
      {/* 和 VS Code 一样整行高亮：一条铺满侧栏宽，层级只用左边距表示 */}
      <div style={{ paddingLeft: `${0.25 + depth * 0.75}rem` }}
        className={cn("-mx-2 flex min-h-8 min-w-0 items-center pr-2", renaming !== entry.path && "focus-within:ring-1 focus-within:ring-inset focus-within:ring-primary/40",
          selected === entry.path ? "bg-primary-soft text-text-primary" : isPicked ? "bg-primary-soft/50" : "hover:bg-surface-muted",
          over && "bg-primary-soft ring-1 ring-inset ring-primary/40")}>
        {entry.kind !== "file" && !empty && (
          <button type="button" aria-label={`${isOpen ? "收起" : "展开"}${entry.name}`} aria-expanded={isOpen} onClick={() => onToggle(entry.path)}
            className="grid size-6 shrink-0 cursor-pointer place-items-center text-text-muted outline-none hover:text-text-primary">
            <ChevronRight className={cn("size-3.5", isOpen && "rotate-90")} aria-hidden />
          </button>
        )}
        {renaming === entry.path ? <TreeRenameInput entry={entry} onDone={() => setRenaming(undefined)} onRelocated={onRelocated} /> : (
        <Link to="/knowledge" search={{ path: entry.path }} aria-current={selected === entry.path ? "page" : undefined}
          title={entry.path} data-tree-path={entry.path} aria-selected={isPicked || undefined}
          className={cn("flex min-h-8 min-w-0 flex-1 items-center gap-2 pl-1 text-sm text-text-secondary outline-none aria-[current=page]:font-medium aria-[current=page]:text-text-primary", (entry.kind === "file" || empty) && "ml-6")}
          onClick={(event) => { if (pick(entry.path, event)) event.preventDefault() }}
          onContextMenu={(event) => openMenu(event, entry)}
          onKeyDown={(event) => {
            // F2 重命名（和 VS Code、Windows 一样；Mac 上回车在这里是打开，不占用）
            if (event.key === "F2" && entry.path !== ABOUT_YOU_PATH) { event.preventDefault(); setRenaming(entry.path) }
          }}
          draggable={entry.path !== ABOUT_YOU_PATH}
          onDragStart={(event) => {
            // 拖的是多选里的一项就整组一起拖
            const paths = isPicked ? [...picked].filter(path => path !== ABOUT_YOU_PATH) : [entry.path]
            event.dataTransfer.setData(DRAG_TYPE, JSON.stringify(paths))
            event.dataTransfer.effectAllowed = "move"
          }}
          onDragOver={folder ? (event) => {
            if (!event.dataTransfer.types.includes(DRAG_TYPE)) return
            event.preventDefault()
            event.dataTransfer.dropEffect = "move"
            setOver(true)
          } : undefined}
          onDragLeave={folder ? () => setOver(false) : undefined}
          onDrop={folder ? (event) => {
            event.preventDefault()
            setOver(false)
            const raw = event.dataTransfer.getData(DRAG_TYPE)
            onDrop(raw.startsWith("[") ? JSON.parse(raw) as string[] : [raw], entry.path)
          } : undefined}>
          <EntryIcon entry={entry} className="size-3.5" />
          <span className="truncate">{entryName(entry)}</span>
        </Link>
        )}
      </div>
      {isOpen && <TreeChildren path={entry.path} selected={selected} expanded={expanded} onToggle={onToggle} onDrop={onDrop} depth={depth + 1} />}
    </li>
  )
}

/** 目录上就地重命名：回车或离开保存，Esc 放弃；文件不带 .md 编辑 */
function TreeRenameInput({ entry, onDone, onRelocated }: {
  entry: TreeEntry; onDone: () => void; onRelocated: (from: string, to: string) => void
}) {
  const rename = useRenameTreeNode()
  const file = entry.kind === "file"
  const original = file ? entry.name.replace(/\.md$/i, "") : entry.name
  const [value, setValue] = useState(original)
  const done = useRef(false)
  const commit = () => {
    if (done.current) return
    done.current = true
    const next = value.trim()
    if (!next || next === original) return onDone()
    rename.mutate({ path: entry.path, new_name: file ? withMarkdownExt(next) : next }, {
      onSuccess: (res) => { changedToast("已重命名", res); onRelocated(entry.path, res.path); onDone() },
      onError: (error) => { errorToast(`重命名失败：${error instanceof Error ? error.message : String(error)}`); onDone() },
    })
  }
  return (
    <span className={cn("flex min-h-8 min-w-0 flex-1 items-center gap-2 pl-1", file && "ml-6")}>
      <EntryIcon entry={entry} className="size-3.5" />
      <input autoFocus aria-label={file ? "文件名" : "名称"} value={value} disabled={rename.isPending}
        onChange={(event) => setValue(event.target.value)} onFocus={(event) => event.target.select()} onBlur={commit}
        onKeyDown={(event) => {
          if (isIMEComposing(event)) return
          if (event.key === "Enter") { event.preventDefault(); commit() }
          if (event.key === "Escape") { event.preventDefault(); done.current = true; onDone() }
        }}
        className="min-w-0 flex-1 rounded-sm bg-background px-1 text-sm outline-none ring-1 ring-primary/60" />
    </span>
  )
}

function KnowledgeRecent() {
  const recent = useTreeRecent(30)
  return (
    <section aria-labelledby="knowledge-recent" className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <KnowledgeBar><span className="text-xs text-text-muted">动态</span></KnowledgeBar>
      <div className={`${knowledgeGutter} pb-16 pt-2`}>
        <h1 id="knowledge-recent" className="sr-only">动态</h1>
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
// 当前位置：像 VS Code 编辑器顶上的路径。第一段是它归属的 Stand（目录最深的那个，点了去 Stand），
// 后面是 Stand 目录下的各层文件夹，一段一段点
function Location({ path, onRelocated }: { path: string; onRelocated?: (from: string, to: string) => void }) {
  const stands = useStands()
  const owner = owningStand(path, stands)
  const crumbs = ancestorPaths(path).filter(crumb => !owner || crumb.length > owner.path.length)
  return (
    <nav aria-label="当前位置" className="flex min-w-0 flex-wrap items-center gap-1 text-xs text-text-muted">
      {owner && (
        <Link to="/stands/$standId" params={{ standId: owner.id }} className="inline-flex min-w-0 items-center gap-1 hover:text-primary">
          <StandAvatar name={owner.name} character={owner.character} className="size-4" />
          <span className="truncate">{owner.name}</span>{owner.global && <GlobalBadge />}
        </Link>
      )}
      {crumbs.map((crumb, index) => (
        <Fragment key={crumb}>
          {(owner || index > 0) && <ChevronRight className="size-3 shrink-0 text-text-subtle" aria-hidden />}
          {crumb === path && onRelocated && path !== ABOUT_YOU_PATH ? <RenameCrumb path={path} onRelocated={onRelocated} />
            : crumb === path ? <span className="truncate text-text-secondary">{isMarkdownPath(crumb) ? baseName(crumb) : folderLabel(baseName(crumb))}</span>
            : <Link to="/knowledge" search={{ path: crumb }} className="truncate hover:text-primary">{folderLabel(baseName(crumb))}</Link>}
        </Fragment>
      ))}
    </nav>
  )
}

/** 知识库每一页顶上的同一条：左边是路径（或页名），右边是这一页的操作。文件夹、文档、动态都放在同一个位置，切换时不跳 */
function KnowledgeBar({ children, actions, compact }: { children: React.ReactNode; actions?: React.ReactNode; compact?: boolean }) {
  return (
    <div className="sticky top-0 z-10 bg-background/95 backdrop-blur">
      <div className={(compact ? "px-3" : knowledgeGutter) + " flex min-h-11 items-center justify-between gap-3"}>
        {children}
        {actions}
      </div>
    </div>
  )
}

/** 知识库内容区的左右边距：顶上那条和正文对齐用同一个 */
const knowledgeGutter = "w-full px-6 sm:px-10"

/** 路径所在的 Stand：目录最深的那个 */
function owningStand(path: string, stands: Stand[]) {
  return stands.filter(stand => stand.path === "" || path === stand.path || path.startsWith(`${stand.path}/`))
    .sort((a, b) => b.path.length - a.path.length)[0]
}

/** 标题就是名字：点一下直接改，回车或离开保存，Esc 放弃（文档不带 .md 显示，存的时候补上） */
/** 就地重命名：回车或离开保存，Esc 放弃（文档不带 .md 编辑，存的时候补上） */
function useInlineRename(path: string, kind: TreeEntry["kind"], onRelocated: (from: string, to: string) => void) {
  const rename = useRenameTreeNode()
  const [value, setValue] = useState<string | null>(null)
  const done = useRef(false)
  const name = baseName(path)
  const editableName = kind === "file" ? name.replace(/\.md$/i, "") : name
  const commit = () => {
    if (done.current) return
    done.current = true
    const next = value?.trim()
    setValue(null)
    if (!next || next === editableName) return
    rename.mutate({ path, new_name: kind === "file" ? withMarkdownExt(next) : next }, {
      onSuccess: (res) => {
        changedToast("已重命名", res)
        onRelocated(path, res.path)
      },
      onError: (error) => errorToast(`重命名失败：${error instanceof Error ? error.message : String(error)}`),
    })
  }
  const input = (className: string) => value === null ? null : (
    <input autoFocus aria-label={kind === "file" ? "文件名" : "名称"} value={value} disabled={rename.isPending}
      onChange={(event) => setValue(event.target.value)} onBlur={commit} onFocus={(event) => event.target.select()}
      onKeyDown={(event) => {
        if (isIMEComposing(event)) return
        if (event.key === "Enter") { event.preventDefault(); commit() }
        if (event.key === "Escape") { done.current = true; setValue(null) }
      }}
      className={cn("min-w-0 rounded bg-surface-muted px-1 outline-none ring-1 ring-primary/40", className)} />
  )
  return { start: () => { done.current = false; setValue(editableName) }, input }
}

/** 路径最后一段就是文件名：点它就地重命名 */
function RenameCrumb({ path, onRelocated }: { path: string; onRelocated: (from: string, to: string) => void }) {
  const kind: TreeEntry["kind"] = isMarkdownPath(path) ? "file" : "folder"
  const { start, input } = useInlineRename(path, kind, onRelocated)
  return input("w-56 text-xs text-text-primary") ?? (
    <button type="button" title="点击重命名" onClick={start}
      className="-mx-1 cursor-text truncate rounded px-1 text-text-secondary hover:bg-surface-muted">
      {kind === "file" ? baseName(path) : folderLabel(baseName(path))}
    </button>
  )
}

// 嵌入工作区时，文件导航仅改变所属窗格，不触发路由切换。
export function KnowledgePane({ path, onOpen }: { path: string; onOpen: (path: string) => void }) {
  const [action, setAction] = useState<KnowledgeAction | null>(null)
  const relocate = (_from: string, to: string) => onOpen(to)
  return <>
    {isMarkdownPath(path)
      ? <KnowledgeDocumentView key={path} path={path} onAction={setAction} onOpen={onOpen} onRelocated={relocate} />
      : <KnowledgeFolderView key={path} path={path} onAction={setAction} onOpen={onOpen} onRelocated={relocate} />}
    <KnowledgeActionDialog action={action} onClose={() => setAction(null)} onCreated={onOpen} />
  </>
}

function PaneCrumbs({ path, onOpen }: { path: string; onOpen: (path: string) => void }) {
  return <nav aria-label="当前位置" className="flex min-w-0 items-center gap-1 overflow-x-auto text-xs text-text-muted">
    {["", ...ancestorPaths(path)].map((crumb, index) => (
      <Fragment key={crumb}>
        {index > 0 && <ChevronRight className="size-3 shrink-0" aria-hidden />}
        <button type="button" className="shrink-0 hover:text-primary disabled:text-text-secondary"
          onClick={() => onOpen(crumb)} disabled={crumb === path}>
          {entryLabel(crumb, folderLabel(baseName(crumb))) || "全部"}
        </button>
      </Fragment>
    ))}
  </nav>
}

/** 一个文件夹（或 Stand 的目录）里的一层内容，可以在这里新建 */
function KnowledgeFolderView({ path, onAction, onRelocated, onOpen }: {
  path: string; onAction: (action: KnowledgeAction) => void; onRelocated: (from: string, to: string) => void; onOpen?: (path: string) => void
}) {
  const heading = useId()
  const dir = useTreeDir(path)
  const stands = useStands()
  const stand = stands.find(item => item.path === path)
  const missing = dir.error instanceof ApiError && dir.error.status === 404
  const title = path === "" ? "全部" : stand ? stand.name : folderLabel(baseName(path))
  return (
    <section aria-labelledby={heading} className="min-h-0 min-w-0 flex-1 overflow-y-auto">
      <KnowledgeBar compact={!!onOpen} actions={onOpen && <NewButtons parent={path} onAction={onAction} />}>
        {onOpen ? <PaneCrumbs path={path} onOpen={onOpen} /> :
          path === "" ? <span className="text-xs text-text-muted">全部</span> : <Location path={path} onRelocated={missing ? undefined : onRelocated} />}
      </KnowledgeBar>
      <div className={`${onOpen ? "px-2" : knowledgeGutter} space-y-4 pb-16 pt-2`}>
        {/* 名字已经在顶上路径的最后一段（点它重命名），这里不再重复大标题 */}
        <h1 id={heading} className="sr-only">{title}</h1>
        {dir.isLoading ? <p className="text-sm text-text-muted">读取中…</p>
          : missing ? <p className="text-sm text-text-muted">这个文件夹不存在，可能已被重命名或移走。</p>
            : dir.error ? <p role="alert" className="text-sm text-destructive">读取失败：{dir.error instanceof Error ? dir.error.message : String(dir.error)}</p>
              : dir.entries.length === 0 ? (
                <div className="space-y-3">
                  <p className="text-sm text-text-muted">还没有内容</p>
                  <div className="flex flex-wrap gap-2">
                    <Button type="button" variant="secondary" size="sm" onClick={() => onAction({ type: "file", parent: path })}>
                      <FilePlus className="size-3.5" aria-hidden />写一篇
                    </Button>
                    <Button type="button" variant="secondary" size="sm" onClick={() => onAction({ type: "import", parent: path })}>
                      <Import className="size-3.5" aria-hidden />从文件夹导入
                    </Button>
                  </div>
                </div>
              ) : (
                <ul aria-label="文件夹内容" className="space-y-0.5">
                  {dir.entries.map(entry => (
                    <li key={entry.path}>
                      <Link to="/knowledge" search={{ path: entry.path }}
                        onClick={onOpen ? event => { event.preventDefault(); onOpen(entry.path) } : undefined}
                        className="flex min-w-0 items-center gap-3 rounded-lg px-2 py-2.5 hover:bg-surface-muted">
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

function KnowledgeDocumentView({ path, onRelocated, onOpen }: {
  path: string; onAction: (action: KnowledgeAction) => void; onRelocated: (from: string, to: string) => void; onOpen?: (path: string) => void
}) {
  const heading = useId()
  const client = useQueryClient()
  const article = useRef<HTMLElement>(null)
  const file = useTreeFile(path)
  const save = useSaveTreeFile()
  // 文件还不存在：刚定下路径的新文档，直接进编辑，第一次保存时建出来（重新拉取期间不把陈旧 404 当不存在）
  const missing = !file.isFetching && file.error instanceof ApiError && file.error.status === 404
  const markdown = file.data?.content ?? ""
  const title = documentTitle(path)
  const [editing, setEditing] = useState(false)
  const [historyOpen, setHistoryOpen] = useState(false)
  const [draft, setDraft] = useState("")
  const original = useRef("")
  const draftETag = useRef<string>()
  const [conflict, setConflict] = useState<TreeFile>()
  const [saving, setSaving] = useState(false)
  const [headings, setHeadings] = useState<{ title: string; level: number; element: HTMLHeadingElement }[]>([])
  const [active, setActive] = useState(0)
  const docked = useOutlineDock((state) => state.docked)
  const setDocked = useOutlineDock((state) => state.setDocked)
  const editor = useRef<KnowledgeEditorHandle>(null)
  if (missing && !editing) setEditing(true)

  useLayoutEffect(() => {
    if (conflict && article.current) article.current.scrollTop = 0
  }, [conflict])

  useLayoutEffect(() => {
    // 只看正文里的小标题；不到两个时不显示大纲
    const elements = article.current?.querySelectorAll<HTMLHeadingElement>("[data-doc-body] :is(h1, h2, h3, h4, h5, h6)")
    if (!elements) return
    setHeadings(Array.from(elements, element => {
      element.tabIndex = -1
      return { title: element.textContent ?? "", level: Math.max(0, Number(element.tagName.slice(1)) - 2), element }
    }))
  }, [markdown, editing])
  // 大纲停靠在右边时，查看和编辑都保留这一栏（不然进编辑时正文会突然变宽）；编辑时列草稿里的标题，点了跳到那一行。
  // 收起后不占宽度，从标题栏的「大纲」按钮以浮层打开，浮层里可以再停靠回去。
  const draftHeadings = editing ? sourceHeadings(draft) : []
  const hasOutline = (editing ? draftHeadings.length : Math.max(headings.length, sourceHeadings(markdown).length)) >= 2
  const startEditing = () => {
    if (editing || file.isLoading || file.error) return
    original.current = markdown
    draftETag.current = file.data?.etag
    setConflict(undefined)
    setDraft(markdown)
    setEditing(true)
  }
  const outlineItems = editing
    ? draftHeadings.map(({ title: heading, level, offset }) => ({ title: heading, level, go: () => editor.current?.jumpTo(offset) }))
    : headings.map(({ title: heading, level, element }, index) => ({ title: heading, level, go: () => {
      element.scrollIntoView({ block: "start" })
      element.focus({ preventScroll: true })
      setActive(index)
    } }))

  const checkConflict = async (creating: boolean) => {
    const latest = await file.refetch()
    if (creating && latest.error instanceof ApiError && latest.error.status === 404) return false
    if (latest.isSuccess && latest.data.etag) setConflict(latest.data)
    else errorToast("未能读取最新版本。草稿已保留，请稍后再试。")
    return true
  }
  const saveDraft = async (overwrite?: TreeFile) => {
    if (saving || (conflict && !overwrite)) return false
    setSaving(true)
    try {
      // 新文档只有路径，另一个窗格可能已先保存同名文件。
      const ifMatch = overwrite?.etag ?? draftETag.current
      if (!ifMatch && await checkConflict(true)) return false
      const res = await save.mutateAsync({ path, content: draft, ifMatch })
      setConflict(undefined)
      setEditing(false)
      changedToast("已保存", res)
      return true
    } catch (error) {
      if (error instanceof ApiError && error.status === 409) await checkConflict(false)
      else errorToast(error instanceof Error ? error.message : "保存失败")
      return false
    } finally {
      setSaving(false)
    }
  }
  usePaneEditor(editing && (missing || conflict || draft !== original.current || saving) ? {
    kind: "document", path, saving, save: saveDraft,
    discard: () => { setDraft(original.current); setEditing(false) },
  } : undefined)

  // 和本地编辑器一样三栏：左边目录，中间文档铺满，右边大纲贴边、整高、可收起
  return (
    <div className="flex min-h-0 min-w-0 flex-1">
      <article ref={article} aria-labelledby={heading} className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        {/* 顶上一条贴住不动：路径和编辑/保存，像编辑器的标签栏；滚动正文时也在 */}
        <KnowledgeBar compact={!!onOpen} actions={<>
          {editing ? (
            <div className="flex shrink-0 items-center gap-1">
              {!onOpen && <span className="text-xs text-text-subtle">⌘S 保存 · Esc 取消</span>}
              {!missing && <Button type="button" variant="ghost" size="sm" disabled={saving} onClick={() => setEditing(false)}>取消</Button>}
              <Button type="button" size="sm" disabled={saving || !!conflict} onClick={() => saveDraft()}>保存</Button>
            </div>
          ) : (
            <div className="flex shrink-0 items-center gap-1">
              {path !== ABOUT_YOU_PATH && !file.data?.unversioned && !missing && (
                <Button type="button" variant="ghost" size="sm" disabled={file.isLoading || !!file.error || !file.data} onClick={() => setHistoryOpen(true)}>
                  <History className="size-3.5" aria-hidden />历史
                </Button>
              )}
              <Button type="button" variant="ghost" size="sm" className="shrink-0" disabled={file.isLoading || !!file.error}
                title="编辑（双击正文也可以）" onClick={startEditing}>
                <Pencil className="size-3.5" aria-hidden />编辑
              </Button>
            </div>
          )}
        </>}>
          {onOpen ? <PaneCrumbs path={path} onOpen={onOpen} /> : path === ABOUT_YOU_PATH ? <p className="text-xs text-text-muted">所有 Stand 共用</p> : <Location path={path} onRelocated={missing ? undefined : onRelocated} />}
        </KnowledgeBar>
        <div className={`${onOpen ? "px-3" : knowledgeGutter} space-y-4 pb-16 pt-2`}>
          {/* 文件名已经在顶上的路径里，这里不再重复一个大标题；读屏仍然从这里知道是哪篇 */}
          <h1 id={heading} className="sr-only">{title}</h1>
          {editing && conflict && <div role="alert" className="space-y-2 rounded-lg border border-border bg-surface-muted p-3 text-sm">
            <p className="font-medium">文档已在别处修改</p>
            <p className="text-xs text-text-secondary">请对照最新版本编辑下方草稿。覆盖会用草稿替换整篇文档。</p>
            <pre aria-label="最新版本" className="max-h-40 overflow-auto whitespace-pre-wrap break-words rounded bg-background p-2 text-xs">
              {conflict.content || "（空文档）"}
            </pre>
            <Button type="button" size="sm" variant="secondary" disabled={saving}
              onClick={() => saveDraft(conflict)}>用草稿覆盖此版本</Button>
          </div>}
          {editing ? (
            <KnowledgeEditor key={path} ref={editor} ariaLabel={`编辑${title}`} value={draft} onChange={setDraft} onSave={saveDraft}
              onCancel={missing || saving ? undefined : () => setEditing(false)} />
          ) : file.isLoading ? (
            <p className="text-sm text-text-muted">读取中…</p>
          ) : file.error ? (
            <p role="alert" className="text-sm text-destructive">读取失败：{file.error instanceof Error ? file.error.message : String(file.error)}</p>
          ) : markdown.trim() ? (
            <div data-doc-body onDoubleClick={startEditing}
              className="prose prose-sm max-w-none break-words text-text-secondary dark:prose-invert [&_table]:block [&_table]:overflow-x-auto">
              <Markdown remarkPlugins={[remarkGfm]}>{markdown}</Markdown>
            </div>
          ) : <button type="button" onClick={startEditing} className="text-sm text-text-muted hover:text-primary">还没写，点这里开始写</button>}
        </div>
        {historyOpen && file.data && (
          <KnowledgeHistoryDialog
            path={path}
            current={file.data}
            onRestored={(restored) => {
              client.setQueryData(standKeys.treeFile(path), restored)
              setEditing(false)
            }}
            onClose={() => setHistoryOpen(false)}
          />
        )}
      </article>
      {!onOpen && hasOutline && (docked ? (
        <aside aria-label="大纲" className="hidden w-60 shrink-0 flex-col border-l border-border/60 bg-surface-muted/35 lg:flex">
          <div className="flex h-11 shrink-0 items-center justify-between pl-4 pr-2">
            <h2 className="text-xs font-medium text-text-subtle">大纲</h2>
            <button type="button" title="收起大纲" aria-label="收起大纲" onClick={() => setDocked(false)}
              className="rounded p-1 text-text-muted hover:bg-surface-muted hover:text-text-primary">
              <PanelRightClose className="size-4" aria-hidden />
            </button>
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-8">
            <OutlineList items={outlineItems} active={editing ? -1 : active} />
          </div>
        </aside>
      ) : (
        <div className="hidden w-10 shrink-0 flex-col items-center border-l border-border/60 bg-surface-muted/35 pt-2 lg:flex">
          <button type="button" title="展开大纲" aria-label="展开大纲" onClick={() => setDocked(true)}
            className="rounded p-1.5 text-text-muted hover:bg-surface-muted hover:text-text-primary">
            <ListTree className="size-4" aria-hidden />
          </button>
        </div>
      ))}
    </div>
  )
}

/** 大纲条目：点了跳到那一节（编辑时跳到那一行） */
function OutlineList({ items, active }: { items: { title: string; level: number; go: () => void }[]; active: number }) {
  return (
    <nav aria-label="本页大纲">
      <ol className="space-y-px">
        {items.map(({ title, level, go }, index) => (
          <li key={index}>
            <button type="button" aria-current={active === index ? "location" : undefined} onClick={go}
              style={{ paddingInlineStart: `${0.5 + Math.min(level, 3) * 0.75}rem` }}
              className="block w-full cursor-pointer truncate rounded-md py-1 pr-2 text-left text-[13px] leading-5 text-text-secondary hover:bg-surface-muted aria-[current=location]:bg-primary-soft aria-[current=location]:text-text-primary">
              {title}
            </button>
          </li>
        ))}
      </ol>
    </nav>
  )
}

/** 从 Markdown 原文里找小标题（跳过代码块），和查看时的大纲同一套缩进：二级标题不缩进。 */
function sourceHeadings(text: string) {
  const result: { title: string; level: number; offset: number }[] = []
  let fenced = false
  let offset = 0
  for (const line of text.split("\n")) {
    if (/^\s*(```|~~~)/.test(line)) fenced = !fenced
    const match = fenced ? null : /^(#{1,6})\s+(.+?)\s*#*\s*$/.exec(line)
    if (match) result.push({ title: match[2], level: Math.max(0, match[1].length - 2), offset })
    offset += line.length + 1
  }
  return result
}
