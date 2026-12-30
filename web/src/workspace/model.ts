export type Resource = { kind: "stand" | "knowledge" | "conversation"; id: string; title: string }
export type Pane = { id: string; resource: Resource }
export type Edge = "left" | "right" | "top" | "bottom" | "center"
export type LayoutPreset = "columns" | "rows" | "main-left"
export type LayoutNode =
  | { type: "pane"; id: string }
  | { type: "split"; id: string; axis: "x" | "y"; ratio: number; first: LayoutNode; second: LayoutNode }
export type WorkspaceTab = { id: string; name: string; root: LayoutNode | null; activePaneId: string | null }
export type Workspace = { id: string; name: string; tabs: WorkspaceTab[]; activeTabId: string }
export type LayoutState = { workspaces: Workspace[]; activeWorkspaceId: string; panes: Record<string, Pane> }
export type LayoutAction =
  | { type: "addWorkspace"; name: string }
  | { type: "selectWorkspace" | "removeWorkspace"; id: string }
  | { type: "renameWorkspace" | "renameTab"; id: string; name: string }
  | { type: "addTab"; name: string }
  | { type: "selectTab" | "removeTab"; id: string }
  | { type: "reorderTab"; id: string; beforeId: string | null }
  | { type: "open"; resource: Resource; targetId?: string; edge?: Edge }
  | { type: "focus" | "close"; id: string }
  | { type: "changeResource"; id: string; resource: Resource }
  | { type: "move"; id: string; tabId: string; targetId?: string; edge?: Edge }
  | { type: "resize"; id: string; ratio: number }
  | { type: "balance" }
  | { type: "arrange"; preset: LayoutPreset }
  | { type: "restore"; state: LayoutState }

export const storageKey = "cc-stand.workspace.layout"

function newId() {
  return crypto.randomUUID?.() ?? crypto.getRandomValues(new Uint32Array(4)).join("-")
}

function emptyTab(name = "工作台"): WorkspaceTab {
  return { id: newId(), name: name.trim() || "工作台", root: null, activePaneId: null }
}

function emptyWorkspace(name = "我的工作区"): Workspace {
  const tab = emptyTab()
  return { id: newId(), name: name.trim() || "我的工作区", tabs: [tab], activeTabId: tab.id }
}

export function initialLayout(): LayoutState {
  const workspace = emptyWorkspace()
  return { workspaces: [workspace], activeWorkspaceId: workspace.id, panes: {} }
}

export function paneIds(root: LayoutNode | null): string[] {
  if (!root) return []
  return root.type === "pane" ? [root.id] : [...paneIds(root.first), ...paneIds(root.second)]
}

function leaf(id: string): LayoutNode {
  return { type: "pane", id }
}

// 只复制目标所在的分支。移除叶子时，保留相邻子树并消去空分隔条。
function edit(node: LayoutNode, id: string, change: (n: LayoutNode) => LayoutNode | null): LayoutNode | null {
  if (node.id === id) return change(node)
  if (node.type === "pane") return node
  const first = edit(node.first, id, change)
  if (!first) return node.second
  if (first !== node.first) return { ...node, first }
  const second = edit(node.second, id, change)
  if (!second) return node.first
  return second === node.second ? node : { ...node, second }
}

function removePane(tab: WorkspaceTab, id: string) {
  const order = paneIds(tab.root)
  const index = order.indexOf(id)
  tab.root = edit(tab.root!, id, () => null)
  if (tab.activePaneId === id) tab.activePaneId = order[index + 1] ?? order[index - 1] ?? null
}

function insert(tab: WorkspaceTab, id: string, target: string | null, edge: Edge) {
  const pane = leaf(id)
  tab.root = tab.root && target ? edit(tab.root, target, other => {
    const before = edge === "left" || edge === "top"
    return {
      type: "split", id: newId(), axis: edge === "top" || edge === "bottom" ? "y" : "x",
      ratio: 0.5, first: before ? pane : other, second: before ? other : pane,
    }
  }) : pane
  tab.activePaneId = id
}

function swap(node: LayoutNode, a: string, b: string): LayoutNode {
  if (node.type === "pane") return node.id === a ? leaf(b) : node.id === b ? leaf(a) : node
  return { ...node, first: swap(node.first, a, b), second: swap(node.second, a, b) }
}

function balance(node: LayoutNode): LayoutNode {
  return node.type === "pane" ? node : { ...node, ratio: 0.5, first: balance(node.first), second: balance(node.second) }
}

