import { act, cleanup, createEvent, fireEvent, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { TooltipProvider } from "@/components/ui/tooltip"
import { useSidebarLayout } from "@/stand/stands"
import { WorkspacePage } from "./WorkspacePage"
import { layoutReducer, loadLayout, saveLayout, storageKey, type Pane, type Resource } from "./model"

const catalog = vi.hoisted(() => vi.fn())
vi.mock("@/stand/api", () => ({ usePluginCatalog: catalog }))
vi.mock("@tanstack/react-router", () => ({
  useBlocker: vi.fn(),
  Link: ({ to, children }: { to: string; children: string }) => <a href={to}>{children}</a>,
}))
vi.mock("./PaneContent", () => ({
  PaneContent: ({ pane }: { pane: Pane }) => <textarea aria-label={pane.resource.title} />,
}))
vi.mock("./ResourcePicker", () => ({
  ResourcePicker: ({ onPick }: { onPick: (item: Resource) => void }) => (
    <div>{["联调", "文档", "审查"].map(title =>
      <button key={title} onClick={() => onPick({ id: title, kind: "stand", title })}>{title}</button>)}</div>
  ),
}))

let width = 1344
let resized: () => void

beforeEach(() => {
  catalog.mockReturnValue({ data: { plugins: [{ id: "workspace", installed: true, enabled: true, status: "active" }] } })
  width = 1344
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockImplementation(() => width)
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(680)
  vi.stubGlobal("ResizeObserver", class {
    constructor(fn: () => void) { resized = fn }
    observe() {}
    disconnect() {}
  })
})

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it.each([
  { installed: false, label: "打开插件库" },
  { installed: true, label: "前往启用" },
])("直接打开未激活的工作区只提示 $label，保留布局", ({ installed, label }) => {
  catalog.mockReturnValue({ data: { plugins: [{ id: "workspace", installed, enabled: false }] } })
  localStorage.setItem(storageKey, "已有布局")
  render(<WorkspacePage />)
  expect(screen.getByRole("link", { name: label })).toHaveAttribute("href", "/plugins")
  expect(screen.queryByRole("button", { name: "添加窗格" })).not.toBeInTheDocument()
  expect(localStorage.getItem(storageKey)).toBe("已有布局")
})

const button = (name: string) => screen.getByRole("button", { name })
const menu = (name: string) => screen.getByRole("menuitem", { name })
const shortcut = (code: string) => fireEvent.keyDown(window, { ctrlKey: true, altKey: true, code })
const open = (name: string) => {
  fireEvent.click(button("添加窗格"))
  fireEvent.click(button(name))
}
const current = () => loadLayout().workspaces[0].tabs[0]
const draft = () => screen.getByRole("textbox", { name: "联调" })
const paneHeader = () => screen.getByRole("article").querySelector("header")!
const tabNamed = (name: string) => screen.getByRole("tab", { name })
const tabNameInput = () => within(screen.getByRole("tablist")).getByRole("textbox", { name: "标签名称" })

const renderWithTooltips = () => render(<WorkspacePage />, { wrapper: TooltipProvider })
const quickButton = (name: string) => within(screen.getByRole("navigation", { name: "工作区快捷切换" })).getByRole("button", { name })

it("右键重命名其他工作区时保持当前工作区", () => {
  saveLayout(layoutReducer(loadLayout(), { type: "addWorkspace", name: "复盘" }))
  render(<WorkspacePage />)
  expect(screen.queryAllByRole("button", { name: /^工作区选项/ })).toHaveLength(0)
  expect(fireEvent.contextMenu(button("我的工作区"))).toBe(false)
  expect(screen.getByRole("menu", { name: "工作区选项 · 我的工作区" })).toBeVisible()
  expect(button("复盘")).toHaveAttribute("aria-current", "true")
  fireEvent.click(menu("重命名工作区"))
  fireEvent.change(screen.getByRole("textbox", { name: "名称" }), { target: { value: "开发" } })
  fireEvent.click(button("确定"))
  expect(button("开发")).toBeVisible()
  expect(button("复盘")).toHaveAttribute("aria-current", "true")
})

it("收起列表后可用右键或 Shift+F10 打开图标菜单，Esc 关闭", async () => {
  const user = userEvent.setup()
  renderWithTooltips()
  fireEvent.click(button("收起工作区列表"))
  const icon = quickButton("我的工作区")
  fireEvent.contextMenu(icon)
  expect(menu("删除工作区")).toBeVisible()
  await user.keyboard("{Escape}")
  expect(screen.queryByRole("menu")).not.toBeInTheDocument()
  act(() => icon.focus())
  await user.keyboard("{Shift>}{F10}{/Shift}")
  expect(menu("重命名工作区")).toBeVisible()
  await user.keyboard("{Escape}")
  expect(icon).toHaveFocus()
})

it("触屏长按工作区打开菜单，松手时不会误切换", () => {
  vi.useFakeTimers()
  saveLayout(layoutReducer(loadLayout(), { type: "addWorkspace", name: "复盘" }))
  render(<WorkspacePage />)
  const target = button("我的工作区")
  fireEvent(target, Object.assign(createEvent.pointerDown(target), { pointerType: "touch", isPrimary: true }))
  act(() => vi.advanceTimersByTime(500))
  fireEvent.pointerUp(target)
  expect(fireEvent.touchEnd(target)).toBe(false)
  expect(menu("重命名工作区")).toBeVisible()
  expect(menu("重命名工作区")).toHaveFocus()
  expect(button("复盘")).toHaveAttribute("aria-current", "true")
})

it("列表收起后可直接切换工作区，刷新保留收起状态和当前项", () => {
  saveLayout(layoutReducer(loadLayout(), { type: "addWorkspace", name: "复盘" }))
  const page = renderWithTooltips()
  const list = () => screen.queryByRole("navigation", { name: "工作区列表" })
  expect(list()).toBeVisible()
  fireEvent.click(button("收起工作区列表"))
  expect(list()).not.toBeInTheDocument()
  expect(screen.queryByRole("separator", { name: "调整左侧栏宽度" })).not.toBeInTheDocument()
  expect(quickButton("新建工作区")).toBeVisible()
  expect(quickButton("复盘")).toHaveAttribute("aria-current", "true")
  fireEvent.click(quickButton("我的工作区"))
  expect(quickButton("我的工作区")).toHaveAttribute("aria-current", "true")
  page.unmount()
  renderWithTooltips()
  expect(list()).not.toBeInTheDocument()
  expect(quickButton("我的工作区")).toHaveAttribute("aria-current", "true")
  fireEvent.click(button("展开工作区列表"))
  expect(list()).toBeVisible()
})

it("侧栏分九步拖动 40 像素，小数位移不会逐步丢失", () => {
  useSidebarLayout.getState().setWidth(260)
  render(<WorkspacePage />)
  const handle = screen.getByRole("separator", { name: "调整左侧栏宽度" })
  handle.setPointerCapture = vi.fn()
  for (let step = 0; step <= 9; step++) {
    const event = new Event(step === 0 ? "pointerdown" : "pointermove", { bubbles: true })
    fireEvent(handle, Object.assign(event, { clientX: 260 + 40 * step / 9 }))
  }
  fireEvent.pointerUp(handle)
  expect(useSidebarLayout.getState().width).toBe(300)
  fireEvent.doubleClick(handle)
})

it("窄屏临时打开工作区列表，选择后收起，回到宽屏沿用展开状态", () => {
  width = 390
  renderWithTooltips()
  fireEvent.click(button("展开工作区列表"))
  const drawer = screen.getByRole("dialog", { name: "选择工作区" })
  fireEvent.click(within(drawer).getByRole("button", { name: "我的工作区" }))
  expect(screen.queryByRole("navigation", { name: "工作区列表" })).not.toBeInTheDocument()
  expect(quickButton("我的工作区")).toHaveAttribute("aria-current", "true")
  width = 1344
  act(resized)
  expect(screen.getByRole("navigation", { name: "工作区列表" })).toBeVisible()
})

it("从工作区列表切回时恢复活动标签和原窗格草稿", async () => {
  const user = userEvent.setup()
  render(<WorkspacePage />)
  const workspace = (name: string) => within(screen.getByRole("navigation", { name: "工作区列表" })).getByRole("button", { name })
  fireEvent.click(button("新建标签"))
  open("联调")
  const input = draft()
  fireEvent.change(input, { target: { value: "留在原工作区" } })
  await user.click(button("新建工作区"))
  await user.type(screen.getByRole("textbox", { name: "名称" }), "复盘{Enter}")
  expect(workspace("复盘")).toHaveAttribute("aria-current", "true")
  expect(screen.queryByRole("tab", { name: "标签 2" })).not.toBeInTheDocument()
  await user.click(workspace("我的工作区"))
  expect(tabNamed("标签 2")).toHaveAttribute("aria-selected", "true")
  expect(draft()).toBe(input)
  expect(input).toHaveValue("留在原工作区")
})

it("空标签不显示本机保存提示，仍可打开快捷键说明", () => {
  render(<WorkspacePage />)
  expect(screen.queryByText("布局保存在本机")).not.toBeInTheDocument()
  fireEvent.click(button("快捷键"))
  expect(screen.getByRole("dialog", { name: "工作区快捷键" })).toBeVisible()
})

it("双击标签原位改名，输入法确认候选词时不提前保存，失焦后保留新名", async () => {
  const user = userEvent.setup()
  render(<WorkspacePage />)
  await user.click(button("新建标签"))
  await user.dblClick(tabNamed("工作台"))
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
  const field = tabNameInput()
  expect(field).toHaveFocus()
  expect(field).toHaveValue("工作台")
  fireEvent.change(field, { target: { value: "  值班  " } })
  for (const composition of [{ isComposing: true }, { keyCode: 229 }]) {
    fireEvent.keyDown(field, { key: "Enter", ...composition })
    expect(field).toHaveFocus()
  }
  expect(current().name).toBe("工作台")
  await user.keyboard("{Enter}")
  expect(tabNamed("值班")).toHaveFocus()
  expect(tabNamed("值班")).toHaveAttribute("aria-selected", "true")
  expect(current().name).toBe("值班")
  await user.dblClick(tabNamed("值班"))
  fireEvent.change(tabNameInput(), { target: { value: "  交接  " } })
  await user.click(tabNamed("标签 2"))
  expect(tabNamed("标签 2")).toHaveAttribute("aria-selected", "true")
  expect(current().name).toBe("交接")
})

it("F2 编辑标签，Esc 或空白名称保留原标题，仍可直接关闭标签", () => {
  render(<WorkspacePage />)
  expect(screen.queryByRole("button", { name: "标签选项" })).not.toBeInTheDocument()
  expect(screen.queryByRole("button", { name: "布局" })).not.toBeInTheDocument()
  for (const [name, key] of [["临时", "Escape"], ["   ", "Enter"]]) {
    fireEvent.keyDown(tabNamed("工作台"), { key: "F2" })
    const field = tabNameInput()
    fireEvent.change(field, { target: { value: name } })
    fireEvent.keyDown(field, { key })
    expect(field).not.toBeInTheDocument()
    expect(tabNamed("工作台")).toHaveFocus()
    expect(current().name).toBe("工作台")
  }
  fireEvent.click(button("新建标签"))
  fireEvent.click(button("关闭标签 标签 2"))
  expect(screen.getAllByRole("tab")).toEqual([tabNamed("工作台")])
})

it("拖动标签按落点前后插入，原位松开不影响撤销关闭", () => {
  render(<WorkspacePage />)
  shortcut("KeyN")
  shortcut("KeyN")
  const move = (from: string, to: string, clientX: number) => {
    const dataTransfer = { setData: vi.fn() }
    const source = tabNamed(from)
    const target = tabNamed(to)
    vi.spyOn(target.closest<HTMLElement>("[draggable]")!, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 100, 32))
    fireEvent.dragStart(source, { dataTransfer })
    for (const create of [createEvent.dragOver, createEvent.drop]) {
      fireEvent(target, Object.assign(create(target, { dataTransfer }), { clientX }))
    }
    fireEvent.dragEnd(source)
  }
  const order = () => loadLayout().workspaces[0].tabs.map(t => t.name)
  move("工作台", "标签 3", 90)
  expect(order()).toEqual(["标签 2", "标签 3", "工作台"])
  move("工作台", "标签 2", 10)
  expect(order()).toEqual(["工作台", "标签 2", "标签 3"])
  expect(tabNamed("标签 3")).toHaveAttribute("aria-selected", "true")
  fireEvent.click(button("关闭标签 标签 3"))
  move("工作台", "标签 2", 10)
  expect(order()).toEqual(["工作台", "标签 2"])
  fireEvent.click(button("撤销关闭"))
  expect(order()).toEqual(["工作台", "标签 2", "标签 3"])
})

