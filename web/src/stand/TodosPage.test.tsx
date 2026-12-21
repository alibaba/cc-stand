import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import { clearRecentCreatedTodosForTest } from "./api"
import { TodosPage } from "./TodosPage"

function renderTodosPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const rootRoute = createRootRoute({ component: TodosPage })
  const indexRoute = createRoute({ getParentRoute: () => rootRoute, path: "/", component: TodosPage })
  const router = createRouter({
    routeTree: rootRoute.addChildren([indexRoute]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
}

describe("TodosPage", () => {
  beforeEach(() => {
    vi.spyOn(api, "get").mockImplementation((path) => {
      if (path === "/api/plugins" || path.startsWith("/api/plugins?")) {
        return Promise.resolve({
          plugins: [
            {
              id: "todos",
              name: "待办",
              official: true,
              builtin: true,
              installed: true,
              enabled: true,
              status: "active",
            },
          ],
        })
      }
      if (path.startsWith("/api/plugins/todos")) {
        const url = new URL(path, "http://localhost")
        const page = Number(url.searchParams.get("page") || "1")
        const q = url.searchParams.get("q") || ""
        if (q) {
          return Promise.resolve({
            tasks: [{ id: "match-1", title: `服务端命中：${q}`, done: false, priority: 30 }],
            page: 1,
            size: 20,
            has_more: false,
          })
        }
        if (page === 1) {
          return Promise.resolve({
            tasks: [{ id: "old-1", title: "第一页已有待办", done: false, priority: 20 }],
            page: 1,
            size: 20,
            has_more: true,
          })
        }
        return Promise.resolve({
          tasks: [{ id: "old-2", title: "第二页待办", done: false, priority: 30 }],
          page: 2,
          size: 20,
          has_more: false,
        })
      }
      return Promise.resolve({})
    })
    vi.spyOn(api, "post").mockImplementation((path, body) => {
      if (path === "/api/plugins/todos") {
        const input = body as { title: string; priority?: number }
        return Promise.resolve({
          id: "new-99",
          title: input.title,
          done: false,
          priority: input.priority ?? 20,
        })
      }
      return Promise.resolve({ ok: true })
    })
    vi.spyOn(api, "patch").mockImplementation((_path, body) => {
      return Promise.resolve({ ok: true, ...(body as Record<string, unknown>) })
    })
  })

  afterEach(() => {
    cleanup()
    clearRecentCreatedTodosForTest()
    vi.restoreAllMocks()
  })

  it("支持行内回车快速创建待办并立即回显，即使钉钉列表尚未索引", async () => {
    renderTodosPage()
    await waitFor(() => expect(screen.getByText("第一页已有待办")).toBeTruthy())

    const quickInput = screen.getByLabelText("添加待办")
    fireEvent.change(quickInput, { target: { value: "核对 4.0 插件发布清单" } })
    fireEvent.submit(quickInput.closest("form")!)

    await waitFor(() => expect(screen.getByText("核对 4.0 插件发布清单")).toBeTruthy())
  })

  it("支持点击待办行就地编辑标题并保存", async () => {
    renderTodosPage()
    await waitFor(() => expect(screen.getByText("第一页已有待办")).toBeTruthy())

    fireEvent.click(screen.getByText("第一页已有待办"))
    const editInput = await screen.findByLabelText("编辑待办标题")
    fireEvent.change(editInput, { target: { value: "已修改后的待办标题" } })
    fireEvent.click(screen.getByRole("button", { name: "保存" }))

    await waitFor(() => expect(screen.getByText("已修改后的待办标题")).toBeTruthy())
    expect(api.patch).toHaveBeenCalledWith(
      "/api/plugins/todos/old-1",
      expect.objectContaining({ title: "已修改后的待办标题" }),
    )
  })

  it("支持分页加载更多并追加第二页", async () => {
    renderTodosPage()
    await waitFor(() => expect(screen.getByText("第一页已有待办")).toBeTruthy())

    const loadMoreBtn = await screen.findByRole("button", { name: "加载更多" })
    fireEvent.click(loadMoreBtn)

    await waitFor(() => expect(screen.getByText("第二页待办")).toBeTruthy())
    expect(screen.getByText("共 2 项")).toBeTruthy()
  })

  it("搜索带防抖并走后端 ?q= 查询，不展示多余的扩搜按钮", async () => {
    renderTodosPage()
    await waitFor(() => expect(screen.getByText("第一页已有待办")).toBeTruthy())

    const search = screen.getByLabelText("搜索待办")
    fireEvent.change(search, { target: { value: "五点" } })

    // 防抖期间不应立即触发服务端搜索
    expect(screen.queryByText("服务端命中：五点")).toBeNull()

    await waitFor(() => expect(screen.getByText("服务端命中：五点")).toBeTruthy(), { timeout: 1500 })
    expect(screen.queryByText(/扩大搜索范围/)).toBeNull()
  })

  it("自定义时间选择器支持时/分双列下拉点选任意分钟", async () => {
    renderTodosPage()
    await waitFor(() => expect(screen.getByText("第一页已有待办")).toBeTruthy())

    const quickInput = screen.getByLabelText("添加待办")
    fireEvent.focus(quickInput)
    const dueBtn = await screen.findByRole("button", { name: "截止时间" })
    fireEvent.click(dueBtn)

    const hourList = await screen.findByRole("listbox", { name: "选择小时" })
    const minList = await screen.findByRole("listbox", { name: "选择分钟" })
    fireEvent.click(within(hourList).getByRole("option", { name: "17" }))
    fireEvent.click(within(minList).getByRole("option", { name: "23" }))
    fireEvent.click(screen.getByRole("button", { name: "确定" }))

    expect(screen.getByRole("button", { name: "截止时间" }).textContent).toContain("17:23")
  })
})
