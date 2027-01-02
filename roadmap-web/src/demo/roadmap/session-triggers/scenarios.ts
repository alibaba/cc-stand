import type { RoadmapScript } from "../../types"
import { createSubscription, demoAgo, demoMessage } from "../../data"
import { getDemoState } from "../../store"
import {
  approveAllDrafts, approveRound, bindScriptConversation, ensureScriptStand, nameConversationStand, newConversationId,
  processMessage, roadmapDb, scriptBigGroupRuleId, scriptDevStandId, scriptPaymentRuleId, scriptQuietRuleId, scriptStandDraft, scriptStandId,
  setScriptConversationRule, setScriptRule, setStandChat,
} from "./backend"
import { reviewArtifacts } from "./background"
import type { ConversationRule, RuleClause } from "./conversation-rules"
import { addConversation, receiveConversation, startConversations, type NewConversation } from "./conversation-rules-backend"
import { roundUri } from "./resources"
import { groupId, groupReviewRoundIds, groupRoute, prepareBase, processGroupMessage, reviewRoute, setMentionRules } from "./scenario"
import { globalStandId, reviewStandId, setScriptUi, type ConversationTrigger } from "./stands"

// 场景 3～12 的剧本。每一步由播放器驱动 mock 后端与界面状态，页面只显示结果；场景编号同需求文档。

/** 托付一件事之后的状态：那条 CC 在，周杨的消息已到，三个 Stand 各出了草稿 */
function afterDelegation() {
  const state = prepareBase({ groupMessage: true })
  setMentionRules(true)
  processGroupMessage(state)
  return state
}

const activityScript = {
  id: "activity",
  name: "看 Stand 做了什么",
  subtitle: "场景 3 · 不进每个对话，也知道 Stand 做了什么、在等你什么",
  goal: "从动态里看清 Stand 的工作，处理待你决定的事。",
  trigger: "Stand 处理完周杨的消息，留下三份待批准的草稿。",
  outcome: "待你处理清空，每条动态都能回到出处。",
  track: "roadmap",
  route: groupRoute,
  steps: [
    { title: "有新动态", caption: "Stand 处理完周杨的消息，CC 按钮右段亮起未读数。",
      plot: "三个 Stand 各出了一份草稿，都在等你。", operation: "看按钮右段的头像和未读数。", route: groupRoute },
    { title: "对话里的动态", caption: "打开这个对话的动态，待你处理的三份草稿置顶。",
      plot: "动态是 Stand 在这个对话里做的事，不含人发的消息。", operation: "点按钮右段打开动态。", route: `${groupRoute}?side=activity` },
    { title: "全部动态", caption: "左侧导航的动态汇总所有对话：群里的草稿、产品评审里的会前准备产出。",
      plot: "同一份动态，只是不按对话筛选。", operation: "点左侧导航的动态。", route: "/" },
    { title: "回到出处", caption: "点事项条目，进入事项详情；回复类条目会定位到对应的气泡。",
      plot: "每条动态都能回到它的出处。", operation: "点「确认新版登录页评审安排」。", route: `${groupRoute}?mission=mission-login-review` },
    { title: "处理完", caption: "三份草稿都处理完，待你处理清空。",
      plot: "评审 Stand 的回复发出，其余两份也已发出。", operation: "看动态里的状态变化。", route: `${groupRoute}?side=activity` },
  ],
  apply(stepIndex: number) {
    afterDelegation()
    if (stepIndex >= 4) approveAllDrafts(groupId)
  },
} satisfies RoadmapScript

