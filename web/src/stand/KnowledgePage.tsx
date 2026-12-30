import { createContext, Fragment, useCallback, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { ResizeHandle, SidebarWidthHandle } from "@/components/sidebar/resize-handle"
import { Link, useNavigate, useSearch } from "@tanstack/react-router"
import {
  Activity, Bell, ChevronRight, Copy, CopyX, ExternalLink, FilePlus, FileText, Folder, FolderInput,
  FolderOpen, FolderPlus, History, Import, ListTree, MessagesSquare, MoreHorizontal, MoreVertical,
  PanelRightClose, Pencil, Plus, Trash2, UserPlus, UserRound, X,
} from "lucide-react"
import { toast } from "sonner"
import { ApiError, api } from "@/api/client"
import {
  standKeys, useCreateTreeNode, useKnowledgeDocCC, useMoveTreeNode, useOpenKnowledge, useRemoveKnowledge, useRenameTreeNode,
  useSaveTreeFile, useTreeDir, useTreeFile, useTreeRecent, useUnremoveKnowledge, usePendingProposals,
  useRecentChanges, useSetSharedKnowledge, useSharedKnowledge, type KnowledgeProposal, type TreeEntry, type TreeFile,
} from "@/api/stands"
import { StandAvatar } from "@/components/stand-avatar"
import { Button } from "@/components/ui/button"
import { Menu, MenuButton, type MenuItem, type MenuPosition } from "@/components/ui/menu"
import { errorToast } from "@/lib/error-toast"
import { isIMEComposing } from "@/lib/ime"
import { cn } from "@/lib/utils"
import { usePaneEditor } from "@/workspace/editing"
import { GlobalBadge } from "./CcStand"
import { KnowledgeActionDialog, type KnowledgeAction } from "./KnowledgeDialogs"
import { KnowledgeDocCCDialog } from "./KnowledgeDocCCDialog"
import { KnowledgeHistoryDialog } from "./KnowledgeHistoryDialog"
import { DocumentOrigin, originLabel } from "./KnowledgeOrigin"
import { ProposalCard } from "./KnowledgeReview"
import { folderLabel, whenLabel } from "./knowledge"
import { ABOUT_YOU_PATH, ancestorPaths, baseName, changedToast, entryLabel, isMarkdownPath, parentPath, rebasePath, treeErrorToast, withMarkdownExt } from "./paths"
import type { Stand } from "./stands"
import { useKnowledgeDrafts, useKnowledgeTreeView, useOpenDocs, useOutlineDock } from "./stands"
import { KnowledgeEditor, type KnowledgeEditorHandle } from "./KnowledgeEditor"
import { KnowledgeMarkdown } from "./KnowledgeMarkdown"
import { useStandLauncherControl } from "./StandLauncher"
import { useStands } from "./api"

// 知识库就是 workspace 这棵树：Stand 的目录、普通文件夹和 Markdown 文档。左边逐层浏览，首页是「动态」：最近改过的文档；
// 选中项放在 URL 的 path 参数里（相对 workspace 根目录，"/" 是根目录），以 .md 结尾的是文档。

const documentTitle = (path: string) => entryLabel(path, baseName(path).replace(/\.md$/i, ""))

const launcherShown = "cc-stand-knowledge-launcher"

type TreeCreate = { kind: "file" | "folder"; parent: string }
type MenuEntry = Pick<TreeEntry, "kind" | "name" | "path">

/** 每个窗口第一次进知识库「动态」页时，把右下角的全局 Stand 亮出来：告诉人可以直接让它查、让它记。窄屏或直达文档时不弹，免得遮住正文与表格 */
function useIntroduceLauncher(enabled: boolean) {
  const show = useStandLauncherControl((state) => state.openForStand)
  useEffect(() => {
    if (!enabled || window.innerWidth < 1280 || sessionStorage.getItem(launcherShown)) return
    sessionStorage.setItem(launcherShown, "1")
    show("root", true)
  }, [enabled, show])
}

/** 统一条目菜单：目录右键、行内「⋮」、文档与文件夹右上角「⋯」共用 */
function useEntryMenu({ onCreate, onAction, onRename, onDelete }: {
  onCreate: (create: TreeCreate) => void
  onAction: (action: KnowledgeAction) => void
  onRename: (path: string) => void
  onDelete: (entry: MenuEntry) => void
}) {
  const openLocal = useOpenKnowledge()
  const shared = useSharedKnowledge().data?.refs.map((ref) => ref.path) ?? []
  const setShared = useSetSharedKnowledge()

  const reveal = async (path: string) => {
    try { await api.post("/api/tree/reveal", { path }) } catch (error) { errorToast(error instanceof Error ? error.message : "打不开") }
  }
  const openInApp = (path: string) => {
    openLocal.mutate({ path, reveal: false }, { onError: (error) => errorToast(error.message) })
  }
  const unshare = (entry: MenuEntry) => setShared.mutateAsync(shared.filter((item) => item !== entry.path))
    .then(() => toast.success(`「${entryName(entry)}」不再对所有对话公开`), (error: Error) => errorToast(`没有保存：${error.message}`))

  return useCallback((entry: MenuEntry): MenuItem[] => {
    const folder = entry.kind !== "file"
    const fixed = entry.path === "" || entry.path === ABOUT_YOU_PATH
    const isShared = shared.includes(entry.path)
    const canShare = !fixed && entry.kind !== "stand" && !runtimeEntry.test(entry.path) && !shared.some((item) => entry.path.startsWith(`${item}/`))
    return [
      ...(folder ? [
        { label: "新建文件", icon: FilePlus, onSelect: () => onCreate({ kind: "file", parent: entry.path }) },
        { label: "新建文件夹", icon: FolderPlus, onSelect: () => onCreate({ kind: "folder", parent: entry.path }) },
        { label: "新建 Stand", icon: UserPlus, onSelect: () => onAction({ type: "stand", parent: entry.path }) },
        { label: "导入文档…", icon: Import, onSelect: () => onAction({ type: "import", parent: entry.path }) },
        "separator" as const,
      ] : []),
      ...(!folder ? [{ label: "用本地应用打开", icon: ExternalLink, onSelect: () => openInApp(entry.path) }] : []),
      { label: "在访达中显示", icon: FolderOpen, onSelect: () => void reveal(entry.path) },
      { label: "复制路径", icon: Copy, onSelect: () => { void navigator.clipboard?.writeText(entry.path || "/"); toast.success("已复制路径") } },
      ...(fixed ? [] : [
        "separator" as const,
        { label: "重命名", icon: Pencil, onSelect: () => onRename(entry.path) },
        { label: "移动到…", icon: FolderInput, onSelect: () => onAction({ type: "move", entry }) },
        ...(canShare ? [isShared
          ? { label: "取消所有对话可用", icon: MessagesSquare, onSelect: () => void unshare(entry) }
          : { label: "所有对话可用…", icon: MessagesSquare, onSelect: () => onAction({ type: "share", entry }) }] : []),
        ...(entry.kind === "stand" ? [] : ["separator" as const, { label: "删除", icon: Trash2, destructive: true, onSelect: () => onDelete(entry) }]),
      ]),
    ]
  }, [onCreate, onAction, onRename, onDelete, shared, setShared, openLocal])
}

export function KnowledgePage() {
  const search = useSearch({ strict: false }) as { path?: string }
  const navigate = useNavigate()
  const recent = search.path === undefined
  useIntroduceLauncher(recent)
  const path = (search.path ?? "").replace(/^\/+|\/+$/g, "")
  const pendingProposals = usePendingProposals()
  const pendingPaths = useMemo(() => new Set(pendingProposals.map((proposal) => proposal.path)), [pendingProposals])
  const [action, setAction] = useState<KnowledgeAction | null>(null)
  const [creating, setCreating] = useState<TreeCreate | null>(null)
  const [renaming, setRenaming] = useState<string>()
  const remove = useRemoveKnowledge()
  const unremove = useUnremoveKnowledge()
  const open = useCallback((next: string) => void navigate({ to: "/knowledge", search: { path: next || "/" } }), [navigate])
  // 重命名（点标题）、拖动移动之后，当前看的东西跟着换到新路径
  const relocated = useCallback((from: string, to: string) => {
    useOpenDocs.getState().rebase(from, to)
    useKnowledgeDrafts.getState().rebase(from, to)
    const next = rebasePath(path, from, to)
    if (next !== path) open(next)
  }, [path, open])
  const removeEntry = useCallback(async (entry: MenuEntry) => {
    try {
      const res = await remove.mutateAsync(entry.path)
      useOpenDocs.getState().removePrefix(entry.path)
      useKnowledgeDrafts.getState().removePrefix(entry.path)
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
  }, [remove, unremove, recent, path, open])
  const treeCollapsed = useKnowledgeTreeView((state) => state.collapsed)
  const setTreeCollapsed = useKnowledgeTreeView((state) => state.setCollapsed)
  const startCreate = useCallback((next: TreeCreate) => {
    if (useKnowledgeTreeView.getState().collapsed) setTreeCollapsed(false)
    if (next.parent) {
      const current = new Set(useKnowledgeTreeView.getState().expanded)
      const needed = [...ancestorPaths(next.parent), next.parent].filter((item) => !current.has(item))
      if (needed.length) useKnowledgeTreeView.getState().setExpanded([...current, ...needed])
    }
    setRenaming(undefined)
    setCreating(next)
  }, [setTreeCollapsed])
  const startRename = useCallback((target: string) => {
    if (useKnowledgeTreeView.getState().collapsed) setTreeCollapsed(false)
    const current = new Set(useKnowledgeTreeView.getState().expanded)
    const needed = ancestorPaths(target).filter((item) => !current.has(item))
    if (needed.length) useKnowledgeTreeView.getState().setExpanded([...current, ...needed])
    setCreating(null)
    setRenaming(target)
  }, [setTreeCollapsed])
  const menuOf = useEntryMenu({
    onCreate: startCreate,
    onAction: setAction,
    onRename: startRename,
    onDelete: (entry) => void removeEntry(entry),
  })
  // 打开的文件记进「已打开」
  const addOpen = useOpenDocs((state) => state.add)
  useEffect(() => { if (!recent && isMarkdownPath(path)) addOpen(path) }, [recent, path, addOpen])

  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background sm:flex-row">
      <nav aria-label="知识库目录" className="flex max-h-[40dvh] shrink-0 flex-col bg-surface-muted/35 px-2 pt-3 sm:max-h-none sm:w-app-sidebar">
        {/* 路由默认把不带参数的链接当成任何参数的前缀：要求参数完全一致才算当前页 */}
        <Link to="/knowledge" search={{}} activeOptions={{ exact: true, includeSearch: true }}
          className="mb-1 flex min-h-8 items-center gap-2 rounded-md px-2.5 text-sm text-text-secondary hover:bg-surface-muted aria-[current=page]:bg-primary-soft aria-[current=page]:font-medium aria-[current=page]:text-text-primary">
          <Activity className="size-4 shrink-0 text-text-muted" aria-hidden />
          <span className="min-w-0 flex-1 truncate">动态</span>
          {pendingProposals.length > 0 && (
            <span title={`${pendingProposals.length} 条待批准修改建议`} aria-label={`${pendingProposals.length} 条待批准修改建议`}
              className="inline-flex h-4 min-w-4 shrink-0 items-center justify-center rounded-full bg-warning-soft px-1 text-[11px] font-medium tabular-nums text-warning">
              {pendingProposals.length}
            </span>
          )}
        </Link>
        {/* 像 VS Code / Obsidian：「已打开」和「全部」两个分区 */}
        <OpenEditors current={recent ? undefined : path} onOpen={open} />
        <div className="-mx-2 flex min-h-0 flex-1 flex-col border-t border-border/70">
          {/* 目录树的标题就是「全部」：点名字看整个知识库，右边悬停操作建在当前选中的文件夹里 */}
          <div className="px-2">
            <SectionHeader label="全部" collapsed={treeCollapsed} onToggle={() => setTreeCollapsed(!treeCollapsed)}
              actions={<NewButtons parent={recent ? "" : isMarkdownPath(path) ? parentPath(path) : path} onCreate={startCreate} onAction={setAction} />}>
              <Link to="/knowledge" search={{ path: "/" }} className="hover:text-text-primary aria-[current=page]:text-text-primary">全部</Link>
            </SectionHeader>
          </div>
          {!treeCollapsed && <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-2 sm:pb-24">
            <KnowledgeTree
              selected={recent ? undefined : path}
              pendingPaths={pendingPaths}
              creating={creating}
              onCreate={startCreate}
              onCreateDone={() => setCreating(null)}
              onCreated={open}
              renaming={renaming}
              setRenaming={setRenaming}
              onRelocated={relocated}
              menuOf={menuOf}
            />
          </div>}
        </div>
      </nav>
      {/* 左侧栏宽度拖动条，和对话页共用一个宽度 */}
      <div className="relative hidden w-0 shrink-0 sm:block"><SidebarWidthHandle /></div>
      {recent ? <KnowledgeRecent />
        : isMarkdownPath(path) ? <KnowledgeDocumentView key={path} path={path} onRelocated={relocated} menuOf={menuOf} />
          : <KnowledgeFolderView key={path} path={path} onRelocated={relocated} menuOf={menuOf} />}
      <KnowledgeActionDialog action={action} onClose={() => setAction(null)} onCreated={open} onRelocated={relocated} />
    </section>
  )
}

/** 左侧目录树：每个文件夹展开时才读它的一层；当前选中项的上层自动展开 */
function KnowledgeTree({ selected, pendingPaths, creating, onCreate, onCreateDone, onCreated, renaming, setRenaming, onRelocated, menuOf }: {
  selected?: string
  pendingPaths: Set<string>
  creating: TreeCreate | null
  onCreate: (create: TreeCreate) => void
  onCreateDone: () => void
  onCreated: (path: string) => void
  renaming?: string
  setRenaming: (path?: string) => void
  onRelocated: (from: string, to: string) => void
  menuOf: (entry: MenuEntry) => MenuItem[]
}) {
  // 展开了哪些文件夹记在窗口里：切到别的 tab 再回来，树还是原样
  const stored = useKnowledgeTreeView((state) => state.expanded)
  const setStored = useKnowledgeTreeView((state) => state.setExpanded)
  const expanded = useMemo(() => new Set(stored), [stored])
  // 只在换到另一项时展开它的上层；之后手动收起上层不会被立刻又展开
  useEffect(() => {
    const current = new Set(useKnowledgeTreeView.getState().expanded)
    const missing = ancestorPaths(selected ?? "").filter((item) => !current.has(item))
    if (missing.length) setStored([...current, ...missing])
  }, [selected, setStored])
  const toggle = useCallback((path: string) => {
    const next = new Set(useKnowledgeTreeView.getState().expanded)
    if (!next.delete(path)) next.add(path)
    setStored([...next])
  }, [setStored])
  const move = useMoveTreeNode()
  // 把文件、文件夹拖到另一个文件夹（或 Stand）上就移过去；多选了就一起移。
  const drop = useCallback(async (froms: string[], to: string) => {
    const moving = froms.filter((from) => from && from !== to && parentPath(from) !== to && !to.startsWith(`${from}/`)
      && !froms.some((other) => other !== from && from.startsWith(`${other}/`)))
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
      const order = Array.from(root.current?.querySelectorAll<HTMLElement>("[data-tree-path]") ?? [], (el) => el.dataset.treePath!)
      const from = order.indexOf(anchor.current ?? path)
      const to = order.indexOf(path)
      const range = from < 0 ? [path] : order.slice(Math.min(from, to), Math.max(from, to) + 1)
      setPicked((current) => multi ? [...new Set([...current, ...range])] : range)
      return true
    }
    setPicked((current) => {
      const base = current.length ? current : selected && selected !== path ? [selected] : []
      return base.includes(path) ? base.filter((item) => item !== path) : [...base, path]
    })
    anchor.current = path
    return true
  }, [selected])
  // 右键菜单：点在哪一项上就对那一项，点在空白处就对整个知识库
  const [menu, setMenu] = useState<{ at: MenuPosition; entry: MenuEntry } | null>(null)
  const openMenu = useCallback((event: React.MouseEvent, entry: MenuEntry) => {
    event.preventDefault()
    event.stopPropagation()
    setMenu({ at: { x: event.clientX, y: event.clientY }, entry })
  }, [])
  const selection = useMemo(() => ({
    picked: new Set(picked), pendingPaths, pick, openMenu, menuOf, creating, onCreate, onCreateDone, onCreated, renaming, setRenaming, onRelocated,
  }), [picked, pendingPaths, pick, openMenu, menuOf, creating, onCreate, onCreateDone, onCreated, renaming, setRenaming, onRelocated])
  return (
    <TreeSelection.Provider value={selection}>
      <div ref={root} className="min-h-24" onKeyDown={(event) => { if (event.key === "Escape") setPicked([]) }}
        onContextMenu={(event) => openMenu(event, { kind: "folder", name: "", path: "" })}>
        <TreeChildren path="" selected={selected} expanded={expanded} onToggle={toggle} onDrop={drop} />
      </div>
      {menu && <Menu at={menu.at} label="目录操作" items={menuOf(menu.entry)} onClose={() => setMenu(null)} />}
    </TreeSelection.Provider>
  )
}

