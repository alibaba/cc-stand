import { beforeEach, expect, it, vi } from "vitest"
import { getDemoState } from "../../store"
import { demoFetch } from "../../transport"
import { roadmapDb, seedDb } from "./backend"
import type { ConversationRule, RuleClause } from "./conversation-rules"
import {
  receiveConversation, type BatchOp, type BatchPreview, type BatchResult, type NewConversation, type RuledConversation, type RulePreview, type StopResult,
} from "./conversation-rules-backend"
import { prepareBase } from "./scenario"

// 对话规则的 mock 后端：请求和页面走同一条路（demoFetch）。网址要在模块载入前就是路线图模式
vi.hoisted(() => window.history.replaceState(null, "", "/help/demo?player=delegate&tab=roadmap"))

beforeEach(() => {
  roadmapDb.setState(seedDb())
  prepareBase()
})

async function call<T>(method: string, path: string, body?: unknown) {
  const reply = await demoFetch(path, { method, ...(body === undefined ? {} : { body: JSON.stringify(body) }) })
  return { status: reply.status, data: await reply.json() as T }
}
const saveRules = (...rules: ConversationRule[]) => call<{ rules?: ConversationRule[]; error?: string }>("PUT", "/api/roadmap/conversation-rules", { rules })
const conversations = async () => (await call<RuledConversation[]>("GET", "/api/subscriptions")).data
const conversation = async (id: string) => (await conversations()).find(item => item.id === id)!
const skipped = async () => (await call<{ items: { name: string; reason: string; rule_name: string; missing: string[]; times: number }[] }>("GET", "/api/roadmap/conversation-rules/skipped")).data.items
const batch = (op: BatchOp, select: object) => call<BatchPreview & { error?: string }>("POST", "/api/roadmap/conversations/batch-preview", { op, select })
const apply = (op: BatchOp, items: { id: string; revision: number }[]) => call<{ items: BatchResult[] }>("POST", "/api/roadmap/conversations/batch-apply", { op, items })
const rounds = (subscriptionId: string) => getDemoState().inbox.filter(item => item.subscription_id === subscriptionId)

let sequence = 0
const arrive = (title: string | undefined, member_count: number | undefined, id = title ?? "untitled") => receiveConversation({
  conversation_id: id, kind: "group", title, member_count, message: { id: `arrive-${sequence += 1}`, sender: "周杨", text: "@林岚 帮忙看一下" },
} satisfies NewConversation)

const rule = (id: string, when: RuleClause, rest: Partial<ConversationRule>): ConversationRule => ({ id, name: id, enabled: true, when: { any: [when] }, ...rest })
const quiet = (rest: Partial<ConversationRule> = {}) => rule("大群只整理", { kinds: ["group"], member_count_gte: 200 }, { effects: { no_outbound: true }, ...rest })
const payment = rule("支付群先不处理", { kinds: ["group"], title_contains: ["支付"] }, { admission: { action: "create", template: { standId: "review", senderScope: "none" } } })
const tooBig = rule("大群不建立", { kinds: ["group"], member_count_gte: 200 }, { admission: { action: "skip" } })

it("reads back the saved rules, and refuses the whole list when one rule is wrong", async () => {
  expect((await saveRules(payment, quiet())).status).toBe(200)
  const saved = await call<{ rules: ConversationRule[] }>("GET", "/api/roadmap/conversation-rules")
  expect(saved.data.rules.map(({ id }) => id)).toEqual(["支付群先不处理", "大群只整理"])

  const wrong: [object, RegExp][] = [
    // 模板里写不进执行目标和代码目录
    [{ ...payment, admission: { action: "create", template: { workDir: "~/code" } } }, /不认识的字段：workDir/],
    [{ ...payment, admission: { action: "create", template: { executionTarget: "pi" } } }, /不认识的字段：executionTarget/],
    [{ ...payment, admission: { action: "create", template: { standId: "gone" } } }, /Stand 不存在/],
    [quiet({ when: { any: [{ member_count_gt: 200 } as RuleClause] } }), /不认识的条件：member_count_gt/],
    [quiet({ when: { any: [{}] } }), /至少要写一项/],
    [quiet({ when: { any: [{ title_contains: [] }] } }), /不能是空的/],
    [quiet({ when: { any: [{ member_count_gte: 200, member_count_lte: 50 }] } }), /下限不能大于上限/],
    [quiet({ effects: {} }), /约束至少要选一项/],
    [quiet({ effects: undefined }), /要选建不建立，或者加一项约束/],
    [quiet({ except_conversation_ids: ["nowhere"] }), /不存在的对话/],
    [{ ...payment, when: { any: [{ conversation_ids: ["sub-product"] }] } }, /管不到以后的新对话/],
    [tooBig, /不能重复/],
  ]
  for (const [bad, message] of wrong) {
    const refused = await saveRules(tooBig, bad as ConversationRule)
    expect(refused.status).toBe(400)
    expect(refused.data.error).toMatch(message)
  }
  expect((await call<{ rules: ConversationRule[] }>("GET", "/api/roadmap/conversation-rules")).data).toEqual(saved.data)
})

