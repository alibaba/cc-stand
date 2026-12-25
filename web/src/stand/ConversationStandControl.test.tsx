import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { ApiError, api } from "@/api/client"
import type { CCRule, RouteDecision, StandInfo } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import { useAppStore } from "@/stores/app-store"
import type { InboxItem, Subscription } from "@/types/api"
import { ConversationStandButton, ConversationStandPanel } from "./ConversationStandControl"

vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", character: "memory", cc_count: 0 },
  { id: "ops", name: "值班助手", path: "值班助手", parent_id: "root", character: "coding", cc_count: 0 },
  // 每个对话自带一个 Stand：没起名时 placeholder 为 true，目录名界面上不显示
  { id: "own-1", name: "conv-sub-1", path: "conversations/sub-1", parent_id: "root", conversation_id: "sub-1", placeholder: true, cc_count: 1 },
  { id: "own-2", name: "conv-sub-2", path: "conversations/sub-2", parent_id: "root", conversation_id: "sub-2", placeholder: true, cc_count: 1 },
]
// 没起名的 Stand 按对话 id 固定挑一个叫法和形象（api.ts 的 placeholderNames / seeded）：sub-1、sub-2 各是下面这个
const ownName = "一个无名的 Stand"
const otherOwnName = "还没起名的 Stand"
// 头像没有文字，只能按形象的阴影色认是哪个 Stand（stand-avatar.tsx）；没起名的是虚线轮廓、没有阴影
const avatarShadow = { review: "#a1a9cf", ops: "#74c9a0", data: "#a0a967" }
const dashed = (element: Element) => element.querySelectorAll("svg g[stroke-dasharray]").length
const shadows = (element: Element) => Array.from(element.querySelectorAll("svg g[fill]"), shadow => shadow.getAttribute("fill"))

const group: Subscription = {
  id: "sub-1", name: "产品 评审/登录页", platform: "dingtalkdws", source: { type: "group", target: "cid-1" },
  mode: "transparent", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "", enabled: true,
}
const direct: Subscription = { ...group, id: "sub-2", name: "周蕾", source: { type: "user", target: "周蕾" } }

function rule(id: string, patch: Partial<CCRule> = {}): CCRule {
  return { id, stand_id: "review", folder: "产品-评审-登录页", state: "active", source: { kind: "conversation", ref: "sub-1" }, ...patch }
}
// 每个对话有且只有一条接管 CC：没绑定别人时交给对话自己的 Stand
const ownTake = rule("cc_take", { stand_id: "own-1", takeover: true, when: { trigger_scope: "others", trigger_keywords: ["{me}"] } })
const boundTake: CCRule = { ...ownTake, stand_id: "review" }
const directTake = rule("cc_take_2", { stand_id: "own-2", folder: "周蕾", takeover: true, source: { kind: "conversation", ref: "sub-2" }, when: { trigger_scope: "others" } })
// 各字段都写满的接管 CC：换人、解除绑定时除了 stand_id 一个字都不能动
const richTake = rule("cc_take", {
  stand_id: "own-1", takeover: true, prompt: "先结论后理由",
  when: { trigger_scope: "all", trigger_keywords: ["评审"], trigger_match: { all: [{ field: "sender", contains: "周" }] }, reaction_emoji: "赞" },
  // 每组只沾一个动作：界面上五组全勾，写回去不能展开成全部动作
  boundary: { allowed_actions: ["reply", "react", "todo_create", "recall", "attachment"], send_policy: "auto" },
  created_by: "system", created_at: 1765000000, updated_at: 1765000001,
})
const stacked = rule("cc_stack", {
  stand_id: "ops", prompt: "整理成发布清单\n第二行不显示",
  // trigger_match 是界面显示不出的结构化条件
  when: { trigger_keywords: ["发布", "上线"], trigger_match: { all: [{ field: "sender", contains: "周" }] } },
  boundary: { allowed_actions: ["reply", "react"], send_policy: "auto" },
  created_by: "stand:ops", created_at: 1765000000, updated_at: 1765000001,
})

/** 带状态的假后端：保存、删除、起名后再读能读到结果。cc 是 sub-1 的全部 CC（含接管的那条），sub-2 的接管 CC 总在 */
function backend({ routing, deadlines = {}, cc = [ownTake], inbox = [], subscriptions = [group, direct], standInfos = stands }: { routing?: Record<string, RouteDecision[]>; deadlines?: Record<string, number>; cc?: CCRule[]; inbox?: InboxItem[]; subscriptions?: Subscription[]; standInfos?: StandInfo[] } = {}) {
  const state = { cc: [...cc, directTake], stands: [...standInfos], subscriptions: [...subscriptions] }
  const get = vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/stands") return { stands: state.stands }
    if (path === "/api/cc") return { cc: state.cc, routing }
    if (path === "/api/cc?source_kind=conversation&source_ref=sub-1") {
      return { cc: state.cc, routing, pending_cc_ids: Object.keys(deadlines), aggregate_until_ms: deadlines }
    }
    if (path === "/api/subscriptions") return state.subscriptions
    if (path.startsWith("/api/subscriptions/")) return state.subscriptions.find(({ id }) => id === path.slice("/api/subscriptions/".length))
    if (path === "/api/inbox") return inbox
    if (path.startsWith("/api/missions?")) return { records: [] }
    if (path === "/api/reaction-emojis?platform=dingtalkdws") return { random_value: "random", emojis: ["赞", "收到"] }
    if (path === "/api/prompt-profiles") return { roles: [], risks: [], defaults: { role: "general", risk: "balanced" }, hard_boundaries: [] }
    throw new Error(`Unexpected GET ${path}`)
  })
  const put = vi.spyOn(api, "put").mockImplementation(async (path, body) => {
    if (path.startsWith("/api/cc/")) {
      const saved = body as CCRule
      state.cc = [...state.cc.filter(({ id }) => id !== saved.id), saved]
    } else if (path.startsWith("/api/subscriptions/")) {
      const saved = body as Subscription
      state.subscriptions = state.subscriptions.map(item => item.id === saved.id ? saved : item)
    } else throw new Error(`Unexpected PUT ${path}`)
    return body
  })
  const remove = vi.spyOn(api, "delete").mockImplementation(async (path) => {
    state.cc = state.cc.filter(({ id }) => `/api/cc/${id}` !== path)
    return { status: "deleted" }
  })
  const post = vi.spyOn(api, "post").mockImplementation(async (path, body) => {
    if (path !== "/api/tree/nodes") throw new Error(`Unexpected POST ${path}`)
    const { name } = body as { name: string }
    state.stands = [...state.stands, { id: "stand_new", name, path: name, parent_id: "root", cc_count: 0 }]
    return { kind: "stand", name, path: name, id: "stand_new" }
  })
  const patch = vi.spyOn(api, "patch").mockImplementation(async (path, body) => {
    if (!path.startsWith("/api/stands/")) throw new Error(`Unexpected PATCH ${path}`)
    const id = decodeURIComponent(path.slice("/api/stands/".length))
    const change = JSON.parse(JSON.stringify(body)) as Partial<StandInfo>
    // 起了名字就是正式 Stand：不再是 placeholder，conversation_id 还留着
    state.stands = state.stands.map(stand => stand.id !== id ? stand : { ...stand, ...change, ...(change.name ? { placeholder: false } : {}) })
    return state.stands.find(stand => stand.id === id) ?? body
  })
  return { state, get, put, remove, post, patch }
}