it("其他页面改了布局后，保留当前窗格内容，明确选择后才覆盖", () => {
  render(<WorkspacePage />)
  open("联调")
  fireEvent.change(draft(), { target: { value: "还没发送" } })
  const other = loadLayout()
  other.workspaces[0].name = "另一页"
  saveLayout(other)
  act(() => { window.dispatchEvent(new StorageEvent("storage", { key: storageKey })) })
  shortcut("KeyN")
  shortcut("Digit1")
  expect(loadLayout().workspaces[0].name).toBe("另一页")
  expect(draft()).toHaveValue("还没发送")
  fireEvent.click(button("用此页布局覆盖"))
  expect(loadLayout().workspaces[0].tabs).toHaveLength(2)
  expect(loadLayout().workspaces[0].name).not.toBe("另一页")
})

function dragToTab() {
  render(<WorkspacePage />)
  open("联调")
  const input = draft()
  fireEvent.change(input, { target: { value: "移动中的草稿" } })
  shortcut("KeyN")
  open("文档")
  open("审查")
  shortcut("Digit1")
  const header = paneHeader()
  const tab = screen.getByRole("tab", { name: "标签 2" })
  const dataTransfer = { setData: vi.fn() }
  vi.useFakeTimers()
  fireEvent.dragStart(header, { dataTransfer })
  fireEvent.dragOver(tab, { dataTransfer })
  return { header, tab, input, dataTransfer }
}

