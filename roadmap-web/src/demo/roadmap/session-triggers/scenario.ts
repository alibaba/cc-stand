import type { RoadmapScript } from "../../types"
import { demoMessage, groupReviewMessageId, groupReviewRoundId } from "../../data"
import { routineReplyScript } from "../../scripts"
import { applyDemoScript } from "../../store"
import type { DemoState } from "../../types"
import { approveRound, processMessage, resetRounds, resetScriptState, setScriptRule } from "./backend"
import { reviewPreparation } from "./background"
import { reviewConversationId, reviewStandId, setScriptUi, type ConversationTrigger } from "./stands"

// 剧本「托付一件事」（场景 1、2）：在产品共创群把 @ 我的消息 CC 给 Stand，各个 Stand 独立起草，你批准后发出。
// 每一步由播放器驱动 mock 后端（建 CC、消息到达、处理、批准），页面只显示结果。

export const groupId = "sub-product"
export const groupRoute = `/subscriptions/${groupId}`
export const reviewRoute = `/subscriptions/${reviewConversationId}`
export const groupReviewRoundIds = [groupReviewRoundId, `${groupReviewRoundId}--research`, `${groupReviewRoundId}--conversation-${groupId}`]

/** 每个剧本每一步的起点：重新生成演示数据，作废旧的处理记录，复原上一个剧本的痕迹，收起剧本要求的界面状态 */
export function prepareBase({ groupMessage = false } = {}): DemoState {
  const state = applyDemoScript(routineReplyScript, 0)
  resetRounds()
  resetScriptState()
  setScriptUi({})
  state.inbox = state.inbox.filter(item => item.id !== groupReviewRoundId)
  // 背景：评审 Stand 今天在「产品评审」对话里做过会前准备
  const review = state.subscriptions.find(({ id }) => id === reviewConversationId)
  if (review) {
    review.name = reviewPreparation.session
    state.messages[review.id]?.messages.unshift(demoMessage("roadmap-preparation", "定时计划", reviewPreparation.result, 12))
  }
  const group = state.messages[groupId]
  if (group) {
    group.pending = group.pending.filter(item => item.id !== groupReviewRoundId)
    // 周杨在群里 @ 我的那条消息：剧本需要时才到达
    if (!groupMessage) group.messages = group.messages.filter(({ id }) => id !== groupReviewMessageId)
  }
  return state
}

/** 周杨 @ 我：按 CC 与本对话的 Stand 的触发器处理 */
export function processGroupMessage(state: DemoState) {
  const message = state.messages[groupId]?.messages.find(({ id }) => id === groupReviewMessageId)
  if (message) processMessage(groupId, message)
}

// 一条 CC 只交给一个 Stand：「有人 @ 我时」评审 Stand、资料 Stand 各一条
export const mentionRule: ConversationTrigger = {
  id: "mentions", standIds: [reviewStandId], enabled: true, condition: "mention", keywords: [], sendPolicy: "approval",
  instruction: "据走查结果和评审安排草拟回复。",
}
export const mentionResearchRule: ConversationTrigger = {
  id: "mentions-research", standIds: ["research"], enabled: true, condition: "mention", keywords: [], sendPolicy: "approval",
  instruction: "找出相关记录，列出链接。",
}

/** 剧本放上「有人 @ 我时」的两条 CC */
export function setMentionRules(present: boolean) {
  setScriptRule(groupId, mentionResearchRule, present)
  setScriptRule(groupId, mentionRule, present)
}

const steps = [
  { title: "打开 CC", caption: "在产品共创群打开 CC，看到本对话的 Stand 和已有的 CC。",
    plot: "群里每天有不少 @ 林岚的消息，她想把评审相关的交给 Stand。", operation: "点 CC 打开 CC 页。", route: `${groupRoute}?side=cc` },
  { title: "CC 给 Stand", caption: "新建 CC：有人 @ 我时交给评审 Stand，外发前请求批准；资料 Stand 也建一条。",
    plot: "一条 CC 交给一个 Stand；要几个 Stand 都处理，就建几条。", operation: "选交给谁、触发器、要求、边界，保存。", route: `${groupRoute}?side=cc&rule=${mentionRule.id}` },
  { title: "周杨 @ 我", caption: "周杨在群里问新版登录页今天能否进入评审。",
    plot: "这条消息同时符合这条 CC 和本对话的 Stand 自己的触发器。", operation: "消息到达，Stand 开始处理。", route: groupRoute },
  { title: "各自起草", caption: "评审 Stand、资料 Stand、本对话的 Stand 各出一份草稿，都等你批准。",
    plot: "每个被触发的 Stand 独立处理，按命中它的 CC 的边界办。", operation: "看每个气泡的依据和草稿，批准评审 Stand 的那份。", route: groupRoute },
  { title: "批准发送", caption: "评审 Stand 的回复发到群里。",
    plot: "气泡折叠为处理记录，标注由评审 Stand 代你发出；另外两份还在等你。", operation: "其余草稿可以无需回复。", route: groupRoute },
  { title: "看动态", caption: "在动态里看到这几件事和它们的状态。",
    plot: "待你处理的置顶，已发出的归入完成。", operation: "打开 CC 右段的动态。", route: `${groupRoute}?side=activity` },
]

export const delegateScript = {
  id: "delegate",
  name: "托付一件事",
  subtitle: "场景 1、2 · 在产品共创群把 @ 我的消息交给 Stand",
  goal: "把一类消息交给 Stand，外发前由你把关。",
  trigger: "周杨在产品共创群 @ 林岚。",
  outcome: "评审 Stand 代你发出回复，其余草稿留在动态里。",
  track: "roadmap",
  route: groupRoute,
  steps,
  apply(stepIndex: number) {
    const state = prepareBase({ groupMessage: stepIndex >= 2 })
    // 第 1 步保存这条 CC；第 2 步周杨的消息到达；第 3 步各自起草；第 4 步批准评审 Stand 的草稿
    setMentionRules(stepIndex >= 1)
    if (stepIndex >= 3) processGroupMessage(state)
    if (stepIndex >= 4) approveRound(groupId, groupReviewRoundId)
  },
} satisfies RoadmapScript

