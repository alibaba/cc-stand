import { create } from "zustand"
import { createJSONStorage, persist } from "zustand/middleware"
import type { CCRule, CCSchedule, RouteDecision } from "@/api/stands"
import type { SendPolicy } from "@/types/api"
import { standCharacters, type StandCharacter } from "@/components/stand-avatar"
import { scheduleLabel } from "./timer"

// Stand 与 CC 在界面上的模型。数据在后端：Stand 是 workspace 树里带 .stand/ 的目录，CC 存在 state.db；
// 页面经 api.ts 读写，api.ts 负责和后端字段互转（cc.ts）。

export type Stand = {
  id: string
  name: string
  /** 工作指南（AGENTS.md）的第一行正文 */
  description: string
  character?: StandCharacter
  /** 全局 Stand：workspace 树的根节点 */
  global?: boolean
  /** 本对话的 Stand 还没起名：只服务它的对话，不进 Stand 列表 */
  placeholder?: boolean
  /** 为哪个对话建的；起名后仍记着 */
  conversationId?: string
  /** 在 workspace 里的目录；根为 "" */
  path: string
  /** 最近的上层 Stand；根为 "" */
  parentId: string
  /** 不填用全局默认的 Agent */
  proxyAgent?: string
  executionAgent?: string
  ccCount: number
}

/** 全局 Stand 即树的根节点 */
export const globalStandId = "root"

export function standChatId(scope: string) {
  const prefix = "standchat_"
  return scope.startsWith(prefix) ? scope.slice(prefix.length) : undefined
}
/** 出现在 Stand 列表中的专职 Stand：排除全局 Stand 与还没起名的本对话的 Stand。 */
export function isNamedStand(stand: Pick<Stand, "global" | "placeholder">) {
  return !stand.global && !stand.placeholder
}

// Stand 的知识：AGENTS.md 是工作指南（你写），MEMORY.md 和 memory/ 是它自己记的，
// USER.md 是关于你、所有 Stand 共用（在根目录）。
export const standInstructionsFile = "AGENTS.md"
export const standMemoryFile = "MEMORY.md"
export const userProfileFile = "USER.md"

/** Stand 目录下的文件在 workspace 里的路径 */
export function standFilePath(stand: Pick<Stand, "path">, file: string) {
  return stand.path ? `${stand.path}/${file}` : file
}

/** 工作指南初稿：名字、职责，模板（如有）接在职责后面 */
export function defaultStandInstructions(stand: Pick<Stand, "name" | "description">, templateSource = "") {
  return [`# ${stand.name}`, stand.description, templateSource, "## 执行规则", "## 回复规则"]
    .filter(Boolean).join("\n\n") + "\n"
}

export type ConversationTrigger = {
  id: string
  /** 交给谁；后端一条 CC 只交给一个 Stand */
  standIds: string[]
  enabled: boolean
  /** 时间触发只用 schedule，下一次时间和不可用原因来自后端。 */
  schedule?: CCSchedule
  nextAt?: string
  disabledReason?: string
  condition: "all" | "mention" | "keywords"
  ruleEnabled?: boolean
  smartEnabled?: boolean
  description?: string
  keywords: string[]
  /** 谁发的才触发；不填为他人 */
  senderScope?: SenderScope
  /** 触发时贴的表情；不填为不贴 */
  reaction?: string
  instruction?: string
  /** 边界：允许 Stand 自行采取的动作；不填表示全部允许，空数组表示只整理信息、不对外动作。 */
  allowedActions?: DelegationAction[]
  /** 边界：额外勾选的插件动作（格式 plugin:<plugin_id>:<action_id>） */
  pluginActions?: string[]
  /** 边界：外发前的处理；不填表示请求批准。 */
  sendPolicy?: SendPolicy
  /** 接管：整个对话交给这个 Stand；每个对话有且只有一条，其他 CC 叠加在上面 */
  takeover?: boolean
  /** Stand 底下的工作子目录；新建时不填，按对话名取 */
  folder?: string
  routes?: RouteDecision[]
  /** 后端的原始记录；保存时界面没改的部分照原样写回 */
  raw?: CCRule
}

export type SenderScope = "others" | "all" | "me" | "none"

/** 一轮处理：处理的 Stand、命中的 CC 与触发时间。 */
export type StandRound = { standIds: string[]; trigger: string; ruleId: string; subscriptionId: string; at: string }

