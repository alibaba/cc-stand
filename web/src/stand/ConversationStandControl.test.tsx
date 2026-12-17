import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { ApiError, api } from "@/api/client"
import type { CCRule, StandInfo } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import { useAppStore } from "@/stores/app-store"
import type { InboxItem, Subscription } from "@/types/api"
import { ConversationStandButton, ConversationStandPanel } from "./ConversationStandControl"

vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", character: "memory", cc_count: 0 },
  { id: "ops", name: "值班助手", path: "值班助手", parent_id: "root", character: "coding", cc_count: 0 },
]
// 头像没有文字，只能按形象的阴影色认是哪个 Stand（stand-avatar.tsx）
const avatarShadow = { review: "#a1a9cf", ops: "#74c9a0" }

const group: Subscription = {
  id: "sub-1", name: "产品 评审/登录页", platform: "dingtalkdws", source: { type: "group", target: "cid-1" },
  mode: "transparent", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "", enabled: true,
}
const direct: Subscription = { ...group, id: "sub-2", name: "周蕾", source: { type: "user", target: "周蕾" } }

function rule(id: string, patch: Partial<CCRule> = {}): CCRule {
  return { id, stand_id: "review", folder: "产品-评审-登录页", state: "active", source: { kind: "conversation", ref: "sub-1" }, ...patch }
}
const takeover = rule("cc_take", { takeover: true, when: { trigger_scope: "others", trigger_keywords: ["{me}"] } })
const stacked = rule("cc_stack", {
  stand_id: "ops", prompt: "整理成发布清单\n第二行不显示",
  // trigger_match 是界面显示不出的结构化条件
  when: { trigger_keywords: ["发布", "上线"], trigger_match: { all: [{ field: "sender", contains: "周" }] } },
  boundary: { allowed_actions: ["reply", "react"], send_policy: "auto" },
  created_by: "stand:ops", created_at: 1765000000, updated_at: 1765000001,
})

