import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { StandInfo } from "@/api/stands"
import { TooltipProvider } from "@/components/ui/tooltip"
import { useAppStore } from "@/stores/app-store"
import type { Subscription } from "@/types/api"
import { Sidebar } from "./sidebar"

// 后端按目录给，不保证全局 Stand 在前
const stands: StandInfo[] = [
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", character: "memory", description: "看评审、给结论", cc_count: 2 },
  { id: "ops", name: "值班助手", path: "值班助手", parent_id: "root", cc_count: 3 },
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
]

const subscriptions: Subscription[] = [{
  id: "sub-1", name: "产品评审群", platform: "dingtalkdws", source: { type: "group", target: "cid-1" },
  mode: "transparent", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "", enabled: true,
}]

function backend(data: { stands?: StandInfo[]; subscriptions?: Subscription[] } = {}) {
  return vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/stands") return { stands: data.stands ?? stands }
    if (path === "/api/subscriptions") return data.subscriptions ?? subscriptions
    if (path === "/api/inbox") return []
    if (path === "/api/dws/status") return { subscription_issues: [] }
    if (path === "/api/dws/active-profiles") return []
    if (path === "/api/status") return { platform_instances: [{ name: "dingtalkdws", type: "dingtalkdws", display_name: "钉钉" }] }
    if (path === "/api/prompt-profiles") return { roles: [], risks: [], defaults: { role: "general", risk: "balanced" }, hard_boundaries: [] }
    throw new Error(`Unexpected GET ${path}`)
  })
}

function mount(url = "/") {
  const rootRoute = createRootRoute({ component: () => <TooltipProvider><Sidebar /></TooltipProvider> })
  const paths = ["/", "/stands/$standId", "/subscriptions/$subscriptionId"]
  const router = createRouter({
    routeTree: rootRoute.addChildren(paths.map(path => createRoute({ getParentRoute: () => rootRoute, path }))),
    history: createMemoryHistory({ initialEntries: [url] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, user: userEvent.setup() }
}

const standLinks = () => screen.getAllByRole("link").filter(link => link.getAttribute("href")?.startsWith("/stands/"))

beforeEach(() => {
  localStorage.clear()
  useAppStore.setState({ subscriptionQuery: "", sendPolicyFilter: "all", focusedInboxId: null })
  // 路由每次导航后会调 window.scrollTo，jsdom 没实现
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => { cleanup(); vi.restoreAllMocks() })

describe("Sidebar", () => {
  it("lists the Stands, global first, above the conversations", async () => {
    backend()
    mount()

    const global = await screen.findByRole("link", { name: /全局 Stand/ })
    const links = standLinks()
    expect(links.map(link => link.getAttribute("href"))).toEqual(["/stands/root", "/stands/review", "/stands/ops"])
    expect(global).toHaveTextContent("全局 Stand全局")
    // 第二行：有职责写职责，没有就写 CC 数
    expect(links[0]).toHaveTextContent("还没有 CC")
    expect(links[1]).toHaveTextContent("看评审、给结论")
    expect(links[2]).toHaveTextContent("3 条 CC")

    const conversation = await screen.findByRole("button", { name: /产品评审群/ })
    expect(conversation).toHaveAttribute("data-subscription-id", "sub-1")
    for (const link of links) expect(link.compareDocumentPosition(conversation) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it("marks the Stand that is open", async () => {
    backend()
    mount("/stands/review")
    expect(await screen.findByRole("link", { name: /评审助手/ })).toHaveAttribute("aria-current", "page")
    expect(screen.getByRole("link", { name: /全局 Stand/ })).not.toHaveAttribute("aria-current")
  })

  it("names its add button 添加对话 and opens the add-conversation dialog from it", async () => {
    backend()
    const { user } = mount()

    await screen.findByRole("button", { name: /产品评审群/ })
    expect(screen.queryByRole("button", { name: /添加订阅/ })).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "添加对话" }))
    const dialog = within(await screen.findByRole("dialog", { name: "添加对话" }))
    expect(dialog.getByRole("textbox", { name: "找人" })).toBeInTheDocument()
  })

  it("offers 新建 Stand next to the Stand heading", async () => {
    backend()
    const { user } = mount()

    await screen.findByRole("link", { name: /全局 Stand/ })
    await user.click(screen.getByRole("button", { name: "新建 Stand" }))
    expect(await screen.findByRole("dialog", { name: "新建 Stand" })).toBeInTheDocument()
  })

  it("collapses the Stand list and remembers it", async () => {
    backend()
    const { user } = mount()

    await screen.findByRole("link", { name: /全局 Stand/ })
    const toggle = screen.getByRole("button", { name: "Stand" })
    expect(toggle).toHaveAttribute("aria-expanded", "true")
    await user.click(toggle)

    expect(toggle).toHaveAttribute("aria-expanded", "false")
    expect(standLinks()).toHaveLength(0)
    expect(localStorage.getItem("cc-stand-sidebar-stands-collapsed")).toBe("1")
    // 对话列表不受影响
    expect(screen.getByRole("button", { name: /产品评审群/ })).toBeInTheDocument()
  })

  it("starts collapsed when that was remembered", async () => {
    localStorage.setItem("cc-stand-sidebar-stands-collapsed", "1")
    backend()
    mount()

    expect(await screen.findByRole("button", { name: "Stand" })).toHaveAttribute("aria-expanded", "false")
    await screen.findByRole("button", { name: /产品评审群/ })
    expect(standLinks()).toHaveLength(0)
  })
})
