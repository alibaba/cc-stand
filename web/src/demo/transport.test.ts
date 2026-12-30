import { afterEach, expect, it, vi } from "vitest"
import { todoEvent } from "./conceptEvents"
import { registrationScript, scenarios } from "./scenarios"
import { applyDemoScript } from "./store"
import { emitDemoSnapshot, fetchResponse, openEventStream } from "./transport"

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it("keeps uncovered requests and event subscriptions local", async () => {
  const fetch = vi.fn()
  const EventSource = vi.fn()
  vi.stubGlobal("fetch", fetch)
  vi.stubGlobal("EventSource", EventSource)
  const warn = vi.spyOn(console, "warn").mockImplementation(() => {})

  const stream = openEventStream("/api/events")
  const changed = vi.fn()
  stream.addEventListener("subscriptions_changed", changed)
  try {
    expect((await fetchResponse("/api/status")).ok).toBe(true)
    expect((await fetchResponse("/api/unknown", { method: "POST" })).status).toBe(404)
    expect(warn).toHaveBeenCalledWith("Demo 未覆盖：POST /api/unknown")
    emitDemoSnapshot()
    expect(changed).toHaveBeenCalledOnce()
    expect(fetch).not.toHaveBeenCalled()
    expect(EventSource).not.toHaveBeenCalled()
  } finally {
    stream.close()
  }
})

const get = async (path: string) => (await fetchResponse(path)).json()
const send = (method: string, path: string, body?: unknown, headers?: HeadersInit) =>
  fetchResponse(path, { method, body: body === undefined ? undefined : JSON.stringify(body), headers })

it("answers the Stand, CC and knowledge requests from local state", async () => {
  // 每个对话自带一个还没起名的 Stand 和一条接管 CC；「我自己」交给全局 Stand。
  expect((await get("/api/stands")).stands).toMatchObject([
    { id: "root", path: "", parent_id: "", cc_count: 1 },
    { id: "stand-sub-product", path: "conversations/产品共创群", parent_id: "root", conversation_id: "sub-product", placeholder: true, cc_count: 1, description: "负责处理「产品共创群」这个对话。" },
    { id: "stand-sub-direct", conversation_id: "sub-direct", placeholder: true, cc_count: 0 },
  ])
  expect((await get("/api/cc?source_kind=conversation&source_ref=sub-product&takeover=true")).cc).toMatchObject([
    { id: "cc-sub-product", stand_id: "stand-sub-product", takeover: true, created_by: "system", when: { trigger_scope: "all" } },
  ])
  expect((await get("/api/cc?source_kind=timer&source_ref=sub-product")).cc).toEqual([])
  expect((await get("/api/cc?source_ref=sub-direct")).cc).toMatchObject([{ stand_id: "root", when: { trigger_scope: "all" }, boundary: { send_policy: "auto" } }])
  expect((await get("/api/inbox")).every((item: { stand_id?: string; cc_id?: string }) => item.stand_id === "stand-sub-product" && item.cc_id === "cc-sub-product")).toBe(true)
  expect(await get("/api/plugins")).toEqual({ plugins: [] })
  // 根目录不列保留的 conversations。
  expect((await get("/api/tree?path=")).entries).toEqual(["AGENTS.md", "MEMORY.md", "USER.md"].map((name) => ({ kind: "file", name, path: name })))
  expect((await fetchResponse("/api/tree?path=memory")).status).toBe(404)

  const guide = await get("/api/tree/file?path=AGENTS.md")
  expect((await send("PUT", "/api/tree/file?path=AGENTS.md", { content: "# 新指南" }, { "If-Match": '"stale"' })).status).toBe(409)
  expect((await send("PUT", "/api/tree/file?path=AGENTS.md", { content: "# 新指南\n\n先核对再回复。" }, { "If-Match": guide.etag })).ok).toBe(true)
  expect((await get("/api/tree/recent?limit=1")).files).toMatchObject([{ path: "AGENTS.md" }])
  expect((await get("/api/tree/recent")).files.some((file: { path: string }) => file.path.startsWith("conversations/"))).toBe(false)

  const stand = await (await send("POST", "/api/tree/nodes", { parent: "", name: "评审", kind: "stand" })).json()
  await send("PUT", "/api/cc/cc_demo", { stand_id: stand.id, folder: "评审", state: "active", source: { kind: "conversation", ref: "sub-product" } })
  expect((await get("/api/cc?stand_id=" + stand.id)).cc).toMatchObject([{ id: "cc_demo" }])
  expect((await get("/api/stands")).stands).toMatchObject([
    { id: "root", description: "先核对再回复。" },
    { id: "stand-sub-product" }, { id: "stand-sub-direct" },
    { id: stand.id, name: "评审", path: "评审", parent_id: "root", cc_count: 1 },
  ])
  expect((await send("DELETE", "/api/cc/cc_demo")).ok).toBe(true)
  expect((await get("/api/cc?stand_id=" + stand.id)).cc).toEqual([])
})