// n 个窗格总是恰好需要 n-1 个分隔条，按原顺序复用它们，窗格和资源不重新挂载。
function arrange(root: LayoutNode, active: string, preset: LayoutPreset): LayoutNode {
  const panes: LayoutNode[] = []
  const separators: string[] = []
  function collect(node: LayoutNode) {
    if (node.type === "pane") panes.push(node)
    else {
      separators.push(node.id)
      collect(node.first)
      collect(node.second)
    }
  }
  collect(root)
  let index = 0
  function equal(group: LayoutNode[]): LayoutNode {
    if (group.length === 1) return group[0]
    const half = Math.floor(group.length / 2)
    return {
      type: "split", id: separators[index++], axis: preset === "columns" ? "x" : "y",
      ratio: half / group.length, first: equal(group.slice(0, half)), second: equal(group.slice(half)),
    }
  }
  if (preset !== "main-left") return equal(panes)
  const [first] = panes.splice(panes.findIndex(pane => pane.id === active), 1)
  return { type: "split", id: separators[index++], axis: "x", ratio: 0.55, first, second: equal(panes) }
}

export function layoutReducer(state: LayoutState, action: LayoutAction): LayoutState {
  if (action.type === "restore") return action.state
  const workspaces = state.workspaces.map(ws => ({ ...ws, tabs: ws.tabs.map(tab => ({ ...tab })) }))
  const next = { ...state, workspaces, panes: { ...state.panes } }
  const current = workspaces.find(ws => ws.id === next.activeWorkspaceId)!
  const active = current.tabs.find(tab => tab.id === current.activeTabId)!
  const tabs = workspaces.flatMap(ws => ws.tabs)
  const owner = (id: string) => tabs.find(tab => paneIds(tab.root).includes(id))
  function select(tab: WorkspaceTab) {
    const ws = workspaces.find(w => w.tabs.includes(tab))!
    ws.activeTabId = tab.id
    next.activeWorkspaceId = ws.id
  }
  function discard(tab: WorkspaceTab) {
    for (const id of paneIds(tab.root)) delete next.panes[id]
  }

  switch (action.type) {
    case "addWorkspace": {
      const ws = emptyWorkspace(action.name)
      workspaces.push(ws)
      select(ws.tabs[0])
      break
    }
    case "selectWorkspace":
    case "removeWorkspace":
    case "renameWorkspace": {
      const index = workspaces.findIndex(ws => ws.id === action.id)
      if (index < 0) return state
      const ws = workspaces[index]
      if (action.type === "selectWorkspace") next.activeWorkspaceId = ws.id
      if (action.type === "renameWorkspace") ws.name = action.name.trim() || ws.name
      if (action.type === "removeWorkspace") {
        ws.tabs.forEach(discard)
        workspaces.splice(index, 1)
        if (!workspaces.length) return initialLayout()
        if (ws === current) next.activeWorkspaceId = (workspaces[index] ?? workspaces[index - 1]).id
      }
      break
    }
    case "addTab": {
      const tab = emptyTab(action.name)
      current.tabs.push(tab)
      select(tab)
      break
    }
    case "selectTab":
    case "renameTab":
    case "removeTab":
    case "reorderTab": {
      const ws = workspaces.find(w => w.tabs.some(t => t.id === action.id))
      if (!ws) return state
      const index = ws.tabs.findIndex(t => t.id === action.id)
      const tab = ws.tabs[index]
      if (action.type === "selectTab") select(tab)
      if (action.type === "renameTab") tab.name = action.name.trim() || tab.name
      if (action.type === "removeTab") {
        discard(tab)
        ws.tabs.splice(index, 1)
        if (!ws.tabs.length) ws.tabs.push(emptyTab())
        if (ws.activeTabId === tab.id) ws.activeTabId = (ws.tabs[index] ?? ws.tabs[index - 1]).id
      }
      if (action.type === "reorderTab") {
        ws.tabs.splice(index, 1)
        const dest = action.beforeId === null ? ws.tabs.length : ws.tabs.findIndex(t => t.id === action.beforeId)
        if (dest < 0) return state
        ws.tabs.splice(dest, 0, tab)
      }
      break
    }
    case "open": {
      const target = action.targetId ?? active.activePaneId
      if (target && owner(target) !== active) return state
      if (target && action.edge === "center") {
        next.panes[target] = { id: target, resource: action.resource }
        active.activePaneId = target
        break
      }
      const id = newId()
      next.panes[id] = { id, resource: action.resource }
      insert(active, id, target, action.edge ?? "right")
      break
    }
    case "changeResource":
    case "focus":
    case "close": {
      const tab = owner(action.id)
      if (!tab) return state
      if (action.type === "changeResource") next.panes[action.id] = { id: action.id, resource: action.resource }
      if (action.type === "focus") {
        select(tab)
        tab.activePaneId = action.id
      }
      if (action.type === "close") {
        removePane(tab, action.id)
        delete next.panes[action.id]
      }
      break
    }
    case "move": {
      const source = owner(action.id)
      const dest = tabs.find(t => t.id === action.tabId)
      if (!source || !dest) return state
      const target = action.targetId ?? dest.activePaneId
      if (target === action.id || (target && owner(target) !== dest)) return state
      if (target && action.edge === "center") {
        source.root = swap(source.root!, action.id, target)
        if (source !== dest) {
          dest.root = swap(dest.root!, action.id, target)
          if (source.activePaneId === action.id) source.activePaneId = target
        }
        dest.activePaneId = action.id
      } else {
        removePane(source, action.id)
        insert(dest, action.id, target, action.edge ?? "right")
      }
      select(dest)
      break
    }
    case "resize": {
      if (!active.root || !Number.isFinite(action.ratio)) return state
      const ratio = Math.max(0.05, Math.min(0.95, action.ratio))
      const root = edit(active.root, action.id, n => n.type === "split" && n.ratio !== ratio ? { ...n, ratio } : n)
      if (root === active.root) return state
      active.root = root
      break
    }
    case "balance":
      if (active.root) active.root = balance(active.root)
      break
    case "arrange":
      if (active.root?.type !== "split" || !active.activePaneId) return state
      active.root = arrange(active.root, active.activePaneId, action.preset)
      break
  }
  return next
}