it("keeps the rest of the rules editable after a conversation or Stand one of them mentions is gone", async () => {
  const stale = quiet({ except_conversation_ids: ["sub-gone"] })
  const orphan = rule("交给没了的 Stand", { kinds: ["group"], title_contains: ["联调"] }, { admission: { action: "create", template: { standId: "gone" } } })
  roadmapDb.setState({ conversationRules: [stale, orphan] })
  expect((await saveRules(stale, { ...orphan, enabled: false }, payment)).status).toBe(200)
  expect((await saveRules(orphan, payment)).status).toBe(200)
  // 例外对话已经随那条规则删掉，再写进来就是写错了
  expect((await saveRules(stale, orphan, payment)).data.error).toMatch(/不存在的对话/)
})

it("previews hits, unknowns and exceptions apart, without saving", async () => {
  const big = arrive("全员大群", 312)!
  const small = arrive("设计走查小组", 5)!
  const unsure = arrive("供应商沟通群", undefined)!
  const preview = async (item: ConversationRule) => (await call<RulePreview>("POST", "/api/roadmap/conversation-rules/preview", { rule: item })).data

  const result = await preview(quiet({ except_conversation_ids: [unsure.id] }))
  expect(result.hit).toEqual([{ id: big.id, name: "全员大群", why: "群聊，200 人以上", excepted: false }])
  // 演示里原有的群也没查到人数
  expect(result.unknown).toEqual(expect.arrayContaining([
    { id: unsure.id, name: "供应商沟通群", missing: ["member_count"], excepted: true },
    { id: "sub-product", name: "产品共创群", missing: ["member_count"], excepted: false },
  ]))
  expect([...result.hit, ...result.unknown].map(({ id }) => id)).not.toContain(small.id)
  expect((await call<{ rules: unknown[] }>("GET", "/api/roadmap/conversation-rules")).data.rules).toEqual([])

  // 「我自己」不会被任何条件命中，也不算在已有对话里
  const everyone = await preview(rule("所有对话", { kinds: ["direct", "group"] }, { effects: { one_shot: true } }))
  expect(everyone.hit.map(({ id }) => id)).not.toContain("sub-direct")
  expect(everyone.hit).toHaveLength(everyone.existing)

  // 默认规则关着的那一类，写了「建立」的规则现在不生效
  expect((await preview(payment)).inactive).toEqual([])
  getDemoState().config.runtime.default_subscriptions!.group_mentions.enabled = false
  expect((await preview(payment)).inactive).toEqual(["group_mentions"])
  expect((await preview(tooBig)).inactive).toEqual([])
})

it("keeps processing in a no-outbound conversation: the Stand organises, nothing is drafted or sent", async () => {
  await saveRules(quiet())
  const big = arrive("全员大群", 312)!
  expect((await conversation(big.id)).rule_effects).toEqual({ no_outbound: true, one_shot: false, rule_ids: ["大群只整理"], unknown: [] })
  const [round] = rounds(big.id)
  expect(round).toMatchObject({ status: "ignored", decision: { action: "ignore", reasoning: "对话规则「大群只整理」不让这个对话外发，已整理这条消息的要点。" } })
  expect(round.action_plan).toBeUndefined()
  expect(roadmapDb.getState().standRounds[round.id].standIds).toEqual([`conversation-${big.id}`])
  // 约束不写进 CC：接管 CC 还是原来的样子
  expect(roadmapDb.getState().defaultDelegations[big.id]).toEqual({})
})