// 面板里有到插件页、Stand 页的链接：给一个只登记这些地址的内存路由
function mount(ui: ReactNode) {
  const rootRoute = createRootRoute({ component: () => <>{ui}</> })
  const paths = ["/", "/plugins", "/stands/$standId", "/stands/$standId/knowledge"]
  const router = createRouter({
    routeTree: rootRoute.addChildren(paths.map(path => createRoute({ getParentRoute: () => rootRoute, path }))),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, user: userEvent.setup() }
}

const saveButton = () => screen.getByRole("button", { name: "保存" })
const radio = (groupName: string, name: string) => within(screen.getByRole("radiogroup", { name: groupName })).getByRole("radio", { name })
const optionsOf = (groupName: string) => within(screen.getByRole("radiogroup", { name: groupName })).getAllByRole("radio").map(input => input.closest("label")?.textContent)

beforeEach(() => {
  useAppStore.setState({ focusedInboxId: null })
  // 路由每次导航后会调 window.scrollTo，jsdom 没实现
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
})
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.mocked(errorToast).mockClear() })

describe("ConversationStandButton", () => {
  it("counts the takeover CC every conversation has and toggles the CC tab", async () => {
    backend()
    const onOpen = vi.fn()
    const { user } = mount(<ConversationStandButton subscription={group} tab={null} onOpen={onOpen} />)

    const button = await screen.findByRole("button", { name: "CC，1 条 CC 生效" })
    expect(button).toHaveAttribute("aria-expanded", "false")
    await user.click(button)
    expect(onOpen).toHaveBeenLastCalledWith("delegation")
    await user.click(screen.getByRole("button", { name: "动态" }))
    expect(onOpen).toHaveBeenLastCalledWith("missions")
  })

  it("closes the tab that is already open", async () => {
    backend()
    const onOpen = vi.fn()
    const { user } = mount(<ConversationStandButton subscription={group} tab="delegation" onOpen={onOpen} />)
    const button = await screen.findByRole("button", { name: "CC，1 条 CC 生效" })
    expect(button).toHaveAttribute("aria-expanded", "true")
    await user.click(button)
    expect(onOpen).toHaveBeenLastCalledWith(null)
  })

  it("draws the conversation's own unnamed Stand with the dashed avatar", async () => {
    backend()
    mount(<ConversationStandButton subscription={group} tab={null} onOpen={vi.fn()} />)

    const activity = await screen.findByRole("button", { name: "动态" })
    await waitFor(() => expect(dashed(activity)).toBe(1))
    // 别的对话没起名的 Stand 不在这里
    expect(activity.querySelectorAll("svg")).toHaveLength(1)
    expect(shadows(activity)).toEqual([])
  })

  it("counts enabled CCs and shows the Stand the conversation is handed to first", async () => {
    backend({
      cc: [
        // 值班助手叠加在前、评审助手接管在后：头像仍然是接管的在前
        rule("cc_ops", { stand_id: "ops" }),
        boundTake,
        rule("cc_paused", { stand_id: "root", state: "paused" }),
        rule("cc_elsewhere", { stand_id: "root", source: { kind: "conversation", ref: "sub-2" } }),
      ],
      inbox: [
        { id: "r1", subscription_id: "sub-1", status: "draft", updated_at: "2026-12-16T08:00:00Z", message: { content: "?" } } as InboxItem,
        { id: "r2", subscription_id: "sub-1", status: "sent", updated_at: "2026-12-16T08:00:00Z", message: { content: "?" } } as InboxItem,
      ],
    })
    mount(<ConversationStandButton subscription={group} tab={null} onOpen={vi.fn()} />)

    expect(await screen.findByRole("button", { name: "CC，2 条 CC 生效" })).toBeInTheDocument()
    const activity = await screen.findByRole("button", { name: "动态，1 件待你处理" })
    expect(activity).toHaveTextContent("1")
    await waitFor(() => expect(shadows(activity)).toEqual([avatarShadow.review, avatarShadow.ops]))
    // 交给了别的 Stand：对话自己那个没起名的 Stand 不露面
    expect(dashed(activity)).toBe(0)
  })

  it("does not count or show a paused takeover", async () => {
    backend({ cc: [{ ...boundTake, state: "paused" }] })
    mount(<ConversationStandButton subscription={group} tab={null} onOpen={vi.fn()} />)
    expect(await screen.findByRole("button", { name: "CC，0 条 CC 生效" })).toBeInTheDocument()
    // 等 CC 读完再看：没读完时本来就没有头像
    await waitFor(() => expect(api.get).toHaveBeenCalledWith("/api/cc"))
    await waitFor(() => expect(screen.getByRole("button", { name: "动态" }).querySelector("svg")).toBeNull())
  })
})

it("shows routing in progress only and leaves completed decisions to activity", async () => {
  const when = { semantic_trigger: { description: "有人提问" } }
  const at = Date.now()
  const fields = { at, message_at: at, message_id: "m", elapsed_ms: 0 }
  backend({ cc: [{ ...ownTake, when }, { ...stacked, when }], deadlines: { cc_take: at + 7500 }, routing: {
    cc_take: [{ ...fields, id: "a", status: "timeout" }],
    cc_stack: [{ ...fields, id: "b", status: "routing" }],
  } })
  mount(<><ConversationStandButton subscription={group} tab="delegation" onOpen={vi.fn()} /><ConversationStandPanel subscription={group} /></>)
  expect(await screen.findAllByText("语义匹配中")).toHaveLength(2)
  expect(await screen.findByText(/消息聚合中 · 剩余 \d+ 秒/)).toBeVisible()
  expect(screen.queryByText("匹配超时")).not.toBeInTheDocument()
})