// 保存与恢复共用同一个白名单。只保留布局和资源定位字段，绝不透传业务对象或草稿。
function snapshot(state: LayoutState): LayoutState {
  const ids = new Set<string>()
  const panes: Record<string, Pane> = {}
  function unique(id: string) {
    if (!id || typeof id !== "string" || ids.has(id)) throw new Error("布局标识无效")
    ids.add(id)
    return id
  }
  function copy(node: LayoutNode): LayoutNode {
    const id = unique(node.id)
    if (node.type === "pane") {
      const { kind, id: ref, title } = state.panes[id].resource
      if (!["stand", "knowledge", "conversation"].includes(kind) || typeof ref !== "string" || !ref || typeof title !== "string") {
        throw new Error("资源引用无效")
      }
      panes[id] = { id, resource: { kind, id: ref, title } }
      return leaf(id)
    }
    const { axis, ratio } = node
    if (node.type !== "split" || (axis !== "x" && axis !== "y") || !Number.isFinite(ratio) || ratio <= 0 || ratio >= 1) {
      throw new Error("分屏信息无效")
    }
    return { type: "split", id, axis, ratio, first: copy(node.first), second: copy(node.second) }
  }
  const workspaces = state.workspaces.map(ws => {
    const tabs = ws.tabs.map(tab => {
      const root = tab.root ? copy(tab.root) : null
      const paneList = paneIds(root)
      const activePaneId = tab.activePaneId && paneList.includes(tab.activePaneId) ? tab.activePaneId : paneList[0] ?? null
      return { id: unique(tab.id), name: tab.name.trim() || "工作台", root, activePaneId }
    })
    const activeTabId = tabs.find(t => t.id === ws.activeTabId)?.id ?? tabs[0].id
    return { id: unique(ws.id), name: ws.name.trim() || "我的工作区", tabs, activeTabId }
  })
  const activeWorkspaceId = workspaces.find(ws => ws.id === state.activeWorkspaceId)?.id ?? workspaces[0].id
  return { workspaces, activeWorkspaceId, panes }
}

export function loadLayout(): LayoutState {
  try {
    const saved = localStorage.getItem(storageKey)
    if (saved) return snapshot(JSON.parse(saved))
  } catch {
    // 浏览器禁止持久化或已存布局损坏时仍能打开工作区。
  }
  return initialLayout()
}

export function saveLayout(state: LayoutState): void {
  try {
    localStorage.setItem(storageKey, JSON.stringify(snapshot(state)))
  } catch {
    // 存储不可用时保留内存中的布局。
  }
}
