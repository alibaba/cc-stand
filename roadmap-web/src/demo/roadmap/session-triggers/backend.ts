import { createStore } from "zustand/vanilla"
import { createJSONStorage, persist } from "zustand/middleware"
import type { Config, DingMessage, InboxItem, MissionRecord, Subscription } from "@/types/api"
import { standCharacters, type StandCharacter } from "@/components/stand-avatar"
import { createReplyPlan, createRound, demoSelf, markDemoSent } from "../../data"
import { getDemoState } from "../../store"
import { dingMessageMillis, toMillis } from "@/lib/time"
import type { ActivityEntry, ActivityStatus } from "./activity"
import { reviewArtifacts, reviewPreparation } from "./background"
import { noOutboundReason, ruleEffects, type ConversationRule, type MatchAttrs, type MissingAttr, type RuleEffects } from "./conversation-rules"
import { defaultPluginStates, pluginCatalog, type PluginId, type PluginState } from "./plugins"
import { seedKnowledgeDocs, withKnowledgeCc, withRepoDocs, type KnowledgeDoc } from "./knowledge"
import {
  conversationTriggerLabel, defaultDelegationId, defaultStandKnowledge, globalStandId, nextStandCharacter,
  reviewConversationId, reviewStandId, splitStandSoul, standInstructionsFile, standSoulFile, userProfileFile,
  definedOnly, templateRuleDefaults,
  type ConversationTrigger, type DefaultDelegation, type Stand, type StandRound, type StandSettings, type TemplateKind, type TemplateRule,
} from "./stands"

// 北极星的 mock 后端：Stand、CC、本对话的 Stand 配置、处理记录与动态都在这里，页面只经 /api/roadmap/* 读写。
// 数据存在 mock 后端自己的 sessionStorage，切换剧本步骤不清掉；处理记录与动态已读只在本次演示内有效。

const researchStandId = "research"
/** 剧本「新对话开箱即用」里新来的私聊 */
export const newConversationId = "sub-new"

/** 没有自动建立的对话：被规则挡下的，或者属性未知判不了的。只记属性，不记消息内容 */
export type SkippedConversation = MatchAttrs & {
  conversation_id: string
  name: string
  /** skip：规则写明不建立；unknown：停在这条规则，缺 missing 里的属性 */
  reason: "skip" | "unknown"
  rule_id: string
  rule_name: string
  missing: MissingAttr[]
  first_seen_at: string
  last_seen_at: string
  times: number
}

/** 和演示对话一起重新生成的部分，不存下来 */
type ConversationState = {
  /** 平台给的名字和人数；没有记录的，名字取对话来源，人数未知 */
  matchAttrs: Record<string, Pick<MatchAttrs, "title" | "member_count">>
  skippedConversations: SkippedConversation[]
  /** 自动建立时照的是哪条对话规则；手动添加的、照默认规则建立的没有 */
  createdByRule: Record<string, { id: string; name: string; at: string }>
  /** 接管 CC 改过几次：批量应用时和预览对不上就不覆盖 */
  ccRevisions: Record<string, number>
  /** 后台进程已经结束的对话；处理下一条消息时再起，上下文标识一直留着 */
  processClosed: Record<string, boolean>
}

type Db = ConversationState & {
  stands: Stand[]
  conversationTriggers: Record<string, ConversationTrigger[]>
  defaultDelegations: Record<string, DefaultDelegation>
  templateHandlers: Partial<Record<TemplateKind, string>>
  /** 默认规则的触发器与允许的动作（交给谁在 templateHandlers，建对话、外发、要求在后端配置） */
  templateRules: Partial<Record<TemplateKind, TemplateRule>>
  /** 每个对话背后处理者留下的记忆：生成本对话的 Stand 时写进它的工作区 */
  conversationMemory: Record<string, string[]>
  /** 处理轮次 → 处理的 Stand 与触发器；按消息 id 记录的那条表示这条消息已处理 */
  standRounds: Record<string, StandRound>
  harnessConfig: Pick<Config, "agents" | "default_proxy_agent" | "default_execution_agent"> | null
  /** 插件的安装状态：装没装、停没停、哪些 Stand 能用 */
  plugins: Record<PluginId, PluginState>
  /** 知识库的文档：正文、出处、CC 给了哪些 Stand */
  knowledgeDocs: KnowledgeDoc[]
  /** 对话规则，有先后：准入看第一条命中的，约束取并集 */
  conversationRules: ConversationRule[]
}

type Snapshot = Pick<Db, "conversationRules" | "stands" | "conversationTriggers" | "harnessConfig" | "defaultDelegations" | "templateHandlers" | "templateRules" | "plugins" | "knowledgeDocs">
type LegacyConversationTrigger = Pick<ConversationTrigger, "condition" | "keywords"> & { standId: string }
type LegacyStand = Stand & { settings?: { instructions?: string; executionRules?: string; replyRules?: string } }

// 关于你（USER.md）：所有 Stand 共用，存在全局 Stand 下
const userProfileSeed = `# 关于你

- ${demoSelf.name}，产品经理，负责新版登录页。
- 回复先给结论，一两句话说完。
- 群里不 @ 全体；需要别人做事时单独 @ 对方。
`

function globalStand(): Stand {
  return { id: globalStandId, name: "全局 Stand", character: "core", global: true, description: "兜底接手、分派与汇总，并改进其他 Stand。",
    knowledge: { [userProfileFile]: userProfileSeed } }
}

