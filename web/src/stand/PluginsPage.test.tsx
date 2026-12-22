import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { PluginEntry } from "./plugins"
import { PluginsPage, isDirectPluginSource } from "./PluginsPage"
import { StandFollowing } from "./StandFollowing"
import { usePluginOverlayStore } from "./plugin-ui"

const officialPlugins: PluginEntry[] = [
  {
    id: "todos",
    name: "待办",
    version: "1.0.0",
    category: "办公协同",
    summary: "让 Stand 替你建待办、跟进到期的事。",
    author: "cc-stand 官方",
    source: "钉钉 / 飞书",
    homepage: "https://github.com/alibaba/cc-stand",
    official: true,
    builtin: true,
    page: "/plugins/todos",
    installed: true,
    enabled: true,
    status: "active",
    permissions: [{ id: "todo.read", label: "读取你的待办列表与详情", risk: "read" }],
    granted_permissions: ["todo.read"],
    triggers: [{ id: "due_soon", name: "待办快到期时" }],
    actions: [{ id: "todo_create", name: "创建待办" }],
    artifacts: [{ id: "todo", name: "待办" }],
  },
  {
    id: "calendar",
    name: "日历",
    version: "1.0.0",
    category: "办公协同",
    summary: "按日程触发 Stand，也让它替你约会议。",
    author: "cc-stand 官方",
    source: "钉钉 / 飞书",
    homepage: "https://github.com/alibaba/cc-stand",
    official: true,
    builtin: true,
    page: "/plugins/calendar",
    installed: true,
    enabled: true,
    status: "active",
    permissions: [{ id: "calendar.read", label: "读取你的日程列表与详情", risk: "read" }],
    granted_permissions: ["calendar.read"],
    triggers: [{ id: "before_event", name: "日程开始前" }],
    actions: [{ id: "event_create", name: "建日程" }],
    artifacts: [{ id: "calendar_event", name: "日程" }],
  },
]

const communityPlugin: PluginEntry = {
  id: "people-graph",
  name: "人际图谱",
  version: "0.2.0",
  category: "人脉与客户",
  summary: "从对话中沉淀联系人关系网络到独立 SQLite。",
  author: "alice",
  author_avatar: "https://github.com/alice.png?size=64",
  source: "alice/cc-stand-people-graph",
  repo_url: "https://github.com/alice/cc-stand-people-graph",
  recipe_url: "https://github.com/alice/cc-stand-people-graph/blob/main/RECIPE.md",
  official: false,
  builtin: false,
  stars: 342,
  updated_at: "2026-12-18T10:00:00Z",
  installed: false,
  enabled: false,
  status: "available",
  permissions: [{ id: "graph.local", label: "写入 plugin-data/people-graph/", risk: "local_write" }],
}

