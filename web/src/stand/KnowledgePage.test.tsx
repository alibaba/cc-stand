import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { ApiError, api } from "@/api/client"
import type { RecentFile, StandInfo, TreeEntry } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import type { Subscription } from "@/types/api"
import { KnowledgePage } from "./KnowledgePage"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

// Stand 的名字就是它的目录名
const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "team", name: "team", path: "team", parent_id: "root", cc_count: 0 },
  { id: "review", name: "评审助手", path: "team/评审助手", parent_id: "team", cc_count: 0 },
]

const subscription: Subscription = {
  id: "sub-1", name: "产品评审群", platform: "dingtalkdws", source: { type: "group", target: "cid-1" },
  mode: "transparent", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "", enabled: true,
}

type Memory = Record<string, { content: string; modified: string }>

/** 带状态的假后端：一棵 workspace 树（目录、文件带 ETag）和对话的记忆 */
function backend(init: {
  dirs?: Record<string, TreeEntry[]>
  files?: Record<string, string>
  recent?: RecentFile[]
  subscriptions?: Subscription[]
  memory?: Record<string, Memory>
} = {}) {
  let version = 1
  // 用例之间共用同一份初始数据：这里复制一份再改
  const state = {
    dirs: structuredClone({ "": [], ...init.dirs }) as Record<string, TreeEntry[]>,
    files: Object.fromEntries(Object.entries(init.files ?? {}).map(([path, content]) => [path, { content, etag: `"v1-${path}"` }])),
    memory: structuredClone(init.memory ?? {}),
  }
  const write = (path: string, content: string) => {
    state.files[path] = { content, etag: `"v${++version}-${path}"` }
    return state.files[path].etag
  }
  const target = (raw: string) => {
    const url = new URL(raw, "http://test")
    return { pathname: url.pathname, path: url.searchParams.get("path") ?? "" }
  }
  const get = vi.spyOn(api, "get").mockImplementation(async (raw) => {
    const { pathname, path } = target(raw)
    if (pathname === "/api/stands") return { stands }
    if (pathname === "/api/subscriptions") return init.subscriptions ?? []
    if (pathname === "/api/prompt-profiles") return { roles: [], risks: [], defaults: { role: "general", risk: "balanced" }, hard_boundaries: [] }
    if (pathname === "/api/tree/recent") return { files: init.recent ?? [] }
    if (pathname === "/api/tree") {
      if (!state.dirs[path]) throw new ApiError(404, "目录不存在")
      return { entries: state.dirs[path] }
    }
    if (pathname === "/api/tree/file") {
      if (!state.files[path]) throw new ApiError(404, "文件不存在")
      return { path, ...state.files[path] }
    }
    const memory = /^\/api\/subscriptions\/([^/]+)\/memory(?:\/(.+))?$/.exec(pathname)
    if (memory) {
      const files = state.memory[memory[1]] ?? {}
      if (!memory[2]) return Object.entries(files).map(([name, file]) => ({ name, size: file.content.length, modified: file.modified }))
      const name = decodeURIComponent(memory[2])
      if (!files[name]) throw new ApiError(404, "记忆不存在")
      return { name, content: files[name].content }
    }
    throw new Error(`Unexpected GET ${raw}`)
  })
  const putWithMeta = vi.spyOn(api, "putWithMeta").mockImplementation(async (raw, body, headers) => {
    const { pathname, path } = target(raw)
    if (pathname !== "/api/tree/file") throw new Error(`Unexpected PUT ${raw}`)
    const ifMatch = headers?.["If-Match"]
    if (state.files[path] && ifMatch !== state.files[path].etag) throw new ApiError(409, "文件已被修改")
    const etag = write(path, (body as { content: string }).content)
    return { body: { path, etag }, etag }
  })
  const put = vi.spyOn(api, "put").mockImplementation(async (raw, body) => {
    const memory = /^\/api\/subscriptions\/([^/]+)\/memory\/(.+)$/.exec(raw)
    if (!memory) throw new Error(`Unexpected PUT ${raw}`)
    ;(state.memory[memory[1]] ??= {})[decodeURIComponent(memory[2])] = { content: (body as { content: string }).content, modified: "2026-12-16T09:00:00Z" }
    return { status: "ok" }
  })
  const post = vi.spyOn(api, "post").mockImplementation(async (raw, body) => {
    if (raw === "/api/tree/nodes") {
      const { parent, name, kind } = body as { parent: string; name: string; kind: "folder" | "stand" }
      const path = parent ? `${parent}/${name}` : name
      state.dirs[path] = []
      ;(state.dirs[parent] ??= []).push({ kind, name, path, ...(kind === "stand" ? { id: "stand_new" } : {}) })
      return { kind, name, path, ...(kind === "stand" ? { id: "stand_new" } : {}) }
    }
    if (raw === "/api/tree/rename") {
      const { path, new_name } = body as { path: string; new_name: string }
      return { kind: "file", name: new_name, path: [...path.split("/").slice(0, -1), new_name].join("/") }
    }
    if (raw === "/api/tree/move") {
      const { path, new_parent } = body as { path: string; new_parent: string }
      const name = path.split("/").pop()!
      return { kind: "file", name, path: new_parent ? `${new_parent}/${name}` : name }
    }
    throw new Error(`Unexpected POST ${raw}`)
  })
  const patch = vi.spyOn(api, "patch").mockImplementation(async (_raw, body) => body)
  return { state, write, get, putWithMeta, put, post, patch }
}