/** 带状态的假后端：保存、删除后再读能读到结果 */
function backend({ cc = [], inbox = [], subscriptions = [group, direct] }: { cc?: CCRule[]; inbox?: InboxItem[]; subscriptions?: Subscription[] } = {}) {
  const state = { cc: [...cc], stands: [...stands], subscriptions: [...subscriptions] }
  const get = vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/stands") return { stands: state.stands }
    if (path === "/api/cc") return { cc: state.cc }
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
  const patch = vi.spyOn(api, "patch").mockImplementation(async (_path, body) => body)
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
  it("reports no active CC and toggles the CC tab", async () => {
    backend()
    const onOpen = vi.fn()
    const { user } = mount(<ConversationStandButton subscription={group} tab={null} onOpen={onOpen} />)

    const button = await screen.findByRole("button", { name: "CC，0 条 CC 生效" })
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
    const button = await screen.findByRole("button", { name: "CC，0 条 CC 生效" })
    expect(button).toHaveAttribute("aria-expanded", "true")
    await user.click(button)
    expect(onOpen).toHaveBeenLastCalledWith(null)
  })

  it("counts enabled CCs and shows the Stand the conversation is handed to first", async () => {
    backend({
      cc: [
        // 值班助手叠加在前、评审助手接管在后：头像仍然是接管的在前
        rule("cc_ops", { stand_id: "ops" }),
        takeover,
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
    await waitFor(() => expect(Array.from(activity.querySelectorAll("svg g[fill]"), shadow => shadow.getAttribute("fill")))
      .toEqual([avatarShadow.review, avatarShadow.ops]))
  })

  it("does not count or show a paused takeover", async () => {
    backend({ cc: [{ ...takeover, state: "paused" }] })
    mount(<ConversationStandButton subscription={group} tab={null} onOpen={vi.fn()} />)
    expect(await screen.findByRole("button", { name: "CC，0 条 CC 生效" })).toBeInTheDocument()
    // 等 CC 读完再看：没读完时本来就没有头像
    await waitFor(() => expect(api.get).toHaveBeenCalledWith("/api/cc"))
    await waitFor(() => expect(screen.getByRole("button", { name: "动态" }).querySelector("svg")).toBeNull())
  })
})

describe("ConversationStandPanel without a CC", () => {
  it("says the conversation is handled directly and links to its own settings", async () => {
    backend()
    const onOpenSettings = vi.fn()
    const { user } = mount(<ConversationStandPanel subscription={group} onOpenSettings={onOpenSettings} />)

    expect(await screen.findByText("这个对话直接处理")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "交给…" })).toBeInTheDocument()
    expect(within(screen.getByRole("list", { name: "CC" })).queryByRole("listitem")).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "按对话自己的设置 ›" }))
    expect(onOpenSettings).toHaveBeenCalledTimes(1)
  })

  it("hands a group conversation over: 保存 waits for a Stand, the default trigger is 有人 @ 我", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "交给…" }))
    expect(screen.getByRole("heading", { name: "把对话交给 Stand" })).toBeInTheDocument()
    expect(screen.getByText("整个对话交给它处理，对话原来的设置不再生效。")).toBeInTheDocument()
    expect(optionsOf("什么消息")).toEqual(["收到新消息时", "有人 @ 我时", "包含关键词时"])
    expect(radio("什么消息", "有人 @ 我时")).toBeChecked()
    expect(radio("外发", "请求批准")).toBeChecked()
    // 还没建出来的 CC 没有「解除」
    expect(screen.queryByRole("button", { name: "解除" })).not.toBeInTheDocument()
    expect(saveButton()).toBeDisabled()

    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    expect(saveButton()).toBeEnabled()
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    const [path, body] = put.mock.calls[0] as [string, CCRule]
    expect(body.id).toMatch(/^cc_[0-9a-f]{12}$/)
    expect(path).toBe(`/api/cc/${body.id}`)
    expect(body).toEqual({
      id: body.id, stand_id: "review", folder: "产品-评审-登录页", takeover: true, state: "active",
      source: { kind: "conversation", ref: "sub-1" },
      when: { trigger_scope: "others", trigger_keywords: ["{me}"] },
      boundary: null,
    })
    // 保存后回到列表，读到的是刚存的那条
    expect(await screen.findByText("本对话交给它")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "配置评审助手" })).toBeInTheDocument()
  })

  it("defaults a direct conversation to 收到新消息 and does not offer 有人 @ 我", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={direct} />)

    await user.click(await screen.findByRole("button", { name: "交给…" }))
    expect(optionsOf("什么消息")).toEqual(["收到新消息时", "包含关键词时"])
    expect(radio("什么消息", "收到新消息时")).toBeChecked()
    await user.click(await screen.findByRole("radio", { name: "全局 Stand" }))
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put.mock.calls[0][1]).toEqual(expect.objectContaining({
      stand_id: "root", folder: "周蕾", takeover: true, source: { kind: "conversation", ref: "sub-2" }, when: { trigger_scope: "others" }, boundary: null,
    }))
  })

  it("adds a stacked CC from the ＋Stand button without the takeover flag", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    expect(screen.getByRole("heading", { name: "CC 给 Stand" })).toBeInTheDocument()
    expect(screen.queryByText(/整个对话交给它处理/)).not.toBeInTheDocument()
    await user.click(await screen.findByRole("radio", { name: "值班助手" }))
    await user.type(screen.getByRole("textbox", { name: "要求" }), "  整理成清单  ")
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    const body = put.mock.calls[0][1] as CCRule
    expect(body).toMatchObject({ stand_id: "ops", state: "active", prompt: "整理成清单", when: { trigger_scope: "others", trigger_keywords: ["{me}"] } })
    expect(body.takeover).toBeUndefined()
    expect(await screen.findByRole("button", { name: "有人 @ 我时，交给值班助手，已启用" })).toHaveTextContent("整理成清单")
  })

  it("keeps 保存 disabled until a keyword is typed and splits keywords on ASCII and Chinese separators", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    expect(screen.queryByPlaceholderText("例如：评审，会议安排")).not.toBeInTheDocument()
    await user.click(radio("什么消息", "包含关键词时"))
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

  it("saves the sender scope and the trigger reaction", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "CC 给 Stand" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    expect(optionsOf("谁发的")).toEqual(["他人", "所有人", "仅自己"])
    await user.click(radio("谁发的", "所有人"))
    const reaction = screen.getByRole("combobox", { name: "触发时贴表情" })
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

    await user.click(await screen.findByRole("button", { name: "交给…" }))
    await user.click(await screen.findByRole("radio", { name: "评审助手" }))
    await user.type(screen.getByRole("textbox", { name: "要求" }), "先整理要点")
    await user.click(saveButton())

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("stand 不存在"))
    expect(put).toHaveBeenCalledTimes(1)
    // 没存上：不能显示成已经交出去了，填的内容还在编辑器里
    expect(screen.queryByText("本对话交给它")).not.toBeInTheDocument()
    expect(screen.getByRole("textbox", { name: "要求" })).toHaveValue("先整理要点")
    expect(screen.getByRole("radio", { name: "评审助手" })).toBeChecked()
  })

  it("selects a Stand created from inside the editor without submitting the CC form", async () => {
    const { put, post } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "交给…" }))
    await user.click(screen.getByRole("button", { name: "新建 Stand" }))
    const dialog = await screen.findByRole("dialog", { name: "新建 Stand" })
    await user.type(within(dialog).getByRole("textbox", { name: "名称" }), "报销助手")
    await user.click(within(dialog).getByRole("button", { name: "创建" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/tree/nodes", expect.objectContaining({ name: "报销助手", kind: "stand" })))
    expect(await screen.findByRole("radio", { name: "报销助手" })).toBeChecked()
    expect(screen.queryByRole("dialog", { name: "新建 Stand" })).not.toBeInTheDocument()
    // 对话框的提交不能冒泡成 CC 表单的提交
    expect(put).not.toHaveBeenCalled()
    expect(screen.getByRole("heading", { name: "把对话交给 Stand" })).toBeInTheDocument()
  })
})

