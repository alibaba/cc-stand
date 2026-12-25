import { useCallback, useEffect, useRef, useState, type DragEvent, type ReactNode } from "react"
import { Link } from "@tanstack/react-router"
import { ChevronRight, Clock, ExternalLink, FilePlus, FileText, Folder, FolderInput, FolderOpen, FolderPlus, Import, LibraryBig, Pencil, Trash2, UserPlus, UserRound } from "lucide-react"
import { toast } from "sonner"
import { ApiError } from "@/api/client"
import {
  useCreateTreeNode, useMoveTreeNode, useOpenKnowledge, useRemoveKnowledge, useRenameTreeNode, useTreeDir, useUnremoveKnowledge, type TreeEntry,
} from "@/api/stands"
import { StandAvatar } from "@/components/stand-avatar"
import { Menu, MenuButton, type MenuItem, type MenuPosition } from "@/components/ui/menu"
import { errorToast } from "@/lib/error-toast"
import { isIMEComposing } from "@/lib/ime"
import { cn } from "@/lib/utils"
import { useStands } from "./api"
import { folderLabel } from "./knowledge"
import type { KnowledgeAction } from "./KnowledgeDialogs"
import { sidebarRow } from "./layout"
import { ABOUT_YOU_PATH, ancestorPaths, baseName, changedToast, entryLabel, parentPath, treeErrorToast, withMarkdownExt } from "./paths"

type Item = Pick<TreeEntry, "kind" | "path" | "name" | "id">

/** 左侧目录里正在输入名字的那一行 */
export type TreeEdit = { type: "file" | "folder"; parent: string } | { type: "rename"; entry: Item }

/** 目录里的操作要页面配合的部分 */
export interface TreeActions {
  /** 在某个文件夹里新建，或给某一项改名：在左侧原地输入 */
  edit: (edit: TreeEdit) => void
  /** 要弹窗的操作：移动、导入、新建 Stand */
  dialog: (action: KnowledgeAction) => void
  /** 打开一项；fresh 表示刚新建，文档直接进编辑 */
  open: (path: string, fresh?: boolean) => void
  relocated: (from: string, to: string) => void
  removed: (path: string) => void
}

export const documentTitle = (path: string) => entryLabel(path, baseName(path).replace(/\.md$/i, ""))

export const entryName = (entry: Pick<TreeEntry, "kind" | "path" | "name">) =>
  entry.kind === "file" ? documentTitle(entry.path) : entry.kind === "folder" ? folderLabel(entry.name) : entry.name

/** 文件夹和 Stand 排在文档前面 */
export const foldersFirst = (entries: TreeEntry[]) => [...entries.filter((entry) => entry.kind !== "file"), ...entries.filter((entry) => entry.kind === "file")]

export function EntryIcon({ entry, className = "size-4" }: { entry: Item; className?: string }) {
  const stand = useStands().find(({ id }) => id === entry.id)
  if (entry.kind === "stand") return <StandAvatar name={stand?.name ?? entry.name} character={stand?.character} className={cn(className, "size-5")} />
  if (entry.kind === "folder") return <Folder className={cn(className, "shrink-0 text-text-muted")} aria-hidden />
  if (entry.path === ABOUT_YOU_PATH) return <UserRound className={cn(className, "shrink-0 text-text-muted")} aria-hidden />
  return <FileText className={cn(className, "shrink-0 text-text-muted")} aria-hidden />
}