// 本对话的 Stand 还没有名字：从一组文案与形象里按对话 id 固定挑一个，同一对话始终一致
const conversationStandDescription = "这个对话自带的 Stand：按自己的触发器处理这个对话的消息，只服务这个对话。"
const placeholderNames = ["一个无名的 Stand", "还没起名的 Stand", "等你命名的 Stand", "路过的 Stand", "安静的 Stand"]
function seeded(id: string, size: number) {
  return Array.from(id).reduce((sum, char) => (sum * 31 + char.codePointAt(0)!) % 9973, 7) % size
}

function migrateStandInstructions(stand: LegacyStand): Stand {
  if (!stand.settings) return stand
  const { instructions, executionRules, replyRules, ...settings } = stand.settings
  const existing = stand.knowledge?.[standInstructionsFile]
  if (!instructions?.trim() && !executionRules?.trim() && !replyRules?.trim()) return { ...stand, settings }
  const sections = existing !== undefined
    ? [existing, instructions?.trim() && `## 工作指令\n\n${instructions}`, executionRules?.trim() && `## 执行规则\n\n${executionRules}`, replyRules?.trim() && `## 回复规则\n\n${replyRules}`]
    : [`# ${stand.name}`, "## 职责", stand.description, instructions, "## 执行规则", executionRules, "## 回复规则", replyRules]
  return { ...stand, settings, knowledge: { ...stand.knowledge, [standInstructionsFile]: sections.filter(Boolean).join("\n\n").trimEnd() + "\n" } }
}

function seedStands(): Stand[] {
  return [
    globalStand(),
    { id: reviewStandId, name: "评审 Stand", character: "office", description: "准备评审材料，跟进评审事项。", lastActiveAt: new Date(Date.now() - 4 * 60_000).toISOString() },
    { id: researchStandId, name: "资料 Stand", character: "search", description: "查找项目资料，整理参考依据。", lastActiveAt: new Date(Date.now() - 12 * 60_000).toISOString() },
  ]
}

const emptyConversationState = (): ConversationState => ({ matchAttrs: {}, skippedConversations: [], createdByRule: {}, ccRevisions: {}, processClosed: {} })

export function seedDb(): Db {
  return {
    ...emptyConversationState(),
    conversationRules: [],
    stands: seedStands(),
    conversationTriggers: {
      // 「有人 @ 我时」那条由剧本「托付一件事」第 1 步放上
      "sub-product": [
        { id: "materials", standIds: [researchStandId], enabled: false, condition: "keywords", keywords: ["找资料"], instruction: "找到资料后在群里列出链接。" },
      ],
    },
    defaultDelegations: {},
    templateHandlers: {},
    templateRules: {},
    conversationMemory: {
      "sub-product": ["周杨通常先看结论，再看依据。", "评审会议链接由林岚在会前发出。"],
      "sub-zhou": ["周杨负责新版登录页的评审排期。"],
    },
    standRounds: {},
    harnessConfig: null,
    plugins: defaultPluginStates(),
    knowledgeDocs: seedKnowledgeDocs(),
  }
}

export const roadmapDb = createStore<Db>()(persist(() => seedDb(), {
  name: "cc-stand-roadmap-review",
  version: 1,
  storage: createJSONStorage(() => sessionStorage),
  partialize: ({ stands, conversationTriggers, harnessConfig, defaultDelegations, templateHandlers, templateRules, plugins, knowledgeDocs, conversationRules }): Snapshot =>
    ({ conversationRules, stands, conversationTriggers, harnessConfig, defaultDelegations, templateHandlers, templateRules, plugins, knowledgeDocs }),
  merge: (persisted, current) => {
    const { activeStandId, thread: _thread, round: _round, ...saved } = persisted as Omit<Partial<Snapshot>, "conversationTriggers"> & {
      conversationTriggers?: Record<string, ConversationTrigger[] | LegacyConversationTrigger>
      // 已清理的历史剧本留下的故事状态，载入时丢弃
      activeStandId?: string | null; thread?: unknown; round?: unknown
    }
    const stored = saved.conversationTriggers ?? (activeStandId
      ? { [reviewConversationId]: { standId: activeStandId, condition: "all" as const, keywords: [] } }
      : {})
    const conversationTriggers = { ...current.conversationTriggers }
    for (const [subscriptionId, rules] of Object.entries(stored)) {
      conversationTriggers[subscriptionId] = Array.isArray(rules)
        ? rules.flatMap(({ replyApproval, ...rule }: ConversationTrigger & { replyApproval?: "approval" }) => {
          // 早期的「批准后发送」并入外发三档中的「请求批准」
          const next = replyApproval && !rule.sendPolicy ? { ...rule, sendPolicy: "approval" as const } : rule
          // 一条 CC 只交给一个 Stand：早期交给多个的拆成多条
          return next.standIds.length <= 1 ? [next]
            : next.standIds.map((standId, index) => ({ ...next, id: index ? `${next.id}-${standId}` : next.id, standIds: [standId] }))
        })
        : [{ id: "existing", standIds: [rules.standId], enabled: true, condition: rules.condition, keywords: rules.keywords }]
    }
    // 早期原型的匿名 Stand（甲乙丙丁）已收掉
    const kept = saved.stands?.filter(stand => !(stand as Stand & { anonymous?: boolean }).anonymous)
    const restored = kept && !kept.some(({ global }) => global) ? [globalStand(), ...kept] : kept
    // 早期示例名用小写 stand，按 id 换成统一后的名称
    const renamed = restored?.map(stand => {
      const seed = current.stands.find(({ id }) => id === stand.id)
      return seed && stand.name.toLowerCase() === seed.name.toLowerCase() ? { ...stand, name: seed.name } : stand
    })
    const stands = (renamed ?? current.stands).reduce<Stand[]>((list, stand) => [...list, stand.character ? stand : {
      ...stand,
      character: current.stands.find(({ id }) => id === stand.id)?.character ?? nextStandCharacter([...list, ...(saved.stands ?? [])]),
    }], [])
    // 知识按 Hermes 分层：旧的 AGENTS.md 拆出 SOUL.md；全局 Stand 补上 USER.md
    const layered = stands.map(stand => ({
      ...stand,
      knowledge: stand.global && stand.knowledge?.[userProfileFile] === undefined
        ? { ...stand.knowledge, [userProfileFile]: userProfileSeed }
        : splitStandSoul(stand.knowledge),
    }))
    return { ...current, ...saved, stands: layered, conversationTriggers }
  },
  migrate: (persisted): Snapshot => {
    const snapshot = persisted as Omit<Snapshot, "stands"> & { stands: LegacyStand[] }
    return { ...snapshot, stands: snapshot.stands.map(migrateStandInstructions) }
  },
}))