it("keeps exactly one takeover CC per conversation", async () => {
  const takeover = async () => (await get("/api/cc?source_ref=sub-product&takeover=true")).cc
  const [rule] = await takeover()
  // 再建一条接管 CC 是 409；用原来的 id 整体替换才是换人处理。
  expect((await send("PUT", "/api/cc/cc_other", { ...rule, id: "cc_other" })).status).toBe(409)
  expect((await send("PUT", `/api/cc/${rule.id}`, { ...rule, stand_id: "root" })).ok).toBe(true)
  expect(await takeover()).toMatchObject([{ id: rule.id, stand_id: "root" }])
  // 删掉接管 CC，对话立刻得到一条新的，交回它自己的 Stand，照新群聊的默认规则。
  expect((await send("DELETE", `/api/cc/${rule.id}`)).ok).toBe(true)
  const [next] = await takeover()
  expect(next).toMatchObject({ stand_id: "stand-sub-product", takeover: true, created_by: "system", when: { trigger_scope: "others", trigger_keywords: ["{me}"] } })
  expect(next.id).not.toBe(rule.id)
  expect((await send("DELETE", "/api/cc/cc_missing")).status).toBe(404)
})

it("names a conversation's own Stand and saves the default rules", async () => {
  // 起名：目录从 conversations/ 移到根目录下，id 和所属对话不变。
  const named = await (await send("PATCH", "/api/stands/stand-sub-product", { name: "评审对接", character: "coding" })).json()
  expect(named).toEqual({ id: "stand-sub-product", name: "评审对接", path: "评审对接", parent_id: "root", conversation_id: "sub-product", character: "coding" })
  expect((await get("/api/tree/file?path=" + encodeURIComponent("评审对接/AGENTS.md"))).content).toContain("产品共创群")
  expect((await send("PATCH", "/api/stands/root", { name: "别的" })).status).toBe(400)

  const defaults = await get("/api/cc-defaults")
  expect(defaults.direct).toEqual({ enabled: true, stand_id: "", when: { trigger_scope: "others" }, prompt: "直接回答。", boundary: { allowed_actions: null, send_policy: "approval" } })
  expect((await get("/api/config")).runtime.default_subscriptions).toEqual(defaults)
  const saved = await (await send("PUT", "/api/cc-defaults/group_mentions", { enabled: false, stand_id: "root", when: {}, prompt: " 先给结论 ", boundary: null })).json()
  expect(saved).toEqual({ enabled: false, stand_id: "root", when: { trigger_scope: "others", trigger_keywords: ["{me}"] }, prompt: "先给结论", boundary: { allowed_actions: null, send_policy: "" } })
  expect((await get("/api/config")).runtime.default_subscriptions.group_mentions).toEqual(saved)
  expect((await send("PUT", "/api/cc-defaults/direct", { enabled: true, stand_id: "stand-missing" })).status).toBe(400)
})

it("keeps Stand chat rounds out of the conversations", async () => {
  const chat = await get("/api/stands/root/chat")
  expect(chat).toMatchObject({ session_id: expect.stringMatching(/^chat_/), items: [] })
  const round = await (await send("POST", "/api/stands/root/chat", { content: "今天有什么要我处理的？" })).json()
  // 说的话在 instructions 里，答复只在控制台显示；轮次记着所属会话，产品据此把它从对话时间线和动态里滤掉。
  expect(round).toMatchObject({
    stand_id: "root", chat_session: chat.session_id, console_origin: true, status: "pending_reply", subscription_id: "standchat_root",
    instructions: [{ content: "今天有什么要我处理的？" }], messages: [],
  })
  expect(round.reply_draft).toBeTruthy()
  expect((await get("/api/stands/root/chat")).items).toMatchObject([{ id: round.id }])
  expect((await get("/api/inbox")).filter((item: { chat_session?: string }) => item.chat_session)).toHaveLength(1)
  expect((await get("/api/subscriptions/sub-direct/messages")).pending).toEqual([])
  // Stand 对话是独立范围，不是钉钉对话，没有消息接口。
  expect((await fetchResponse("/api/subscriptions/standchat_root/messages")).status).toBe(404)
  // 开新对话：换一个会话，之前的轮次不再出现。
  const next = await (await send("POST", "/api/stands/root/chat/new")).json()
  expect(next.session_id).not.toBe(chat.session_id)
  expect(await get("/api/stands/root/chat")).toEqual({ ...next, items: [] })
  expect((await fetchResponse("/api/stands/stand-missing/chat")).status).toBe(404)
})

