import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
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
  })

  afterEach(() => {
    cleanup()
    clearRecentCreatedTodosForTest()
    vi.restoreAllMocks()
  })

  it("创建待办后立即在列表回显，即使钉钉列表接口尚未索引到新条目", async () => {
    renderTodosPage()
    await waitFor(() => expect(screen.getByText("第一页已有待办")).toBeTruthy())

    fireEvent.click(screen.getByRole("button", { name: "新建待办" }))
    const input = await screen.findByLabelText("待办内容")
    fireEvent.change(input, { target: { value: "核对 4.0 插件发布清单" } })
    fireEvent.click(screen.getByRole("button", { name: "创建待办" }))

    await waitFor(() => expect(screen.getByText("核对 4.0 插件发布清单")).toBeTruthy())
  })

  it("支持按页下拉/点击加载更多，加载第二页后追加展示", async () => {
    renderTodosPage()
    await waitFor(() => expect(screen.getByText("第一页已有待办")).toBeTruthy())

    const loadMoreBtn = await screen.findByRole("button", { name: "加载更多" })
    fireEvent.click(loadMoreBtn)

    await waitFor(() => expect(screen.getByText("第二页待办")).toBeTruthy())
    expect(screen.getByText("已显示全部 2 项")).toBeTruthy()
  })

  it("支持按关键词搜索待办，未命中时提供继续加载下一页查找入口", async () => {
    renderTodosPage()
    await waitFor(() => expect(screen.getByText("第一页已有待办")).toBeTruthy())

    const search = screen.getByLabelText("搜索待办")
    fireEvent.change(search, { target: { value: "第二页" } })
    expect(screen.queryByText("第一页已有待办")).toBeNull()

    fireEvent.click(screen.getByRole("button", { name: "继续加载下一页查找" }))
    await waitFor(() => expect(screen.getByText("第二页待办")).toBeTruthy())
    expect(screen.getByText("匹配 1 项")).toBeTruthy()
  })
})
