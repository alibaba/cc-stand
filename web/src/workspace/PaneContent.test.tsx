import { forwardRef, useState } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { ApiError, api } from "@/api/client"
import { TooltipProvider } from "@/components/ui/tooltip"
import { useKnowledgeDrafts } from "@/stand/stands"
import { PaneContent } from "./PaneContent"
import { ResourcePicker } from "./ResourcePicker"
import { WorkspacePage } from "./WorkspacePage"
import { initialLayout, layoutReducer, loadLayout, saveLayout, type Resource } from "./model"

// 仅替换 jsdom 里无法输入的 CodeMirror，保留文档读写和版本冲突处理。
vi.mock("@/stand/KnowledgeEditor", () => ({
  KnowledgeEditor: forwardRef(({ value, onChange, ariaLabel }: {
    value: string; onChange: (text: string) => void; ariaLabel: string
  }, _ref) => <textarea aria-label={ariaLabel} value={value} onChange={e => onChange(e.target.value)} />),
}))

const entries = [{ id: "a", name: "甲" }, { id: "b", name: "乙" }]

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} })
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1200)
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(680)
  Element.prototype.scrollTo = vi.fn()
  vi.spyOn(api, "get").mockImplementation(async raw => {
    const { pathname: path, searchParams } = new URL(raw, "http://test")
    if (path === "/api/plugins") return { plugins: [{ id: "workspace", installed: true, enabled: true, status: "active" }] }
    if (path === "/api/stands") return { stands: entries.map(item => ({ ...item, path: item.name, parent_id: "root", cc_count: 1 })) }
    if (path.endsWith("/chat")) return { items: [], session_id: "current" }
    if (path === "/api/subscriptions") return entries.map(item => ({ ...item, platform: "dingtalkdws",
      source: { type: "group", target: item.id }, mode: "translate_private", send_policy: "approval" }))
    if (path.endsWith("/messages")) return { messages: [], has_more: false }
    if (path.startsWith("/api/inbox")) return []
    if (path === "/api/cc") return { cc: [] }
    if (path === "/api/knowledge/proposals") return { proposals: [] }
    if (path === "/api/knowledge/doc-cc") return { cc: [], statuses: [] }
    if (path === "/api/knowledge/shared") return { refs: [], auto_send: false }
    if (path === "/api/knowledge/origin") return { created: null, updated: null }
    if (path === "/api/tree/recent") return { files: [] }
    if (path === "/api/tree/file") return { path: searchParams.get("path"), content: "原文", etag: "v1" }
    if (path === "/api/tree") return { entries: searchParams.get("path") === "资料"
      ? [{ kind: "file", path: "资料/方案.md", name: "方案.md" }] : [{ kind: "folder", path: "资料", name: "资料" }] }
    throw new Error("Unexpected GET " + raw)
  })
})