describe("ConversationStandPanel with a takeover CC", () => {
  it("shows who the conversation is handed to, the trigger and the send policy", async () => {
    backend({ cc: [takeover] })
    mount(<ConversationStandPanel subscription={group} />)

    const block = await screen.findByRole("button", { name: "配置评审助手" })
    expect(block).toHaveTextContent("评审助手")
    expect(block).toHaveTextContent("本对话交给它")
    expect(block).not.toHaveTextContent("已停用")
    expect(screen.getByText("有人 @ 我时 · 外发请求批准")).toBeInTheDocument()
    expect(screen.queryByText("这个对话直接处理")).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "交给…" })).not.toBeInTheDocument()
    expect(screen.getByRole("link", { name: "记忆与配置" })).toHaveAttribute("href", "/stands/review")
  })

  it("shows the stored send policy in the summary line", async () => {
    backend({ cc: [{ ...takeover, when: { trigger_scope: "all" }, boundary: { send_policy: "always" } }] })
    mount(<ConversationStandPanel subscription={group} />)
    expect(await screen.findByText("收到新消息时 · 所有人 · 外发一概放行")).toBeInTheDocument()
  })

  it("marks a paused takeover and hides its summary line", async () => {
    backend({ cc: [{ ...takeover, state: "paused" }] })
    mount(<ConversationStandPanel subscription={group} />)
    expect(await screen.findByRole("button", { name: "配置评审助手" })).toHaveTextContent("本对话交给它 · 已停用")
    expect(screen.queryByText(/外发请求批准/)).not.toBeInTheDocument()
  })

  it("releases the conversation by deleting the takeover CC", async () => {
    const { remove, put } = backend({ cc: [takeover, stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "解除" }))

    await waitFor(() => expect(remove).toHaveBeenCalledWith("/api/cc/cc_take"))
    expect(remove).toHaveBeenCalledTimes(1)
    expect(put).not.toHaveBeenCalled()
    expect(await screen.findByText("这个对话直接处理")).toBeInTheDocument()
    // 叠加的 CC 不受影响
    expect(screen.getByRole("button", { name: /交给值班助手/ })).toBeInTheDocument()
  })

  it("opens the takeover CC for editing with 解除 in the editor", async () => {
    const { remove } = backend({ cc: [takeover] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "配置评审助手" }))
    expect(screen.getByRole("heading", { name: "把对话交给 Stand" })).toBeInTheDocument()
    expect(screen.getByRole("radio", { name: "评审助手" })).toBeChecked()
    expect(screen.getByRole("link", { name: "评审助手 的工作指南 ›" })).toHaveAttribute("href", "/stands/review/knowledge?file=AGENTS.md")
    await user.click(screen.getByRole("button", { name: "解除" }))
    await waitFor(() => expect(remove).toHaveBeenCalledWith("/api/cc/cc_take"))
  })
})