it("refuses to approve a draft once a rule forbids outbound, but lets the owner write", async () => {
  const big = arrive("全员大群", 312)!
  const draft = () => rounds(big.id)[0]
  expect(draft().status).toBe("draft")
  const approve = () => call<{ error?: string }>("POST", `/api/inbox/${draft().id}/approve`, { plan_id: draft().action_plan!.plan_id })

  await saveRules(quiet())
  const refused = await approve()
  expect(refused.status).toBe(409)
  expect(refused.data.error).toBe("对话规则「大群只整理」不让这个对话外发。可以忽略这份草稿，或到对话页自己发。")
  // 改过字再批准的仍然是 Stand 的草稿
  await call("POST", `/api/inbox/${draft().id}/action-plan/reply`, { action_id: draft().action_plan!.actions[0].action_id, content: "我改过的" })
  expect((await approve()).status).toBe(409)
  expect(draft()).toMatchObject({ status: "draft", reply_draft: "我改过的" })
  expect(draft().sent_at).toBeUndefined()

  expect((await call("POST", `/api/subscriptions/${big.id}/send`, { content: "我自己说一句" })).status).toBe(201)
  expect(getDemoState().messages[big.id].messages.at(-1)).toMatchObject({ content: "我自己说一句", is_self: true })
  expect(draft().status).toBe("draft")

  // 规则停用立即放开；之前拦下的不会自己发出去，要重新批准
  await saveRules(quiet({ enabled: false }))
  expect(draft().status).toBe("draft")
  expect((await approve()).status).toBe(200)
  expect(draft().status).toBe("sent")
})

it("treats an unknown member count as no-outbound but not as one-shot, and an exception lifts both", async () => {
  const unsure = arrive("供应商沟通群", undefined)!
  const both = { effects: { no_outbound: true, one_shot: true } }
  await saveRules(quiet(both))
  expect((await conversation(unsure.id)).rule_effects).toEqual({ no_outbound: true, one_shot: false, rule_ids: ["大群只整理"], unknown: ["member_count"] })
  expect((await conversation(unsure.id)).match_attrs).toEqual({ kind: "group", profile: "", title: "供应商沟通群" })
  await saveRules(quiet({ ...both, except_conversation_ids: [unsure.id] }))
  expect((await conversation(unsure.id)).rule_effects).toEqual({ no_outbound: false, one_shot: false, rule_ids: [], unknown: [] })
})

it("does not call it unknown when another rule already forbids outbound for sure", async () => {
  await saveRules(quiet())
  const group = arrive("供应商沟通群", undefined)!
  expect((await conversation(group.id)).rule_effects).toMatchObject({ no_outbound: true, unknown: ["member_count"] })
  const byName = rule("供应商群只整理", { title_contains: ["供应商"] }, { effects: { no_outbound: true } })
  await saveRules(quiet(), byName)
  expect((await conversation(group.id)).rule_effects).toMatchObject({ no_outbound: true, rule_ids: ["大群只整理", "供应商群只整理"], unknown: [] })
})

it("lists what was not created: ruled out and unknown are told apart, and an unknown is judged again next time", async () => {
  await saveRules(tooBig, payment)
  expect(arrive("全员大群", 312)).toBeUndefined()
  // 人数未知停在第一条，不往下看「支付」那条
  expect(arrive("支付供应商群", undefined, "cid-pay")).toBeUndefined()
  expect(arrive("支付供应商群", undefined, "cid-pay")).toBeUndefined()
  expect(await skipped()).toEqual([
    expect.objectContaining({ name: "支付供应商群", reason: "unknown", rule_name: "大群不建立", missing: ["member_count"], times: 2 }),
    expect.objectContaining({ name: "全员大群", reason: "skip", rule_name: "大群不建立", missing: [], times: 1 }),
  ])
  expect((await conversations()).map(({ name }) => name)).not.toContain("支付供应商群")
  // 记录里只有属性，没有消息内容
  expect(JSON.stringify(await skipped())).not.toContain("帮忙看一下")

  const known = arrive("支付供应商群", 18, "cid-pay")!
  expect((await conversation(known.id)).created_by_rule).toMatchObject({ id: "支付群先不处理" })
  expect((await skipped()).map(({ name }) => name)).toEqual(["全员大群"])

  // 手动添加不受阻拦，也不算「按规则建立」
  const added = (await call<RuledConversation>("POST", "/api/subscriptions", { name: "全员大群", source: { type: "group", target: "全员大群", conversation_id: "全员大群", profile: "" } })).data
  expect(added).toMatchObject({ execution_policy: "auto", match_attrs: { member_count: 312 } })
  expect(added.created_by_rule).toBeUndefined()
  expect(await skipped()).toEqual([])
})