/** 一项能做的操作；左侧的右键、「⋯」和右侧页面的「⋯」用的是同一份 */
export function useEntryMenu(actions: TreeActions) {
  const local = useOpenKnowledge()
  const remove = useRemoveKnowledge()
  const unremove = useUnremoveKnowledge()

  const show = (path: string, reveal: boolean) => local.mutate({ path, reveal }, { onError: (error) => errorToast(error.message) })
  // 用 mutateAsync：删完这一行或这一页就不在了，mutate 的回调不会再执行
  const undo = async (trashId: string) => {
    try {
      const restored = await unremove.mutateAsync(trashId)
      changedToast("已撤销删除", restored)
      actions.open(restored.path)
    } catch (error) {
      treeErrorToast("撤销", error)
    }
  }
  const drop = async (entry: Item) => {
    try {
      const { trash_id } = await remove.mutateAsync(entry.path)
      actions.removed(entry.path)
      toast.success(`已删除「${entryName(entry)}」`, { duration: 10_000, action: { label: "撤销", onClick: () => void undo(trash_id) } })
    } catch (error) {
      if (error instanceof ApiError && error.status === 400) errorToast("里面有 Stand 或它在用的文件，不能在这里删除")
      else treeErrorToast("删除", error)
    }
  }

  return (entry: Item): MenuItem[] => {
    if (entry.path === ABOUT_YOU_PATH) return [
      { label: "用本地应用打开", icon: ExternalLink, onSelect: () => show(entry.path, false) },
      { label: "在文件夹中显示", icon: FolderOpen, onSelect: () => show(entry.path, true) },
    ]
    const inside: MenuItem[] = entry.kind === "file" ? [] : [
      { label: "新建文档", icon: FilePlus, onSelect: () => actions.edit({ type: "file", parent: entry.path }) },
      { label: "新建文件夹", icon: FolderPlus, onSelect: () => actions.edit({ type: "folder", parent: entry.path }) },
      { label: "导入文档…", icon: Import, onSelect: () => actions.dialog({ type: "import", parent: entry.path }) },
      ...(entry.kind === "stand" ? [{ label: "新建下级 Stand…", icon: UserPlus, onSelect: () => actions.dialog({ type: "stand", parent: entry.path }) }] : []),
    ]
    if (entry.path === "") return [...inside, "separator", { label: "在文件夹中显示", icon: FolderOpen, onSelect: () => show("", true) }]
    return [
      ...inside, ...(inside.length ? ["separator" as const] : []),
      { label: "改名", icon: Pencil, onSelect: () => actions.edit({ type: "rename", entry }) },
      { label: "移动到…", icon: FolderInput, onSelect: () => actions.dialog({ type: "move", entry }) },
      "separator",
      ...(entry.kind === "file" ? [{ label: "用本地应用打开", icon: ExternalLink, onSelect: () => show(entry.path, false) }] : []),
      { label: "在文件夹中显示", icon: FolderOpen, onSelect: () => show(entry.path, true) },
      // Stand 的删除牵涉到交给它的规则，不在这里做
      ...(entry.kind === "stand" ? [] : ["separator" as const, { label: "删除", icon: Trash2, destructive: true, onSelect: () => void drop(entry) }]),
    ]
  }
}

const rootEntry: Item = { kind: "stand", name: "全部", path: "", id: "root" }
const dragType = "application/x-cc-stand-path"

