import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { ApiError, api } from "@/api/client"
import type { CCDefault, CCDefaultKind, StandInfo } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import { ConversationDefaultsPage } from "./ConversationDefaultsPage"
import { DefaultDelegationTemplates } from "./DefaultDelegationTemplates"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))
// 页面左边是对话侧栏，有自己的一套数据和用例（sidebar.test.tsx）
vi.mock("@/components/sidebar/sidebar", () => ({ Sidebar: () => <nav aria-label="对话侧栏" /> }))

const stands: StandInfo[] = [
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", character: "memory", cc_count: 1 },
  { id: "ops", name: "值班助手", path: "值班助手", parent_id: "root", character: "coding", cc_count: 0 },
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  // 某个对话自己的、还没起名的 Stand：不能当成新对话的默认处理人
  { id: "own-1", name: "conv-sub-1", path: "conversations/sub-1", parent_id: "root", conversation_id: "sub-1", placeholder: true, cc_count: 1 },
]

// trigger_match 是界面显示不出的结构化条件
const match = { all: [{ field: "sender", contains: "周" }] }
// 新私聊：出厂的样子。新群聊：各字段都写满，动作清单每组只沾一个（界面上五组全勾）
const direct: CCDefault = { enabled: true, stand_id: "", when: { trigger_scope: "others" }, boundary: null }
const groupMentions: CCDefault = {
  enabled: true, stand_id: "review", prompt: "先结论后理由",
  when: { trigger_scope: "all", trigger_keywords: ["{me}"], trigger_match: match, reaction_emoji: "赞" },
  boundary: { allowed_actions: ["reply", "react", "todo_create", "recall", "attachment"], send_policy: "auto" },
}
type Defaults = Record<CCDefaultKind, CCDefault>

/** 带状态的假后端：保存后再读能读到 */
function backend(patch: Partial<Defaults> = {}) {
  const state: Defaults = { direct, group_mentions: groupMentions, ...patch }
  const get = vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/cc-defaults") return { ...state }
    if (path === "/api/stands") return { stands }
    if (path === "/api/reaction-emojis?platform=dingtalkdws") return { random_value: "random", emojis: ["赞", "收到"] }
    throw new Error(`Unexpected GET ${path}`)
  })
  const put = vi.spyOn(api, "put").mockImplementation(async (path, body) => {
    const kind = path.slice("/api/cc-defaults/".length) as CCDefaultKind
    if (!path.startsWith("/api/cc-defaults/") || !(kind in state)) throw new Error(`Unexpected PUT ${path}`)
    state[kind] = JSON.parse(JSON.stringify(body)) as CCDefault
    return state[kind]
  })
  return { state, get, put }
}

function mount() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><DefaultDelegationTemplates /></QueryClientProvider>)
  return { user: userEvent.setup() }
}

const cardName = { direct: "编辑新私聊的默认规则", group_mentions: "编辑新群聊的默认规则" }
const title = { direct: "新私聊", group_mentions: "新群聊" }
const findCard = (kind: CCDefaultKind) => screen.findByRole("button", { name: cardName[kind] })

/** 点开某一份默认规则的编辑器 */
async function edit(user: ReturnType<typeof userEvent.setup>, kind: CCDefaultKind) {
  await user.click(await findCard(kind))
  const editor = within(screen.getByRole("region", { name: title[kind] }))
  // Stand 列表到了才有得选
  await editor.findByRole("radio", { name: "评审助手" })
  return editor
}
type Editor = Awaited<ReturnType<typeof edit>>
const chip = (editor: Editor, groupName: string, name: string) => within(editor.getByRole("radiogroup", { name: groupName })).getByRole("radio", { name })
const chipsOf = (editor: Editor, groupName: string) => within(editor.getByRole("radiogroup", { name: groupName })).getAllByRole("radio").map(input => input.closest("label")?.textContent)
const handlers = (editor: Editor) => within(editor.getByRole("group", { name: "交给谁" }))
const ownHandler = (editor: Editor) => handlers(editor).getByRole("radio", { name: /^新对话的 Stand/ })
const noHandler = (editor: Editor) => handlers(editor).getByRole("radio", { name: /^先不交给 Stand/ })
const save = (editor: Editor) => editor.getByRole("button", { name: "保存" })
/** 实际发出去的内容：undefined 的字段不会出现在请求里 */
const sent = (put: ReturnType<typeof backend>["put"], call = 0) => [put.mock.calls[call][0], JSON.parse(JSON.stringify(put.mock.calls[call][1]))]

afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.mocked(errorToast).mockClear(); vi.mocked(toast.success).mockClear() })

describe("default rules: loading", () => {
  it("says it is loading until the defaults arrive", async () => {
    let arrive: (value: Defaults) => void = () => {}
    const { get } = backend()
    get.mockImplementation(async (path) => {
      if (path === "/api/cc-defaults") return new Promise<Defaults>(resolve => { arrive = resolve })
      if (path === "/api/stands") return { stands }
      throw new Error(`Unexpected GET ${path}`)
    })
    mount()

    expect(screen.getByRole("status")).toHaveTextContent("正在加载默认规则…")
    expect(screen.queryByRole("button")).not.toBeInTheDocument()
    await waitFor(() => expect(get).toHaveBeenCalledWith("/api/cc-defaults"))
    arrive({ direct, group_mentions: groupMentions })
    expect(await findCard("direct")).toBeInTheDocument()
    expect(screen.queryByRole("status")).not.toBeInTheDocument()
  })

  it("says so when the defaults fail to load", async () => {
    const { get } = backend()
    get.mockImplementation(async (path) => {
      if (path === "/api/cc-defaults") throw new ApiError(500, "读不到")
      if (path === "/api/stands") return { stands }
      throw new Error(`Unexpected GET ${path}`)
    })
    mount()

    expect(await screen.findByText("默认规则加载失败")).toHaveAttribute("role", "status")
    expect(screen.queryByText("正在加载默认规则…")).not.toBeInTheDocument()
    expect(screen.queryByRole("button")).not.toBeInTheDocument()
  })
})

describe("default rules: summary cards", () => {
  it("shows one card per kind, 新私聊 then 新群聊, with who handles it, the trigger and the send policy", async () => {
    backend()
    mount()

    const directCard = await findCard("direct")
    expect(screen.getAllByRole("button").map(button => button.getAttribute("aria-label"))).toEqual([cardName.direct, cardName.group_mentions])
    // 新对话自己的 Stand：虚线头像
    expect(directCard.textContent).toBe("新私聊新对话的 Stand · 收到新消息时 · 外发请求批准")
    expect(directCard.querySelector("svg g[stroke-dasharray]")).not.toBeNull()
    // 指定的 Stand：名字和它的头像（评审助手是「记忆」，阴影 #a1a9cf）
    const groupCard = await findCard("group_mentions")
    await waitFor(() => expect(groupCard.textContent).toBe("新群聊评审助手 · 有人 @ 我时 · 所有人 · 外发替我决定"))
    expect(groupCard.querySelector("svg g[stroke-dasharray]")).toBeNull()
    expect(groupCard.querySelector("svg g[fill]")).toHaveAttribute("fill", "#a1a9cf")
  })

  it.each<[string, CCDefault, string]>([
    ["the global Stand with keywords", { enabled: true, stand_id: "root", when: { trigger_scope: "others", trigger_keywords: ["发布", "上线"] }, boundary: { send_policy: "always" } }, "新私聊全局 Stand · 包含关键词：发布、上线 · 外发一概放行"],
    ["a rule with nothing but the handler", { enabled: true, stand_id: "ops" }, "新私聊值班助手 · 收到新消息时 · 外发请求批准"],
    ["not creating the conversation at all", { ...groupMentions, enabled: false }, "新私聊不自动建立对话"],
    ["creating it without handing it to a Stand", { enabled: true, stand_id: "", when: { trigger_scope: "none" }, boundary: { send_policy: "auto" } }, "新私聊先不交给 Stand"],
    // 之前选过 Stand 再改成先不交给：摘要里不提那个 Stand，也不提触发器和外发
    ["a passive rule that still remembers a Stand", { enabled: true, stand_id: "review", when: { trigger_scope: "none", trigger_keywords: ["{me}"] } }, "新私聊先不交给 Stand"],
  ])("summarises %s", async (_name, rule, text) => {
    backend({ direct: rule })
    mount()
    const card = await findCard("direct")
    await waitFor(() => expect(card.textContent).toBe(text))
  })

  // 产品缺陷：摘要里 handlerStand?.name ?? "新对话的 Stand" 把「stand_id 为空」和「stand_id 指的 Stand 找不到」当成一回事。
  // 规则明明指定了别的 Stand（已不在列表里，或 Stand 列表还没读到），摘要却说交给新对话自己的 Stand。
  it("does not claim the new conversation's own Stand when the rule names a Stand that is not in the list", async () => {
    const { get } = backend({ direct: { ...direct, stand_id: "gone" } })
    mount()
    const card = await findCard("direct")
    await waitFor(() => expect(get).toHaveBeenCalledWith("/api/stands"))
    await waitFor(() => expect(card.textContent).not.toContain("新对话的 Stand"))
  })
})

