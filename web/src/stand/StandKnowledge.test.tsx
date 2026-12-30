import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { ApiError, api } from "@/api/client"
import type { CCRule, TreeEntry } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import { StandKnowledge } from "./StandKnowledge"
import type { Stand } from "./stands"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

const review: Stand = { id: "review", name: "评审助手", description: "看评审、给结论", character: "memory", path: "team/评审助手", parentId: "team", ccCount: 2 }
const globalStand: Stand = { id: "root", name: "全局 Stand", description: "", character: "core", global: true, path: "", parentId: "", ccCount: 0 }

const fileUrl = (path: string) => `/api/tree/file?${new URLSearchParams({ path })}`
const dirUrl = (path: string) => `/api/tree?${new URLSearchParams({ path })}`

function rule(id: string, standId: string, folder: string): CCRule {
  return { id, stand_id: standId, folder, state: "active", source: { kind: "conversation", ref: `sub-${id}` } }
}

/** 带状态的假后端：只有文件，目录由文件路径推出来；没有文件的目录是 404 */
function backend({ files = {}, cc = [] }: { files?: Record<string, string>; cc?: CCRule[] } = {}) {
  let version = 1
  const state = { files: Object.fromEntries(Object.entries(files).map(([path, content]) => [path, { content, etag: `"v1-${path}"` }])) }
  const write = (path: string, content: string) => {
    state.files[path] = { content, etag: `"v${++version}-${path}"` }
    return state.files[path].etag
  }
  const list = (dir: string) => {
    const prefix = dir ? `${dir}/` : ""
    const entries = new Map<string, TreeEntry>()
    for (const path of Object.keys(state.files)) {
      if (!path.startsWith(prefix)) continue
      const [name, ...deeper] = path.slice(prefix.length).split("/")
      entries.set(name, { kind: deeper.length ? "folder" : "file", name, path: prefix + name })
    }
    return [...entries.values()]
  }
  const get = vi.spyOn(api, "get").mockImplementation(async (raw) => {
    const url = new URL(raw, "http://test")
    const path = url.searchParams.get("path") ?? ""
    if (url.pathname === "/api/cc") return { cc }
    if (url.pathname === "/api/subscriptions") return []
    if (url.pathname === "/api/knowledge/doc-cc") return { cc: [], statuses: [] }
    if (/^\/api\/stands\/[^/]+\/knowledge$/.test(url.pathname)) return { docs: [], refs: [], shared: [], auto_send: false }
    if (url.pathname === "/api/tree") {
      const entries = list(path)
      if (!entries.length) throw new ApiError(404, "目录不存在")
      return { entries }
    }
    if (url.pathname === "/api/tree/file") {
      if (!state.files[path]) throw new ApiError(404, "文件不存在")
      return { path, ...state.files[path] }
    }
    throw new Error(`Unexpected GET ${raw}`)
  })
  const putWithMeta = vi.spyOn(api, "putWithMeta").mockImplementation(async (raw, body, headers) => {
    const path = new URL(raw, "http://test").searchParams.get("path") ?? ""
    const ifMatch = headers?.["If-Match"]
    // 和后端一样：带 If-Match 才比对，不带就直接写
    if (ifMatch && state.files[path]?.etag !== ifMatch) throw new ApiError(409, "文件已被修改")
    const etag = write(path, (body as { content: string }).content)
    return { body: { path, etag }, etag }
  })
  return { state, write, get, putWithMeta }
}

function mount(stand: Stand, search = "") {
  const rootRoute = createRootRoute()
  const routeTree = rootRoute.addChildren([
    createRoute({
      getParentRoute: () => rootRoute, path: "/stands/$standId/knowledge", component: () => <StandKnowledge stand={stand} />,
      // 和 app.tsx 里的写法一致
      validateSearch: (query: Record<string, unknown>): { file?: string } => ({ file: typeof query.file === "string" ? query.file : undefined }),
    }),
    createRoute({ getParentRoute: () => rootRoute, path: "/knowledge", component: () => <p>知识库页面</p> }),
  ])
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [`/stands/${stand.id}/knowledge${search}`] }) })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, user: userEvent.setup() }
}

const nav = () => within(screen.getByRole("navigation", { name: "Stand 知识目录" }))
const findNav = async () => within(await screen.findByRole("navigation", { name: "Stand 知识目录" }))
const selected = () => nav().getAllByRole("button", { pressed: true }).map(button => button.textContent)

