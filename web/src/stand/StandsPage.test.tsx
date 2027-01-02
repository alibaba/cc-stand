import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { ApiError, api } from "@/api/client"
import { standKeys, type CCRule, type StandInfo } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import type { InboxItem, Subscription } from "@/types/api"
import { StandsPage } from "./StandsPage"
import { standActivityDateLabel } from "./StandActivityCalendar"
import { useStandActivityRange } from "./stand-activity"
import { noCcText, useStandView } from "./stands"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

// 后端按目录给，不保证全局 Stand 在前
const stands: StandInfo[] = [
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", character: "memory", description: "看评审、给结论", cc_count: 2, proxy_agent: "claude-main" },
  { id: "ops", name: "值班助手", path: "值班助手", parent_id: "root", character: "coding", cc_count: 0 },
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 1 },
  // 每个对话自带一个 Stand：没起名时 placeholder 为 true，不进 Stand 列表，目录名界面上不显示
  { id: "own-1", name: "conv-sub-1", path: "conversations/sub-1", parent_id: "root", conversation_id: "sub-1", placeholder: true, cc_count: 0 },
  { id: "own-2", name: "conv-sub-2", path: "conversations/sub-2", parent_id: "root", conversation_id: "sub-2", placeholder: true, cc_count: 1 },
]
// 没起名的 Stand 按对话 id 固定挑一个叫法和形象（api.ts）：sub-1、sub-2 各是下面这个，形象都是「安全」
const ownName = "一个无名的 Stand"
const otherOwnName = "还没起名的 Stand"

function subscription(id: string, name: string): Subscription {
  return { id, name, platform: "dingtalkdws", source: { type: "group", target: name }, mode: "transparent", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "", enabled: true }
}
const subscriptions = [subscription("sub-1", "产品评审群"), subscription("sub-2", "发布群")]

// 每个对话有且只有一条接管 CC：sub-1 绑定给了评审助手，sub-2 还是它自己的 Stand
const rules: CCRule[] = [
  { id: "cc_take", stand_id: "review", folder: "产品评审群", takeover: true, state: "active", source: { kind: "conversation", ref: "sub-1" }, when: { trigger_scope: "others", trigger_keywords: ["{me}"] }, prompt: "先结论后理由" },
  {
    id: "cc_take_2", stand_id: "own-2", folder: "发布群", takeover: true, state: "active", source: { kind: "conversation", ref: "sub-2" }, prompt: "先看发布窗口",
    when: { trigger_scope: "all", trigger_keywords: ["上线"], trigger_match: { all: [{ field: "sender", contains: "周" }] } },
    boundary: { allowed_actions: ["reply", "react", "todo_create", "recall", "attachment"], send_policy: "auto" },
  },
  { id: "cc_stack", stand_id: "review", folder: "发布群", state: "paused", source: { kind: "conversation", ref: "sub-2" }, when: { trigger_scope: "all", trigger_keywords: ["发布"] } },
  { id: "cc_root", stand_id: "root", folder: "发布群", state: "active", source: { kind: "conversation", ref: "sub-2" }, when: { trigger_scope: "others" } },
]

// 今天、昨天都取中午：不管用例几点跑，都稳稳落在那一天里
const today = new Date()
today.setHours(12, 0, 0, 0)
const at = (dayOffset: number, minute = 0) => new Date(today.getTime() + dayOffset * 86_400_000 + minute * 60_000).toISOString()

function round(id: string, patch: Partial<InboxItem> = {}): InboxItem {
  return {
    id, revision: 1, subscription_id: "sub-1", subscription: "产品评审群", status: "sent", created_at: at(0), updated_at: at(0),
    message: { id: `m-${id}`, open_message_id: `om-${id}`, sender: "周蕾", content: `消息 ${id}` },
    source: { type: "group", target: "产品评审群" }, mode: "transparent", send_policy: "approval",
    ...patch,
  } as InboxItem
}

const inbox: InboxItem[] = [
  // 评审助手今天三轮：一条草稿（最新）、一条已发、一条无需回复；昨天还有一轮
  round("review-draft", { stand_id: "review", cc_id: "cc_take", status: "draft", updated_at: at(0, 30), reply_draft: "周五前给结论" }),
  round("review-sent", { stand_id: "review", cc_id: "cc_take", status: "sent", updated_at: at(0, 20), sent_at: at(0, 20), reply_draft: "已同步给大家" }),
  round("review-ignored", { stand_id: "review", cc_id: "cc_take", status: "ignored", updated_at: at(0, 10) }),
  round("review-yesterday", { stand_id: "review", cc_id: "cc_take", status: "sent", updated_at: at(-1), sent_at: at(-1), reply_draft: "昨天的回复" }),
  // 全局 Stand 今天一轮，还在处理
  round("root-processing", { stand_id: "root", cc_id: "cc_root", subscription_id: "sub-2", subscription: "发布群", status: "processing", updated_at: at(0, 5) }),
  // 没记下 Stand 的旧轮次，不算任何 Stand 的
  round("direct", { status: "draft", updated_at: at(0, 40), reply_draft: "对话自己起草的" }),
]

const promptProfiles = {
  roles: [
    { id: "engineering", label: "工程", description: "跟进研发事务", instructions: "先复现，再定位。\n" },
    { id: "hr", label: "人事", description: "处理人事问询", instructions: "涉及薪酬先请示。" },
  ],
  risks: [], defaults: { role: "general", risk: "balanced" }, hard_boundaries: [],
}