describe("default rules: editor", () => {
  it("opens with the stored rule: 交给谁 lists the new conversation's Stand, global and named Stands, and 先不交给 Stand", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "direct")
    expect(editor.getByRole("heading", { name: "新私聊" })).toBeInTheDocument()
    expect(editor.getByRole("switch", { name: "自动建立对话" })).toBeChecked()
    // 没起名的 Stand（own-1）不在候选里
    expect(handlers(editor).getAllByRole("radio").map(input => input.closest("label")?.textContent)).toEqual([
      "新对话的 Stand每个新对话自带一个，未命名，只服务这个对话", "全局 Stand", "评审助手", "值班助手", "先不交给 Stand只建立对话，不处理",
    ])
    expect(ownHandler(editor)).toBeChecked()
    // 私聊没有「有人 @ 我」
    expect(chipsOf(editor, "什么消息")).toEqual(["收到新消息时", "包含关键词时"])
    expect(chip(editor, "什么消息", "收到新消息时")).toBeChecked()
    expect(chipsOf(editor, "谁发的")).toEqual(["他人", "所有人", "仅自己"])
    expect(chip(editor, "谁发的", "他人")).toBeChecked()
    expect(editor.getByRole("textbox", { name: "要求" })).toHaveValue("")
    expect(within(editor.getByRole("group", { name: "允许的动作" })).getAllByRole("checkbox").every(box => (box as HTMLInputElement).checked)).toBe(true)
    expect(chip(editor, "外发", "请求批准")).toBeChecked()
    // 摘要卡换成了编辑器；另一份还是摘要
    expect(screen.queryByRole("button", { name: cardName.direct })).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: cardName.group_mentions })).toBeInTheDocument()
    expect(put).not.toHaveBeenCalled()
  })

  it("shows a fully specified group rule, offering 有人 @ 我 for groups", async () => {
    backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    expect(handlers(editor).getByRole("radio", { name: "评审助手" })).toBeChecked()
    expect(chipsOf(editor, "什么消息")).toEqual(["收到新消息时", "有人 @ 我时", "包含关键词时"])
    expect(chip(editor, "什么消息", "有人 @ 我时")).toBeChecked()
    expect(chip(editor, "谁发的", "所有人")).toBeChecked()
    const reaction = editor.getByRole("combobox", { name: "触发时贴表情" })
    await waitFor(() => expect(within(reaction).getAllByRole("option").map(option => option.textContent)).toEqual(["不贴表情", "随机", "赞", "收到"]))
    expect(reaction).toHaveValue("赞")
    expect(editor.getByRole("textbox", { name: "要求" })).toHaveValue("先结论后理由")
    expect(chip(editor, "外发", "替我决定")).toBeChecked()
  })

  it.each<[string, string, CCDefault]>([
    ["a named Stand", "评审助手", { ...direct, stand_id: "review" }],
    ["the global Stand", "全局 Stand", { ...direct, stand_id: "root" }],
  ])("saves 新私聊 handed to %s with PUT /api/cc-defaults/direct", async (_name, radioName, body) => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "direct")
    await user.click(handlers(editor).getByRole("radio", { name: radioName }))
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/direct", body])
  })

  it("saves the new conversation's own Stand as an empty stand_id, leaving the rest of the rule as stored", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.click(ownHandler(editor))
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", { ...groupMentions, stand_id: "" }])
    await waitFor(async () => expect((await findCard("group_mentions")).textContent).toBe("新群聊新对话的 Stand · 有人 @ 我时 · 所有人 · 外发替我决定"))
  })

  it("saves 先不交给 Stand as trigger_scope none and hides the trigger, instruction and boundary sections", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "direct")
    expect(editor.getByRole("group", { name: "触发器" })).toBeInTheDocument()
    await user.click(noHandler(editor))
    for (const step of ["触发器", "要求", "边界"]) expect(editor.queryByRole("group", { name: step })).not.toBeInTheDocument()
    expect(editor.getByRole("group", { name: "交给谁" })).toBeInTheDocument()
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/direct", { enabled: true, stand_id: "", when: { trigger_scope: "none" }, boundary: null }])
    expect((await findCard("direct")).textContent).toBe("新私聊先不交给 Stand")
  })

  it("keeps the rest of a full rule when it is switched to 先不交给 Stand: only the scope becomes none, the Stand is remembered", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.click(noHandler(editor))
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", {
      ...groupMentions,
      when: { trigger_scope: "none", trigger_keywords: ["{me}"], trigger_match: match, reaction_emoji: "赞" },
    }])
  })

  it("turns 自动建立对话 off: only enabled changes, the sections are hidden and the summary says so", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.click(editor.getByRole("switch", { name: "自动建立对话" }))
    for (const step of ["交给谁", "触发器", "要求", "边界"]) expect(editor.queryByRole("group", { name: step })).not.toBeInTheDocument()
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", { ...groupMentions, enabled: false }])
    expect((await findCard("group_mentions")).textContent).toBe("新群聊不自动建立对话")
  })

  it("turns 自动建立对话 back on with the stored rule still in place", async () => {
    const { put } = backend({ group_mentions: { ...groupMentions, enabled: false } })
    const { user } = mount()

    await user.click(await findCard("group_mentions"))
    const editor = within(screen.getByRole("region", { name: "新群聊" }))
    const enabled = editor.getByRole("switch", { name: "自动建立对话" })
    expect(enabled).not.toBeChecked()
    expect(editor.queryByRole("group", { name: "交给谁" })).not.toBeInTheDocument()
    await user.click(enabled)
    expect(await handlers(editor).findByRole("radio", { name: "评审助手" })).toBeChecked()
    expect(editor.getByRole("textbox", { name: "要求" })).toHaveValue("先结论后理由")
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", groupMentions])
  })
})

