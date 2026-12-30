import { afterEach, describe, expect, it, vi } from "vitest"

import {
  initialLayout, layoutReducer, loadLayout, paneIds, saveLayout,
  type LayoutAction, type LayoutNode, type LayoutState, type Resource, type WorkspaceTab,
} from "./model"

const stand: Resource = { kind: "stand", id: "review", title: "评审" }
const folder: Resource = { kind: "knowledge", id: "/", title: "知识库" }
const chat: Resource = { kind: "conversation", id: "team", title: "项目群" }
const key = "cc-stand.workspace.layout"

function workspace(state: LayoutState) {
  return state.workspaces.find(ws => ws.id === state.activeWorkspaceId)!
}

function current(state: LayoutState) {
  const ws = workspace(state)
  return ws.tabs.find(tab => tab.id === ws.activeTabId)!
}

function split(node: LayoutNode | null) {
  if (node?.type !== "split") throw new Error("需要分屏")
  return node
}

// 每次交互都核对整棵树，保证跨 Tab 移动不会留下孤立的资源或重复挂载同一个窗格。
function run(state: LayoutState, ...actions: LayoutAction[]) {
  for (const action of actions) {
    const before = structuredClone(state)
    const next = layoutReducer(state, action)
    expect(state).toEqual(before)
    expect(workspace(next)).toBeDefined()
    const ids: string[] = []
    for (const ws of next.workspaces) {
      expect(ws.tabs.map(tab => tab.id)).toContain(ws.activeTabId)
      for (const tab of ws.tabs) {
        const leaves = paneIds(tab.root)
        if (tab.root) expect(leaves).toContain(tab.activePaneId)
        else expect(tab.activePaneId).toBeNull()
        ids.push(...leaves)
      }
    }
    expect(ids.sort()).toEqual(Object.keys(next.panes).sort())
    state = next
  }
  return state
}

function twoPanes() {
  const state = run(initialLayout(), { type: "open", resource: stand }, { type: "open", resource: chat })
  const tab = current(state)
  const [a, b] = paneIds(tab.root)
  return { state, tab, a, b }
}

const directions = [
  ["left", "x", true], ["right", "x", false], ["top", "y", true], ["bottom", "y", false],
] as const

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe("当前标签的布局预设", () => {
  it.each([["columns", "x"], ["rows", "y"]] as const)("%s 保留顺序，按窗格数等分奇数组", (preset, axis) => {
    const { state } = twoPanes()
    const three = run(state, { type: "open", resource: folder, edge: "top" })
    const original = split(current(three).root)
    const next = run(three, { type: "arrange", preset })
    const root = split(current(next).root)
    expect(root).toMatchObject({
      id: original.id, axis, ratio: 1 / 3,
      second: { id: original.second.id, axis, ratio: 0.5 },
    })
    expect(paneIds(root)).toEqual(paneIds(original))
    expect(current(next).activePaneId).toBe(current(three).activePaneId)
    expect(run(next, { type: "arrange", preset })).toEqual(next)
    saveLayout(next)
    expect(loadLayout()).toEqual(next)
  })

  it("主窗格居左，剩余窗格依次在右侧等分，其他标签不变", () => {
    const { state, tab } = twoPanes()
    const three = run(state, { type: "addTab", name: "对照" },
      { type: "open", resource: stand }, { type: "open", resource: folder }, { type: "open", resource: chat })
    const [a, b, c] = paneIds(current(three).root)
    const next = run(three, { type: "focus", id: b }, { type: "arrange", preset: "main-left" })
    expect(current(next)).toMatchObject({
      activePaneId: b,
      root: { axis: "x", ratio: 0.55, first: { id: b }, second: { axis: "y", ratio: 0.5 } },
    })
    expect(paneIds(current(next).root)).toEqual([b, a, c])
    expect(workspace(next).tabs[0]).toEqual(tab)
    expect(next.panes).toEqual(three.panes)
  })

  it("空标签或单个窗格无需重排", () => {
    const empty = initialLayout()
    const single = run(empty, { type: "open", resource: chat })
    expect(run(empty, { type: "arrange", preset: "rows" })).toBe(empty)
    expect(run(single, { type: "arrange", preset: "main-left" })).toBe(single)
  })
})