beforeEach(() => {
  // 路由每次导航后会调 window.scrollTo，jsdom 没实现
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.mocked(errorToast).mockClear(); vi.mocked(toast.success).mockClear(); vi.mocked(toast.error).mockClear() })

describe("pinned files", () => {
  const files = {
    "team/评审助手/AGENTS.md": "# 评审助手\n\n先结论后理由",
    "team/评审助手/MEMORY.md": "周蕾负责登录页",
    "USER.md": "我是产品经理",
    // 不该读到的：别的 Stand 的工作指南、Stand 目录下同名的 USER.md
    "AGENTS.md": "全局的工作指南",
    "team/评审助手/USER.md": "不是这一份",
  }

  it("opens the Stand's own AGENTS.md as 工作指南 by default", async () => {
    const { get } = backend({ files })
    mount(review)

    expect(await screen.findByText("先结论后理由")).toBeInTheDocument()
    expect(screen.getByRole("region", { name: "工作指南" })).toBeInTheDocument()
    expect(selected()).toEqual(["工作指南AGENTS.md"])
    expect(nav().getAllByRole("button").slice(0, 3).map(button => button.textContent)).toEqual(["工作指南AGENTS.md", "长期记忆MEMORY.md", "关于你USER.md"])
    expect(get).toHaveBeenCalledWith(fileUrl("team/评审助手/AGENTS.md"))
    expect(get).not.toHaveBeenCalledWith(fileUrl("AGENTS.md"))
  })

  it("opens the Stand's MEMORY.md as 长期记忆", async () => {
    const { get } = backend({ files })
    const { user } = mount(review)

    await user.click((await findNav()).getByRole("button", { name: /长期记忆/ }))
    expect(await screen.findByText("周蕾负责登录页")).toBeInTheDocument()
    expect(screen.getByRole("region", { name: "长期记忆" })).toBeInTheDocument()
    expect(selected()).toEqual(["长期记忆MEMORY.md"])
    expect(get).toHaveBeenCalledWith(fileUrl("team/评审助手/MEMORY.md"))
  })

  it("opens the root USER.md as 关于你 whichever Stand it is opened from", async () => {
    const { get, putWithMeta } = backend({ files })
    const { user } = mount(review)

    await user.click((await findNav()).getByRole("button", { name: /关于你/ }))
    expect(await screen.findByText("我是产品经理")).toBeInTheDocument()
    expect(screen.getByRole("heading", { name: "关于你 所有 Stand 共用" })).toBeInTheDocument()
    expect(get).toHaveBeenCalledWith(fileUrl("USER.md"))
    expect(get).not.toHaveBeenCalledWith(fileUrl("team/评审助手/USER.md"))

    // 改的也是根目录那一份
    await user.click(screen.getByRole("button", { name: "编辑" }))
    await user.type(screen.getByRole("textbox", { name: "编辑关于你" }), "，在上海")
    await user.click(screen.getByRole("button", { name: "保存" }))
    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith(fileUrl("USER.md"), { content: "我是产品经理，在上海" }, { "If-Match": '"v1-USER.md"' }))
  })

  it("reads the global Stand's files from the workspace root", async () => {
    const { get } = backend({ files })
    mount(globalStand)

    expect(await screen.findByText("全局的工作指南")).toBeInTheDocument()
    expect(get).toHaveBeenCalledWith(fileUrl("AGENTS.md"))
    expect(get).toHaveBeenCalledWith(dirUrl("memory"))
    expect(get).toHaveBeenCalledWith(dirUrl("skills"))
  })

  it("shows the labels only for the pinned files, not on the heading of the others", async () => {
    backend({ files })
    mount(review)
    await screen.findByText("先结论后理由")
    expect(screen.getByRole("heading", { name: "工作指南" })).toBeInTheDocument()
    expect(screen.queryByText("所有 Stand 共用")).not.toBeInTheDocument()
  })
})