function mount(url: string) {
  const rootRoute = createRootRoute()
  const routeTree = rootRoute.addChildren([
    createRoute({
      getParentRoute: () => rootRoute, path: "/knowledge", component: KnowledgePage,
      // 和 app.tsx 里知识库路由的写法一致
      validateSearch: (search: Record<string, unknown>): { path?: string; conversation?: string; file?: string } => ({
        path: typeof search.path === "string" && search.path ? search.path : undefined,
        conversation: typeof search.conversation === "string" && search.conversation ? search.conversation : undefined,
        file: typeof search.file === "string" && search.file ? search.file : undefined,
      }),
    }),
    createRoute({ getParentRoute: () => rootRoute, path: "/stands/$standId", component: () => <p>Stand 页面</p> }),
    createRoute({ getParentRoute: () => rootRoute, path: "/subscriptions/$subscriptionId", component: () => <p>对话页面</p> }),
  ])
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [url] }) })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, user: userEvent.setup() }
}

const folder = (path: string): TreeEntry => ({ kind: "folder", name: path.split("/").pop()!, path })
const file = (path: string): TreeEntry => ({ kind: "file", name: path.split("/").pop()!, path })
const tree = () => within(screen.getByRole("navigation", { name: "知识库目录" }))

beforeEach(() => {
  // 路由每次导航后会调 window.scrollTo，jsdom 没实现
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.mocked(errorToast).mockClear(); vi.mocked(toast.success).mockClear() })

describe("recent documents", () => {
  it("lists recently changed documents when no path is given", async () => {
    const { get } = backend({ recent: [
      { path: "team/评审助手/memory/2026-12-16.md", name: "2026-12-16.md", modified_at: "2026-12-16T08:00:00Z" },
      { path: "USER.md", name: "USER.md", modified_at: "2026-12-10T08:00:00Z" },
    ] })
    mount("/knowledge")

    expect(await screen.findByRole("heading", { name: "最近", level: 1 })).toBeInTheDocument()
    const first = await screen.findByRole("link", { name: /^2026-12-16/ })
    expect(first).toHaveAttribute("href", `/knowledge?path=${encodeURIComponent("team/评审助手/memory/2026-12-16.md")}`)
    // memory 目录在界面上叫「记忆」
    expect(first).toHaveTextContent("team / 评审助手 / 记忆")
    expect(screen.getByRole("link", { name: /^关于你/ })).toHaveAttribute("href", "/knowledge?path=USER.md")
    expect(get).toHaveBeenCalledWith("/api/tree/recent?limit=30")
  })

  it("marks 最近 as the current page when no path is given", async () => {
    backend()
    mount("/knowledge")
    await screen.findByRole("heading", { name: "最近", level: 1 })
    expect(tree().getByRole("link", { name: "最近" })).toHaveAttribute("aria-current", "page")
  })

  it("does not mark 最近 as the current page while a conversation's memory is open", async () => {
    backend({ subscriptions: [subscription] })
    mount("/knowledge?conversation=sub-1")
    await screen.findByRole("heading", { name: "产品评审群", level: 1 })
    expect(tree().getByRole("link", { name: "最近" })).not.toHaveAttribute("aria-current")
  })

  it.each(["/knowledge?path=%2F", "/knowledge?path=notes", "/knowledge?conversation=sub-1&file=MEMORY.md"])("does not mark 最近 as the current page at %s", async (url) => {
    backend({ dirs: { notes: [] }, subscriptions: [subscription], memory: { "sub-1": { "MEMORY.md": { content: "记忆", modified: "2026-12-16T08:00:00Z" } } } })
    mount(url)
    await screen.findByRole("navigation", { name: "知识库目录" })
    expect(tree().getByRole("link", { name: "最近" })).not.toHaveAttribute("aria-current")
  })

  it("explains the empty state when nothing has been written yet", async () => {
    backend()
    mount("/knowledge")
    expect(await screen.findByText("还没有文档。Stand 写下的记忆、你放进来的资料都会出现在这里。")).toBeInTheDocument()
  })
})

