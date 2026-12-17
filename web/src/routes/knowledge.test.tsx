import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  Outlet,
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from "@tanstack/react-router"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { TreeEntry } from "@/api/stands"

const { apiGet, apiPost, errorToast } = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  errorToast: vi.fn(),
}))

vi.mock("@/api/client", async (importOriginal) => {
  const original = await importOriginal<typeof import("@/api/client")>()
  return { ...original, api: { ...original.api, get: apiGet, post: apiPost } }
})
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast }))

import { ApiError } from "@/api/client"
import { KnowledgePage } from "./knowledge"

const dirs: Record<string, TreeEntry[]> = {
  "": [
    { kind: "stand", name: "评审", path: "评审", id: "stand-1" },
    { kind: "folder", name: "资料", path: "资料" },
    { kind: "file", name: "USER.md", path: "USER.md" },
    { kind: "file", name: "README.md", path: "README.md" },
  ],
  "资料": [{ kind: "file", name: "笔记.md", path: "资料/笔记.md" }],
  "评审": [],
}
const files: Record<string, string> = {
  "README.md": "# 欢迎来到知识库",
  "资料/笔记.md": "笔记正文",
}

function mockApi() {
  apiGet.mockImplementation(async (url: string) => {
    const parsed = new URL(url, "http://x")
    const path = parsed.searchParams.get("path") ?? ""
    if (parsed.pathname === "/api/stands") {
      return { stands: [{ id: "root", name: "root", path: "", parent_id: "", cc_count: 0 }, { id: "stand-1", name: "评审", path: "评审", parent_id: "root", cc_count: 0 }] }
    }
    if (parsed.pathname === "/api/tree") {
      if (!(path in dirs)) throw new ApiError(404, "not found")
      return { entries: dirs[path] }
    }
    if (parsed.pathname === "/api/tree/file") {
      if (!(path in files)) throw new ApiError(404, "not found")
      return { path, content: files[path], etag: "e1" }
    }
    throw new Error(`unexpected GET ${url}`)
  })
}