it("creates by the template without waking the Stand, delegated execution off until the owner turns it on", async () => {
  await saveRules(payment)
  const created = arrive("支付对账群", 18)!
  expect(getDemoState().messages[created.id].messages).toHaveLength(1)
  expect(rounds(created.id)).toEqual([])
  expect(await conversation(created.id)).toMatchObject({ enabled: true, execution_policy: "disabled", created_by_rule: { name: "支付群先不处理" } })
  // 模板是完整的一份：默认规则以后怎么改都不影响它
  expect(roadmapDb.getState().defaultDelegations[created.id]).toMatchObject({ standId: "review", condition: "mention", senderScope: "none", sendPolicy: "approval" })

  await call("PUT", `/api/subscriptions/${created.id}`, { execution_policy: "auto" })
  expect((await conversation(created.id)).execution_policy).toBe("auto")

  // 没命中规则的照默认规则：处理，委托执行照旧开着
  const ordinary = arrive("设计走查小组", 5)!
  expect(rounds(ordinary.id)).toHaveLength(1)
  expect(await conversation(ordinary.id)).toMatchObject({ execution_policy: "auto" })
  expect((await conversation(ordinary.id)).created_by_rule).toBeUndefined()

  // 规则不扩大发现面：默认规则关着时看不到新群，也不进「未自动建立」
  getDemoState().config.runtime.default_subscriptions!.group_mentions.enabled = false
  expect(arrive("支付新群", 9)).toBeUndefined()
  expect(await skipped()).toEqual([])
})

it("sets up a conversation you add yourself by the matching template, but leaves delegated execution as it was", async () => {
  await saveRules(payment)
  const added = (await call<RuledConversation>("POST", "/api/subscriptions", { name: "支付网关群", source: { type: "group", target: "支付网关群", conversation_id: "cid-gateway", profile: "" } })).data
  expect(roadmapDb.getState().defaultDelegations[added.id]).toMatchObject({ standId: "review", senderScope: "none" })
  expect(added.execution_policy).toBe("auto")
  expect(added.created_by_rule).toBeUndefined()
})

it("previews a batch from a filter, then starts only what was previewed and unchanged since", async () => {
  // 没标题的群在有「支付」这条规则时不会自动建立，所以先建好
  const untitled = arrive(undefined, 18)!
  await saveRules(payment, quiet())
  const [first, second, third] = ["支付对账群", "支付网关群", "支付联调群"].map(name => arrive(name, 18)!)
  const large = arrive("支付全员群", 312)!
  const start: BatchOp = { kind: "start", scope: "others" }
  const preview = (await batch(start, { when: payment.when })).data
  const item = (id: string) => preview.items.find(entry => entry.id === id)!
  expect(preview.summary).toEqual({ will_change: 4, unchanged: 0, blocked: 0 })
  expect(item(first.id)).toMatchObject({ status: "will_change", change: { from: "先不处理", to: "有人 @ 我时" }, notes: ["委托执行仍然关着"] })
  // 处理和外发是两件事：开始处理后仍然不外发
  expect(item(large.id).notes).toContain("对话规则「大群只整理」不让这个对话外发：开始处理后只整理")
  expect(preview.unknown).toEqual([{ id: untitled.id, name: "没有标题的对话", missing: ["title"] }])
  expect(rounds(first.id)).toEqual([])

  // 预览之后被单独改过的不覆盖
  await call("PUT", `/api/roadmap/conversations/${second.id}/config`, { senderScope: "none", instruction: "先看账单" })
  const chosen = preview.items.filter(({ id }) => id !== large.id)
  const results = (await apply(start, [...chosen, { id: "gone", revision: 0 }])).data.items
  expect(Object.fromEntries(results.map(({ id, status }) => [id, status]))).toEqual({ [first.id]: "applied", [second.id]: "changed", [third.id]: "applied", gone: "not_found" })
  expect(roadmapDb.getState().defaultDelegations[second.id]).toEqual({ senderScope: "none", instruction: "先看账单" })
  expect((await conversation(first.id)).execution_policy).toBe("disabled")

  // 之前的消息不回头处理，新来的才处理
  expect(rounds(first.id)).toEqual([])
  arrive("支付对账群", 18)
  expect(rounds(first.id)).toHaveLength(1)
  expect((await apply(start, [(await batch(start, { ids: [first.id] })).data.items[0]])).data.items).toEqual([{ id: first.id, status: "unchanged" }])
})