const db = () => roadmapDb.getState()
const set = (patch: Partial<Db> | ((state: Db) => Partial<Db>)) => roadmapDb.setState(patch)
const updateStand = (standId: string, change: (stand: Stand) => Stand) =>
  set(({ stands }) => ({ stands: stands.map(stand => stand.id === standId ? change(stand) : stand) }))

// ── Stand ────────────────────────────────────────────────

/** 取得（必要时创建）这个对话的 Stand：未命名，工作区即这个对话现有的记忆 */
export function ensureConversationStand(subscriptionId: string): Stand {
  const found = db().stands.find(stand => stand.placeholder && stand.conversationId === subscriptionId)
    ?? db().stands.find(stand => stand.id === `conversation-${subscriptionId}`)
  if (found) return found
  const memory = db().conversationMemory[subscriptionId] ?? []
  const stand: Stand = {
    id: `conversation-${subscriptionId}`, name: placeholderNames[seeded(subscriptionId, placeholderNames.length)], placeholder: true, conversationId: subscriptionId,
    character: standCharacters[seeded(`${subscriptionId}:face`, standCharacters.length)],
    description: conversationStandDescription,
  }
  stand.knowledge = {
    ...defaultStandKnowledge(stand),
    ...(memory.length ? { "memory/对话记忆.md": memory.map(line => `- ${line}`).join("\n") + "\n" } : {}),
  }
  set(({ stands }) => ({ stands: [...stands, stand] }))
  return stand
}

export function createStand(name: string, description: string, templateSource: string, picked?: StandCharacter): Stand {
  const { stands } = db()
  const base = { id: `stand-${stands.length + 1}`, name, description, character: picked ?? nextStandCharacter(stands), lastActiveAt: new Date().toISOString() }
  const stand: Stand = { ...base, knowledge: defaultStandKnowledge(base, templateSource) }
  set(({ stands }) => ({ stands: [...stands, stand] }))
  return stand
}

type StandPatch = { name?: string; character?: StandCharacter; settings?: Partial<StandSettings> }

function conversationName(subscriptionId?: string) {
  return getDemoState().subscriptions.find(({ id }) => id === subscriptionId)?.name ?? "对话"
}

/** SOUL.md 第一行是「# 名字」，改名时一起换 */
function renameInstructions(knowledge: Stand["knowledge"], from: string, to: string) {
  const text = knowledge?.[standSoulFile]
  if (!knowledge || text === undefined) return knowledge
  return { ...knowledge, [standSoulFile]: text.replace(new RegExp(`^# ${from.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`, "m"), `# ${to}`) }
}

export function patchStand(standId: string, patch: StandPatch) {
  updateStand(standId, stand => ({
    ...stand,
    ...(patch.character ? { character: patch.character } : {}),
    ...(patch.settings ? { settings: { ...stand.settings, ...patch.settings } } : {}),
    // 改名：SOUL.md 的标题跟着换；给本对话的 Stand 起名时转为正式 Stand，记忆保留，描述改为来自哪个对话
    ...(patch.name ? {
      name: patch.name,
      placeholder: false,
      description: stand.placeholder ? `来自「${conversationName(stand.conversationId)}」` : stand.description,
      knowledge: renameInstructions(stand.knowledge, stand.name, patch.name),
    } : {}),
  }))
}

function sendChat(standId: string, text: string) {
  const at = new Date().toISOString()
  updateStand(standId, stand => ({
    ...stand, lastActiveAt: at, chat: [
      ...(stand.chat ?? []),
      { from: "user", text, at },
      { from: "stand", at, text: stand.global
        // 让全局 Stand 装插件：像 herdr 让 Agent 读说明后安装
        ? /插件|plugins\./.test(text)
          ? "我先读 cc-stand 的插件说明，校验这个插件，再把它要的授权列给你确认；你同意后我把它放进 plugins/ 文件夹，立即生效，装好告诉你多了哪些触发器和动作。"
          : "评审 Stand 有 1 条群回复等你批准，资料 Stand 已整理好走查记录。这件事要我分派给谁？"
        : stand.id === reviewStandId && /评审|材料/.test(text) ? "设计稿和走查记录已备齐，还差会议链接。" : "已收到。" },
    ],
  }))
}

