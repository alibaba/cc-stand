import type { Subscription } from "@/types/api"
import { createSubscription, demoMessage, demoSelf } from "../../data"
import { getDemoState } from "../../store"
import {
  conversationEffects, ensureConversationStand, isSelfConversation, matchAttrsOf, outboundBlock, processMessage, roadmapDb, saveTakeover, takeoverOf,
  templateKindOf, type SkippedConversation,
} from "./backend"
import {
  admit, clauseLabel, matchWhen, ruleKinds, rulesError, whenError,
  type ConversationRule, type MatchAttrs, type MissingAttr, type RuleEffects, type RuleTemplate, type RuleWhen,
} from "./conversation-rules"
import { conversationTriggerLabel, delegationActions, senderScopeLabels, templateRuleDefaults, type SenderScope, type TemplateKind } from "./stands"

// 对话规则三层的 mock 接口：规则读写与预览、新对话准入、已有对话的批量操作。
// 只用来播剧本，不是正式接口；正式产品的路径、并发保护和权限随各自的实现定，见开发拆分「对话规则」。

const db = () => roadmapDb.getState()
const conversations = () => getDemoState().subscriptions
const nowIso = () => new Date().toISOString()

// ── 对话上的只读标记 ─────────────────────────────────────

/** 对话列表里带的只读字段：受哪些规则约束、判定用的属性、照哪条规则建立 */
export type RuledConversation = Subscription & { rule_effects?: RuleEffects; match_attrs?: MatchAttrs; created_by_rule?: { id: string; name: string; at: string } }

export function withRuleInfo(subscription: Subscription): RuledConversation {
  return { ...subscription, rule_effects: conversationEffects(subscription), match_attrs: matchAttrsOf(subscription), created_by_rule: db().createdByRule[subscription.id] }
}

// ── 规则与预览 ───────────────────────────────────────────

type Named = { id: string; name: string }
export type RulePreview = {
  /** 命中的已有对话；why 是命中的那组条件，excepted 是在例外名单里 */
  hit: (Named & { why: string; excepted: boolean })[]
  /** 属性未知、判不了的已有对话 */
  unknown: (Named & { missing: MissingAttr[]; excepted: boolean })[]
  /** 已有对话的总数：准入只管以后的新对话，它们都不受影响 */
  existing: number
  /** 规则写了「建立」，但这几类的默认规则关着，现在看不到新对话，规则不会生效 */
  inactive: TemplateKind[]
}

const candidates = () => conversations().filter(subscription => !isSelfConversation(subscription))

/** 用和规则同一个判定挑已有对话 */
function select(when: RuleWhen) {
  const matched = candidates().map(subscription => ({ subscription, ...matchWhen(when, matchAttrsOf(subscription), subscription.id) }))
  return { hit: matched.filter(({ result }) => result === "hit"), unknown: matched.filter(({ result }) => result === "unknown") }
}

const discovers = (kind: TemplateKind) => getDemoState().config.runtime.default_subscriptions?.[kind]?.enabled ?? false

function previewRule(rule: ConversationRule): RulePreview {
  const { hit, unknown } = select(rule.when)
  const excepted = (id: string) => rule.except_conversation_ids?.includes(id) ?? false
  return {
    hit: hit.map(({ subscription: { id, name }, clause }) => ({ id, name, why: clauseLabel(clause!), excepted: excepted(id) })),
    unknown: unknown.map(({ subscription: { id, name }, missing }) => ({ id, name, missing, excepted: excepted(id) })),
    existing: candidates().length,
    inactive: rule.admission?.action !== "create" ? [] : ruleKinds(rule.when).map(kind => kind === "group" ? "group_mentions" as const : "direct" as const).filter(kind => !discovers(kind)),
  }
}

// ── 新对话准入 ───────────────────────────────────────────

/** 发现的新对话：新私聊，或者群里有人 @ 我。平台没给标题、查不到人数时不填 */
export type NewConversation = Omit<MatchAttrs, "profile"> & {
  conversation_id: string
  profile?: string
  /** minutes：几分钟前到的，不填就是刚到 */
  message: { id: string; sender: string; text: string; minutes?: number }
}

/** 模板变成接管 CC：每一项都写死，默认规则以后怎么改都不影响它 */
function applyTemplate(subscription: Subscription, template: RuleTemplate) {
  const factory = templateRuleDefaults[templateKindOf(subscription)]
  saveTakeover(subscription.id, {
    standId: template.standId ?? ensureConversationStand(subscription.id).id,
    condition: template.condition ?? factory.condition, keywords: template.keywords ?? [], senderScope: template.senderScope ?? "others",
    reaction: template.reaction, instruction: template.instruction, enabled: true,
    allowedActions: template.allowedActions ?? delegationActions.map(({ value }) => value), sendPolicy: template.sendPolicy ?? "approval",
  })
}

