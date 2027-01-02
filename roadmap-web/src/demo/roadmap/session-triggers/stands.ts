import { create } from "zustand"
import { createJSONStorage, persist } from "zustand/middleware"
import type { SendPolicy } from "@/types/api"
import { standCharacters, type StandCharacter } from "@/components/stand-avatar"
import type { ConversationRule, RuleClause } from "./conversation-rules"
import type { BatchOp } from "./conversation-rules-backend"

// Stand 与 CC 的数据模型：页面与 mock 后端共用。数据由 mock 后端（backend.ts）持有，页面经 /api/roadmap/* 读写（api.ts）。

export type StandSettings = {
  workDir: string
  proxyProfile: string
  executionProfile: string
  executionWorkDir: string
  /** 发出的回复末尾附的署名；空时跟随全局署名 */
  signature: string
}

type StandChatMessage = { from: "user" | "stand"; text: string; /** 发出时间；按天分组、悬停显示 */ at?: string }

export type Stand = {
  id: string
  name: string
  description: string
  character?: StandCharacter
  /** 全局 Stand：唯一、最高权限，负责兜底、分派、汇总与改进其他 Stand。 */
  global?: boolean
  /** 本对话的 Stand：每个对话自带的未命名 Stand；只服务这个对话，不进 Stand 列表。 */
  placeholder?: boolean
  conversationId?: string
  settings?: Partial<StandSettings>
  sessionNumber?: number
  knowledge?: Record<string, string>
  chat?: StandChatMessage[]
  lastActiveAt?: string
}

export const globalStandId = "global"
/** 出现在 Stand 列表中的专职 Stand：排除全局 Stand 与本对话的 Stand。 */
export function isNamedStand(stand: Pick<Stand, "global" | "placeholder">) {
  return !stand.global && !stand.placeholder
}

export const reviewStandId = "review"
export const reviewConversationId = "sub-zhou"
export const reviewThreadTitle = "新版登录页评审"
// Stand 的知识参照 Hermes 分层：SOUL.md 是它是谁（你写），AGENTS.md 是工作约定（你写），memory/ 是它自己记的，
// USER.md 是关于你、所有 Stand 共用（存在全局 Stand 下）。
export const standSoulFile = "SOUL.md"
export const standInstructionsFile = "AGENTS.md"
export const userProfileFile = "USER.md"

/** SOUL.md 初稿：名字、职责，模板（如有）接在职责后面 */
export function defaultStandSoul(stand: Pick<Stand, "name" | "description">, templateSource = "") {
  return [`# ${stand.name}`, "## 职责", stand.description, templateSource, "## 说话方式", "## 拿不准时"]
    .filter(Boolean).join("\n\n") + "\n"
}

export function defaultStandInstructions() {
  return "## 执行规则\n\n## 回复规则\n"
}

export function defaultStandKnowledge(stand: Pick<Stand, "name" | "description">, templateSource = "") {
  return { [standSoulFile]: defaultStandSoul(stand, templateSource), [standInstructionsFile]: defaultStandInstructions() }
}