afterEach(() => {
  cleanup()
  useKnowledgeDrafts.setState({ drafts: {} })
  localStorage.clear()
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const button = (name: string) => screen.getByRole("button", { name })
const conversation = { kind: "conversation", id: "a", title: "甲" } as const
const documentFile = { kind: "knowledge", id: "资料/方案.md", title: "方案.md" } as const

function workspace(resource: Resource) {
  saveLayout(layoutReducer(initialLayout(), { type: "open", resource }))
  return mount(WorkspacePage)
}

async function replace(name: RegExp) {
  fireEvent.contextMenu(button("关闭窗格").closest("header")!)
  fireEvent.click(screen.getByRole("menuitem", { name: "更换内容" }))
  fireEvent.click(await screen.findByRole("option", { name }))
}

async function editDocument() {
  await screen.findByText("原文")
  fireEvent.click(button("编辑"))
  return screen.getByRole("textbox")
}

function attach() {
  vi.stubGlobal("URL", class extends URL {
    static createObjectURL = vi.fn(() => "blob:preview")
    static revokeObjectURL = vi.fn()
  })
  const file = new File(["image"], "草图.png", { type: "image/png" })
  fireEvent.change(screen.getByLabelText("选择图片"), { target: { files: [file] } })
}

it.each(["关闭窗格", "关闭标签 工作台", "删除工作区"])("%s 取消未提交的直发，撤销关闭只还原图文草稿", async action => {
  const post = vi.spyOn(api, "post").mockReturnValue(new Promise(() => {}))
  workspace(conversation)
  const input = await screen.findByRole("textbox")
  fireEvent.change(input, { target: { value: "暂缓发送" } })
  attach()
  vi.useFakeTimers()
  fireEvent.click(button("直发对方"))
  expect(button("撤销")).toBeVisible()
  if (action !== "关闭窗格") fireEvent.click(button("新建标签"))
  if (action === "删除工作区") {
    fireEvent.contextMenu(button("我的工作区"))
    fireEvent.click(screen.getByRole("menuitem", { name: action }))
  } else fireEvent.click(button(action))
  expect(screen.queryByRole("textbox")).toBeNull()
  await act(() => vi.advanceTimersByTimeAsync(1600))
  expect(post).not.toHaveBeenCalled()
  fireEvent.click(button("撤销关闭"))
  if (action !== "关闭窗格") fireEvent.click(screen.getByRole("tab", { name: "工作台" }))
  expect(screen.getByRole("textbox")).toBe(input)
  expect(input).toHaveValue("暂缓发送")
  expect(input).toBeEnabled()
  expect(screen.getByRole("img", { name: "草图.png" })).toBeVisible()
  expect(screen.queryByText(/即将直发/)).toBeNull()
})

it("切换和拖动不撤销直发，提交后再关闭不会还原已提交的内容", async () => {
  const post = vi.spyOn(api, "post").mockReturnValue(new Promise(() => {}))
  workspace(conversation)
  const input = await screen.findByRole("textbox")
  fireEvent.change(input, { target: { value: "按时发送" } })
  vi.useFakeTimers()
  fireEvent.click(button("直发对方"))
  fireEvent.click(button("新建标签"))
  fireEvent.click(screen.getByRole("tab", { name: "工作台" }))
  const dataTransfer = { setData: vi.fn() }
  fireEvent.dragStart(screen.getByRole("article").querySelector("header")!, { dataTransfer })
  const destination = screen.getByRole("tab", { name: "标签 2" })
  fireEvent.dragOver(destination, { dataTransfer })
  act(() => vi.advanceTimersByTime(500))
  fireEvent.drop(destination, { dataTransfer })
  expect(loadLayout().workspaces[0].tabs[0].root).toBeNull()
  await act(() => vi.advanceTimersByTimeAsync(1000))
  expect(post).toHaveBeenCalledWith("/api/subscriptions/a/send", { content: "按时发送" })
  fireEvent.click(button("关闭窗格"))
  fireEvent.click(button("撤销关闭"))
  expect(screen.getByRole("textbox")).toBe(input)
  expect(input).toHaveValue("")
  expect(screen.queryByRole("button", { name: "撤销" })).toBeNull()
})

it("更换内容可取消、保留或放弃图文草稿，同 ID 的 Stand 和对话互不继承", async () => {
  const post = vi.spyOn(api, "post").mockReturnValue(new Promise(() => {}))
  workspace(conversation)
  const input = await screen.findByRole("textbox")
  fireEvent.change(input, { target: { value: "待确认的细节" } })
  attach()
  await replace(/^甲 .*Stand$/)
  fireEvent.click(button("取消"))
  expect(input).toHaveValue("待确认的细节")
  fireEvent.click(button("直发对方"))
  await replace(/^甲 .*Stand$/)
  fireEvent.click(button("保留草稿"))
  expect(await screen.findByRole("textbox", { name: "发送" })).toHaveValue("")
  expect(screen.queryByRole("img", { name: "草图.png" })).toBeNull()
  expect(localStorage.getItem("cc-stand.workspace.layout")).not.toMatch(/待确认的细节|草图.png/)
  await replace(/^甲 .*对话$/)
  expect(await screen.findByRole("textbox")).toHaveValue("待确认的细节")
  expect(screen.getByRole("img", { name: "草图.png" })).toBeVisible()
  await replace(/^乙 .*对话$/)
  fireEvent.click(button("放弃草稿"))
  await replace(/^甲 .*对话$/)
  expect(await screen.findByRole("textbox")).toHaveValue("")
  expect(screen.queryByRole("img", { name: "草图.png" })).toBeNull()
  expect(post).not.toHaveBeenCalled()
})

it("从文档返回上级可取消，保存冲突后重试离开也不能覆盖最新版本", async () => {
  const put = vi.spyOn(api, "putWithMeta").mockRejectedValueOnce(new ApiError(409, "已修改"))
    .mockResolvedValue({ body: { path: documentFile.id, etag: "v2" }, etag: "v2" })
  workspace(documentFile)
  const editor = await editDocument()
  fireEvent.change(editor, { target: { value: "新增段落" } })
  fireEvent.click(button("资料"))
  fireEvent.click(within(screen.getByRole("dialog")).getByText("取消"))
  expect(editor).toHaveValue("新增段落")
  fireEvent.click(button("资料"))
  fireEvent.click(button("保存并离开"))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(put).toHaveBeenCalledWith(expect.stringContaining("/api/tree/file?"), { content: "新增段落" }, { "If-Match": "v1" })
  expect(editor).toHaveValue("新增段落")
  expect(Object.values(loadLayout().panes)[0].resource).toEqual(documentFile)
  expect(await screen.findByLabelText("最新版本")).toHaveTextContent("原文")
  fireEvent.click(button("资料"))
  fireEvent.click(button("保存并离开"))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(put).toHaveBeenCalledTimes(1)
  expect(editor).toHaveValue("新增段落")
  fireEvent.click(button("用草稿覆盖此版本"))
  await screen.findByRole("button", { name: "编辑" })
  fireEvent.click(button("资料"))
  await screen.findByRole("heading", { name: "资料" })
  expect(put).toHaveBeenCalledTimes(2)
  expect(Object.values(loadLayout().panes)[0].resource.id).toBe("资料")
})

it("两个窗格新建同一路径时，保存并离开只写入第一份，保留第二份草稿待确认", async () => {
  const get = vi.mocked(api.get).getMockImplementation()!
  const put = vi.spyOn(api, "putWithMeta").mockResolvedValue({ body: { path: documentFile.id, etag: "v1" }, etag: "v1" })
  vi.mocked(api.get).mockImplementation(async raw => {
    if (!raw.startsWith("/api/tree/file?")) return get(raw)
    if (!put.mock.calls.length) throw new ApiError(404, "文件不存在")
    return { path: documentFile.id, content: "第一份", etag: "v1" }
  })
  const open = { type: "open", resource: documentFile } as const
  saveLayout(layoutReducer(layoutReducer(initialLayout(), open), open))
  mount(WorkspacePage)
  const [first, second] = await screen.findAllByRole("textbox")
  fireEvent.change(first, { target: { value: "第一份" } })
  fireEvent.change(second, { target: { value: "第二份" } })
  fireEvent.click(button("关闭标签 工作台"))
  fireEvent.click(button("保存并离开"))
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(put).toHaveBeenCalledTimes(1)
  expect(put).toHaveBeenCalledWith(expect.stringContaining("/api/tree/file?"), { content: "第一份" }, undefined)
  expect(screen.getByLabelText("最新版本")).toHaveTextContent("第一份")
  expect(second).toHaveValue("第二份")
  fireEvent.click(button("用草稿覆盖此版本"))
  await waitFor(() => expect(put).toHaveBeenLastCalledWith(expect.any(String), { content: "第二份" }, { "If-Match": "v1" }))
})

it("更换文档时放弃窗格修改，保留知识库页面上同一文档的草稿", async () => {
  const put = vi.spyOn(api, "putWithMeta").mockRejectedValue(new Error("不应写入"))
  const draft = { content: "知识库草稿", base: { content: "原文", etag: "v1" } }
  useKnowledgeDrafts.getState().keep(documentFile.id, draft)
  workspace(documentFile)
  fireEvent.change(await editDocument(), { target: { value: "改动" } })
  expect(useKnowledgeDrafts.getState().drafts[documentFile.id]).toEqual(draft)
  await replace(/^乙 .*对话$/)
  fireEvent.click(button("放弃修改"))
  expect(await screen.findByRole("textbox", { name: "交给 Stand 或直发" })).toHaveValue("")
  expect(useKnowledgeDrafts.getState().drafts[documentFile.id]).toEqual(draft)
  expect(put).not.toHaveBeenCalled()
})

it("关闭包含未保存文档的标签可取消，改回原文后直接离开", async () => {
  workspace(documentFile)
  const editor = await editDocument()
  fireEvent.change(editor, { target: { value: "有改动" } })
  fireEvent.click(button("新建标签"))
  fireEvent.click(button("关闭标签 工作台"))
  const dialog = screen.getByRole("dialog")
  expect(dialog).toHaveTextContent(documentFile.id)
  fireEvent.click(within(dialog).getByText("取消"))
  fireEvent.click(screen.getByRole("tab", { name: "工作台" }))
  expect(editor).toHaveValue("有改动")
  fireEvent.change(editor, { target: { value: "原文" } })
  fireEvent.click(button("资料"))
  expect(screen.queryByRole("dialog")).toBeNull()
  await screen.findByRole("heading", { name: "资料" })
})

function mount(component: () => React.ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const root = createRootRoute()
  const routeTree = root.addChildren([
    createRoute({ getParentRoute: () => root, path: "/workspace", component }),
    createRoute({ getParentRoute: () => root, path: "/", component: () => <p>对话首页</p> }),
  ])
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: ["/workspace"] }) })
  render(<QueryClientProvider client={client}><TooltipProvider><RouterProvider router={router} /></TooltipProvider></QueryClientProvider>)
  return router.history
}

