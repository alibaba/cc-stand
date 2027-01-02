import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { ApiError, api } from "@/api/client"
import { CC_ACTION_TYPES, standKeys, type CCRule, type RouteDecision, type StandInfo } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import { useAppStore } from "@/stores/app-store"
import type { InboxItem, MissionRecord, Subscription } from "@/types/api"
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
    if (path === "/api/plugins" && state.cc.some(r => r.source.kind === "script" || r.source.kind === "timer")) return { plugins: [
      { id: "calendar", name: "日历", installed: true, enabled: true, stand_ids: ["review"], actions: [{ id: "create", name: "新建日程" }] },
      { id: "ops", name: "运维", installed: true, enabled: true, stand_ids: ["ops"], actions: [{ id: "retry", name: "重试" }] },
    ] }
    if (path === "/api/cc/cc_script") {
      const script = state.cc.find(r => r.id === "cc_script")!
      return {
        ...script, binding_version: "reviewed",
        when: { ...script.when, script: { ...script.when?.script, code: "echo '<script>query</script>'" } },
      }
    }
    if (path === "/api/cc?source_kind=conversation&source_ref=sub-1") {
      return { cc: state.cc, routing, pending_cc_ids: Object.keys(deadlines), aggregate_until_ms: deadlines }
    }
    if (path === "/api/subscriptions") return state.subscriptions
    if (path.startsWith("/api/subscriptions/")) return state.subscriptions.find(({ id }) => id === path.slice("/api/subscriptions/".length))
    if (path === "/api/inbox?view=activity") return inbox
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
    if (path === "/api/cc/timer/preview" || path === "/api/cc/timer/preview?cc_id=cc_timer") {
      return { next_at: new Date("2030-06-21T17:45:23").toISOString() }
    }
    if (path === "/api/cc/cc_script/script") {
      if ((body as { action: string }).action === "test") return { status: "waiting", detail: "检查成功，暂未命中", elapsed_ms: 42 }
      const pause = (body as { action: string }).action === "pause"
      state.cc = state.cc.map(r => r.id !== "cc_script" ? r : {
        ...r, state: pause ? "paused" : "active", script_status: pause ? "paused" : "watching",
      })
      return state.cc.find(r => r.id === "cc_script")
    }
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
  return { router, client, user: userEvent.setup() }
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