/** 带状态的假后端：改了 Stand、建了 Stand、换了接管 CC 之后再读能读到 */
function backend({ cc = rules, items = inbox, standInfos = stands }: { cc?: CCRule[]; items?: InboxItem[]; standInfos?: StandInfo[] } = {}) {
  const state = { stands: standInfos.map(stand => ({ ...stand })), cc: [...cc] }
  const get = vi.spyOn(api, "get").mockImplementation(async (raw) => {
    const url = new URL(raw, "http://test")
    if (url.pathname === "/api/stands") return { stands: state.stands }
    if (url.pathname === "/api/cc") return { cc: state.cc }
    if (url.pathname === "/api/subscriptions") return subscriptions
    if (url.pathname === "/api/inbox") return items
    if (url.pathname.startsWith("/api/inbox/")) return items.find(item => item.id === decodeURIComponent(url.pathname.slice(11)))
    if (url.pathname === "/api/missions") return { records: [] }
    if (url.pathname === "/api/execution-sessions") return []
    if (url.pathname === "/api/prompt-profiles") return promptProfiles
    if (url.pathname === "/api/tree") throw new ApiError(404, "目录不存在")
    if (url.pathname === "/api/tree/file") return { path: url.searchParams.get("path"), content: `内容：${url.searchParams.get("path")}`, etag: '"v1"' }
    throw new Error(`Unexpected GET ${raw}`)
  })
  vi.spyOn(api, "getWithMeta").mockImplementation(async (raw) => {
    if (raw !== "/api/config") throw new Error(`Unexpected GET ${raw}`)
    return {
      etag: '"config-1"',
      body: { default_proxy_agent: "claude-main", default_execution_agent: "codex-work", agents: { "claude-main": { type: "claudecode" }, "codex-work": { type: "codex", model: "gpt-5" } } },
    }
  })
  const patch = vi.spyOn(api, "patch").mockImplementation(async (raw, body) => {
    const id = decodeURIComponent(raw.slice("/api/stands/".length))
    const change = JSON.parse(JSON.stringify(body)) as Partial<StandInfo>
    // 起了名字就是正式 Stand：不再是 placeholder，conversation_id 还留着
    state.stands = state.stands.map(stand => stand.id === id ? { ...stand, ...change, ...(change.name ? { placeholder: false } : {}) } : stand)
    return state.stands.find(stand => stand.id === id)
  })
  const put = vi.spyOn(api, "put").mockImplementation(async (raw, body) => {
    if (!raw.startsWith("/api/cc/")) throw new Error(`Unexpected PUT ${raw}`)
    const saved = body as CCRule
    state.cc = state.cc.map(rule => rule.id === saved.id ? saved : rule)
    return body
  })
  const remove = vi.spyOn(api, "delete").mockImplementation(async (raw) => { throw new Error(`Unexpected DELETE ${raw}`) })
  const post = vi.spyOn(api, "post").mockImplementation(async (raw, body) => {
    if (raw !== "/api/tree/nodes") throw new Error(`Unexpected POST ${raw}`)
    const { name } = body as { name: string }
    state.stands = [...state.stands, { id: "stand_new", name, path: name, parent_id: "root", cc_count: 0 }]
    return { kind: "stand", name, path: name, id: "stand_new", parent_id: "root" }
  })
  return { state, get, patch, post, put, remove }
}

let client: QueryClient

function mount(url: string) {
  const rootRoute = createRootRoute()
  const page = (path: string) => createRoute({ getParentRoute: () => rootRoute, path, component: StandsPage })
  const routeTree = rootRoute.addChildren([
    page("/stands"), page("/stands/$standId"), page("/stands/$standId/activity"), page("/stands/$standId/settings"),
    createRoute({
      getParentRoute: () => rootRoute, path: "/stands/$standId/knowledge", component: StandsPage,
      // 和 app.tsx 里的写法一致
      validateSearch: (query: Record<string, unknown>): { file?: string } => ({ file: typeof query.file === "string" ? query.file : undefined }),
    }),
    createRoute({ getParentRoute: () => rootRoute, path: "/subscriptions/$subscriptionId", component: () => <p>对话页面</p> }),
    createRoute({ getParentRoute: () => rootRoute, path: "/knowledge", component: () => <p>知识库页面</p> }),
  ])
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [url] }) })
  client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, user: userEvent.setup() }
}

const findStandList = async () => within(await screen.findByRole("navigation", { name: "Stand 列表" }))
const hrefs = (links: HTMLElement[]) => links.map(link => link.getAttribute("href"))
// 没起名的 Stand 头像是虚线轮廓
const dashed = (element: Element) => element.querySelectorAll("svg g[stroke-dasharray]").length

beforeEach(() => {
  // 路由每次导航后会调 window.scrollTo，jsdom 没实现
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  useStandActivityRange.setState({ selection: { start: 0, end: 0 } })
  useStandView.setState({ lastStandId: null })
})
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.mocked(errorToast).mockClear(); vi.mocked(toast.success).mockClear() })

describe("Stand list", () => {
  it("puts the global Stand first with its badge, then the others by directory (pinyin order)", async () => {
    backend()
    mount("/stands")

    const list = await findStandList()
    const links = list.getAllByRole("link")
    // 两个对话各自没起名的 Stand 不在列表里
    expect(links.map(link => link.textContent)).toEqual(["动态", "全局 Stand全局", "评审助手", "值班助手"])
    expect(hrefs(links)).toEqual(["/stands", "/stands/root", "/stands/review", "/stands/ops"])
    expect(dashed(screen.getByRole("navigation", { name: "Stand 列表" }))).toBe(0)
    // 在总览页：选中的是「动态」，不是某个 Stand
    expect(links[0]).toHaveAttribute("aria-current", "page")
    expect(links.slice(1).every(link => !link.hasAttribute("aria-current"))).toBe(true)
  })

  it("marks the opened Stand and keeps the current tab when switching Stands", async () => {
    backend()
    mount("/stands/review/settings")

    const list = await findStandList()
    expect(list.getByRole("link", { name: "评审助手" })).toHaveAttribute("aria-current", "page")
    expect(list.getByRole("link", { name: "动态" })).not.toHaveAttribute("aria-current")
    expect(hrefs(list.getAllByRole("link"))).toEqual(["/stands", "/stands/root/settings", "/stands/review/settings", "/stands/ops/settings"])

    const tabs = within(screen.getByRole("navigation", { name: "Stand 页面" })).getAllByRole("link")
    expect(tabs.map(tab => tab.textContent)).toEqual(["概览", "动态", "知识与技能", "配置"])
    expect(hrefs(tabs)).toEqual(["/stands/review", "/stands/review/activity", "/stands/review/knowledge", "/stands/review/settings"])
    expect(tabs.map(tab => tab.getAttribute("aria-current"))).toEqual([null, null, null, "page"])
  })

  it("shows who the Stand is and remembers it as the last opened Stand", async () => {
    backend()
    mount("/stands/review")

    const page = within(await screen.findByRole("article", { name: "评审助手" }))
    expect(page.getByRole("heading", { name: "评审助手", level: 1 })).toBeInTheDocument()
    expect(page.getByText("看评审、给结论")).toBeInTheDocument()
    await waitFor(() => expect(useStandView.getState().lastStandId).toBe("review"))
  })

  it("badges the global Stand on its own page", async () => {
    backend()
    mount("/stands/root")
    const page = within(await screen.findByRole("article", { name: "全局 Stand" }))
    expect(page.getByRole("heading", { level: 1 })).toHaveTextContent("全局 Stand全局")
  })
})