describe("default rules: trigger, instruction and boundary", () => {
  it("writes an untouched rule back exactly as stored, structured condition and partial action list included", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", groupMentions])
  })

  it("changes only the prompt when only 要求 is edited, trimming it", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    const instruction = editor.getByRole("textbox", { name: "要求" })
    await user.clear(instruction)
    await user.type(instruction, "  只列负责人  ")
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    const [path, body] = sent(put)
    expect([path, body]).toEqual(["/api/cc-defaults/group_mentions", { ...groupMentions, prompt: "只列负责人" }])
    expect(body.when).toEqual(groupMentions.when)
    expect(body.boundary).toEqual(groupMentions.boundary)
  })

  it("drops the prompt when 要求 is cleared", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.clear(editor.getByRole("textbox", { name: "要求" }))
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    const { prompt: _prompt, ...rest } = groupMentions
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", rest])
  })

  it("keeps the structured condition when the trigger itself is edited, and leaves the boundary alone", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.click(chip(editor, "谁发的", "仅自己"))
    await user.selectOptions(editor.getByRole("combobox", { name: "触发时贴表情" }), "不贴表情")
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", {
      ...groupMentions, when: { trigger_scope: "me", trigger_keywords: ["{me}"], trigger_match: match },
    }])
  })

  it("requires a keyword for the keyword condition and splits keywords on ASCII and Chinese separators", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "direct")
    expect(editor.queryByPlaceholderText("例如：评审，会议安排")).not.toBeInTheDocument()
    await user.click(chip(editor, "什么消息", "包含关键词时"))
    expect(save(editor)).toBeDisabled()
    // 只有分隔符和空白不算关键词
    await user.type(editor.getByPlaceholderText("例如：评审，会议安排"), " ，、, ")
    expect(save(editor)).toBeDisabled()
    await user.type(editor.getByPlaceholderText("例如：评审，会议安排"), "评审, 会议安排，排期、上线")
    expect(save(editor)).toBeEnabled()
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/direct", { ...direct, when: { trigger_scope: "others", trigger_keywords: ["评审", "会议安排", "排期", "上线"] } }])
    expect((await findCard("direct")).textContent).toBe("新私聊新对话的 Stand · 包含关键词：评审、会议安排、排期、上线 · 外发请求批准")
  })

  it("does not ask for a keyword once the rule is 先不交给 Stand or the conversation is not created", async () => {
    backend()
    const { user } = mount()

    const editor = await edit(user, "direct")
    await user.click(chip(editor, "什么消息", "包含关键词时"))
    expect(save(editor)).toBeDisabled()
    await user.click(noHandler(editor))
    expect(save(editor)).toBeEnabled()
    await user.click(ownHandler(editor))
    expect(save(editor)).toBeDisabled()
    await user.click(editor.getByRole("switch", { name: "自动建立对话" }))
    expect(save(editor)).toBeEnabled()
  })

  // 产品缺陷：关了「自动建立对话」就不再校验关键词（canSave 里 !form.enabled 直接放行）。选了「包含关键词时」还没填词就关掉保存，
  // 存下去的触发条件既没有关键词也没有原来的 {me}：新群聊从「有人 @ 我」变成「所有人的每条消息」，再打开开关就按这个跑。
  it("does not rewrite the stored trigger from an unfinished keyword condition when 自动建立对话 is turned off", async () => {
    const { put, state } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.click(chip(editor, "什么消息", "包含关键词时"))
    await user.click(editor.getByRole("switch", { name: "自动建立对话" }))
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    // 关开关可以存（下一条），但存着的触发条件不能被悄悄放宽
    expect(state.group_mentions).toEqual({ ...groupMentions, enabled: false })
  })

  it("saves stored keywords as shown and writes 有人 @ 我 as the {me} keyword for a group", async () => {
    const { put } = backend({ group_mentions: { enabled: true, stand_id: "", when: { trigger_scope: "others", trigger_keywords: ["发布", "上线"] }, boundary: null } })
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    expect(chip(editor, "什么消息", "包含关键词时")).toBeChecked()
    expect(editor.getByPlaceholderText("例如：评审，会议安排")).toHaveValue("发布，上线")
    await user.click(chip(editor, "什么消息", "有人 @ 我时"))
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", { enabled: true, stand_id: "", when: { trigger_scope: "others", trigger_keywords: ["{me}"] }, boundary: null }])
  })

  it("expands the remaining action groups when one action is unchecked, keeping the send policy and the trigger", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.click(within(editor.getByRole("group", { name: "允许的动作" })).getByRole("checkbox", { name: "撤回消息" }))
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", {
      ...groupMentions,
      boundary: { allowed_actions: ["reply", "react", "react_text", "unreact", "todo_create", "todo_update", "todo_done", "attachment"], send_policy: "auto" },
    }])
  })

  it("saves an empty action list, not 全部允许, when every action is unchecked", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "direct")
    for (const box of within(editor.getByRole("group", { name: "允许的动作" })).getAllByRole("checkbox")) await user.click(box)
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/direct", { ...direct, boundary: { allowed_actions: [] } }])
  })

  it("keeps a partial action list as stored when only the send policy changes", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    expect(chipsOf(editor, "外发")).toEqual(["请求批准", "替我决定", "一概放行"])
    await user.click(chip(editor, "外发", "一概放行"))
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", { ...groupMentions, boundary: { allowed_actions: groupMentions.boundary?.allowed_actions, send_policy: "always" } }])
  })

  it("saves a send policy on a rule that had no boundary, leaving the actions unrestricted", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "direct")
    await user.click(chip(editor, "外发", "替我决定"))
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/direct", { ...direct, boundary: { allowed_actions: null, send_policy: "auto" } }])
  })
})