describe("拼接、替换和布局调整", () => {
  it("从一个空工作区开始，向活动窗格右侧打开", () => {
    const empty = initialLayout()
    expect(workspace(empty).name).toBe("我的工作区")
    expect(current(empty)).toMatchObject({ name: "工作台", activePaneId: null, root: null })
    const { state, tab, a, b } = twoPanes()
    expect(split(tab.root)).toMatchObject({ axis: "x", ratio: 0.5, first: { id: a }, second: { id: b } })
    expect(tab.activePaneId).toBe(b)
    expect(state.panes[a].resource).toEqual(stand)
    expect(state.panes[b].resource).toEqual(chat)
  })

  it.each(directions)("向指定目标 %s 打开资源，原有分支位置不变", (edge, axis, before) => {
    const { state, tab, a, b } = twoPanes()
    const next = run(state, { type: "open", targetId: a, edge, resource: folder })
    const { root, activePaneId: c } = current(next)
    expect(split(root).id).toBe(tab.root!.id)
    expect(split(split(root).first).axis).toBe(axis)
    expect(paneIds(root)).toEqual(before ? [c, a, b] : [a, c, b])
    expect(next.panes[c!].resource).toEqual(folder)
  })

  it("向中心打开替换资源，内部导航不切换焦点", () => {
    const { state, tab, a, b } = twoPanes()
    const next = run(state, { type: "open", targetId: a, edge: "center", resource: folder },
      { type: "changeResource", id: b, resource: stand })
    expect(current(next)).toEqual({ ...tab, activePaneId: a })
    expect(next.panes[a].resource).toEqual(folder)
    expect(next.panes[b].resource).toEqual(stand)
  })

  it("折叠父分屏后保留兄弟子树；关闭最后一个窗格只清空标签", () => {
    const { state, a, b } = twoPanes()
    const three = run(state, { type: "open", resource: folder, edge: "bottom" })
    const c = current(three).activePaneId!
    const branch = split(current(three).root).second
    const two = run(three, { type: "close", id: a })
    expect(current(two).root).toEqual(branch)
    const one = run(two, { type: "close", id: c })
    expect(current(one)).toMatchObject({ root: { type: "pane", id: b }, activePaneId: b })
    const empty = run(one, { type: "close", id: b })
    expect(current(empty)).toMatchObject({ id: current(state).id, root: null, activePaneId: null })
    expect(empty.panes).toEqual({})
  })

  it("只调整目标分隔条，平衡时恢复当前标签全部比例", () => {
    const { state, tab, a } = twoPanes()
    const three = run(state, { type: "open", resource: folder, edge: "top" })
    const top = split(current(three).root)
    const nested = split(top.second)
    const resized = run(three, { type: "resize", id: top.id, ratio: 0.3 },
      { type: "resize", id: nested.id, ratio: 1.7 })
    expect(current(resized).root).toMatchObject({ ratio: 0.3, second: { ratio: 0.95 } })
    expect(run(resized, { type: "resize", id: a, ratio: 0.8 })).toBe(resized)
    expect(run(resized, { type: "resize", id: tab.root!.id, ratio: NaN })).toBe(resized)
    expect(run(resized, { type: "balance" })).toEqual(three)
  })
})

