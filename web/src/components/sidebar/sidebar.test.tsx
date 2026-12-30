import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import { standKeys, type StandInfo } from "@/api/stands"
import { TooltipProvider } from "@/components/ui/tooltip"
import { noCcText } from "@/stand/stands"
import { useAppStore } from "@/stores/app-store"
import type { Subscription } from "@/types/api"
import { Sidebar } from "./sidebar"

// 后端按目录给，不保证全局 Stand 在前
const stands: StandInfo[] = [
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", character: "memory", description: "看评审、给结论", cc_count: 2 },
  { id: "ops", name: "值班助手", path: "值班助手", parent_id: "root", cc_count: 3 },
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  // 对话自己的、还没起名的 Stand：只在自己的对话里露面，不进侧栏
  { id: "own-1", name: "conv-sub-1", path: "conversations/sub-1", parent_id: "root", conversation_id: "sub-1", placeholder: true, cc_count: 1 },
]

const subscriptions: Subscription[] = [{
  id: "sub-1", name: "产品评审群", platform: "dingtalkdws", source: { type: "group", target: "cid-1" },
  mode: "transparent", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "", enabled: true,
}]

function backend(data: { stands?: StandInfo[]; subscriptions?: Subscription[] } = {}) {
  return vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/stands") return { stands: data.stands ?? stands }
    if (path === "/api/subscriptions") return data.subscriptions ?? subscriptions
    if (path === "/api/inbox?view=activity") return []
    if (path === "/api/dws/status") return { subscription_issues: [] }
    if (path === "/api/dws/active-profiles") return []
    if (path === "/api/status") return { platform_instances: [{ name: "dingtalkdws", type: "dingtalkdws", display_name: "钉钉" }] }
    if (path === "/api/prompt-profiles") return { roles: [], risks: [], defaults: { role: "general", risk: "balanced" }, hard_boundaries: [] }
    // 添加对话里的搜索
    if (path === `/api/search/person?q=${encodeURIComponent("周蕾")}&platform=dingtalkdws`) return [{ name: "周蕾", userId: "u-1", openDingTalkId: "od-1", department: "产品部" }]
    if (path === `/api/search/group?q=${encodeURIComponent("发布")}&platform=dingtalkdws`) return [{ title: "发布群", openConversationId: "cid-9", memberCount: 12 }]
    if (path === "/api/search/person?q=test&platform=dingtalkdws") return [
      { name: "同名", department: "研发", userId: "u-2", openDingTalkId: "od-2", profile: "org" },
      { name: "同名", department: "测试", userId: "u-3", openDingTalkId: "", profile: "org" },
      { name: "同名", department: "产品", userId: "", openDingTalkId: "od-4", profile: "org" },
    ]
    if (path === "/api/search/group?q=test&platform=dingtalkdws") return [
      { title: "同名群", memberCount: 12, openConversationId: "cid-1", profile: "org" },
      { title: "同名群", memberCount: 23, openConversationId: "cid-2", profile: "org" },
    ]
    throw new Error(`Unexpected GET ${path}`)
  })
}

