import { useEffect, useLayoutEffect, useRef, useState, type DragEvent, type KeyboardEvent, type PointerEvent } from "react"
import {
  ArrowDown, ArrowLeft, ArrowRight, ArrowRightLeft, ArrowUp, ChevronDown, Columns2,
  GripVertical, Keyboard, LayoutGrid, LayoutPanelLeft, Maximize2, Minimize2, PanelLeftClose, PanelLeftOpen, PanelsTopLeft,
  PanelTop, Plus, Rows2, SquarePlus, Undo2, X,
} from "lucide-react"
import { Link } from "@tanstack/react-router"
import { usePluginCatalog } from "@/stand/api"
import { useNavLayout } from "@/stand/stands"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { cn } from "@/lib/utils"
import { EmptyTab, iconButton, Menu, NameDialog, resources, TabNameInput, useContextMenu, WorkspaceList, type Edit, type Option } from "./controls"
import { usePaneEditing } from "./editing"
import { arrange, edgeAt, nextSplit, ratioAt, type Separator, type Size } from "./geometry"
import { layoutReducer, loadLayout, paneIds, saveLayout, storageKey, type Edge, type LayoutAction, type LayoutState, type Resource } from "./model"
import { PaneContent } from "./PaneContent"
import { ResourcePicker } from "./ResourcePicker"

type Open = { targetId?: string; edge?: Edge; kind?: Resource["kind"] }
type Drag = { kind: "tab" | "pane"; id: string }
type Target = { id: string; edge: Edge }

const drop = {
  left: ["inset-y-1 left-1 w-1/2", "移到左侧"],
  right: ["inset-y-1 right-1 w-1/2", "移到右侧"],
  top: ["inset-x-1 top-1 h-1/2", "移到上方"],
  bottom: ["inset-x-1 bottom-1 h-1/2", "移到下方"],
  center: ["inset-1", "交换位置"],
}

const shortcuts = {
  KeyO: ["O", "添加窗格"],
  KeyN: ["N", "新建标签"],
  Enter: ["Enter", "最大化或还原"],
  KeyW: ["W", "关闭窗格"],
  KeyZ: ["Z", "撤销关闭"],
  ArrowLeft: ["← / →", "切换窗格"],
  Digit1: ["1 – 9", "切换标签"],
}

function ShortcutHelp({ close }: { close: () => void }) {
  return <Dialog open onOpenChange={open => { if (!open) close() }}>
    <DialogContent className="w-[min(94vw,25rem)]" aria-describedby={undefined}>
      <DialogTitle>工作区快捷键</DialogTitle>
      <div className="mt-3 divide-y divide-border">
        {Object.values(shortcuts).map(([key, title]) => (
          <div key={key} className="flex items-center justify-between py-2 text-sm">
            {title}<kbd className="rounded-md bg-surface-muted px-2 py-1 text-xs text-text-secondary">Ctrl + Alt + {key}</kbd>
          </div>
        ))}
        <div className="flex items-center justify-between py-2 text-sm">
          工作区或窗格菜单<kbd className="rounded-md bg-surface-muted px-2 py-1 text-xs text-text-secondary">Shift + F10</kbd>
        </div>
      </div>
      <p className="mt-3 text-xs text-text-muted">右键或长按工作区、窗格标题栏打开菜单。双击标签或按 F2 改名。双击窗格标题栏最大化，双击分隔线均分。拖到边缘分屏，拖到中心交换位置。</p>
    </DialogContent>
  </Dialog>
}

