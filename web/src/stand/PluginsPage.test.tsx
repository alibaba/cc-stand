import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { PluginEntry } from "./plugins"
import { PluginsPage } from "./PluginsPage"
import { StandFollowing } from "./StandFollowing"

const officialPlugins: PluginEntry[] = [
  {
    id: "todos",
    name: "待办",
    version: "1.0.0",
    summary: "让 Stand 替你建待办、跟进到期的事。",
    author: "cc-stand 官方",
    source: "钉钉 / 飞书",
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
    summary: "按日程触发 Stand，也让它替你约会议。",
    author: "cc-stand 官方",
    source: "钉钉 / 飞书",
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
    if (path === "/api/stands") {
      return { stands: [{ id: "root", name: "全局 Stand", path: "", parent_id: "", cc_count: 0 }] }
    }
    if (path.startsWith("/api/cc")) {
      return { rules: [] }
    }
    if (path === "/api/plugins/todos/recipe") {
      return { id: "todos", recipe: "# 待办（cc-stand 官方插件）\n测试 RECIPE 内容" }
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

describe("PluginsPage Gallery", () => {
  it("defaults to 官方示例 cards when community index is empty and loads RECIPE.md in detail dialog", async () => {
    mountPlugins(officialPlugins)

    const officialTab = await screen.findByRole("tab", { name: /官方示例/ })
    expect(officialTab).toHaveAttribute("aria-selected", "true")

    const todosCard = await screen.findByRole("button", { name: "查看插件 待办" })
    fireEvent.click(todosCard)

    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByText("打开待办")).toHaveAttribute("href", "/plugins/todos")

    fireEvent.click(within(dialog).getByRole("button", { name: /查看 RECIPE/ }))
    expect(await within(dialog).findByText(/测试 RECIPE 内容/)).toBeInTheDocument()
  })

  it("shows 社区 cards with star credit and share-yours 3-step guide", async () => {
    mountPlugins([...officialPlugins, communityPlugin])

    const graphCard = await screen.findByRole("button", { name: "查看插件 人际图谱" })
    const communityTab = screen.getByRole("tab", { name: /社区/ })
    expect(communityTab).toHaveAttribute("aria-selected", "true")
    expect(within(graphCard).getByText("342")).toBeInTheDocument()
    expect(within(graphCard).getByText("alice")).toBeInTheDocument()

    fireEvent.click(graphCard)
    const dialog = await screen.findByRole("dialog")
    expect(within(dialog).getByRole("button", { name: "交给全局 Stand" })).toBeInTheDocument()
    expect(within(dialog).getByRole("link", { name: /查看 GitHub/ })).toHaveAttribute(
      "href",
      "https://github.com/alice/cc-stand-people-graph",
    )
    fireEvent.click(within(dialog).getAllByRole("button", { name: "关闭" })[0])

    fireEvent.click(screen.getByRole("button", { name: "展开步骤" }))
    expect(screen.getByText(/cc-stand-plugin/)).toBeInTheDocument()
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
    // 弹出权限确认对话框，再点击确认按钮触发 POST /api/plugins/ding-approvals/install
    const confirmButtons = await screen.findAllByRole("button", { name: "同意并安装" })
    fireEvent.click(confirmButtons[confirmButtons.length - 1])

    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith(
        "/api/plugins/ding-approvals/install",
        expect.objectContaining({ granted_permissions: ["approvals.read"] }),
      ),
    )
  })

  it("lets users switch to 已安装 tab and search within 发现 gallery", async () => {
    mountPlugins([...officialPlugins, communityPlugin])

    // 发现页默认展示社区插件，不暴露技术向的触发器/动作筛选胶囊
    expect(screen.queryByRole("button", { name: "带页面" })).not.toBeInTheDocument()
    const searchInput = await screen.findByLabelText("搜索插件")
    fireEvent.change(searchInput, { target: { value: "不存在的关键词" } })
    expect(screen.queryByRole("button", { name: "查看插件 人际图谱" })).not.toBeInTheDocument()

    // 切到已安装标签页可以看到官方已装插件紧凑行
    fireEvent.click(screen.getByRole("tab", { name: /已安装/ }))
    expect(await screen.findByRole("heading", { name: "已安装" })).toBeInTheDocument()
    expect(screen.getByRole("article", { name: "待办" })).toBeInTheDocument()
  })
})