describe("换 Stand 时名下还有没结束的事", () => {
  const open = (id: string, patch: Partial<MissionRecord> = {}): MissionRecord => ({
    id, origin_subscription_id: "sub-1", origin_cc_id: "cc_take", participants: ["sub-1"], goal: `事项 ${id}`,
    created_at: "2026-12-16T07:00:00Z", updated_at: "2026-12-16T07:30:00Z",
    assignment: { state: "active", stand_id: "own-1", confirmed_stand_id: "own-1" }, work: { status: "following" }, ...patch,
  })
  /** 事项分两页给，confirm 按事项决定成不成 */
  function withMissions(setup: ReturnType<typeof backend>, records: MissionRecord[], refuse: string[] = []) {
    const get = setup.get.getMockImplementation()!
    setup.get.mockImplementation(async (path) => {
      if (!path.startsWith("/api/missions?") || !path.includes("scope=originated")) return get(path)
      return path.includes("offset=0&") ? { records: records.slice(0, 1), next_offset: 1 } : { records: records.slice(1) }
    })
    setup.post.mockImplementation(async (path) => {
      if (refuse.some(id => path.includes(id))) throw new ApiError(409, "mission_stand_changed")
      return {}
    })
    return setup
  }
  const bind = async (user: ReturnType<typeof userEvent.setup>) => {
    const banner = within(await screen.findByRole("region", { name: "本对话的 Stand" }))
    await user.click(banner.getByRole("button", { name: "绑定已有 Stand" }))
    await user.click(radio("绑定已有 Stand", "评审助手"))
    return screen.findByRole("dialog", { name: "换给 评审助手" })
  }

  it("先列出会停住的事，默认都不勾：换过去就先停着，一件都不确认", async () => {
    const { put, post } = withMissions(backend(), [
      open("a", { follow: { since: "2026-12-16T07:00:00Z", reminder_days: 7 } }), open("b"),
      open("别的 CC", { origin_cc_id: "cc_stack" }), open("旧事项", { origin_cc_id: undefined, assignment: undefined }),
      // 本来就是评审助手确认过的，换回它不用再确认
      open("回到确认过的", { assignment: { state: "unconfirmed", stand_id: "own-1", confirmed_stand_id: "review" } }),
    ])
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    const dialog = await bind(user)
    expect(within(dialog).getAllByRole("listitem").map(item => item.textContent)).toEqual(["事项 aStand 跟进中 · 长期跟进", "事项 bStand 跟进中"])
    expect(within(dialog).getAllByRole("checkbox").some(box => (box as HTMLInputElement).checked)).toBe(false)
    expect(put).not.toHaveBeenCalled() // 还没点，什么都没换
    await user.click(within(dialog).getByRole("button", { name: "换给它" }))
    expect(await screen.findByRole("button", { name: "配置评审助手" })).toBeInTheDocument()
    expect(put).toHaveBeenCalledTimes(1)
    expect(post).not.toHaveBeenCalled()
  })

  it("勾上的换成功之后才逐件确认，发起它的横幅卸载了也不丢；没确认成的说出来", async () => {
    const { put, post } = withMissions(backend(), [open("a"), open("b"), open("c")], ["/b/"])
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    const dialog = await bind(user)
    await user.click(within(dialog).getByRole("checkbox", { name: "由 评审助手 接着跟：事项 a" }))
    await user.click(within(dialog).getByRole("checkbox", { name: "由 评审助手 接着跟：事项 b" }))
    await user.click(within(dialog).getByRole("button", { name: "换给它" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("没确认成，还停着：事项 b"))
    expect(post.mock.calls).toEqual([
      ["/api/missions/a/confirm-stand", { stand_id: "review" }], ["/api/missions/b/confirm-stand", { stand_id: "review" }],
    ])
    expect(put.mock.invocationCallOrder[0]).toBeLessThan(post.mock.invocationCallOrder[0])
    expect(screen.queryByRole("region", { name: "本对话的 Stand" })).not.toBeInTheDocument()
  })

  it("取消就不换；没换成功就一件都不确认", async () => {
    const { put, post } = withMissions(backend(), [open("a")])
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(within(await bind(user)).getByRole("button", { name: "取消" }))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(put).not.toHaveBeenCalled()
    put.mockRejectedValue(new ApiError(400, "stand 不存在"))
    const dialog = await bind(user)
    await user.click(within(dialog).getByRole("checkbox"))
    await user.click(within(dialog).getByRole("button", { name: "换给它" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("stand 不存在"))
    expect(post).not.toHaveBeenCalled()
  })

  it("解除绑定也是换 Stand，同样先问", async () => {
    const bound = { assignment: { state: "active" as const, stand_id: "review", confirmed_stand_id: "review" } }
    const { put, post } = withMissions(backend({ cc: [boundTake] }), [open("a", bound)])
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(await screen.findByRole("button", { name: "解除绑定" }))
    const dialog = await screen.findByRole("dialog", { name: `换给 ${ownName}` })
    expect(put).not.toHaveBeenCalled()
    await user.click(within(dialog).getByRole("checkbox"))
    await user.click(within(dialog).getByRole("button", { name: "换给它" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/missions/a/confirm-stand", { stand_id: "own-1" }))
    expect((put.mock.calls[0][1] as CCRule).stand_id).toBe("own-1")
  })

  it("改叠加 CC 的「交给谁」同样先问；只改要求不问", async () => {
    const { put, post } = withMissions(backend({ cc: [ownTake, stacked] }), [open("a", { origin_cc_id: "cc_stack", assignment: { state: "active", stand_id: "ops", confirmed_stand_id: "ops" } })])
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    await user.type(screen.getByRole("textbox", { name: "要求" }), "，再加一条")
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    await user.click(screen.getByRole("radio", { name: "评审助手" }))
    await user.click(saveButton())
    const dialog = await screen.findByRole("dialog", { name: "换给 评审助手" })
    await user.click(within(dialog).getByRole("checkbox"))
    await user.click(within(dialog).getByRole("button", { name: "换给它" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/missions/a/confirm-stand", { stand_id: "review" }))
    expect((put.mock.calls[1][1] as CCRule).stand_id).toBe("review")
    // 存上了，回到列表
    expect(await screen.findByRole("button", { name: /交给评审助手/ })).toBeInTheDocument()
  })

  it("查不到名下的事也照换，但说清楚它们会先停住", async () => {
    const setup = backend()
    const get = setup.get.getMockImplementation()!
    setup.get.mockImplementation(async (path) => {
      if (path.includes("scope=originated")) throw new ApiError(500, "mission_command_failed")
      return get(path)
    })
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    const banner = within(await screen.findByRole("region", { name: "本对话的 Stand" }))
    await user.click(banner.getByRole("button", { name: "绑定已有 Stand" }))
    await user.click(radio("绑定已有 Stand", "评审助手"))
    await waitFor(() => expect(setup.put).toHaveBeenCalledTimes(1))
    expect(errorToast).toHaveBeenCalledWith(expect.stringContaining("先停住"))
  })
})

describe("脚本 CC", () => {
  const pending = rule("cc_script", {
    state: "paused", source: { kind: "script", ref: group.id }, prompt: "检查流水线 812",
    when: { schedule: { interval_seconds: 60 }, script: { language: "bash" } },
    script_status: "pending", binding_version: "list", boundary: { allowed_actions: [], send_policy: "approval" },
  })

  it("脚本不能批量启用，查看原文后才能确认所见版本，监测中可以单独暂停", async () => {
    const { get, put, post } = backend({ cc: [ownTake, pending, stacked, rule("cc_other")] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    const row = await screen.findByRole("button", { name: /脚本 · 每隔 1 分钟，交给评审助手，待确认/ })
    expect(get).not.toHaveBeenCalledWith("/api/cc/cc_script")
    await user.click(screen.getByRole("button", { name: "选择" }))
    expect(screen.getAllByRole("checkbox")).toHaveLength(2)
    expect(screen.queryByRole("checkbox", { name: /脚本/ })).toBeNull()
    await user.click(screen.getByRole("button", { name: "完成" }))
    await user.click(row)
    const code = await screen.findByText("echo '<script>query</script>'")
    expect(code).not.toBeVisible()
    await user.click(screen.getByText("检查脚本"))
    expect(code).toBeVisible()
    expect(screen.getByText(/无沙箱隔离/)).toBeVisible()
    expect(screen.getByText("每隔 1 分钟")).toBeVisible()
    expect(screen.getByRole("textbox", { name: "要求" })).toHaveValue("检查流水线 812")
    expect(screen.queryByText("未授权外发")).toBeNull()
    expect(screen.queryByRole("switch")).toBeNull()
    expect(screen.queryByRole("button", { name: "保存" })).toBeNull()
    expect(post).not.toHaveBeenCalled()
    await user.click(screen.getByRole("button", { name: "确认并启用" }))
    expect(post).toHaveBeenCalledWith("/api/cc/cc_script/script", { action: "enable", binding_version: "reviewed" })
    await user.click(await screen.findByRole("button", { name: /脚本.*已启用/ }))
    expect(await screen.findByText("监测中")).toBeVisible()
    expect(screen.queryByRole("button", { name: "试运行" })).toBeNull()
    await user.click(screen.getByRole("button", { name: "立即检查" }))
    expect(post).toHaveBeenLastCalledWith("/api/cc/cc_script/script", { action: "check", binding_version: "reviewed" })
    await user.click(await screen.findByRole("button", { name: "暂停检查" }))
    expect(post).toHaveBeenLastCalledWith("/api/cc/cc_script/script", { action: "pause", binding_version: "reviewed" })
    expect(put).not.toHaveBeenCalled()
  })

  it("只折叠脚本，试运行不启用，可单独确认", async () => {
    const { post } = backend({ cc: [ownTake, { ...pending, script_detail: "待本人确认", disabled_reason: "待本人确认" }] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={pending.id} />)
    expect(await screen.findByRole("textbox", { name: "要求" })).toHaveValue(pending.prompt)
    expect(screen.getByRole("checkbox", { name: "回复" })).toBeVisible()
    expect(document.querySelectorAll("details")).toHaveLength(1)
    const script = screen.getByText("检查脚本")
    expect(script.closest("summary")).toHaveTextContent("每隔 1 分钟检查脚本")
    expect(script.closest("fieldset")?.querySelector("legend")).toHaveTextContent("触发器")
    expect(screen.queryByText("待本人确认")).toBeNull()
    await user.click(screen.getByRole("button", { name: "试运行" }))
    expect(await screen.findByText(/检查成功，暂未命中 · 42 毫秒/)).toBeVisible()
    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith("/api/cc/cc_script/script", { action: "test", binding_version: "reviewed" })
    expect(screen.getByText("待确认")).toBeVisible()
    expect(screen.getByRole("button", { name: "重新试运行" })).toBeEnabled()
    await user.click(screen.getByRole("button", { name: "确认并启用" }))
    expect(post).toHaveBeenLastCalledWith("/api/cc/cc_script/script", { action: "enable", binding_version: "reviewed" })
  })

  it("显示完整要求和试运行异常，不改变草稿", async () => {
    const { post } = backend({ cc: [ownTake, { ...pending, prompt: "跟进流水线。内部执行步骤。" }] })
    post.mockResolvedValueOnce({ status: "blocked", detail: "缺少检查所需的工具", diagnostic: "line 3: gh not found", elapsed_ms: 8 })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={pending.id} />)
    expect(await screen.findByRole("textbox", { name: "要求" })).toHaveValue("跟进流水线。内部执行步骤。")
    await user.click(screen.getByRole("button", { name: "试运行" }))
    expect(await screen.findByText("line 3: gh not found")).toBeVisible()
    expect(await screen.findByText(/试运行受阻 · 缺少检查所需的工具/)).toBeVisible()
    expect(screen.getByRole("button", { name: "确认并启用" })).toBeEnabled()
    expect(post).toHaveBeenCalledTimes(1)
  })

  it("确认时可调整命中后的 Stand 权限，只保存本人选择的动作、插件动作和发送策略", async () => {
    const { post } = backend({ cc: [ownTake, pending] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={pending.id} />)
    const reply = await screen.findByRole("checkbox", { name: "回复" })
    expect(reply).not.toBeChecked()
    expect(radio("外发", "请求批准")).toBeChecked()
    expect(screen.getByRole("textbox", { name: "要求" })).toHaveAttribute("readonly")
    expect(screen.queryByRole("checkbox", { name: /运维/ })).toBeNull()
    await user.click(reply)
    await user.click(await screen.findByRole("checkbox", { name: "日历 · 新建日程" }))
    await user.click(radio("外发", "替我决定"))
    await user.click(screen.getByRole("button", { name: "确认并启用" }))
    expect(post).toHaveBeenCalledWith("/api/cc/cc_script/script", {
      action: "enable", binding_version: "reviewed",
      boundary: { allowed_actions: ["reply", "plugin:calendar:create"], send_policy: "auto" },
    })
    await user.click(await screen.findByRole("button", { name: /脚本.*已启用/ }))
    expect(await screen.findByRole("checkbox", { name: "回复" })).toBeDisabled()
    await user.click(screen.getByRole("button", { name: "暂停检查" }))
    expect(post).toHaveBeenLastCalledWith("/api/cc/cc_script/script", { action: "pause", binding_version: "reviewed" })
  })

  it("恢复检查时单独改发送策略，保留原允许动作的细分权限", async () => {
    const paused: CCRule = { ...pending, script_status: "paused", boundary: {
      allowed_actions: ["reply", "todo_create", "plugin:calendar:create"], send_policy: "always",
    } }
    const { post } = backend({ cc: [ownTake, paused] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={pending.id} />)
    expect(await screen.findByRole("checkbox", { name: "回复" })).toBeChecked()
    expect(await screen.findByRole("checkbox", { name: "日历 · 新建日程" })).toBeChecked()
    expect(radio("外发", "一概放行")).toBeChecked()
    await user.click(radio("外发", "请求批准"))
    await user.click(screen.getByRole("button", { name: "恢复检查" }))
    expect(post).toHaveBeenCalledWith("/api/cc/cc_script/script", {
      action: "resume", binding_version: "reviewed",
      boundary: { allowed_actions: paused.boundary?.allowed_actions, send_policy: "approval" },
    })
  })

  it("详情没有完整源码时禁止确认，不能从列表直接启用", async () => {
    const { get, post } = backend({ cc: [ownTake, pending] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    const row = await screen.findByRole("button", { name: /脚本.*待确认/ })
    get.mockResolvedValueOnce(pending)
    await user.click(row)
    expect(await screen.findByText(/未取得完整脚本/)).toBeVisible()
    expect(screen.getByRole("button", { name: "试运行" })).toBeDisabled()
    expect(screen.getByRole("button", { name: "确认并启用" })).toBeDisabled()
    expect(post).not.toHaveBeenCalled()
  })

  it.each([
    ["auth_required", "登录已失效，请在运行 cc-stand 的电脑上重新登录对应工具，再到 CC 面板恢复检查", /重新登录对应工具/],
    ["blocked", "检查受阻，无权访问检查目标", /无权访问检查目标/],
    ["blocked", "检查受阻，缺少检查所需的工具", /缺少检查所需的工具/],
  ] as const)("%s 详情从 Stand 链接打开，只在本人点击时恢复（%s）", async (script_status, script_detail, note) => {
    const { post } = backend({ cc: [ownTake, { ...pending, state: "active", script_status, script_detail }] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={pending.id} />)
    expect(await screen.findByText(note)).toBeVisible()
    expect(post).not.toHaveBeenCalled()
    await user.click(screen.getByRole("button", { name: "恢复检查" }))
    expect(post).toHaveBeenCalledWith("/api/cc/cc_script/script", { action: "resume", binding_version: "reviewed" })
  })

  it("重试中的脚本仍然启用，列表和详情显示进度，仍可暂停", async () => {
    const { post } = backend({ cc: [ownTake, { ...pending, state: "active", script_status: "watching",
      script_failures: 3, script_diagnostic: "DNS lookup failed", script_detail: "网络或查询服务暂时不可用", next_at: new Date("2030-06-21T17:45:23").toISOString() }] })
    const { user } = mount(<><ConversationStandButton subscription={group} tab="delegation" onOpen={vi.fn()} />
      <ConversationStandPanel subscription={group} /></>)
    const row = await screen.findByRole("button", { name: /脚本.*重试中/ })
    expect(row).toHaveTextContent("重试中")
    expect(screen.getByRole("button", { name: "CC，2 条 CC 生效" })).toBeVisible()
    await user.click(row)
    expect(await screen.findByText(/网络或查询服务暂时不可用 · 连续失败 3 次/)).toBeVisible()
    expect(screen.getByText(/下次检查 .*17:45:23/)).toBeVisible()
    expect(screen.getByRole("button", { name: "暂停检查" })).toBeVisible()
    expect(screen.queryByRole("button", { name: "恢复检查" })).toBeNull()
    expect(screen.getByText("DNS lookup failed")).toBeVisible()
    await user.click(screen.getByRole("button", { name: "立即检查" }))
    expect(post).toHaveBeenCalledExactlyOnceWith("/api/cc/cc_script/script", { action: "check", binding_version: "reviewed" })
    expect(screen.getByRole("button", { name: "暂停检查" })).toBeVisible()
  })

  it("已命中的脚本不计入生效规则，只能查看或删除", async () => {
    const { remove } = backend({ cc: [ownTake, { ...pending, state: "active", script_status: "succeeded" }] })
    const { user } = mount(<><ConversationStandButton subscription={group} tab="delegation" onOpen={vi.fn()} />
      <ConversationStandPanel subscription={group} initialRuleId={pending.id} /></>)
    expect(await screen.findByText("已成功")).toBeVisible()
    expect(screen.getByRole("button", { name: "CC，1 条 CC 生效" })).toBeVisible()
    expect(screen.queryByRole("button", { name: /确认并启用|恢复检查|暂停检查/ })).toBeNull()
    await user.click(screen.getByRole("button", { name: "删除" }))
    expect(remove).toHaveBeenCalledWith("/api/cc/cc_script")
  })
})

describe("定时 CC", () => {
  const timer = rule("cc_timer", {
    source: { kind: "timer", ref: group.id }, binding_version: "opened", prompt: "汇总今天的进展",
    when: { schedule: { cron_expr: "0 18 * * *" } }, next_at: "2030-06-21T18:00:00+08:00",
  })

  it.each(["cc_take", "cc_stack"])("同一个面板里，消息 CC %s 取消回复时不附带未选择的插件动作", async id => {
    const { put } = backend({ cc: [boundTake, rule("cc_stack"), timer] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={id} />)
    expect(await screen.findByRole("checkbox", { name: "日历 · 新建日程" })).not.toBeChecked()
    await user.click(screen.getByRole("checkbox", { name: "回复" }))
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledWith(`/api/cc/${id}`, expect.objectContaining({
      boundary: { allowed_actions: CC_ACTION_TYPES.filter(action => action !== "reply") },
    })))
  })

  it("插件稍后加载，消息 CC 重新全选内置动作时恢复原来的不限动作", async () => {
    const { put, state } = backend({ cc: [boundTake] })
    const { client, user } = mount(<ConversationStandPanel subscription={group} initialRuleId={boundTake.id} />)
    const reply = await screen.findByRole("checkbox", { name: "回复" })
    await user.click(reply)
    state.cc.push(timer)
    await client.invalidateQueries({ queryKey: standKeys.plugins })
    expect(await screen.findByRole("checkbox", { name: "日历 · 新建日程" })).not.toBeChecked()
    await user.click(reply)
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/cc/cc_take", expect.objectContaining({ boundary: null })))
  })

  it("消息 CC 只勾选插件动作时保留原有单个待办权限", async () => {
    const cc = rule("cc_stack", { boundary: { allowed_actions: ["todo_create"] } })
    const { put } = backend({ cc: [ownTake, cc, timer] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={cc.id} />)
    await user.click(await screen.findByRole("checkbox", { name: "日历 · 新建日程" }))
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/cc/cc_stack", expect.objectContaining({
      boundary: { allowed_actions: ["todo_create", "plugin:calendar:create"] },
    })))
  })

  it("从同一个面板创建每周任务，预览、保存和重新编辑都只用时间条件", async () => {
    const { put, post } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    await user.click(radio("触发方式", "按时间"))
    expect(screen.queryByText("发送人")).not.toBeInTheDocument()
    expect(screen.queryByText("匹配方式")).not.toBeInTheDocument()
    expect(screen.getByLabelText("要求")).toBeRequired()
    expect(saveButton()).toBeDisabled()
    await user.selectOptions(screen.getByLabelText("重复"), "每周")
    await user.selectOptions(screen.getByLabelText("星期"), "周五")
    fireEvent.change(screen.getByLabelText("执行时间"), { target: { value: "17:45" } })
    expect(post).toHaveBeenLastCalledWith("/api/cc/timer/preview", { cron_expr: "45 17 * * 5" })
    expect(await screen.findByText(/下次执行 .*17:45/)).toBeInTheDocument()
    await user.type(screen.getByLabelText("要求"), "发周报")
    await user.click(radio("外发", "替我决定"))
    await user.click(saveButton())
    const row = await screen.findByRole("button", { name: "每周五 17:45，交给评审助手，已启用" })
    const saved = put.mock.calls[0][1] as CCRule
    expect(saved).not.toHaveProperty("binding_version")
    expect(saved).toMatchObject({ source: timer.source, prompt: "发周报", boundary: { send_policy: "auto" } })
    expect(saved.when).toEqual({ schedule: { cron_expr: "45 17 * * 5" } })
    await user.click(row)
    expect(screen.queryByRole("radiogroup", { name: "触发方式" })).not.toBeInTheDocument()
    expect(screen.getByLabelText("星期")).toHaveValue("5")
    expect(screen.getByLabelText("执行时间")).toHaveValue("17:45")
  })

  it("取消最后一个插件动作后保留五组内置动作的原始授权", async () => {
    const builtin = richTake.boundary!.allowed_actions!
    const cc = { ...timer, boundary: { allowed_actions: [...builtin, "plugin:calendar:create" as const] } }
    const { put } = backend({ cc: [ownTake, cc] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={cc.id} />)
    const plugin = await screen.findByRole("checkbox", { name: "日历 · 新建日程" })
    expect(plugin).toBeChecked()
    await user.click(plugin)
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/cc/cc_timer", expect.objectContaining({
      binding_version: "opened", boundary: { allowed_actions: builtin },
    })))
  })

  it("未限制的规则显示插件已勾选，取消后只授权内置动作", async () => {
    const { put } = backend({ cc: [ownTake, timer] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={timer.id} />)
    const plugin = await screen.findByRole("checkbox", { name: "日历 · 新建日程" })
    expect(plugin).toBeChecked()
    await user.click(plugin)
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).boundary?.allowed_actions).toEqual(CC_ACTION_TYPES)
  })

  it("编辑期间列表刷新不替换原版本，冲突后保留草稿", async () => {
    const { put, state } = backend({ cc: [ownTake, timer] })
    const { client, user } = mount(<ConversationStandPanel subscription={group} initialRuleId={timer.id} />)
    const prompt = await screen.findByLabelText("要求")
    await user.type(prompt, "并总结风险")
    state.cc = [ownTake, { ...timer, binding_version: "changed", state: "paused" }]
    await client.invalidateQueries({ queryKey: standKeys.cc })
    put.mockRejectedValueOnce(new ApiError(409, "定时 CC 已变化"))
    await user.click(saveButton())
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("定时 CC 已变化"))
    expect(put.mock.calls[0][1]).toMatchObject({ binding_version: "opened" })
    expect(screen.getByLabelText("要求")).toHaveValue("汇总今天的进展并总结风险")
  })

  it("批量暂停只给定时 CC 提交原始版本", async () => {
    const { put } = backend({ cc: [ownTake, timer, { ...stacked, binding_version: "message" }] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(await screen.findByRole("button", { name: "选择" }))
    for (const box of screen.getAllByRole("checkbox")) await user.click(box)
    await user.click(screen.getByRole("button", { name: "暂停" }))
    await waitFor(() => expect(put).toHaveBeenCalledTimes(2))
    expect(put).toHaveBeenCalledWith("/api/cc/cc_timer", expect.objectContaining({ state: "paused", binding_version: "opened" }))
    expect(put).toHaveBeenCalledWith("/api/cc/cc_stack", { ...stacked, state: "paused" })
  })

  it("已暂停的单次任务恢复时必须通过时间预览，过期后需要改期", async () => {
    const once: CCRule = { ...timer, state: "paused", when: { schedule: { once_at: "2020-01-01T00:00:00Z" } }, next_at: undefined }
    const { put, post } = backend({ cc: [ownTake, once] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={once.id} />)
    post.mockRejectedValueOnce(new Error("没有未来的触发时间，请检查计划时间"))
    await user.click(await screen.findByRole("switch", { name: "启用" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("没有未来的触发时间")
    expect(saveButton()).toBeDisabled()
    expect(put).not.toHaveBeenCalled()
    fireEvent.change(screen.getByLabelText("执行时间"), { target: { value: "2030-06-21T17:45" } })
    await waitFor(() => expect(saveButton()).toBeEnabled())
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put.mock.calls[0][1]).toMatchObject({ state: "active", binding_version: "opened" })
  })

  it("新建固定间隔默认一分钟，拒绝非正整数，按秒保存并回显单位", async () => {
    const { put, post } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    await user.click(radio("触发方式", "按时间"))
    await user.type(screen.getByLabelText("要求"), "检查进度")
    await user.selectOptions(screen.getByLabelText("重复"), "固定间隔")
    expect(post).toHaveBeenLastCalledWith("/api/cc/timer/preview", { interval_seconds: 60 })
    expect(await screen.findByText(/预计下次执行 .*17:45:23/)).toBeInTheDocument()
    const field = screen.getByRole("spinbutton", { name: "每隔" })
    expect(field).toHaveValue(1)
    expect(screen.getByLabelText("间隔单位")).toHaveValue("分钟")
    for (const value of ["", "0", "-1", "1.5"]) {
      fireEvent.change(field, { target: { value } })
      expect(saveButton()).toBeDisabled()
    }
    await user.selectOptions(screen.getByLabelText("间隔单位"), "小时")
    fireEvent.change(field, { target: { value: "2" } })
    expect(post).toHaveBeenLastCalledWith("/api/cc/timer/preview", { interval_seconds: 7200 })
    await waitFor(() => expect(saveButton()).toBeEnabled())
    await user.click(saveButton())
    await user.click(await screen.findByRole("button", { name: /每隔 2 小时.*已启用/ }))
    expect((put.mock.calls[0][1] as CCRule).when).toEqual({ schedule: { interval_seconds: 7200 } })
    expect(screen.getByLabelText("每隔")).toHaveValue(2)
    expect(screen.getByLabelText("间隔单位")).toHaveValue("小时")
  })

  it("改为固定间隔和恢复时携带原 CC 预览，暂停、恢复保留秒数", async () => {
    const { post, put } = backend({ cc: [ownTake, timer] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(await screen.findByRole("button", { name: /每天 18:00.*已启用/ }))
    await user.selectOptions(screen.getByLabelText("重复"), "固定间隔")
    await user.selectOptions(screen.getByLabelText("间隔单位"), "秒")
    fireEvent.change(screen.getByLabelText("每隔"), { target: { value: "90" } })
    const schedule = { interval_seconds: 90 }
    expect(post).toHaveBeenLastCalledWith("/api/cc/timer/preview?cc_id=cc_timer", schedule)
    await user.click(screen.getByRole("switch", { name: "启用" }))
    await user.click(saveButton())
    await user.click(await screen.findByRole("button", { name: /每隔 90 秒.*已暂停/ }))
    expect((put.mock.calls[0][1] as CCRule).when).toEqual({ schedule })
    post.mockClear()
    await user.click(screen.getByRole("switch", { name: "启用" }))
    expect(post).toHaveBeenCalledWith("/api/cc/timer/preview?cc_id=cc_timer", schedule)
    await user.click(saveButton())
    expect(await screen.findByRole("button", { name: /每隔 90 秒.*已启用/ })).toBeInTheDocument()
    expect((put.mock.calls[1][1] as CCRule).when).toEqual({ schedule })
  })

  it("单聊可选仅一次，空时间和后端拒绝的时间不可保存", async () => {
    const { post, put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={direct} />)
    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    await user.click(radio("触发方式", "按时间"))
    await user.selectOptions(screen.getByLabelText("重复"), "仅一次")
    await user.type(screen.getByLabelText("要求"), "提醒跟进")
    expect(saveButton()).toBeDisabled()
    post.mockRejectedValueOnce(new Error("没有未来的触发时间"))
    fireEvent.change(screen.getByLabelText("执行时间"), { target: { value: "2020-01-01T08:00" } })
    expect(await screen.findByRole("alert")).toHaveTextContent("没有未来的触发时间")
    expect(saveButton()).toBeDisabled()
    const date = "2030-06-21T17:45"
    fireEvent.change(screen.getByLabelText("执行时间"), { target: { value: date } })
    await waitFor(() => expect(saveButton()).toBeEnabled())
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put.mock.calls[0][1]).toMatchObject({
      source: { kind: "timer", ref: direct.id }, when: { schedule: { once_at: new Date(date).toISOString() } },
    })
  })

  it("定时任务沿用启停、改期和删除操作，过期任务仍能编辑", async () => {
    const ended = { ...timer, when: { schedule: { once_at: "2020-01-01T06:30:00Z" } }, next_at: undefined, disabled_reason: "已结束" }
    const { post, put, remove } = backend({ cc: [ownTake, ended] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)
    await user.click(await screen.findByRole("button", { name: /仅一次.*已结束/ }))
    expect(saveButton()).toBeEnabled()
    expect(post).not.toHaveBeenCalled()
    await user.selectOptions(screen.getByLabelText("重复"), "周一至周五")
    await user.click(screen.getByRole("switch", { name: "启用" }))
    await user.click(saveButton())
    await user.click(await screen.findByRole("button", { name: /周一至周五.*已暂停/ }))
    expect(put.mock.calls[0][1]).toMatchObject({ source: timer.source, state: "paused", when: { schedule: { cron_expr: "0 18 * * 1-5" } } })
    await user.click(screen.getByRole("switch", { name: "启用" }))
    await user.click(saveButton())
    await user.click(await screen.findByRole("button", { name: /周一至周五.*已启用/ }))
    await user.click(screen.getByRole("button", { name: "删除" }))
    await waitFor(() => expect(remove).toHaveBeenCalledWith("/api/cc/cc_timer"))
  })

  it("执行者缺失时提示改派，保留无法简写的自定义 Cron", async () => {
    const missing = { ...timer, stand_id: "gone", next_at: undefined, disabled_reason: "执行 Stand 已删除，请改派或删除",
      when: { schedule: { cron_expr: "0 9,18 * * 1-5" } } }
    const { put } = backend({ cc: [ownTake, missing] })
    const { user } = mount(<ConversationStandPanel subscription={group} initialRuleId={missing.id} />)
    expect(await screen.findByLabelText("表达式")).toHaveValue("0 9,18 * * 1-5")
    expect(saveButton()).toBeDisabled()
    await user.click(await screen.findByRole("radio", { name: "值班助手" }))
    await user.click(saveButton())
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put.mock.calls[0][1]).toMatchObject({ stand_id: "ops", when: missing.when })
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
    expect(screen.queryByRole("radiogroup", { name: "触发方式" })).not.toBeInTheDocument()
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