describe("ConversationStandPanel with the conversation's own unnamed Stand", () => {
  const findBanner = async () => within(await screen.findByRole("region", { name: "本对话的 Stand" }))

  it("shows the own Stand under its made-up name with a dashed avatar, the trigger and the send policy", async () => {
    backend()
    mount(<ConversationStandPanel subscription={group} />)

    const banner = await findBanner()
    const identity = banner.getByRole("button", { name: `配置${ownName}` })
    expect(identity).toHaveTextContent(ownName)
    expect(dashed(identity)).toBe(1)
    expect(shadows(identity)).toEqual([])
    expect(identity).not.toHaveTextContent(/已停用|已交给/)
    expect(banner.getByRole("button", { name: "起名字" })).toBeInTheDocument()
    expect(banner.getByRole("button", { name: "绑定已有 Stand" })).toBeInTheDocument()
    expect(screen.getByText("有人 @ 我时 · 外发请求批准")).toBeInTheDocument()
    // 它就是这个对话自己的 Stand：不说「交给它」，也没得解除
    expect(screen.queryByText(/本对话交给它/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "解除绑定" })).not.toBeInTheDocument()
    // 没有「对话直接处理」这回事了
    expect(screen.queryByText("这个对话直接处理")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "交给…" })).not.toBeInTheDocument()
    expect(within(screen.getByRole("list", { name: "CC" })).queryByRole("listitem")).not.toBeInTheDocument()
  })

  it.each([
    ["sub-1", group, ownName],
    ["sub-2", direct, otherOwnName],
  ])("gives the unnamed Stand of %s a fixed name picked by the conversation id", async (_id, subscription, name) => {
    backend()
    mount(<ConversationStandPanel subscription={subscription} />)
    const banner = await findBanner()
    expect(banner.getByRole("button", { name: `配置${name}` })).toBeInTheDocument()
  })

  it("marks a paused own Stand as 已停用 and hides its summary line", async () => {
    backend({ cc: [{ ...ownTake, state: "paused" }] })
    mount(<ConversationStandPanel subscription={group} />)
    const banner = await findBanner()
    expect(banner.getByRole("button", { name: `配置${ownName}` })).toHaveTextContent("已停用")
    expect(screen.queryByText(/外发请求批准/)).not.toBeInTheDocument()
  })

  it("names the Stand with PATCH {name, character} and turns the block into a regular Stand block", async () => {
    const { patch, put, remove } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "起名字" }))
    const form = within(banner.getByRole("form", { name: "给它起名字" }))
    // 默认沿用它现在的形象（sub-1 挑到的是「安全」）
    expect(form.getByRole("radio", { name: "安全" })).toBeChecked()
    await user.type(form.getByRole("textbox", { name: "名称" }), "  评审对接  ")
    await user.click(form.getByRole("radio", { name: "数据" }))
    await user.click(form.getByRole("button", { name: "起名字" }))

    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1))
    expect(patch.mock.calls[0][0]).toBe("/api/stands/own-1")
    // 只带名字和形象：不带 Agent 字段（带了空串就是改回默认）
    expect(JSON.parse(JSON.stringify(patch.mock.calls[0][1]))).toEqual({ name: "评审对接", character: "data" })

    // 起了名字就是正式 Stand：实线头像，有「记忆与配置」；它仍是这个对话自己的 Stand，所以没有「解除绑定」
    const block = await screen.findByRole("button", { name: "配置评审对接" })
    expect(screen.queryByRole("region", { name: "本对话的 Stand" })).not.toBeInTheDocument()
    expect(dashed(block)).toBe(0)
    expect(shadows(block)).toEqual([avatarShadow.data])
    expect(block).not.toHaveTextContent(/本对话交给它|已停用/)
    expect(screen.getByRole("link", { name: "记忆与配置" })).toHaveAttribute("href", "/stands/own-1")
    expect(screen.queryByRole("button", { name: "解除绑定" })).not.toBeInTheDocument()
    expect(screen.getByText("有人 @ 我时 · 外发请求批准")).toBeInTheDocument()
    // 起名不动 CC
    expect(put).not.toHaveBeenCalled()
    expect(remove).not.toHaveBeenCalled()
  })

  it("keeps the Stand's current character when only a name is typed, submitting with Enter", async () => {
    const { patch } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "起名字" }))
    await user.type(banner.getByRole("textbox", { name: "名称" }), "评审对接{Enter}")

    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1))
    expect(patch.mock.calls[0][0]).toBe("/api/stands/own-1")
    expect(JSON.parse(JSON.stringify(patch.mock.calls[0][1]))).toEqual({ name: "评审对接", character: "security" })
  })

  it("cannot submit an empty or blank name", async () => {
    const { patch } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "起名字" }))
    const form = within(banner.getByRole("form", { name: "给它起名字" }))
    const name = form.getByRole("textbox", { name: "名称" })
    expect(form.getByRole("button", { name: "起名字" })).toBeDisabled()
    await user.type(name, "{Enter}")
    await user.type(name, "   {Enter}")
    expect(form.getByRole("button", { name: "起名字" })).toBeDisabled()
    expect(patch).not.toHaveBeenCalled()
    expect(banner.getByRole("form", { name: "给它起名字" })).toBeInTheDocument()

    // 取消：回到两个入口，什么都没存
    await user.click(form.getByRole("button", { name: "取消" }))
    expect(banner.queryByRole("form", { name: "给它起名字" })).not.toBeInTheDocument()
    expect(banner.getByRole("button", { name: "起名字" })).toBeEnabled()
    expect(patch).not.toHaveBeenCalled()
  })

  it("keeps the naming form open with the typed name and shows an error toast when the PATCH fails", async () => {
    const { patch } = backend()
    patch.mockRejectedValue(new ApiError(409, "同名 Stand 已存在"))
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "起名字" }))
    const form = within(banner.getByRole("form", { name: "给它起名字" }))
    await user.type(form.getByRole("textbox", { name: "名称" }), "评审助手")
    await user.click(form.getByRole("radio", { name: "数据" }))
    await user.click(form.getByRole("button", { name: "起名字" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("同名 Stand 已存在"))
    expect(patch).toHaveBeenCalledTimes(1)
    // 没存上：还是没起名的样子，填的名字和选的形象都在
    expect(form.getByRole("textbox", { name: "名称" })).toHaveValue("评审助手")
    expect(form.getByRole("radio", { name: "数据" })).toBeChecked()
    expect(form.getByRole("button", { name: "起名字" })).toBeEnabled()
    expect(banner.getByRole("button", { name: `配置${ownName}` })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "配置评审助手" })).not.toBeInTheDocument()
  })

  it("binds an existing Stand by PUTting the takeover CC with only stand_id changed", async () => {
    const { put, remove, patch, post } = backend({ cc: [richTake, stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "绑定已有 Stand" }))
    // 还没绑定谁：一个都没选中
    expect(within(banner.getByRole("radiogroup", { name: "绑定已有 Stand" })).getAllByRole("radio").every(input => !(input as HTMLInputElement).checked)).toBe(true)
    await user.click(radio("绑定已有 Stand", "评审助手"))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    // 触发器（含结构化条件）、要求、边界（含没展开的动作清单）、目录、接管标记、id 原样写回
    expect(put.mock.calls[0]).toEqual(["/api/cc/cc_take", { ...richTake, stand_id: "review" }])
    const body = put.mock.calls[0][1] as CCRule
    expect(body.takeover).toBe(true)
    expect(body.when).toEqual(richTake.when)
    expect(body.boundary).toEqual(richTake.boundary)
    expect(remove).not.toHaveBeenCalled()
    expect(patch).not.toHaveBeenCalled()
    expect(post).not.toHaveBeenCalled()

    // 换成了被交给的 Stand 的块
    const block = await screen.findByRole("button", { name: "配置评审助手" })
    expect(block).toHaveTextContent("本对话交给它")
    expect(screen.queryByRole("region", { name: "本对话的 Stand" })).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "解除绑定" })).toBeInTheDocument()
    // 叠加的 CC 不受影响
    expect(screen.getByRole("button", { name: /交给值班助手/ })).toBeInTheDocument()
  })

  it("offers the global and named Stands to bind, not unnamed Stands of any conversation", async () => {
    const { put } = backend({ standInfos: [
      ...stands,
      // 别的对话的 Stand 起过名字：是正式 Stand，可以绑
      { id: "own-3", name: "法务对接", path: "法务对接", parent_id: "root", conversation_id: "sub-3", cc_count: 1 },
    ] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "绑定已有 Stand" }))
    expect(optionsOf("绑定已有 Stand")).toEqual(["全局 Stand", "法务对接", "评审助手", "值班助手"])
    // 候选都是正式 Stand：没有虚线头像
    expect(dashed(banner.getByRole("radiogroup", { name: "绑定已有 Stand" }))).toBe(0)

    await user.click(banner.getByRole("button", { name: "取消" }))
    expect(banner.queryByRole("radiogroup", { name: "绑定已有 Stand" })).not.toBeInTheDocument()
    expect(banner.getByRole("button", { name: "绑定已有 Stand" })).toBeInTheDocument()
    expect(put).not.toHaveBeenCalled()
  })

  it("creates a Stand from the bind list, then binds the conversation to it", async () => {
    const { put, post, remove } = backend({ cc: [richTake] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "绑定已有 Stand" }))
    await user.click(banner.getByRole("button", { name: "新建 Stand" }))
    const dialog = await screen.findByRole("dialog", { name: "新建 Stand" })
    await user.type(within(dialog).getByRole("textbox", { name: "名称" }), "报销助手")
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/nodes", expect.objectContaining({ parent: "", name: "报销助手", kind: "stand" })))
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(post).toHaveBeenCalledTimes(1)
    expect(post.mock.invocationCallOrder[0]).toBeLessThan(put.mock.invocationCallOrder[0])
    expect(put.mock.calls[0]).toEqual(["/api/cc/cc_take", { ...richTake, stand_id: "stand_new" }])
    expect(remove).not.toHaveBeenCalled()

    expect(await screen.findByRole("button", { name: "配置报销助手" })).toHaveTextContent("本对话交给它")
    expect(screen.queryByRole("dialog", { name: "新建 Stand" })).not.toBeInTheDocument()
  })

  it("reports a failed bind and leaves the conversation with its own Stand", async () => {
    const { put } = backend()
    put.mockRejectedValue(new ApiError(400, "stand 不存在"))
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    const banner = await findBanner()
    await user.click(banner.getByRole("button", { name: "绑定已有 Stand" }))
    await user.click(radio("绑定已有 Stand", "评审助手"))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("stand 不存在"))
    expect(put).toHaveBeenCalledTimes(1)
    // 没存上：不能显示成已经交出去了
    expect(banner.getByRole("button", { name: `配置${ownName}` })).not.toHaveTextContent("已交给")
    expect(screen.queryByText(/本对话交给它/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "配置评审助手" })).not.toBeInTheDocument()
  })
})