const tuneScript = {
  id: "tune",
  name: "认识和调教一个 Stand",
  subtitle: "场景 4 · 知道评审 Stand 是谁、会什么、最近做得怎样",
  goal: "看清一个 Stand 负责什么、做了什么，并调整它。",
  trigger: "评审 Stand 刚代你回复了周杨。",
  outcome: "说得清它负责哪些对话的哪些事，配置改在哪里。",
  track: "roadmap",
  route: "/stands",
  steps: [
    { title: "Stand 一览", caption: "左上角进入 Stand：全局 Stand 单独一项，下面是专职 Stand 和它们今天的运行。",
      plot: "运行热力图按天汇总所有 Stand 的运行。", operation: "点左上角的 Stand。", route: "/stands" },
    { title: "评审 Stand 的概览", caption: "它今天的运行与产出、待你处理的事，以及 CC 给它的事：日历的会前准备、产品共创群里 @ 我的消息。",
      plot: "CC 给它的事说明它负责哪些对话的哪些事。", operation: "点评审 Stand。", route: `/stands/${reviewStandId}` },
    { title: "动态", caption: "热力图选日期，下面是那几天它做的每一件事；点开看它在产品共创群怎么处理周杨的消息。",
      plot: "每一轮都留有记录，可以回看依据。", operation: "打开动态。", route: `/stands/${reviewStandId}/activity` },
    { title: "知识与技能", caption: "固定有三份文件：工作指南（AGENTS.md，第一行是职责）、长期记忆（MEMORY.md）、关于你（USER.md，所有 Stand 共用），处理时会引用。",
      plot: "工作指南由你来写，记忆是它自己记的。", operation: "打开知识与技能。", route: `/stands/${reviewStandId}/knowledge` },
    { title: "配置", caption: "形象，以及处理和执行各用哪个 Agent。",
      plot: "改完之后，下一次处理按新配置来。", operation: "打开配置。", route: `/stands/${reviewStandId}/settings` },
  ],
  apply() {
    afterDelegation()
    approveRound(groupId, groupReviewRoundIds[0])
  },
} satisfies RoadmapScript

const chenxi = { name: "陈曦", text: "林岚你好，想约个时间聊下登录页的埋点方案。" }

const firstContactScript = {
  id: "first-contact",
  name: "新对话开箱即用",
  subtitle: "场景 5 · 什么都不配，新私聊也能被处理",
  goal: "新对话自动建立，由它自带的 Stand 按默认规则处理。",
  trigger: "陈曦第一次私聊林岚。",
  outcome: "新对话里直接有草稿，等你批准。",
  track: "roadmap",
  route: "/conversation-defaults",
  steps: [
    { title: "默认规则", caption: "新私聊、新群聊的默认 CC：交给新对话自带的 Stand，外发前请求批准。",
      plot: "这就是出厂设置，和现在的产品行为一致。", operation: "打开默认规则页。", route: "/conversation-defaults" },
    { title: "新私聊", caption: "陈曦第一次私聊林岚，对话自动建立。",
      plot: "不用先订阅，也不用先配 CC。", operation: "看左侧多出来的对话。", route: `/subscriptions/${newConversationId}` },
    { title: "本对话的 Stand 起草", caption: "这个对话自带的 Stand 按默认规则起草回复，等你批准。",
      plot: "它只参考这个对话里的内容。", operation: "看气泡里的草稿。", route: `/subscriptions/${newConversationId}` },
    { title: "它是谁", caption: "CC 面板顶部就是这个对话自带的 Stand，可以直接起名或绑定已有 Stand。",
      plot: "用顺手了再给它起名，或交给专职 Stand。", operation: "打开 CC。", route: `/subscriptions/${newConversationId}?side=cc` },
  ],
  apply(stepIndex: number) {
    const state = prepareBase()
    if (stepIndex < 1) return
    const subscription = createSubscription(newConversationId, chenxi.name)
    subscription.source = { type: "user", target: chenxi.name, target_open_id: "demo-open-chenxi", conversation_id: "cid-chenxi", profile: "" }
    const message = demoMessage("chenxi-first", chenxi.name, chenxi.text, 1)
    state.subscriptions = [subscription, ...state.subscriptions]
    state.config.subscriptions = state.subscriptions
    state.messages[subscription.id] = { messages: [message], pending: [], has_more: false }
    if (stepIndex >= 2) processMessage(subscription.id, message)
  },
} satisfies RoadmapScript