// ── CC ──────────────────────────────────────────────────

function saveRules(subscriptionId: string, rules: ConversationTrigger[]) {
  set(({ conversationTriggers }) => ({ conversationTriggers: { ...conversationTriggers, [subscriptionId]: rules } }))
}

/** 剧本按步骤放上或撤下一条 CC；用户自己建的 CC 不动 */
export function setScriptRule(subscriptionId: string, rule: ConversationTrigger, present: boolean) {
  const rules = (db().conversationTriggers[subscriptionId] ?? []).filter(({ id }) => id !== rule.id)
  saveRules(subscriptionId, present ? [rule, ...rules] : rules)
}

/** 剧本按步骤放上或撤下一条对话规则；用户自己建的规则不动 */
export function setScriptConversationRule(rule: ConversationRule, present: boolean) {
  set(({ conversationRules }) => ({ conversationRules: [...(present ? [rule] : []), ...conversationRules.filter(({ id }) => id !== rule.id)] }))
}

/** 演示数据重新生成时，旧的处理记录和对话上的状态随之作废 */
export function resetRounds() {
  set({ standRounds: {}, ...emptyConversationState() })
}

// ── 剧本用的操作：每个剧本只改自己的演示对象，切换剧本时先复原 ──

const scriptRuleIds = ["mentions", "mentions-research", "weekly"]
export const scriptQuietRuleId = "script-quiet-groups"
export const scriptPaymentRuleId = "script-payment-groups"
export const scriptBigGroupRuleId = "script-big-groups"
const scriptConversationRuleIds = [scriptQuietRuleId, scriptPaymentRuleId, scriptBigGroupRuleId]
export const scriptStandId = "script-weekly"
export const scriptDevStandId = "script-dev"
const scriptStandIds = [scriptStandId, scriptDevStandId]
export const scriptStandName = "群聊对接 Stand"
const scriptBinding = { subscriptionId: reviewConversationId, standId: researchStandId }

/** 复原各个剧本留下的痕迹：剧本放上的 CC 和对话规则、剧本建的 Stand、剧本起的名字、剧本做的绑定 */
export function resetScriptState() {
  set(({ conversationTriggers, conversationRules, stands, defaultDelegations }) => ({
    conversationRules: conversationRules.filter(({ id }) => !scriptConversationRuleIds.includes(id)),
    conversationTriggers: Object.fromEntries(Object.entries(conversationTriggers)
      .map(([id, rules]) => [id, rules.filter(rule => !scriptRuleIds.includes(rule.id))])),
    stands: stands.filter(({ id }) => !scriptStandIds.includes(id)).map(stand => stand.id.startsWith("conversation-") && stand.name === scriptStandName
      ? { ...stand, name: placeholderNames[seeded(stand.conversationId ?? "", placeholderNames.length)], placeholder: true, description: conversationStandDescription,
        knowledge: renameInstructions(stand.knowledge, scriptStandName, placeholderNames[seeded(stand.conversationId ?? "", placeholderNames.length)]) }
      : stand),
    defaultDelegations: defaultDelegations[scriptBinding.subscriptionId]?.standId === scriptBinding.standId
      ? { ...defaultDelegations, [scriptBinding.subscriptionId]: { ...defaultDelegations[scriptBinding.subscriptionId], standId: undefined } }
      : defaultDelegations,
  }))
}

/** 剧本给本对话的 Stand 起名 */
export function nameConversationStand(subscriptionId: string) {
  const stand = ensureConversationStand(subscriptionId)
  patchStand(stand.id, { name: scriptStandName, character: stand.character })
}

/** 剧本把一个对话绑定到已有 Stand（资料 Stand） */
export function bindScriptConversation() {
  set(({ defaultDelegations }) => ({ defaultDelegations: {
    ...defaultDelegations,
    [scriptBinding.subscriptionId]: { ...defaultDelegations[scriptBinding.subscriptionId], standId: scriptBinding.standId },
  } }))
}

/** 剧本「新建一个 Stand」表单里填的内容；建出来的 Stand 就用这一份 */
export const scriptStandDraft = { name: "周报 Stand", description: "汇总群里的周报，整理成一页。", character: "memory" as StandCharacter }

/** 剧本建的专职 Stand：周报 Stand，或者对话规则里交给的研发 Stand */
export function ensureScriptStand(id = scriptStandId, draft = scriptStandDraft) {
  if (db().stands.some(stand => stand.id === id)) return
  const base = { id, ...draft, lastActiveAt: new Date().toISOString() }
  set(({ stands }) => ({ stands: [...stands, { ...base, knowledge: defaultStandKnowledge(base) }] }))
}

/** 剧本设定某个 Stand 的对话内容 */
export function setStandChat(standId: string, chat: NonNullable<Stand["chat"]>) {
  // 剧本里的对话没写时间的，按顺序排在刚才几分钟里
  const now = Date.now()
  const stamped = chat.map((message, index) => ({ ...message, at: message.at ?? new Date(now - (chat.length - index) * 60_000).toISOString() }))
  updateStand(standId, stand => ({ ...stand, chat: stamped, ...(stamped.length ? { lastActiveAt: stamped[stamped.length - 1].at } : {}) }))
}