describe("ConversationStandPanel adding a stacked CC", () => {
  it("adds a group CC from the ＋Stand button: 保存 waits for a Stand, the default trigger is 有人 @ 我, no takeover flag", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    expect(screen.getByRole("heading", { name: "CC 给 Stand" })).toBeInTheDocument()
    expect(optionsOf("规则条件")).toEqual(["收到新消息时", "有人 @ 我时", "包含关键词时"])
    expect(radio("规则条件", "有人 @ 我时")).toBeChecked()
    expect(radio("外发", "请求批准")).toBeChecked()
    // 还没建出来的 CC 没有「删除」
    expect(screen.queryByRole("button", { name: "删除" })).not.toBeInTheDocument()
    expect(saveButton()).toBeDisabled()

    await user.click(await screen.findByRole("radio", { name: "值班助手" }))
    expect(saveButton()).toBeEnabled()
    await user.type(screen.getByRole("textbox", { name: "要求" }), "  整理成清单  ")
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    const [path, body] = put.mock.calls[0] as [string, CCRule]
    expect(body.id).toMatch(/^cc_[0-9a-f]{12}$/)
    expect(body.id).not.toBe(ownTake.id)
    expect(path).toBe(`/api/cc/${body.id}`)
    expect(body).toEqual({
      id: body.id, stand_id: "ops", folder: "产品-评审-登录页", state: "active",
      source: { kind: "conversation", ref: "sub-1" },
      when: { trigger_scope: "others", trigger_keywords: ["{me}"] },
      prompt: "整理成清单",
      boundary: null,
    })
    expect(body.takeover).toBeUndefined()
    // 保存后回到列表，读到的是刚存的那条；对话自己的 Stand 还在上面
    expect(await screen.findByRole("button", { name: "有人 @ 我时，交给值班助手，已启用" })).toHaveTextContent("整理成清单")
    expect(screen.getByRole("button", { name: `配置${ownName}` })).toBeInTheDocument()
  })

  it("defaults a direct conversation to 收到新消息 and does not offer 有人 @ 我", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={direct} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    expect(optionsOf("规则条件")).toEqual(["收到新消息时", "包含关键词时"])
    expect(radio("规则条件", "收到新消息时")).toBeChecked()
    await user.click(await screen.findByRole("radio", { name: "全局 Stand" }))
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    const body = put.mock.calls[0][1] as CCRule
    expect(body).toEqual(expect.objectContaining({
      stand_id: "root", folder: "周蕾", source: { kind: "conversation", ref: "sub-2" }, when: { trigger_scope: "others" }, boundary: null,
    }))
    expect(body.takeover).toBeUndefined()
  })

  it("offers the global, named and this conversation's own Stand as 交给谁, not other conversations' unnamed Stands", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    const handlers = screen.getByRole("group", { name: "交给谁" })
    await waitFor(() => expect(within(handlers).getAllByRole("radio").map(input => input.closest("label")?.textContent))
      // 按目录排：自己那个 Stand 的目录是拉丁字母，zh-CN 排序里在汉字之后
      .toEqual(["全局 Stand", "评审助手", "值班助手", ownName]))
    expect(within(handlers).queryByRole("radio", { name: otherOwnName })).not.toBeInTheDocument()
    // 自己那个没起名的仍是虚线头像
    expect(dashed(within(handlers).getByRole("radio", { name: ownName }).closest("label")!)).toBe(1)
    expect(dashed(handlers)).toBe(1)

    await user.click(within(handlers).getByRole("radio", { name: ownName }))
    await user.click(radio("规则条件", "收到新消息时"))
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    const body = put.mock.calls[0][1] as CCRule
    expect(body).toMatchObject({ stand_id: "own-1", state: "active", when: { trigger_scope: "others" } })
    expect(body.takeover).toBeUndefined()
    expect(await screen.findByRole("button", { name: `收到新消息时，交给${ownName}，已启用` })).toBeInTheDocument()
  })

  it("numbers the stacked CC editor 交给谁 1 to 边界 4", async () => {
    backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    expect(["交给谁", "触发器", "要求", "边界"].map(step => screen.getByRole("group", { name: step }).querySelector("legend")?.textContent))
      .toEqual(["1交给谁", "2触发器", "3要求", "4边界"])
  })

  it("keeps 保存 disabled until a keyword is typed and splits keywords on ASCII and Chinese separators", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    expect(screen.queryByPlaceholderText("例如：评审，会议安排")).not.toBeInTheDocument()
    await user.click(radio("规则条件", "包含关键词时"))
    expect(saveButton()).toBeDisabled()
    // 只有分隔符和空白不算关键词
    await user.type(screen.getByPlaceholderText("例如：评审，会议安排"), " ，、, ")
    expect(saveButton()).toBeDisabled()
    await user.type(screen.getByPlaceholderText("例如：评审，会议安排"), "评审, 会议安排，排期、上线")
    expect(saveButton()).toBeEnabled()
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).when).toEqual({ trigger_scope: "others", trigger_keywords: ["评审", "会议安排", "排期", "上线"] })
  })

  it("额外 CC 不显示自动贴表情选项", async () => {
    backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    expect(screen.queryByRole("combobox", { name: "触发后贴表情" })).toBeNull()
  })

  it("saves the sender scope and the trigger reaction on the takeover", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: `配置${ownName}` }))
    expect(optionsOf("发送人")).toEqual(["他人", "所有人", "仅自己"])
    await user.click(radio("发送人", "所有人"))
    const reaction = screen.getByRole("combobox", { name: "触发后贴表情" })
    await waitFor(() => expect(within(reaction).getAllByRole("option").map(option => option.textContent)).toEqual(["不贴表情", "随机", "赞", "收到"]))
    await user.selectOptions(reaction, "随机")
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).when).toEqual({ trigger_scope: "all", trigger_keywords: ["{me}"], reaction_emoji: "random" })
  })

  it("expands the remaining action groups when one action is unchecked", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    const actions = within(screen.getByRole("group", { name: "允许的动作" }))
    expect(actions.getAllByRole("checkbox").every(box => (box as HTMLInputElement).checked)).toBe(true)
    await user.click(actions.getByRole("checkbox", { name: "撤回消息" }))
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).boundary).toEqual({
      allowed_actions: ["reply", "react", "react_text", "unreact", "todo_create", "todo_update", "todo_done", "attachment"],
    })
  })

  it("saves an empty action list, not 全部允许, when every action is unchecked", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    for (const box of within(screen.getByRole("group", { name: "允许的动作" })).getAllByRole("checkbox")) await user.click(box)
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).boundary).toEqual({ allowed_actions: [] })
  })

  it("saves the chosen send policy and leaves the actions unrestricted", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    expect(optionsOf("外发")).toEqual(["请求批准", "替我决定", "一概放行"])
    await user.click(radio("外发", "替我决定"))
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).boundary).toEqual({ allowed_actions: null, send_policy: "auto" })
  })

  it("surfaces a rejected save as an error toast and keeps the draft open", async () => {
    const { put } = backend()
    put.mockRejectedValue(new ApiError(400, "stand 不存在"))
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    await user.type(screen.getByRole("textbox", { name: "要求" }), "先整理要点")
    await user.click(saveButton())

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("stand 不存在"))
    expect(put).toHaveBeenCalledTimes(1)
    // 没存上：不回列表，填的内容还在编辑器里
    expect(screen.getByRole("heading", { name: "CC 给 Stand" })).toBeInTheDocument()
    expect(screen.queryByRole("list", { name: "CC" })).not.toBeInTheDocument()
    expect(screen.getByRole("textbox", { name: "要求" })).toHaveValue("先整理要点")
    expect(screen.getByRole("radio", { name: "评审助手" })).toBeChecked()
  })

  it("selects a Stand created from inside the editor without submitting the CC form", async () => {
    const { put, post } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(screen.getByRole("button", { name: "新建 Stand" }))
    const dialog = await screen.findByRole("dialog", { name: "新建 Stand" })
    await user.type(within(dialog).getByRole("textbox", { name: "名称" }), "报销助手")
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/nodes", expect.objectContaining({ name: "报销助手", kind: "stand" })))
    expect(await screen.findByRole("radio", { name: "报销助手" })).toBeChecked()
    expect(screen.queryByRole("dialog", { name: "新建 Stand" })).not.toBeInTheDocument()
    // 对话框的提交不能冒泡成 CC 表单的提交
    expect(put).not.toHaveBeenCalled()
    expect(screen.getByRole("heading", { name: "CC 给 Stand" })).toBeInTheDocument()
  })
})