describe("a conversation's own Stand", () => {
  const findBanner = async () => within(await screen.findByRole("region", { name: "本对话的 Stand" }))
  // 对话自己的 Stand 起过名字：conversation_id 还在，不再是 placeholder
  const named = stands.map(stand => stand.id === "own-2" ? { ...stand, name: "发布对接", path: "发布对接", character: "data", description: "盯发布窗口", placeholder: undefined } : stand)

  it("leaves an unnamed own Stand out of the /stands overview table even when it handled rounds", async () => {
    backend({ items: [...inbox, round("own-round", { subscription_id: "sub-2", subscription: "发布群", stand_id: "own-2", cc_id: "cc_take_2", updated_at: at(0, 50), reply_draft: "发布窗口周四" })] })
    mount("/stands")

    const table = within(await screen.findByRole("region", { name: "Stand 活动列表" }))
    await waitFor(() => expect(table.getByRole("link", { name: /评审助手/ })).toHaveTextContent("运行 3"))
    expect(hrefs(table.getAllByRole("link"))).toEqual(["/stands/root", "/stands/review", "/stands/ops"])
    expect(table.queryByText(otherOwnName)).not.toBeInTheDocument()
    expect(dashed(screen.getByRole("region", { name: "Stand 活动列表" }))).toBe(0)
    expect(hrefs((await findStandList()).getAllByRole("link"))).toEqual(["/stands", "/stands/root", "/stands/review", "/stands/ops"])
  })

  it("renders an unnamed own Stand's pages at /stands/<id> with the banner, without listing it", async () => {
    backend()
    mount("/stands/own-2")

    const page = within(await screen.findByRole("article", { name: otherOwnName }))
    expect(page.getByRole("heading", { name: otherOwnName, level: 1 })).toBeInTheDocument()
    const banner = await findBanner()
    expect(banner.getByText("还没有名字")).toBeInTheDocument()
    expect(banner.getByRole("button", { name: "起名字" })).toBeInTheDocument()
    expect(banner.getByRole("button", { name: "绑定已有 Stand" })).toBeInTheDocument()
    // 它的对话还是它自己处理
    await waitFor(() => expect(api.get).toHaveBeenCalledWith("/api/cc"))
    expect(banner.queryByText(/已交给/)).not.toBeInTheDocument()
    // 页头和身份区的头像都是虚线
    expect(dashed(screen.getByRole("article", { name: otherOwnName }))).toBe(2)

    const tabs = within(screen.getByRole("navigation", { name: "Stand 页面" })).getAllByRole("link")
    expect(hrefs(tabs)).toEqual(["/stands/own-2", "/stands/own-2/activity", "/stands/own-2/knowledge", "/stands/own-2/settings"])
    expect(await screen.findByRole("region", { name: "工作概览" })).toBeInTheDocument()

    // 不在列表里，列表里也没有哪个被标成当前
    const links = (await findStandList()).getAllByRole("link")
    expect(hrefs(links)).toEqual(["/stands", "/stands/root", "/stands/review", "/stands/ops"])
    expect(links.every(link => !link.hasAttribute("aria-current"))).toBe(true)
  })

  it("keeps the banner on the other tabs of an unnamed Stand and says who its conversation is handed to", async () => {
    backend()
    mount("/stands/own-1/settings")

    const banner = await findBanner()
    // sub-1 的接管 CC 绑定给了评审助手
    expect(await banner.findByText("已交给 评审助手")).toBeInTheDocument()
    expect(await screen.findByRole("form", { name: "Stand 设置" })).toBeInTheDocument()
    expect(screen.getByRole("heading", { name: ownName, level: 1 })).toBeInTheDocument()
  })

  it("names the Stand from its page with PATCH {name, character}; it then joins the Stand list as a regular Stand", async () => {
    const { patch, put } = backend()
    const { user } = mount("/stands/own-2")

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "起名字" }))
    const form = within(banner.getByRole("form", { name: "给它起名字" }))
    // 默认沿用它现在的形象
    expect(form.getByRole("radio", { name: "安全" })).toBeChecked()
    expect(form.getByRole("button", { name: "起名字" })).toBeDisabled()
    await user.type(form.getByRole("textbox", { name: "名称" }), " 发布对接 ")
    await user.click(form.getByRole("radio", { name: "数据" }))
    await user.click(form.getByRole("button", { name: "起名字" }))

    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1))
    expect(patch.mock.calls[0][0]).toBe("/api/stands/own-2")
    // 只带名字和形象：不带 Agent 字段（带了空串就是改回默认）
    expect(JSON.parse(JSON.stringify(patch.mock.calls[0][1]))).toEqual({ name: "发布对接", character: "data" })
    expect(put).not.toHaveBeenCalled()

    const page = within(await screen.findByRole("article", { name: "发布对接" }))
    expect(page.getByRole("heading", { name: "发布对接", level: 1 })).toBeInTheDocument()
    // 页头的头像（页面里第一个）换成实线的
    const avatar = screen.getByRole("article", { name: "发布对接" }).querySelector("svg")!
    expect(avatar.querySelector("g[stroke-dasharray]")).toBeNull()
    expect(avatar.querySelector("g[fill]")).toHaveAttribute("fill", "#a0a967")
    const list = await findStandList()
    expect(list.getByRole("link", { name: "发布对接" })).toHaveAttribute("aria-current", "page")
    expect(list.getByRole("link", { name: "发布对接" })).toHaveAttribute("href", "/stands/own-2")
    expect(errorToast).not.toHaveBeenCalled()
  })

  // 产品缺陷：StandsPage.tsx 里身份区和下面的标签页内容是兄弟节点，都用 key={selected.id}，key 重复（React 也报
  // "two children with the same key"）。身份区该撤掉时 React 找不到它，旧的那块留在页面上，名字和按钮都是旧的。
  it("removes the banner once the Stand has a name", async () => {
    backend()
    const { user } = mount("/stands/own-2")

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "起名字" }))
    await user.type(banner.getByRole("textbox", { name: "名称" }), "发布对接{Enter}")

    await screen.findByRole("article", { name: "发布对接" })
    expect(screen.queryByRole("region", { name: "本对话的 Stand" })).not.toBeInTheDocument()
    expect(screen.queryByText(otherOwnName)).not.toBeInTheDocument()
  })

  // 同一个缺陷：从没起名的 Stand 的页面点开别的 Stand，上一个 Stand 的身份区还留在页面上（按钮点了没反应），来回切还会越积越多
  it("drops an unnamed Stand's banner when another Stand is opened from the list", async () => {
    backend()
    const { user } = mount("/stands/own-2")

    await findBanner()
    await user.click((await findStandList()).getByRole("link", { name: "评审助手" }))

    await screen.findByRole("article", { name: "评审助手" })
    expect(screen.queryByRole("region", { name: "本对话的 Stand" })).not.toBeInTheDocument()
  })

  it("keeps the naming form open with the typed name when the PATCH fails", async () => {
    const { patch } = backend()
    patch.mockRejectedValue(new ApiError(409, "同名 Stand 已存在"))
    const { user } = mount("/stands/own-2")

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "起名字" }))
    const form = within(banner.getByRole("form", { name: "给它起名字" }))
    await user.type(form.getByRole("textbox", { name: "名称" }), "评审助手")
    await user.click(form.getByRole("button", { name: "起名字" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("同名 Stand 已存在"))
    expect(form.getByRole("textbox", { name: "名称" })).toHaveValue("评审助手")
    expect(screen.getByRole("heading", { name: otherOwnName, level: 1 })).toBeInTheDocument()
    expect(hrefs((await findStandList()).getAllByRole("link"))).toEqual(["/stands", "/stands/root", "/stands/review", "/stands/ops"])
  })

  it("binds its conversation to an existing Stand from its page, changing only stand_id on the takeover CC", async () => {
    const { put, patch, remove } = backend()
    const { user } = mount("/stands/own-2")

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "绑定已有 Stand" }))
    const choices = within(banner.getByRole("radiogroup", { name: "绑定已有 Stand" }))
    // 候选只有全局和专职 Stand：没有任何对话没起名的 Stand
    expect(choices.getAllByRole("radio").map(input => input.closest("label")?.textContent)).toEqual(["全局 Stand", "评审助手", "值班助手"])
    await user.click(choices.getByRole("radio", { name: "值班助手" }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    const take = rules.find(({ id }) => id === "cc_take_2")!
    expect(put.mock.calls[0]).toEqual(["/api/cc/cc_take_2", { ...take, stand_id: "ops" }])
    expect(patch).not.toHaveBeenCalled()
    expect(remove).not.toHaveBeenCalled()
    // 它还是没起名，只是对话换人处理了
    expect(await banner.findByText("已交给 值班助手")).toBeInTheDocument()
    expect(screen.getByRole("heading", { name: otherOwnName, level: 1 })).toBeInTheDocument()
  })

  it("checks the Stand the conversation is already handed to in the bind list", async () => {
    backend()
    const { user } = mount("/stands/own-1")

    const banner = await findBanner()
    await banner.findByText("已交给 评审助手")
    await user.click(banner.getByRole("button", { name: "绑定已有 Stand" }))
    const choices = within(banner.getByRole("radiogroup", { name: "绑定已有 Stand" }))
    expect(choices.getByRole("radio", { name: "评审助手" })).toBeChecked()
    expect(choices.getByRole("radio", { name: "值班助手" })).not.toBeChecked()
  })

  it("treats an own Stand that has a name as a regular Stand: listed, counted, no banner", async () => {
    backend({ standInfos: named, items: [...inbox, round("own-round", { subscription_id: "sub-2", subscription: "发布群", stand_id: "own-2", cc_id: "cc_take_2", updated_at: at(0, 50), reply_draft: "发布窗口周四" })] })
    const { user } = mount("/stands")

    const list = await findStandList()
    expect(list.getAllByRole("link").map(link => link.textContent)).toEqual(["动态", "全局 Stand全局", "发布对接", "评审助手", "值班助手"])
    const table = within(await screen.findByRole("region", { name: "Stand 活动列表" }))
    await waitFor(() => expect(table.getByRole("link", { name: /发布对接/ })).toHaveTextContent("运行 1"))
    expect(hrefs(table.getAllByRole("link"))).toEqual(["/stands/root", "/stands/own-2", "/stands/review", "/stands/ops"])
    expect(table.getByRole("link", { name: /发布对接/ })).toHaveTextContent("盯发布窗口")

    await user.click(list.getByRole("link", { name: "发布对接" }))
    const page = within(await screen.findByRole("article", { name: "发布对接" }))
    expect(page.getByRole("heading", { name: "发布对接", level: 1 })).toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "本对话的 Stand" })).not.toBeInTheDocument()
    expect(dashed(screen.getByRole("article", { name: "发布对接" }))).toBe(0)
    expect(list.getByRole("link", { name: "发布对接" })).toHaveAttribute("aria-current", "page")
  })
})