it.each([
  [5, 50, "移到左侧", "x", true], [95, 50, "移到右侧", "x", false],
  [50, 5, "移到上方", "y", true], [50, 95, "移到下方", "y", false],
  [50, 50, "交换位置", null, false],
] as const)("悬停跨标签后可在指定窗格%s,%s处%s", (clientX, clientY, hint, axis, before) => {
  const { input, tab, dataTransfer } = dragToTab()
  const [source, destination] = loadLayout().workspaces[0].tabs
  act(() => vi.advanceTimersByTime(600))
  expect(tab).toHaveAttribute("aria-selected", "true")
  const target = screen.getByRole("article", { name: "Stand · 文档" })
  vi.spyOn(target, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 100, 100))
  for (const create of [createEvent.dragOver, createEvent.drop]) {
    fireEvent(target, Object.assign(create(target, { dataTransfer }), { clientX, clientY }))
    if (create === createEvent.dragOver) expect(screen.getByText(hint)).toBeVisible()
  }
  const [from, to] = loadLayout().workspaces[0].tabs
  const doc = { type: "pane", id: target.dataset.paneId }
  expect(from.root).toEqual(axis ? null : doc)
  expect(to.root).toMatchObject({
    first: axis ? { axis, first: before ? source.root : doc, second: before ? doc : source.root } : source.root,
    second: { id: destination.activePaneId },
  })
  expect(draft()).toBe(input)
  expect(input).toHaveValue("移动中的草稿")
})