describe("ConversationStandPanel bound to another Stand", () => {
  it("shows who the conversation is handed to, the trigger and the send policy", async () => {
    backend({ cc: [boundTake] })
    mount(<ConversationStandPanel subscription={group} />)

    const block = await screen.findByRole("button", { name: "配置评审助手" })
    expect(block).toHaveTextContent("评审助手")
    expect(block).toHaveTextContent("本对话交给它")
    expect(block).not.toHaveTextContent("已停用")
    expect(shadows(block)).toEqual([avatarShadow.review])
    expect(screen.getByText("有人 @ 我时 · 外发请求批准")).toBeInTheDocument()
    expect(screen.getByRole("link", { name: "记忆与配置" })).toHaveAttribute("href", "/stands/review")
    expect(screen.getByRole("button", { name: "解除绑定" })).toBeInTheDocument()
    // 交给了别人：对话自己那个没起名的 Stand 不露面
    expect(screen.queryByRole("region", { name: "本对话的 Stand" })).not.toBeInTheDocument()
    expect(screen.queryByText(ownName)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "交给…" })).not.toBeInTheDocument()
  })

  it("shows the stored send policy in the summary line", async () => {
    backend({ cc: [{ ...boundTake, when: { trigger_scope: "all" }, boundary: { send_policy: "always" } }] })
    mount(<ConversationStandPanel subscription={group} />)
    expect(await screen.findByText("收到新消息时 · 所有人 · 外发一概放行")).toBeInTheDocument()
  })

  it("marks a paused takeover and hides its summary line", async () => {
    backend({ cc: [{ ...boundTake, state: "paused" }] })
    mount(<ConversationStandPanel subscription={group} />)
    expect(await screen.findByRole("button", { name: "配置评审助手" })).toHaveTextContent("本对话交给它 · 已停用")
    expect(screen.queryByText(/外发请求批准/)).not.toBeInTheDocument()
  })

  it("unbinds by PUTting the takeover CC back to the conversation's own Stand, never deleting it", async () => {
    const bound: CCRule = { ...richTake, stand_id: "review" }
    const { remove, put, patch } = backend({ cc: [bound, stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "解除绑定" }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    // 接管 CC 还是那一条：只把 stand_id 换回对话自己的 Stand，其余原样
    expect(put.mock.calls[0]).toEqual(["/api/cc/cc_take", { ...bound, stand_id: "own-1" }])
    expect((put.mock.calls[0][1] as CCRule).takeover).toBe(true)
    expect(remove).not.toHaveBeenCalled()
    expect(patch).not.toHaveBeenCalled()

    // 回到对话自己的 Stand
    const banner = within(await screen.findByRole("region", { name: "本对话的 Stand" }))
    expect(banner.getByRole("button", { name: `配置${ownName}` })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "配置评审助手" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "解除绑定" })).not.toBeInTheDocument()
    expect(screen.getByText("包含关键词：评审 · 所有人 · 外发替我决定")).toBeInTheDocument()
    // 叠加的 CC 不受影响
    expect(screen.getByRole("button", { name: /交给值班助手/ })).toBeInTheDocument()
  })

  it("unbinds back to the own Stand that already has a name", async () => {
    const { put, remove } = backend({
      cc: [boundTake],
      // 对话自己的 Stand 起过名字：conversation_id 还在，不再是 placeholder
      standInfos: stands.map(stand => stand.id === "own-1" ? { ...stand, name: "评审对接", character: "data", placeholder: false } : stand),
    })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "解除绑定" }))

    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/cc/cc_take", { ...boundTake, stand_id: "own-1", boundary: null }))
    expect(remove).not.toHaveBeenCalled()
    const block = await screen.findByRole("button", { name: "配置评审对接" })
    expect(block).not.toHaveTextContent("本对话交给它")
    expect(screen.queryByRole("button", { name: "解除绑定" })).not.toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "本对话的 Stand" })).not.toBeInTheDocument()
  })

  it("reports a failed unbind and keeps showing the bound Stand", async () => {
    const { put, remove } = backend({ cc: [boundTake] })
    put.mockRejectedValue(new ApiError(500, "存不上"))
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "解除绑定" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("存不上"))
    expect(remove).not.toHaveBeenCalled()
    expect(screen.getByRole("button", { name: "配置评审助手" })).toHaveTextContent("本对话交给它")
    expect(screen.queryByRole("region", { name: "本对话的 Stand" })).not.toBeInTheDocument()
  })
})