it("talks to a Stand even without a self conversation", async () => {
  // 「我自己」对话整份写回时去掉 owner_name，模拟没有它的状态；说完再还原。
  const self = await get("/api/subscriptions/sub-direct")
  expect((await send("PUT", "/api/subscriptions/sub-direct", { ...self, owner_name: undefined })).ok).toBe(true)
  const round = await (await send("POST", "/api/stands/root/chat", { content: "没有「我自己」也能说话" })).json()
  expect(round).toMatchObject({ stand_id: "root", subscription_id: "standchat_root", status: "pending_reply" })
  expect(round.reply_draft).toBeTruthy()
  expect((await send("PUT", "/api/subscriptions/sub-direct", self)).ok).toBe(true)
})

it("keeps activity and conversation controls local and leaves running rounds alone", async () => {
  const outside = vi.fn()
  vi.stubGlobal("fetch", outside)
  const post = async (path: string, body: object = {}) => (await send("POST", path, body)).json()
  expect(await post("/api/poll-once")).toEqual({ new_messages: 0 })
  expect(await post("/api/subscriptions/sub-product/messages/sync")).toMatchObject({ new_messages: 0 })
  expect(await post("/api/subscriptions/sub-product/init-memory", { async: true })).toMatchObject({ status: "started" })
  const result = await post("/api/inbox/batch-dismiss", { ids: ["round-review", "round-review", "round-dependencies"] })
  expect(result).toMatchObject({ dismissed: 1, results: [{ id: "round-review", ok: true }, { id: "round-dependencies", ok: false }] })
  expect((await get("/api/inbox/round-review")).status).toBe("ignored")
  expect((await get("/api/inbox/round-dependencies")).status).toBe("processing")
  expect(outside).not.toHaveBeenCalled()
})

it("no longer answers the endpoints of deleted pages and controls", async () => {
  const warn = vi.spyOn(console, "warn").mockImplementation(() => {})
  for (const path of ["/api/usage", "/api/session-shortcuts", "/api/subscriptions/sub-product/agents-md", "/api/subscriptions/sub-product/dreams"]) {
    expect((await fetchResponse(path)).status).toBe(404)
  }
  for (const path of ["/api/prompt-preview", "/api/subscriptions/sub-product/dismiss-all"]) {
    expect((await send("POST", path, {})).status).toBe(404)
  }
  expect((await send("DELETE", "/api/subscriptions/sub-product")).status).toBe(404)
  expect(warn).toHaveBeenCalledTimes(7)
})

it.each([
  ["registration", 0, ["reply"]],
  ["agent-handoff", 1, ["reply"]],
  ["personal-todo", 1, ["todo_create", "reply"]],
] as const)("手动交给 Stand 时沿用 %s 的拟稿步骤，只记录实际交代", async (id, step, actions) => {
  const script = scenarios.find(scene => scene.id === id)!
  const state = applyDemoScript(script, step)
  const path = "/api/subscriptions/sub-" + id
  const initial = structuredClone(state.messages["sub-" + id].messages)
  const content = "细节先留在这里，给我看过再发。"
  const result = await (await send("POST", path + "/agent", { content })).json()
  expect(state.inbox).toHaveLength(1)
  expect(result).toMatchObject({ status: "draft", instructions: [{ content, owner_authored: true }] })
  expect(state.inbox[0].action_plan?.actions.map(action => action.type)).toEqual(actions)
  expect((await get(path + "/messages")).messages).toEqual(initial)
  expect(state.todoDemo?.tasks ?? []).toEqual([])
})