describe("/stands overview", () => {
  it("counts today's runs and outputs per Stand from the rounds each Stand handled", async () => {
    backend()
    mount("/stands")

    const table = within(await screen.findByRole("region", { name: "Stand 活动列表" }))
    await waitFor(() => expect(table.getByRole("link", { name: /评审助手/ })).toHaveTextContent("运行 3"))
    const rows = table.getAllByRole("link")
    expect(hrefs(rows)).toEqual(["/stands/root", "/stands/review", "/stands/ops"])
    const [root, review, ops] = rows

    // 全局 Stand：一轮在处理，没有产出
    expect(root).toHaveTextContent("全局 Stand全局")
    expect(root).toHaveTextContent("运行 1")
    expect(root).toHaveTextContent("产出 0")
    expect(root).toHaveTextContent("执行中")
    expect(root).not.toHaveTextContent("待你处理")
    // 评审助手：今天三轮（昨天那轮不算），产出是草稿和已发的两条；最新一轮是草稿
    expect(review).toHaveTextContent("产出 2")
    expect(review).toHaveTextContent("待你处理")
    expect(review).toHaveTextContent("看评审、给结论")
    // 值班助手：没跑过
    expect(ops).toHaveTextContent("运行 0")
    expect(ops).toHaveTextContent("产出 0")
    expect(ops).not.toHaveTextContent(/待你处理|执行中/)
    expect(screen.getByText("今天")).toBeInTheDocument()
  })

  it("does not flag a Stand whose latest round is settled even if an older draft remains", async () => {
    backend({ items: [
      round("older-draft", { stand_id: "review", status: "draft", updated_at: at(0, 10) }),
      round("latest-sent", { stand_id: "review", status: "sent", updated_at: at(0, 20) }),
    ] })
    mount("/stands")

    const table = within(await screen.findByRole("region", { name: "Stand 活动列表" }))
    await waitFor(() => expect(table.getByRole("link", { name: /评审助手/ })).toHaveTextContent("运行 2"))
    expect(table.getByRole("link", { name: /评审助手/ })).not.toHaveTextContent("待你处理")
  })

  it("recounts for the day picked in the heatmap", async () => {
    backend()
    const { user } = mount("/stands")

    const table = within(await screen.findByRole("region", { name: "Stand 活动列表" }))
    await waitFor(() => expect(table.getByRole("link", { name: /评审助手/ })).toHaveTextContent("运行 3"))
    // 热力图把所有 Stand 的运行加在一起，没记下 Stand 的旧轮次算在对话自己的 Stand 名下：今天 5 次，昨天 1 次
    expect(screen.getByRole("button", { name: `${standActivityDateLabel(today, 0)}（今天），运行 5 次` })).toHaveAttribute("aria-pressed", "true")
    await user.click(screen.getByRole("button", { name: `${standActivityDateLabel(today, -1)}，运行 1 次` }))

    expect(table.getByRole("link", { name: /评审助手/ })).toHaveTextContent("运行 1")
    expect(table.getByRole("link", { name: /评审助手/ })).toHaveTextContent("产出 1")
    expect(table.getByRole("link", { name: /全局 Stand/ })).toHaveTextContent("运行 0")
    await user.click(screen.getByRole("button", { name: "回到今天" }))
    expect(table.getByRole("link", { name: /评审助手/ })).toHaveTextContent("运行 3")
  })
})