it("短暂划过不切换，悬停后取消回到原标签，直接放到标签仍自动分屏", () => {
  const { header, tab, input, dataTransfer } = dragToTab()
  const before = loadLayout()
  fireEvent.dragLeave(tab)
  act(() => vi.advanceTimersByTime(600))
  expect(tab).toHaveAttribute("aria-selected", "false")
  fireEvent.dragOver(tab, { dataTransfer })
  act(() => vi.advanceTimersByTime(600))
  expect(tab).toHaveAttribute("aria-selected", "true")
  fireEvent.dragEnd(header)
  expect(loadLayout()).toEqual(before)
  expect(draft()).toBe(input)
  fireEvent.dragStart(header, { dataTransfer })
  fireEvent.dragOver(tab, { dataTransfer })
  fireEvent.drop(tab, { dataTransfer })
  expect(loadLayout().workspaces[0].tabs[0].root).toBeNull()
  expect(draft()).toBe(input)
})

it("悬停打开空标签后可把窗格放到空白处", () => {
  render(<WorkspacePage />)
  open("联调")
  const input = draft()
  shortcut("KeyN")
  shortcut("Digit1")
  const dataTransfer = { setData: vi.fn() }
  vi.useFakeTimers()
  fireEvent.dragStart(paneHeader(), { dataTransfer })
  fireEvent.dragOver(screen.getByRole("tab", { name: "标签 2" }), { dataTransfer })
  act(() => vi.advanceTimersByTime(600))
  const empty = screen.getByText("松开移入此标签")
  fireEvent.dragOver(empty, { dataTransfer })
  fireEvent.drop(empty, { dataTransfer })
  expect(current().root).toBeNull()
  expect(draft()).toBe(input)
})

it("窗格只在标题栏拦截右键，保留正文原生菜单", () => {
  render(<WorkspacePage />)
  open("联调")
  expect(screen.queryByRole("button", { name: "窗格选项" })).not.toBeInTheDocument()
  expect(fireEvent.contextMenu(draft())).toBe(true)
  expect(screen.queryByRole("menu")).not.toBeInTheDocument()
  expect(fireEvent.contextMenu(paneHeader())).toBe(false)
  expect(screen.getByRole("menu", { name: "窗格选项" })).toBeVisible()
})