it("关闭窗格时已放弃新文档，离开工作区不再要求保存或创建空文件", async () => {
  const get = vi.mocked(api.get).getMockImplementation()!
  vi.mocked(api.get).mockImplementation(async raw => {
    if (raw.startsWith("/api/tree/file?")) throw new ApiError(404, "文件不存在")
    return get(raw)
  })
  const put = vi.spyOn(api, "putWithMeta")
  const history = workspace(documentFile)
  fireEvent.change(await screen.findByRole("textbox"), { target: { value: "临时文档" } })
  fireEvent.click(button("关闭窗格"))
  fireEvent.click(button("放弃修改"))
  act(() => { history.push("/") })
  await screen.findByText("对话首页")
  expect(put).not.toHaveBeenCalled()
})

it("仅剩可撤销的消息草稿时离开仍有提醒，取消后可恢复输入", async () => {
  const history = workspace(conversation)
  fireEvent.change(await screen.findByRole("textbox"), { target: { value: "尚未发送" } })
  fireEvent.click(button("关闭窗格"))
  act(() => { history.push("/") })
  expect(await screen.findByRole("dialog")).toHaveTextContent("离开工作区？")
  fireEvent.click(button("取消"))
  fireEvent.click(button("撤销关闭"))
  expect(await screen.findByRole("textbox")).toHaveValue("尚未发送")
})