/** 允许的动作，按用途分组；每组对应后端的一个或几个动作 */
export type DelegationAction = "reply" | "react" | "todo" | "recall" | "attachment"
export const delegationActions: { value: DelegationAction; label: string }[] = [
  { value: "reply", label: "回复" },
  { value: "react", label: "贴表情" },
  { value: "todo", label: "待办" },
  { value: "recall", label: "撤回消息" },
  { value: "attachment", label: "发附件" },
]

/** 新 Stand 默认取一个还没被占用的形象。 */
export function nextStandCharacter(stands: Pick<Stand, "character">[]) {
  const taken = new Set(stands.map(stand => stand.character))
  return standCharacters.find(item => !taken.has(item)) ?? standCharacters[stands.length % standCharacters.length]
}

/** 一条 CC 都没有的 Stand：概览和侧栏说同一句。这是断言，读到了、确实没有才能说 */
export const noCcText = "还没有 CC 给它，它暂时不会处理消息。到对话的 CC 面板里添加。"

export const senderScopeLabels: Record<SenderScope, string> = { others: "他人", all: "所有人", me: "仅自己", none: "暂不触发" }

export function conversationTriggerLabel(trigger: Pick<ConversationTrigger, "condition" | "keywords" | "senderScope" | "ruleEnabled" | "smartEnabled" | "schedule" | "raw">) {
  if (trigger.raw?.source.kind === "script") return trigger.schedule ? "脚本 · " + scheduleLabel(trigger.schedule) : "脚本"
  if (trigger.schedule) return scheduleLabel(trigger.schedule)
  const rule = trigger.condition === "mention" ? "有人 @ 我时"
    : trigger.condition === "keywords" ? `包含关键词：${trigger.keywords.join("、")}` : "收到新消息时"
  const what = trigger.ruleEnabled === false ? "语义匹配" : rule + (trigger.smartEnabled ? " 或语义匹配" : "")
  return trigger.senderScope && trigger.senderScope !== "others" ? `${what} · ${senderScopeLabels[trigger.senderScope]}` : what
}

/** 外观里的「处理过程」：气泡里的处理过程（ACP 事件流）默认收起还是展开。只改显示，存在本机。 */
export const useProcessView = create<{ expanded: boolean; setExpanded: (expanded: boolean) => void }>()(persist((set) => ({
  expanded: false,
  setExpanded: (expanded) => set({ expanded }),
}), { name: "cc-stand-process" }))

/** 主导航放在左侧一列（Stand、对话、知识库，插件在下面），代替顶部标签。设置里开关。
 * 左侧一列分窄体（只有图标，默认）和宽体（图标和名字横排）。 */
export const useNavLayout = create<{ rail: boolean; wide: boolean; setRail: (rail: boolean) => void; setWide: (wide: boolean) => void }>()(persist((set) => ({
  rail: false,
  wide: false,
  setRail: (rail) => set({ rail }),
  setWide: (wide) => set({ wide }),
}), { name: "cc-stand-nav" }))

/** 左侧栏拖出来的宽度和 Stand 列表高度；没拖过时为空，用默认布局。只改显示，存在本机。 */
export const useSidebarLayout = create<{
  width: number | null
  standsHeight: number | null
  setWidth: (width: number) => void
  setStandsHeight: (height: number) => void
}>()(persist((set) => ({
  width: null,
  standsHeight: null,
  setWidth: (width) => set({ width }),
  setStandsHeight: (standsHeight) => set({ standsHeight }),
}), { name: "cc-stand-sidebar-layout" }))

/** 知识库「本页大纲」停靠在右边还是收起（收起后按需以浮层打开）。只改显示，存在本机。 */
export const useOutlineDock = create<{ docked: boolean; setDocked: (docked: boolean) => void }>()(persist((set) => ({
  docked: true,
  setDocked: (docked) => set({ docked }),
}), { name: "cc-stand-outline-dock" }))

// 三处左侧栏（对话、知识库、Stand）共用一个宽度：写到根节点的 --spacing-app-sidebar 上
if (typeof document !== "undefined") {
  const applySidebarWidth = ({ width }: { width: number | null }) => {
    if (width) document.documentElement.style.setProperty("--spacing-app-sidebar", `${width}px`)
    else document.documentElement.style.removeProperty("--spacing-app-sidebar")
  }
  applySidebarWidth(useSidebarLayout.getState())
  useSidebarLayout.subscribe(applySidebarWidth)
}