describe("Stand overview tab", () => {
  const metric = (label: string) => within(screen.getByRole("region", { name: "工作概览" })).getByText(label, { selector: "dt" }).nextElementSibling

  it("shows today's numbers for that Stand", async () => {
    backend()
    mount("/stands/review")

    await screen.findByRole("region", { name: "工作概览" })
    await waitFor(() => expect(metric("运行")).toHaveTextContent("3次"))
    expect(metric("待你处理")).toHaveTextContent("1项")
    expect(metric("产出")).toHaveTextContent("2项")
  })

  it("lists what is CC'd to it, marking the conversation it has taken over", async () => {
    backend()
    mount("/stands/review")

    const following = within(await screen.findByRole("region", { name: /CC 给它的事/ }))
    const links = await following.findAllByRole("link")
    expect(hrefs(links)).toEqual(["/subscriptions/sub-1?rule=cc_take", "/subscriptions/sub-2?rule=cc_stack"])
    expect(links[0]).toHaveTextContent("整个对话交给它 · 有人 @ 我时")
    expect(links[0]).toHaveTextContent("产品评审群 · 先结论后理由")
    expect(links[0]).toHaveTextContent("已启用")
    expect(links[1]).toHaveTextContent("包含关键词：发布 · 所有人")
    expect(links[1]).not.toHaveTextContent("整个对话交给它")
    expect(links[1]).toHaveTextContent("已暂停")
    // 别的 Stand 的 CC 不在这里
    expect(following.queryByText("收到新消息时")).not.toBeInTheDocument()
  })

  it("opens timers and scripts in their conversation and plugin triggers in plugins for the same Stand", async () => {
    backend({ cc: [
      ...rules,
      { id: "cc_cal", stand_id: "ops", folder: "plugin-calendar", state: "active", source: { kind: "plugin", ref: "calendar:before_event" }, prompt: "列出要准备什么" },
      { id: "cc_script", stand_id: "ops", folder: "发布群", state: "paused", source: { kind: "script", ref: "sub-2" },
        when: { schedule: { interval_seconds: 60 }, script: { language: "sh" } }, script_status: "pending", prompt: "监测发布结果" },
      { id: "cc_timer", stand_id: "ops", folder: "发布群", state: "active", source: { kind: "timer", ref: "sub-2" }, when: { schedule: { cron_expr: "0 18 * * *" } }, prompt: "汇总发布进度" },
    ] })
    mount("/stands/ops")

    const following = within(await screen.findByRole("region", { name: /CC 给它的事/ }))
    const plugin = await following.findByRole("link", { name: /列出要准备什么/ })
    const timer = await following.findByRole("link", { name: /汇总发布进度/ })
    const script = await following.findByRole("link", { name: /监测发布结果/ })
    expect(hrefs([plugin, timer, script])).toEqual(["/plugins", "/subscriptions/sub-2?rule=cc_timer", "/subscriptions/sub-2?rule=cc_script"])
    expect(script).toHaveTextContent("脚本 · 每隔 1 分钟")
    expect(script).toHaveTextContent("待确认")
    expect(timer).toHaveTextContent("每天 18:00")
    expect(following.getAllByRole("link")).toHaveLength(3)
  })

  it("explains that a Stand without any CC will not handle messages", async () => {
    backend()
    mount("/stands/ops")

    expect(await screen.findByText("还没有 CC 给它，它暂时不会处理消息。到对话的 CC 面板里添加。")).toBeInTheDocument()
    await waitFor(() => expect(api.get).toHaveBeenCalledWith("/api/cc"))
    expect(within(screen.getByRole("region", { name: /CC 给它的事/ })).queryByRole("link")).not.toBeInTheDocument()
    expect(metric("运行")).toHaveTextContent("0次")
  })

  describe("while the CCs are still being read", () => {
    const findFollowing = async () => within(await screen.findByRole("region", { name: /CC 给它的事/ }))
    const opsRule: CCRule = { id: "cc_ops", stand_id: "ops", folder: "发布群", state: "active", source: { kind: "conversation", ref: "sub-2" }, when: { trigger_scope: "others", trigger_keywords: ["周报"] } }

    /** /api/cc 什么时候回、回什么由用例决定；对话 CC 和插件规则都在这一次读取里 */
    function holdCc() {
      const { get } = backend()
      const answer = get.getMockImplementation()!
      const requests: { resolve: (cc: CCRule[]) => void; reject: (error: Error) => void }[] = []
      get.mockImplementation((path) => path !== "/api/cc" ? answer(path)
        : new Promise((resolve, reject) => requests.push({ resolve: cc => resolve({ cc }), reject })))
      return requests
    }

    it("shows a placeholder until the list is back, then says there is no CC", async () => {
      const requests = holdCc()
      mount("/stands/ops")

      const following = await findFollowing()
      expect(following.getByRole("status")).toHaveTextContent("读取中…")
      // 对话名、插件都读到了，CC 还没回来，仍然不说
      await waitFor(() => expect(api.get).toHaveBeenCalledWith("/api/subscriptions"))
      expect(screen.queryByText(/暂时不会处理消息/)).not.toBeInTheDocument()

      requests[0].resolve(rules)
      expect(await following.findByText(noCcText)).toBeInTheDocument()
      expect(following.queryByRole("status")).not.toBeInTheDocument()
    })

    it("reports a failed read with 重试 instead of saying there is no CC, and lists the CCs once a retry succeeds", async () => {
      const requests = holdCc()
      const { user } = mount("/stands/ops")

      const following = await findFollowing()
      requests[0].reject(new ApiError(500, "数据库忙"))
      expect(await following.findByRole("alert")).toHaveTextContent("读取失败：数据库忙")
      expect(screen.queryByText(/暂时不会处理消息/)).not.toBeInTheDocument()

      await user.click(following.getByRole("button", { name: "重试" }))
      await waitFor(() => expect(requests).toHaveLength(2))
      expect(following.getByRole("status")).toHaveTextContent("读取中…")
      expect(following.queryByRole("alert")).not.toBeInTheDocument()

      // 再失败一次还是报错，不会变成「没有 CC」
      requests[1].reject(new ApiError(500, "还是忙"))
      expect(await following.findByRole("alert")).toHaveTextContent("读取失败：还是忙")
      await user.click(following.getByRole("button", { name: "重试" }))
      await waitFor(() => expect(requests).toHaveLength(3))
      requests[2].resolve([...rules, opsRule])
      expect(await following.findByRole("link")).toHaveTextContent("包含关键词：周报")
      expect(following.queryByRole("alert")).not.toBeInTheDocument()
      expect(screen.queryByText(/暂时不会处理消息/)).not.toBeInTheDocument()
    })

    it("does not carry one Stand's list, error or empty note over to the next Stand", async () => {
      const requests = holdCc()
      const { user } = mount("/stands/review")
      const open = async (name: string) => user.click((await findStandList()).getByRole("link", { name }))

      // 慢请求：还没回来就换到另一个 Stand
      expect((await findFollowing()).getByRole("status")).toBeInTheDocument()
      await open("值班助手")
      await screen.findByRole("article", { name: "值班助手" })
      expect((await findFollowing()).getByRole("status")).toBeInTheDocument()
      expect(screen.queryByText(/暂时不会处理消息/)).not.toBeInTheDocument()

      // 回来的结果按现在打开的 Stand 算：评审助手的 CC 不出现在值班助手这里
      requests.at(-1)!.resolve(rules)
      expect(await screen.findByText(noCcText)).toBeInTheDocument()
      expect((await findFollowing()).queryByRole("link")).not.toBeInTheDocument()

      // 换回评审助手：列表是它自己的，值班助手那句不跟过来
      await open("评审助手")
      await screen.findByRole("article", { name: "评审助手" })
      expect((await findFollowing()).getAllByRole("link")).toHaveLength(2)
      expect(screen.queryByText(/暂时不会处理消息/)).not.toBeInTheDocument()
    })

    it("does not repeat an earlier 没有 CC while it is read again, for example after a CC was just added", async () => {
      const requests = holdCc()
      const { user } = mount("/stands/ops")
      const open = async (name: string) => user.click((await findStandList()).getByRole("link", { name }))
      await findFollowing()
      requests[0].resolve(rules)
      await screen.findByText(noCcText)
      await open("评审助手")
      await screen.findByRole("article", { name: "评审助手" })
      await waitFor(() => expect(requests).toHaveLength(2))
      requests[1].resolve(rules)
      await waitFor(() => expect(client.isFetching({ queryKey: standKeys.cc })).toBe(0))

      await open("值班助手")
      await screen.findByRole("article", { name: "值班助手" })
      await waitFor(() => expect(requests).toHaveLength(3))
      expect((await findFollowing()).getByRole("status")).toHaveTextContent("读取中…")
      expect(screen.queryByText(/暂时不会处理消息/)).not.toBeInTheDocument()
      requests[2].resolve([...rules, opsRule])
      expect(await (await findFollowing()).findByRole("link")).toHaveTextContent("包含关键词：周报")
    })

    it("takes the 没有 CC note back when a refresh fails, but keeps a list it has already read", async () => {
      const requests = holdCc()
      const { user } = mount("/stands/ops")
      const following = await findFollowing()
      requests[0].resolve(rules)
      await following.findByText(noCcText)

      void client.invalidateQueries({ queryKey: standKeys.cc })
      await waitFor(() => expect(requests).toHaveLength(2))
      requests[1].reject(new ApiError(500, "数据库忙"))
      expect(await following.findByRole("alert")).toHaveTextContent("读取失败：数据库忙")
      expect(screen.queryByText(/暂时不会处理消息/)).not.toBeInTheDocument()
      await user.click(following.getByRole("button", { name: "重试" }))
      await waitFor(() => expect(requests).toHaveLength(3))
      expect(await following.findByRole("status")).toHaveTextContent("读取中…")
      requests[2].resolve([...rules, opsRule])
      await following.findByRole("link")

      void client.invalidateQueries({ queryKey: standKeys.cc })
      await waitFor(() => expect(requests).toHaveLength(4))
      requests[3].reject(new ApiError(500, "数据库忙"))
      await waitFor(() => expect(client.isFetching({ queryKey: standKeys.cc })).toBe(0))
      expect(following.getByRole("link")).toHaveTextContent("包含关键词：周报")
      expect(following.queryByRole("alert")).not.toBeInTheDocument()
    })
  })

  it("shows this Stand's pending drafts as cards and its latest activity, naming the conversation", async () => {
    backend()
    const { user, router } = mount("/stands/review")

    const pending = within(await screen.findByRole("region", { name: "待你处理" }))
    expect(pending.getByRole("heading", { name: "待你处理 · 1" })).toBeInTheDocument()
    expect(await pending.findByText("周五前给结论")).toBeInTheDocument()
    expect(pending.getByText("产品评审群")).toBeVisible()
    expect(pending.getByText("评审助手")).toBeVisible()
    expect(pending.getByRole("button", { name: "批准发送" })).toBeInTheDocument()
    // 对话自己起草的那条不算它的
    expect(screen.queryByText("对话自己起草的")).not.toBeInTheDocument()
    const recent = within(screen.getByRole("region", { name: "最近" })).getAllByRole("listitem")
    expect(recent.map(row => row.textContent)).toEqual([expect.stringContaining("已同步给大家"), expect.stringContaining("消息 review-ignored"), expect.stringContaining("昨天的回复")])

    await user.click(pending.getByRole("button", { name: "打开对话" }))
    await waitFor(() => expect(router.state.location.pathname).toBe("/subscriptions/sub-1"))
  })
})