it("单独交代和追加要求都不生成普通消息或直发气泡", async () => {
  const state = applyDemoScript(scenarios.find(scene => scene.id === "agent-handoff")!, 6)
  const post = (content: string) => send("POST", "/api/subscriptions/sub-agent-handoff/agent", { content })
  const before = structuredClone(state.messages["sub-agent-handoff"].messages)
  const first = await (await post("先留在草稿")).json()
  const next = await (await post("补充交稿日期")).json()
  expect(next).toMatchObject({
    id: first.id, message: { id: "", content: "" }, messages: [], triggered_message_ids: [],
    instructions: [{ content: "先留在草稿" }, { content: "补充交稿日期" }],
  })
  expect(state.inbox).toHaveLength(2)
  expect(state.messages["sub-agent-handoff"].messages).toEqual(before)
})

it("手动直发只回显一次，跳过本对话排队中的自动回复", async () => {
  const state = applyDemoScript(scenarios.find(scene => scene.id === "agent-handoff")!, 8)
  const pending = state.inbox.at(-1)!
  const other = { ...pending, id: "other", subscription_id: "sub-direct" }
  const privateTurn = { ...pending, id: "instruction", console_origin: true }
  state.inbox.push(other, privateTurn)
  const path = "/api/subscriptions/sub-agent-handoff"
  const history = state.messages["sub-agent-handoff"].messages
  const count = history.length
  const content = "收到，周五见。"
  const result = await (await send("POST", path + "/send", { content })).json()
  expect(result).toMatchObject({
    direct: true, status: "sent", reply_draft: content, triggered_message_ids: [],
    message: { content, is_self: true, conversation_id: "cid-sub-agent-handoff" },
  })
  expect(result.action_plan).toBeUndefined()
  expect(state.inbox.filter(entry => entry.direct)).toHaveLength(1)
  expect(history).toHaveLength(count + 1)
  expect(history.at(-1)).toEqual(result.message)
  expect(pending.status).toBe("ignored")
  expect(other.status).toBe("queued")
  expect(privateTurn.status).toBe("queued")
})

it.each(["retry", "reconcile"])("演示里的 %s 只处理状态匹配的发送记录", async action => {
  const step = registrationScript.steps.findIndex(frame => frame.focus === "send")
  const item = applyDemoScript(registrationScript, step).inbox.at(-1)!
  const attempt = item.action_attempts![0]
  item.status = "failed"
  attempt.status = "failed"
  attempt.delivery_uncertain = action === "reconcile"
  const path = `/api/inbox/${item.id}/action-plan/`
  const wrongAction = action === "retry" ? "reconcile" : "retry"
  expect((await send("POST", path + wrongAction)).status).toBe(409)
  expect((await send("POST", path + action)).ok).toBe(true)
  expect(item.status).toBe("sent")
  expect(attempt.delivery_uncertain).toBe(false)
})

const personalTodo = scenarios.find(script => script.id === "personal-todo")!
const tasksURL = "/api/plugins/todos"

it.each([
  { script: todoEvent, focus: "todoPlan" },
  { script: personalTodo, focus: "todoCreate" },
])("$script.id 仅在批准后写入待办，手动勾选更新原记录", async ({ script, focus }) => {
  const step = script.steps.findIndex(frame => frame.focus === focus)
  const draft = () => applyDemoScript(script, step).inbox.at(-1)!
  const ignored = draft()
  expect((await send("POST", `/api/inbox/${ignored.id}/ignore`)).ok).toBe(true)
  expect((await get(tasksURL)).tasks).toEqual([])

  const approved = draft()
  expect((await send("POST", `/api/inbox/${approved.id}/approve`)).ok).toBe(true)
  const id = approved.action_attempts![0].resource_id
  expect(id).toBeTruthy()
  const task = { id, title: approved.action_plan!.actions[0].title, done: false }
  expect((await get(tasksURL)).tasks).toMatchObject([task])
  expect((await send("POST", `${tasksURL}/${id}/done`, { done: true })).ok).toBe(true)
  expect((await get(tasksURL)).tasks).toMatchObject([{ ...task, done: true }])
  expect((await get(tasksURL + "?done=false")).tasks).toEqual([])
})

it.each(["ignore", "approve"])("一人群确认完成待办（%s）只影响原任务", async action => {
  const step = personalTodo.steps.findIndex(frame => frame.focus === "todoDone")
  const turn = applyDemoScript(personalTodo, step).inbox.at(-1)!
  const [task] = (await get(tasksURL)).tasks
  expect(task).toMatchObject({ id: turn.action_plan!.actions[0].target!.task_id, done: false })
  expect((await send("POST", `/api/inbox/${turn.id}/${action}`)).ok).toBe(true)
  expect((await get(tasksURL)).tasks).toEqual([{ ...task, done: action === "approve" }])
})