describe("memory and skills", () => {
  const files = {
    "team/评审助手/AGENTS.md": "# 评审助手",
    "team/评审助手/memory/2026-12-15.md": "评审改到周五",
    "team/评审助手/memory/2026-12-16.md": "## 今天\n\n## 明天\n\n继续跟进",
    "team/评审助手/skills/周报/SKILL.md": "# 周报\n\n每周五整理",
    "team/评审助手/skills/周报/template.md": "不单独列出来",
  }

  it("lists memory files and one entry per skill folder", async () => {
    const { get } = backend({ files })
    mount(review)

    const memory = within(await screen.findByRole("region", { name: "记忆" }))
    expect((await memory.findAllByRole("button")).map(button => button.textContent)).toEqual(["2026-12-15", "2026-12-16"])
    const skills = within(screen.getByRole("region", { name: "技能" }))
    await waitFor(() => expect(skills.getAllByRole("button").map(button => button.textContent)).toEqual(["新建技能", "周报"]))
    expect(screen.queryByText("还没有")).not.toBeInTheDocument()
    expect(get).toHaveBeenCalledWith(dirUrl("team/评审助手/memory"))
    expect(get).toHaveBeenCalledWith(dirUrl("team/评审助手/skills"))
  })

  it("treats a missing memory/ or skills/ directory as empty, not as an error", async () => {
    backend({ files: { "team/评审助手/AGENTS.md": "# 评审助手" } })
    mount(review)

    await screen.findByRole("heading", { name: "评审助手", level: 1 })
    expect(within(screen.getByRole("region", { name: "记忆" })).getByText("还没有")).toBeInTheDocument()
    expect(within(screen.getByRole("region", { name: "技能" })).getByText("还没有")).toBeInTheDocument()
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    expect(errorToast).not.toHaveBeenCalled()
  })

  it("opens a memory file read-only by default, with 更正内容 tucked under 更多", async () => {
    const { get, putWithMeta } = backend({ files })
    const { user } = mount(review)

    await user.click(await within(await screen.findByRole("region", { name: "记忆" })).findByRole("button", { name: "2026-12-15" }))
    expect(await screen.findByText("评审改到周五")).toBeInTheDocument()
    expect(get).toHaveBeenCalledWith(fileUrl("team/评审助手/memory/2026-12-15.md"))
    expect(screen.queryByRole("button", { name: "编辑" })).not.toBeInTheDocument()

    await user.click(screen.getByText("更多"))
    await user.click(screen.getByRole("button", { name: "更正内容" }))
    const editor = screen.getByRole("textbox", { name: "编辑2026-12-15" })
    expect(editor).toHaveValue("评审改到周五")
    await user.type(editor, "下午")
    await user.click(screen.getByRole("button", { name: "保存" }))
    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith(
      fileUrl("team/评审助手/memory/2026-12-15.md"), { content: "评审改到周五下午" }, { "If-Match": '"v1-team/评审助手/memory/2026-12-15.md"' }))
  })

  it("opens a skill's SKILL.md under the skill's name", async () => {
    const { get } = backend({ files })
    const { user } = mount(review)

    await user.click(await within(await screen.findByRole("region", { name: "技能" })).findByRole("button", { name: "周报" }))
    expect(await screen.findByText("每周五整理")).toBeInTheDocument()
    expect(screen.getByRole("region", { name: "周报" })).toBeInTheDocument()
    expect(get).toHaveBeenCalledWith(fileUrl("team/评审助手/skills/周报/SKILL.md"))
  })
})