describe("folders", () => {
  const dirs = {
    "": [{ kind: "stand" as const, name: "team", path: "team", id: "team" }, folder("memory"), folder("notes"), file("USER.md"), file("README.md")],
    team: [{ kind: "stand" as const, name: "评审助手", path: "team/评审助手", id: "review" }, file("team/AGENTS.md")],
    "team/评审助手": [folder("team/评审助手/memory"), file("team/评审助手/AGENTS.md")],
    notes: [],
  }

  it("lists the workspace root for path=/", async () => {
    backend({ dirs })
    mount("/knowledge?path=%2F")

    expect(await screen.findByRole("heading", { name: "全部", level: 1 })).toBeInTheDocument()
    const rows = within(await screen.findByRole("list", { name: "文件夹内容" })).getAllByRole("link")
    expect(rows.map(row => row.textContent)).toEqual(["teamStand", "记忆文件夹", "notes文件夹", "关于你", "README"])
    expect(rows[0]).toHaveAttribute("href", "/knowledge?path=team")
    expect(rows[3]).toHaveAttribute("href", "/knowledge?path=USER.md")
    for (const name of ["新建文档", "新建文件夹", "新建 Stand"]) expect(screen.getByRole("button", { name })).toBeEnabled()
    // 根目录不能改名、移动；也不算「最近」
    expect(screen.queryByRole("button", { name: "改名" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "移动" })).not.toBeInTheDocument()
    expect(tree().getByRole("link", { name: "最近" })).not.toHaveAttribute("aria-current")
  })

  it("lists a Stand's directory under the Stand's name with a link to the Stand", async () => {
    backend({ dirs })
    mount(`/knowledge?path=${encodeURIComponent("team/评审助手")}`)

    expect(await screen.findByRole("heading", { name: "评审助手", level: 1 })).toBeInTheDocument()
    const rows = within(await screen.findByRole("list", { name: "文件夹内容" })).getAllByRole("link")
    expect(rows.map(row => row.textContent)).toEqual(["记忆文件夹", "AGENTS"])
    expect(rows[1]).toHaveAttribute("href", `/knowledge?path=${encodeURIComponent("team/评审助手/AGENTS.md")}`)
    for (const name of ["新建文档", "新建文件夹", "新建 Stand", "改名", "移动"]) expect(screen.getByRole("button", { name })).toBeEnabled()
    const header = within(screen.getByRole("heading", { level: 1 }).closest("header")!)
    expect(header.getByRole("link", { name: "评审助手" })).toHaveAttribute("href", "/stands/review")
    const location = within(screen.getByRole("navigation", { name: "当前位置" }))
    expect(location.getByRole("link", { name: "全部" })).toHaveAttribute("href", "/knowledge?path=%2F")
    expect(location.getByRole("link", { name: "team" })).toHaveAttribute("href", "/knowledge?path=team")
    // 当前这一级不是链接
    expect(location.queryByRole("link", { name: "评审助手" })).not.toBeInTheDocument()
    expect(location.getByText("评审助手")).toBeInTheDocument()
  })

  it("expands the ancestors of the selected folder in the tree and loads a folder when it is expanded", async () => {
    const { get } = backend({ dirs })
    const { user } = mount(`/knowledge?path=${encodeURIComponent("team/评审助手")}`)

    // 选中的是 team/评审助手：它和上层 team 都展开，notes 不读
    await screen.findByRole("heading", { name: "评审助手", level: 1 })
    expect(await tree().findByRole("link", { name: "评审助手" })).toHaveAttribute("aria-current", "page")
    expect(tree().getByRole("button", { name: "收起team" })).toHaveAttribute("aria-expanded", "true")
    expect(tree().getByRole("button", { name: "收起评审助手" })).toBeInTheDocument()
    expect(get).not.toHaveBeenCalledWith("/api/tree?path=notes")

    await user.click(tree().getByRole("button", { name: "展开notes" }))
    await waitFor(() => expect(get).toHaveBeenCalledWith("/api/tree?path=notes"))
    expect(await tree().findByText("还没有内容")).toBeInTheDocument()
  })

  it("says a missing folder is gone and blocks creating inside it", async () => {
    backend({ dirs })
    mount("/knowledge?path=gone")

    expect(await screen.findByText("这个文件夹不存在，可能已被改名或移走。")).toBeInTheDocument()
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    for (const name of ["新建文档", "新建文件夹", "新建 Stand"]) expect(screen.getByRole("button", { name })).toBeDisabled()
  })

  it("reports other read failures as errors", async () => {
    const { get } = backend({ dirs })
    const original = get.getMockImplementation()!
    get.mockImplementation(async (path) => {
      if (path === "/api/tree?path=notes") throw new ApiError(500, "磁盘读不了")
      return original(path)
    })
    mount("/knowledge?path=notes")
    expect(await screen.findByRole("alert")).toHaveTextContent("读取失败：磁盘读不了")
  })

  it("opens a new document without calling the backend; the file is created by its first save", async () => {
    const { post, putWithMeta } = backend({ dirs })
    const { user, router } = mount("/knowledge?path=notes")

    await user.click(await screen.findByRole("button", { name: "新建文档" }))
    const dialog = await screen.findByRole("dialog", { name: "新建文件" })
    expect(dialog).toHaveTextContent("建在：notes")
    await user.type(within(dialog).getByRole("textbox", { name: "文件名" }), "发布计划")
    await user.click(within(dialog).getByRole("button", { name: "打开" }))

    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/发布计划.md" }))
    expect(post).not.toHaveBeenCalled()
    const editor = await screen.findByRole("textbox", { name: "编辑发布计划" })
    await user.type(editor, "# 发布计划")
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith(`/api/tree/file?path=${encodeURIComponent("notes/发布计划.md")}`, { content: "# 发布计划" }, undefined))
  })

  it("creates a folder through the tree API and opens it", async () => {
    const { post } = backend({ dirs })
    const { user, router } = mount("/knowledge?path=notes")

    await user.click(await screen.findByRole("button", { name: "新建文件夹" }))
    const dialog = await screen.findByRole("dialog", { name: "新建目录" })
    await user.type(within(dialog).getByRole("textbox", { name: "名称" }), "2026")
    await user.click(within(dialog).getByRole("button", { name: "确定" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/nodes", { parent: "notes", name: "2026", kind: "folder" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/2026" }))
    expect(toast.success).toHaveBeenCalledWith("已新建目录")
    expect(await screen.findByRole("heading", { name: "2026", level: 1 })).toBeInTheDocument()
  })

  it("creates a Stand inside the current folder and opens its directory", async () => {
    const { post } = backend({ dirs })
    const { user, router } = mount("/knowledge?path=notes")

    await user.click(await screen.findByRole("button", { name: "新建 Stand" }))
    const dialog = await screen.findByRole("dialog", { name: "新建 Stand" })
    await user.type(within(dialog).getByRole("textbox", { name: "名称" }), "报销助手")
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/nodes", expect.objectContaining({ parent: "notes", name: "报销助手", kind: "stand" })))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/报销助手" }))
    expect(screen.queryByRole("dialog", { name: "新建 Stand" })).not.toBeInTheDocument()
  })

  it("shows the reason when creating a folder is rejected and keeps the dialog open", async () => {
    const { post } = backend({ dirs })
    post.mockRejectedValue(new ApiError(409, "already exists"))
    const { user } = mount("/knowledge?path=notes")

    await user.click(await screen.findByRole("button", { name: "新建文件夹" }))
    const dialog = await screen.findByRole("dialog", { name: "新建目录" })
    await user.type(within(dialog).getByRole("textbox", { name: "名称" }), "2026")
    await user.click(within(dialog).getByRole("button", { name: "确定" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("新建目录失败：同名的项已存在（already exists）"))
    expect(screen.getByRole("dialog", { name: "新建目录" })).toBeInTheDocument()
  })
})

