import type { Edge, LayoutNode, WorkspaceTab } from "./model"

export type Size = { width: number; height: number }
export type Rect = Size & { left: number; top: number }
export type Separator = {
  id: string
  axis: "x" | "y"
  ratio: number
  bounds: Rect
  track: Rect
}

const gap = 7
// 标题栏与消息输入区下方仍需留出可滚动的会话区域。
const minimumPane = { width: 264, height: 240 }

// 拆分线只改变坐标。窗格始终是同一层的兄弟节点，拖放不会卸载编辑器和输入框。
export function arrange(root: LayoutNode | null, viewport: Size, single?: string) {
  const panes = new Map<string, Rect>()
  const separators: Separator[] = []
  const minimums = new Map<string, Size>()
  function measure(node: LayoutNode): Size {
    let size: Size
    if (node.type === "pane") {
      size = minimumPane
    } else {
      const a = measure(node.first)
      const b = measure(node.second)
      size = node.axis === "x"
        ? { width: a.width + b.width + gap, height: Math.max(a.height, b.height) }
        : { width: Math.max(a.width, b.width), height: a.height + b.height + gap }
    }
    minimums.set(node.id, size)
    return size
  }

  function place(node: LayoutNode, bounds: Rect) {
    if (node.type === "pane") {
      panes.set(node.id, bounds)
      return
    }
    const { first, second, axis, id } = node
    const length = axis === "x" ? "width" : "height"
    const start = axis === "x" ? "left" : "top"
    const extent = bounds[length] - gap
    const boundary = Math.max(minimums.get(first.id)![length],
      Math.min(Math.round(extent * node.ratio), extent - minimums.get(second.id)![length]))
    const offset = bounds[start] + boundary
    const track = { ...bounds, [length]: gap, [start]: offset }
    separators.push({ id, axis, ratio: boundary / extent, bounds, track })
    place(first, { ...bounds, [length]: boundary })
    place(second, { ...bounds, [length]: extent - boundary, [start]: offset + gap })
  }

  const minimum = root && !single ? measure(root) : { width: 0, height: 0 }
  const size = { width: Math.max(minimum.width, viewport.width), height: Math.max(minimum.height, viewport.height) }
  const canvas = { left: 0, top: 0, ...size }
  if (single) panes.set(single, canvas)
  else if (root) place(root, canvas)
  return { panes, separators, size }
}

// 从工具栏添加时优先拆分空间最大的窗格。等大时从当前窗格继续，避免像素取整改变落点。
export function nextSplit(tab: WorkspaceTab, viewport: Size): { targetId?: string; edge?: Edge } {
  if (!tab.activePaneId) return {}
  const { panes } = arrange(tab.root, viewport)
  let targetId = tab.activePaneId
  let bounds = panes.get(targetId)!
  for (const [id, pane] of panes) {
    if ((pane.width - 1) * (pane.height - 1) > bounds.width * bounds.height) {
      targetId = id
      bounds = pane
    }
  }
  const { width, height } = bounds
  const sideBySide = height < 2 * minimumPane.height + gap || (width >= 2 * 380 + gap && width > height)
  return { targetId, edge: sideBySide ? "right" : "bottom" }
}

export function edgeAt(bounds: Rect, x: number, y: number): Edge {
  const u = (x - bounds.left) / bounds.width
  const v = (y - bounds.top) / bounds.height
  const distance = Math.min(u, 1 - u, v, 1 - v)
  if (distance >= 0.28) return "center"
  if (distance === u) return "left"
  if (distance === 1 - u) return "right"
  return distance === v ? "top" : "bottom"
}

export function ratioAt({ axis, bounds }: Separator, canvas: Rect, x: number, y: number) {
  const offset = axis === "x" ? x - canvas.left - bounds.left : y - canvas.top - bounds.top
  return (offset - gap / 2) / ((axis === "x" ? bounds.width : bounds.height) - gap)
}