export function WorkspacePage() {
  const catalog = usePluginCatalog()
  if (catalog.isPending) return <p role="status" className="m-auto text-sm text-text-muted">正在读取插件…</p>
  const plugin = catalog.data?.plugins.find(p => p.id === "workspace")
  if (plugin?.installed && plugin.enabled && plugin.status === "active") return <WorkspaceLayout />

  return (
    <section className="m-auto flex max-w-sm flex-col items-center gap-3 px-5 text-center">
      <span className="rounded-xl bg-primary-soft p-3 text-primary"><PanelsTopLeft size={24} aria-hidden /></span>
      <h1 className="text-lg font-semibold">工作区</h1>
      {catalog.isError ? <>
        <p role="alert" className="text-sm text-text-muted">无法读取插件状态</p>
        <Button onClick={() => void catalog.refetch()}>重试</Button>
      </> : <>
        <p className="text-sm leading-6 text-text-secondary">
          {plugin?.installed ? "工作区已停用。重新启用后可以继续使用已保存的布局。" : "在插件库的「官方示例」中安装工作区，即可把 Stand、对话和知识库放在同一个标签里。"}
        </p>
        <Link to="/plugins" className="mt-1 rounded-md bg-primary px-4 py-2 text-sm font-medium text-primary-foreground">
          {plugin?.installed ? "前往启用" : "打开插件库"}
        </Link>
      </>}
    </section>
  )
}

const collapsedKey = "cc-stand.workspace.sidebar-collapsed"