describe("default rules: 先不交给 Stand and back", () => {
  const passive: CCDefault = { enabled: true, stand_id: "", prompt: "先结论后理由", when: { trigger_scope: "none", trigger_keywords: ["发布"], trigger_match: match }, boundary: { allowed_actions: ["reply"], send_policy: "auto" } }

  it("opens a passive rule on 先不交给 Stand with the other sections hidden, and writes it back as stored", async () => {
    const { put } = backend({ direct: passive })
    const { user } = mount()

    const editor = await edit(user, "direct")
    expect(noHandler(editor)).toBeChecked()
    expect(editor.queryByRole("group", { name: "触发器" })).not.toBeInTheDocument()
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/direct", passive])
  })

  it.each<[string, (editor: Editor) => HTMLElement, string]>([
    ["a named Stand", editor => handlers(editor).getByRole("radio", { name: "评审助手" }), "review"],
    ["the new conversation's own Stand", ownHandler, ""],
  ])("resets the sender scope to 他人 when a passive rule is handed to %s", async (_name, pick, standId) => {
    const { put } = backend({ direct: passive })
    const { user } = mount()

    const editor = await edit(user, "direct")
    await user.click(pick(editor))
    // 触发器回来了：谁发的是「他人」，没有「暂不触发」这一项；存着的关键词、要求、边界都在
    expect(chipsOf(editor, "谁发的")).toEqual(["他人", "所有人", "仅自己"])
    expect(chip(editor, "谁发的", "他人")).toBeChecked()
    expect(chip(editor, "什么消息", "包含关键词时")).toBeChecked()
    expect(editor.getByPlaceholderText("例如：评审，会议安排")).toHaveValue("发布")
    expect(editor.getByRole("textbox", { name: "要求" })).toHaveValue("先结论后理由")
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/direct", {
      ...passive, stand_id: standId, when: { trigger_scope: "others", trigger_keywords: ["发布"], trigger_match: match },
    }])
  })

  it("keeps the sender scope picked in this session when 先不交给 Stand is chosen and then undone", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.click(noHandler(editor))
    await user.click(handlers(editor).getByRole("radio", { name: "值班助手" }))
    expect(chip(editor, "谁发的", "所有人")).toBeChecked()
    await user.click(save(editor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", { ...groupMentions, stand_id: "ops" }])
  })
})

