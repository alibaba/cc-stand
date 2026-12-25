import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { EditorView } from "@codemirror/view"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { ApiError, api } from "@/api/client"
import type { RecentFile, StandInfo, TreeEntry } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import { KnowledgePage } from "./KnowledgePage"
import { useStandLauncherControl } from "./StandLauncher"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

// Stand 的名字就是它的目录名
const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "team", name: "team", path: "team", parent_id: "root", cc_count: 0 },
  { id: "review", name: "评审助手", path: "team/评审助手", parent_id: "team", cc_count: 0 },
]

/** 带状态的假后端：一棵 workspace 树（目录、文件带 ETag）；没登记的请求直接报错 */
function backend(init: {
  dirs?: Record<string, TreeEntry[]>
  files?: Record<string, string>
  recent?: RecentFile[]
} = {}) {
  let version = 1
  // 用例之间共用同一份初始数据：这里复制一份再改
  const state = {
    dirs: structuredClone({ "": [], ...init.dirs }) as Record<string, TreeEntry[]>,
    files: Object.fromEntries(Object.entries(init.files ?? {}).map(([path, content]) => [path, { content, etag: `"v1-${path}"` }])),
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
      const { parent, name, kind } = body as { parent: string; name: string; kind: "folder" | "stand" | "file" }
      const path = parent ? `${parent}/${name}` : name
      if (kind === "file") {
        write(path, "")
        ;(state.dirs[parent] ??= []).push(file(path))
        return { ...file(path), version_recorded: true }
      }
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
      validateSearch: (search: Record<string, unknown>): { path?: string } => ({
        path: typeof search.path === "string" && search.path ? search.path : undefined,
      }),
    }),
    createRoute({ getParentRoute: () => rootRoute, path: "/stands/$standId", component: () => <p>Stand 页面</p> }),
  ])
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [url] }) })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, client, user: userEvent.setup() }
}

const folder = (path: string): TreeEntry => ({ kind: "folder", name: path.split("/").pop()!, path })
const file = (path: string): TreeEntry => ({ kind: "file", name: path.split("/").pop()!, path })
/** 右键左侧目录里的一项，返回弹出的菜单 */
const contextMenu = async (user: ReturnType<typeof userEvent.setup>, name: string | RegExp) => {
  await screen.findByRole("navigation", { name: "知识库目录" })
  await user.pointer({ keys: "[MouseRight]", target: await tree().findByRole("link", { name }) })
  return within(await screen.findByRole("menu"))
}
/** 正文编辑器；jsdom 里模拟不了在 contenteditable 上打字，直接用编辑器自己的接口改 */
const editor = async (title: string) => {
  const content = await screen.findByRole("textbox", { name: `${title}的正文` })
  const view = EditorView.findFromDOM(content.closest<HTMLElement>(".cm-editor")!)!
  return {
    content, view,
    text: () => view.state.doc.toString(),
    write: (text: string) => act(() => view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text }, selection: { anchor: text.length } })),
    append: (text: string) => act(() => view.dispatch({ changes: { from: view.state.doc.length, insert: text } })),
    press: (key: string, options = {}) => fireEvent.keyDown(content, { key, ...options }),
    save: () => fireEvent.keyDown(content, { key: "s", ctrlKey: true }),
  }
}
const tree = () => within(screen.getByRole("navigation", { name: "知识库目录" }))

// CodeMirror 在 requestAnimationFrame 里量字宽和定位补全框会调 Range 测量接口，jsdom 没实现
const emptyRect: DOMRect = { x: 0, y: 0, width: 0, height: 0, top: 0, right: 0, bottom: 0, left: 0, toJSON: () => ({}) }
Range.prototype.getBoundingClientRect ??= () => emptyRect
Range.prototype.getClientRects ??= () => Object.assign([] as DOMRect[], { item: () => null })