describe("ConversationStandPanel takeover CC editor", () => {
  const legends = () => screen.getAllByRole("group").filter(section => !section.parentElement?.closest("fieldset")).map(section => section.querySelector(":scope > legend")?.textContent).filter(Boolean)

  it("opens from the own Stand's identity: its name as heading, no 交给谁, no 删除, sections numbered 1 to 3", async () => {
    const { remove, put } = backend({ cc: [richTake] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: `配置${ownName}` }))
    expect(screen.getByRole("heading", { name: ownName })).toBeInTheDocument()
    expect(legends()).toEqual(["1触发器", "2要求", "3边界"])
    expect(screen.queryByRole("group", { name: "交给谁" })).not.toBeInTheDocument()
    expect(screen.queryByRole("radio", { name: /评审助手|值班助手|全局 Stand|Stand$/ })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "新建 Stand" })).not.toBeInTheDocument()
    // 接管 CC 每个对话都有一条：不能删，也没有「解除」
    expect(screen.queryByRole("button", { name: /删除|解除/ })).not.toBeInTheDocument()
    // 存着的内容都在
    expect(screen.getByRole("switch", { name: "启用" })).toBeChecked()
    expect(radio("规则条件", "包含关键词时")).toBeChecked()
    expect(screen.getByPlaceholderText("例如：评审，会议安排")).toHaveValue("评审")
    expect(radio("发送人", "所有人")).toBeChecked()
    expect(screen.getByRole("textbox", { name: "要求" })).toHaveValue("先结论后理由")
    expect(radio("外发", "替我决定")).toBeChecked()
    expect(screen.getByRole("link", { name: `${ownName} 的工作指南 ›` })).toHaveAttribute("href", "/stands/own-1/knowledge?file=AGENTS.md")

    await user.click(screen.getByRole("button", { name: "返回CC 列表" }))
    expect(await screen.findByRole("button", { name: `配置${ownName}` })).toBeInTheDocument()
    expect(put).not.toHaveBeenCalled()
    expect(remove).not.toHaveBeenCalled()
  })

  it("opens from a bound Stand's block with that Stand's name and the same three sections", async () => {
    backend({ cc: [boundTake] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "配置评审助手" }))
    expect(screen.getByRole("heading", { name: "评审助手" })).toBeInTheDocument()
    expect(legends()).toEqual(["1触发器", "2要求", "3边界"])
    expect(screen.queryByRole("radio", { name: "评审助手" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: /删除|解除/ })).not.toBeInTheDocument()
    expect(screen.getByRole("link", { name: "评审助手 的工作指南 ›" })).toHaveAttribute("href", "/stands/review/knowledge?file=AGENTS.md")
  })

  it("saves with takeover: true and the same stand_id, writing the untouched trigger and boundary back as stored", async () => {
    const { put, remove } = backend({ cc: [richTake] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: `配置${ownName}` }))
    const instruction = screen.getByRole("textbox", { name: "要求" })
    await user.clear(instruction)
    await user.type(instruction, "只列负责人")
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put.mock.calls[0]).toEqual(["/api/cc/cc_take", { ...richTake, prompt: "只列负责人" }])
    const body = put.mock.calls[0][1] as CCRule
    expect(body.takeover).toBe(true)
    expect(body.stand_id).toBe("own-1")
    expect(body.when).toEqual(richTake.when)
    expect(body.boundary).toEqual(richTake.boundary)
    expect(remove).not.toHaveBeenCalled()
    // 存上了回到列表
    expect(await screen.findByRole("button", { name: `配置${ownName}` })).toBeInTheDocument()
  })

  it("keeps a bound takeover bound when its trigger is edited", async () => {
    const bound: CCRule = { ...richTake, stand_id: "review" }
    const { put } = backend({ cc: [bound] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "配置评审助手" }))
    await user.click(radio("发送人", "仅自己"))
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put.mock.calls[0]).toEqual(["/api/cc/cc_take", {
      ...bound,
      // 改了触发器：结构化条件仍然带着
      when: { trigger_scope: "me", trigger_keywords: ["评审"], trigger_match: richTake.when?.trigger_match, reaction_emoji: "赞" },
    }])
    expect(await screen.findByText("包含关键词：评审 · 仅自己 · 外发替我决定")).toBeInTheDocument()
  })

  it("pauses the takeover from the 启用 switch: state paused, nothing else changed", async () => {
    const { put, remove } = backend({ cc: [richTake] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: `配置${ownName}` }))
    await user.click(screen.getByRole("switch", { name: "启用" }))
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put.mock.calls[0]).toEqual(["/api/cc/cc_take", { ...richTake, state: "paused" }])
    expect(remove).not.toHaveBeenCalled()
    // 停用后仍留在面板上，标成已停用
    expect(await screen.findByRole("button", { name: `配置${ownName}` })).toHaveTextContent("已停用")
    expect(screen.queryByText(/外发替我决定/)).not.toBeInTheDocument()
  })

  it("keeps the takeover editor open with what was typed when the save is rejected", async () => {
    const { put } = backend({ cc: [richTake] })
    put.mockRejectedValue(new ApiError(400, "触发条件不合法"))
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: `配置${ownName}` }))
    await user.type(screen.getByRole("textbox", { name: "要求" }), "，并给出风险")
    await user.click(saveButton())

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("触发条件不合法"))
    expect(screen.getByRole("heading", { name: ownName })).toBeInTheDocument()
    expect(screen.getByRole("textbox", { name: "要求" })).toHaveValue("先结论后理由，并给出风险")
  })

  it("returns focus to the bound Stand's block after leaving its editor", async () => {
    backend({ cc: [boundTake, stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "配置评审助手" }))
    // 进编辑器时焦点在标题上
    expect(screen.getByRole("heading", { name: "评审助手" })).toHaveFocus()
    await user.click(screen.getByRole("button", { name: "返回CC 列表" }))
    expect(await screen.findByRole("button", { name: "配置评审助手" })).toHaveFocus()
  })

  // 产品缺陷：没起名时身份按钮在 PlaceholderStandBanner 里，没带 data-rule-focus，面板找不到它，
  // 从编辑器回来焦点落到面板标题「CC」上；绑定了别的 Stand 时（上一条）能回到身份按钮。
  it("returns focus to the own Stand's identity after leaving its editor", async () => {
    backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: `配置${ownName}` }))
    expect(screen.getByRole("heading", { name: ownName })).toHaveFocus()
    await user.click(screen.getByRole("button", { name: "返回CC 列表" }))
    expect(await screen.findByRole("button", { name: `配置${ownName}` })).toHaveFocus()
  })

  it("opens the takeover CC when initialRuleId names it", async () => {
    backend({ cc: [boundTake, stacked] })
    mount(<ConversationStandPanel subscription={group} initialRuleId="cc_take" />)
    expect(await screen.findByRole("heading", { name: "评审助手" })).toBeInTheDocument()
    expect(legends()).toEqual(["1触发器", "2要求", "3边界"])
    expect(radio("规则条件", "有人 @ 我时")).toBeChecked()
  })
})