// ── 对话规则的约束与接管 CC ──────────────────────────────

/** 「我自己」：给 Stand 下指令的通道，规则不命中它，批量也不改它 */
export const isSelfConversation = ({ source }: Subscription) => source.type !== "group" && source.target_open_id === demoSelf.openId

export function matchAttrsOf({ id, source }: Subscription): MatchAttrs {
  return { title: source.target, ...db().matchAttrs[id], kind: source.type === "group" ? "group" : "direct", profile: source.profile ?? "" }
}

/** 这个对话现在受哪些规则约束：每次现算，不写进 CC，规则一改就生效 */
export function conversationEffects(subscription: Subscription): RuleEffects {
  return ruleEffects(isSelfConversation(subscription) ? [] : db().conversationRules, matchAttrsOf(subscription), subscription.id)
}

/** 受「不外发」约束时说明是哪条规则；拦的是 Stand 和程序，本人自己写的不经过这里 */
export function outboundBlock(subscriptionId: string): string | undefined {
  const subscription = getDemoState().subscriptions.find(({ id }) => id === subscriptionId)
  return subscription && noOutboundReason(db().conversationRules, conversationEffects(subscription))
}

export const templateKindOf = ({ source }: Pick<Subscription, "source">): TemplateKind => source.type === "group" ? "group_mentions" : "direct"

/** 接管 CC（本对话的 Stand，或绑定的 Stand）实际按什么跑：对话里改过的优先，其余跟默认规则 */
export function takeoverOf(subscription: Subscription) {
  const kind = templateKindOf(subscription)
  const template = getDemoState().config.runtime.default_subscriptions?.[kind]
  const defaults = db().defaultDelegations[subscription.id] ?? {}
  // 没单独改过的，按默认规则：私聊默认收到新消息时，群聊默认有人 @ 我时
  const own = { ...templateRuleDefaults[kind], ...definedOnly(db().templateRules?.[kind] ?? {}), ...definedOnly(defaults) }
  // 默认规则选了「先不交给 Stand」：只建对话，不处理
  const passive = template?.first_match === "create_passive" && !defaults.standId && defaults.enabled === undefined && defaults.senderScope === undefined
  return {
    standId: defaults.standId ?? db().templateHandlers[kind] ?? ensureConversationStand(subscription.id).id,
    enabled: defaults.enabled !== false,
    condition: own.condition ?? "all", keywords: own.keywords ?? [], senderScope: passive ? "none" as const : own.senderScope ?? "others" as const,
    allowedActions: own.allowedActions,
    sendPolicy: defaults.sendPolicy ?? template?.send_policy ?? subscription.send_policy,
  }
}

/** 写接管 CC：页面上单个改、批量改和照模板建都走这里，每次记一个新版本 */
export function saveTakeover(subscriptionId: string, config: DefaultDelegation) {
  set(({ defaultDelegations, ccRevisions }) => ({
    defaultDelegations: { ...defaultDelegations, [subscriptionId]: config },
    ccRevisions: { ...ccRevisions, [subscriptionId]: (ccRevisions[subscriptionId] ?? 0) + 1 },
  }))
}

// ── 消息到达后的处理 ─────────────────────────────────────

// 各 Stand 独立起草时的演示内容；只参考这个对话里的上下文
function draftFor(standId: string, subscriptionId: string) {
  if (subscriptionId === newConversationId) return { reasoning: "新私聊，按默认规则先回应。", reply: "你好，消息已收到，林岚看过后回复你。", basis: "默认规则（私聊）" }
  if (standId === reviewStandId) return { reasoning: "参考当前对话中的走查结果，可以直接答复。", reply: "新版登录页已完成走查，今天 16:00 可以进入评审，我会在会前同步会议链接。", basis: "当前对话中的走查结果" }
  if (standId === scriptDevStandId) return { reasoning: "对方在追问排期，先回应进展。", reply: "对账接口的排期我今天和研发核一下，下班前回复你。", basis: "本对话里的消息" }
  if (standId === researchStandId) return { reasoning: "找到了与评审相关的资料，整理后回复。", reply: "相关资料：登录页走查记录（两处间距问题已修复）、今天 16:00 的评审日程。", basis: "登录页走查记录与评审日历" }
  return { reasoning: "符合本对话的 Stand 的触发器；只参考这个对话里的内容。", reply: "收到，我确认一下评审安排后回复你。", basis: "仅当前对话的上下文" }
}