describe("default rules: saving", () => {
  it("toasts, closes the editor and shows the saved rule in the summary", async () => {
    const { put, get } = backend()
    const { user } = mount()

    const editor = await edit(user, "direct")
    await user.click(handlers(editor).getByRole("radio", { name: "值班助手" }))
    await user.click(chip(editor, "谁发的", "所有人"))
    await user.click(save(editor))

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("新私聊的默认规则已保存"))
    expect(toast.success).toHaveBeenCalledTimes(1)
    expect(errorToast).not.toHaveBeenCalled()
    expect(put).toHaveBeenCalledTimes(1)
    expect(sent(put)).toEqual(["/api/cc-defaults/direct", { ...direct, stand_id: "ops", when: { trigger_scope: "all" } }])
    await waitFor(() => expect(screen.queryByRole("region", { name: "新私聊" })).not.toBeInTheDocument())
    // 摘要读的是保存后重新取回来的
    expect((await findCard("direct")).textContent).toBe("新私聊值班助手 · 收到新消息时 · 所有人 · 外发请求批准")
    expect(get.mock.calls.filter(([path]) => path === "/api/cc-defaults").length).toBeGreaterThan(1)
    // 另一份没动
    expect((await findCard("group_mentions")).textContent).toBe("新群聊评审助手 · 有人 @ 我时 · 所有人 · 外发替我决定")
  })

  it("names the kind in the toast and PUTs only that kind", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "group_mentions")
    await user.click(save(editor))

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("新群聊的默认规则已保存"))
    expect(put.mock.calls.map(([path]) => path)).toEqual(["/api/cc-defaults/group_mentions"])
  })

  it("keeps the editor open with what was entered and shows an error toast when the save fails", async () => {
    const { put } = backend()
    put.mockRejectedValue(new ApiError(400, "stand 不存在"))
    const { user } = mount()

    const editor = await edit(user, "direct")
    await user.click(handlers(editor).getByRole("radio", { name: "评审助手" }))
    await user.type(editor.getByRole("textbox", { name: "要求" }), "先整理要点")
    await user.click(save(editor))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("stand 不存在"))
    expect(put).toHaveBeenCalledTimes(1)
    expect(toast.success).not.toHaveBeenCalled()
    // 没存上：编辑器还开着，填的都在，可以再存
    expect(screen.getByRole("region", { name: "新私聊" })).toBeInTheDocument()
    expect(handlers(editor).getByRole("radio", { name: "评审助手" })).toBeChecked()
    expect(editor.getByRole("textbox", { name: "要求" })).toHaveValue("先整理要点")
    expect(save(editor)).toBeEnabled()
    expect(screen.queryByRole("button", { name: cardName.direct })).not.toBeInTheDocument()
  })

  it("cancels without saving and reopens on the stored rule", async () => {
    const { put } = backend()
    const { user } = mount()

    const editor = await edit(user, "direct")
    await user.click(handlers(editor).getByRole("radio", { name: "评审助手" }))
    await user.type(editor.getByRole("textbox", { name: "要求" }), "不该留下")
    await user.click(editor.getByRole("button", { name: "取消" }))

    expect(screen.queryByRole("region", { name: "新私聊" })).not.toBeInTheDocument()
    expect((await findCard("direct")).textContent).toBe("新私聊新对话的 Stand · 收到新消息时 · 外发请求批准")
    expect(put).not.toHaveBeenCalled()
    expect(toast.success).not.toHaveBeenCalled()

    const reopened = await edit(user, "direct")
    expect(ownHandler(reopened)).toBeChecked()
    expect(reopened.getByRole("textbox", { name: "要求" })).toHaveValue("")
  })

  it("edits the two kinds side by side without mixing them up", async () => {
    const { put } = backend()
    const { user } = mount()

    const directEditor = await edit(user, "direct")
    const groupEditor = await edit(user, "group_mentions")
    // 两个编辑器的单选互不影响
    await user.click(handlers(directEditor).getByRole("radio", { name: "值班助手" }))
    expect(handlers(groupEditor).getByRole("radio", { name: "评审助手" })).toBeChecked()
    expect(handlers(groupEditor).getByRole("radio", { name: "值班助手" })).not.toBeChecked()
    await user.click(save(groupEditor))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(sent(put)).toEqual(["/api/cc-defaults/group_mentions", groupMentions])
    // 新私聊那份还在编辑，选的没丢
    await waitFor(() => expect(screen.queryByRole("region", { name: "新群聊" })).not.toBeInTheDocument())
    expect(handlers(directEditor).getByRole("radio", { name: "值班助手" })).toBeChecked()
  })
})

describe("ConversationDefaultsPage", () => {
  beforeEach(() => {
    // 路由每次导航后会调 window.scrollTo，jsdom 没实现
    vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  })

  it("puts the two default rules under the page title, next to the conversation sidebar", async () => {
    backend()
    const rootRoute = createRootRoute()
    const router = createRouter({
      routeTree: rootRoute.addChildren([createRoute({ getParentRoute: () => rootRoute, path: "/conversation-defaults", component: ConversationDefaultsPage })]),
      history: createMemoryHistory({ initialEntries: ["/conversation-defaults"] }),
    })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)

    const page = within(await screen.findByRole("region", { name: "新对话的默认规则" }))
    expect(page.getByRole("heading", { name: "新对话的默认规则", level: 1 })).toBeInTheDocument()
    expect(page.getByText("自动建立的对话交给谁、怎么处理；对话里单独改过的以对话为准。")).toBeInTheDocument()
    expect(await page.findByRole("button", { name: cardName.direct })).toBeInTheDocument()
    expect(page.getByRole("button", { name: cardName.group_mentions })).toBeInTheDocument()
    expect(screen.getByRole("navigation", { name: "对话侧栏" })).toBeInTheDocument()
  })
})
