import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { StandInfo } from "@/api/stands"
import { TooltipProvider } from "@/components/ui/tooltip"
import type { PluginEntry } from "@/stand/plugins"
import { useNavLayout, useStandView } from "@/stand/stands"
import { Header, NavRail } from "./header"

const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", cc_count: 1 },
  // 对话自己的、还没起名的 Stand：界面上叫「一个无名的 Stand」（按对话 id 固定挑的）
  { id: "own-1", name: "conv-sub-1", path: "conversations/sub-1", parent_id: "root", conversation_id: "sub-1", placeholder: true, cc_count: 1 },
]

function backend(plugins: PluginEntry[] = []) {
  return vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/stands") return { stands }
    if (path === "/api/plugins") return { plugins }
    throw new Error(`Unexpected GET ${path}`)
  })
}

function mount(url = "/", Nav = Header) {
  const rootRoute = createRootRoute({ component: () => <TooltipProvider><Nav /></TooltipProvider> })
  const paths = ["/a2ui/join", "/", "/knowledge", "/workspace", "/plugins", "/plugins/calendar", "/stands", "/stands/$standId", "/subscriptions/$subscriptionId", "/runtime", "/conversation-defaults"]
  const router = createRouter({
    routeTree: rootRoute.addChildren(paths.map(path => createRoute({ getParentRoute: () => rootRoute, path }))),
    history: createMemoryHistory({ initialEntries: [url] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
}

const findNav = async () => within(await screen.findByRole("navigation", { name: "主导航" }))

beforeEach(() => {
  useStandView.setState({ lastStandId: null })
  // 路由每次导航后会调 window.scrollTo，jsdom 没实现
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => { cleanup(); vi.restoreAllMocks() })

const workspace: PluginEntry = { id: "workspace", name: "工作区", page: "/workspace", installed: true, enabled: true, status: "active" }

it.each([Header, NavRail])("启用后在导航中标记工作区为当前页 · %s", async Nav => {
  backend([workspace])
  mount("/workspace", Nav)
  const nav = await findNav()
  expect(await nav.findByRole("link", { name: "工作区" })).toHaveAttribute("aria-current", "page")
})

describe("Header", () => {
  it("offers Stand, 对话, 知识库 and 添加插件, without 设置 or 用量 tabs", async () => {
    backend()
    mount()

    const nav = await findNav()
    const links = nav.getAllByRole("link")
    expect(links.map(link => link.getAttribute("aria-label"))).toEqual(["对话", "知识库", "添加插件"])
    expect(links.map(link => link.getAttribute("href"))).toEqual(["/", "/knowledge", "/plugins"])
    expect(screen.getByRole("link", { name: "Stand" })).toHaveAttribute("href", "/stands")
    expect(screen.queryByRole("link", { name: /设置|用量/ })).not.toBeInTheDocument()
    expect(nav.getByRole("link", { name: "对话" })).toHaveAttribute("aria-current", "page")
  })

  it.each([
    ["/a2ui/join", "加入共享界面"],
    ["/knowledge", "知识库"],
    ["/plugins", "添加插件"],
    ["/subscriptions/sub-1", "对话"],
    // 新对话的默认规则页算在「对话」名下
    ["/conversation-defaults", "对话"],
    ["/stands/review", "Stand"],
    // 没起名的 Stand 的页面也在 Stand 名下
    ["/stands/own-1", "Stand"],
    ["/stands", "Stand"],
  ])("marks the section of %s as current", async (url, name) => {
    backend()
    mount(url)

    await findNav()
    const current = screen.getAllByRole("link").filter(link => link.getAttribute("aria-current") === "page")
    expect(current.map(link => link.getAttribute("aria-label"))).toEqual([name])
  })

  // 运行会话页已经移除，/runtime 不再算在「对话」名下
  it("does not count /runtime as part of 对话 any more", async () => {
    backend()
    mount("/runtime")

    await findNav()
    expect(screen.getAllByRole("link").filter(link => link.getAttribute("aria-current") === "page")).toEqual([])
  })

  it("sends the Stand entry back to the Stand that was open last", async () => {
    useStandView.setState({ lastStandId: "review" })
    backend()
    mount()

    await findNav()
    // Stand 列表读到之后才认得出上次那个
    const stand = await screen.findByTitle("打开评审助手")
    expect(stand).toHaveAttribute("href", "/stands/review")
    expect(stand).toHaveAccessibleName("Stand")
  })

  it("sends the Stand entry back to an unnamed Stand under its made-up name", async () => {
    useStandView.setState({ lastStandId: "own-1" })
    backend()
    mount()

    await findNav()
    expect(await screen.findByTitle("打开一个无名的 Stand")).toHaveAttribute("href", "/stands/own-1")
  })

  it("falls back to the Stand overview when the remembered Stand no longer exists", async () => {
    useStandView.setState({ lastStandId: "deleted" })
    const get = backend()
    mount()

    await findNav()
    await vi.waitFor(() => expect(get).toHaveBeenCalledWith("/api/stands"))
    expect(await screen.findByTitle("打开 Stand 动态")).toHaveAttribute("href", "/stands")
  })

  it("lists installed, enabled plugins that have a page between the divider and 添加插件", async () => {
    backend([
      { id: "calendar", name: "日程", page: "/plugins/calendar", installed: true, enabled: true },
      { id: "off", name: "停用的", page: "/plugins/off", installed: true, enabled: false },
      { ...workspace, enabled: false, status: "disabled" },
      { id: "missing", name: "没装的", page: "/plugins/missing", installed: false, enabled: true },
      { id: "pageless", name: "没有页面的", installed: true, enabled: true },
    ])
    mount()

    const nav = await findNav()
    expect(await nav.findByRole("link", { name: "日程" })).toHaveAttribute("href", "/plugins/calendar")
    expect(nav.getAllByRole("link").map(link => link.getAttribute("aria-label"))).toEqual(["对话", "知识库", "日程", "添加插件"])
  })
})

describe("NavRail", () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    useNavLayout.setState({ wide: false })
  })

  it.each([true, false])("窄屏临时只显示图标，拉宽后恢复导航偏好 wide=%s", async wide => {
    backend([workspace])
    useNavLayout.setState({ wide })
    mount("/workspace", NavRail)
    const nav = await findNav()
    const link = await nav.findByRole("link", { name: "工作区" })
    const toggle = wide ? "收窄导航" : "展开导航"
    expect(nav.getByRole("button", { name: toggle })).toBeInTheDocument()

    vi.stubGlobal("innerWidth", 511)
    fireEvent.resize(window)
    expect(nav.queryByRole("button", { name: /收窄导航|展开导航/ })).not.toBeInTheDocument()
    expect(link).toHaveAttribute("title", "工作区")
    expect(link).not.toHaveTextContent("工作区")
    expect(useNavLayout.getState().wide).toBe(wide)

    vi.stubGlobal("innerWidth", 512)
    fireEvent.resize(window)
    expect(nav.getByRole("button", { name: toggle })).toBeInTheDocument()
    expect(link.textContent).toBe(wide ? "工作区" : "")
  })

  it.each([
    ["/", "对话"],
    ["/conversation-defaults", "对话"],
    ["/subscriptions/sub-1", "对话"],
    ["/a2ui/join", "加入共享界面"],
    ["/knowledge", "知识库"],
    ["/stands/own-1", "cc-stand"],
  ])("marks the section of %s as current", async (url, name) => {
    backend()
    mount(url, NavRail)

    const nav = await findNav()
    expect(nav.getAllByRole("link").map(link => link.getAttribute("aria-label"))).toEqual(["cc-stand", "对话", "知识库", "添加插件", "加入共享界面"])
    const current = nav.getAllByRole("link").filter(link => link.getAttribute("aria-current") === "page")
    expect(current.map(link => link.getAttribute("aria-label"))).toEqual([name])
  })
})