it("离开工作区前检查隐藏标签的文档，取消后可继续编辑，保存成功才导航", async () => {
  const put = vi.spyOn(api, "putWithMeta").mockResolvedValue({ body: { path: documentFile.id, etag: "v2" }, etag: "v2" })
  const history = workspace(documentFile)
  const editor = await editDocument()
  fireEvent.change(editor, { target: { value: "修改过的方案" } })
  fireEvent.click(button("新建标签"))
  expect(screen.queryByRole("dialog")).toBeNull()
  act(() => { history.push("/") })
  const dialog = await screen.findByRole("dialog")
  expect(dialog).toHaveTextContent(documentFile.id)
  fireEvent.click(within(dialog).getByText("取消"))
  fireEvent.click(screen.getByRole("tab", { name: "工作台" }))
  expect(editor).toHaveValue("修改过的方案")
  expect(put).not.toHaveBeenCalled()
  act(() => { history.push("/") })
  fireEvent.click(await screen.findByRole("button", { name: "保存并离开" }))
  await screen.findByText("对话首页")
  expect(put).toHaveBeenCalledWith(expect.stringContaining("/api/tree/file?"), { content: "修改过的方案" }, { "If-Match": "v1" })
})

it("站内导航也能发现切换资源时保留的消息，取消保留草稿，确认后才离开", async () => {
  const history = workspace(conversation)
  fireEvent.change(await screen.findByRole("textbox"), { target: { value: "尚未发出" } })
  await replace(/^乙 .*对话$/)
  fireEvent.click(button("保留草稿"))
  expect(await screen.findByRole("textbox")).toHaveValue("")
  act(() => { history.push("/") })
  expect(await screen.findByRole("dialog")).toHaveTextContent("保留的草稿")
  fireEvent.click(button("取消"))
  await replace(/^甲 .*对话$/)
  expect(await screen.findByRole("textbox")).toHaveValue("尚未发出")
  act(() => { history.push("/") })
  fireEvent.click(await screen.findByRole("button", { name: "放弃并离开" }))
  await screen.findByText("对话首页")
  expect(localStorage.getItem("cc-stand.workspace.layout")).not.toContain("尚未发出")
})