/** 一条消息到达：按启用的 CC 与本对话的 Stand 的触发器匹配，被触发的每个 Stand 各生成一轮处理。返回是否有处理。 */
export function processMessage(subscriptionId: string, message: DingMessage): boolean {
  if (db().standRounds[message.id]) return false
  const state = getDemoState()
  const target = state.subscriptions.find(({ id }) => id === subscriptionId)
  // 整个对话暂停时不处理
  if (!target || target.enabled === false) return false
  // 固定行为：私聊里你已经亲自回复了这条消息之后的对话，Stand 不再接手（现有产品里是默认开启的开关，仅单聊生效）
  const messageAt = dingMessageMillis(message)
  if (target.source.type !== "group" && (state.messages[subscriptionId]?.messages ?? []).some(other => other.is_self && dingMessageMillis(other) > messageAt)) return false
  const content = message.content.toLowerCase()
  const fromSelf = Boolean(message.is_self)
  const hits = (trigger: Partial<Pick<ConversationTrigger, "condition" | "keywords" | "senderScope">>) => {
    const scope = trigger.senderScope ?? "others"
    if (scope === "none") return false
    if (scope === "others" ? fromSelf : scope === "me" ? !fromSelf : false) return false
    if (trigger.condition === "mention") return content.includes(`@${demoSelf.name}`)
    if (trigger.condition === "keywords") return (trigger.keywords ?? []).some(keyword => content.includes(keyword.toLowerCase()))
    return true
  }
  const matched = (db().conversationTriggers[subscriptionId] ?? []).filter(rule => rule.enabled && hits(rule))
  // 本对话的 Stand（或绑定的 Stand）也按自己的触发器判断；触发是叠加的
  const own = takeoverOf(target)
  const ownHits = own.enabled && hits(own)
  // 不外发按对话算：接管 CC 和每一条 CC 都只整理，照常处理
  const blocked = outboundBlock(subscriptionId)

  // 每个被触发的 Stand 各自独立处理：一个 Stand 一轮，同一 Stand 被多条 CC 命中时合成一轮
  type Run = { standId: string; trigger: string; ruleId: string; canReply: boolean; policy: string | undefined }
  const runs: Run[] = []
  for (const rule of matched) {
    for (const standId of rule.standIds) {
      const existing = runs.find(run => run.standId === standId)
      const canReply = !rule.allowedActions || rule.allowedActions.includes("reply")
      const policy = rule.sendPolicy ?? target.send_policy
      if (existing) {
        existing.canReply ||= canReply
        if (policy === "approval") existing.policy = "approval"
      } else runs.push({ standId, trigger: conversationTriggerLabel(rule), ruleId: rule.id, canReply, policy })
    }
  }
  if (ownHits && !runs.some(run => run.standId === own.standId)) runs.push({
    standId: own.standId,
    trigger: conversationTriggerLabel(own),
    ruleId: defaultDelegationId,
    canReply: own.allowedActions ? own.allowedActions.includes("reply") : true,
    policy: own.sendPolicy,
  })
  if (!runs.length) return false

  const baseId = message.id.replace(/^msg-/, "")
  const at = new Date().toISOString()
  const rounds: Record<string, StandRound> = {}
  runs.forEach((run, index) => {
    const roundId = index === 0 ? baseId : `${baseId}--${run.standId}`
    const round = createRound(target, roundId, message.sender ?? "", message.content, 0)
    round.message = message
    round.messages = [message]
    round.triggered_message_ids = [message.id]
    const draft = draftFor(run.standId, subscriptionId)
    if (run.canReply && !blocked) {
      round.decision = { action: "reply", reasoning: draft.reasoning }
      createReplyPlan(round, draft.reply)
      if (round.action_plan) round.action_plan.actions[0].review_basis = draft.basis
      round.status = "draft"
      if (run.policy !== "approval") markDemoSent(round)
    } else {
      round.decision = { action: "ignore", reasoning: `${blocked ?? "边界不允许回复"}，已整理这条消息的要点。` }
      round.status = "ignored"
    }
    state.inbox = [...state.inbox.filter(({ id }) => id !== roundId), round]
    rounds[roundId] = { standIds: [run.standId], trigger: run.trigger, ruleId: run.ruleId, subscriptionId, at }
  })
  const messages = state.messages[subscriptionId]
  if (messages) messages.pending = state.inbox.filter((entry) => entry.subscription_id === subscriptionId && ["queued", "processing", "draft"].includes(entry.status))
  rounds[message.id] = { standIds: runs.map(run => run.standId), trigger: runs[0].trigger, ruleId: runs[0].ruleId, subscriptionId, at }
  // 不常驻的对话处理完就结束进程；其余的留着等下一条
  const { one_shot } = conversationEffects(target)
  set(({ standRounds, processClosed }) => ({ standRounds: { ...standRounds, ...rounds }, processClosed: { ...processClosed, [subscriptionId]: one_shot } }))
  return true
}

/** 批准某一轮的草稿并发出；受「不外发」约束的对话批准了也不发 */
export function approveRound(subscriptionId: string, roundId: string) {
  const state = getDemoState()
  const round = state.inbox.find(({ id }) => id === roundId)
  if (!round || round.status !== "draft" || outboundBlock(subscriptionId)) return
  markDemoSent(round)
  const messages = state.messages[subscriptionId]
  if (messages) messages.pending = messages.pending.filter(({ id }) => id !== roundId)
}

/** 批准某个对话里所有待批准的草稿 */
export function approveAllDrafts(subscriptionId: string) {
  getDemoState().inbox.filter(item => item.subscription_id === subscriptionId && item.status === "draft")
    .forEach(item => approveRound(subscriptionId, item.id))
}

// ── 动态 ────────────────────────────────────────────────

function replyStatus(item: InboxItem): ActivityStatus {
  if (item.status === "draft" || item.status === "pending_reply") return "pending"
  if (item.status === "queued" || item.status === "processing") return "active"
  if (item.status === "failed") return "failed"
  return "done"
}

