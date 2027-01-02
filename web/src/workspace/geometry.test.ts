import { expect, it } from "vitest"
import { arrange, edgeAt, nextSplit, ratioAt } from "./geometry"
import type { WorkspaceTab } from "./model"

const viewport = { width: 1344, height: 680 }
const left = { type: "pane", id: "left" } as const
const right = { type: "pane", id: "right" } as const
const columns = { type: "split", axis: "x", ratio: 0.5, id: "x", first: left, second: right } as const
const three = {
  ...columns, second: { ...columns, id: "y", axis: "y", first: right, second: { type: "pane", id: "last" } },
} as const
const tab: WorkspaceTab = { id: "tab", name: "工作台", root: columns, activePaneId: right.id }

it("从工具栏连续添加时先并排、再上下拼接、第四个窗格补齐左列", () => {
  expect(nextSplit({ ...tab, root: right }, viewport)).toEqual({ targetId: right.id, edge: "right" })
  expect(nextSplit(tab, viewport)).toEqual({ targetId: right.id, edge: "bottom" })
  expect(nextSplit({ ...tab, root: three, activePaneId: "last" }, viewport)).toEqual({ targetId: left.id, edge: "bottom" })
})

it("套叠的分隔线使用局部坐标，画布滚动后指针比例仍准确", () => {
  const { separators, panes } = arrange(three, viewport)
  const row = separators[1]
  const canvas = { ...viewport, left: -100, top: 60 }
  expect(ratioAt(row, canvas, 960, canvas.top + row.track.top + row.track.height / 2)).toEqual(row.ratio)
  expect(panes.get("right")!.left).toBe(panes.get("last")!.left)
  expect(panes.get("last")!.top + panes.get("last")!.height).toBe(viewport.height)
})

it("窄容器下保留最小可操作尺寸，放大窗格时不保留其他分隔线或横向滚动", () => {
  const small = { width: 410, height: 360 }
  const { size, panes } = arrange(three, small)
  expect(size.width).toBeGreaterThan(small.width)
  for (const pane of panes.values()) {
    expect(pane.width).toBeGreaterThanOrEqual(264)
    expect(pane.height).toBeGreaterThanOrEqual(240)
  }
  const zoom = arrange(three, small, right.id)
  expect(zoom.size).toEqual(small)
  expect([...zoom.panes.keys()]).toEqual([right.id])
  expect(zoom.separators).toEqual([])
})

it.each([
  [101, 250, "left"], [599, 250, "right"], [350, 51, "top"], [350, 449, "bottom"], [350, 250, "center"],
] as const)("拖放点 (%i, %i) 命中 %s", (x, y, edge) => {
  expect(edgeAt({ left: 100, top: 50, width: 500, height: 400 }, x, y)).toBe(edge)
})