const nameStandScript = {
  id: "name-stand",
  name: "给本对话的 Stand 起名或换人",
  subtitle: "场景 6 · 用顺手的处理者转正，或交给已有的 Stand",
  goal: "把本对话的 Stand 变成正式 Stand，或把对话交给已有 Stand。",
  trigger: "产品共创群里那个还没名字的 Stand 用顺手了。",
  outcome: "它进入 Stand 列表；产品评审对话交给了资料 Stand。",
  track: "roadmap",
  route: `${groupRoute}?side=cc`,
  steps: [
    { title: "本对话的 Stand", caption: "产品共创群自带一个还没名字的 Stand，虚线头像。",
      plot: "它按自己的触发器处理这个对话的消息，只服务这个对话。", operation: "打开 CC。", route: `${groupRoute}?side=cc` },
    { title: "起名字", caption: "给它起名「群聊对接 Stand」，它成为正式 Stand，记忆保留。",
      plot: "起名时默认沿用它现在的形象。", operation: "点起名字，填名称，保存。", route: `${groupRoute}?side=cc` },
    { title: "进入 Stand 列表", caption: "它出现在 Stand 列表里，可以接手其他对话。",
      plot: "知识与技能里带着这个对话的记忆。", operation: "打开 Stand 页。", route: `/stands/conversation-${groupId}/knowledge` },
    { title: "换人", caption: "产品评审对话把默认处理交给已有的资料 Stand，面板顶部显示「已交给 资料 Stand」。",
      plot: "原来那个 Stand 的记忆保留，解除绑定就能回来。", operation: "在产品评审的 CC 面板点绑定已有 Stand。", route: `${reviewRoute}?side=cc` },
  ],
  apply(stepIndex: number) {
    prepareBase()
    if (stepIndex >= 1) nameConversationStand(groupId)
    if (stepIndex >= 3) bindScriptConversation()
  },
} satisfies RoadmapScript

const launcherScript = {
  id: "launcher",
  name: "随手找 Stand",
  subtitle: "场景 7 · 不知道交给谁时，先跟全局 Stand 说",
  goal: "从浮标找全局 Stand 分派，或直接找某个 Stand。",
  trigger: "林岚想知道今天有什么要她决定的。",
  outcome: "全局 Stand 汇总待决定的事；切到评审 Stand 继续聊。",
  track: "roadmap",
  route: groupRoute,
  steps: [
    { title: "点开浮标", caption: "右下角的浮标是全局 Stand，点开就能对话。",
      plot: "浮标可以拖动，贴到左边或右边。", operation: "点浮标。", route: groupRoute },
    { title: "交给全局 Stand", caption: "全局 Stand 汇总各个 Stand 在等你的事，问你要交给谁。",
      plot: "它兜底接手、分派、汇总，外发一律要你批准。", operation: "问它今天有什么要决定的。", route: groupRoute },
    { title: "切到评审 Stand", caption: "左上角下拉切到评审 Stand，原地和它对话。",
      plot: "浮标换成评审 Stand 的形象。", operation: "在下拉框里选评审 Stand。", route: groupRoute },
    { title: "展开完整对话", caption: "展开到评审 Stand 的对话页继续聊。",
      plot: "对话页左侧列着所有对话和 Stand。", operation: "点展开。", route: `/stand-chats/${reviewStandId}` },
  ],
  apply(stepIndex: number) {
    afterDelegation()
    setStandChat(globalStandId, stepIndex >= 1 ? [
      { from: "user", text: "今天有什么要我决定的？" },
      // 回复里直接写资源地址（cc-stand://…），提到的草稿在消息下面变成能直接发送的卡片
      { from: "stand", text: `产品共创群有三份回复草稿等你批准：[评审 Stand](${roundUri(groupId, groupReviewRoundIds[0])})、[资料 Stand](${roundUri(groupId, groupReviewRoundIds[1])}) 和[这个群自带的 Stand](${roundUri(groupId, groupReviewRoundIds[2])}) 各一份。可以直接在下面发送，或点名字去对话里看。` },
    ] : [])
    setStandChat(reviewStandId, stepIndex >= 2 ? [
      { from: "user", text: "评审材料齐了吗？" },
      { from: "stand", text: "设计稿和走查记录已备齐，还差会议链接，我已经放进待办。" },
    ] : [])
    setScriptUi({ launcherOpen: stepIndex <= 2, launcherStandId: stepIndex >= 2 ? reviewStandId : globalStandId })
  },
} satisfies RoadmapScript

const weeklyRule: ConversationTrigger = {
  id: "weekly", standIds: [scriptStandId], enabled: true, condition: "keywords", keywords: ["周报"],
  instruction: "把群里的周报汇总成一页。",
}