beforeEach(() => {
  // 路由每次导航后会调 window.scrollTo，jsdom 没实现
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  sessionStorage.clear()
})
afterEach(async () => {
  cleanup()
  await new Promise(resolve => setTimeout(resolve)) // 离开时的保存要赶在假后端撤掉之前发出
  vi.restoreAllMocks(); vi.mocked(errorToast).mockClear(); vi.mocked(toast.success).mockClear()
})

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

  it.each(["/knowledge?path=%2F", "/knowledge?path=notes"])("does not mark 最近 as the current page at %s", async (url) => {
    backend({ dirs: { notes: [] } })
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
    expect(rows.map(row => row.textContent)).toEqual(["team", "记忆", "notes", "关于你", "README"])
    expect(rows[0]).toHaveAttribute("href", "/knowledge?path=team")
    expect(rows[3]).toHaveAttribute("href", "/knowledge?path=USER.md")
    for (const name of ["新建文档", "新建文件夹", "导入文档"]) expect(tree().getByRole("button", { name })).toBeEnabled()
    expect(tree().getByRole("link", { name: "最近" })).not.toHaveAttribute("aria-current")
  })

  it("puts folders before documents and shows when a document changed", async () => {
    backend({ dirs: { notes: [{ ...file("notes/a.md"), modified_at: "2020-12-12T02:00:00Z" }, folder("notes/b")], "": [folder("notes")] } })
    mount("/knowledge?path=notes")
    const rows = within(await screen.findByRole("list", { name: "文件夹内容" })).getAllByRole("link")
    expect(rows.map(row => row.textContent)).toEqual(["b", expect.stringMatching(/^a12\D12\D* \d/)])
  })

  it("lists a Stand's directory under the Stand's name with a link to the Stand", async () => {
    backend({ dirs })
    mount(`/knowledge?path=${encodeURIComponent("team/评审助手")}`)

    expect(await screen.findByRole("heading", { name: "评审助手", level: 1 })).toBeInTheDocument()
    const rows = within(await screen.findByRole("list", { name: "文件夹内容" })).getAllByRole("link")
    expect(rows.map(row => row.textContent)).toEqual(["记忆", "AGENTS"])
    expect(rows[1]).toHaveAttribute("href", `/knowledge?path=${encodeURIComponent("team/评审助手/AGENTS.md")}`)
    const header = within(screen.getByRole("heading", { level: 1 }).closest("header")!)
    expect(header.getByRole("link", { name: "评审助手" })).toHaveAttribute("href", "/stands/review")
    const location = within(screen.getByRole("navigation", { name: "当前位置" }))
    expect(location.getByRole("link", { name: "全部" })).toHaveAttribute("href", "/knowledge?path=%2F")
    expect(location.getByRole("link", { name: "team" })).toHaveAttribute("href", "/knowledge?path=team")
    // 当前这一级就是标题，不在路径里重复
    expect(location.queryByText("评审助手")).not.toBeInTheDocument()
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

  it("says a missing folder is gone and offers nothing to do with it", async () => {
    backend({ dirs })
    mount("/knowledge?path=gone")

    expect(await screen.findByText("这个文件夹不存在，可能已被改名或移走。")).toBeInTheDocument()
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "这个文件夹的更多操作" })).not.toBeInTheDocument()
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

  it("creates a document from the tree in the current folder and opens it ready to write", async () => {
    const { post, putWithMeta } = backend({ dirs })
    const { user, router } = mount("/knowledge?path=notes")

    await screen.findByRole("navigation", { name: "知识库目录" })
    await user.click(tree().getByRole("button", { name: "新建文档" }))
    await user.type(await tree().findByRole("textbox", { name: "新文档的名字" }), "发布计划{Enter}")

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/nodes", { parent: "notes", name: "发布计划.md", kind: "file" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/发布计划.md" }))
    expect(post).toHaveBeenCalledTimes(1)
    const document = await editor("发布计划")
    expect(document.content).toHaveFocus()
    document.write("# 发布计划")
    document.save()
    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith(`/api/tree/file?path=${encodeURIComponent("notes/发布计划.md")}&draft=1`, { content: "# 发布计划" }, { "If-Match": '"v2-notes/发布计划.md"' }))
  })

  it("creates a folder inside another one from its context menu", async () => {
    const { post } = backend({ dirs })
    const { user, router } = mount("/knowledge?path=%2F")

    await user.click((await contextMenu(user, "notes")).getByRole("menuitem", { name: "新建文件夹" }))
    await user.type(await tree().findByRole("textbox", { name: "新文件夹的名字" }), "2026{Enter}")

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/nodes", { parent: "notes", name: "2026", kind: "folder" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/2026" }))
    expect(await screen.findByRole("heading", { name: "2026", level: 1 })).toBeInTheDocument()
  })

  it("creates a Stand below another Stand from its menu, not below plain folders", async () => {
    const { post } = backend({ dirs })
    const { user, router } = mount("/knowledge?path=%2F")

    expect((await contextMenu(user, "notes")).queryByRole("menuitem", { name: /Stand/ })).not.toBeInTheDocument()
    await user.keyboard("{Escape}")
    const menu = await contextMenu(user, "team")
    // Stand 不能在这里删
    expect(menu.queryByRole("menuitem", { name: "删除" })).not.toBeInTheDocument()
    await user.click(menu.getByRole("menuitem", { name: "新建下级 Stand…" }))
    const dialog = await screen.findByRole("dialog", { name: "新建 Stand" })
    await user.type(within(dialog).getByRole("textbox", { name: "名称" }), "报销助手")
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/nodes", expect.objectContaining({ parent: "team", name: "报销助手", kind: "stand" })))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "team/报销助手" }))
  })

  it("explains a rejected name and keeps what was typed; Escape gives up without calling the backend", async () => {
    const { post } = backend({ dirs })
    post.mockRejectedValue(new ApiError(409, "already exists"))
    const { user } = mount("/knowledge?path=notes")

    await screen.findByRole("navigation", { name: "知识库目录" })
    await user.click(tree().getByRole("button", { name: "新建文件夹" }))
    const input = await tree().findByRole("textbox", { name: "新文件夹的名字" })
    await user.type(input, "2026{Enter}")
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("新建文件夹失败：同名的项已存在（already exists）"))
    expect(input).toHaveValue("2026")
    await user.type(input, "{Escape}")
    expect(input).not.toBeInTheDocument()
    expect(post).toHaveBeenCalledTimes(1)
  })

  it("offers to write or import in an empty folder", async () => {
    backend({ dirs })
    const { user } = mount("/knowledge?path=notes")
    await user.click(await screen.findByRole("button", { name: "写一篇" }))
    expect(await tree().findByRole("textbox", { name: "新文档的名字" })).toBeInTheDocument()
  })
})