describe("new skill", () => {
  const files = { "team/评审助手/AGENTS.md": "# 评审助手", "team/评审助手/skills/周报/SKILL.md": "# 周报\n\n每周五整理" }

  it.each(["a/b", "a\\b", ".hidden", "../逃出去"])("rejects the name %s", async (name) => {
    const { putWithMeta } = backend({ files })
    const { user } = mount(review)

    await user.click((await findNav()).getByRole("button", { name: "新建技能" }))
    await user.type(screen.getByRole("textbox", { name: "技能名称" }), name)
    await user.click(screen.getByRole("button", { name: "创建" }))

    expect(toast.error).toHaveBeenCalledWith("名称不能包含路径")
    // 仍然停在工作指南，没有进编辑
    expect(screen.getByRole("textbox", { name: "技能名称" })).toBeInTheDocument()
    expect(screen.queryByRole("textbox", { name: /^编辑/ })).not.toBeInTheDocument()
    expect(selected()).toEqual(["工作指南AGENTS.md"])
    expect(putWithMeta).not.toHaveBeenCalled()
  })

  it("opens a draft for skills/<name>/SKILL.md and creates the file only on 保存", async () => {
    const { putWithMeta, state } = backend({ files })
    const { user } = mount(review)

    await user.click((await findNav()).getByRole("button", { name: "新建技能" }))
    await user.type(screen.getByRole("textbox", { name: "技能名称" }), " 会议纪要 ")
    await user.click(screen.getByRole("button", { name: "创建" }))

    const editor = await screen.findByRole("textbox", { name: "编辑会议纪要" })
    expect(editor).toHaveValue("# 会议纪要\n\n## 何时使用\n\n## 步骤\n")
    expect(screen.getByRole("region", { name: "会议纪要" })).toBeInTheDocument()
    expect(screen.queryByRole("textbox", { name: "技能名称" })).not.toBeInTheDocument()
    expect(putWithMeta).not.toHaveBeenCalled()
    expect(Object.keys(state.files)).not.toContain("team/评审助手/skills/会议纪要/SKILL.md")

    await user.type(editor, "会后半小时内发出")
    await user.click(screen.getByRole("button", { name: "保存" }))

    // 新文件：不带 If-Match
    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith(
      fileUrl("team/评审助手/skills/会议纪要/SKILL.md"), { content: "# 会议纪要\n\n## 何时使用\n\n## 步骤\n会后半小时内发出" }, undefined))
    expect(putWithMeta).toHaveBeenCalledTimes(1)
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("已保存"))
    // 存完出现在技能列表里，并且选中
    expect(await within(screen.getByRole("region", { name: "技能" })).findByRole("button", { name: "会议纪要", pressed: true })).toBeInTheDocument()
    expect(screen.queryByRole("textbox", { name: "编辑会议纪要" })).not.toBeInTheDocument()
  })

  it("discards the draft on 取消 without creating anything", async () => {
    const { putWithMeta } = backend({ files })
    const { user } = mount(review)

    await user.click((await findNav()).getByRole("button", { name: "新建技能" }))
    await user.type(screen.getByRole("textbox", { name: "技能名称" }), "会议纪要")
    await user.click(screen.getByRole("button", { name: "创建" }))
    await user.click(await screen.findByRole("button", { name: "取消" }))

    expect(screen.queryByRole("textbox", { name: "编辑会议纪要" })).not.toBeInTheDocument()
    expect(putWithMeta).not.toHaveBeenCalled()
    expect(within(screen.getByRole("region", { name: "技能" })).queryByRole("button", { name: "会议纪要" })).not.toBeInTheDocument()
  })

  it("opens the existing skill instead of a draft when the name is taken", async () => {
    backend({ files })
    const { user } = mount(review)

    await within(await screen.findByRole("region", { name: "技能" })).findByRole("button", { name: "周报" })
    await user.click(nav().getByRole("button", { name: "新建技能" }))
    await user.type(screen.getByRole("textbox", { name: "技能名称" }), "周报")
    await user.click(screen.getByRole("button", { name: "创建" }))

    expect(await screen.findByText("每周五整理")).toBeInTheDocument()
    expect(screen.queryByRole("textbox", { name: "编辑周报" })).not.toBeInTheDocument()
  })
})