function WorkspaceLayout() {
  const [layout, setLayout] = useState(loadLayout)
  const paneMenu = useContextMenu()
  const rail = useNavLayout(state => state.rail)
  const [collapsed, setCollapsed] = useState(() => {
    try {
      return localStorage.getItem(collapsedKey) === "true"
    } catch {
      return false
    }
  })
  const [compact, setCompact] = useState(false)
  const [drawer, setDrawer] = useState(false)
  const frame = useRef<HTMLDivElement>(null)
  const [externalChange, setExternalChange] = useState(false)
  const [undo, setUndo] = useState<LayoutState>()
  const { editors, beforeLeave, dialog } = usePaneEditing(layout.panes, id => {
    setLayout(current => layoutReducer(current, { type: "focus", id }))
  })
  const [edit, setEdit] = useState<Edit>()
  const [renaming, setRenaming] = useState<string>()
  const [picker, setPicker] = useState<Open>()
  const [showHelp, setShowHelp] = useState(false)
  const [zoom, setZoom] = useState(false)
  const [drag, setDrag] = useState<Drag>()
  const [target, setTarget] = useState<Target>()
  const [previewTab, setPreviewTab] = useState<string>()
  const [size, setSize] = useState<Size>({ width: window.innerWidth, height: window.innerHeight })
  const [resizing, setResizing] = useState<Separator>()
  const viewport = useRef<HTMLDivElement>(null)
  const canvas = useRef<HTMLDivElement>(null)
  const tabBar = useRef<HTMLDivElement>(null)
  const returnToTab = useRef<number>()
  const visited = useRef(new Set<string>())
  const focus = useRef(new Map<string, HTMLElement>())
  const ws = layout.workspaces.find(space => space.id === layout.activeWorkspaceId)!
  const tab = ws.tabs.find(item => item.id === previewTab) ?? ws.tabs.find(item => item.id === ws.activeTabId)!
  const ids = paneIds(tab.root)
  const active = tab.activePaneId
  const narrow = size.width < 560
  const single = active && ((zoom && !previewTab) || narrow) ? active : undefined
  const scene = arrange(tab.root, size, single)
  const panes = { ...undo?.panes, ...layout.panes }
  const display = Object.values(panes).filter(pane => visited.current.has(pane.id) || scene.panes.has(pane.id))

  useLayoutEffect(() => {
    const node = viewport.current!
    // 以工作区整体宽度决定是否浮出列表，列表自身的开合不会反复触发模式切换。
    const container = frame.current!
    const measure = () => {
      setCompact(container.clientWidth < 840)
      if (container.clientWidth >= 840) setDrawer(false)
      setSize({ width: node.clientWidth, height: node.clientHeight })
    }
    const observer = new ResizeObserver(measure)
    observer.observe(container)
    observer.observe(node)
    measure()
    return () => observer.disconnect()
  }, [])

  useEffect(() => {
    const updated = (event: StorageEvent) => {
      if (event.key === storageKey) setExternalChange(true)
    }
    window.addEventListener("storage", updated)
    return () => window.removeEventListener("storage", updated)
  }, [])

  useEffect(() => {
    if (!resizing && !externalChange) saveLayout(layout)
    for (const id of visited.current) {
      if (layout.panes[id] || undo?.panes[id]) continue
      focus.current.delete(id)
      visited.current.delete(id)
    }
  }, [layout, resizing, undo, externalChange])

  useLayoutEffect(() => {
    scene.panes.forEach((_, id) => visited.current.add(id))
  })
  useLayoutEffect(() => {
    if (active) document.getElementById("pane-" + active)?.scrollIntoView?.({ block: "nearest", inline: "nearest" })
  }, [active, scene.size.width, scene.size.height])
  useLayoutEffect(() => {
    tabBar.current?.querySelector<HTMLElement>('[aria-selected="true"]')?.scrollIntoView?.({ block: "nearest", inline: "nearest" })
  }, [tab.id, size.width])
  useLayoutEffect(() => {
    if (active && !previewTab && returnToTab.current === undefined) focus.current.get(active)?.focus({ preventScroll: true })
  }, [tab.id, previewTab])
  useLayoutEffect(() => {
    if (returnToTab.current === undefined) return
    tabBar.current?.querySelectorAll<HTMLButtonElement>('[role="tab"]')[returnToTab.current]?.focus({ preventScroll: true })
    returnToTab.current = undefined
  }, [renaming, tab.id])

  // 悬停只预览，松手才把目标标签写进布局。拖动经过标签或取消时保持原位。
  const hoveredTab = drag?.kind === "pane" && ws.tabs.find(item => item.id === target?.id)?.id
  useEffect(() => {
    if (!hoveredTab || hoveredTab === tab.id) return
    const timer = setTimeout(() => setPreviewTab(hoveredTab === ws.activeTabId ? undefined : hoveredTab), 400)
    return () => clearTimeout(timer)
  }, [hoveredTab, tab.id, ws.activeTabId])

  function dispatch(action: LayoutAction) {
    if (action.type === "focus" && action.id === active) return
    const closing = ["close", "removeWorkspace", "removeTab"].includes(action.type)
    if (closing || action.type === "changeResource" || (action.type === "open" && action.edge === "center")) {
      // 只处理从布局中消失或被替换的资源。换焦点、切标签和移动都保留原编辑器。
      const next = layoutReducer(layout, action)
      const leaving = Object.values(layout.panes).filter(({ id, resource }) => {
        const dest = next.panes[id]?.resource
        return dest?.kind !== resource.kind || dest.id !== resource.id
      })
      beforeLeave(leaving, closing, () => {
        setUndo(closing ? layout : undefined)
        if (action.type !== "changeResource") setZoom(false)
        setLayout(next)
      })
      return
    }
    if (!["focus", "selectWorkspace", "selectTab"].includes(action.type)) setUndo(undefined)
    if (!["focus", "resize", "renameWorkspace", "renameTab"].includes(action.type)) setZoom(false)
    setLayout(current => layoutReducer(current, action))
  }

  function restore() {
    if (undo) dispatch({ type: "restore", state: undo })
  }

  function newTab(paneID?: string) {
    const name = paneID ? layout.panes[paneID].resource.title : "标签 " + (ws.tabs.length + 1)
    const next = layoutReducer(layout, { type: "addTab", name })
    const tabId = next.workspaces.find(space => space.id === ws.id)!.activeTabId
    dispatch({ type: "restore", state: paneID ? layoutReducer(next, { type: "move", id: paneID, tabId }) : next })
  }

  function focusPane(id: string) {
    dispatch({ type: "focus", id })
    requestAnimationFrame(() => {
      const panel = document.getElementById("pane-" + id)
      const input = focus.current.get(id) ?? panel
      input?.focus({ preventScroll: true })
    })
  }

  useEffect(() => {
    function shortcut(event: globalThis.KeyboardEvent) {
      if (event.isComposing || event.defaultPrevented || picker || showHelp || edit || renaming || drag ||
        document.querySelector('[role="dialog"], [role="menu"]')) return
      if (event.key === "Escape" && zoom) setZoom(false)
      if (!event.ctrlKey || !event.altKey || event.metaKey || event.shiftKey || event.repeat) return
      const index = /^Digit[1-9]$/.test(event.code) ? Number(event.code.slice(-1)) - 1 : -1
      if (ws.tabs[index]) dispatch({ type: "selectTab", id: ws.tabs[index].id })
      else if (event.code === "KeyO") setPicker({})
      else if (event.code === "KeyN") newTab()
      else if (event.code === "KeyW" && active) dispatch({ type: "close", id: active })
      else if (event.code === "KeyZ") restore()
      else if (event.code === "Enter" && !narrow && ids.length > 1) setZoom(!zoom)
      else if (active && (event.code === "ArrowRight" || event.code === "ArrowLeft")) {
        const step = event.code === "ArrowRight" ? 1 : -1
        focusPane(ids[(ids.indexOf(active) + step + ids.length) % ids.length])
      } else return
      event.preventDefault()
    }
    window.addEventListener("keydown", shortcut)
    return () => window.removeEventListener("keydown", shortcut)
  })

  function beginDrag(event: DragEvent, source: Drag) {
    event.dataTransfer.setData("application/x-cc-stand-pane", source.id)
    event.dataTransfer.effectAllowed = "move"
    setDrag(source)
  }
  function clearDrag() {
    setDrag(undefined)
    setTarget(undefined)
    setPreviewTab(undefined)
  }
  function over(event: DragEvent, id: string, edge: Edge) {
    event.preventDefault()
    event.dataTransfer.dropEffect = "move"
    if (target?.id !== id || target.edge !== edge) setTarget({ id, edge })
  }

  // 用插入位置判断是否真的改变了顺序。源标签两侧的空隙都代表原位。
  function tabEdge(event: DragEvent, index: number) {
    const rect = event.currentTarget.getBoundingClientRect()
    const left = event.clientX < rect.left + rect.width / 2
    const gap = left ? index : index + 1
    if (ws.tabs[gap]?.id === drag?.id || ws.tabs[gap - 1]?.id === drag?.id) return
    return left ? "left" : "right"
  }

  function onTabKeys(event: KeyboardEvent, index: number) {
    if (event.key === "F2") {
      event.preventDefault()
      setRenaming(ws.tabs[index].id)
      return
    }
    const delta = event.key === "ArrowRight" ? 1 : event.key === "ArrowLeft" ? -1 : 0
    if (!delta || event.ctrlKey || event.altKey) return
    event.preventDefault()
    const next = (index + delta + ws.tabs.length) % ws.tabs.length
    if (ws.tabs[next].id !== tab.id) returnToTab.current = next
    dispatch({ type: "selectTab", id: ws.tabs[next].id })
  }

  function moveOptions(id: string): Option[] {
    return [
      { label: "移至新标签", icon: SquarePlus, group: "移动窗格", run: () => newTab(id) },
      ...layout.workspaces.flatMap(space => space.tabs.filter(t => t.id !== tab.id).map((t, index) => ({
        label: t.name, group: index === 0 ? (space.id === ws.id ? "当前工作区" : space.name) : undefined,
        ariaLabel: "移至 " + (space.id !== ws.id ? space.name + " / " : "") + t.name,
        icon: PanelTop, run: () => dispatch({ type: "move", id, tabId: t.id, ...nextSplit(t, size) }),
      }))),
    ]
  }

  const paneOptions: Option[] = ids.map((id, index) => {
    const { title, kind } = layout.panes[id].resource
    return { label: title, icon: resources[kind].icon, selected: id === active, run: () => focusPane(id),
      group: !narrow && index === 0 ? "切换窗格" : undefined }
  })
  const presets: Option[] = [
    { label: "均分布局", icon: LayoutGrid, run: () => dispatch({ type: "balance" }) },
    { label: "左右并排", icon: Columns2, run: () => dispatch({ type: "arrange", preset: "columns" }) },
    { label: "上下排列", icon: Rows2, run: () => dispatch({ type: "arrange", preset: "rows" }) },
    { label: "当前窗格居左，其余堆叠", icon: LayoutPanelLeft, run: () => dispatch({ type: "arrange", preset: "main-left" }) },
    ...paneOptions,
  ]

  function resize(event: PointerEvent) {
    if (!resizing || !canvas.current) return
    dispatch({ type: "resize", id: resizing.id,
      ratio: ratioAt(resizing, canvas.current.getBoundingClientRect(), event.clientX, event.clientY) })
  }

  const icons = compact || collapsed
  function toggleList() {
    if (compact) setDrawer(!drawer)
    else {
      setCollapsed(!collapsed)
      try {
        localStorage.setItem(collapsedKey, String(!collapsed))
      } catch {
        // 存储不可用时只在当前页面保留折叠状态。
      }
    }
  }
  const expanded = !icons || drawer
  const Toggle = expanded ? PanelLeftClose : PanelLeftOpen
  const toggleLabel = expanded ? "收起工作区列表" : "展开工作区列表"
  const toggle = <button type="button" aria-label={toggleLabel} aria-expanded={expanded}
    title={expanded ? toggleLabel : toggleLabel + " · " + ws.name} onClick={toggleList}
    className={cn(iconButton, "absolute left-2 z-20 size-9 bg-surface-muted text-text-secondary hover:bg-primary-soft hover:text-primary",
      rail ? "bottom-4" : "bottom-14")}>
    <Toggle size={16} />
  </button>
  const listProps = {
    layout,
    dispatch: (action: LayoutAction) => { setDrawer(false); dispatch(action) },
    edit: (value: Edit) => { setDrawer(false); setEdit(value) },
  }

  return <div ref={frame} className="relative flex min-h-0 min-w-0 flex-1 border-t border-border/60">
    {!drawer && toggle}
    <WorkspaceList {...listProps} mode={icons ? "icons" : "list"} />
    <section aria-label="工作区" className="flex min-h-0 min-w-0 flex-1 flex-col bg-surface-muted/75"
      onDragEnd={clearDrag} onDrop={clearDrag}>
      {externalChange && <div role="status" className="flex flex-wrap items-center gap-3 bg-primary-soft px-3 py-2 text-xs">
        <span className="mr-auto">其他页面更新了布局，此页已暂停自动保存。</span>
        <button className="text-primary hover:underline" onClick={() => window.location.reload()}>载入最新布局</button>
        <button className="text-text-secondary hover:underline" onClick={() => setExternalChange(false)}>用此页布局覆盖</button>
      </div>}
      <div className="flex h-12 shrink-0 items-center gap-1 px-2 sm:gap-2 sm:px-3">
        <div ref={tabBar} role="tablist" aria-label="标签" className="flex min-w-0 items-center overflow-x-auto p-0.5 [scrollbar-width:none]">
          {ws.tabs.map((item, index) => {
            const { id, name, root } = item
            const selected = id === tab.id
            const overTab = target?.id === id
            const editing = renaming === id
            const count = paneIds(root).length
            const badge = count > 0 && <span className={cn("rounded px-1 text-[11px] leading-4 tabular-nums",
              selected ? "bg-primary-soft text-primary" : "text-text-muted")}>{count}</span>
            return (
              <div key={id} draggable={!editing} className="group/tab relative shrink-0 px-1 text-xs"
                onDragStart={e => { if (!editing) beginDrag(e, { kind: "tab", id }) }}
                onDragOver={e => {
                  if (!drag) return
                  if (drag.kind === "pane") {
                    if (id !== ws.activeTabId || !selected) over(e, id, "center")
                    return
                  }
                  const edge = tabEdge(e, index)
                  if (edge) over(e, id, edge)
                  else setTarget(undefined)
                }}
                onDragLeave={event => {
                  if (event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return
                  setTarget(current => current?.id === id ? undefined : current)
                }}
                onDrop={event => {
                  if (!drag || drag.id === id || (drag.kind === "pane" && id === ws.activeTabId)) return
                  event.preventDefault()
                  if (drag.kind === "pane") dispatch({ type: "move", id: drag.id, tabId: id, ...nextSplit(item, size) })
                  else {
                    const edge = tabEdge(event, index)
                    if (edge) dispatch({ type: "reorderTab", id: drag.id,
                      beforeId: edge === "left" ? id : ws.tabs[index + 1]?.id ?? null })
                  }
                }}>
                {overTab && drag?.kind === "tab" && <span aria-hidden className={cn(
                  "pointer-events-none absolute inset-y-0.5 z-10 w-0.5 rounded-full bg-primary",
                  target.edge === "left" ? "-left-px" : "-right-px")} />}
                <div className={cn("flex h-8 items-center rounded-lg transition-colors",
                  selected ? "bg-surface text-text-primary shadow-sm ring-1 ring-border" : "text-text-secondary",
                  !drag && "hover:bg-surface/80", drag?.id === id && "opacity-40",
                  overTab && drag?.kind === "pane" && "bg-primary-soft text-primary ring-1 ring-primary/45")}>
                  {editing ? <TabNameInput name={name} onFinish={(value, focusTab) => {
                    if (focusTab) returnToTab.current = index
                    setRenaming(undefined)
                    if (value && value !== name) dispatch({ type: "renameTab", id, name: value })
                  }}>{badge}</TabNameInput> : <button type="button" role="tab" aria-selected={selected} aria-label={name} aria-keyshortcuts="F2"
                    tabIndex={selected ? 0 : -1} className="flex h-full cursor-pointer select-none items-center gap-1.5 rounded-md px-2 focus-visible:outline-primary"
                    onClick={() => dispatch({ type: "selectTab", id })} onDoubleClick={() => setRenaming(id)}
                    onKeyDown={event => onTabKeys(event, index)}>
                    <span className={cn("max-w-24 truncate sm:max-w-40", selected && "font-medium")}
                      onMouseEnter={event => {
                        const title = event.currentTarget
                        title.title = !drag && title.scrollWidth > title.clientWidth ? name : ""
                      }}>{name}</span>
                    {badge}
                  </button>}
                  <button type="button" aria-label={"关闭标签 " + name} title={drag ? undefined : "关闭标签"}
                    className={cn(iconButton, "mr-1 size-5 opacity-0 focus-visible:opacity-100",
                      !drag && "group-hover/tab:opacity-100", selected && "opacity-100", drag && "pointer-events-none")}
                    onClick={() => dispatch({ type: "removeTab", id })}><X size={12} /></button>
                </div>
              </div>
            )
          })}
        </div>
        <button type="button" title="新建标签 · Ctrl + Alt + N" aria-label="新建标签"
          className={cn(iconButton, "hover:bg-surface", target?.id === "new" && "bg-primary-soft text-primary ring-2 ring-primary")}
          onClick={() => newTab()} onDragOver={e => { if (drag?.kind === "pane") over(e, "new", "center") }}
          onDrop={e => { if (drag?.kind === "pane") { e.preventDefault(); newTab(drag.id) } }}>
          <Plus size={16} />
        </button>
        <div className="ml-auto flex shrink-0 items-center gap-1 sm:gap-1.5">
          {undo && <button type="button" aria-label="撤销关闭" title="撤销关闭 · Ctrl + Alt + Z" onClick={restore}
            className={cn(iconButton, "text-primary hover:bg-surface")}><Undo2 size={16} /></button>}
          <button type="button" title="快捷键" aria-label="快捷键" onClick={() => setShowHelp(true)}
            className={cn(iconButton, "hover:bg-surface")}>
            <Keyboard size={16} />
          </button>
          {ids.length > 1 && !narrow && <Menu label="布局" options={presets}
            className="flex w-auto items-center gap-1 px-1.5 hover:bg-surface">
            <LayoutGrid size={15} /><ChevronDown size={12} />
          </Menu>}
          <Button size="sm" aria-label="添加窗格" title="添加窗格 · Ctrl + Alt + O" className="h-8 px-2 sm:px-3" onClick={() => setPicker({})}>
            <SquarePlus size={15} /><span className="hidden sm:inline">添加窗格</span>
          </Button>
        </div>
      </div>

      <div className="mx-2 mb-2 min-h-0 flex-1">
        <div ref={viewport} className="h-full overflow-auto">
          <div ref={canvas} style={scene.size} className={cn("relative", (resizing || drag) && "select-none")}>
            {!tab.root && (drag?.kind === "pane"
              ? <div className="absolute inset-1 grid place-items-center rounded-lg border-2 border-primary/60 bg-primary/15 text-sm text-primary"
                  onDragOver={event => over(event, tab.id, "center")}
                  onDrop={event => {
                    event.preventDefault()
                    dispatch({ type: "move", id: drag.id, tabId: tab.id })
                  }}>松开移入此标签</div>
              : <EmptyTab pick={kind => setPicker({ kind })} />)}
            {display.map(pane => {
              const { id, resource } = pane
              const { icon: Icon, label, tone } = resources[resource.kind]
              const selected = id === active
              const bounds = scene.panes.get(id)
              const bottomRight = bounds && bounds.left + bounds.width === scene.size.width &&
                bounds.top + bounds.height === scene.size.height
              const preview = drag?.kind === "pane" && target?.id === id ? drop[target.edge] : null
              const split = (edge: Edge) => setPicker({ targetId: id, edge })
              const swap = () => {
                const editor = editors.get(id)?.edit
                if (editor?.kind === "message") editor.undoDirect()
                setPicker({ targetId: id, edge: "center" })
              }
              return (
                <article key={id} id={"pane-" + id} data-pane-id={id} aria-label={label + " · " + resource.title}
                  tabIndex={-1} style={bounds} hidden={!bounds}
                  className={cn("absolute min-h-0 min-w-0 flex-col overflow-hidden rounded-xl border bg-background outline-none",
                    bottomRight && "[--composer-inset-right:4.5rem]",
                    bounds ? "flex" : "hidden", selected ? "border-primary/50" : "border-border", drag?.id === id && "opacity-60")}
                  onPointerDownCapture={() => dispatch({ type: "focus", id })}
                  onFocusCapture={event => {
                    if (event.target.closest("[data-pane-body]")) focus.current.set(id, event.target)
                    dispatch({ type: "focus", id })
                  }}
                  onDragOver={event => {
                    if (drag?.kind !== "pane" || drag.id === id) return
                    over(event, id, edgeAt(event.currentTarget.getBoundingClientRect(), event.clientX, event.clientY))
                  }}
                  onDrop={event => {
                    if (drag?.kind !== "pane" || drag.id === id) return
                    event.preventDefault()
                    dispatch({ type: "move", id: drag.id, tabId: tab.id, targetId: id,
                      edge: edgeAt(event.currentTarget.getBoundingClientRect(), event.clientX, event.clientY) })
                  }}>
                  <header draggable tabIndex={0} onDragStart={e => beginDrag(e, { kind: "pane", id })}
                    {...paneMenu.bind("窗格选项", [
                      { label: "更换内容", icon: ArrowRightLeft, run: swap },
                      { label: "向左分屏", icon: ArrowLeft, run: () => split("left") },
                      { label: "向右分屏", icon: ArrowRight, run: () => split("right") },
                      { label: "向上分屏", icon: ArrowUp, run: () => split("top") },
                      { label: "向下分屏", icon: ArrowDown, run: () => split("bottom") },
                      ...moveOptions(id),
                    ])}
                    onDoubleClick={event => {
                      if (!narrow && ids.length > 1 && !(event.target as HTMLElement).closest("button")) setZoom(!zoom)
                    }}
                    className={cn("flex h-10 shrink-0 cursor-grab select-none items-center gap-1 border-b border-border/65 px-1.5 focus-visible:-outline-offset-2 focus-visible:outline-primary active:cursor-grabbing [-webkit-touch-callout:none]",
                      selected ? "bg-primary-soft/45" : "bg-surface-muted/40")}>
                    <GripVertical size={13} className="shrink-0 text-text-subtle" aria-hidden />
                    <span className={cn("grid size-6 shrink-0 place-items-center rounded-md", tone)}><Icon size={14} /></span>
                    {narrow && ids.length > 1 ? <Menu label="切换窗格" options={paneOptions}
                      className="flex min-w-0 flex-1 items-center gap-1 px-1 text-xs font-medium text-text-primary">
                      <span className="truncate">{resource.title}</span><ChevronDown size={13} className="shrink-0" />
                    </Menu> : <span title={resource.title + " · 拖动调整位置"} className="min-w-0 flex-1 truncate pl-1 text-xs font-medium">{resource.title}</span>}
                    {!narrow && <>
                      <button type="button" className={iconButton} title="向右分屏" aria-label="向右分屏" onClick={() => split("right")}><Columns2 size={14} /></button>
                      <button type="button" className={iconButton} title="向下分屏" aria-label="向下分屏" onClick={() => split("bottom")}><Rows2 size={14} /></button>
                    </>}
                    {ids.length > 1 && !narrow && <button type="button" className={iconButton}
                      title={zoom ? "还原窗格" : "最大化窗格"} aria-label={zoom ? "还原窗格" : "最大化窗格"} onClick={() => setZoom(!zoom)}>
                      {zoom ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
                    </button>}
                    <button type="button" title="关闭窗格" aria-label="关闭窗格" className={iconButton}
                      onClick={() => dispatch({ type: "close", id })}><X size={15} /></button>
                  </header>
                  <div data-pane-body className="min-h-0 flex-1 overflow-hidden">
                    <PaneContent pane={pane} active={selected} editors={editors} onChange={resource => dispatch({ type: "changeResource", id, resource })} />
                  </div>
                  {preview && <div className={cn("pointer-events-none absolute z-20 grid place-items-center rounded-lg border-2 border-primary/60 bg-primary/15", preview[0])}>
                    <span className="rounded-full bg-primary px-3 py-1 text-xs text-primary-foreground shadow-sm">{preview[1]}</span>
                  </div>}
                </article>
              )
            })}
            {scene.separators.map(separator => {
              const { id, axis, track, ratio } = separator
              const horizontal = axis === "x"
              return (
                <div key={id} role="separator" aria-label={horizontal ? "左右分隔线" : "上下分隔线"}
                  aria-orientation={horizontal ? "vertical" : "horizontal"} aria-valuenow={Math.round(ratio * 100)}
                  tabIndex={0} style={track} title="拖动调整大小，双击均分"
                  className={cn("group absolute z-10 grid touch-none place-items-center rounded outline-none hover:bg-primary/10 focus-visible:bg-primary/20",
                    horizontal ? "cursor-col-resize" : "cursor-row-resize", resizing?.id === id && "bg-primary/20")}
                  onPointerDown={event => {
                    if (event.button !== 0) return
                    event.currentTarget.setPointerCapture(event.pointerId)
                    setResizing(separator)
                  }}
                  onPointerMove={event => { if (resizing?.id === id) resize(event) }}
                  onPointerUp={() => setResizing(undefined)} onLostPointerCapture={() => setResizing(undefined)}
                  onDoubleClick={() => dispatch({ type: "resize", id, ratio: 0.5 })}
                  onKeyDown={event => {
                    const delta = event.key === (horizontal ? "ArrowLeft" : "ArrowUp") ? -0.05 :
                      event.key === (horizontal ? "ArrowRight" : "ArrowDown") ? 0.05 : 0
                    if (!delta || event.altKey) return
                    event.preventDefault()
                    dispatch({ type: "resize", id, ratio: ratio + delta })
                  }}>
                  <span className={cn("rounded-full bg-border-strong group-hover:bg-primary group-focus:bg-primary", horizontal ? "h-9 w-[3px]" : "h-[3px] w-9")} />
                </div>
              )
            })}
          </div>
        </div>
      </div>
      {paneMenu.panel}
      {drawer && <Dialog open onOpenChange={setDrawer}>
        <DialogContent showClose={false} aria-describedby={undefined}
          onEscapeKeyDown={event => {
            if (event.target instanceof Element && event.target.closest('[role="menu"]')) event.preventDefault()
          }}
          className="left-0 top-0 z-[71] h-dvh max-h-none w-[min(18rem,86vw)] translate-x-0 translate-y-0 rounded-none border-0 p-0">
          <DialogTitle className="sr-only">选择工作区</DialogTitle>
          {toggle}
          <WorkspaceList {...listProps} mode="drawer" />
        </DialogContent>
      </Dialog>}
      {picker && <ResourcePicker initialKind={picker.kind} onClose={() => setPicker(undefined)}
        onPick={resource => {
          const placement = picker.edge ? { edge: picker.edge, targetId: picker.targetId } : nextSplit(tab, size)
          dispatch({ type: "open", resource, ...placement })
          setPicker(undefined)
        }} />}
      {edit && <NameDialog edit={edit} close={() => setEdit(undefined)} />}
      {dialog}
      {showHelp && <ShortcutHelp close={() => setShowHelp(false)} />}
    </section>
  </div>
}