describe("documents", () => {
  const dirs = { "": [folder("notes"), file("USER.md")], notes: [file("notes/plan.md")] }
  const files = { "notes/plan.md": "# 计划\n\n## 目标\n\n周五发布\n\n## 风险\n\n暂无", "USER.md": "我是产品经理" }
  const planUrl = "/api/tree/file?path=notes%2Fplan.md"

  it("renders a Markdown document with its outline", async () => {
    backend({ dirs, files })
    mount("/knowledge?path=notes%2Fplan.md")

    expect(await screen.findByRole("heading", { name: "plan", level: 1 })).toBeInTheDocument()
    expect(await screen.findByRole("heading", { name: "目标", level: 2 })).toBeInTheDocument()
    expect(screen.getByText("周五发布")).toBeInTheDocument()
    const outline = within(screen.getByRole("navigation", { name: "本页大纲" }))
    expect(outline.getAllByRole("button").map(button => button.textContent)).toEqual(["计划", "目标", "风险"])
    expect(screen.getByRole("button", { name: "改名" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "移动" })).toBeInTheDocument()
  })

  it("saves an edit with the ETag it read in If-Match", async () => {
    const { putWithMeta, state } = backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click(await screen.findByRole("button", { name: "编辑" }))
    const editor = screen.getByRole("textbox", { name: "编辑plan" })
    expect(editor).toHaveValue(files["notes/plan.md"])
    await user.clear(editor)
    await user.type(editor, "## 新目标")
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith(planUrl, { content: "## 新目标" }, { "If-Match": '"v1-notes/plan.md"' }))
    expect(putWithMeta).toHaveBeenCalledTimes(1)
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("已保存"))
    // 回到阅读，显示的是存下的内容
    expect(await screen.findByRole("heading", { name: "新目标", level: 2 })).toBeInTheDocument()
    expect(screen.queryByRole("textbox", { name: "编辑plan" })).not.toBeInTheDocument()
    expect(state.files["notes/plan.md"].content).toBe("## 新目标")
  })

  it("discards the draft on 取消 and starts the next edit from the stored content", async () => {
    const { putWithMeta } = backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click(await screen.findByRole("button", { name: "编辑" }))
    await user.type(screen.getByRole("textbox", { name: "编辑plan" }), "临时改动")
    await user.click(screen.getByRole("button", { name: "取消" }))
    expect(screen.getByText("周五发布")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "编辑" }))
    expect(screen.getByRole("textbox", { name: "编辑plan" })).toHaveValue(files["notes/plan.md"])
    expect(putWithMeta).not.toHaveBeenCalled()
  })

  it("keeps the draft in the editor on a 409, tells the user and refetches so the next save can succeed", async () => {
    const { putWithMeta, write, get, state } = backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click(await screen.findByRole("button", { name: "编辑" }))
    const editor = screen.getByRole("textbox", { name: "编辑plan" })
    await user.clear(editor)
    await user.type(editor, "我的改动")
    // 别处（比如 Stand 自己）在这期间改了文件
    const theirs = write("notes/plan.md", "别处的改动")
    const reads = () => get.mock.calls.filter(([path]) => path === planUrl).length
    const readsBefore = reads()
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("文档已被别处修改，已重新读取；你的改动还在编辑框里，请合并后再保存"))
    expect(toast.success).not.toHaveBeenCalled()
    expect(screen.getByRole("textbox", { name: "编辑plan" })).toHaveValue("我的改动")
    expect(state.files["notes/plan.md"].content).toBe("别处的改动")
    await waitFor(() => expect(reads()).toBe(readsBefore + 1))

    // 重新读到了新的 ETag：再存一次就能存上
    await waitFor(() => expect(screen.getByRole("button", { name: "保存" })).toBeEnabled())
    await user.click(screen.getByRole("button", { name: "保存" }))
    await waitFor(() => expect(putWithMeta).toHaveBeenLastCalledWith(planUrl, { content: "我的改动" }, { "If-Match": theirs }))
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("已保存"))
    expect(state.files["notes/plan.md"].content).toBe("我的改动")
  })

  it("reports other save failures and keeps the editor open", async () => {
    const { putWithMeta } = backend({ dirs, files })
    putWithMeta.mockRejectedValue(new ApiError(500, "磁盘写不了"))
    const { user } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click(await screen.findByRole("button", { name: "编辑" }))
    await user.type(screen.getByRole("textbox", { name: "编辑plan" }), "x")
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("磁盘写不了"))
    expect(screen.getByRole("textbox", { name: "编辑plan" })).toHaveValue(`${files["notes/plan.md"]}x`)
  })

  it("opens a document that does not exist yet straight in the editor and creates it without If-Match", async () => {
    const { putWithMeta, state } = backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fnew.md")

    const editor = await screen.findByRole("textbox", { name: "编辑new" })
    expect(editor).toHaveValue("")
    // 还没有可以回去的内容：没有「取消」，也不报读取失败
    expect(screen.queryByRole("button", { name: "取消" })).not.toBeInTheDocument()
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    await user.type(editor, "第一版")
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith("/api/tree/file?path=notes%2Fnew.md", { content: "第一版" }, undefined))
    expect(await screen.findByText("第一版", { selector: "p" })).toBeInTheDocument()
    expect(screen.queryByRole("textbox", { name: "编辑new" })).not.toBeInTheDocument()
    expect(state.files["notes/new.md"].content).toBe("第一版")
  })

  it("shows a read error instead of an editor when the document cannot be read", async () => {
    const { get } = backend({ dirs, files })
    const original = get.getMockImplementation()!
    get.mockImplementation(async (path) => {
      if (path === planUrl) throw new ApiError(500, "磁盘读不了")
      return original(path)
    })
    mount("/knowledge?path=notes%2Fplan.md")

    expect(await screen.findByRole("alert")).toHaveTextContent("读取失败：磁盘读不了")
    expect(screen.getByRole("button", { name: "编辑" })).toBeDisabled()
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument()
  })

  it("titles the root USER.md 关于你, shared by every Stand, without rename or move", async () => {
    backend({ dirs, files })
    mount("/knowledge?path=USER.md")

    expect(await screen.findByRole("heading", { name: "关于你", level: 1 })).toBeInTheDocument()
    expect(await screen.findByText("我是产品经理")).toBeInTheDocument()
    expect(screen.getByText("所有 Stand 共用")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "编辑" })).toBeEnabled()
    expect(screen.queryByRole("button", { name: "改名" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "移动" })).not.toBeInTheDocument()
    expect(screen.queryByRole("link", { name: /全局 Stand/ })).not.toBeInTheDocument()
    expect(tree().getByRole("link", { name: "关于你" })).toHaveAttribute("aria-current", "page")
  })

  it("only treats the USER.md at the root as 关于你", async () => {
    backend({ dirs, files: { "notes/USER.md": "另一份" } })
    mount("/knowledge?path=notes%2FUSER.md")
    expect(await screen.findByRole("heading", { name: "USER", level: 1 })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "改名" })).toBeInTheDocument()
    expect(screen.queryByText("所有 Stand 共用")).not.toBeInTheDocument()
  })

  it.each([
    ["team/评审助手/memory/2026-12-16.md", /^评审助手/, "/stands/review"],
    ["team/AGENTS.md", /^team/, "/stands/team"],
    // 名字只是前缀相同的目录不算在 Stand 里
    ["team-archive/old.md", /^全局 Stand\s*全局/, "/stands/root"],
    ["notes/plan.md", /^全局 Stand\s*全局/, "/stands/root"],
  ])("attributes %s to the deepest Stand whose directory contains it", async (path, name, href) => {
    backend({ dirs, files: { [path]: "内容" } })
    mount(`/knowledge?path=${encodeURIComponent(path)}`)
    await screen.findByText("内容")
    const header = within(screen.getByRole("heading", { level: 1 }).closest("header")!)
    // 「在哪」那一行的链接都指向知识库；指向 Stand 页的只有归属这一条
    const owner = await waitFor(() => header.getAllByRole("link").filter(link => link.getAttribute("href")?.startsWith("/stands/")))
    expect(owner).toHaveLength(1)
    expect(owner[0]).toHaveAccessibleName(name)
    expect(owner[0]).toHaveAttribute("href", href)
  })

  it("renames a document through the tree API and follows it to the new path", async () => {
    const { post } = backend({ dirs, files })
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click(await screen.findByRole("button", { name: "改名" }))
    const dialog = await screen.findByRole("dialog", { name: "改名" })
    const name = within(dialog).getByRole("textbox", { name: "文件名" })
    // 文件名不带 .md 显示，存的时候补上
    expect(name).toHaveValue("plan")
    await user.clear(name)
    await user.type(name, "roadmap")
    await user.click(within(dialog).getByRole("button", { name: "确定" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/rename", { path: "notes/plan.md", new_name: "roadmap.md" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/roadmap.md" }))
    expect(toast.success).toHaveBeenCalledWith("已改名")
  })

  it("moves a document to another folder and follows it", async () => {
    const { post } = backend({ dirs, files })
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click(await screen.findByRole("button", { name: "移动" }))
    const dialog = await screen.findByRole("dialog", { name: "移动" })
    const target = within(dialog).getByRole("combobox", { name: "目标目录" })
    expect(target).toHaveValue("notes")
    await user.clear(target)
    await user.type(target, "/archive/")
    await user.click(within(dialog).getByRole("button", { name: "确定" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/move", { path: "notes/plan.md", new_parent: "archive" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "archive/plan.md" }))
    expect(toast.success).toHaveBeenCalledWith("已移到archive")
  })

  it("does not call the backend when the name is unchanged", async () => {
    const { post } = backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click(await screen.findByRole("button", { name: "改名" }))
    const dialog = await screen.findByRole("dialog", { name: "改名" })
    await user.click(within(dialog).getByRole("button", { name: "确定" }))

    await waitFor(() => expect(screen.queryByRole("dialog", { name: "改名" })).not.toBeInTheDocument())
    expect(post).not.toHaveBeenCalled()
  })
})

describe("conversation memory", () => {
  const memory = { "sub-1": {
    "MEMORY.md": { content: "# 长期记忆\n\n周蕾负责登录页", modified: "2026-12-16T08:00:00Z" },
    "2026-12-15.md": { content: "评审改到周五", modified: "2026-12-15T08:00:00Z" },
  } }

  it("lists conversations in the tree without leaving 最近", async () => {
    backend({ subscriptions: [subscription, { ...subscription, id: "sub-self", name: "self", owner_name: "我" }] })
    mount("/knowledge")

    const group = within(await screen.findByRole("region", { name: "对话的记忆" }))
    expect(group.getByRole("link", { name: "产品评审群" })).toHaveAttribute("href", "/knowledge?conversation=sub-1")
    expect(group.getByRole("link", { name: "我自己" })).toHaveAttribute("href", "/knowledge?conversation=sub-self")
    expect(screen.getByRole("heading", { name: "最近", level: 1 })).toBeInTheDocument()
  })

  it("leaves the conversation group out when there are no conversations", async () => {
    backend()
    mount("/knowledge")
    await screen.findByText("还没有文档。Stand 写下的记忆、你放进来的资料都会出现在这里。")
    expect(screen.queryByRole("region", { name: "对话的记忆" })).not.toBeInTheDocument()
  })

  it("lists a conversation's memory files instead of 最近", async () => {
    const { get } = backend({ subscriptions: [subscription], memory })
    mount("/knowledge?conversation=sub-1")

    expect(await screen.findByRole("heading", { name: "产品评审群", level: 1 })).toBeInTheDocument()
    const rows = within(await screen.findByRole("list", { name: "对话的记忆" })).getAllByRole("link")
    expect(rows.map(row => row.getAttribute("href"))).toEqual([
      "/knowledge?conversation=sub-1&file=MEMORY.md",
      "/knowledge?conversation=sub-1&file=2026-12-15.md",
    ])
    expect(rows[0]).toHaveTextContent(/^MEMORY/)
    expect(screen.getByRole("link", { name: "对话 · 产品评审群 ›" })).toHaveAttribute("href", "/subscriptions/sub-1")
    expect(screen.queryByRole("heading", { name: "最近" })).not.toBeInTheDocument()
    expect(get).not.toHaveBeenCalledWith("/api/tree/recent?limit=30")
    // 目录里这个对话展开了它的文件
    expect(await tree().findByRole("link", { name: "2026-12-15" })).toHaveAttribute("href", "/knowledge?conversation=sub-1&file=2026-12-15.md")
  })

  it("says so when a conversation has no memory yet", async () => {
    backend({ subscriptions: [subscription] })
    mount("/knowledge?conversation=sub-1")
    expect(await screen.findByText("这个对话还没有记忆。在对话的菜单里「初始化记忆」，或等它处理消息时自己记下。")).toBeInTheDocument()
    expect(await tree().findByText("还没有记忆")).toBeInTheDocument()
  })

  it("says so when the conversation no longer exists", async () => {
    backend({ subscriptions: [subscription] })
    mount("/knowledge?conversation=deleted")
    expect(await screen.findByText("这个对话不存在，可能已被删除。")).toBeInTheDocument()
  })

  it("opens one memory file and saves an edit with a plain PUT", async () => {
    const { get, put, putWithMeta, state } = backend({ subscriptions: [subscription], memory })
    const { user } = mount("/knowledge?conversation=sub-1&file=MEMORY.md")

    expect(await screen.findByRole("heading", { name: "MEMORY", level: 1 })).toBeInTheDocument()
    expect(await screen.findByText("周蕾负责登录页")).toBeInTheDocument()
    expect(get).toHaveBeenCalledWith("/api/subscriptions/sub-1/memory/MEMORY.md")
    expect(tree().getByRole("link", { name: "MEMORY" })).toHaveAttribute("aria-current", "page")

    await user.click(screen.getByRole("button", { name: "编辑" }))
    const editor = screen.getByRole("textbox", { name: "编辑MEMORY" })
    expect(editor).toHaveValue(memory["sub-1"]["MEMORY.md"].content)
    await user.clear(editor)
    await user.type(editor, "周蕾负责注册页")
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/subscriptions/sub-1/memory/MEMORY.md", { content: "周蕾负责注册页" }))
    expect(put).toHaveBeenCalledTimes(1)
    // 对话的记忆不走 workspace 树的接口，也没有 ETag
    expect(putWithMeta).not.toHaveBeenCalled()
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("已保存"))
    expect(await screen.findByText("周蕾负责注册页")).toBeInTheDocument()
    expect(screen.queryByRole("textbox", { name: "编辑MEMORY" })).not.toBeInTheDocument()
    expect(state.memory["sub-1"]["MEMORY.md"].content).toBe("周蕾负责注册页")
  })

  it("keeps the memory editor open and reports a failed save", async () => {
    const { put } = backend({ subscriptions: [subscription], memory })
    put.mockRejectedValue(new ApiError(500, "磁盘写不了"))
    const { user } = mount("/knowledge?conversation=sub-1&file=MEMORY.md")

    await screen.findByText("周蕾负责登录页")
    await user.click(screen.getByRole("button", { name: "编辑" }))
    await user.type(screen.getByRole("textbox", { name: "编辑MEMORY" }), "！")
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("保存失败：磁盘写不了"))
    expect(screen.getByRole("textbox", { name: "编辑MEMORY" })).toHaveValue(`${memory["sub-1"]["MEMORY.md"].content}！`)
  })
})
