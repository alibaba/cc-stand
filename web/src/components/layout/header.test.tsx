import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, within } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { StandInfo } from "@/api/stands"
import { TooltipProvider } from "@/components/ui/tooltip"
import type { PluginEntry } from "@/stand/plugins"
import { useStandView } from "@/stand/stands"
import { Header } from "./header"

const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", cc_count: 1 },
]

function backend(plugins: PluginEntry[] = []) {
  return vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/stands") return { stands }
    if (path === "/api/plugins") return { plugins }
    throw new Error(`Unexpected GET ${path}`)
  })
}

function mount(url = "/") {
  const rootRoute = createRootRoute({ component: () => <TooltipProvider><Header /></TooltipProvider> })
  const paths = ["/", "/knowledge", "/plugins", "/plugins/calendar", "/stands", "/stands/$standId", "/subscriptions/$subscriptionId"]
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
    ["/knowledge", "知识库"],
    ["/plugins", "添加插件"],
    ["/subscriptions/sub-1", "对话"],
    ["/stands/review", "Stand"],
    ["/stands", "Stand"],
  ])("marks the section of %s as current", async (url, name) => {
    backend()
    mount(url)

    await findNav()
    const current = screen.getAllByRole("link").filter(link => link.getAttribute("aria-current") === "page")
    expect(current.map(link => link.getAttribute("aria-label"))).toEqual([name])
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
      { id: "missing", name: "没装的", page: "/plugins/missing", installed: false, enabled: true },
      { id: "pageless", name: "没有页面的", installed: true, enabled: true },
    ])
    mount()

    const nav = await findNav()
    expect(await nav.findByRole("link", { name: "日程" })).toHaveAttribute("href", "/plugins/calendar")
    expect(nav.getAllByRole("link").map(link => link.getAttribute("aria-label"))).toEqual(["对话", "知识库", "日程", "添加插件"])
  })
})