function forgetSkipped(conversationId: string) {
  roadmapDb.setState(({ skippedConversations }) => ({ skippedConversations: skippedConversations.filter(({ conversation_id }) => conversation_id !== conversationId) }))
}

function keepAttrs(id: string, { title, member_count }: Pick<MatchAttrs, "title" | "member_count">) {
  roadmapDb.setState(({ matchAttrs }) => ({ matchAttrs: { ...matchAttrs, [id]: { title, member_count } } }))
}

/** 建好一个对话：放进列表，按默认规则处理，还没有后台进程 */
export function addConversation({ conversation_id, kind, title, member_count, profile = "" }: Omit<NewConversation, "message">): Subscription {
  const state = getDemoState()
  const name = title ?? "没有标题的对话"
  const created = createSubscription(`sub-${conversation_id}`, name)
  created.source = { type: kind === "group" ? "group" : "user", target: name, conversation_id, profile }
  state.subscriptions = [created, ...state.subscriptions]
  state.config.subscriptions = state.subscriptions
  state.messages[created.id] = { messages: [], pending: [], has_more: false }
  keepAttrs(created.id, { title, member_count })
  saveTakeover(created.id, {})
  // 还没处理过消息，没有后台进程
  roadmapDb.setState(({ processClosed }) => ({ processClosed: { ...processClosed, [created.id]: true } }))
  return created
}

/** 一个新对话被发现：按规则判定建不建立；建立了的，引发建立的那条消息也守新 CC 的触发器。返回建好的对话 */
export function receiveConversation({ conversation_id, kind, title, member_count, profile = "", message }: NewConversation): Subscription | undefined {
  const state = getDemoState()
  let subscription = conversations().find(({ source }) => source.conversation_id === conversation_id)
  if (!subscription) {
    // 规则不扩大发现面：默认规则关着的那一类，现在看不到新对话
    if (!discovers(kind === "group" ? "group_mentions" : "direct")) return undefined
    const attrs: MatchAttrs = { kind, title, member_count, profile }
    const name = title ?? "没有标题的对话"
    const verdict = admit(db().conversationRules, attrs)
    if (verdict.action === "skip" || verdict.action === "unknown") {
      const { action: reason, rule, missing } = verdict
      const seen = db().skippedConversations.find(item => item.conversation_id === conversation_id)
      const entry: SkippedConversation = { ...attrs, conversation_id, name, reason, rule_id: rule.id, rule_name: rule.name, missing,
        first_seen_at: seen?.first_seen_at ?? nowIso(), last_seen_at: nowIso(), times: (seen?.times ?? 0) + 1 }
      forgetSkipped(conversation_id)
      roadmapDb.setState(({ skippedConversations }) => ({ skippedConversations: [entry, ...skippedConversations] }))
      return undefined
    }
    const created = addConversation({ conversation_id, kind, title, member_count, profile })
    subscription = created
    forgetSkipped(conversation_id)
    if (verdict.action === "create") {
      const { rule } = verdict
      applyTemplate(created, (rule.admission?.action === "create" && rule.admission.template) || {})
      // 照规则建立的不能委托执行，要用由本人在这个对话上打开；规则里写不出「建立并允许委托执行」
      created.execution_policy = "disabled"
      roadmapDb.setState(({ createdByRule }) => ({ createdByRule: { ...createdByRule, [created.id]: { id: rule.id, name: rule.name, at: nowIso() } } }))
    }
  }
  keepAttrs(subscription.id, { title, member_count })
  const arrived = { ...demoMessage(message.id, message.sender, message.text, message.minutes), conversation_id }
  state.messages[subscription.id].messages.push(arrived)
  processMessage(subscription.id, arrived)
  return subscription
}

/** 手动添加不受准入阻拦：命中「建立」就用那条规则的模板，其余照默认规则；委托执行不变 */
export function adoptConversation(subscription: Subscription) {
  const conversationId = subscription.source.conversation_id ?? ""
  const skipped = db().skippedConversations.find(({ conversation_id }) => conversation_id === conversationId)
  if (skipped) keepAttrs(subscription.id, skipped)
  forgetSkipped(conversationId)
  const verdict = admit(db().conversationRules, matchAttrsOf(subscription))
  if (verdict.action === "create" && verdict.rule.admission?.action === "create") applyTemplate(subscription, verdict.rule.admission.template ?? {})
}

// ── 已有对话的批量操作 ───────────────────────────────────