const newStandScript = {
  id: "new-stand",
  name: "新建一个 Stand",
  subtitle: "场景 8 · 为一类事建一个专职 Stand",
  goal: "建一个周报 Stand，再把群里的周报 CC 给它。",
  trigger: "产品共创群每周五都有人发周报。",
  outcome: "周报 Stand 出现在列表里，接手群里含「周报」的消息。",
  track: "roadmap",
  route: "/stands",
  steps: [
    { title: "Stand 列表", caption: "Stand 页列着已有的专职 Stand。",
      plot: "专职 Stand 可以跨对话、积累自己的记忆。", operation: "点列表旁的加号。", route: "/stands" },
    { title: "新建", caption: "填名称、一句话职责，选一个形象；模板可不选。",
      plot: "职责写进工作指南（AGENTS.md）第一行，名称是它的标题。", operation: "填写并创建。", route: "/stands" },
    { title: "创建好了", caption: "周报 Stand 名字下面是刚填的职责；还没有 CC 给它，它暂时不会处理消息。",
      plot: "建好后先看概览，知道下一步去哪里给它活。", operation: "看概览。", route: `/stands/${scriptStandId}` },
    { title: "CC 给它", caption: "在产品共创群新建一条 CC：包含「周报」时交给周报 Stand。",
      plot: "接上场景 1：托付一件事。", operation: "选交给谁、触发器、要求、边界，保存。", route: `${groupRoute}?side=cc&rule=${weeklyRule.id}` },
  ],
  apply(stepIndex: number) {
    prepareBase()
    setScriptUi({ newStandOpen: stepIndex === 1, newStandDraft: stepIndex === 1 ? scriptStandDraft : undefined })
    if (stepIndex >= 2) ensureScriptStand()
    setScriptRule(groupId, weeklyRule, stepIndex >= 3)
  },
} satisfies RoadmapScript

const prepScript = {
  id: "prep",
  name: "定时的事：会前准备",
  subtitle: "场景 9 · 会议之前，Stand 把材料准备好",
  goal: "会前拿到材料，知道是哪个 Stand 准备的。",
  trigger: "16:00 新版登录页评审，评审前 30 分钟。",
  outcome: "日历、产品评审对话和动态里都能看到会前准备的产出。",
  track: "roadmap",
  route: "/calendar/month",
  steps: [
    { title: "日历里的会", caption: "16:00 新版登录页评审；15:30 的会前准备标明由评审 Stand 负责。",
      plot: "会前准备是一条日历触发的 CC。", operation: "打开日历。", route: "/calendar/month" },
    { title: "CC 给评审 Stand", caption: "评审 Stand 的「CC 给它的事」里有这条：评审前 30 分钟。",
      plot: "同一个 Stand 可以同时接日历和对话里的事。", operation: "打开评审 Stand。", route: `/stands/${reviewStandId}` },
    { title: "会前准备完成", caption: "15:30 定时计划触发，评审 Stand 在产品评审对话里核对了时间和材料。",
      plot: "结果留在产品评审对话里。", operation: "打开产品评审对话。", route: reviewRoute },
    { title: "产出", caption: `动态里有它的产出：待办「${reviewArtifacts.todo}」、日历、文档「${reviewArtifacts.document.title}」。`,
      plot: "会议链接留给你自己发。", operation: "打开动态。", route: `${reviewRoute}?side=activity` },
    { title: "待办", caption: `待办里有「${reviewArtifacts.todo}」，会前由你发出。`,
      plot: "完成后在待办里勾掉。", operation: "打开待办。", route: "/todos/list" },
  ],
  apply() {
    prepareBase()
  },
} satisfies RoadmapScript