describe("editing", () => {
  const agents = "team/评审助手/AGENTS.md"

  it("saves with the ETag it read", async () => {
    const { putWithMeta } = backend({ files: { [agents]: "# 评审助手\n\n先结论后理由" } })
    const { user } = mount(review)

    await screen.findByText("先结论后理由")
    await user.click(screen.getByRole("button", { name: "编辑" }))
    const editor = screen.getByRole("textbox", { name: "编辑工作指南" })
    expect(editor).toHaveValue("# 评审助手\n\n先结论后理由")
    await user.type(editor, "，再给依据")
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith(fileUrl(agents), { content: "# 评审助手\n\n先结论后理由，再给依据" }, { "If-Match": `"v1-${agents}"` }))
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("已保存"))
    expect(await screen.findByText("先结论后理由，再给依据")).toBeInTheDocument()
    expect(screen.queryByRole("textbox", { name: "编辑工作指南" })).not.toBeInTheDocument()
  })

  it("keeps the draft on a 409, tells the user and picks up the new ETag", async () => {
    const { putWithMeta, write, state } = backend({ files: { [agents]: "原来的" } })
    const { user } = mount(review)

    await screen.findByText("原来的")
    await user.click(screen.getByRole("button", { name: "编辑" }))
    const editor = screen.getByRole("textbox", { name: "编辑工作指南" })
    await user.clear(editor)
    await user.type(editor, "我的改动")
    const theirs = write(agents, "Stand 自己改的")
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("文件已被别处修改，已重新读取；你的改动还在编辑框里，请合并后再保存"))
    expect(screen.getByRole("textbox", { name: "编辑工作指南" })).toHaveValue("我的改动")
    expect(state.files[agents].content).toBe("Stand 自己改的")
    expect(toast.success).not.toHaveBeenCalled()

    await waitFor(() => expect(screen.getByRole("button", { name: "保存" })).toBeEnabled())
    await user.click(screen.getByRole("button", { name: "保存" }))
    await waitFor(() => expect(putWithMeta).toHaveBeenLastCalledWith(fileUrl(agents), { content: "我的改动" }, { "If-Match": theirs }))
    await waitFor(() => expect(state.files[agents].content).toBe("我的改动"))
  })

  it("starts a missing 工作指南 from the Stand's name and description and creates it without If-Match", async () => {
    const { putWithMeta } = backend()
    const { user } = mount(review)

    expect(await screen.findByText("还没写")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "编辑" }))
    expect(screen.getByRole("textbox", { name: "编辑工作指南" })).toHaveValue("# 评审助手\n\n看评审、给结论\n\n## 执行规则\n\n## 回复规则\n")
    await user.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(putWithMeta).toHaveBeenCalledWith(fileUrl(agents), { content: "# 评审助手\n\n看评审、给结论\n\n## 执行规则\n\n## 回复规则\n" }, undefined))
  })

  it("starts other missing files empty", async () => {
    backend()
    const { user } = mount(review)

    await user.click((await findNav()).getByRole("button", { name: /长期记忆/ }))
    expect(await screen.findByText("还没写")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "编辑" }))
    expect(screen.getByRole("textbox", { name: "编辑长期记忆" })).toHaveValue("")
  })

  it("reports a failed read instead of presenting the file as unwritten", async () => {
    const { get } = backend({ files: { [agents]: "真正的工作指南" } })
    const original = get.getMockImplementation()!
    get.mockImplementation(async (path) => {
      if (path === fileUrl(agents)) throw new ApiError(500, "磁盘读不了")
      return original(path)
    })
    mount(review)

    await waitFor(() => expect(get).toHaveBeenCalledWith(fileUrl(agents)))
    await waitFor(() => expect(screen.queryByText("读取中…")).not.toBeInTheDocument())
    expect(screen.queryByText("还没写")).not.toBeInTheDocument()
    expect(screen.getByRole("alert")).toHaveTextContent("磁盘读不了")
  })

  it("never opens the editor on a starter draft while the stored file is still loading", async () => {
    const { get } = backend({ files: { [agents]: "真正的工作指南" } })
    const original = get.getMockImplementation()!
    let release!: () => void
    const gate = new Promise<void>(resolve => { release = resolve })
    get.mockImplementation(async (path) => {
      if (path === fileUrl(agents)) await gate
      return original(path)
    })
    const { user } = mount(review)

    expect(await screen.findByText("读取中…")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "编辑" }))
    release()

    await waitFor(() => expect(screen.queryByText("真正的工作指南") ?? screen.queryByDisplayValue("真正的工作指南")).toBeInTheDocument())
  })

  it("leaves edit mode when another file is picked", async () => {
    backend({ files: { [agents]: "# 评审助手", "team/评审助手/MEMORY.md": "周蕾负责登录页" } })
    const { user } = mount(review)

    await screen.findByRole("heading", { name: "评审助手", level: 1 })
    await user.click(screen.getByRole("button", { name: "编辑" }))
    await user.type(screen.getByRole("textbox", { name: "编辑工作指南" }), "没保存的改动")
    await user.click(nav().getByRole("button", { name: /长期记忆/ }))

    expect(await screen.findByText("周蕾负责登录页")).toBeInTheDocument()
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument()
  })
})