/** 一次只做一种修改。开始处理只改「谁发的才触发」，什么消息触发照旧 */
export type BatchOp = { kind: "pause" | "enable" | "hold" } | { kind: "start"; scope: Exclude<SenderScope, "none"> }
export type BatchSelect = { ids: string[] } | { when: RuleWhen; enabled?: boolean; stand_id?: string }
export type BatchPreviewItem = Named & { revision: number; status: "will_change" | "unchanged" | "blocked"; change: { from: string; to: string }; notes: string[] }
export type BatchPreview = { items: BatchPreviewItem[]; unknown: (Named & { missing: MissingAttr[] })[]; summary: Record<BatchPreviewItem["status"], number> }
export type BatchResult = { id: string; status: "applied" | "unchanged" | "changed" | "not_found" | "invalid" }
export type StopResult = { id: string; status: "stopped" | "idle" | "busy" | "not_found" }

const batchLimit = 500
const tooMany = `一次最多 ${batchLimit} 个对话，请分批`
const batchKinds = ["pause", "enable", "hold", "start"]
const revisionOf = (id: string) => db().ccRevisions[id] ?? 0

/** 这种修改会把一个对话从什么变成什么，有什么要提醒的 */
function planChange(subscription: Subscription, op: BatchOp): { from: string; to: string; notes: (string | false | 0 | undefined)[] } {
  const own = takeoverOf(subscription)
  const missions = getDemoState().missions.filter(({ participants, archived_at }) => !archived_at && participants.includes(subscription.id)).length
  const paused = subscription.enabled === false
  const trigger = (senderScope: SenderScope) => senderScope === "none" ? "先不处理" : conversationTriggerLabel({ ...own, senderScope })
  const from = op.kind === "pause" || op.kind === "enable" ? (paused ? "已暂停" : "已启用") : trigger(own.senderScope)
  switch (op.kind) {
    case "pause": return { from, to: "已暂停", notes: [missions && `有 ${missions} 件进行中的事项，暂停期间收不到群里的回答`] }
    case "enable": return { from, to: "已启用", notes: ["暂停期间命中触发条件的旧消息会被处理"] }
    case "hold": {
      const stacked = (db().conversationTriggers[subscription.id] ?? []).filter(({ enabled }) => enabled).length
      return { from, to: "先不处理", notes: [stacked && `仍有 ${stacked} 条 CC 在处理`, missions && `有 ${missions} 件进行中的事项`] }
    }
    case "start": {
      const blocked = outboundBlock(subscription.id)
      // 已经在处理的不动；只有「先不处理」的才换成这次选的范围
      return { from, to: own.senderScope === "none" ? trigger(op.scope) : from, notes: [
        !own.enabled && "本对话的 Stand 已停用，要到 CC 里启用才会处理",
        paused && "对话已暂停，启用之后才会处理",
        blocked && `${blocked}：开始处理后只整理`,
        subscription.execution_policy === "disabled" && "委托执行仍然关着",
      ] }
    }
  }
}

function planBatch(subscription: Subscription, op: BatchOp): BatchPreviewItem {
  const { from, to, notes } = planChange(subscription, op)
  const base = { id: subscription.id, name: subscription.name, revision: revisionOf(subscription.id), change: { from, to } }
  if (isSelfConversation(subscription)) return { ...base, status: "blocked", notes: ["这是你给 Stand 下指令的对话，只能单独改"] }
  if (from === to) return { ...base, status: "unchanged", notes: [] }
  return { ...base, status: "will_change", notes: notes.filter(note => typeof note === "string") }
}

function previewBatch(selection: BatchSelect, op: BatchOp): BatchPreview {
  const picked = "ids" in selection
    ? { hit: conversations().filter(({ id }) => selection.ids.includes(id)), unknown: [] }
    : (({ hit, unknown }) => {
      // 列表自己的过滤只用来缩小范围，不是规则条件
      const listed = ({ subscription }: { subscription: Subscription }) => (selection.enabled === undefined || (subscription.enabled !== false) === selection.enabled)
        && (selection.stand_id === undefined || takeoverOf(subscription).standId === selection.stand_id)
      return { hit: hit.filter(listed).map(({ subscription }) => subscription), unknown: unknown.filter(listed) }
    })(select(selection.when))
  const items = picked.hit.map(subscription => planBatch(subscription, op))
  const count = (status: BatchPreviewItem["status"]) => items.filter(item => item.status === status).length
  return {
    items, unknown: picked.unknown.map(({ subscription: { id, name }, missing }) => ({ id, name, missing })),
    summary: { will_change: count("will_change"), unchanged: count("unchanged"), blocked: count("blocked") },
  }
}

/** 逐个写入，各自独立：一个写不进不影响别的 */
function applyBatch(op: BatchOp, items: { id: string; revision: number }[]): BatchResult[] {
  return items.map(({ id, revision }) => {
    const subscription = conversations().find(item => item.id === id)
    if (!subscription) return { id, status: "not_found" }
    const { status } = planBatch(subscription, op)
    if (status === "blocked") return { id, status: "invalid" }
    const toggles = op.kind === "pause" || op.kind === "enable"
    // 预览之后被别人改过的不覆盖；暂停、启用只写一个开关，没有版本
    if (!toggles && revision !== revisionOf(id)) return { id, status: "changed" }
    if (status === "unchanged") return { id, status }
    if (toggles) subscription.enabled = op.kind === "enable"
    else saveTakeover(id, { ...db().defaultDelegations[id], senderScope: op.kind === "start" ? op.scope : "none" })
    return { id, status: "applied" }
  })
}