describe("Stand activity tab", () => {
  it("lists the rounds of the selected day and follows the heatmap selection", async () => {
    backend()
    const { user } = mount("/stands/review/activity")

    const runs = within(await screen.findByRole("list", { name: "运行记录" }))
    expect(runs.getAllByRole("listitem").map(row => row.querySelector("summary")?.textContent)).toEqual([
      expect.stringMatching(/^产品评审群周蕾：消息 review-draft待你批准/),
      expect.stringMatching(/^产品评审群周蕾：消息 review-sent已回复/),
      expect.stringMatching(/^产品评审群周蕾：消息 review-ignored无需回复/),
    ])

    await user.click(screen.getByRole("button", { name: `${standActivityDateLabel(today, -1)}，运行 1 次` }))
    expect(screen.getByRole("heading", { name: standActivityDateLabel(today, -1) })).toBeInTheDocument()
    expect(within(screen.getByRole("list", { name: "运行记录" })).getAllByRole("listitem")).toHaveLength(1)
    expect(screen.getByText(/消息 review-yesterday/, { selector: "summary span" })).toBeInTheDocument()
  })

  it("says so when the Stand did not run in the selected range", async () => {
    backend()
    mount("/stands/ops/activity")
    expect(await screen.findByText("这段时间它没有运行")).toBeInTheDocument()
  })
})