/** 回复类动态的标题直接用内容：草稿或已发出的回复；没有回复时用处理说明 */
function replyTitle(item: InboxItem) {
  const reply = item.action_plan?.actions.find(action => action.type === "reply")
  return item.reply_draft || (reply && "content" in reply ? String(reply.content ?? "") : "") || item.decision?.reasoning || item.message.content
}

const outputTime = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()

/** 一个对话的动态：现场把收件箱轮次、事项与 Stand 的工作产出拼成同一种条目 */
function conversationActivity(subscriptionId: string, missions: MissionRecord[]): ActivityEntry[] {
  const { standRounds } = db()
  const replies: ActivityEntry[] = getDemoState().inbox.filter(item => item.subscription_id === subscriptionId).map(item => {
    const record = standRounds[item.id]
    return {
      id: `reply-${item.id}`, kind: "reply", status: replyStatus(item), title: replyTitle(item),
      at: item.sent_at ?? item.updated_at, subscriptionId, planId: item.action_plan?.plan_id,
      standIds: record?.standIds ?? [],
      trigger: record?.trigger, target: { inboxId: item.id },
    }
  })
  const missionEntries: ActivityEntry[] = missions.map(record => ({
    id: `mission-${record.id}`, kind: "mission", status: record.archived_at ? "done" : "active", title: record.goal,
    detail: record.progress, at: record.updated_at, subscriptionId, standIds: [], target: { missionId: record.id },
  }))
  // 会前准备由评审 Stand 完成，产出留在「产品评审」对话
  const outputs: ActivityEntry[] = subscriptionId === reviewConversationId ? [
    { id: "output-todo", kind: "todo", status: "pending", title: reviewArtifacts.todo, detail: "会前由你发出", at: outputTime(11),
      subscriptionId, standIds: [reviewStandId], trigger: reviewPreparation.condition, target: { to: "/todos/list" } },
    { id: "output-event", kind: "event", status: "done", title: `${reviewArtifacts.event.title} · ${reviewArtifacts.event.time}`, at: outputTime(10),
      subscriptionId, standIds: [reviewStandId], trigger: reviewPreparation.condition, target: { to: "/calendar/month" } },
    { id: "output-document", kind: "document", status: "done", title: reviewArtifacts.document.title, at: outputTime(9),
      subscriptionId, standIds: [reviewStandId], trigger: reviewPreparation.condition, target: { to: "/knowledge/$documentId", documentId: reviewArtifacts.document.id } },
  ] : []
  return [...replies, ...missionEntries, ...outputs]
}

/** 若干对话的动态，按时间倒序；跨对话的事项只算一次 */
function activity(subscriptionIds: string[]): ActivityEntry[] {
  const seenMissions = new Set<string>()
  return subscriptionIds.flatMap(subscriptionId => {
    const missions = getDemoState().missions.filter(record => record.participants.includes(subscriptionId) && !seenMissions.has(record.id) && seenMissions.add(record.id))
    return conversationActivity(subscriptionId, missions)
  }).sort((a, b) => b.at.localeCompare(a.at))
}

// ── 接口 ────────────────────────────────────────────────

type Reply = { status?: number; data: unknown }