it.each([
  ["stand", "发送", "/api/stands/a/chat"],
  ["conversation", "交给 Stand", "/api/subscriptions/a/agent"],
] as const)("%s 切换窗格保留各自草稿，只向正在操作的资源发送", async (kind, label, url) => {
  const post = vi.spyOn(api, "post").mockReturnValue(new Promise(() => {}))
  mount(function Tabs() {
    const [active, select] = useState("a")
    return <>{entries.map(({ id, name: title }) => <div key={id}>
      <button onClick={() => select(id)}>切换到{title}</button>
      <div hidden={active !== id}>
        <PaneContent active={active === id} onChange={vi.fn()} pane={{ id, resource: { kind, id, title } }} />
      </div>
    </div>)}</>
  })
  const input = async (name: string) => within(await screen.findByRole("region", { name })).findByRole("textbox")
  fireEvent.change(await input("甲"), { target: { value: "甲的草稿" } })
  fireEvent.click(screen.getByText("切换到乙"))
  fireEvent.change(await input("乙"), { target: { value: "乙的草稿" } })
  fireEvent.click(screen.getByText("切换到甲"))
  expect(await input("甲")).toHaveValue("甲的草稿")
  fireEvent.click(screen.getByRole("button", { name: label }))
  await waitFor(() => expect(post).toHaveBeenCalledWith(url, expect.objectContaining({ content: "甲的草稿" })))
  fireEvent.click(screen.getByText("切换到乙"))
  expect(await input("乙")).toHaveValue("乙的草稿")
})

it("从选择器进入子目录，搜索并用回车选中文档", async () => {
  const onPick = vi.fn<(resource: Resource) => void>()
  mount(() => <ResourcePicker initialKind="knowledge" onPick={onPick} onClose={vi.fn()} />)
  fireEvent.click(await screen.findByRole("button", { name: "浏览 资料" }))
  const input = screen.getByRole("combobox")
  fireEvent.change(input, { target: { value: "方案" } })
  await screen.findByRole("option", { name: /方案/ })
  fireEvent.keyDown(input, { key: "Enter" })
  expect(onPick).toHaveBeenCalledWith(expect.objectContaining({ kind: "knowledge", id: "资料/方案.md" }))
})
