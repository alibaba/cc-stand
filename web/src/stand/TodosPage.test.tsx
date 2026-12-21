import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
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
        // 模拟钉钉列表接口短暂最终一致性：初始和紧接着的重拉都暂未包含刚创建的待办
        return Promise.resolve({
          tasks: [{ id: "old-1", title: "已有待办", done: false }],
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
    vi.restoreAllMocks()
  })

  it("创建待办后立即在列表回显，即使钉钉列表接口尚未索引到新条目", async () => {
    renderTodosPage()
    await waitFor(() => expect(screen.getByText("已有待办")).toBeTruthy())

    fireEvent.click(screen.getByRole("button", { name: "新建待办" }))
    const input = await screen.findByLabelText("待办内容")
    fireEvent.change(input, { target: { value: "核对 4.0 插件发布清单" } })
    fireEvent.click(screen.getByRole("button", { name: "创建待办" }))

    await waitFor(() => expect(screen.getByText("核对 4.0 插件发布清单")).toBeTruthy())
  })
})
