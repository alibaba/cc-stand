import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { CCRule } from "@/api/stands"
import type { PluginEntry, PluginWatchStatus } from "./plugins"
import { PluginsPage } from "./PluginsPage"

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

function mountPlugins(plugins: PluginEntry[], cc: CCRule[] = [], watches: PluginWatchStatus[] = []) {
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/plugins/watches") {
      return { watches }
    }
    if (path === "/api/plugins" || path.startsWith("/api/plugins?sort=")) {
      return { plugins }
    }
    if (path === "/api/stands") {
      return { stands: [{ id: "root", name: "全局 Stand", path: "", parent_id: "", cc_count: 0 }] }
    }
    if (path.startsWith("/api/cc")) {
      return { cc }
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
    createRoute({ getParentRoute: () => rootRoute, path: "/workspace" }),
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
})

const workspacePlugin: PluginEntry = {
  id: "workspace", name: "工作区", official: true, builtin: true, page: "/workspace",
  installed: false, enabled: false, status: "available",
}

it("工作区作为纯页面插件安装，不要求额外授权", async () => {
  const post = vi.spyOn(api, "post").mockResolvedValue({})
  mountPlugins([workspacePlugin])
  fireEvent.click(await screen.findByRole("button", { name: "查看插件 工作区" }))
  fireEvent.click(await screen.findByRole("button", { name: "安装并确认授权" }))
  expect(await screen.findByText("无需额外授权")).toBeInTheDocument()
  fireEvent.click(screen.getByRole("button", { name: "同意并安装" }))
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/plugins/workspace/install", { granted_permissions: [] }))
})

it("停用后，已安装列表和插件详情都隐藏工作区入口", async () => {
  mountPlugins([{ ...workspacePlugin, installed: true, status: "disabled" }])
  const card = within(await screen.findByRole("article", { name: "工作区" }))
  expect(card.queryByRole("link", { name: "打开" })).not.toBeInTheDocument()
  fireEvent.click(screen.getByRole("button", { name: "查看插件 工作区" }))
  const dialog = within(await screen.findByRole("dialog"))
  expect(dialog.queryByRole("link", { name: "打开工作区" })).not.toBeInTheDocument()
})

it("工作区可直接打开，无需配置 Stand，卸载时说明保留本机布局", async () => {
  mountPlugins([{ ...workspacePlugin, installed: true, enabled: true, status: "active" }])
  const card = within(await screen.findByRole("article", { name: "工作区" }))
  expect(card.getByRole("link", { name: "打开" })).toHaveAttribute("href", "/workspace")
  expect(card.queryByText("哪些 Stand 能用")).not.toBeInTheDocument()
  fireEvent.click(card.getByRole("button", { name: "卸载" }))
  const dialog = within(await screen.findByRole("dialog"))
  expect(dialog.getByText(/当前浏览器会保留布局/)).toBeVisible()
  expect(dialog.queryByRole("checkbox")).not.toBeInTheDocument()
})

it("按声明的能力显示 Stand 授权，内置纯页面插件只移除导航入口", async () => {
  const active = { installed: true, enabled: true, status: "active" } as const
  mountPlugins([
    { ...active, id: "board", name: "看板", builtin: true, page: "/plugins/board" },
    { ...active, id: "writer", name: "写作", skills: ["skills/SKILL.md"] },
    { ...active, id: "export", name: "导出", actions: [{ id: "csv", name: "生成 CSV" }] },
  ])
  for (const name of ["写作", "导出"]) {
    const card = within(await screen.findByRole("article", { name }))
    expect(await card.findByText("哪些 Stand 能用")).toBeVisible()
  }
  const board = within(screen.getByRole("article", { name: "看板" }))
  expect(board.queryByText("哪些 Stand 能用")).not.toBeInTheDocument()
  fireEvent.click(board.getByRole("button", { name: "卸载" }))
  const dialog = within(await screen.findByRole("dialog"))
  expect(dialog.getByText(/当前浏览器会保留布局/)).toBeVisible()
  expect(dialog.queryByRole("checkbox")).not.toBeInTheDocument()
})

it("外部纯页面插件仍可在卸载时清理数据目录", async () => {
  mountPlugins([{ ...communityPlugin, page: "/plugins/app/people-graph", installed: true, enabled: true, status: "active" }])
  const card = within(await screen.findByRole("article", { name: communityPlugin.name }))
  expect(card.queryByText("哪些 Stand 能用")).not.toBeInTheDocument()
  fireEvent.click(card.getByRole("button", { name: "卸载" }))
  const dialog = within(await screen.findByRole("dialog"))
  expect(dialog.getByRole("checkbox", { name: /同时清除插件数据目录/ })).toBeEnabled()
})

const scriptPlugin: PluginEntry = {
  id: "ci", name: "流水线", installed: true, enabled: true, status: "active",
  triggers: [{
    id: "failed", name: "流水线失败时", command: ["node", "./scripts/check.mjs"],
    when_schema: { max_age_hours: { type: "integer", default: 24, min: 1, max: 72 } },
  }],
}

describe("script triggers", () => {
  it("installs a local plugin after listing the commands that will run on this machine", async () => {
    const post = vi.spyOn(api, "post").mockResolvedValue({})
    mountPlugins([{ ...scriptPlugin, installed: false, enabled: false, status: "available", manifest_path: "plugins/ci/plugin.yaml" }])
    fireEvent.click(await screen.findByRole("button", { name: "查看插件 流水线" }))
    fireEvent.click(await screen.findByRole("button", { name: "安装并确认授权" }))
    expect(await screen.findByText("node ./scripts/check.mjs")).toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "同意并安装" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/plugins/ci/install", { granted_permissions: [] }))
  })

  it("submits the declared number fields and shows why a rule is not firing", async () => {
    const put = vi.spyOn(api, "put").mockResolvedValue({})
    mountPlugins(
      [scriptPlugin],
      [{ id: "cc-1", stand_id: "root", folder: "ci", state: "active", source: { kind: "plugin", ref: "ci:failed" } }],
      [{ cc_id: "cc-1", last_error: "脚本输出缺少 events 字段", backing_off: true }],
    )
    fireEvent.click(await screen.findByRole("button", { name: /配置触发器 CC/ }))
    const dialog = await screen.findByRole("dialog")
    expect(await within(dialog).findByText("脚本输出缺少 events 字段，已放慢检查")).toBeInTheDocument()

    fireEvent.change(within(dialog).getByRole("spinbutton", { name: /max_age_hours/ }), { target: { value: "48" } })
    fireEvent.click(within(dialog).getByRole("button", { name: "添加规则" }))
    await waitFor(() => expect(put).toHaveBeenCalledWith(
      expect.stringMatching(/^\/api\/cc\//),
      expect.objectContaining({ when: { plugin_params: { max_age_hours: 48 } } }),
    ))
  })
})
