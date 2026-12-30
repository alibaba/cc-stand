import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { ApiError, api } from "@/api/client"
import type { RecentFile, StandInfo, TreeEntry } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import { KnowledgePage } from "./KnowledgePage"
import { useKnowledgeTreeView, useOpenDocs } from "./stands"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))
// CodeMirror 在 jsdom 里没法打字；页面逻辑（读、存、取消、冲突）用一个同名同标签的输入框替身来测
vi.mock("./KnowledgeEditor", async () => {
  const React = await import("react")
  return {
    KnowledgeEditor: React.forwardRef(({ value, onChange, ariaLabel }: { value: string; onChange: (value: string) => void; ariaLabel: string }, _ref) =>
      React.createElement("textarea", { "aria-label": ariaLabel, value, onChange: (event: React.ChangeEvent<HTMLTextAreaElement>) => onChange(event.target.value) })),
  }
})

// Stand 的名字就是它的目录名
const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "team", name: "team", path: "team", parent_id: "root", cc_count: 0 },
  { id: "review", name: "评审助手", path: "team/评审助手", parent_id: "team", cc_count: 0 },
]

/** 带状态的假后端：一棵 workspace 树（目录、文件带 ETag）；没登记的请求直接报错 */
function backend(init: {
  dirs?: Record<string, TreeEntry[]>
  files?: Record<string, string | { content: string; unversioned?: boolean }>
  recent?: RecentFile[]
  versions?: Record<string, { commit_sha: string; committed_at: string; author: "owner" | "stand" | "cc-stand"; summary: string; content: string; diff: string }[]>
} = {}) {
  let version = 1
  // 用例之间共用同一份初始数据：这里复制一份再改
  const state = {
    dirs: structuredClone({ "": [], ...init.dirs }) as Record<string, TreeEntry[]>,
    files: Object.fromEntries(Object.entries(init.files ?? {}).map(([path, raw]) => {
      const item = typeof raw === "string" ? { content: raw } : raw
      return [path, { content: item.content, etag: `"v1-${path}"`, ...(item.unversioned ? { unversioned: true } : {}) }]
    })),
    versions: structuredClone(init.versions ?? {}),
  }
  const write = (path: string, content: string) => {
    state.files[path] = { ...state.files[path], content, etag: `"v${++version}-${path}"` }
    return state.files[path].etag
  }
  const target = (raw: string) => {
    const url = new URL(raw, "http://test")
    return { pathname: url.pathname, path: url.searchParams.get("path") ?? "", url }
  }
  const get = vi.spyOn(api, "get").mockImplementation(async (raw) => {
    const { pathname, path, url } = target(raw)
    if (pathname === "/api/stands") return { stands }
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
    if (pathname === "/api/knowledge/history") {
      const list = state.versions[path] ?? []
      const commit = url.searchParams.get("commit_sha")
      if (commit) {
        const hit = list.find((item) => item.commit_sha === commit)
        if (!hit) throw new ApiError(404, "版本不存在")
        return { path, ...hit }
      }
      return { path, versioned: !state.files[path]?.unversioned, versions: list.map(({ content: _c, diff: _d, ...meta }) => meta) }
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
  const put = vi.spyOn(api, "put").mockImplementation(async (raw) => { throw new Error(`Unexpected PUT ${raw}`) })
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
    if (raw === "/api/tree/reveal" || raw === "/api/knowledge/open") {
      return { status: "opened" }
    }
    if (raw === "/api/knowledge/revert") {
      const { path, commit_sha } = body as { path: string; commit_sha: string }
      const hit = (state.versions[path] ?? []).find((item) => item.commit_sha === commit_sha)!
      const etag = write(path, hit.content)
      return { path, etag, restored_from: commit_sha, version_recorded: true, commit_sha: "restored-sha" }
    }
    if (raw === "/api/knowledge/remove") {
      const { path } = body as { path: string }
      delete state.files[path]
      for (const list of Object.values(state.dirs)) {
        const idx = list.findIndex((item) => item.path === path)
        if (idx >= 0) list.splice(idx, 1)
      }
      return { trash_id: `trash-${path}`, version_recorded: true }
    }
    if (raw === "/api/knowledge/unremove") {
      const { trash_id } = body as { trash_id: string }
      const path = trash_id.replace(/^trash-/, "")
      state.files[path] = { content: "恢复的正文", etag: `"v99-${path}"` }
      const parent = path.includes("/") ? path.slice(0, path.lastIndexOf("/")) : ""
      ;(state.dirs[parent] ??= []).push(file(path))
      return { ...file(path), version_recorded: true }
    }
    if (raw === "/api/knowledge/import") {
      const { target: dir, files: sent } = body as { target: string; files: { path: string; content: string }[] }
      const imported = sent.map((item) => (dir ? `${dir}/${item.path}` : item.path))
      for (let i = 0; i < sent.length; i++) write(imported[i], sent[i].content)
      return { imported, skipped: [], version_recorded: true, commit_sha: "import-sha" }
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
      validateSearch: (search: Record<string, unknown>): { path?: string } => ({
        path: typeof search.path === "string" && search.path ? search.path : undefined,
      }),
    }),
    createRoute({ getParentRoute: () => rootRoute, path: "/stands/$standId", component: () => <p>Stand 页面</p> }),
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
  sessionStorage.clear()
  useKnowledgeTreeView.setState({ expanded: [] })
  useOpenDocs.setState({ paths: [], collapsed: false, height: null })
  useKnowledgeTreeView.setState({ collapsed: false })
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

    expect(await screen.findByRole("heading", { name: "动态", level: 1 })).toBeInTheDocument()
    const first = await screen.findByRole("link", { name: /^2026-12-16/ })
    expect(first).toHaveAttribute("href", `/knowledge?path=${encodeURIComponent("team/评审助手/memory/2026-12-16.md")}`)
    // memory 目录在界面上叫「记忆」
    expect(first).toHaveTextContent("team / 评审助手 / 记忆")
    expect(screen.getByRole("link", { name: /^关于你/ })).toHaveAttribute("href", "/knowledge?path=USER.md")
    expect(get).toHaveBeenCalledWith("/api/tree/recent?limit=30")
  })

  it("marks 动态 as the current page when no path is given", async () => {
    backend()
    mount("/knowledge")
    await screen.findByRole("heading", { name: "动态", level: 1 })
    expect(tree().getByRole("link", { name: "动态" })).toHaveAttribute("aria-current", "page")
  })

  it.each(["/knowledge?path=%2F", "/knowledge?path=notes"])("does not mark 动态 as the current page at %s", async (url) => {
    backend({ dirs: { notes: [] } })
    mount(url)
    await screen.findByRole("navigation", { name: "知识库目录" })
    expect(tree().getByRole("link", { name: "动态" })).not.toHaveAttribute("aria-current")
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
    for (const name of ["新建文件", "新建文件夹", "新建 Stand"]) expect(screen.getByRole("button", { name })).toBeEnabled()
    // 根目录不能重命名、移动；也不算「动态」
    expect(screen.queryByRole("button", { name: "重命名" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "移动" })).not.toBeInTheDocument()
    expect(tree().getByRole("link", { name: "动态" })).not.toHaveAttribute("aria-current")
  })

  it("lists a Stand's directory under the Stand's name with a link to the Stand", async () => {
    backend({ dirs })
    mount(`/knowledge?path=${encodeURIComponent("team/评审助手")}`)

    expect(await screen.findByRole("heading", { name: "评审助手", level: 1 })).toBeInTheDocument()
    const rows = within(await screen.findByRole("list", { name: "文件夹内容" })).getAllByRole("link")
    expect(rows.map(row => row.textContent)).toEqual(["记忆文件夹", "AGENTS"])
    expect(rows[1]).toHaveAttribute("href", `/knowledge?path=${encodeURIComponent("team/评审助手/AGENTS.md")}`)
    for (const name of ["新建文件", "新建文件夹", "新建 Stand"]) expect(screen.getByRole("button", { name })).toBeEnabled()
    // 路径在顶上：第一段是归属的 Stand，它目录下面没有更多层
    const location = within(screen.getByRole("navigation", { name: "当前位置" }))
    expect(location.getAllByRole("link").map(link => link.getAttribute("href"))).toEqual(["/stands/review"])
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
    // 和 VS Code 一样：展开发现是空的，箭头去掉、不再提示「还没有内容」
    await waitFor(() => expect(tree().queryByRole("button", { name: /notes$/ })).not.toBeInTheDocument())
    expect(tree().getByRole("link", { name: "notes" })).toBeInTheDocument()
    expect(tree().queryByText("还没有内容")).not.toBeInTheDocument()
  })

  it("says a missing folder is gone", async () => {
    backend({ dirs })
    mount("/knowledge?path=gone")

    expect(await screen.findByText("这个文件夹不存在，可能已被重命名或移走。")).toBeInTheDocument()
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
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

    await user.click(await screen.findByRole("button", { name: "新建文件" }))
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
  const dirs = { "": [folder("notes"), folder("archive"), file("USER.md")], notes: [file("notes/plan.md")] }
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
    // 文件名只在顶上路径的最后一段，点它重命名
    expect(within(screen.getByRole("navigation", { name: "当前位置" })).getByRole("button", { name: "plan.md" })).toHaveAttribute("title", "点击重命名")
    expect(screen.queryByRole("button", { name: "移动" })).not.toBeInTheDocument()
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

  it("冲突后需对照新版本明确覆盖，期间再有修改仍需确认", async () => {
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

    expect(await screen.findByLabelText("最新版本")).toHaveTextContent("别处的改动")
    expect(toast.success).not.toHaveBeenCalled()
    expect(screen.getByRole("textbox", { name: "编辑plan" })).toHaveValue("我的改动")
    expect(state.files["notes/plan.md"].content).toBe("别处的改动")
    await waitFor(() => expect(reads()).toBe(readsBefore + 1))

    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled()
    const newest = write("notes/plan.md", "另外的修改")
    await user.click(screen.getByRole("button", { name: "用草稿覆盖此版本" }))
    await waitFor(() => expect(putWithMeta).toHaveBeenLastCalledWith(planUrl, { content: "我的改动" }, { "If-Match": theirs }))
    await waitFor(() => expect(screen.getByLabelText("最新版本")).toHaveTextContent("另外的修改"))
    expect(state.files["notes/plan.md"].content).toBe("另外的修改")
    await user.type(editor, "和另外的修改")
    await user.click(screen.getByRole("button", { name: "用草稿覆盖此版本" }))
    await waitFor(() => expect(putWithMeta).toHaveBeenLastCalledWith(planUrl, { content: "我的改动和另外的修改" }, { "If-Match": newest }))
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("已保存"))
    expect(state.files["notes/plan.md"].content).toBe("我的改动和另外的修改")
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
    expect(screen.queryByRole("button", { name: /USER\.md/ })).not.toBeInTheDocument()
    expect(screen.queryByRole("link", { name: /全局 Stand/ })).not.toBeInTheDocument()
    // 目录树和「已打开」里各有一条，都标成当前
    for (const link of tree().getAllByRole("link", { name: "关于你" })) expect(link).toHaveAttribute("aria-current", "page")
  })

  it("only treats the USER.md at the root as 关于你", async () => {
    backend({ dirs, files: { "notes/USER.md": "另一份" } })
    mount("/knowledge?path=notes%2FUSER.md")
    expect(await screen.findByRole("heading", { name: "USER", level: 1 })).toBeInTheDocument()
    expect(within(screen.getByRole("navigation", { name: "当前位置" })).getByRole("button", { name: "USER.md" })).toBeInTheDocument()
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
    const location = within(await screen.findByRole("navigation", { name: "当前位置" }))
    // 顶上的路径里指向 Stand 页的只有第一段，就是归属的 Stand
    const owner = await waitFor(() => location.getAllByRole("link").filter(link => link.getAttribute("href")?.startsWith("/stands/")))
    expect(owner).toHaveLength(1)
    expect(owner[0]).toHaveAccessibleName(name)
    expect(owner[0]).toHaveAttribute("href", href)
  })

  it("renames a document through the tree API and follows it to the new path", async () => {
    const { post } = backend({ dirs, files })
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")

    // 点标题就地重命名；文件名不带 .md 显示，存的时候补上
    await user.click(await screen.findByRole("button", { name: "plan.md" }))
    const name = screen.getByRole("textbox", { name: "文件名" })
    expect(name).toHaveValue("plan")
    await user.clear(name)
    await user.type(name, "roadmap{Enter}")

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/rename", { path: "notes/plan.md", new_name: "roadmap.md" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/roadmap.md" }))
    expect(toast.success).toHaveBeenCalledWith("已重命名")
  })

  it("moves a document to another folder and follows it", async () => {
    const { post } = backend({ dirs, files })
    const { router } = mount("/knowledge?path=notes%2Fplan.md")

    // 在目录树里把文档拖到另一个文件夹上
    await screen.findByRole("button", { name: "plan.md" })
    const data = new Map<string, string>()
    const dataTransfer = { setData: (type: string, value: string) => data.set(type, value), getData: (type: string) => data.get(type) ?? "", get types() { return [...data.keys()] }, effectAllowed: "", dropEffect: "" }
    fireEvent.dragStart(await tree().findByRole("link", { name: "plan" }), { dataTransfer })
    const archive = tree().getByRole("link", { name: "archive" })
    fireEvent.dragOver(archive, { dataTransfer })
    fireEvent.drop(archive, { dataTransfer })

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/move", { path: "notes/plan.md", new_parent: "archive" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "archive/plan.md" }))
    expect(toast.success).toHaveBeenCalledWith("已移到archive")
  })

  it("打开过的文件列在「已打开」里，关掉正在看的那个就跳到旁边一个", async () => {
    backend({ dirs: { ...dirs, "": [folder("notes"), file("a.md"), file("USER.md")] }, files: { ...files, "a.md": "A" } })
    const { user, router } = mount("/knowledge?path=a.md")
    await screen.findByText("A")
    await user.click(tree().getByRole("link", { name: "关于你" }))
    await screen.findByText("我是产品经理")
    const open = within(screen.getByRole("region", { name: "已打开" }))
    expect(open.getAllByRole("link").map(link => link.textContent)).toEqual(["a", "关于你"])
    await user.click(open.getByRole("button", { name: "关闭关于你" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "a.md" }))
    expect(open.getAllByRole("link")).toHaveLength(1)
  })

  it("收起当前文档所在的文件夹后不会被自动展开回来", async () => {
    backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    await screen.findByRole("heading", { name: "plan", level: 1 })
    await user.click(await tree().findByRole("button", { name: "收起notes" }))
    await new Promise(resolve => setTimeout(resolve, 50))
    expect(tree().getByRole("button", { name: "展开notes" })).toHaveAttribute("aria-expanded", "false")
    expect(tree().queryByRole("link", { name: "plan" })).not.toBeInTheDocument()
  })

  it("在目录上就地重命名，不弹窗", async () => {
    const { post } = backend({ dirs, files })
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")
    await screen.findByRole("heading", { name: "plan", level: 1 })
    fireEvent.contextMenu(await tree().findByRole("link", { name: "plan" }))
    await user.click(within(screen.getByRole("menu")).getByRole("menuitem", { name: "重命名" }))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    const name = tree().getByRole("textbox", { name: "文件名" })
    expect(name).toHaveValue("plan")
    await user.clear(name)
    await user.type(name, "roadmap{Enter}")
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/rename", { path: "notes/plan.md", new_name: "roadmap.md" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/roadmap.md" }))
  })

  it("目录树右键菜单：在访达中显示、在文件夹里新建", async () => {
    const { post } = backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    await screen.findByRole("heading", { name: "plan", level: 1 })
    fireEvent.contextMenu(await tree().findByRole("link", { name: "plan" }))
    const menu = screen.getByRole("menu", { name: "目录操作" })
    expect(within(menu).queryByRole("menuitem", { name: "新建文件" })).not.toBeInTheDocument()
    await user.click(within(menu).getByRole("menuitem", { name: "在访达中显示" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/reveal", { path: "notes/plan.md" }))
    expect(screen.queryByRole("menu")).not.toBeInTheDocument()

    fireEvent.contextMenu(tree().getByRole("link", { name: "archive" }))
    await user.click(within(screen.getByRole("menu")).getByRole("menuitem", { name: "新建文件" }))
    expect(await screen.findByRole("dialog")).toBeInTheDocument()
  })

  it("Cmd 点选多项后一起拖到文件夹里", async () => {
    const { post } = backend({ dirs: { ...dirs, "": [folder("notes"), folder("archive"), file("a.md"), file("b.md"), file("USER.md")] }, files })
    mount("/knowledge?path=notes%2Fplan.md")
    await screen.findByRole("heading", { name: "plan", level: 1 })
    const a = await tree().findByRole("link", { name: "a" })
    const b = tree().getByRole("link", { name: "b" })
    fireEvent.click(a, { metaKey: true })
    fireEvent.click(b, { metaKey: true })
    expect(a).toHaveAttribute("aria-selected", "true")
    expect(b).toHaveAttribute("aria-selected", "true")
    const data = new Map<string, string>()
    const dataTransfer = { setData: (type: string, value: string) => data.set(type, value), getData: (type: string) => data.get(type) ?? "", get types() { return [...data.keys()] }, effectAllowed: "", dropEffect: "" }
    fireEvent.dragStart(b, { dataTransfer })
    const archive = tree().getByRole("link", { name: "archive" })
    fireEvent.dragOver(archive, { dataTransfer })
    fireEvent.drop(archive, { dataTransfer })
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/move", { path: "b.md", new_parent: "archive" }))
    // 当前打开的 notes/plan.md 也在多选里（Cmd 点第一下时带上当前这篇），一起移
    expect(post).toHaveBeenCalledWith("/api/tree/move", { path: "a.md", new_parent: "archive" })
    expect(post).toHaveBeenCalledWith("/api/tree/move", { path: "notes/plan.md", new_parent: "archive" })
  })

  it("does not call the backend when the name is unchanged", async () => {
    const { post } = backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click(await screen.findByRole("button", { name: "plan.md" }))
    await user.type(screen.getByRole("textbox", { name: "文件名" }), "{Enter}")

    await waitFor(() => expect(screen.queryByRole("textbox", { name: "文件名" })).not.toBeInTheDocument())
    expect(post).not.toHaveBeenCalled()
  })

  it("查看版本历史并恢复到旧版本；不记版本的文件不显示历史按钮", async () => {
    const { post } = backend({
      dirs: { "": [folder("notes"), file("AGENTS.md"), file("USER.md")], notes: [file("notes/plan.md")] },
      files: { ...files, "AGENTS.md": { content: "# 规则", unversioned: true } },
      versions: {
        "notes/plan.md": [
          { commit_sha: "sha-2", committed_at: "2026-12-27T10:00:00Z", author: "owner", summary: "保存", content: files["notes/plan.md"], diff: "@@ -1 +1 @@\n-旧计划\n+# 计划" },
          { commit_sha: "sha-1", committed_at: "2026-12-26T10:00:00Z", author: "stand", summary: "初稿", content: "# 旧计划\n\n周四发布", diff: "@@ -0,0 +1,3 @@\n+# 旧计划" },
        ],
      },
    })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    await screen.findByText("周五发布")

    await user.click(screen.getByRole("button", { name: "历史" }))
    const dialog = await screen.findByRole("dialog", { name: "历史" })
    expect(await within(dialog).findByText(/-\s*旧计划/)).toBeInTheDocument()
    await user.click(within(dialog).getByRole("button", { name: /Stand · 初稿/ }))
    await user.click(await within(dialog).findByRole("button", { name: "恢复到此版本" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith(
      "/api/knowledge/revert",
      { path: "notes/plan.md", commit_sha: "sha-1" },
      { "If-Match": '"v1-notes/plan.md"' },
    ))
    expect(await screen.findByText("周四发布")).toBeInTheDocument()

    cleanup()
    mount("/knowledge?path=AGENTS.md")
    await screen.findByRole("heading", { name: "规则", level: 1 })
    expect(screen.queryByRole("button", { name: "历史" })).not.toBeInTheDocument()
  })

  it("右键删除文档移入回收站并从已打开移除，点击撤销可恢复；Stand 不显示删除", async () => {
    const { post } = backend({
      dirs: { "": [{ kind: "stand", name: "team", path: "team", id: "team" }, folder("notes")], team: [], notes: [file("notes/plan.md")] },
      files,
    })
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")
    await screen.findByText("周五发布")

    // Stand 目录右键菜单不含删除
    fireEvent.contextMenu(await tree().findByRole("link", { name: "team" }))
    expect(within(screen.getByRole("menu")).queryByRole("menuitem", { name: "删除" })).not.toBeInTheDocument()

    // 文档右键菜单支持用本地应用打开与删除
    fireEvent.contextMenu(tree().getByRole("link", { name: "plan" }))
    expect(within(screen.getByRole("menu")).getByRole("menuitem", { name: "用本地应用打开" })).toBeInTheDocument()
    await user.click(within(screen.getByRole("menu")).getByRole("menuitem", { name: "删除" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/remove", { path: "notes/plan.md" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes" }))
    expect(useOpenDocs.getState().paths).toEqual([])

    const undoCall = vi.mocked(toast.success).mock.calls.find(([msg]) => msg === "已删除「plan」")
    const onUndo = (undoCall?.[1] as { action?: { onClick: () => void } } | undefined)?.action?.onClick
    expect(onUndo).toBeTypeOf("function")
    onUndo!()

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/unremove", { trash_id: "trash-notes/plan.md" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/plan.md" }))
    expect(await screen.findByText("恢复的正文")).toBeInTheDocument()
  })

  it("批量导入 Markdown 文档并自动过滤非 Markdown 与隐藏目录文件", async () => {
    const { post } = backend({ dirs, files })
    const { user, router } = mount("/knowledge?path=notes")
    await screen.findByRole("heading", { name: "notes", level: 1 })

    await user.click(screen.getByRole("button", { name: "导入文档" }))
    const dialog = within(await screen.findByRole("dialog", { name: "导入文档" }))
    const picked = ["vault/faq.md", "vault/cover.png", "vault/.obsidian/workspace.md"].map((rel) => {
      const item = new File([`# ${rel}`], rel.split("/").pop()!)
      Object.defineProperties(item, { webkitRelativePath: { value: rel }, text: { value: async () => `# ${rel}` } })
      return item
    })
    fireEvent.change(dialog.getByLabelText("选择要导入的文件夹"), { target: { files: picked } })

    expect(await dialog.findByText("vault/faq.md")).toBeInTheDocument()
    expect(dialog.getByText(/1 份文档/)).toHaveTextContent("另有 2 个其他文件不导入")
    await user.click(dialog.getByRole("button", { name: "导入" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/import", {
      target: "notes",
      files: [{ path: "vault/faq.md", content: "# vault/faq.md" }],
    }))
    expect(router.state.location.search).toEqual({ path: "notes" })
  })
})