/** 旧数据的 AGENTS.md 里混着「# 名字 / 职责」和规则：拆成 SOUL.md 与 AGENTS.md */
export function splitStandSoul(knowledge: Record<string, string> | undefined) {
  const text = knowledge?.[standInstructionsFile]
  if (!knowledge || text === undefined || knowledge[standSoulFile] !== undefined || !/^# /m.test(text)) return knowledge
  const rules = text.search(/^## (执行规则|回复规则)/m)
  const soul = (rules === -1 ? text : text.slice(0, rules)).trimEnd()
  return {
    ...knowledge,
    [standSoulFile]: `${soul}\n\n## 说话方式\n\n## 拿不准时\n`,
    [standInstructionsFile]: rules === -1 ? defaultStandInstructions() : text.slice(rules),
  }
}

export type ConversationTrigger = {
  id: string
  standIds: string[]
  enabled: boolean
  condition: "all" | "mention" | "keywords"
  keywords: string[]
  /** 谁发的才触发；不填为他人 */
  senderScope?: SenderScope
  /** 触发时贴的表情；不填为不贴 */
  reaction?: string
  instruction?: string
  /** 边界：允许 Stand 自行采取的动作；不填表示全部允许，空数组表示只整理信息、不对外动作。 */
  allowedActions?: DelegationAction[]
  /** 边界：外发前的处理；不填表示跟随对话的发送策略。 */
  sendPolicy?: SendPolicy
}

/** 本对话的 Stand 的配置 id：每个对话一条，不可删除。触发是叠加的：它按自己的触发器判断，与 CC 无关。 */
export const defaultDelegationId = "default"

/** 默认规则的两份模板：新私聊、新群聊 */
export type TemplateKind = "direct" | "group_mentions"

/** 默认规则里与 CC 同一套的部分：触发器和允许的动作。新对话没单独改过的，按这里来。 */
export type TemplateRule = Partial<Pick<ConversationTrigger, "condition" | "keywords" | "senderScope" | "reaction" | "allowedActions">>

/** 出厂的默认触发器：私聊收到新消息时，群聊有人 @ 我时 */
export const templateRuleDefaults: Record<TemplateKind, TemplateRule> = {
  direct: { condition: "all" },
  group_mentions: { condition: "mention" },
}

/** 去掉值为 undefined 的项，免得展开时把下一层的值盖掉 */
export function definedOnly<T extends object>(value: T): Partial<T> {
  return Object.fromEntries(Object.entries(value).filter(([, item]) => item !== undefined)) as Partial<T>
}

/** none：先不处理，消息照常同步但不触发 */
export type SenderScope = "others" | "all" | "me" | "none"

/** 本对话的 Stand 的配置：与 CC 用同一套触发器、要求与边界；standId 为绑定的已有 Stand。 */
export type DefaultDelegation = Partial<Pick<ConversationTrigger, "condition" | "keywords" | "senderScope" | "reaction" | "enabled" | "instruction" | "allowedActions" | "sendPolicy">> & { standId?: string }

/** 一轮处理：处理的 Stand、命中的 CC 与触发时间。 */
export type StandRound = { standIds: string[]; trigger: string; ruleId: string; subscriptionId: string; at: string }

export type DelegationAction = "reply" | "mention" | "proactive" | "react" | "todo"
/** 允许的动作。「@ 成员」「主动发消息」即现有的扩展发送：回复时 @ 多个成员、没人先发来时主动发消息（如定时任务） */
export const delegationActions: { value: DelegationAction; label: string }[] = [
  { value: "reply", label: "回复" },
  { value: "mention", label: "@ 成员" },
  { value: "proactive", label: "主动发消息" },
  { value: "react", label: "贴表情" },
  { value: "todo", label: "创建待办" },
]

/** 新 Stand 默认取一个还没被占用的形象。 */
export function nextStandCharacter(stands: Pick<Stand, "character">[]) {
  const taken = new Set(stands.map(stand => stand.character))
  return standCharacters.find(item => !taken.has(item)) ?? standCharacters[stands.length % standCharacters.length]
}

export const senderScopeLabels: Record<SenderScope, string> = { others: "他人", all: "所有人", me: "仅自己", none: "暂不触发" }

export function conversationTriggerLabel(trigger: Pick<ConversationTrigger, "condition" | "keywords" | "senderScope">) {
  const what = trigger.condition === "mention" ? "有人 @ 我时"
    : trigger.condition === "keywords" ? `包含关键词：${trigger.keywords.join("、")}` : "收到新消息时"
  return trigger.senderScope && trigger.senderScope !== "others" ? `${what} · ${senderScopeLabels[trigger.senderScope]}` : what
}

/** 调试模式：对话里显示 Stand 完整的处理过程（ACP 事件流）。全局设置里开关，存在本机。 */
export const useRoadmapDebug = create<{ debug: boolean; setDebug: (debug: boolean) => void }>()(persist((set) => ({
  debug: false,
  setDebug: (debug) => set({ debug }),
}), { name: "cc-stand-roadmap-debug" }))

/** 试验：主导航放在左侧一列（Stand、对话、知识库，插件在下面），代替顶部标签。设置里开关，也可用 ?nav=rail / ?nav=top 打开。
 * 左侧一列分窄体（图标下配小字，默认）和宽体（图标和名字横排）。 */
export const useRoadmapNav = create<{ rail: boolean; wide: boolean; setRail: (rail: boolean) => void; setWide: (wide: boolean) => void }>()(persist((set) => ({
  rail: false,
  wide: false,
  setRail: (rail) => set({ rail }),
  setWide: (wide) => set({ wide }),
}), { name: "cc-stand-roadmap-nav" }))

/** 多选对话时打开的对话框：按条件选，或者一种修改的预览 */
export type BatchDialogState = { filter: RuleClause } | { preview: BatchOp }

/** 剧本这一步要求的界面状态：浮标开着、切到哪个 Stand，新建 Stand 对话框开着，规则编辑器开着，对话列表在多选 */
export type ScriptUi = {
  launcherOpen?: boolean; launcherStandId?: string; newStandOpen?: boolean
  /** 新建表单里预先填好的内容 */
  newStandDraft?: { name: string; description: string; character: StandCharacter }
  /** 规则编辑器里预先填好的规则；previewed 表示已经点过预览 */
  ruleEditor?: { rule: ConversationRule; previewed: boolean }
  /** 对话列表在多选，选了这几个 */
  selectedConversations?: string[]
  /** 多选时打开哪个对话框 */
  batchDialog?: BatchDialogState
}

/** 界面状态：最近看过的 Stand（顶部 Stand 入口回到它）、剧本要求的界面状态。不属于后端数据。 */
export const useRoadmapView = create<{
  lastStandId: string | null
  rememberStand: (standId: string) => void
  scriptUi: ScriptUi | null
}>()(persist((set, get) => ({
  lastStandId: null,
  rememberStand: (standId) => {
    if (get().lastStandId !== standId) set({ lastStandId: standId })
  },
  scriptUi: null,
}), { name: "cc-stand-roadmap-view", storage: createJSONStorage(() => sessionStorage), partialize: ({ lastStandId }) => ({ lastStandId }) }))

/** 剧本设定这一步的界面状态；每一步都设，换步骤时上一步的状态随之收起 */
export function setScriptUi(ui: ScriptUi) {
  useRoadmapView.setState({ scriptUi: ui })
}

/** 你自己动过之后，剧本这一步对它的要求就作废：页面重新挂载时不再照剧本打开。只改这一份，不通知页面，别的状态不受影响 */
export function dropScriptUi(key: keyof ScriptUi) {
  const { scriptUi } = useRoadmapView.getState()
  if (scriptUi) delete scriptUi[key]
}
