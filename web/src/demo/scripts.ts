import { concepts } from "./concepts"
import { scenarios } from "./scenarios"
import routineText from "./routine-reply.script.json"
import {
  addDemoConversation, createReplyPlan, createRound, createSubscription, demoEvent, demoItem,
  demoMessage, demoNow, demoSelf, markDemoSent, removeDemoConversation,
} from "./data"
import type { ActionPlanAction, InboxItem } from "@/types/api"
import type { DemoScript, DemoScriptText, DemoState } from "./types"

const pickupNotice = "《撤展通知》明天 16:00 起，凭取件码到东门领取参展作品。"
const pickupReply = "明天 16:00 起，凭取件码到东门领。"

export function createPickupPlan(round: InboxItem, extraActions: ActionPlanAction[] = []) {
  createReplyPlan(round, pickupReply, extraActions)
  round.action_plan!.actions.find(action => action.type === "reply")!.review_basis = pickupNotice
}

const routineMutations: Record<string, (state: DemoState) => void> = {
  prepareRoutineInbox(state) {
    removeDemoConversation(state, "sub-product")

    const subscription = createSubscription("sub-zhou", "周杨")
    subscription.source = { type: "user", target: "周杨", target_open_id: "demo-open-zhou", conversation_id: "cid-zhou", profile: "" }
    // 自动建立的私聊：接管 CC 照「新私聊」的默认规则，交给这个对话自己的 Stand。
    addDemoConversation(state, subscription)
    const notice = demoMessage("pickup-notice", demoSelf.name, pickupNotice, 8)
    notice.conversation_id = subscription.source.conversation_id
    state.messages[subscription.id].messages.push(notice)
  },
  requireApproval(state) {
    // 外发方式写在接管 CC 的边界里。
    const rule = state.cc.find((entry) => entry.id === "cc-sub-zhou")!
    rule.boundary = { ...rule.boundary, send_policy: "approval" }
  },
  receiveMessage(state) {
    const subscription = state.subscriptions.find((entry) => entry.id === "sub-zhou")!
    const round = createRound(state, subscription, "round-routine-reply", "周杨", "明天想早点去取照片，最早几点能领？在哪儿领，要带什么？", 0)
    round.message.conversation_id = subscription.source.conversation_id
    state.inbox.push(round)
    state.messages[subscription.id].messages.push(round.message)
  },
  processMessage(state) {
    const round = demoItem(state, "round-routine-reply")
    round.status = "processing"
    round.decision = { action: "reply", reasoning: "根据单聊中转发的《撤展通知》核对取件安排。", reply_draft: "" }
    round.events = [demoEvent("text", "正在核对《撤展通知》里的取件时间和地点…", { role: "proxy", done: false })]
  },
  organizeRoutineDraft(state) {
    const round = demoItem(state, "round-routine-reply")
    round.status = "draft"
    round.decision = { action: "reply", reasoning: "取件安排以这段对话里的《撤展通知》为准。", reply_draft: pickupReply }
    round.execution_result = "取件时间、地点和凭证已核对。"
    round.events = [demoEvent("text", pickupNotice, { role: "proxy" }), demoEvent("result", round.execution_result)]
    createPickupPlan(round)
    round.updated_at = demoNow()
  },
  approveRoutineReply(state) {
    const round = demoItem(state, "round-routine-reply")
    markDemoSent(round)
    round.events = [...(round.events || []), demoEvent("result", "回复已发送。")]
    round.updated_at = demoNow()
  },
}

function hydrateScript(text: DemoScriptText, mutations: Record<string, (state: DemoState) => void>): DemoScript {
  return {
    ...text,
    steps: text.steps.map((step) => {
      const apply = mutations[step.mutation]
      if (!apply) throw new Error(`Unknown demo mutation: ${step.mutation}`)
      return {
        title: step.title,
        focus: step.focus,
        caption: step.caption,
        plot: step.plot,
        route: step.route,
        operation: step.operation,
        decision: step.decision,
        apply,
      }
    }),
  }
}

export const routineReplyText = routineText as DemoScriptText
export const routineReplyScript = hydrateScript(routineReplyText, routineMutations)
export const demoScripts = [routineReplyScript, ...scenarios, ...concepts.map(({ script }) => script)]