const knowledgeScript = {
  id: "knowledge",
  name: "Stand 的产出沉淀进知识库",
  subtitle: "场景 10 · Stand 写的文档能找回来，下次接着用",
  goal: "从动态找到 Stand 写的文档，在知识库和 Stand 的知识里都能找到。",
  trigger: "评审 Stand 写了登录页走查记录。",
  outcome: "知识库里能找到这份文档，评审 Stand 处理时会引用。",
  track: "roadmap",
  route: `${reviewRoute}?side=activity`,
  steps: [
    { title: "动态里的文档", caption: `产品评审对话的动态里有评审 Stand 写的「${reviewArtifacts.document.title}」。`,
      plot: "文档类动态点开就到知识库。", operation: "打开动态。", route: `${reviewRoute}?side=activity` },
    { title: "知识库", caption: "知识库收着 Stand 写的文档和你放进来的资料，「最近」按时间排，写明谁、什么时候。",
      plot: "每份文档标明来源。", operation: "打开知识库。", route: "/knowledge" },
    { title: "文档", caption: `「${reviewArtifacts.document.title}」的正文、出处（评审 Stand 在产品评审里做会前准备时写的）和 CC 给了哪些 Stand。`,
      plot: "可以直接编辑，也可以 CC 给别的 Stand：只作资料，或文档改了时让它处理。", operation: "打开这份文档。", route: `/knowledge/${reviewArtifacts.document.id}` },
    { title: "Stand 的知识", caption: "评审 Stand 的知识与技能里有身份、工作指南、关于你、记忆，以及 CC 给它的知识库资料。",
      plot: "处理时会引用这些；资料在知识库文档页的 CC 里加减。", operation: "打开评审 Stand 的知识与技能。", route: `/stands/${reviewStandId}/knowledge` },
  ],
  apply() {
    prepareBase()
  },
} satisfies RoadmapScript

const quietRule: ConversationRule = {
  id: scriptQuietRuleId, name: "大群只整理", enabled: true,
  when: { any: [{ kinds: ["group"], member_count_gte: 200 }] }, effects: { no_outbound: true },
}

type ScriptGroup = Omit<NewConversation, "kind" | "message">
const allHands: ScriptGroup = { conversation_id: "all-hands", title: "全员通知群", member_count: 312 }
const operations: ScriptGroup = { conversation_id: "operations", title: "产品运营大群", member_count: 268 }
/** 平台没给人数：规则判不了 */
const suppliers: ScriptGroup = { conversation_id: "suppliers", title: "供应商沟通群" }
const walkthrough: ScriptGroup = { conversation_id: "walkthrough", title: "设计走查小组", member_count: 5 }
export const allHandsId = "sub-all-hands"
export const operationsId = "sub-operations"
const allHandsRoute = `/subscriptions/${allHandsId}`

/** 群里有人 @ 你：处理的时间和消息到达的时间一致。返回这一轮处理 */
function mentionIn(group: ScriptGroup, message: NewConversation["message"]) {
  receiveConversation({ ...group, kind: "group", message })
  const round = getDemoState().inbox.find(({ id }) => id === message.id)
  if (round) round.created_at = round.updated_at = demoAgo(message.minutes ?? 0)
  return round
}