/** 每个顶部 tab 上次停在哪一页（路径加查询参数）：切回来时回到那里。按窗口记，刷新还在。 */
export const useTabMemory = create<{
  last: Record<string, { pathname: string; search: Record<string, unknown> }>
  remember: (tab: string, pathname: string, search: Record<string, unknown>) => void
}>()(persist((set, get) => ({
  last: {},
  remember: (tab, pathname, search) => {
    const prev = get().last[tab]
    if (prev?.pathname === pathname && JSON.stringify(prev.search) === JSON.stringify(search)) return
    set({ last: { ...get().last, [tab]: { pathname, search } } })
  },
}), { name: "cc-stand-tab-memory", storage: createJSONStorage(() => sessionStorage) }))

/** 知识库「已打开」：本窗口打开过、还没关掉的文件，像 VS Code 的「打开的编辑器」。按窗口记。 */
export const useOpenDocs = create<{
  paths: string[]
  collapsed: boolean
  /** 「已打开」拖出来的高度；没拖过时按内容高、最多占三成 */
  height: number | null
  setHeight: (height: number | null) => void
  add: (path: string) => void
  close: (path: string) => void
  removePrefix: (gone: string) => void
  closeAll: () => void
  rebase: (from: string, to: string) => void
  setCollapsed: (collapsed: boolean) => void
}>()(persist((set, get) => ({
  paths: [],
  collapsed: false,
  height: null,
  setHeight: (height) => set({ height }),
  add: (path) => { if (!get().paths.includes(path)) set({ paths: [...get().paths, path] }) },
  close: (path) => set({ paths: get().paths.filter(item => item !== path) }),
  removePrefix: (gone) => set({ paths: get().paths.filter(item => item !== gone && !item.startsWith(`${gone}/`)) }),
  closeAll: () => set({ paths: [] }),
  rebase: (from, to) => set({ paths: [...new Set(get().paths.map(item => item === from ? to : item.startsWith(`${from}/`) ? to + item.slice(from.length) : item))] }),
  setCollapsed: (collapsed) => set({ collapsed }),
}), { name: "cc-stand-open-docs", storage: createJSONStorage(() => sessionStorage) }))

/** 知识库里没保存就切走的内容；base 是动笔时的那一版 */
export type KnowledgeDraft = { content: string; base: { content: string; etag?: string } }

/** 按窗口记，刷新后还在；保存、取消或删掉文档时清掉 */
export const useKnowledgeDrafts = create<{
  drafts: Record<string, KnowledgeDraft>
  keep: (path: string, draft: KnowledgeDraft | null) => void
  removePrefix: (gone: string) => void
  rebase: (from: string, to: string) => void
}>()(persist((set, get) => ({
  drafts: {},
  keep: (path, draft) => {
    const { [path]: old, ...rest } = get().drafts
    if (draft) set({ drafts: { ...rest, [path]: draft } })
    else if (old) set({ drafts: rest })
  },
  removePrefix: (gone) => set({ drafts: Object.fromEntries(Object.entries(get().drafts).filter(([path]) => path !== gone && !path.startsWith(`${gone}/`))) }),
  rebase: (from, to) => set({ drafts: Object.fromEntries(Object.entries(get().drafts).map(([path, draft]) =>
    [path === from ? to : path.startsWith(`${from}/`) ? to + path.slice(from.length) : path, draft])) }),
}), {
  name: "cc-stand-knowledge-drafts",
  storage: createJSONStorage(() => ({
    getItem: (name) => sessionStorage.getItem(name),
    removeItem: (name) => sessionStorage.removeItem(name),
    // 存不下时只留在内存里，不能让打字报错
    setItem: (name, value) => { try { sessionStorage.setItem(name, value) } catch { sessionStorage.removeItem(name) } },
  })),
}))

/** 知识库目录树展开了哪些文件夹：切走再回来保持原样。按窗口记。 */
export const useKnowledgeTreeView = create<{
  expanded: string[]
  setExpanded: (expanded: string[]) => void
  /** 「全部」整棵树收起 */
  collapsed: boolean
  setCollapsed: (collapsed: boolean) => void
}>()(persist((set) => ({
  expanded: [],
  setExpanded: (expanded) => set({ expanded }),
  collapsed: false,
  setCollapsed: (collapsed) => set({ collapsed }),
}), { name: "cc-stand-knowledge-tree", storage: createJSONStorage(() => sessionStorage) }))

/** 界面状态：最近看过的 Stand（顶部 Stand 入口回到它）。不属于后端数据。 */
export const useStandView = create<{
  lastStandId: string | null
  rememberStand: (standId: string) => void
}>()(persist((set, get) => ({
  lastStandId: null,
  rememberStand: (standId) => {
    if (get().lastStandId !== standId) set({ lastStandId: standId })
  },
}), { name: "cc-stand-view", storage: createJSONStorage(() => sessionStorage) }))