function mount(url = "/") {
  const rootRoute = createRootRoute({ component: () => <TooltipProvider><Sidebar /></TooltipProvider> })
  const paths = ["/", "/stand-chats/$standId", "/subscriptions/$subscriptionId", "/conversation-defaults"]
  const router = createRouter({
    routeTree: rootRoute.addChildren(paths.map(path => createRoute({ getParentRoute: () => rootRoute, path }))),
    history: createMemoryHistory({ initialEntries: [url] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, client, user: userEvent.setup() }
}

const standLinks = () => screen.getAllByRole("link").filter(link => link.getAttribute("href")?.startsWith("/stand-chats/"))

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
    // 没起名的那个（own-1）不在里面
    expect(links.map(link => link.getAttribute("href"))).toEqual(["/stand-chats/root", "/stand-chats/review", "/stand-chats/ops"])
    expect(screen.queryByText("一个无名的 Stand")).not.toBeInTheDocument()
    expect(global).toHaveTextContent("全局 Stand全局")
    // 第二行：有职责写职责，没有就写 CC 数；一条都没有时和概览里是同一句话，放不下的看悬停提示
    expect(within(links[0]).getByText("还没有 CC 给它，它暂时不会处理消息。到对话的 CC 面板里添加。")).toHaveAttribute("title", noCcText)
    expect(links[1]).toHaveTextContent("看评审、给结论")
    expect(links[2]).toHaveTextContent("3 条 CC")

    const conversation = await screen.findByRole("button", { name: /产品评审群/ })
    expect(conversation).toHaveAttribute("data-subscription-id", "sub-1")
    for (const link of links) expect(link.compareDocumentPosition(conversation) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    // 快捷入口只有动态；运行会话、用量都不在侧栏里
    expect(within(screen.getByRole("navigation", { name: "快捷入口" })).getAllByRole("link").map(link => link.textContent)).toEqual(["动态"])
    expect(screen.queryByText(/运行会话|用量/)).not.toBeInTheDocument()
  })

  it("does not say a Stand has no CC before the list is back or after a refresh failed", async () => {
    const get = backend()
    const answer = get.getMockImplementation()!
    const requests: { resolve: (value: unknown) => void; reject: (error: Error) => void }[] = []
    get.mockImplementation((path) => path !== "/api/stands" ? answer(path)
      : new Promise((resolve, reject) => requests.push({ resolve, reject })))
    const { client } = mount()

    await screen.findByRole("button", { name: /产品评审群/ })
    expect(screen.queryByText(noCcText)).not.toBeInTheDocument()
    requests[0].resolve({ stands })
    expect(await screen.findByText(noCcText)).toBeInTheDocument()

    const asked = requests.length
    void client.invalidateQueries({ queryKey: standKeys.stands })
    await vi.waitFor(() => expect(requests.length).toBeGreaterThan(asked))
    requests.at(-1)!.reject(new Error("数据库忙"))
    // 列表还在，只是这一句不能再说；读到过的 CC 数照旧
    expect(await screen.findByText("CC 加载失败")).toBeInTheDocument()
    expect(screen.queryByText(noCcText)).not.toBeInTheDocument()
    expect(screen.getByRole("link", { name: /值班助手/ })).toHaveTextContent("3 条 CC")
  })

  it("lists a conversation's own Stand once it has a name", async () => {
    backend({ stands: stands.map(stand => stand.id === "own-1" ? { ...stand, name: "评审对接", path: "评审对接", placeholder: false } : stand) })
    mount()

    await screen.findByRole("link", { name: /全局 Stand/ })
    expect(standLinks().map(link => link.getAttribute("href"))).toEqual(["/stand-chats/root", "/stand-chats/own-1", "/stand-chats/review", "/stand-chats/ops"])
    expect(screen.getByRole("link", { name: /评审对接/ })).toHaveTextContent("1 条 CC")
  })

  it("does not mark anything in the Stand list while an unnamed Stand's page is open", async () => {
    backend()
    mount("/stand-chats/own-1")

    await screen.findByRole("link", { name: /全局 Stand/ })
    expect(standLinks().map(link => link.getAttribute("href"))).toEqual(["/stand-chats/root", "/stand-chats/review", "/stand-chats/ops"])
    expect(standLinks().every(link => !link.hasAttribute("aria-current"))).toBe(true)
  })

  it("links to the defaults for new conversations next to the add button", async () => {
    backend()
    const { user, router } = mount()

    await screen.findByRole("button", { name: /产品评审群/ })
    const link = screen.getByRole("link", { name: "新对话的默认规则" })
    expect(link).toHaveAttribute("href", "/conversation-defaults")
    expect(link).toHaveAttribute("title", "新对话的默认规则")
    // 和「添加对话」在同一行
    expect(link.parentElement).toContainElement(screen.getByRole("button", { name: "添加对话" }))
    await user.click(link)
    await vi.waitFor(() => expect(router.state.location.pathname).toBe("/conversation-defaults"))
  })

  it("marks the Stand that is open", async () => {
    backend()
    mount("/stand-chats/review")
    expect(await screen.findByRole("link", { name: /评审助手/ })).toHaveAttribute("aria-current", "page")
    expect(screen.getByRole("link", { name: /全局 Stand/ })).not.toHaveAttribute("aria-current")
  })

  it("opens the Stand's chat when a Stand is clicked", async () => {
    backend()
    const { user, router } = mount()

    await user.click(await screen.findByRole("link", { name: /评审助手/ }))
    await vi.waitFor(() => expect(router.state.location.pathname).toBe("/stand-chats/review"))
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

  it.each([
    ["人", "找人", "周蕾", "按新私聊的默认规则处理 ›"],
    ["群", "找群", "发布", "按新群聊的默认规则处理 ›"],
  ])("tells which default rule a picked %s will follow and links to the defaults page", async (kind, field, query, label) => {
    backend()
    const { user, router } = mount()

    await screen.findByRole("button", { name: /产品评审群/ })
    await user.click(screen.getByRole("button", { name: "添加对话" }))
    const dialog = within(await screen.findByRole("dialog", { name: "添加对话" }))
    await user.click(within(dialog.getByRole("radiogroup", { name: "找什么" })).getByRole("radio", { name: kind }))
    await user.type(dialog.getByRole("textbox", { name: field }), `${query}{Enter}`)
    await user.click(await within(await dialog.findByRole("list", { name: "结果" })).findByRole("button"))

    const link = dialog.getByRole("link", { name: label })
    expect(link).toHaveAttribute("href", "/conversation-defaults")
    // 不再有「这个对话直接处理」的说法
    expect(dialog.queryByText(/直接处理/)).not.toBeInTheDocument()
    await user.click(link)
    await vi.waitFor(() => expect(router.state.location.pathname).toBe("/conversation-defaults"))
    await vi.waitFor(() => expect(screen.queryByRole("dialog", { name: "添加对话" })).not.toBeInTheDocument())
  })

  it.each([
    ["人", "研发", { type: "user", target: "u-2", target_open_id: "od-2" }],
    ["人", "测试", { type: "user", target: "u-3", target_open_id: "" }],
    ["人", "产品", { type: "user", target: "", target_open_id: "od-4" }],
    ["群", "23 人", { type: "group", target: "cid-2", conversation_id: "cid-2" }],
  ] as const)("找%s选中「%s」后，改名不改变目标 ID 和组织", async (kind, detail, source) => {
    backend()
    const post = vi.spyOn(api, "post").mockResolvedValue({ id: "sub-2", name: "本地备注" })
    const { user } = mount()
    await user.click(await screen.findByRole("button", { name: "添加对话" }))
    const dialog = within(await screen.findByRole("dialog", { name: "添加对话" }))
    await user.click(dialog.getByRole("radio", { name: kind }))
    await user.type(dialog.getByRole("textbox", { name: `找${kind}` }), "test{Enter}")
    await user.click(await dialog.findByText(detail))
    const name = dialog.getByRole("textbox", { name: "名称" })
    await user.clear(name)
    await user.type(name, "本地备注")
    await user.click(dialog.getByRole("checkbox", { name: "先读一遍最近的消息" }))
    await user.click(dialog.getByRole("button", { name: "添加" }))

    expect(post).toHaveBeenCalledWith("/api/subscriptions", {
      name: "本地备注", platform: "dingtalkdws", source: { ...source, profile: "org" },
    })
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