describe("documents", () => {
  const dirs = { "": [folder("notes"), file("USER.md")], notes: [file("notes/plan.md")] }
  const files = { "notes/plan.md": "# 计划\n\n## 目标\n\n周五发布\n\n## 风险\n\n暂无", "USER.md": "我是产品经理" }
  const planUrl = "/api/tree/file?path=notes%2Fplan.md"
  const planSave = `${planUrl}&draft=1`

  it("shows a document rendered, with an outline that follows what is written", async () => {
    backend({ dirs, files })
    mount("/knowledge?path=notes%2Fplan.md")

    const document = await editor("plan")
    // 标记藏起来了；正文有大标题时，文件名放在路径里，大纲也不列它
    expect(document.content.querySelector(".md-h2")).toHaveTextContent(/^目标$/)
    expect(screen.getByRole("heading", { name: "plan", level: 1 })).toHaveClass("sr-only")
    expect(screen.getByRole("navigation", { name: "当前位置" })).toHaveTextContent("全部/notes/plan")
    const outline = () => within(screen.getByRole("navigation", { name: "本页大纲" })).getAllByRole("button").map(button => button.textContent)
    expect(outline()).toEqual(["目标", "风险"])
    document.append("\n\n### 新的一节")
    expect(outline()).toEqual(["目标", "风险", "新的一节"])
  })

  it("shows Markdown marks only on the line being edited", async () => {
    backend({ dirs, files: { "notes/plan.md": "一 **重点** `代码` [链接](https://example.com)\n- [ ] 待办\n- 项\n\n| 甲 | 乙 |\n| --- | --- |\n| 1 | 2 |\n\n[普通方括号]" } })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    const { content, view, text } = await editor("plan")
    const lines = () => [...content.querySelectorAll(".cm-line")].map(line => line.textContent)
    expect(lines().slice(0, 3)).toEqual(["一 重点 代码 链接", " 待办", "• 项"])
    expect(content.querySelector(".md-link")).toHaveAttribute("data-url", "https://example.com")
    expect(content.querySelectorAll(".md-link")).toHaveLength(1)
    expect(await within(content).findByRole("cell", { name: "2" })).toBeInTheDocument()

    act(() => { view.focus(); view.dispatch({ selection: { anchor: 0 } }) })
    await waitFor(() => expect(lines()[0]).toBe("一 **重点** `代码` [链接](https://example.com)"))
    expect(lines()[2]).toBe("• 项")
    act(() => view.dispatch({ selection: { anchor: text().indexOf("| 1") } }))
    expect(within(content).queryByRole("table")).not.toBeInTheDocument()

    await user.click(within(content).getByRole("checkbox", { name: "未完成" }))
    expect(text()).toContain("- [x] 待办")
  })

  it("does not take the properties at the top of a file for headings", async () => {
    backend({ dirs, files: { "notes/plan.md": "---\ntitle: 计划\n---\n\n## 一\n\n## 二" } })
    mount("/knowledge?path=notes%2Fplan.md")
    const { content } = await editor("plan")
    expect(content.querySelectorAll(".md-properties")).toHaveLength(3)
    expect(within(screen.getByRole("navigation", { name: "本页大纲" })).getAllByRole("button").map(button => button.textContent)).toEqual(["一", "二"])
  })

  it("continues lists on Enter and formats with the keyboard", async () => {
    backend({ dirs, files: { "notes/plan.md": "" } })
    mount("/knowledge?path=notes%2Fplan.md")
    const { view, text, write, press } = await editor("plan")
    write("1. 一")
    press("Enter")
    expect(text()).toBe("1. 一\n2. ")
    write("重点")
    act(() => view.dispatch({ selection: { anchor: 0, head: 2 } }))
    press("b", { ctrlKey: true })
    expect(text()).toBe("**重点**")
    press("b", { ctrlKey: true })
    expect(text()).toBe("重点")
  })

  it.each([
    ["1. 一", "1. 一\n2. "],
    ["1. ", "1. \n2. "],
    ["一段话\n1. ", "一段话\n1. \n2. "],
    ["1.一", "1.一\n2."],
    ["1、一", "1、一\n2、"],
    ["一段话\n2. 二", "一段话\n2. 二\n3. "],
    ["- 一", "- 一\n- "],
    // 空的一项再回车结束列表
    ["1. 一\n2. ", "1. 一\n"],
    ["1.一\n2.", "1.一\n"],
    ["- 一\n- ", "- 一\n"],
    // 代码块：补上结尾；已经有结尾的只换行；后面还有别的代码块时也补得对
    ["```js", "```js\n\n```\n"],
    ["```\n一\n```", "```\n一\n```\n"],
    // 不是列表
    ["3.14 是圆周率", "3.14 是圆周率\n"],
    ["```\n1. 一", "```\n1. 一\n"],
  ])("Enter after %j gives %j", async (before, after) => {
    backend({ dirs, files: { "notes/plan.md": "" } })
    mount("/knowledge?path=notes%2Fplan.md")
    const { text, write, press } = await editor("plan")
    write(before)
    press("Enter")
    expect(text()).toBe(after)
  })

  it("suggests languages after ``` and opens a highlighted block with the chosen one", async () => {
    backend({ dirs, files: { "notes/plan.md": "" } })
    mount("/knowledge?path=notes%2Fplan.md")
    const { view, content, text, write, press } = await editor("plan")
    act(() => view.focus())
    const type = (value: string) => act(() => view.dispatch({ ...view.state.replaceSelection(value), userEvent: "input.type" }))
    write("\n```sql\nselect 1\n```")
    act(() => view.dispatch({ selection: { anchor: 0 } }))
    type("```")
    type("js")
    const options = within(await screen.findByRole("listbox")).getAllByRole("option").map((option) => option.textContent)
    expect(options).toEqual(["js", "jsx", "json"])
    await new Promise(resolve => setTimeout(resolve, 100)) // 列表刚弹出时不接受回车，免得误选
    press("Enter")
    // 后面那个代码块的 ``` 没有被当成这个的结尾
    expect(text()).toBe("```js\n\n```\n```sql\nselect 1\n```")
    type("const a = 1")
    expect(text()).toContain("```js\nconst a = 1\n```")
    await waitFor(() => expect([...content.querySelectorAll(".md-codeblock span")].some(span => span.textContent === "const" && span.className)).toBe(true))
    // 光标离开后 ``` 藏起来，只留语言名
    act(() => view.dispatch({ selection: { anchor: text().length } }))
    expect(content.querySelector(".md-codeblock-first")).toHaveTextContent(/^js$/)
  })

  it("saves by itself after a pause, with the ETag it read, one save at a time", async () => {
    const { putWithMeta, state } = backend({ dirs, files })
    mount("/knowledge?path=notes%2Fplan.md")
    const { write, text } = await editor("plan")
    write("## 新")
    write("## 新目标")
    expect(putWithMeta).not.toHaveBeenCalled()
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("已保存"), { timeout: 3000 })
    expect(putWithMeta).toHaveBeenCalledTimes(1)
    expect(putWithMeta).toHaveBeenCalledWith(planSave, { content: "## 新目标" }, { "If-Match": '"v1-notes/plan.md"' })
    write("## 再改")
    await waitFor(() => expect(state.files["notes/plan.md"].content).toBe("## 再改"), { timeout: 3000 })
    expect(putWithMeta).toHaveBeenLastCalledWith(planSave, { content: "## 再改" }, { "If-Match": '"v2-notes/plan.md"' })
    expect(text()).toBe("## 再改")
  })

  it("saves when leaving, without asking anything", async () => {
    const { state } = backend({ dirs, files })
    const confirm = vi.spyOn(window, "confirm")
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")
    ;(await editor("plan")).write("马上离开")
    await user.click(tree().getByRole("link", { name: "全部" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "/" }))
    await waitFor(() => expect(state.files["notes/plan.md"].content).toBe("马上离开"))
    expect(confirm).not.toHaveBeenCalled()
  })

  it("keeps what could not be saved when leaving and picks it up again", async () => {
    const { putWithMeta, state } = backend({ dirs, files })
    const save = putWithMeta.getMockImplementation()!
    putWithMeta.mockRejectedValue(new ApiError(500, "磁盘写不了"))
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    ;(await editor("plan")).write("还没存上")
    await user.click(tree().getByRole("link", { name: "全部" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("「plan」刚才的改动没有保存：磁盘写不了。再打开它时内容还在"))
    putWithMeta.mockImplementation(save)
    await user.click(await tree().findByRole("link", { name: "plan" }))
    expect((await editor("plan")).text()).toBe("还没存上")
    await waitFor(() => expect(state.files["notes/plan.md"].content).toBe("还没存上"))
  })

  it("does not save a Stand's instructions while they are being written", async () => {
    const { state } = backend({ dirs, files: { "team/AGENTS.md": "旧指南" } })
    mount(`/knowledge?path=${encodeURIComponent("team/AGENTS.md")}`)
    const { write, content } = await editor("AGENTS")
    write("新指南")
    await new Promise(resolve => setTimeout(resolve, 1000))
    expect(state.files["team/AGENTS.md"].content).toBe("旧指南")
    fireEvent.blur(content)
    await waitFor(() => expect(state.files["team/AGENTS.md"].content).toBe("新指南"))
  })

  it("keeps the line endings of the file", async () => {
    const { state } = backend({ dirs, files: { "notes/plan.md": "一\r\n二\r\n" } })
    mount("/knowledge?path=notes%2Fplan.md")
    const { append, save, text } = await editor("plan")
    expect(text()).toBe("一\n二\n")
    append("三")
    save()
    await waitFor(() => expect(state.files["notes/plan.md"].content).toBe("一\r\n二\r\n三"))
  })

  it("takes over changes made elsewhere when nothing is unsaved", async () => {
    const { write: changeElsewhere, putWithMeta } = backend({ dirs, files })
    const { client } = mount("/knowledge?path=notes%2Fplan.md")
    const { text } = await editor("plan")
    changeElsewhere("notes/plan.md", "别处的改动")
    await act(() => client.invalidateQueries())
    await waitFor(() => expect(text()).toBe("别处的改动"))
    expect(putWithMeta).not.toHaveBeenCalled()
  })

  it("does not mistake a document that disappeared for a new one", async () => {
    const { state } = backend({ dirs, files })
    const { client } = mount("/knowledge?path=notes%2Fplan.md")
    await screen.findByText("周五发布")
    delete state.files["notes/plan.md"]
    void client.invalidateQueries()
    expect(await screen.findByText("这份文档不在这里了，可能已被改名、移走或删除。")).toBeInTheDocument()
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument()
  })

  it.each([["保留我的", "我的改动"], ["用别处的", "别处的改动"]])("asks which one to keep when the document also changed elsewhere: %s", async (choice, kept) => {
    const { putWithMeta, write: changeElsewhere, state } = backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    const { write, save, text } = await editor("plan")
    write("我的改动")
    const theirs = changeElsewhere("notes/plan.md", "别处的改动")
    save()

    expect(await screen.findByRole("alert")).toHaveTextContent("这份文档刚被别处改过，你的改动还没有保存。")
    expect(text()).toBe("我的改动")
    expect(state.files["notes/plan.md"].content).toBe("别处的改动")
    await waitFor(() => expect(screen.getByRole("button", { name: choice })).toBeEnabled())
    await user.click(screen.getByRole("button", { name: choice }))
    await waitFor(() => expect(state.files["notes/plan.md"].content).toBe(kept))
    expect(text()).toBe(kept)
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument())
    if (choice === "保留我的") expect(putWithMeta).toHaveBeenLastCalledWith(planSave, { content: "我的改动" }, { "If-Match": theirs })
    else expect(putWithMeta).toHaveBeenCalledTimes(1)
  })

  it("says when a save failed and saves on retry", async () => {
    const { putWithMeta, state } = backend({ dirs, files })
    putWithMeta.mockRejectedValueOnce(new ApiError(500, "磁盘写不了"))
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    const { write, save, text } = await editor("plan")
    write("改了")
    save()
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("没有保存：磁盘写不了"))
    expect(text()).toBe("改了")
    await user.click(screen.getByRole("button", { name: "再试一次" }))
    await waitFor(() => expect(state.files["notes/plan.md"].content).toBe("改了"))
  })

  it("opens a document that does not exist yet ready to write and creates it with the first words", async () => {
    const { putWithMeta, state } = backend({ dirs, files })
    mount("/knowledge?path=notes%2Fnew.md")
    const { write, save, text, view } = await editor("new")
    expect(text()).toBe("")
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    save()
    expect(putWithMeta).not.toHaveBeenCalled()
    write("第一版")
    save()
    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith("/api/tree/file?path=notes%2Fnew.md&draft=1", { content: "第一版" }, undefined))
    // 建出来之后还是同一个编辑器，光标不丢
    await waitFor(() => expect(screen.getByRole("button", { name: "这份文档的更多操作" })).toBeInTheDocument())
    expect((await editor("new")).view).toBe(view)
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
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument()
  })

  it("titles the root USER.md 关于你, shared by every Stand, without rename or move", async () => {
    backend({ dirs, files })
    mount("/knowledge?path=USER.md")

    expect(await screen.findByRole("heading", { name: "关于你", level: 1 })).toBeInTheDocument()
    expect(await screen.findByText("我是产品经理")).toBeInTheDocument()
    expect(screen.getByText("所有 Stand 共用")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "改名" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "移动" })).not.toBeInTheDocument()
    expect(screen.queryByRole("link", { name: /全局 Stand/ })).not.toBeInTheDocument()
    expect(tree().getByRole("link", { name: "关于你" })).toHaveAttribute("aria-current", "page")
  })

  it("only treats the USER.md at the root as 关于你", async () => {
    backend({ dirs, files: { "notes/USER.md": "另一份" } })
    mount("/knowledge?path=notes%2FUSER.md")
    expect(await screen.findByRole("heading", { name: "USER", level: 1 })).toBeInTheDocument()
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

  it("renames a document in place through the tree API and follows it to the new path", async () => {
    const { post } = backend({ dirs, files })
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click((await contextMenu(user, "plan")).getByRole("menuitem", { name: "改名" }))
    const name = await tree().findByRole("textbox", { name: "plan的新名字" })
    // 文件名不带 .md 显示，存的时候补上
    expect(name).toHaveValue("plan")
    await user.clear(name)
    await user.type(name, "roadmap{Enter}")

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/rename", { path: "notes/plan.md", new_name: "roadmap.md" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/roadmap.md" }))
    expect(toast.success).toHaveBeenCalledWith("已改名")
    expect(post).toHaveBeenCalledTimes(1)
  })

  it("moves a document to another folder and follows it", async () => {
    const { post } = backend({ dirs, files })
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")

    await user.click((await contextMenu(user, "plan")).getByRole("menuitem", { name: "移动到…" }))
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
    await user.click((await contextMenu(user, "plan")).getByRole("menuitem", { name: "改名" }))
    await user.type(await tree().findByRole("textbox", { name: "plan的新名字" }), "{Enter}")
    expect(tree().queryByRole("textbox")).not.toBeInTheDocument()
    expect(post).not.toHaveBeenCalled()
  })

  it("moves a document by dragging it onto a folder, and only where it can go", async () => {
    const { post } = backend({ dirs: { "": [folder("archive"), folder("notes")], notes: [file("notes/plan.md")], archive: [] }, files })
    const { router } = mount("/knowledge?path=notes%2Fplan.md")
    const dataTransfer = { setData: vi.fn(), effectAllowed: "" }
    await screen.findByRole("navigation", { name: "知识库目录" })
    fireEvent.dragStart(await tree().findByRole("link", { name: "plan" }), { dataTransfer })
    // 已经在这个文件夹里：不接受
    expect(fireEvent.dragOver(tree().getByRole("link", { name: "notes" }), { dataTransfer })).toBe(true)
    fireEvent.drop(tree().getByRole("link", { name: "notes" }), { dataTransfer })
    expect(post).not.toHaveBeenCalled()
    expect(fireEvent.dragOver(tree().getByRole("link", { name: "archive" }), { dataTransfer })).toBe(false)
    fireEvent.drop(tree().getByRole("link", { name: "archive" }), { dataTransfer })
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/move", { path: "notes/plan.md", new_parent: "archive" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "archive/plan.md" }))
  })

  it("deletes a document, goes back to its folder and can undo", async () => {
    const { post } = backend({ dirs, files })
    post.mockImplementation(async (raw) => raw === "/api/knowledge/remove" ? { trash_id: "t-1", version_recorded: true } : { ...file("notes/plan.md"), version_recorded: true })
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")
    await user.click(await screen.findByRole("button", { name: "这份文档的更多操作" }))
    await user.click(screen.getByRole("menuitem", { name: "删除" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/remove", { path: "notes/plan.md" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes" }))
    const [message, options] = vi.mocked(toast.success).mock.calls.at(-1)! as unknown as [string, { action: { label: string; onClick: () => void } }]
    expect(message).toBe("已删除「plan」")
    options.action.onClick()
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/unremove", { trash_id: "t-1" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "notes/plan.md" }))
  })

  it("explains why files a Stand uses cannot be deleted", async () => {
    const { post } = backend({ dirs, files })
    post.mockRejectedValue(new ApiError(400, "tree: invalid path"))
    const { user, router } = mount("/knowledge?path=notes%2Fplan.md")
    await user.click((await contextMenu(user, "notes")).getByRole("menuitem", { name: "删除" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("里面有 Stand 或它在用的文件，不能在这里删除"))
    expect(router.state.location.search).toEqual({ path: "notes/plan.md" })
  })

  it("opens documents with a local app and only shows folders", async () => {
    const { post } = backend({ dirs, files })
    post.mockResolvedValue({ status: "opened" })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    await user.click((await contextMenu(user, "plan")).getByRole("menuitem", { name: "用本地应用打开" }))
    await waitFor(() => expect(post).toHaveBeenLastCalledWith("/api/knowledge/open", { path: "notes/plan.md", reveal: false }))
    const menu = await contextMenu(user, "notes")
    expect(menu.queryByRole("menuitem", { name: "用本地应用打开" })).not.toBeInTheDocument()
    await user.click(menu.getByRole("menuitem", { name: "在文件夹中显示" }))
    await waitFor(() => expect(post).toHaveBeenLastCalledWith("/api/knowledge/open", { path: "notes", reveal: true }))
  })

  it("imports the Markdown files of a folder and leaves the rest", async () => {
    const { post } = backend({ dirs, files })
    post.mockResolvedValue({ imported: ["notes/vault/一.md"], skipped: [{ path: "notes/vault/二.md", reason: "exists" }], version_recorded: true })
    const { user } = mount("/knowledge?path=notes")
    await screen.findByRole("navigation", { name: "知识库目录" })
    await user.click(tree().getByRole("button", { name: "导入文档" }))
    const dialog = within(await screen.findByRole("dialog", { name: "导入文档" }))
    const picked = ["vault/一.md", "vault/二.md", "vault/图.png", "vault/.obsidian/x.md"].map((path) => {
      const item = new File([`内容 ${path}`], path.split("/").pop()!)
      // jsdom 没有实现这两样
      Object.defineProperties(item, { webkitRelativePath: { value: path }, text: { value: async () => `内容 ${path}` } })
      return item
    })
    fireEvent.change(dialog.getByLabelText("选择要导入的文件夹"), { target: { files: picked } })
    expect(await dialog.findByText("vault/一.md")).toBeInTheDocument()
    expect(dialog.getByText(/2 份文档/)).toHaveTextContent("另有 2 个其他文件不导入")
    await user.click(dialog.getByRole("button", { name: "导入" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/import", { target: "notes", files: [
      { path: "vault/一.md", content: "内容 vault/一.md" }, { path: "vault/二.md", content: "内容 vault/二.md" },
    ] }))
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("已导入 1 份文档，跳过 1 份（同名的已经有了）"))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
  })

  it("imports a dropped folder, outside the memory folder that was open, and says when nothing is versioned there", async () => {
    const { post } = backend({ dirs: { "": [folder("我")], 我: [folder("我/memory")], "我/memory": [] } })
    post.mockResolvedValueOnce({ imported: ["我/库/一.md"], skipped: [] })
    const { user, router } = mount("/knowledge?path=" + encodeURIComponent("我/memory"))
    await screen.findByRole("navigation", { name: "知识库目录" })
    await user.click(tree().getByRole("button", { name: "导入文档" }))
    const dialog = within(await screen.findByRole("dialog", { name: "导入文档" }))
    expect(dialog.getByRole("combobox", { name: "目标目录" })).toHaveValue("我")

    const entry = (fullPath: string, children?: unknown[]) => ({
      fullPath, name: fullPath.split("/").pop(), isFile: !children,
      file: (done: (file: unknown) => void) => done({ size: 1, text: async () => `内容 ${fullPath}` }),
      // 和浏览器一样分批给，最后给空的
      createReader: () => { const rest = [...(children ?? [])]; return { readEntries: (done: (batch: unknown[]) => void) => done(rest.splice(0, 1)) } },
    })
    const dropped = entry("/库", [entry("/库/一.md"), entry("/库/图.png"), entry("/库/.obsidian", [entry("/库/.obsidian/x.md")])])
    fireEvent.drop(dialog.getByTestId("import-drop"), { dataTransfer: { items: [{ webkitGetAsEntry: () => dropped }] } })
    expect(await dialog.findByText("库/一.md")).toBeInTheDocument()
    await user.click(dialog.getByRole("button", { name: "导入" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/import", { target: "我", files: [{ path: "库/一.md", content: "内容 /库/一.md" }] }))
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("已导入 1 份文档。这里是 Stand 的工作目录，里面的文档不记版本"))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "我" }))
  })

  it("moves through the menu with the keyboard and gives focus back on Escape", async () => {
    backend({ dirs, files })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    const button = await screen.findByRole("button", { name: "这份文档的更多操作" })
    await user.click(button)
    expect(screen.getByRole("menuitem", { name: "改名" })).toHaveFocus()
    await user.keyboard("{ArrowDown}")
    expect(screen.getByRole("menuitem", { name: "移动到…" })).toHaveFocus()
    await user.keyboard("{ArrowUp}{ArrowUp}")
    expect(screen.getByRole("menuitem", { name: "删除" })).toHaveFocus()
    await user.keyboard("{Escape}")
    expect(screen.queryByRole("menu")).not.toBeInTheDocument()
    expect(button).toHaveFocus()
  })
})