describe("窗格和标签拖放", () => {
  it.each(directions)("移动到同一标签内另一窗格的 %s", (edge, axis, before) => {
    const { state, tab, a, b } = twoPanes()
    const next = run(state, { type: "move", id: a, tabId: tab.id, targetId: b, edge })
    expect(split(current(next).root).axis).toBe(axis)
    expect(paneIds(current(next).root)).toEqual(before ? [a, b] : [b, a])
    expect(current(next).activePaneId).toBe(a)
    expect(next.panes[a]).toBe(state.panes[a])
  })

  it("中心拖动交换位置，不改变两窗格的资源和分隔比例", () => {
    const { state, tab, a, b } = twoPanes()
    const next = run(state, { type: "resize", id: tab.root!.id, ratio: 0.71 },
      { type: "move", id: a, tabId: tab.id, targetId: b, edge: "center" })
    expect(paneIds(current(next).root)).toEqual([b, a])
    expect(split(current(next).root).ratio).toBe(0.71)
    expect(next.panes).toEqual(state.panes)
  })

  it("跨标签先移入空布局，再向非空布局默认右侧拼接", () => {
    const { state, tab, a, b } = twoPanes()
    const two = run(state, { type: "addTab", name: "收件箱" })
    const target = current(two).id
    const first = run(two, { type: "selectTab", id: tab.id }, { type: "move", id: b, tabId: target })
    expect(current(first)).toMatchObject({ id: target, root: { id: b }, activePaneId: b })
    expect(workspace(first).tabs[0].activePaneId).toBe(a)
    const second = run(first, { type: "move", id: a, tabId: target })
    expect(paneIds(current(second).root)).toEqual([b, a])
    expect(workspace(second).tabs[0].root).toBeNull()
  })

  it("跨工作区中心交换后两侧均保留有效焦点，选中标签会切到所属工作区", () => {
    const { state, tab, a, b } = twoPanes()
    const both = run(state, { type: "addWorkspace", name: "研发" }, { type: "open", resource: folder })
    const { activePaneId: c, id } = current(both)
    const moved = run(both, { type: "selectWorkspace", id: workspace(state).id },
      { type: "move", id: b, tabId: id, targetId: c!, edge: "center" })
    expect(workspace(moved).name).toBe("研发")
    expect(current(moved).activePaneId).toBe(b)
    const source = run(moved, { type: "selectTab", id: tab.id })
    expect(workspace(source).id).toBe(workspace(state).id)
    expect(paneIds(current(source).root)).toEqual([a, c])
    expect(current(source).activePaneId).toBe(c)
    expect(run(source, { type: "focus", id: b })).toEqual(moved)
  })

  it("拖放目标已关闭时不丢失来源窗格", () => {
    const { state, tab, a } = twoPanes()
    expect(run(state, { type: "move", id: a, tabId: tab.id, targetId: a },
      { type: "move", id: a, tabId: "closed" }, { type: "move", id: a, tabId: tab.id, targetId: "closed" },
      { type: "open", resource: stand, targetId: "closed" })).toBe(state)
  })

  it("重排标签、改名、删除相邻和最后一项", () => {
    const { state, tab } = twoPanes()
    const more = run(state, { type: "addTab", name: "B" }, { type: "addTab", name: "C" })
    const [, b, c] = workspace(more).tabs
    const sorted = run(more, { type: "reorderTab", id: c.id, beforeId: tab.id },
      { type: "reorderTab", id: tab.id, beforeId: null }, { type: "renameTab", id: c.id, name: "  C1  " })
    expect(workspace(sorted).tabs.map(t => t.name)).toEqual(["C1", "B", "工作台"])
    expect(current(sorted).id).toBe(c.id)
    const remaining = run(sorted, { type: "removeTab", id: c.id }, { type: "removeTab", id: tab.id })
    expect(current(remaining).id).toBe(b.id)
    expect(remaining.panes).toEqual({})
    expect(current(run(remaining, { type: "removeTab", id: b.id })).name).toBe("工作台")
  })

  it("删除工作区释放下属全部窗格，删除最后一个工作区时保留可用入口", () => {
    const { state } = twoPanes()
    const id = workspace(state).id
    const renamed = run(state, { type: "renameWorkspace", id, name: "  评审中  " })
    expect(workspace(renamed).name).toBe("评审中")
    const only = run(renamed, { type: "addWorkspace", name: "收件" }, { type: "removeWorkspace", id })
    expect(only.panes).toEqual({})
    expect(workspace(only).name).toBe("收件")
    const empty = run(only, { type: "removeWorkspace", id: workspace(only).id })
    expect(workspace(empty).name).toBe("我的工作区")
    expect(current(empty).root).toBeNull()
  })
})

describe("布局恢复", () => {
  it("刷新恢复工作区、活动标签、分屏和焦点，撤销时可恢复完整旧状态", () => {
    const { state, a, tab } = twoPanes()
    const layout = run(state, { type: "focus", id: a }, { type: "resize", id: tab.root!.id, ratio: 0.27 },
      { type: "addTab", name: "联系人" }, { type: "addWorkspace", name: "研发" },
      { type: "open", resource: folder }, { type: "selectTab", id: tab.id })
    saveLayout(layout)
    expect(loadLayout()).toEqual(layout)
    expect(run(layout, { type: "restore", state })).toBe(state)
  })

  it("只保存资源引用，完整剔除业务正文和草稿字段", () => {
    const resource = { ...chat, messages: ["消息原文"], draft: "尚未提交" }
    const state = run(initialLayout(), { type: "open", resource })
    const pane = state.panes[current(state).activePaneId!]
    Object.assign(pane, { content: "知识库正文" })
    Object.assign(current(state), { secret: "本轮输入" })
    saveLayout(state)
    const raw = localStorage.getItem(key)!
    expect(raw).not.toMatch(/消息原文|尚未提交|知识库正文|本轮输入/)
    const restored = loadLayout()
    expect(restored.panes[pane.id].resource).toEqual(chat)
  })

  it("忽略失效焦点，在损坏或缺少引用的布局下打开空工作区", () => {
    const { state, a } = twoPanes()
    const tab: WorkspaceTab = current(state)
    tab.activePaneId = "closed"
    localStorage.setItem(key, JSON.stringify(state))
    expect(current(loadLayout()).activePaneId).toBe(a)
    delete state.panes[a]
    localStorage.setItem(key, JSON.stringify(state))
    expect(current(loadLayout()).root).toBeNull()
    localStorage.setItem(key, "{")
    expect(current(loadLayout()).root).toBeNull()
  })

  it("浏览器禁用存储时仍可以打开和调整布局", () => {
    vi.stubGlobal("localStorage", undefined)
    const layout = run(loadLayout(), { type: "open", resource: folder })
    expect(() => saveLayout(layout)).not.toThrow()
    expect(Object.keys(layout.panes)).toHaveLength(1)
  })
})