/** 剧本替你点「开始处理」：先预览，再应用预览给出的那份 */
export function startConversations(ids: string[], scope: Exclude<SenderScope, "none">) {
  const op: BatchOp = { kind: "start", scope }
  return applyBatch(op, previewBatch({ ids }, op).items)
}

/** 结束后台进程：正在处理的不打断；上下文标识留着，下一条消息来时接着原来的上下文 */
function stopProcesses(ids: string[]): StopResult[] {
  return ids.map(id => {
    if (!conversations().some(item => item.id === id)) return { id, status: "not_found" }
    if (getDemoState().inbox.some(item => item.subscription_id === id && ["queued", "processing"].includes(item.status))) return { id, status: "busy" }
    if (db().processClosed[id]) return { id, status: "idle" }
    roadmapDb.setState(({ processClosed }) => ({ processClosed: { ...processClosed, [id]: true } }))
    return { id, status: "stopped" }
  })
}

// ── 接口 ────────────────────────────────────────────────

type Reply = { status?: number; data: unknown }
const refuse = (error: string): Reply => ({ status: 400, data: { error } })

function opError(op: BatchOp | undefined) {
  if (!op || !batchKinds.includes(op.kind)) return "不支持的批量操作"
  if (Object.keys(op).some(key => key !== "kind" && !(op.kind === "start" && key === "scope"))) return "批量操作里有不认识的字段"
  if (op.kind === "start" && (op.scope as SenderScope === "none" || !(op.scope in senderScopeLabels))) return "开始处理要选谁发的消息"
}

/** 对话规则的 mock 接口；不是这组路径时返回 undefined */
export function handleConversationRuleRequest(method: string, pathname: string, body: Record<string, unknown>): Reply | undefined {
  const path = pathname.startsWith("/api/roadmap/") ? pathname.slice("/api/roadmap".length) : ""

  if (path === "/conversation-rules" && method === "GET") return { data: { rules: db().conversationRules } }
  // 已经存着的规则里引用的对话和 Stand 可能后来没了：不算写错，不然一条失效，整份都改不了
  const known = () => ({
    conversations: [...conversations().map(({ id }) => id), ...db().conversationRules.flatMap(rule => rule.except_conversation_ids ?? [])],
    stands: [...db().stands.map(({ id }) => id), ...db().conversationRules.flatMap(({ admission }) => (admission?.action === "create" && admission.template?.standId) || [])],
  })
  if (path === "/conversation-rules" && method === "PUT") {
    const rules = body.rules as ConversationRule[]
    const error = rulesError(rules, known())
    if (error) return refuse(error)
    roadmapDb.setState({ conversationRules: rules })
    return { data: { rules } }
  }
  if (path === "/conversation-rules/preview" && method === "POST") {
    const rule = body.rule as ConversationRule
    const error = rulesError([rule], known())
    return error ? refuse(error) : { data: previewRule(rule) }
  }
  if (path === "/conversation-rules/skipped" && method === "GET") return { data: { items: db().skippedConversations } }

  if (method !== "POST" || !path.startsWith("/conversations/batch-")) return undefined
  const op = body.op as BatchOp
  if (path === "/conversations/batch-preview") {
    const selection = body.select as BatchSelect
    const error = opError(op) ?? ("ids" in selection ? undefined : whenError(selection.when))
    if (error) return refuse(error)
    const preview = previewBatch(selection, op)
    return preview.items.length > batchLimit ? refuse(tooMany) : { data: preview }
  }
  const items = path === "/conversations/batch-apply" ? body.items as { id: string; revision: number }[] : (body.ids as string[]).map(id => ({ id, revision: 0 }))
  const once = items.filter(({ id }, index) => items.findIndex(item => item.id === id) === index)
  if (once.length > batchLimit) return refuse(tooMany)
  if (path === "/conversations/batch-stop") return { data: { items: stopProcesses(once.map(({ id }) => id)) } }
  if (path !== "/conversations/batch-apply") return undefined
  const error = opError(op)
  return error ? refuse(error) : { data: { items: applyBatch(op, once) } }
}

/** 本人在对话页直接发一条：不外发的对话照样放行 */
export function sendAsOwner(subscriptionId: string, text: string) {
  const message = demoMessage(`owner-${Date.now()}`, demoSelf.name, text)
  getDemoState().messages[subscriptionId].messages.push(message)
  return message
}