describe("empty sections", () => {
  it("offers 还没写 under an empty ## section and enters edit mode from it", async () => {
    const content = "# 评审助手\n\n## 执行规则\n\n## 回复规则\n\n先结论后理由\n\n## 其他\n"
    backend({ files: { "team/评审助手/AGENTS.md": content } })
    const { user } = mount(review)

    await screen.findByText("先结论后理由")
    const prompts = screen.getAllByRole("button", { name: "还没写" })
    // 执行规则、其他是空的；回复规则有内容
    expect(prompts).toHaveLength(2)
    expect(screen.getByRole("heading", { name: "执行规则" }).nextElementSibling).toContainElement(prompts[0])
    expect(screen.getByRole("heading", { name: "回复规则" }).nextElementSibling).toHaveTextContent("先结论后理由")

    await user.click(prompts[0])
    expect(screen.getByRole("textbox", { name: "编辑工作指南" })).toHaveValue(content)
  })

  it("renders Stand knowledge with KnowledgeMarkdown (GFM tables and sanitized exported HTML)", async () => {
    const content = "# 评审助手\n\n| 规则 | 说明 |\n| --- | --- |\n| 优先级 | <span style=\"color:red\">高</span> |\n"
    backend({ files: { "team/评审助手/AGENTS.md": content } })
    mount(review)

    expect(await screen.findByRole("table")).toBeInTheDocument()
    expect(screen.getByText("高").closest("[data-doc-body]")).not.toBeNull()
    expect(screen.queryByText(/<span/)).not.toBeInTheDocument()
  })

  it("shows memory files as written, without 还没写 prompts", async () => {
    backend({ files: { "team/评审助手/memory/2026-12-16.md": "## 今天\n\n## 明天\n\n继续跟进" } })
    mount(review, "?file=memory%2F2026-12-16.md")

    expect(await screen.findByText("继续跟进")).toBeInTheDocument()
    expect(screen.getByRole("heading", { name: "今天" })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "还没写" })).not.toBeInTheDocument()
  })

  it("does not call a ## section empty when it is split into ### subsections", async () => {
    backend({ files: { "team/评审助手/AGENTS.md": "## 执行规则\n\n### 接到评审\n\n先看改动范围\n" } })
    mount(review)

    await screen.findByText("先看改动范围")
    expect(screen.queryByRole("button", { name: "还没写" })).not.toBeInTheDocument()
  })
})

describe("work folders", () => {
  it("lists the distinct folders of this Stand's CCs, linking into the knowledge base", async () => {
    backend({
      files: { "team/评审助手/AGENTS.md": "# 评审助手" },
      cc: [rule("1", "review", "产品评审群"), rule("2", "review", "产品评审群"), rule("3", "review", "发布群"), rule("4", "ops", "别人的目录")],
    })
    mount(review)

    const folders = within(await screen.findByRole("region", { name: "工作目录" }))
    const links = folders.getAllByRole("link")
    expect(links.map(link => link.textContent)).toEqual(["产品评审群知识库 ›", "发布群知识库 ›"])
    expect(links[0]).toHaveAttribute("href", `/knowledge?path=${encodeURIComponent("team/评审助手/产品评审群")}`)
    expect(links[1]).toHaveAttribute("href", `/knowledge?path=${encodeURIComponent("team/评审助手/发布群")}`)
  })

  it("links the global Stand's work folders from the workspace root", async () => {
    backend({ cc: [rule("1", "root", "周蕾")] })
    mount(globalStand)
    expect(await screen.findByRole("link", { name: /周蕾/ })).toHaveAttribute("href", `/knowledge?path=${encodeURIComponent("周蕾")}`)
  })

  it("leaves the section out when no CC is handed to this Stand", async () => {
    const { get } = backend({ cc: [rule("4", "ops", "别人的目录")] })
    mount(review)
    await waitFor(() => expect(get).toHaveBeenCalledWith("/api/cc"))
    await screen.findByText("还没写")
    expect(screen.queryByRole("region", { name: "工作目录" })).not.toBeInTheDocument()
  })
})

describe("?file= search param", () => {
  const files = {
    "team/评审助手/AGENTS.md": "工作指南的内容",
    "team/评审助手/MEMORY.md": "长期记忆的内容",
    "USER.md": "关于你的内容",
    "team/评审助手/memory/2026-12-16.md": "那天的记忆",
    "team/评审助手/skills/周报/SKILL.md": "周报的步骤",
  }

  it.each([
    ["AGENTS.md", "工作指南", "工作指南的内容"],
    ["MEMORY.md", "长期记忆", "长期记忆的内容"],
    ["USER.md", "关于你", "关于你的内容"],
    ["memory/2026-12-16.md", "2026-12-16", "那天的记忆"],
    ["skills/周报/SKILL.md", "周报", "周报的步骤"],
  ])("opens %s when asked to", async (requested, title, content) => {
    backend({ files })
    mount(review, `?file=${encodeURIComponent(requested)}`)
    expect(await screen.findByText(content)).toBeInTheDocument()
    expect(screen.getByRole("region", { name: title })).toBeInTheDocument()
  })

  it("falls back to 工作指南 for a file outside the Stand's knowledge", async () => {
    const { get } = backend({ files: { ...files, "team/评审助手/产品评审群/notes.md": "工作目录里的文档" } })
    mount(review, `?file=${encodeURIComponent("产品评审群/notes.md")}`)
    expect(await screen.findByText("工作指南的内容")).toBeInTheDocument()
    expect(get).not.toHaveBeenCalledWith(fileUrl("team/评审助手/产品评审群/notes.md"))
  })
})