const quietGroupsScript = {
  id: "quiet-groups",
  name: "管住不该替你说话的群",
  subtitle: "场景 11 · 大群里 Stand 只整理，一句话都发不出去",
  goal: "用一条规则管住所有大群，不用一个群一个群去改。",
  trigger: "全员通知群里有人 @ 你，Stand 照默认规则起草了回复，点一下发送就到了三百人的群里。",
  outcome: "大群里 Stand 照常整理，发不出去；你自己写的照发。",
  track: "roadmap",
  route: "/conversation-defaults",
  steps: [
    { title: "建一条规则", caption: "在对话规则里写：200 人以上的群，不外发。",
      plot: "规则按条件管一类对话，以后人数涨到 200 的群也算。", operation: "点新建规则，填条件，勾不外发。", route: "/conversation-defaults" },
    { title: "看会管住哪些群", caption: "预览列出命中的两个大群；供应商沟通群人数未知，单独列出，先按不外发处理。",
      plot: "判不了的不猜，往安全的一边算；确实不想管的，设为例外。", operation: "点预览，核对名单，保存。", route: "/conversation-defaults" },
    { title: "大群里只整理", caption: "许清又 @ 你，Stand 照常处理，只整理要点；规则生效之前的那份草稿也发不出去了。",
      plot: "不外发不等于不处理。拦的是 Stand 和程序，你自己写的照发。", operation: "看那份草稿：发送不可用，可以忽略，或者自己写一条直发。", route: allHandsRoute },
    { title: "结束后台进程", caption: "在对话列表里多选两个大群，结束它们的后台进程；正在处理的那个不打断。",
      plot: "只省资源，不改任何设置，上下文都留着，下一条消息接着原来的来。", operation: "点多选对话，选中两个群，点结束后台进程。", route: allHandsRoute },
  ],
  apply(stepIndex: number) {
    prepareBase()
    // 产品共创群 18 人，这条规则管不到它
    roadmapDb.setState(({ matchAttrs }) => ({ matchAttrs: { ...matchAttrs, [groupId]: { ...matchAttrs[groupId], member_count: 18 } } }))
    for (const group of [walkthrough, suppliers, operations, allHands]) addConversation({ ...group, kind: "group" })
    // 规则生效之前：全员通知群里已经有一份草稿，产品运营大群正在处理
    mentionIn(allHands, { id: "all-hands-before", sender: "许清", text: "@林岚 新版登录页的评审结论，方便在群里同步一下吗？", minutes: 9 })
    const running = mentionIn(operations, { id: "operations-running", sender: "陈曦", text: "@林岚 登录页改版的数据口径，按哪一版算？", minutes: 1 })
    if (running) Object.assign(running, { status: "processing", action_plan: undefined, reply_draft: undefined })
    setScriptConversationRule(quietRule, stepIndex >= 2)
    if (stepIndex >= 2) mentionIn(allHands, { id: "all-hands-after", sender: "许清", text: "@林岚 评审纪要也发一份？", minutes: 2 })
    setScriptUi({
      ruleEditor: stepIndex <= 1 ? { rule: quietRule, previewed: stepIndex === 1 } : undefined,
      selectedConversations: stepIndex === 3 ? [allHandsId, operationsId] : undefined,
    })
  },
} satisfies RoadmapScript

export const devStandDraft = { name: "研发 Stand", description: "跟进支付相关的联调和排期。", character: "data" as const }

const paymentRule: ConversationRule = {
  id: scriptPaymentRuleId, name: "支付群先不处理", enabled: true,
  when: { any: [{ kinds: ["group"], title_contains: ["支付"] }] },
  admission: { action: "create", template: { standId: scriptDevStandId, senderScope: "none" } },
}
const bigGroupRule: ConversationRule = {
  id: scriptBigGroupRuleId, name: "大群不建立", enabled: true,
  when: { any: [{ kinds: ["group"], member_count_gte: 200 }] }, admission: { action: "skip" },
}

const reconciliation: ScriptGroup = { conversation_id: "payment-reconciliation", title: "支付对账群", member_count: 18 }
const gateway: ScriptGroup = { conversation_id: "payment-gateway", title: "支付网关群", member_count: 24 }
/** 平台没给人数：按名字能建立，按人数选的时候判不了 */
const integration: ScriptGroup = { conversation_id: "payment-integration", title: "支付联调群" }
export const paymentGroupIds = [reconciliation, gateway, integration].map(({ conversation_id }) => `sub-${conversation_id}`)
const reconciliationRoute = `/subscriptions/${paymentGroupIds[0]}`
/** 选出要开始处理的：支付相关、50 人以内 */
const smallPaymentGroups: RuleClause = { kinds: ["group"], title_contains: ["支付"], member_count_lte: 50 }