describe("ConversationStandPanel with stacked CCs", () => {
  it("lists each stacked CC with its trigger and the first line of its instruction", async () => {
    backend({ cc: [takeover, stacked, rule("cc_bare", { stand_id: "root", state: "paused", when: { trigger_scope: "all" } })] })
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
    backend({ cc: [rule("cc_follow", { stand_id: "ops" })], subscriptions: [{ ...group, trigger_scope: "all", trigger_keywords: ["报销"] }] })
    mount(<ConversationStandPanel subscription={group} />)
    expect(await screen.findByRole("button", { name: "包含关键词：报销 · 所有人，交给值班助手，已启用" })).toBeInTheDocument()
  })

  it("keeps a CC following the conversation's trigger when only the instruction changes", async () => {
    const following = rule("cc_follow", { stand_id: "ops" })
    const { put } = backend({ cc: [following], subscriptions: [{ ...group, trigger_scope: "all", trigger_keywords: ["报销"] }] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "包含关键词：报销 · 所有人，交给值班助手，已启用" }))
    // 编辑器里显示的是对话自己的触发条件
    expect(radio("什么消息", "包含关键词时")).toBeChecked()
    expect(radio("谁发的", "所有人")).toBeChecked()
    await user.type(screen.getByRole("textbox", { name: "要求" }), "只看金额")
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    // 没动触发器：存回去仍然是空的，继续跟着对话走，不把对话的条件抄进 CC
    expect((put.mock.calls[0][1] as CCRule).when).toEqual({})
    expect(put.mock.calls[0][1]).toMatchObject({ id: "cc_follow", prompt: "只看金额", state: "active" })
  })

  it("writes back the stored trigger and boundary untouched when only the instruction changes", async () => {
    const { put } = backend({ cc: [stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    expect(screen.getByRole("heading", { name: "编辑 CC" })).toBeInTheDocument()
    expect(radio("什么消息", "包含关键词时")).toBeChecked()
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
    const { put } = backend({ cc: [partial] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    await user.type(screen.getByRole("textbox", { name: "要求" }), "只列负责人")
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).boundary).toEqual({ allowed_actions: ["reply", "react", "todo_create", "recall", "attachment"] })
  })

  it("pauses a CC from the 启用 switch without touching the rest", async () => {
    const { put } = backend({ cc: [stacked] })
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
    const { remove, put } = backend({ cc: [takeover, stacked] })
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
    const { put } = backend({ cc: [stacked] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    await user.click(radio("谁发的", "所有人"))
    await user.click(saveButton())

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect((put.mock.calls[0][1] as CCRule).when).toEqual({ trigger_scope: "all", trigger_keywords: ["发布", "上线"], trigger_match: stacked.when?.trigger_match })
    expect((put.mock.calls[0][1] as CCRule).boundary).toEqual(stacked.boundary)
  })

  it("only offers 暂不触发 on a CC that is already set that way", async () => {
    backend({ cc: [stacked, rule("cc_none", { stand_id: "review", when: { trigger_scope: "none" } })] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: /交给值班助手/ }))
    expect(optionsOf("谁发的")).toEqual(["他人", "所有人", "仅自己"])
    await user.click(screen.getByRole("button", { name: "返回CC 列表" }))
    await user.click(screen.getByRole("button", { name: "收到新消息时 · 暂不触发，交给评审助手，已启用" }))
    expect(optionsOf("谁发的")).toEqual(["他人", "所有人", "仅自己", "暂不触发"])
    expect(radio("谁发的", "暂不触发")).toBeChecked()
  })

  it("pauses the selected CCs in one go, each keeping its own content", async () => {
    const other = rule("cc_other", { stand_id: "review", prompt: "别动我", when: { trigger_scope: "all" } })
    const { put } = backend({ cc: [stacked, other] })
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "选择" }))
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
    backend({ cc: [takeover, stacked] })
    mount(<ConversationStandPanel subscription={group} initialRuleId="cc_stack" />)

    expect(await screen.findByRole("heading", { name: "编辑 CC" })).toBeInTheDocument()
    expect(screen.getByRole("textbox", { name: "要求" })).toHaveValue("整理成发布清单\n第二行不显示")
    expect(screen.getByRole("radio", { name: "值班助手" })).toBeChecked()
  })

  it("opens the takeover CC when initialRuleId names it", async () => {
    backend({ cc: [takeover, stacked] })
    mount(<ConversationStandPanel subscription={group} initialRuleId="cc_take" />)
    expect(await screen.findByRole("heading", { name: "把对话交给 Stand" })).toBeInTheDocument()
    expect(screen.getByRole("radio", { name: "评审助手" })).toBeChecked()
  })

  it("shows when a CC last fired and jumps to that round", async () => {
    backend({
      cc: [stacked],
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
  it("pauses the whole conversation by saving the subscription with enabled false", async () => {
    const { put } = backend()
    const { user } = mount(<ConversationStandPanel subscription={group} />)

    await user.click(await screen.findByRole("button", { name: "暂停整个对话" }))
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/subscriptions/sub-1", { ...group, enabled: false }))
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