describe("ConversationStandPanel with stacked CCs", () => {
  it("lists each stacked CC with its trigger and the first line of its instruction", async () => {
    backend({ cc: [boundTake, stacked, rule("cc_bare", { stand_id: "root", state: "paused", when: { trigger_scope: "all" } })] })
    mount(<ConversationStandPanel subscription={group} />)

    const list = within(await screen.findByRole("list", { name: "CC" }))
    await waitFor(() => expect(list.getAllByRole("listitem")).toHaveLength(2))
    const first = list.getByRole("button", { name: "包含关键词：发布、上线，交给值班助手，已启用" })
    expect(first).toHaveTextContent("包含关键词：发布、上线")
    expect(first).toHaveTextContent("整理成发布清单")
    expect(first).not.toHaveTextContent("第二行不显示")
    const second = list.getByRole("button", { name: "收到新消息时 · 所有人，交给全局 Stand，已暂停" })
    expect(second).toHaveTextContent("未填要求")
    expect(second).toHaveTextContent("已暂停")
  })

  it("shows the conversation's own trigger for a CC that has none", async () => {
    backend({ cc: [ownTake, rule("cc_follow", { stand_id: "ops" })], subscriptions: [{ ...group, trigger_scope: "all", trigger_keywords: ["报销"] }] })
    mount(<ConversationStandPanel subscription={group} />)
    expect(await screen.findByRole("button", { name: "包含关键词：报销 · 所有人，交给值班助手，已启用" })).toBeInTheDocument()
  })

  it("keeps a CC following the conversation's trigger when only the instruction changes", async () => {
    const following = rule("cc_follow", { stand_id: "ops" })
    const { put } = backend({ cc: [ownTake, following], subscriptions: [{ ...group, trigger_scope: "all", trigger_keywords: ["报销"] }] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "包含关键词：报销 · 所有人，交给值班助手，已启用" }))
    // 编辑器里显示的是对话自己的触发条件
    expect(radio("规则条件", "包含关键词时")).toBeChecked()
    expect(radio("发送人", "所有人")).toBeChecked()
    await user.type(screen.getByRole("textbox", { name: "要求" }), "只看金额")
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    // 没动触发器：存回去仍然是空的，继续跟着对话走，不把对话的条件抄进 CC
    expect((put.mock.calls[0][1] as CCRule).when).toEqual({})
    expect(put.mock.calls[0][1]).toMatchObject({ id: "cc_follow", prompt: "只看金额", state: "active" })
  })

  it("writes back the stored trigger and boundary untouched when only the instruction changes", async () => {
    const { put } = backend({ cc: [ownTake, stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    expect(screen.getByRole("heading", { name: "编辑 CC" })).toBeInTheDocument()
    expect(screen.getByRole("radio", { name: "值班助手" })).toBeChecked()
    expect(radio("规则条件", "包含关键词时")).toBeChecked()
    expect(screen.getByPlaceholderText("例如：评审，会议安排")).toHaveValue("发布，上线")
    expect(radio("外发", "替我决定")).toBeChecked()
    const instruction = screen.getByRole("textbox", { name: "要求" })
    expect(instruction).toHaveValue("整理成发布清单\n第二行不显示")
    await user.clear(instruction)
    await user.type(instruction, "只列负责人")
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put).toHaveBeenCalledWith("/api/cc/cc_stack", { ...stacked, prompt: "只列负责人" })
    expect((put.mock.calls[0][1] as CCRule).when).toEqual(stacked.when)
    expect((put.mock.calls[0][1] as CCRule).boundary).toEqual(stacked.boundary)
  })

  it("keeps a partial action list that touches every group when something else is edited", async () => {
    const partial = rule("cc_partial", { stand_id: "ops", boundary: { allowed_actions: ["reply", "react", "todo_create", "recall", "attachment"] } })
    const { put } = backend({ cc: [ownTake, partial] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    await user.type(screen.getByRole("textbox", { name: "要求" }), "只列负责人")
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).boundary).toEqual({ allowed_actions: ["reply", "react", "todo_create", "recall", "attachment"] })
  })

  it("pauses a CC from the 启用 switch without touching the rest", async () => {
    const { put } = backend({ cc: [ownTake, stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    const enabled = screen.getByRole("switch", { name: "启用" })
    expect(enabled).toBeChecked()
    await user.click(enabled)
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/cc/cc_stack", { ...stacked, state: "paused" }))
    expect(await screen.findByRole("button", { name: /交给值班助手，已暂停/ })).toBeInTheDocument()
  })

  it("deletes a stacked CC from its editor", async () => {
    const { remove, put } = backend({ cc: [boundTake, stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    await user.click(screen.getByRole("button", { name: "删除" }))

    await waitFor(() => expect(remove).toHaveBeenCalledWith("/api/cc/cc_stack"))
    expect(remove).toHaveBeenCalledTimes(1)
    expect(put).not.toHaveBeenCalled()
    await waitFor(() => expect(screen.queryByRole("button", { name: /交给值班助手/ })).not.toBeInTheDocument())
    // 接管的那条还在
    expect(screen.getByRole("button", { name: "配置评审助手" })).toBeInTheDocument()
  })

  it("keeps a structured condition when the trigger itself is edited", async () => {
    const { put } = backend({ cc: [ownTake, stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    await user.click(radio("发送人", "所有人"))
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).when).toEqual({ trigger_scope: "all", trigger_keywords: ["发布", "上线"], trigger_match: stacked.when?.trigger_match })
    expect((put.mock.calls[0][1] as CCRule).boundary).toEqual(stacked.boundary)
  })

  it("only offers 暂不触发 on a CC that is already set that way", async () => {
    backend({ cc: [ownTake, stacked, rule("cc_none", { stand_id: "review", when: { trigger_scope: "none" } })] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    expect(optionsOf("发送人")).toEqual(["他人", "所有人", "仅自己"])
    await user.click(screen.getByRole("button", { name: "返回CC 列表" }))
    await user.click(screen.getByRole("button", { name: "收到新消息时 · 暂不触发，交给评审助手，已启用" }))
    expect(optionsOf("发送人")).toEqual(["他人", "所有人", "仅自己", "暂不触发"])
    expect(radio("发送人", "暂不触发")).toBeChecked()
  })

  it("pauses the selected CCs in one go, each keeping its own content, leaving the takeover CC alone", async () => {
    const other = rule("cc_other", { stand_id: "review", prompt: "别动我", when: { trigger_scope: "all" } })
    const { put } = backend({ cc: [ownTake, stacked, other] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "选择" }))
    // 接管 CC 不在可选的行里
    expect(screen.getAllByRole("checkbox")).toHaveLength(2)
    await user.click(screen.getByRole("checkbox", { name: /选择：包含关键词：发布、上线/ }))
    await user.click(screen.getByRole("checkbox", { name: /选择：收到新消息时 · 所有人/ }))
    expect(screen.getByText("已选 2")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "暂停" }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(2))
    expect(put).toHaveBeenCalledWith("/api/cc/cc_stack", { ...stacked, state: "paused" })
    // 本来没写边界的，写回去是 null（不限制），意思不变
    expect(put).toHaveBeenCalledWith("/api/cc/cc_other", { ...other, state: "paused", boundary: null })
  })

  it("opens the CC named by initialRuleId once the data has loaded", async () => {
    backend({ cc: [boundTake, stacked] })
    mount(<ConversationStandPanel subscription={group} initialRuleId="cc_stack" />)

    expect(await screen.findByRole("heading", { name: "编辑 CC" })).toBeInTheDocument()
    expect(screen.getByRole("textbox", { name: "要求" })).toHaveValue("整理成发布清单\n第二行不显示")
    expect(screen.getByRole("radio", { name: "值班助手" })).toBeChecked()
  })

  it("shows when a CC last fired and jumps to that round", async () => {
    backend({
      cc: [ownTake, stacked],
      inbox: [
        { id: "older", subscription_id: "sub-1", status: "sent", stand_id: "ops", cc_id: "cc_stack", created_at: "2026-12-15T08:00:00Z", updated_at: "2026-12-15T08:00:00Z", message: { content: "?" } } as InboxItem,
        { id: "latest", subscription_id: "sub-1", status: "sent", stand_id: "ops", cc_id: "cc_stack", created_at: "2026-12-16T08:00:00Z", updated_at: "2026-12-16T08:00:00Z", message: { content: "?" } } as InboxItem,
      ],
    })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    const row = await screen.findByRole("button", { name: /交给值班助手/ })
    await waitFor(() => expect(row).toHaveTextContent(/触发 /))
    await user.click(row)
    await user.click(screen.getByRole("button", { name: "定位到消息" }))
    expect(useAppStore.getState().focusedInboxId).toBe("latest")
  })
})

describe("ConversationStandPanel pausing the conversation", () => {
  it("pauses the whole conversation by saving the subscription with enabled false, leaving its CCs alone", async () => {
    const { put, remove } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    // 和「＋ Stand」在同一排，编辑某条 CC 时不出现
    const pause = await screen.findByRole("button", { name: "暂停整个对话" })
    expect(pause.parentElement).toBe(screen.getByRole("button", { name: "CC 给 Stand" }).parentElement)
    await user.click(pause)
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/subscriptions/sub-1", { ...group, enabled: false }))
    expect(put).toHaveBeenCalledTimes(1)
    expect(remove).not.toHaveBeenCalled()
  })

  it("offers 恢复 on a paused conversation", async () => {
    const paused = { ...group, enabled: false }
    const { put } = backend({ subscriptions: [paused] })
    const { user } = mount(<ConversationStandPanel subscription={paused} />)

    expect(await screen.findByText("这个对话已暂停")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "暂停整个对话" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "恢复" }))
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/subscriptions/sub-1", { ...group, enabled: true }))
  })
})