const newGroupsScript = {
  id: "new-groups",
  name: "新来的群照规矩办",
  subtitle: "场景 12 · 新群建不建立、先不先处理，由你定的规则说了算",
  goal: "新群来了照规矩建好，准备好了再一起开始处理。",
  trigger: "支付项目陆续拉群，每个群里都有人 @ 你；同时还有几百人的通知群。",
  outcome: "支付群都建好、交给研发 Stand，看过预览后一起开始处理；大群没有建立，写明是哪条规则。",
  track: "roadmap",
  route: "/conversation-defaults",
  steps: [
    { title: "建一条规则", caption: "在对话规则里写：群名含「支付」的新群，建立但先不处理，交给研发 Stand。",
      plot: "建立和处理是两件事：先把群收进来，Stand 等你点了开始才动。", operation: "点新建规则，填条件，选建立但先不处理，交给研发 Stand。", route: "/conversation-defaults" },
    { title: "新群来了", caption: "支付对账群里有人 @ 你，对话自动建好、交给研发 Stand；它没有被唤醒，委托执行也关着。",
      plot: "消息照常同步，连引发建立的那条 @ 也不处理。", operation: "看 CC 面板：先不处理，委托执行写着默认关闭。", route: `${reconciliationRoute}?side=cc` },
    { title: "再建一条", caption: "200 人以上的群不建立。预览写明：已有的对话不受影响，人数查不到的新群也先不建立。",
      plot: "建不建立只管以后的新对话；从上往下看，支付那条在前，先说了算。", operation: "点新建规则，填 200 人以上，选不建立，看预览。", route: "/conversation-defaults" },
    { title: "没有建立的", caption: "全员通知群有 312 人，被规则挡下；供应商沟通群查不到人数，先不建立。两种分开写。",
      plot: "判不了的不猜：下次看到再判，确实要的自己建立。", operation: "看「未自动建立的对话」，每行都能建立对话。", route: "/conversation-defaults" },
    { title: "选出支付群", caption: "支付群陆续建好了三个。按名字含「支付」、50 人以内选出两个；支付联调群人数未知，不选中，单独列出。",
      plot: "和对话规则用同一套条件，由后端判定。", operation: "点多选对话，再点按条件选。", route: reconciliationRoute },
    { title: "看预览", caption: "两个群都从先不处理变成有人 @ 我时触发，委托执行仍然关着。",
      plot: "应用的就是列出来的这一份；之后被单独改过的会跳过，不覆盖。", operation: "点开始处理，核对每个群会变成什么。", route: reconciliationRoute },
    { title: "开始处理", caption: "支付对账群里又有人 @ 你，研发 Stand 起草了回复，等你批准；之前那条没有回头处理。",
      plot: "没选中的支付联调群还是先不处理。", operation: "看气泡里的草稿。", route: reconciliationRoute },
  ],
  apply(stepIndex: number) {
    prepareBase()
    ensureScriptStand(scriptDevStandId, devStandDraft)
    // 放上去的排在最前，所以后建的先放：支付那条在前
    setScriptConversationRule(bigGroupRule, stepIndex >= 3)
    setScriptConversationRule(paymentRule, stepIndex >= 1)
    if (stepIndex >= 1) mentionIn(reconciliation, { id: "payment-first", sender: "周杨", text: "@林岚 对账接口下周联调，排期帮忙确认一下？", minutes: 8 })
    if (stepIndex >= 3) {
      mentionIn(allHands, { id: "skipped-all-hands", sender: "许清", text: "@林岚 请确认一下参会名单。", minutes: 5 })
      mentionIn(suppliers, { id: "skipped-suppliers", sender: "陈曦", text: "@林岚 报价单发你了。", minutes: 4 })
    }
    if (stepIndex >= 4) {
      mentionIn(gateway, { id: "payment-gateway-first", sender: "陈曦", text: "@林岚 网关超时的阈值定多少？", minutes: 3 })
      mentionIn(integration, { id: "payment-integration-first", sender: "周敏", text: "@林岚 联调环境准备好了。", minutes: 2 })
    }
    if (stepIndex >= 6) {
      startConversations(paymentGroupIds.slice(0, 2), "others")
      mentionIn(reconciliation, { id: "payment-second", sender: "周杨", text: "@林岚 对账接口的排期定了吗？" })
    }
    setScriptUi({
      ruleEditor: stepIndex === 0 ? { rule: paymentRule, previewed: false } : stepIndex === 2 ? { rule: bigGroupRule, previewed: true } : undefined,
      selectedConversations: stepIndex === 4 ? [] : stepIndex === 5 ? paymentGroupIds.slice(0, 2) : undefined,
      batchDialog: stepIndex === 4 ? { filter: smallPaymentGroups } : stepIndex === 5 ? { preview: { kind: "start", scope: "others" } } : undefined,
    })
  },
} satisfies RoadmapScript

export const scenarioScripts: RoadmapScript[] = [
  activityScript, tuneScript, firstContactScript, nameStandScript, launcherScript, newStandScript, prepScript, knowledgeScript, quietGroupsScript, newGroupsScript,
]