describe("Stand knowledge tab", () => {
  it("opens the file named by ?file= from the Stand's directory", async () => {
    const { get } = backend()
    mount("/stands/review/knowledge?file=MEMORY.md")

    expect(await screen.findByRole("region", { name: "长期记忆" })).toBeInTheDocument()
    expect(await screen.findByText(/内容：评审助手\/MEMORY\.md/)).toBeInTheDocument()
    expect(get).toHaveBeenCalledWith(`/api/tree/file?${new URLSearchParams({ path: "评审助手/MEMORY.md" })}`)
    // CC 给它的事各自的目录
    const folders = within(await screen.findByRole("region", { name: "工作目录" })).getAllByRole("link")
    expect(folders.map(link => link.getAttribute("href"))).toEqual([
      `/knowledge?path=${encodeURIComponent("评审助手/产品评审群")}`, `/knowledge?path=${encodeURIComponent("评审助手/发布群")}`,
    ])
  })
})

describe("Stand settings tab", () => {
  it("patches the character as soon as one is picked", async () => {
    const { patch } = backend()
    const { user } = mount("/stands/review/settings")

    const form = within(await screen.findByRole("form", { name: "Stand 设置" }))
    expect(form.getByRole("radio", { name: "记忆" })).toBeChecked()
    await user.click(form.getByRole("radio", { name: "数据" }))

    await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/stands/review", { character: "data" }))
    expect(patch).toHaveBeenCalledTimes(1)
    // 只改形象：不带 Agent 字段（带了空串就是改回默认）
    expect(JSON.parse(JSON.stringify(patch.mock.calls[0][1]))).toEqual({ character: "data" })
    await waitFor(() => expect(form.getByRole("radio", { name: "数据" })).toBeChecked())
    expect(toast.success).not.toHaveBeenCalled()
  })

  it("saves the chosen agents, an empty string meaning the global default", async () => {
    const { patch } = backend()
    const { user } = mount("/stands/review/settings")

    const form = within(await screen.findByRole("form", { name: "Stand 设置" }))
    const proxy = form.getByRole("combobox", { name: "Proxy Agent" })
    const execution = form.getByRole("combobox", { name: "Execution Agent" })
    await waitFor(() => expect(proxy).toBeEnabled())
    expect(proxy).toHaveTextContent("claude-main · Claude Code")
    expect(execution).toHaveTextContent("使用全局默认 · codex-work")

    await user.click(proxy)
    expect(screen.getAllByRole("option").map(option => option.textContent)).toEqual(["使用全局默认 · claude-main", "claude-main · Claude Code", "codex-work · Codex · gpt-5"])
    await user.click(screen.getByRole("option", { name: "使用全局默认 · claude-main" }))
    await user.click(execution)
    await user.click(screen.getByRole("option", { name: "codex-work · Codex · gpt-5" }))
    expect(patch).not.toHaveBeenCalled()
    await user.click(form.getByRole("button", { name: "保存设置" }))

    await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/stands/review", { proxy_agent: "", execution_agent: "codex-work" }))
    expect(patch).toHaveBeenCalledTimes(1)
    // 保存设置不动形象
    expect(JSON.parse(JSON.stringify(patch.mock.calls[0][1]))).toEqual({ proxy_agent: "", execution_agent: "codex-work" })
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Stand 设置已保存"))
  })

  it("hides the character picker for the global Stand but still saves its agents", async () => {
    const { patch } = backend()
    const { user } = mount("/stands/root/settings")

    const form = within(await screen.findByRole("form", { name: "Stand 设置" }))
    expect(form.queryByRole("radio")).not.toBeInTheDocument()
    expect(form.queryByText("形象")).not.toBeInTheDocument()
    await user.click(form.getByRole("button", { name: "保存设置" }))
    await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/stands/root", { proxy_agent: "", execution_agent: "" }))
  })

  it("reports a rejected save", async () => {
    const { patch } = backend()
    patch.mockRejectedValue(new ApiError(400, "agent 不存在"))
    const { user } = mount("/stands/review/settings")

    const form = within(await screen.findByRole("form", { name: "Stand 设置" }))
    await user.click(form.getByRole("button", { name: "保存设置" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("agent 不存在"))
    expect(toast.success).not.toHaveBeenCalled()
  })
})

describe("new Stand dialog", () => {
  async function openDialog(user: ReturnType<typeof userEvent.setup>) {
    await user.click((await findStandList()).getByRole("button", { name: "新建 Stand" }))
    const dialog = within(await screen.findByRole("dialog", { name: "新建 Stand" }))
    // 模板读到了才有得选
    await dialog.findByRole("radio", { name: "空白" })
    return dialog
  }

  it("creates the Stand with a guide built from its name, duty and template, then saves the character and opens it", async () => {
    const { post, patch } = backend()
    const { user, router } = mount("/stands")

    const dialog = await openDialog(user)
    expect(dialog.getByRole("radio", { name: "空白" })).toBeChecked()
    // 默认给一个还没人用的形象：编码、记忆已被占用
    expect(dialog.getByRole("radio", { name: "资料" })).toBeChecked()
    await user.type(dialog.getByRole("textbox", { name: "名称" }), "  报销助手 ")
    await user.type(dialog.getByRole("textbox", { name: "职责" }), "审核报销单")
    await user.click(dialog.getByRole("radio", { name: "数据" }))
    await user.click(dialog.getByRole("radio", { name: "工程" }))
    await user.click(dialog.getByRole("button", { name: "创建" }))

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1))
    expect(post).toHaveBeenCalledWith("/api/tree/nodes", {
      parent: "", name: "报销助手", kind: "stand",
      agents: "# 报销助手\n\n审核报销单\n\n## 工作角色 · 工程\n\n先复现，再定位。\n\n## 执行规则\n\n## 回复规则\n",
    })
    await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/stands/stand_new", { character: "data" }))
    expect(post.mock.invocationCallOrder[0]).toBeLessThan(patch.mock.invocationCallOrder[0])
    await waitFor(() => expect(router.state.location.pathname).toBe("/stands/stand_new"))
    expect(screen.queryByRole("dialog", { name: "新建 Stand" })).not.toBeInTheDocument()
    expect(await screen.findByRole("article", { name: "报销助手" })).toBeInTheDocument()
    expect(errorToast).not.toHaveBeenCalled()
  })

  it("uses the template's description as the duty when none is typed, and only name and duty for a blank template", async () => {
    const { post, patch } = backend()
    const { user } = mount("/stands")

    const dialog = await openDialog(user)
    await user.type(dialog.getByRole("textbox", { name: "名称" }), "人事助手")
    await user.click(dialog.getByRole("radio", { name: "人事" }))
    await user.click(dialog.getByRole("button", { name: "创建" }))

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1))
    expect((post.mock.calls[0][1] as { agents: string }).agents).toBe("# 人事助手\n\n处理人事问询\n\n## 工作角色 · 人事\n\n涉及薪酬先请示。\n\n## 执行规则\n\n## 回复规则\n")
    // 没另选形象：存的是建议的那个
    await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/stands/stand_new", { character: "search" }))
  })

  it("writes only the name and the section headings for a blank Stand", async () => {
    const { post } = backend()
    const { user } = mount("/stands")

    const dialog = await openDialog(user)
    await user.type(dialog.getByRole("textbox", { name: "名称" }), "空白助手")
    await user.click(dialog.getByRole("button", { name: "创建" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/nodes", { parent: "", name: "空白助手", kind: "stand", agents: "# 空白助手\n\n## 执行规则\n\n## 回复规则\n" }))
  })

  it("opens the new Stand even when saving its character fails", async () => {
    const { post, patch } = backend()
    patch.mockRejectedValue(new ApiError(500, "形象存不了"))
    const { user, router } = mount("/stands")

    const dialog = await openDialog(user)
    await user.type(dialog.getByRole("textbox", { name: "名称" }), "报销助手")
    await user.click(dialog.getByRole("button", { name: "创建" }))

    await waitFor(() => expect(patch).toHaveBeenCalled())
    expect(post).toHaveBeenCalledTimes(1)
    await waitFor(() => expect(router.state.location.pathname).toBe("/stands/stand_new"))
  })

  it("does not create a Stand without a name", async () => {
    const { post } = backend()
    const { user } = mount("/stands")

    const dialog = await openDialog(user)
    await user.click(dialog.getByRole("button", { name: "创建" }))
    await user.type(dialog.getByRole("textbox", { name: "名称" }), "   ")
    await user.click(dialog.getByRole("button", { name: "创建" }))

    expect(post).not.toHaveBeenCalled()
    expect(screen.getByRole("dialog", { name: "新建 Stand" })).toBeInTheDocument()
  })

  it("reports a failed create and keeps the dialog open with what was typed", async () => {
    const { post, patch } = backend()
    post.mockRejectedValue(new ApiError(409, "同名目录已存在"))
    const { user, router } = mount("/stands")

    const dialog = await openDialog(user)
    await user.type(dialog.getByRole("textbox", { name: "名称" }), "评审助手")
    await user.click(dialog.getByRole("button", { name: "创建" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("同名目录已存在"))
    expect(screen.getByRole("dialog", { name: "新建 Stand" })).toBeInTheDocument()
    expect(dialog.getByRole("textbox", { name: "名称" })).toHaveValue("评审助手")
    expect(dialog.getByRole("button", { name: "创建" })).toBeEnabled()
    expect(patch).not.toHaveBeenCalled()
    expect(router.state.location.pathname).toBe("/stands")
  })
})