/** 目录里「已打开」「全部」两个分区的标题：同一个高度、同一种样式，左边折叠箭头和名字，右边是这个分区的操作（悬停时出现） */
function SectionHeader({ label, collapsed, onToggle, children, actions }: {
  label: string; collapsed: boolean; onToggle: () => void; children?: React.ReactNode; actions?: React.ReactNode
}) {
  return (
    <div className="group/section flex h-8 shrink-0 items-center gap-1 pl-0.5 pr-0.5">
      <button type="button" aria-expanded={!collapsed} aria-label={`${collapsed ? "展开" : "收起"}${label}`} onClick={onToggle}
        className="grid size-5 shrink-0 place-items-center rounded text-text-subtle hover:text-text-primary">
        <ChevronRight className={cn("size-3 transition-transform", !collapsed && "rotate-90")} aria-hidden />
      </button>
      <div className="flex min-w-0 flex-1 items-center gap-1.5 text-xs font-medium text-text-subtle">{children ?? label}</div>
      {actions && <div className="flex shrink-0 items-center opacity-75 transition-opacity group-hover/section:opacity-100 focus-within:opacity-100">{actions}</div>}
    </div>
  )
}

/** 「已打开」：本窗口打开过的文件，可折叠，单个关掉，或全部关掉；没有打开文件时自动隐藏 */
function OpenEditors({ current, onOpen }: { current?: string; onOpen: (path: string) => void }) {
  const { paths, collapsed, close, closeAll, setCollapsed, height, setHeight } = useOpenDocs()
  const drafts = useKnowledgeDrafts((state) => state.drafts)
  const list = useRef<HTMLUListElement>(null)
  if (!paths.length) return null
  const closeOne = (path: string) => {
    close(path)
    if (path !== current) return
    // 关掉的是正在看的：跳到旁边一个，都关了就回到它所在的文件夹
    const rest = paths.filter((item) => item !== path)
    const index = paths.indexOf(path)
    onOpen(rest[Math.min(index, rest.length - 1)] ?? parentPath(path))
  }
  return (
    <section aria-label="已打开" className="-mx-2 flex min-h-0 shrink-0 flex-col border-t border-border/70 px-2">
      <SectionHeader label="已打开" collapsed={collapsed} onToggle={() => setCollapsed(!collapsed)}
        actions={(
          <button type="button" title="全部关闭" aria-label="全部关闭" onClick={() => { closeAll(); if (current && isMarkdownPath(current)) onOpen(parentPath(current)) }}
            className="grid size-6 place-items-center rounded text-text-muted hover:bg-surface-muted hover:text-text-primary">
            <CopyX className="size-3.5" aria-hidden />
          </button>
        )}>
        已打开<span className="tabular-nums">{paths.length}</span>
      </SectionHeader>
      {!collapsed && <ul ref={list} style={height ? { height } : undefined}
        className={cn("min-h-0 space-y-px overflow-y-auto pb-1", !height && "max-h-[30dvh]")}>
        {paths.map((path) => (
          <li key={path} className={cn("group/doc flex min-h-8 items-center rounded-md pr-1", current === path ? "bg-primary-soft" : "hover:bg-surface-muted")}>
            <Link to="/knowledge" search={{ path }} aria-current={current === path ? "page" : undefined} title={path}
              onAuxClick={(event) => { if (event.button === 1) { event.preventDefault(); closeOne(path) } }}
              className="flex min-h-8 min-w-0 flex-1 items-center gap-2 pl-5 text-sm text-text-secondary outline-none aria-[current=page]:font-medium aria-[current=page]:text-text-primary">
              <FileText className="size-3.5 shrink-0 text-text-muted" aria-hidden />
              <span className="truncate">{documentTitle(path)}</span>
              {drafts[path] && <span role="img" aria-label="没保存" title="没保存" className="size-1.5 shrink-0 rounded-full bg-primary" />}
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
      {!collapsed && <ResizeHandle orientation="horizontal" label="调整已打开的高度" className="-mb-1 h-2 shrink-0 px-1"
        onResize={(delta) => setHeight(Math.max(32, Math.min(window.innerHeight * 0.7, (height ?? list.current?.offsetHeight ?? 0) + delta)))}
        onReset={() => setHeight(null)} />}
    </section>
  )
}

/** 「全部」标题栏右侧的小图标：新建文件/文件夹走原地输入，新建 Stand 与导入走弹窗 */
function NewButtons({ parent, onCreate, onAction }: {
  parent: string; onCreate: (create: TreeCreate) => void; onAction: (action: KnowledgeAction) => void
}) {
  const where = parent ? `在 ${folderLabel(baseName(parent))} 里` : ""
  const icon = "grid size-6 shrink-0 cursor-pointer place-items-center rounded text-text-muted hover:bg-surface-muted hover:text-text-primary"
  return (
    <div className="flex shrink-0 items-center">
      <button type="button" className={icon} title={`${where}新建文件`} aria-label="新建文件" onClick={() => onCreate({ kind: "file", parent })}><FilePlus className="size-3.5" aria-hidden /></button>
      <button type="button" className={icon} title={`${where}新建文件夹`} aria-label="新建文件夹" onClick={() => onCreate({ kind: "folder", parent })}><FolderPlus className="size-3.5" aria-hidden /></button>
      <button type="button" className={icon} title={`${where}新建 Stand`} aria-label="新建 Stand" onClick={() => onAction({ type: "stand", parent })}><UserPlus className="size-3.5" aria-hidden /></button>
      <button type="button" className={icon} title={`${where}导入文档`} aria-label="导入文档" onClick={() => onAction({ type: "import", parent })}><Import className="size-3.5" aria-hidden /></button>
    </div>
  )
}

/** Stand 自己在用的文件：记忆、技能、工作指南，和没起名的对话 Stand */
const runtimeEntry = /(^|\/)(memory|skills)(\/|$)|(^|\/)(AGENTS|MEMORY)\.md$|^conversations(\/|$)/i

const TreeSelection = createContext<{
  picked: Set<string>
  pendingPaths: Set<string>
  pick: (path: string, event: React.MouseEvent) => boolean
  openMenu: (event: React.MouseEvent, entry: MenuEntry) => void
  menuOf: (entry: MenuEntry) => MenuItem[]
  creating: TreeCreate | null
  onCreate: (create: TreeCreate) => void
  onCreateDone: () => void
  onCreated: (path: string) => void
  /** 正在目录上就地重命名的那一项 */
  renaming?: string
  setRenaming: (path?: string) => void
  onRelocated: (from: string, to: string) => void
}>({
  picked: new Set(), pendingPaths: new Set(), pick: () => false, openMenu: () => {}, menuOf: () => [],
  creating: null, onCreate: () => {}, onCreateDone: () => {}, onCreated: () => {},
  setRenaming: () => {}, onRelocated: () => {},
})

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
  const { creating, onCreateDone, onCreated } = useContext(TreeSelection)
  const createHere = creating?.parent === path ? creating : null
  const createRow = createHere && <TreeCreateInput kind={createHere.kind} parent={path} onDone={onCreateDone} onCreated={onCreated} />
  if (dir.isLoading) return <>{createRow}<p className="px-2.5 py-1 text-xs text-text-muted">读取中…</p></>
  if (dir.error) return <>{createRow}<p className="px-2.5 py-1 text-xs text-destructive">读取失败</p></>
  if (!dir.entries.length) {
    if (createRow) return <ul className={cn("space-y-px", depth > 0 && "ml-3 border-l border-border/50 pl-1")}><li>{createRow}</li></ul>
    // 和 VS Code 一样：文件夹展开后发现是空的，就不再显示箭头；只有最外层空着时说一句
    return path ? null : <p className="px-2.5 py-1 text-xs text-text-muted">还没有内容</p>
  }
  return (
    <ul className={cn("space-y-px", depth > 0 && "ml-3 border-l border-border/50 pl-1")}>
      {createRow && <li>{createRow}</li>}
      {dir.entries.map((entry) => <TreeRow key={entry.path} entry={entry} selected={selected} expanded={expanded} onToggle={onToggle} onDrop={onDrop} depth={depth} />)}
    </ul>
  )
}

function TreeRow({ entry, selected, expanded, onToggle, onDrop, depth }: {
  entry: TreeEntry; selected?: string; expanded: Set<string>; onToggle: (path: string) => void; onDrop: TreeDrop; depth: number
}) {
  const [over, setOver] = useState(false)
  const { picked, pendingPaths, pick, openMenu, menuOf, creating, onCreate, renaming, setRenaming, onRelocated } = useContext(TreeSelection)
  const unsaved = useKnowledgeDrafts((state) => !!state.drafts[entry.path])
  const hasPendingProposal = pendingPaths.has(entry.path)
  const isRuntime = runtimeEntry.test(entry.path)
  const isPicked = picked.has(entry.path)
  const shared = useSharedKnowledge().data?.refs.some((ref) => ref.path === entry.path)
  const folder = entry.kind !== "file"
  // 没展开过不去读；读过一次（展开过）就知道是不是空的
  const children = useTreeDir(entry.path, false)
  const empty = folder && children.isSuccess && children.entries.length === 0
  const creatingHere = creating?.parent === entry.path
  const isOpen = folder && (creatingHere || (!empty && expanded.has(entry.path)))
  return (
    <li>
      <div
        className={cn(
          "group/row flex min-h-8 min-w-0 items-center rounded-md pr-1",
          renaming !== entry.path && "focus-within:ring-1 focus-within:ring-inset focus-within:ring-primary/40",
          selected === entry.path ? "bg-primary-soft text-text-primary" : isPicked ? "bg-primary-soft/50" : "hover:bg-surface-muted",
          over && "bg-primary-soft ring-1 ring-inset ring-primary/40",
        )}>
        {folder && !empty && (
          <button type="button" aria-label={`${isOpen ? "收起" : "展开"}${entry.name}`} aria-expanded={isOpen} onClick={() => onToggle(entry.path)}
            className="grid size-6 shrink-0 cursor-pointer place-items-center rounded text-text-muted outline-none hover:text-text-primary">
            <ChevronRight className={cn("size-3.5 transition-transform", isOpen && "rotate-90")} aria-hidden />
          </button>
        )}
        {renaming === entry.path ? <TreeRenameInput entry={entry} onDone={() => setRenaming(undefined)} onRelocated={onRelocated} /> : (
          <>
            <Link to="/knowledge" search={{ path: entry.path }} aria-current={selected === entry.path ? "page" : undefined}
              title={entry.path} data-tree-path={entry.path} aria-selected={isPicked || undefined}
              className={cn(
                "flex min-h-8 min-w-0 flex-1 items-center gap-2 pl-1 text-sm outline-none aria-[current=page]:font-medium aria-[current=page]:text-text-primary",
                isRuntime ? "text-text-muted" : "text-text-secondary",
                (entry.kind === "file" || empty) && "ml-6",
              )}
              onClick={(event) => { if (pick(entry.path, event)) event.preventDefault() }}
              onContextMenu={(event) => openMenu(event, entry)}
              onKeyDown={(event) => {
                // F2 重命名（和 VS Code、Windows 一样；Mac 上回车在这里是打开，不占用）
                if (event.key === "F2" && entry.path !== ABOUT_YOU_PATH) { event.preventDefault(); setRenaming(entry.path) }
              }}
              draggable={entry.path !== ABOUT_YOU_PATH}
              onDragStart={(event) => {
                // 拖的是多选里的一项就整组一起拖
                const paths = isPicked ? [...picked].filter((item) => item !== ABOUT_YOU_PATH) : [entry.path]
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
              {unsaved && <span aria-hidden title="未保存" className="size-1.5 shrink-0 rounded-full bg-primary" />}
              {hasPendingProposal && <span aria-hidden title="有待批准修改建议" className="size-1.5 shrink-0 rounded-full bg-warning" />}
              {shared && (
                <span title="所有对话可用" className="ml-auto shrink-0 pl-1 group-hover/row:hidden group-focus-within/row:hidden">
                  <MessagesSquare className="size-3.5 text-primary" aria-label="所有对话可用" />
                </span>
              )}
            </Link>
            {/* 悬停行内操作：⋮（打开完整菜单）+（文件夹/Stand 内快速新建文档） */}
            <div className="ml-0.5 flex shrink-0 items-center opacity-0 transition-opacity focus-within:opacity-100 group-hover/row:opacity-100 has-[[aria-expanded=true]]:opacity-100 [@media(hover:none)]:opacity-100">
              <MenuButton
                label={`${entryName(entry)}的更多操作`}
                menuLabel="目录操作"
                items={menuOf(entry)}
                icon={MoreVertical}
                className="size-6"
                iconClassName="size-3.5"
              />
              {folder && (
                <button type="button" title={`在 ${entryName(entry)} 里新建文件`} aria-label={`在${entryName(entry)}里新建文件`}
                  onClick={(event) => { event.preventDefault(); event.stopPropagation(); onCreate({ kind: "file", parent: entry.path }) }}
                  className="grid size-6 shrink-0 cursor-pointer place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary">
                  <Plus className="size-3.5" aria-hidden />
                </button>
              )}
            </div>
          </>
        )}
      </div>
      {isOpen && <TreeChildren path={entry.path} selected={selected} expanded={expanded} onToggle={onToggle} onDrop={onDrop} depth={depth + 1} />}
    </li>
  )
}

/** 目录上原地新建文件或文件夹：回车或失焦确定，Esc 取消；文件夹保存失败留在原处修改 */
function TreeCreateInput({ kind, parent, onDone, onCreated }: {
  kind: "file" | "folder"; parent: string; onDone: () => void; onCreated: (path: string) => void
}) {
  const create = useCreateTreeNode()
  const [name, setName] = useState("")
  const input = useRef<HTMLInputElement>(null)
  const settled = useRef(false)
  const submit = async () => {
    if (settled.current) return
    settled.current = true
    const value = name.trim()
    if (!value) return onDone()
    if (kind === "file") {
      const full = withMarkdownExt(value)
      onDone()
      onCreated(parent ? `${parent}/${full}` : full)
      return
    }
    try {
      const created = await create.mutateAsync({ parent, name: value, kind: "folder" })
      toast.success("已新建目录")
      onDone()
      onCreated(created.path)
    } catch (error) {
      treeErrorToast("新建目录", error)
      settled.current = false
      input.current?.focus()
    }
  }
  return (
    <div className="flex min-h-8 items-center gap-2 pl-7 pr-1">
      {kind === "file"
        ? <FileText className="size-3.5 shrink-0 text-text-muted" aria-hidden />
        : <Folder className="size-3.5 shrink-0 text-text-muted" aria-hidden />}
      <input ref={input} autoFocus aria-label={kind === "file" ? "新文件名" : "新文件夹名"} value={name} disabled={create.isPending}
        placeholder={kind === "file" ? "文档名" : "文件夹名"}
        onChange={(event) => setName(event.target.value)} onBlur={() => void submit()}
        onKeyDown={(event) => {
          if (isIMEComposing(event)) return
          if (event.key === "Enter") { event.preventDefault(); void submit() }
          if (event.key === "Escape") { event.preventDefault(); settled.current = true; onDone() }
        }}
        className="h-6 min-w-0 flex-1 rounded bg-background px-1.5 text-sm text-text-primary outline-none ring-1 ring-primary/60" />
    </div>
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
        className="h-6 min-w-0 flex-1 rounded bg-background px-1.5 text-sm outline-none ring-1 ring-primary/60" />
    </span>
  )
}

/** Stand 提的、等你批准的资料修改建议 */
function PendingProposals({ proposals }: { proposals: KnowledgeProposal[] }) {
  if (!proposals.length) return null
  return (
    <section aria-label="等你批准的修改建议" className="mb-6 w-full max-w-3xl space-y-2">
      <h2 className="text-xs font-medium text-text-muted">Stand 的修改建议，等你批准</h2>
      {proposals.map(({ id }) => <ProposalCard key={id} id={id} />)}
    </section>
  )
}

const isMemoryLog = (path: string) => /(^|\/)(memory\/|MEMORY\.md$)/i.test(path)

function KnowledgeRecent() {
  const recent = useTreeRecent(30)
  const proposals = usePendingProposals()
  const changes = useRecentChanges()
  const [showMemory, setShowMemory] = useState(false)
  const memoryCount = useMemo(() => recent.files.filter((file) => isMemoryLog(file.path)).length, [recent.files])
  const visibleFiles = useMemo(
    () => (showMemory ? recent.files : recent.files.filter((file) => !isMemoryLog(file.path))),
    [recent.files, showMemory],
  )
  return (
    <section aria-labelledby="knowledge-recent" className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      <KnowledgeBar actions={memoryCount > 0 ? (
        <Button type="button" variant="ghost" size="sm"
          title={showMemory ? undefined : `另有 ${memoryCount} 条记忆记录`}
          onClick={() => setShowMemory((value) => !value)}
          className="text-xs text-text-muted hover:text-text-primary">
          {showMemory ? "隐藏记忆记录" : "显示记忆记录"}
        </Button>
      ) : undefined}>
        <span className="text-xs text-text-muted">动态</span>
      </KnowledgeBar>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className={`${knowledgeContent} pb-16 pt-4`}>
          <div className={knowledgeProse}>
            <h1 id="knowledge-recent" className="sr-only">动态</h1>
            <PendingProposals proposals={proposals} />
            {recent.isLoading ? <p className="text-sm text-text-muted">读取中…</p>
              : recent.files.length === 0 ? <p className="text-sm text-text-muted">还没有文档。Stand 写下的记忆、你放进来的资料都会出现在这里。</p>
                : visibleFiles.length === 0 ? <p className="text-sm text-text-muted">最近只有 Stand 的记忆记录，暂无其他文档变动。</p> : (
                  <ul className="space-y-0.5">
                    {visibleFiles.map((file) => (
                      <li key={file.path}>
                        <Link to="/knowledge" search={{ path: file.path }}
                          className="flex min-w-0 items-center gap-3 rounded-lg px-2.5 py-2.5 hover:bg-surface-muted">
                          <FileText className="size-4 shrink-0 text-text-muted" aria-hidden />
                          <span className="min-w-0 flex-1">
                            <span className="block truncate text-sm font-medium">{documentTitle(file.path)}</span>
                            <span className="block truncate text-xs text-text-muted">{whenLabel(file.modified_at)}{originLabel(changes[file.path], file.modified_at)}</span>
                          </span>
                          <span className="hidden shrink-0 text-xs text-text-muted sm:inline">{parentPath(file.path).split("/").map(folderLabel).join(" / ")}</span>
                        </Link>
                      </li>
                    ))}
                  </ul>
                )}
          </div>
        </div>
      </div>
    </section>
  )
}

/** 在哪：从根到当前位置，每一级可点 */
function Location({ path, onRelocated }: { path: string; onRelocated?: (from: string, to: string) => void }) {
  const stands = useStands()
  const owner = owningStand(path, stands)
  const crumbs = ancestorPaths(path).filter((crumb) => !owner || crumb.length > owner.path.length)
  return (
    <nav aria-label="当前位置" className="flex min-w-0 flex-1 items-center gap-1 overflow-hidden whitespace-nowrap text-xs text-text-muted">
      {owner && (
        <Link to="/stands/$standId" params={{ standId: owner.id }} className="inline-flex shrink-0 items-center gap-1 hover:text-primary">
          <StandAvatar name={owner.name} character={owner.character} className="size-4 shrink-0" />
          <span className="max-w-28 truncate">{owner.name}</span>{owner.global && <GlobalBadge />}
        </Link>
      )}
      {crumbs.map((crumb, index) => (
        <Fragment key={crumb}>
          {(owner || index > 0) && <ChevronRight className="size-3 shrink-0 text-text-subtle" aria-hidden />}
          {crumb === path && onRelocated && path !== ABOUT_YOU_PATH ? <RenameCrumb path={path} onRelocated={onRelocated} />
            : crumb === path ? <span title={isMarkdownPath(crumb) ? baseName(crumb) : folderLabel(baseName(crumb))} className="min-w-0 truncate text-text-secondary">{isMarkdownPath(crumb) ? baseName(crumb) : folderLabel(baseName(crumb))}</span>
            : <Link to="/knowledge" search={{ path: crumb }} title={folderLabel(baseName(crumb))} className="max-w-36 shrink-0 truncate hover:text-primary">{folderLabel(baseName(crumb))}</Link>}
        </Fragment>
      ))}
    </nav>
  )
}

/** 知识库每一页顶上的同一条：固定在滚动区外面，不会挡住大纲跳转和光标行；文件夹、文档、动态都放在同一个位置，切换时不跳 */
function KnowledgeBar({ children, actions, compact }: { children: React.ReactNode; actions?: React.ReactNode; compact?: boolean }) {
  return (
    <div className="shrink-0 border-b border-border/50 bg-background">
      <div className={cn("flex min-h-11 w-full items-center justify-between", compact ? "flex-wrap gap-1 px-3 py-1" : "gap-3 px-5 sm:px-8")}>
        {children}
        {actions}
      </div>
    </div>
  )
}

/** 文档阅读画布外框：表格、Mermaid 与代码块可展开至 max-w-5xl，正文与头部保持 max-w-3xl 舒适行宽 */
const knowledgeContent = "mx-auto w-full max-w-5xl px-6 sm:px-10"
const knowledgeProse = "w-full max-w-3xl"

/** 正文是否自己以一级标题开头（跳过可选 YAML frontmatter） */
const startsWithTitle = (markdown: string) => /^\s*(?:---\r?\n[\s\S]*?\r?\n---\r?\n\s*)?# +\S/.test(markdown)

/** 路径所在的 Stand：目录最深的那个 */
function owningStand(path: string, stands: Stand[]) {
  return stands.filter((stand) => stand.path === "" || path === stand.path || path.startsWith(`${stand.path}/`))
    .sort((a, b) => b.path.length - a.path.length)[0]
}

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
  const label = kind === "file" ? baseName(path) : folderLabel(baseName(path))
  return input("w-56 text-xs text-text-primary") ?? (
    <button type="button" title="点击重命名" onClick={start}
      className="-mx-1 min-w-0 max-w-full cursor-text truncate rounded px-1 text-text-secondary hover:bg-surface-muted">
      {label}
    </button>
  )
}

type KnowledgeViewProps = { path: string } & (
  | { onOpen: (path: string) => void; menuOf?: never; onRelocated?: never }
  | { onOpen?: never; menuOf: (entry: MenuEntry) => MenuItem[]; onRelocated: (from: string, to: string) => void }
)

// 窗格导航只替换本窗格的内容，离开确认由工作区处理。
export function KnowledgePane({ path, onOpen }: { path: string; onOpen: (path: string) => void }) {
  return isMarkdownPath(path)
    ? <KnowledgeDocumentView key={path} path={path} onOpen={onOpen} />
    : <KnowledgeFolderView key={path} path={path} onOpen={onOpen} />
}

function PaneCrumbs({ path, onOpen }: { path: string; onOpen: (path: string) => void }) {
  return <nav aria-label="当前位置" className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto text-xs text-text-muted">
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

/** 一个文件夹（或 Stand 的目录）里的一层内容 */
function KnowledgeFolderView({ path, onRelocated, menuOf, onOpen }: KnowledgeViewProps) {
  const heading = useId()
  const dir = useTreeDir(path)
  const stands = useStands()
  const stand = stands.find((item) => item.path === path)
  const missing = dir.error instanceof ApiError && dir.error.status === 404
  const title = path === "" ? "全部" : stand ? stand.name : folderLabel(baseName(path))
  const entry: MenuEntry = { kind: stand ? "stand" : "folder", name: baseName(path), path }
  const [action, setAction] = useState<KnowledgeAction | null>(null)
  const [creating, setCreating] = useState<TreeCreate | null>(null)
  const isMemoryFolder = baseName(path).toLowerCase() === "memory"
  return (
    <section aria-labelledby={heading} className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      <KnowledgeBar compact={!!onOpen} actions={!missing && !dir.error && (onOpen
        ? <NewButtons parent={path} onCreate={setCreating} onAction={setAction} />
        : <MenuButton label="这个文件夹的更多操作" menuLabel="目录操作" items={menuOf(entry)} icon={MoreHorizontal} align="right" />
      )}>
        {onOpen ? <PaneCrumbs path={path} onOpen={onOpen} /> : path === "" ? <span className="text-xs text-text-muted">全部</span> : <Location path={path} onRelocated={missing ? undefined : onRelocated} />}
      </KnowledgeBar>
      {onOpen && <>
        {creating && <TreeCreateInput key={creating.kind} {...creating} onDone={() => setCreating(null)} onCreated={onOpen} />}
        <KnowledgeActionDialog action={action} onClose={() => setAction(null)} onCreated={onOpen} />
      </>}
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className={onOpen ? "px-2 pb-16 pt-2" : `${knowledgeContent} pb-16 pt-6`}>
          <div className={knowledgeProse}>
            {dir.isLoading ? (
              <>
                <h1 id={heading} className="sr-only">{title}</h1>
                <p className="text-sm text-text-muted">读取中…</p>
              </>
            ) : missing ? (
              <>
                <h1 id={heading} className="sr-only">{title}</h1>
                <p className="text-sm text-text-muted">这个文件夹不存在，可能已被重命名或移走。</p>
              </>
            ) : dir.error ? (
              <>
                <h1 id={heading} className="sr-only">{title}</h1>
                <p role="alert" className="text-sm text-destructive">读取失败：{dir.error instanceof Error ? dir.error.message : String(dir.error)}</p>
              </>
            ) : dir.entries.length === 0 ? (
              <div className="flex flex-col items-center justify-center py-28 text-center">
                <div className="grid size-11 place-items-center rounded-xl bg-surface-muted/70 text-text-muted">
                  <FolderOpen className="size-5" aria-hidden />
                </div>
                <h1 id={heading} className="mt-4 text-base font-medium text-text-primary">{title}</h1>
                <p className="mt-1 text-sm text-text-muted">还没有内容</p>
                <p className="mt-1.5 text-xs text-text-subtle">
                  {isMemoryFolder ? "Stand 积累的记忆会存放在这里" : onOpen ? "可在右上角新建或导入文档" : "可在左侧目录树点「+」新建文档，或从右上角「⋯」导入"}
                </p>
              </div>
            ) : (
              <div className="space-y-3">
                <header className="flex items-baseline gap-2 px-2.5">
                  <h1 id={heading} className="text-lg font-semibold text-text-primary">{title}</h1>
                  <span className="text-xs tabular-nums text-text-subtle">{dir.entries.length} 项</span>
                </header>
                <ul aria-label="文件夹内容" className="space-y-0.5">
                  {dir.entries.map((item) => (
                    <li key={item.path}>
                      <Link to="/knowledge" search={{ path: item.path }}
                        onClick={onOpen ? event => { event.preventDefault(); onOpen(item.path) } : undefined}
                        className="flex min-w-0 items-center gap-3 rounded-lg px-2.5 py-2.5 hover:bg-surface-muted">
                        <EntryIcon entry={item} />
                        <span className="min-w-0 flex-1 truncate text-sm font-medium">{entryName(item)}</span>
                        <span className="shrink-0 text-xs text-text-muted">{item.kind === "stand" ? "Stand" : item.kind === "folder" ? "文件夹" : ""}</span>
                        <ChevronRight className="size-3.5 shrink-0 text-text-muted" aria-hidden />
                      </Link>
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </div>
        </div>
      </div>
    </section>
  )
}

function KnowledgeDocumentView({ path, onRelocated, menuOf, onOpen }: KnowledgeViewProps) {
  const heading = useId()
  const client = useQueryClient()
  const file = useTreeFile(path)
  const save = useSaveTreeFile()
  const sharedRefs = useSharedKnowledge().data?.refs ?? []
  const sharedDoc = sharedRefs.some((ref) => Boolean(ref.path) && (path === ref.path || path.startsWith(`${ref.path}/`)))
  const pending = usePendingProposals()
  const proposals = useMemo(() => pending.filter((proposal) => proposal.path === path), [pending, path])
  // 文件还不存在：刚定下路径的新文档，直接进编辑，第一次保存时建出来（重新拉取期间不把陈旧 404 当不存在）
  const missing = !file.isFetching && file.error instanceof ApiError && file.error.status === 404
  const markdown = file.data?.content ?? ""
  const title = documentTitle(path)
  // 默认只读渲染（完整 GFM + 外部导入清洗）；切到编辑态用源码编辑，切走未保存内容留在本窗口草稿里
  // 同一路径可以在多个窗格独立编辑。工作区草稿跟随窗格，不读写独立知识库页按路径保留的草稿。
  const kept = useRef(onOpen ? undefined : useKnowledgeDrafts.getState().drafts[path])
  const keep = onOpen ? undefined : useKnowledgeDrafts.getState().keep
  const base = useRef<{ content: string; etag?: string }>(kept.current?.base ?? { content: "" })
  const [editing, setEditing] = useState(!!kept.current)
  const [saving, setSaving] = useState(false)
  const [conflict, setConflict] = useState<TreeFile>()
  const [historyOpen, setHistoryOpen] = useState(false)
  const [docCCOpen, setDocCCOpen] = useState(false)
  const mountedRef = useRef(true)
  useEffect(() => {
    mountedRef.current = true
    return () => { mountedRef.current = false }
  }, [])
  const versionable = path !== ABOUT_YOU_PATH && !file.data?.unversioned && !missing
  const docCC = useKnowledgeDocCC({ path }, versionable && !!file.data)
  const activeDocCCCount = (docCC.data?.cc ?? []).filter((rule) => rule.state === "active").length
  const [draft, setDraft] = useState<string | null>(kept.current?.content ?? null)
  const unsaved = draft !== null
  const value = draft ?? markdown
  const written = useRef(value)
  if (missing && !editing) setEditing(true)
  // 没有未保存改动时，跟着最新读到的版本同步（历史恢复、Stand 提案入库、外部改盘后自动更新）
  if (draft === null) {
    base.current = { content: markdown, etag: file.data?.etag }
    written.current = markdown
  }
  const write = (content: string) => {
    written.current = content
    if (content === base.current.content) {
      setDraft(null)
      keep?.(path, null)
      return
    }
    setDraft(content)
    keep?.(path, { content, base: base.current })
  }
  const resetTo = (content: string, etag?: string) => {
    setConflict(undefined)
    base.current = { content, etag }
    written.current = content
    setDraft(null)
    keep?.(path, null)
  }
  const startEditing = () => {
    if (editing || file.isLoading || (file.error && !missing)) return
    setEditing(true)
  }
  const cancelEditing = () => {
    resetTo(markdown, file.data?.etag)
    setEditing(false)
  }

  const [readHeadings, setReadHeadings] = useState<{ title: string; level: number; element: HTMLHeadingElement }[]>([])
  const [active, setActive] = useState(0)
  const docked = useOutlineDock((state) => state.docked)
  const setDocked = useOutlineDock((state) => state.setDocked)
  const editor = useRef<KnowledgeEditorHandle>(null)
  const scrollRef = useRef<HTMLDivElement>(null)
  const scrollRaf = useRef(0)
  const scrollLockUntil = useRef(0)
  useLayoutEffect(() => {
    if (conflict && scrollRef.current) scrollRef.current.scrollTop = 0
  }, [conflict])

  useLayoutEffect(() => {
    if (editing) {
      setReadHeadings([])
      return
    }
    const rawElements = scrollRef.current?.querySelectorAll<HTMLHeadingElement>("[data-doc-body] :is(h1, h2, h3, h4, h5, h6)")
    const elements = rawElements ? Array.from(rawElements).filter((el) => !el.closest("[data-mermaid-svg]")) : []
    if (!elements.length) {
      setReadHeadings([])
      return
    }
    const depths = elements.map((el) => Number(el.tagName.slice(1)))
    const minDepth = Math.min(...depths)
    setReadHeadings(elements.map((element, idx) => {
      element.tabIndex = -1
      return {
        title: (element.textContent ?? "").trim(),
        level: Math.min(depths[idx] - minDepth, 3),
        element,
      }
    }))
  }, [value, editing, file.data])

  const editHeadings = useMemo(() => (editing ? sourceHeadings(value) : []), [editing, value])
  const outlineItems = editing
    ? editHeadings.map(({ title: heading, level, offset }, index) => ({
      title: heading,
      level,
      go: () => {
        setActive(index)
        editor.current?.jumpTo(offset)
      },
    }))
    : readHeadings.map(({ title: heading, level, element }, index) => ({
      title: heading,
      level,
      go: () => {
        scrollLockUntil.current = Date.now() + 500
        setActive(index)
        element.scrollIntoView({ block: "start" })
        element.focus({ preventScroll: true })
      },
    }))
  const hasOutline = !onOpen && outlineItems.length >= 2
  const activeIndex = outlineItems.length ? Math.min(active, outlineItems.length - 1) : -1

  // 正文有 # 一级标题时（或尚未读完时）不画顶上的文件名大标题，避免加载时闪一下或与正文重复
  const ready = missing || !!file.data || draft !== null
  const titled = !ready || editing || startsWithTitle(value)

  useEffect(() => () => { if (scrollRaf.current) cancelAnimationFrame(scrollRaf.current) }, [])
  const onScroll = () => {
    if (editing || !hasOutline || !docked || scrollRaf.current) return
    scrollRaf.current = requestAnimationFrame(() => {
      scrollRaf.current = 0
      if (Date.now() < scrollLockUntil.current) return
      const el = scrollRef.current
      if (!el || !readHeadings.length) return
      if (el.scrollTop <= 8) {
        setActive(0)
        return
      }
      if (el.scrollTop + el.clientHeight >= el.scrollHeight - 8) {
        setActive(readHeadings.length - 1)
        return
      }
      const top = el.getBoundingClientRect().top + 32
      let next = 0
      for (let i = 0; i < readHeadings.length; i++) {
        if (readHeadings[i].element.getBoundingClientRect().top <= top) next = i
        else break
      }
      setActive(next)
    })
  }

  const checkConflict = async (creating: boolean) => {
    const latest = await file.refetch()
    if (creating && latest.error instanceof ApiError && latest.error.status === 404) return false
    if (!mountedRef.current) return true
    if (latest.isSuccess && latest.data.etag) setConflict(latest.data)
    else errorToast("未能读取最新版本。草稿已保留，请稍后再试。")
    return true
  }

  const saveDraft = async (overwrite?: TreeFile) => {
    if (saving || (conflict && !overwrite)) return false
    const content = written.current
    if (!missing && !unsaved && !overwrite && content === base.current.content) {
      setEditing(false)
      return true
    }
    setSaving(true)
    try {
      // 新文档只有路径，另一个窗格可能已先保存同名文件。
      const ifMatch = overwrite?.etag ?? base.current.etag
      if (!ifMatch && await checkConflict(true)) return false
      const res = await save.mutateAsync({ path, content, ifMatch })
      // 保存期间切走又重进了同一文档，只清理本次写入的草稿。
      if (keep && useKnowledgeDrafts.getState().drafts[path]?.content === content) keep(path, null)
      changedToast("已保存", res)
      if (!mountedRef.current) return true
      setConflict(undefined)
      base.current = { content, etag: res.etag }
      if (written.current !== content) {
        write(written.current)
        return false
      }
      setDraft(null)
      setEditing(false)
      return true
    } catch (error) {
      if (error instanceof ApiError && error.status === 409) {
        errorToast("文档已被别处修改，请对照最新版本后再保存")
        await checkConflict(false)
      } else errorToast(error instanceof Error ? error.message : "保存失败")
      return false
    } finally {
      if (mountedRef.current) setSaving(false)
    }
  }
  usePaneEditor(editing && (missing || unsaved || conflict || saving) ? {
    kind: "document", path, saving, save: saveDraft, discard: cancelEditing,
  } : undefined)

  const fileEntry: MenuEntry = { kind: "file", name: baseName(path), path }

  // 三栏：左边目录，中间顶栏固定在滚动区上方、正文按舒适阅读宽度居中，右边大纲贴边、整高、可收起
  return (
    <div className="flex min-h-0 min-w-0 flex-1">
      <article aria-labelledby={heading} className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
        {/* 顶上一条固定在滚动区外，不遮挡大纲跳转和光标行 */}
        <KnowledgeBar compact={!!onOpen} actions={
          editing ? (
            <div className="flex shrink-0 items-center gap-1">
              {!onOpen && <span className="mr-1 text-xs text-text-subtle">{unsaved ? "未保存 · ⌘S 保存" : "⌘S 保存 · Esc 取消"}</span>}
              {!missing && (
                <Button type="button" variant="ghost" size="sm" disabled={saving || !file.data} onClick={cancelEditing}>
                  {unsaved ? "放弃" : "取消"}
                </Button>
              )}
              <Button type="button" size="sm" disabled={saving || !!conflict} onClick={() => void saveDraft()}>保存</Button>
            </div>
          ) : (
            <div className="flex shrink-0 items-center gap-1">
              {versionable && (
                <>
                  <Button type="button" variant="ghost" size="sm" disabled={file.isLoading || !!file.error || !file.data} onClick={() => setDocCCOpen(true)}>
                    <Bell className="size-3.5" aria-hidden />
                    变化触发{activeDocCCCount > 0 ? ` ${activeDocCCCount}` : ""}
                  </Button>
                  <Button type="button" variant="ghost" size="sm" disabled={file.isLoading || !!file.error || !file.data} onClick={() => setHistoryOpen(true)}>
                    <History className="size-3.5" aria-hidden />历史
                  </Button>
                </>
              )}
              <Button type="button" variant="ghost" size="sm" className="shrink-0" disabled={file.isLoading || !!file.error}
                title="编辑" onClick={startEditing}>
                <Pencil className="size-3.5" aria-hidden />编辑
              </Button>
              {menuOf && !missing && file.data && (
                <MenuButton label="这份文档的更多操作" menuLabel="文档操作" items={menuOf(fileEntry)} icon={MoreHorizontal} align="right" />
              )}
            </div>
          )
        }>
          {onOpen ? <PaneCrumbs path={path} onOpen={onOpen} /> : path === ABOUT_YOU_PATH ? <p className="text-xs text-text-muted">所有 Stand 共用</p> : <Location path={path} onRelocated={missing ? undefined : onRelocated} />}
        </KnowledgeBar>
        <div ref={scrollRef} onScroll={onScroll} className="min-h-0 flex-1 overflow-y-auto">
          <div className={onOpen ? "space-y-4 px-3 pb-16 pt-2" : `${knowledgeContent} space-y-4 pb-20 pt-6`}>
            <PendingProposals proposals={proposals} />
            <header className={`${knowledgeProse} space-y-2`}>
              <h1 id={heading} className={titled ? "sr-only" : "break-words text-[26px] font-bold leading-9 tracking-tight text-text-primary"}>
                {title}
              </h1>
              {(sharedDoc || (file.data && !file.data.unversioned)) && (
                <div className="has-[p]:border-b has-[p]:border-border/50 has-[p]:pb-3 has-[[data-shared-badge]]:border-b has-[[data-shared-badge]]:border-border/50 has-[[data-shared-badge]]:pb-3">
                  {file.data && !file.data.unversioned ? (
                    <DocumentOrigin
                      path={path}
                      badge={sharedDoc ? (
                        <span data-shared-badge className="inline-flex items-center gap-1 rounded-full bg-primary-soft px-2 py-0.5 text-[11px] font-medium leading-4 text-primary">
                          <MessagesSquare className="size-3" aria-hidden />
                          所有对话可用
                        </span>
                      ) : null}
                    />
                  ) : sharedDoc ? (
                    <div className="flex flex-wrap items-center gap-2">
                      <span data-shared-badge className="inline-flex items-center gap-1 rounded-full bg-primary-soft px-2 py-0.5 text-[11px] font-medium leading-4 text-primary">
                        <MessagesSquare className="size-3" aria-hidden />
                        所有对话可用
                      </span>
                    </div>
                  ) : null}
                </div>
              )}
            </header>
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
              <div className={knowledgeProse}>
                <KnowledgeEditor key={path} ref={editor} ariaLabel={`编辑${title}`} value={value} onChange={write} onSave={() => void saveDraft()}
                  onCancel={missing || saving ? undefined : cancelEditing} />
              </div>
            ) : file.isLoading ? (
              <p className="text-sm text-text-muted">读取中…</p>
            ) : file.error ? (
              <p role="alert" className="text-sm text-destructive">读取失败：{file.error instanceof Error ? file.error.message : String(file.error)}</p>
            ) : value.trim() ? (
              <KnowledgeMarkdown content={value} className="kb-doc-canvas" />
            ) : (
              <button type="button" onClick={startEditing} className="cursor-pointer text-sm text-text-muted hover:text-primary">
                还没写，点这里开始写
              </button>
            )}
          </div>
        </div>
        {docCCOpen && file.data && <KnowledgeDocCCDialog path={path} onClose={() => setDocCCOpen(false)} />}
        {historyOpen && file.data && (
          <KnowledgeHistoryDialog
            path={path}
            current={file.data}
            onRestored={(restored) => {
              client.setQueryData(standKeys.treeFile(path), restored)
              resetTo(restored.content, restored.etag)
              setEditing(false)
            }}
            onClose={() => setHistoryOpen(false)}
          />
        )}
      </article>
      {hasOutline && (docked ? (
        <aside aria-label="大纲" className="hidden w-52 shrink-0 flex-col border-l border-border/50 bg-background xl:flex">
          <div className="flex h-11 shrink-0 items-center justify-between pl-4 pr-2">
            <h2 className="text-xs font-medium text-text-subtle">大纲</h2>
            <button type="button" title="收起大纲" aria-label="收起大纲" onClick={() => setDocked(false)}
              className="rounded p-1 text-text-muted hover:bg-surface-muted hover:text-text-primary">
              <PanelRightClose className="size-3.5" aria-hidden />
            </button>
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto px-3 pb-24 pt-1">
            <OutlineList items={outlineItems} active={activeIndex} />
          </div>
        </aside>
      ) : (
        <div className="hidden w-10 shrink-0 flex-col items-center border-l border-border/50 bg-background pt-2 xl:flex">
          <button type="button" title="展开大纲" aria-label="展开大纲" onClick={() => setDocked(true)}
            className="rounded p-1.5 text-text-muted hover:bg-surface-muted hover:text-text-primary">
            <ListTree className="size-4" aria-hidden />
          </button>
        </div>
      ))}
    </div>
  )
}

/** 大纲条目：轻竖线导轨，当前小节高亮左边框和文字，点了平滑跳到对应位置 */
function OutlineList({ items, active }: { items: { title: string; level: number; go: () => void }[]; active: number }) {
  return (
    <nav aria-label="本页大纲">
      <ol className="border-l border-border/70">
        {items.map(({ title, level, go }, index) => (
          <li key={index}>
            <button type="button" title={title} aria-current={active === index ? "location" : undefined} onClick={go}
              style={{ paddingInlineStart: `${0.75 + Math.min(level, 3) * 0.7}rem` }}
              className="-ml-px block w-full cursor-pointer truncate border-l-2 border-transparent py-1 pr-2 text-left text-xs leading-5 text-text-muted transition-colors hover:border-border-strong hover:text-text-primary aria-[current=location]:border-primary aria-[current=location]:font-medium aria-[current=location]:text-primary">
              {title}
            </button>
          </li>
        ))}
      </ol>
    </nav>
  )
}

/** 洗掉标题里的行内 Markdown 语法与导出残留的行内 HTML 标签，大纲里只留可读文字 */
function cleanHeadingTitle(raw: string) {
  return raw
    .replace(/!?\[([^\]]+)\]\([^)]+\)/g, "$1")
    .replace(/\[\^[^\s\]]+\]/g, "")
    .replace(/<\/?[a-z][^>]*>/gi, "")
    .replace(/(\*\*|__|~~|==)(.+?)\1/g, "$2")
    .replace(/(`|\*|_)(.+?)\1/g, "$2")
    .replace(/\\([\\`*_{}[\]()#+\-.!~=|])/g, "$1")
    .replace(/\s+/g, " ")
    .trim()
}

/** 从 Markdown 原文里找小标题（跳过代码块与开头 frontmatter），按文档里最浅的标题级数算相对缩进。 */
function sourceHeadings(text: string) {
  const raw: { title: string; depth: number; offset: number }[] = []
  const lines = text.split("\n")
  let fenced = false
  let fenceChar = ""
  let fenceLen = 0
  let offset = 0
  let start = 0
  if (lines[0]?.trim() === "---") {
    for (let i = 1; i < Math.min(lines.length, 100); i++) {
      if (lines[i].trim() === "---") {
        for (let k = 0; k <= i; k++) offset += lines[k].length + 1
        start = i + 1
        break
      }
    }
  }
  for (let i = start; i < lines.length; i++) {
    const line = lines[i]
    const fence = /^\s*(`{3,}|~{3,})/.exec(line)
    if (fence) {
      if (!fenced) {
        const rest = line.slice(fence[0].length)
        if (!(fence[1][0] === "`" && rest.includes("`"))) {
          fenced = true
          fenceChar = fence[1][0]
          fenceLen = fence[1].length
        }
      } else if (
        fence[1][0] === fenceChar &&
        fence[1].length >= fenceLen &&
        /^\s*(`{3,}|~{3,})\s*$/.test(line)
      ) {
        fenced = false
        fenceChar = ""
        fenceLen = 0
      }
      offset += line.length + 1
      continue
    }
    const match = fenced ? null : /^(#{1,6})\s+(.+?)\s*#*\s*$/.exec(line)
    if (match) raw.push({ title: cleanHeadingTitle(match[2]) || match[2], depth: match[1].length, offset })
    offset += line.length + 1
  }
  if (!raw.length) return []
  const base = Math.min(...raw.map((item) => item.depth))
  return raw.map(({ title, depth, offset: pos }) => ({ title, level: Math.min(depth - base, 3), offset: pos }))
}