it("左右键连续切换时焦点留在标签栏，数字快捷键仍恢复窗格输入焦点", async () => {
  const user = userEvent.setup()
  render(<WorkspacePage />)
  open("联调")
  const input = draft()
  act(() => input.focus())
  shortcut("KeyN")
  const second = tabNamed("标签 2")
  act(() => second.focus())
  await user.keyboard("{ArrowLeft}")
  expect(tabNamed("工作台")).toHaveFocus()
  await user.keyboard("{ArrowRight}")
  expect(second).toHaveFocus()
  shortcut("Digit1")
  expect(input).toHaveFocus()
})

it("保留跨标签移动的草稿、DOM 和焦点，撤销关闭时仍可继续输入", () => {
  render(<WorkspacePage />)
  open("联调")
  const input = draft()
  act(() => input.focus())
  fireEvent.change(input, { target: { value: "尚未发出的消息" } })
  shortcut("KeyN")
  expect(screen.queryByRole("textbox")).not.toBeInTheDocument()
  shortcut("Digit1")
  expect(draft()).toBe(input)
  expect(input).toHaveFocus()
  fireEvent.contextMenu(paneHeader())
  fireEvent.click(menu("移至 标签 2"))
  expect(draft()).toBe(input)
  expect(screen.getByRole("tab", { name: "标签 2" })).toHaveAttribute("aria-selected", "true")
  shortcut("KeyW")
  expect(screen.queryByRole("textbox")).not.toBeInTheDocument()
  shortcut("KeyZ")
  expect(draft()).toHaveValue("尚未发出的消息")
  expect(localStorage.getItem("cc-stand.workspace.layout")).not.toContain("尚未发出的消息")
})

it("显式分屏、拖动后的比例和重排都以用户选择为准", () => {
  render(<WorkspacePage />)
  open("联调")
  const input = draft()
  fireEvent.click(button("向下分屏"))
  fireEvent.click(button("文档"))
  const line = screen.getByRole("separator", { name: "上下分隔线" })
  fireEvent.keyDown(line, { key: "ArrowUp" })
  expect(line).toHaveAttribute("aria-valuenow", "45")
  open("审查")
  expect(current().root).toMatchObject({ axis: "y", ratio: expect.closeTo(0.45) })
  fireEvent.click(button("布局"))
  fireEvent.click(menu("均分布局"))
  expect(current().root).toMatchObject({ axis: "y", ratio: 0.5 })
  fireEvent.click(button("布局"))
  expect(menu("上下排列")).toBeVisible()
  fireEvent.click(menu("左右并排"))
  expect(screen.getAllByRole("separator", { name: "左右分隔线" })).toHaveLength(2)
  fireEvent.click(button("布局"))
  fireEvent.click(menu("当前窗格居左，其余堆叠"))
  expect(current().root).toMatchObject({ axis: "x", first: { id: current().activePaneId }, second: { axis: "y" } })
  expect(draft()).toBe(input)
})

it("宽屏从布局菜单聚焦窗格，关闭后仍可用撤销按钮恢复", () => {
  render(<WorkspacePage />)
  open("联调")
  const first = current().activePaneId
  open("文档")
  expect(screen.queryByText("拖动窗格标题栏调整布局")).not.toBeInTheDocument()
  fireEvent.click(button("布局"))
  fireEvent.click(menu("联调"))
  expect(current().activePaneId).toBe(first)
  shortcut("KeyW")
  expect(screen.getByRole("article")).toHaveAccessibleName("Stand · 文档")
  fireEvent.click(button("撤销关闭"))
  expect(current().activePaneId).toBe(first)
  expect(draft()).toBeVisible()
})

it("最大化、窄屏切换和恢复分屏都沿用原有资源与布局", () => {
  renderWithTooltips()
  open("联调")
  open("文档")
  const root = current().root
  const first = screen.getAllByRole("article")[0]
  fireEvent.pointerDown(first)
  fireEvent.click(within(first).getByRole("button", { name: "最大化窗格" }))
  expect(screen.getAllByRole("article")).toEqual([first])
  fireEvent.keyDown(window, { key: "Escape" })
  expect(screen.getAllByRole("article")).toHaveLength(2)
  width = 360
  act(resized)
  expect(screen.getAllByRole("article")).toEqual([first])
  fireEvent.click(within(first).getByRole("button", { name: "切换窗格" }))
  fireEvent.click(menu("文档"))
  expect(screen.getByRole("article")).toHaveAccessibleName("Stand · 文档")
  width = 1344
  act(resized)
  expect(screen.getAllByRole("article")).toHaveLength(2)
  expect(current().root).toEqual(root)
})