function renderAt(url: string) {
  const rootRoute = createRootRoute({ component: Outlet })
  const knowledgeRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/knowledge",
    validateSearch: (search: Record<string, unknown>): { path?: string } => ({
      path: typeof search.path === "string" && search.path ? search.path : undefined,
    }),
    component: KnowledgePage,
  })
  const standRoute = createRoute({ getParentRoute: () => rootRoute, path: "/stands/$standId", component: () => null })
  const router = createRouter({
    routeTree: rootRoute.addChildren([knowledgeRoute, standRoute]),
    history: createMemoryHistory({ initialEntries: [url] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router as never} />
    </QueryClientProvider>,
  )
  return router
}

beforeEach(() => {
  window.scrollTo = vi.fn() as typeof window.scrollTo
  mockApi()
})
afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe("KnowledgePage", () => {
  it("renders root entries in the tree with Stand marked and 关于你 shortcut", async () => {
    renderAt("/knowledge")
    const tree = await screen.findByRole("navigation", { name: "知识库目录" })
    await within(tree).findByRole("link", { name: /README\.md/ })
    expect(within(tree).getByRole("link", { name: /资料/ })).toBeInTheDocument()
    expect(within(tree).getByRole("link", { name: "打开 Stand 评审" })).toHaveAttribute("href", "/stands/stand-1")
    expect(within(tree).getByRole("link", { name: "关于你" })).toHaveAttribute("href", expect.stringContaining("USER.md"))
    // 根目录的 USER.md 只在顶部出现一次
    expect(within(tree).queryByRole("link", { name: /USER\.md/ })).not.toBeInTheDocument()
  })

  it("lazily expands a folder and shows a selected file's content", async () => {
    const user = userEvent.setup()
    const router = renderAt("/knowledge")
    const tree = await screen.findByRole("navigation", { name: "知识库目录" })
    await user.click(await within(tree).findByRole("button", { name: "展开 资料" }))
    await user.click(await within(tree).findByRole("link", { name: /笔记\.md/ }))
    expect(await screen.findByText("笔记正文")).toBeInTheDocument()
    expect(router.state.location.search).toEqual({ path: "资料/笔记.md" })
    expect(apiGet).toHaveBeenCalledWith("/api/tree/file?path=%E8%B5%84%E6%96%99%2F%E7%AC%94%E8%AE%B0.md")
  })

  it("opens a file from the URL path directly", async () => {
    renderAt("/knowledge?path=README.md")
    expect(await screen.findByRole("heading", { name: "欢迎来到知识库" })).toBeInTheDocument()
  })

  it("creates a folder under the current folder", async () => {
    const user = userEvent.setup()
    apiPost.mockResolvedValue({ kind: "folder", name: "新目录", path: "资料/新目录" })
    const router = renderAt("/knowledge?path=%E8%B5%84%E6%96%99")
    await screen.findByRole("list", { name: "目录内容" })
    await user.click(screen.getByRole("button", { name: "新建目录" }))
    await user.type(screen.getByRole("textbox", { name: "名称" }), "新目录")
    await user.click(screen.getByRole("button", { name: "确定" }))
    await waitFor(() => expect(apiPost).toHaveBeenCalledWith("/api/tree/nodes", { parent: "资料", name: "新目录", kind: "folder" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "资料/新目录" }))
  })

  it("new file appends .md and opens it without calling the backend", async () => {
    const user = userEvent.setup()
    const router = renderAt("/knowledge")
    await screen.findByRole("list", { name: "目录内容" })
    await user.click(screen.getByRole("button", { name: "新建文件" }))
    await user.type(screen.getByRole("textbox", { name: "文件名" }), "计划")
    await user.click(screen.getByRole("button", { name: "打开" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "计划.md" }))
    expect(await screen.findByRole("button", { name: "新建" })).toBeInTheDocument()
    expect(apiPost).not.toHaveBeenCalled()
  })

  it("renaming the selected file keeps .md and updates the URL", async () => {
    const user = userEvent.setup()
    apiPost.mockResolvedValue({ kind: "file", name: "说明.md", path: "说明.md" })
    const router = renderAt("/knowledge?path=README.md")
    await screen.findByRole("heading", { name: "欢迎来到知识库" })
    await user.click(screen.getByRole("button", { name: "改名" }))
    const input = screen.getByRole("textbox", { name: "文件名" })
    expect(input).toHaveValue("README")
    await user.clear(input)
    await user.type(input, "说明")
    await user.click(screen.getByRole("button", { name: "确定" }))
    await waitFor(() => expect(apiPost).toHaveBeenCalledWith("/api/tree/rename", { path: "README.md", new_name: "说明.md" }))
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "说明.md" }))
  })

  it("shows backend conflict via errorToast", async () => {
    const user = userEvent.setup()
    apiPost.mockRejectedValue(new ApiError(409, "already exists"))
    renderAt("/knowledge")
    await screen.findByRole("list", { name: "目录内容" })
    await user.click(screen.getByRole("button", { name: "新建目录" }))
    await user.type(screen.getByRole("textbox", { name: "名称" }), "资料")
    await user.click(screen.getByRole("button", { name: "确定" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("新建目录失败：同名的项已存在（already exists）"))
  })

  it("新建 Stand opens the shared dialog with the current folder as parent", async () => {
    const user = userEvent.setup()
    renderAt("/knowledge?path=%E8%B5%84%E6%96%99")
    await screen.findByRole("list", { name: "目录内容" })
    await user.click(screen.getByRole("button", { name: "新建 Stand" }))
    expect(await screen.findByRole("dialog")).toBeInTheDocument()
    expect(screen.getByDisplayValue("资料")).toBeInTheDocument()
  })

  it("shows a missing folder state", async () => {
    renderAt("/knowledge?path=%E4%B8%8D%E5%AD%98%E5%9C%A8")
    expect(await screen.findByText("目录不存在")).toBeInTheDocument()
  })
})