describe("the launcher", () => {
  it("is shown quietly the first time the knowledge base is opened in a session", async () => {
    backend()
    const before = useStandLauncherControl.getState().signal
    mount("/knowledge")
    await screen.findByRole("heading", { name: "最近", level: 1 })
    expect(useStandLauncherControl.getState()).toMatchObject({ signal: before + 1, quiet: true })
    cleanup()
    mount("/knowledge")
    await screen.findByRole("heading", { name: "最近", level: 1 })
    expect(useStandLauncherControl.getState().signal).toBe(before + 1)
  })
})

describe("history", () => {
  const files = { "notes/plan.md": "现在的内容" }
  const versions = [
    { commit_sha: "c3", committed_at: "2026-12-24T08:00:00Z", author: "owner", summary: "保存" },
    { commit_sha: "c2", committed_at: "2026-12-24T07:00:00Z", author: "stand", summary: "改名或移动" },
    { commit_sha: "c1", committed_at: "2026-12-23T07:00:00Z", author: "cc-stand", summary: "改动前的内容" },
  ]
  const details: Record<string, { content: string; diff: string }> = {
    c3: { content: "现在的内容", diff: "diff --git a/plan.md b/plan.md\n--- a/plan.md\n+++ b/plan.md\n@@ -1 +1 @@\n-原文\n+现在的内容\n\\ No newline at end of file\n" },
    c2: { content: "原文", diff: "" },
    c1: { content: "原文", diff: "@@ -0,0 +1 @@\n+原文\n" },
  }

  /** 在假后端上接历史接口；history 传错误时读历史失败 */
  function withHistory(history: { versioned: boolean; versions: typeof versions } | Error, revert?: () => unknown) {
    const server = backend({ files })
    const get = server.get.getMockImplementation()!
    server.get.mockImplementation(async (raw) => {
      const url = new URL(raw, "http://test")
      if (url.pathname !== "/api/knowledge/history") return get(raw)
      if (history instanceof Error) throw history
      const commit = url.searchParams.get("commit_sha")
      return commit ? { ...versions.find(item => item.commit_sha === commit), ...details[commit] } : history
    })
    server.post.mockImplementation(async (raw) => {
      if (raw !== "/api/knowledge/revert") throw new Error(`Unexpected POST ${raw}`)
      return revert?.() ?? { path: "notes/plan.md", etag: server.write("notes/plan.md", "原文"), version_recorded: true }
    })
    return server
  }
  const open = async () => {
    const view = mount("/knowledge?path=notes%2Fplan.md")
    await screen.findByText("现在的内容")
    await view.user.click(screen.getByRole("button", { name: "历史" }))
    return { ...view, dialog: within(await screen.findByRole("dialog", { name: "历史" })) }
  }

  it("shows what each version changed and restores one with the current ETag", async () => {
    const { post } = withHistory({ versioned: true, versions })
    const { user, dialog } = await open()

    // 默认看最新一版：和现在一样，不用恢复；不把文件头当成改动
    expect(await dialog.findByText("+现在的内容")).toBeInTheDocument()
    expect(dialog.getByText("-原文")).toBeInTheDocument()
    expect(dialog.queryByText(/diff --git|^--- |No newline|^…$/)).not.toBeInTheDocument()
    expect(dialog.getByRole("button", { name: "恢复到此版本" })).toBeDisabled()
    expect(dialog.getByText("本人 · 保存")).toBeInTheDocument()

    await user.click(dialog.getByRole("button", { name: /Stand · 改名或移动/ }))
    expect(await dialog.findByText("只改了名字或位置，内容没变。")).toBeInTheDocument()

    await user.click(dialog.getByRole("button", { name: /自动补记 · 改动前的内容/ }))
    expect(await dialog.findByText("+原文")).toBeInTheDocument()
    await user.click(dialog.getByRole("button", { name: "看全文" }))
    expect(dialog.getByText("原文")).toBeInTheDocument()
    await user.click(dialog.getByRole("button", { name: "恢复到此版本" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/revert", { path: "notes/plan.md", commit_sha: "c1" }, { "If-Match": '"v1-notes/plan.md"' }))
    expect(toast.success).toHaveBeenCalledWith("已恢复")
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
    expect(await screen.findByText("原文")).toBeInTheDocument()
  })

  it("shows the restored version even when there were unsaved changes in conflict", async () => {
    const server = withHistory({ versioned: true, versions })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    const { write, save, text } = await editor("plan")
    write("我的改动")
    server.write("notes/plan.md", "别处的改动")
    save()
    await screen.findByRole("alert")
    await user.click(screen.getByRole("button", { name: "历史" }))
    const dialog = within(await screen.findByRole("dialog", { name: "历史" }))
    await user.click(await dialog.findByRole("button", { name: /自动补记/ }))
    await dialog.findByText("+原文")
    await user.click(dialog.getByRole("button", { name: "恢复到此版本" }))
    await waitFor(() => expect(text()).toBe("原文"))
    expect(screen.queryByText(/刚被别处改过/)).not.toBeInTheDocument()
    expect(server.state.files["notes/plan.md"].content).toBe("原文")
  })

  it("rereads a document that changed meanwhile so that restoring again works", async () => {
    let stale = true
    const server = withHistory({ versioned: true, versions }, () => {
      if (!stale) return undefined
      stale = false
      server.write("notes/plan.md", "外部改动")
      throw new ApiError(409, "tree: content changed")
    })
    const { user, dialog } = await open()
    await user.click(await dialog.findByRole("button", { name: /自动补记/ }))
    await dialog.findByText("+原文")
    await user.click(dialog.getByRole("button", { name: "恢复到此版本" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("文档刚被别处修改，这次没有恢复；已重新读取，可以再点一次恢复"))
    await screen.findByText("外部改动")
    await user.click(dialog.getByRole("button", { name: "恢复到此版本" }))
    await waitFor(() => expect(server.post).toHaveBeenLastCalledWith("/api/knowledge/revert", { path: "notes/plan.md", commit_sha: "c1" }, { "If-Match": '"v2-notes/plan.md"' }))
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("已恢复"))
  })

  it.each([
    ["no versions yet", { versioned: true, versions: [] }, "还没有以前的版本，下次保存时开始记。"],
    ["an unversioned file", { versioned: false, versions: [] }, "这类文件不记版本。"],
    ["a server that cannot run git", new ApiError(503, "没有找到 git"), "读取失败：没有找到 git"],
  ])("explains %s", async (_name, history, text) => {
    withHistory(history)
    const { dialog } = await open()
    expect(await dialog.findByText(text)).toBeInTheDocument()
    expect(dialog.queryByRole("button", { name: "恢复到此版本" })).not.toBeInTheDocument()
  })

  it("does not show git headers for a version that created an empty document", async () => {
    const empty = { commit_sha: "c0", committed_at: "2026-12-24T08:00:00Z", author: "owner", summary: "保存" }
    const server = withHistory({ versioned: true, versions: [empty] })
    const get = server.get.getMockImplementation()!
    server.get.mockImplementation(async (raw) => raw.includes("commit_sha=c0")
      ? { ...empty, content: "", diff: "diff --git a/plan.md b/plan.md\nnew file mode 100644\nindex 0000000..e69de29\n" }
      : get(raw))
    const { dialog } = await open()
    expect(await dialog.findByText("这一版是空文档。")).toBeInTheDocument()
    expect(dialog.queryByText(/diff --git|new file mode/)).not.toBeInTheDocument()
  })

  it("has no history button on files that keep no versions, also after saving", async () => {
    const { get, state } = backend({ files: { "team/MEMORY.md": "记忆" } })
    const read = get.getMockImplementation()!
    get.mockImplementation(async (raw) => raw.startsWith("/api/tree/file") ? { ...await read(raw) as object, unversioned: true } : read(raw))
    mount(`/knowledge?path=${encodeURIComponent("team/MEMORY.md")}`)
    const { write, save } = await editor("MEMORY")
    expect(screen.queryByRole("button", { name: "历史" })).not.toBeInTheDocument()
    write("新记忆")
    save()
    await waitFor(() => expect(state.files["team/MEMORY.md"].content).toBe("新记忆"))
    expect(await screen.findByText("已保存")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "历史" })).not.toBeInTheDocument()
  })

  it("has no history button on 关于你", async () => {
    backend({ files: { "USER.md": "我" } })
    mount("/knowledge?path=USER.md")
    await screen.findByText("我")
    expect(screen.queryByRole("button", { name: "历史" })).not.toBeInTheDocument()
  })

  it("says so when a save or rename was not recorded", async () => {
    const { putWithMeta, post } = backend({ dirs: { "": [folder("notes")], notes: [file("notes/plan.md")] }, files })
    putWithMeta.mockResolvedValue({ body: { path: "notes/plan.md", etag: "v2", version_recorded: false, commit_error: "没有找到 git" }, etag: "v2" })
    post.mockResolvedValue({ kind: "file", name: "b.md", path: "notes/b.md", version_recorded: false, commit_error: "没有找到 git" })
    const { user } = mount("/knowledge?path=notes%2Fplan.md")
    const { write, save } = await editor("plan")
    write("改了")
    save()
    expect(await screen.findByText("已保存，没有记下版本")).toHaveAttribute("title", "没有找到 git")
    await user.click((await contextMenu(user, "plan")).getByRole("menuitem", { name: "改名" }))
    const name = await tree().findByRole("textbox", { name: "plan的新名字" })
    await user.clear(name)
    await user.type(name, "b{Enter}")
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("已改名，但没有记下版本：没有找到 git"))
    expect(toast.success).not.toHaveBeenCalled()
  })
})