function mountPlugins(plugins: PluginEntry[]) {
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/plugins" || path.startsWith("/api/plugins?sort=")) {
      return { plugins }
    }
    if (path === "/api/plugins/source") {
      return {
        url: "https://alibaba.github.io/cc-stand/plugin-gallery/index.json",
        default_url: "https://alibaba.github.io/cc-stand/plugin-gallery/index.json",
        source: "default",
      }
    }
    if (path === "/api/stands") {
      return { stands: [{ id: "root", name: "全局 Stand", path: "", parent_id: "", cc_count: 0 }] }
    }
    if (path.startsWith("/api/cc")) {
      return { rules: [] }
    }
    if (path === "/api/plugins/todos/recipe") {
      return { id: "todos", recipe: "# 待办（cc-stand 官方插件）\n\n测试 RECIPE 内容" }
    }
    if (path === "/api/plugins/people-graph/recipe") {
      return { id: "people-graph", recipe: "# 人际图谱\n\n远程拉取的社区说明文档。" }
    }
    throw new Error(`Unexpected GET ${path}`)
  })

  const rootRoute = createRootRoute({ component: PluginsPage })
  const routes = [
    createRoute({ getParentRoute: () => rootRoute, path: "/plugins" }),
    createRoute({ getParentRoute: () => rootRoute, path: "/plugins/todos" }),
    createRoute({ getParentRoute: () => rootRoute, path: "/plugins/calendar" }),
  ]
  const router = createRouter({
    routeTree: rootRoute.addChildren(routes),
    history: createMemoryHistory({ initialEntries: ["/plugins"] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe("PluginsPage unified discover & import", () => {
  it("detects direct GitHub and local folder sources vs natural language requests", () => {
    expect(isDirectPluginSource("github:alice/my-plugin")).toBe(true)
    expect(isDirectPluginSource("https://github.com/alice/my-plugin/tree/main/plugins/foo")).toBe(true)
    expect(isDirectPluginSource("/Users/demo/plugins/my-plugin")).toBe(true)
    expect(isDirectPluginSource("~/dev/my-plugin")).toBe(true)
    expect(isDirectPluginSource("把钉钉审批同步进来")).toBe(false)
  })

  it("shows unified 发现 cards with official badge and renders inline Markdown RECIPE in detail modal", async () => {
    mountPlugins(officialPlugins)

    const todosCard = await screen.findByRole("button", { name: "查看插件 待办" })
    expect(within(todosCard).getByText("cc-stand 官方")).toBeInTheDocument()
    fireEvent.click(todosCard)

    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByRole("button", { name: "打开待办" })).toBeInTheDocument()
    expect(within(dialog).getByRole("link", { name: /源码/ })).toHaveAttribute("href", "https://github.com/alibaba/cc-stand")
    expect(await within(dialog).findByText(/测试 RECIPE 内容/)).toBeInTheDocument()
  })

  it("groups multi-category plugins, shows unreviewed badge + Star credit, and expands 编写与发布插件 guide", async () => {
    mountPlugins([...officialPlugins, communityPlugin])

    // 多分类时自动出现业务分类 tab（办公协同 / 人脉与客户）
    expect(await screen.findByRole("tab", { name: /办公协同/ })).toBeInTheDocument()
    expect(screen.getByRole("tab", { name: /人脉与客户/ })).toBeInTheDocument()

    const graphCard = screen.getByRole("button", { name: "查看插件 人际图谱" })
    expect(within(graphCard).getByText("342")).toBeInTheDocument()
    expect(within(graphCard).getByText("alice")).toBeInTheDocument()
    expect(within(graphCard).getByText("未审核")).toBeInTheDocument()

    fireEvent.click(graphCard)
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByRole("link", { name: /源码/ })).toHaveAttribute(
      "href",
      "https://github.com/alice/cc-stand-people-graph",
    )
    expect(await within(dialog).findByText(/远程拉取的社区说明文档/)).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole("button", { name: "关闭" }))

    // 不再向用户暴露底层索引源 URL 行
    expect(screen.queryByText("索引源")).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole("button", { name: "编写与发布插件" }))
    expect(screen.getByText(/cc-stand-plugin/)).toBeInTheDocument()
  })

  it("imports github:owner/repo directly via POST /api/plugins/import and opens permission confirmation", async () => {
    const staged: PluginEntry = {
      ...communityPlugin,
      manifest_path: "plugins/people-graph/plugin.yaml",
    }
    const postSpy = vi.spyOn(api, "post").mockResolvedValue({ plugin: staged })
    mountPlugins(officialPlugins)

    const input = await screen.findByLabelText(/安装或创建插件/)
    fireEvent.change(input, { target: { value: "github:alice/cc-stand-people-graph" } })
    const importBtn = screen.getByRole("button", { name: "导入校验" })
    fireEvent.click(importBtn)

    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/plugins/import", {
        source: "github:alice/cc-stand-people-graph",
      }),
    )
    expect(await screen.findByText("安装「人际图谱」")).toBeInTheDocument()
  })

  it("goes straight to reapproval when updating from source changes the plugin files", async () => {
    const installed: PluginEntry = {
      ...communityPlugin,
      manifest_path: "plugins/people-graph/plugin.yaml",
      installed: true,
      enabled: true,
      status: "active",
      granted_permissions: ["graph.local"],
    }
    vi.spyOn(api, "post").mockResolvedValue({
      plugin: { ...installed, status: "pending_reapproval", error: "插件的文件和上次确认时不同，重新确认后才会继续运行" },
    })
    usePluginOverlayStore.setState({ confirmPluginId: null })
    mountPlugins([...officialPlugins, installed])

    fireEvent.click(await screen.findByRole("button", { name: "查看插件 人际图谱" }))
    fireEvent.click(await screen.findByRole("button", { name: "从源更新" }))
    await waitFor(() => expect(usePluginOverlayStore.getState().confirmPluginId).toBe("people-graph"))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
  })

  it("renders plugin-triggered CCs (calendar:after_event and todos:overdue) inside StandFollowing", async () => {
    vi.spyOn(api, "get").mockImplementation(async (path) => {
      if (path === "/api/cc") {
        return {
          cc: [
            {
              id: "cc-after-1",
              stand_id: "review",
              folder: "plugin-calendar",
              state: "active",
              source: { kind: "plugin", ref: "calendar:after_event" },
              when: { plugin_params: { delay_minutes: 5 } },
              prompt: "会后整理会议纪要",
            },
            {
              id: "cc-overdue-1",
              stand_id: "review",
              folder: "plugin-todos",
              state: "active",
              source: { kind: "plugin", ref: "todos:overdue" },
              when: { plugin_params: { grace_minutes: 15 } },
              prompt: "提醒跟进逾期事项",
              blocked_reason: "插件已停用",
            },
          ],
        }
      }
      if (path === "/api/subscriptions") return []
      throw new Error(`Unexpected GET ${path}`)
    })

    const rootRoute = createRootRoute({ component: () => <StandFollowing standId="review" /> })
    const routes = [
      createRoute({ getParentRoute: () => rootRoute, path: "/stands/$standId" }),
      createRoute({ getParentRoute: () => rootRoute, path: "/plugins" }),
      createRoute({ getParentRoute: () => rootRoute, path: "/subscriptions/$subscriptionId" }),
    ]
    const router = createRouter({
      routeTree: rootRoute.addChildren(routes),
      history: createMemoryHistory({ initialEntries: ["/stands/review"] }),
    })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )

    expect(await screen.findByText(/日程结束后（结束后 5 分钟）/)).toBeInTheDocument()
    expect(await screen.findByText(/待办已逾期时（逾期 15 分钟）/)).toBeInTheDocument()
    expect(screen.getByText(/日历插件 · 会后整理会议纪要/)).toBeInTheDocument()
    // 插件停用后，开着的 CC 不再显示「已启用」
    expect(within(screen.getByRole("link", { name: /日程结束后/ })).getByText("已启用")).toBeInTheDocument()
    const blocked = screen.getByRole("link", { name: /待办已逾期时/ })
    expect(within(blocked).getByText("未生效")).toBeInTheDocument()
    expect(within(blocked).getByText("插件已停用")).toBeInTheDocument()
  })

  it("surfaces locally prepared third-party plugins in 待确认安装 with one-click 同意并安装", async () => {
    const localDraft: PluginEntry = {
      id: "ding-approvals",
      name: "钉钉审批同步",
      version: "1.0.0",
      summary: "读取当前账号的钉钉审批列表",
      official: false,
      builtin: false,
      runtime_kind: "cli",
      page: "/plugins/app/ding-approvals",
      page_kind: "html",
      installed: false,
      enabled: false,
      status: "available",
      manifest_path: "plugins/ding-approvals/plugin.yaml",
      permissions: [{ id: "approvals.read", label: "读取个人钉钉审批列表", risk: "read" }],
      actions: [{ id: "sync", name: "同步个人审批列表", side_effect: "read", requires_permission: "approvals.read" }],
    }
    const postSpy = vi.spyOn(api, "post").mockResolvedValue({ ...localDraft, installed: true, enabled: true, status: "active" })
    mountPlugins([officialPlugins[0], localDraft])

    expect(await screen.findByRole("heading", { name: /待确认安装 · 1/ })).toBeInTheDocument()
    expect(screen.getAllByText("钉钉审批同步").length).toBeGreaterThan(0)

    fireEvent.click(screen.getByRole("button", { name: "同意并安装" }))
    const confirmButtons = await screen.findAllByRole("button", { name: "同意并安装" })
    fireEvent.click(confirmButtons[confirmButtons.length - 1])

    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith(
        "/api/plugins/ding-approvals/install",
        expect.objectContaining({ granted_permissions: ["approvals.read"] }),
      ),
    )
  })
})