/** 左侧目录：浏览，以及新建、改名、移动、删除。here 是当前所在的文件夹，顶上的新建按钮建在这里 */
export function KnowledgeTree({ selected, here, edit, onEditDone, actions }: {
  /** 当前打开的路径；在「最近」时没有 */
  selected?: string
  here: string
  edit: TreeEdit | null
  onEditDone: () => void
  actions: TreeActions
}) {
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set(ancestorPaths(selected ?? "")))
  const expand = useCallback((paths: string[]) => setExpanded((current) => {
    const missing = paths.filter((path) => !current.has(path))
    return missing.length ? new Set([...current, ...missing]) : current
  }), [])
  useEffect(() => expand(ancestorPaths(selected ?? "")), [selected, expand])
  // 要输入名字的那一行得看得见：把它所在的文件夹展开
  const editing = edit && (edit.type === "rename" ? parentPath(edit.entry.path) : edit.parent)
  useEffect(() => { if (editing) expand(ancestorPaths(editing)) }, [editing, expand])
  const toggle = useCallback((path: string) => setExpanded((current) => {
    const next = new Set(current)
    if (!next.delete(path)) next.add(path)
    return next
  }), [])

  const menuOf = useEntryMenu(actions)
  const [menu, setMenu] = useState<{ entry: Item; at: MenuPosition } | null>(null)
  const move = useMoveTreeNode()
  const [dropPath, setDropPath] = useState<string | null>(null)
  const dragging = useRef<string | null>(null)

  /** 能放进 target 的才高亮：不是自己、不在自己里面、也不是原来就在的文件夹 */
  const accepts = (target: string) => {
    const from = dragging.current
    return from !== null && target !== from && !target.startsWith(`${from}/`) && parentPath(from) !== target
  }
  const dropTarget = (target: string) => ({
    onDragOver: (event: DragEvent) => {
      event.stopPropagation()
      if (!accepts(target)) return setDropPath(null)
      event.preventDefault()
      setDropPath(target)
    },
    onDrop: (event: DragEvent) => {
      event.preventDefault()
      event.stopPropagation()
      setDropPath(null)
      const from = dragging.current
      if (from === null || !accepts(target)) return
      move.mutate({ path: from, new_parent: target }, {
        onSuccess: (moved) => {
          changedToast(`已移到${target || "根目录"}`, moved)
          actions.relocated(from, moved.path)
        },
        onError: (error) => treeErrorToast("移动", error),
      })
    },
  })

  const row = (entry: Item, children: ReactNode, extra?: ReactNode) => (
    <div
      onContextMenu={(event) => { event.preventDefault(); setMenu({ entry, at: { x: event.clientX, y: event.clientY } }) }}
      {...(entry.kind === "file" ? {} : dropTarget(entry.path))}
      className={cn("group/row flex min-w-0 items-center rounded-md hover:bg-surface-muted has-[a[aria-current=page]]:bg-primary-soft", entry.kind !== "file" && dropPath === entry.path && "bg-primary-soft ring-1 ring-primary/40")}>
      {children}
      <div className={cn("ml-auto flex shrink-0 items-center opacity-0 transition-opacity focus-within:opacity-100 group-hover/row:opacity-100 has-[[aria-expanded=true]]:opacity-100 [@media(hover:none)]:opacity-100")}>
        {extra}
        <MenuButton label={`${entryName(entry)}的更多操作`} items={menuOf(entry)} className="size-6" />
      </div>
    </div>
  )

  const branch = (path: string): ReactNode => (
    <TreeChildren path={path} hasInput={!!edit && edit.type !== "rename" && edit.parent === path}
      input={edit && edit.type !== "rename" && edit.parent === path && <TreeNameInput edit={edit} onDone={onEditDone} actions={actions} />}
      render={(entry) => {
        const isOpen = entry.kind !== "file" && expanded.has(entry.path)
        if (edit?.type === "rename" && edit.entry.path === entry.path) return <TreeNameInput edit={edit} onDone={onEditDone} actions={actions} />
        return <>
          {row(entry, <>
            {entry.kind !== "file" && (
              <button type="button" aria-label={`${isOpen ? "收起" : "展开"}${entry.name}`} aria-expanded={isOpen} onClick={() => toggle(entry.path)}
                className="grid size-6 shrink-0 cursor-pointer place-items-center rounded text-text-muted hover:bg-surface-muted">
                <ChevronRight className={cn("size-3.5 transition-transform", isOpen && "rotate-90")} aria-hidden />
              </button>
            )}
            <Link to="/knowledge" search={{ path: entry.path }} aria-current={selected === entry.path ? "page" : undefined}
              title={entry.path} draggable={entry.path !== ABOUT_YOU_PATH}
              onDragStart={(event) => {
                dragging.current = entry.path
                event.dataTransfer.setData(dragType, entry.path)
                event.dataTransfer.effectAllowed = "move"
              }}
              onDragEnd={() => { dragging.current = null; setDropPath(null) }}
              className={cn(sidebarRow, "min-h-8 flex-1 py-1 hover:bg-transparent aria-[current=page]:bg-transparent", entry.kind === "file" && "ml-6")}>
              <EntryIcon entry={entry} className="size-3.5" />
              <span className="truncate">{entryName(entry)}</span>
            </Link>
          </>, entry.kind !== "file" && (
            <TreeButton label={`在${entryName(entry)}里新建文档`} onClick={() => actions.edit({ type: "file", parent: entry.path })}><FilePlus className="size-3.5" aria-hidden /></TreeButton>
          ))}
          {isOpen && <div className="ml-3 border-l border-border/50 pl-1">{branch(entry.path)}</div>}
        </>
      }} />
  )

  return (
    <nav aria-label="知识库目录" className="flex max-h-[45dvh] shrink-0 flex-col bg-surface-muted/35 px-2 pt-3 sm:max-h-none sm:w-app-sidebar">
      <div className="mb-1 flex items-center gap-0.5 pl-2.5">
        <h2 className="mr-auto text-xs font-medium text-text-muted">知识库</h2>
        <TreeButton label="新建文档" onClick={() => actions.edit({ type: "file", parent: here })}><FilePlus className="size-4" aria-hidden /></TreeButton>
        <TreeButton label="新建文件夹" onClick={() => actions.edit({ type: "folder", parent: here })}><FolderPlus className="size-4" aria-hidden /></TreeButton>
        <TreeButton label="导入文档" onClick={() => actions.dialog({ type: "import", parent: here })}><Import className="size-4" aria-hidden /></TreeButton>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto pb-2 sm:pb-24" {...dropTarget("")}>
        {/* 路由默认把不带参数的链接当成任何参数的前缀：要求参数完全一致才算当前页 */}
        <Link to="/knowledge" search={{}} activeOptions={{ exact: true, includeSearch: true }} className={cn(sidebarRow, "min-h-8 py-1")}>
          <Clock className="size-4 shrink-0 text-text-muted" aria-hidden />最近
        </Link>
        <div className={cn("mb-2 rounded-md", dropPath === "" && "bg-primary-soft ring-1 ring-primary/40")}
          onContextMenu={(event) => { event.preventDefault(); setMenu({ entry: rootEntry, at: { x: event.clientX, y: event.clientY } }) }}>
          <Link to="/knowledge" search={{ path: "/" }} className={cn(sidebarRow, "min-h-8 py-1")}>
            <LibraryBig className="size-4 shrink-0 text-text-muted" aria-hidden />全部
          </Link>
        </div>
        {branch("")}
      </div>
      {menu && <Menu at={menu.at} label={`${entryName(menu.entry)}的操作`} items={menuOf(menu.entry)} onClose={() => setMenu(null)} />}
    </nav>
  )
}