it("holds and pauses in bulk, never touching the owner's own conversation, execution targets or directories", async () => {
  const held = (await batch({ kind: "hold" }, { ids: ["sub-product", "sub-direct"] })).data
  expect(held.items.map(({ id, status }) => [id, status])).toEqual([["sub-product", "will_change"], ["sub-direct", "blocked"]])
  expect(held.items[0].notes).toEqual(["有 1 件进行中的事项"])
  expect((await apply({ kind: "hold" }, held.items)).data.items.map(({ status }) => status)).toEqual(["applied", "invalid"])

  expect((await apply({ kind: "pause" }, [{ id: "sub-zhou", revision: 0 }])).data.items).toEqual([{ id: "sub-zhou", status: "applied" }])
  expect((await conversation("sub-zhou")).enabled).toBe(false)
  const paused = (await batch({ kind: "enable" }, { when: { any: [{ kinds: ["direct"] }] }, enabled: false })).data
  expect(paused.items).toEqual([expect.objectContaining({ id: "sub-zhou", notes: ["暂停期间命中触发条件的旧消息会被处理"] })])

  for (const op of [{ kind: "set_execution", target: "pi" }, { kind: "hold", work_dir: "~/code" }, { kind: "start" }, { kind: "start", scope: "none" }]) {
    expect((await batch(op as BatchOp, { ids: ["sub-product"] })).status).toBe(400)
  }
})

it("refuses a batch over the limit when previewing, not only when applying", async () => {
  const state = getDemoState()
  const many = Array.from({ length: 501 }, (_, index) => ({ ...state.subscriptions[0], id: `many-${index}` }))
  state.subscriptions = [...state.subscriptions, ...many]
  const ids = many.map(({ id }) => id)
  const refused = await batch({ kind: "pause" }, { ids })
  expect([refused.status, refused.data.error]).toEqual([400, "一次最多 500 个对话，请分批"])
  expect((await batch({ kind: "pause" }, { ids: ids.slice(1) })).data.items).toHaveLength(500)
})

it("stops background processes without interrupting work or clearing the context", async () => {
  const quietGroup = arrive("设计走查小组", 5)!
  const before = (await conversation(quietGroup.id)).session_id
  const stop = async (...ids: string[]) => (await call<{ items: StopResult[] }>("POST", "/api/roadmap/conversations/batch-stop", { ids })).data.items
  rounds(quietGroup.id)[0].status = "processing"
  expect(await stop(quietGroup.id)).toEqual([{ id: quietGroup.id, status: "busy" }])
  rounds(quietGroup.id)[0].status = "draft"
  expect(await stop(quietGroup.id, quietGroup.id, "gone")).toEqual([{ id: quietGroup.id, status: "stopped" }, { id: "gone", status: "not_found" }])
  expect(await stop(quietGroup.id)).toEqual([{ id: quietGroup.id, status: "idle" }])
  expect(before).toBeTruthy()
  expect((await conversation(quietGroup.id)).session_id).toBe(before)

  // 不常驻：处理完就没有进程可结束，上下文标识还在
  await saveRules(rule("小群不常驻", { member_count_lte: 10 }, { effects: { one_shot: true } }))
  arrive("设计走查小组", 5)
  expect(rounds(quietGroup.id)).toHaveLength(2)
  expect(rounds(quietGroup.id)[1].status).toBe("draft")
  expect(await stop(quietGroup.id)).toEqual([{ id: quietGroup.id, status: "idle" }])
  expect((await conversation(quietGroup.id)).session_id).toBe(before)
})