/** /api/roadmap/* 的 mock 实现；不是这组路径时返回 undefined */
export function handleRoadmapRequest(method: string, pathname: string, params: URLSearchParams, body: Record<string, unknown>): Reply | undefined {
  if (!pathname.startsWith("/api/roadmap/")) return undefined
  const path = pathname.slice("/api/roadmap".length)
  const subscriptionIds = getDemoState().subscriptions.map(({ id }) => id)

  if (method === "GET" && path === "/stands") {
    // 每个对话都自带一个本对话的 Stand
    subscriptionIds.forEach(ensureConversationStand)
    return { data: db().stands }
  }
  if (method === "POST" && path === "/stands") {
    return { data: createStand(String(body.name), String(body.description ?? ""), String(body.preset ?? ""), body.character as StandCharacter | undefined) }
  }
  let match = path.match(/^\/stands\/([^/]+)(\/.+)?$/)
  if (match) {
    const standId = decodeURIComponent(match[1])
    if (!db().stands.some(({ id }) => id === standId)) return { status: 404, data: { error: "Stand 不存在" } }
    const action = match[2]
    if (method === "PATCH" && !action) patchStand(standId, body as StandPatch)
    else if (method === "PUT" && action === "/knowledge") updateStand(standId, stand => ({ ...stand, knowledge: { ...stand.knowledge, [String(body.path)]: String(body.content) } }))
    else if (method === "POST" && action === "/chat") sendChat(standId, String(body.text))
    else if (method === "POST" && action === "/sessions") updateStand(standId, stand => ({ ...stand, sessionNumber: (stand.sessionNumber ?? 0) + 1, lastActiveAt: new Date().toISOString() }))
    else return { status: 405, data: { error: "不支持的操作" } }
    return { data: db().stands.find(({ id }) => id === standId) }
  }

  if (method === "GET" && path === "/cc") return { data: db().conversationTriggers }

  // 插件：目录加上安装状态；PUT 改安装、启停、能用的 Stand
  if (method === "GET" && path === "/plugins") {
    const states = { ...defaultPluginStates(), ...db().plugins }
    return { data: pluginCatalog.map(info => ({ ...info, ...states[info.id] })) }
  }
  match = path.match(/^\/plugins\/([^/]+)$/)
  if (method === "PUT" && match) {
    const pluginId = decodeURIComponent(match[1]) as PluginId
    if (!pluginCatalog.some(({ id }) => id === pluginId)) return { status: 404, data: { error: "插件不存在" } }
    set(({ plugins }) => ({ plugins: { ...plugins, [pluginId]: { ...defaultPluginStates()[pluginId], ...plugins?.[pluginId], ...(body as Partial<PluginState>) } } }))
    return { data: db().plugins[pluginId] }
  }
  match = path.match(/^\/conversations\/([^/]+)(\/.+)?$/)
  if (match) {
    const subscriptionId = decodeURIComponent(match[1])
    const action = match[2] ?? ""
    if (method === "GET" && !action) {
      return { data: { standId: ensureConversationStand(subscriptionId).id, config: db().defaultDelegations[subscriptionId] ?? {}, rules: db().conversationTriggers[subscriptionId] ?? [] } }
    }
    // 暂停 / 恢复整个对话：用订阅现有的启用状态
    if (method === "PUT" && action === "/paused") {
      const target = getDemoState().subscriptions.find(({ id }) => id === subscriptionId)
      if (target) target.enabled = !body.paused
      return { data: { ok: true } }
    }
    if (method === "PUT" && action === "/config") {
      saveTakeover(subscriptionId, body as DefaultDelegation)
      return { data: body }
    }
    const rule = action.match(/^\/cc\/([^/]+)$/)
    if (rule) {
      const ruleId = decodeURIComponent(rule[1])
      const rules = db().conversationTriggers[subscriptionId] ?? []
      if (method === "PUT") {
        const next = { ...(body as ConversationTrigger), id: ruleId }
        saveRules(subscriptionId, rules.some(({ id }) => id === ruleId) ? rules.map(item => item.id === ruleId ? next : item) : [...rules, next])
        return { data: next }
      }
      if (method === "DELETE") {
        saveRules(subscriptionId, rules.filter(({ id }) => id !== ruleId))
        return { data: { ok: true } }
      }
    }
    return { status: 405, data: { error: "不支持的操作" } }
  }

  if (method === "GET" && path === "/templates") return { data: db().templateHandlers }
  if (method === "GET" && path === "/template-rules") return { data: db().templateRules ?? {} }

  // 知识库：文档列表；PUT 改正文或 CC
  if (method === "GET" && path === "/knowledge-docs") return { data: withRepoDocs((db().knowledgeDocs ?? seedKnowledgeDocs()).map(withKnowledgeCc)) }
  match = path.match(/^\/knowledge-docs\/([^/]+)$/)
  if (match && method === "PUT") {
    const docId = decodeURIComponent(match[1])
    const docs = withRepoDocs((db().knowledgeDocs ?? seedKnowledgeDocs()).map(withKnowledgeCc))
    const target = docs.find(({ id }) => id === docId)
    if (!target) return { status: 404, data: { error: "文档不存在" } }
    const patch = body as Partial<Pick<KnowledgeDoc, "markdown" | "cc">>
    if (target.source.by === "repo" && patch.markdown !== undefined) return { status: 400, data: { error: "仓库里的文档只读，到仓库里改" } }
    set({ knowledgeDocs: docs.map(doc => doc.id === docId ? { ...doc, ...patch } : doc) })
    return { data: withRepoDocs(db().knowledgeDocs).find(({ id }) => id === docId) }
  }
  match = path.match(/^\/template-rules\/(direct|group_mentions)$/)
  if (match && method === "PUT") {
    const kind = match[1] as TemplateKind
    set(({ templateRules }) => ({ templateRules: { ...templateRules, [kind]: body as TemplateRule } }))
    return { data: db().templateRules[kind] }
  }
  match = path.match(/^\/templates\/(direct|group_mentions)$/)
  if (match && method === "PUT") {
    const kind = match[1] as TemplateKind
    set(({ templateHandlers }) => ({ templateHandlers: { ...templateHandlers, [kind]: (body.standId as string | undefined) || undefined } }))
    return { data: db().templateHandlers }
  }

  if (method === "GET" && path === "/rounds") return { data: db().standRounds }
  if (method === "GET" && path === "/activity") {
    const ids = params.getAll("subscription_id")
    const scope = ids.length ? ids : subscriptionIds
    return { data: { entries: activity(scope) } }
  }
  return { status: 404, data: { error: "接口不存在" } }
}

/** 对话列表的「最近动静」：取这个对话最后一条消息或最近一次处理的时间 */
export function refreshLastActive() {
  const state = getDemoState()
  for (const subscription of state.subscriptions) {
    const messages = state.messages[subscription.id]?.messages ?? []
    const times = [
      ...messages.map(message => dingMessageMillis(message)),
      ...state.inbox.filter(item => item.subscription_id === subscription.id).map(item => toMillis(item.sent_at ?? item.updated_at)),
    ].filter(time => time > 0)
    if (times.length) subscription.last_active_at = new Date(Math.max(...times)).toISOString()
  }
}

/** 运行配置的 Agent 设置：路线图里跨剧本步骤保留 */
export function harnessConfig() {
  return db().harnessConfig
}

export function saveHarnessConfig({ agents, default_proxy_agent, default_execution_agent }: Config) {
  set({ harnessConfig: { agents, default_proxy_agent, default_execution_agent } })
}