function TreeButton({ label, onClick, children }: { label: string; onClick: () => void; children: ReactNode }) {
  return (
    <button type="button" aria-label={label} title={label} onClick={onClick}
      className="grid size-6 shrink-0 cursor-pointer place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary">
      {children}
    </button>
  )
}

/** 一层目录：每个文件夹展开时才读它 */
function TreeChildren({ path, input, hasInput, render }: { path: string; input: ReactNode; hasInput: boolean; render: (entry: TreeEntry) => ReactNode }) {
  const dir = useTreeDir(path)
  return <>
    {input}
    {dir.isLoading ? <p className="px-2.5 py-1 text-xs text-text-muted">读取中…</p>
      : dir.error ? <p className="px-2.5 py-1 text-xs text-destructive">读取失败</p>
        : dir.entries.length ? <ul>{foldersFirst(dir.entries).map((entry) => <li key={entry.path}>{render(entry)}</li>)}</ul>
          : !hasInput && <p className="px-2.5 py-1 text-xs text-text-muted">还没有内容</p>}
  </>
}

/** 新建和改名时原地输入名字：Enter 或点别处确定，Esc 取消；没成功时留在原处改 */
function TreeNameInput({ edit, onDone, actions }: { edit: TreeEdit; onDone: () => void; actions: TreeActions }) {
  const create = useCreateTreeNode()
  const rename = useRenameTreeNode()
  const file = edit.type === "file" || (edit.type === "rename" && edit.entry.kind === "file")
  const initial = edit.type !== "rename" ? "" : file ? edit.entry.name.replace(/\.md$/i, "") : edit.entry.name
  const [name, setName] = useState(initial)
  const input = useRef<HTMLInputElement>(null)
  const settled = useRef(false) // 已经提交或取消：Enter 之后的失焦不再算一次
  useEffect(() => { input.current?.select() }, [])

  const submit = async () => {
    if (settled.current) return
    settled.current = true
    const value = name.trim()
    if (!value || value === initial) return onDone()
    const full = file ? withMarkdownExt(value) : value
    // 用 mutateAsync：改完名目录会重读，这一行先没了，mutate 的回调不会再执行
    try {
      if (edit.type === "rename") {
        const renamed = await rename.mutateAsync({ path: edit.entry.path, new_name: full })
        changedToast("已改名", renamed)
        onDone()
        actions.relocated(edit.entry.path, renamed.path)
      } else {
        const created = await create.mutateAsync({ parent: edit.parent, name: full, kind: edit.type })
        onDone()
        actions.open(created.path, true)
      }
    } catch (error) {
      treeErrorToast(edit.type === "rename" ? "改名" : edit.type === "file" ? "新建文档" : "新建文件夹", error)
      settled.current = false
      input.current?.focus()
    }
  }

  const label = edit.type === "rename" ? `${entryName(edit.entry)}的新名字` : edit.type === "file" ? "新文档的名字" : "新文件夹的名字"
  return (
    <div className="flex min-h-8 items-center gap-2 py-0.5 pl-[2.125rem] pr-1">
      {edit.type === "rename" ? <EntryIcon entry={edit.entry} className="size-3.5" />
        : edit.type === "file" ? <FileText className="size-3.5 shrink-0 text-text-muted" aria-hidden /> : <Folder className="size-3.5 shrink-0 text-text-muted" aria-hidden />}
      <input ref={input} autoFocus aria-label={label} value={name} placeholder={edit.type === "rename" ? undefined : edit.type === "file" ? "文档名" : "文件夹名"}
        onChange={(event) => setName(event.target.value)} onBlur={() => void submit()}
        onKeyDown={(event) => {
          if (isIMEComposing(event)) return
          if (event.key === "Enter") void submit()
          else if (event.key === "Escape") { settled.current = true; onDone() }
          else return
          event.preventDefault()
        }}
        className="h-7 min-w-0 flex-1 rounded-md bg-surface px-2 text-sm text-text-primary ring-1 ring-primary focus:outline-none" />
    </div>
  )
}
