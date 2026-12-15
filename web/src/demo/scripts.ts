import { scenarios } from "./scenarios"
import routineText from "./routine-reply.script.json"
import { createRound, createSubscription, demoEvent, demoItem, demoNow, createReplyPlan, markDemoSent } from "./data"
import type { DemoScript, DemoScriptText, DemoState } from "./types"

const routineMutations: Record<string, (state: DemoState) => void> = {
  prepareRoutineInbox(state) {
    state.inbox = []

    const subscription = createSubscription("sub-zhou", "周杨")
    subscription.source = { type: "user", target: "周杨", target_open_id: "demo-open-zhou", conversation_id: "cid-zhou", profile: "" }
    subscription.default_subscription_kind = "direct"
    subscription.session_work_dir = "~/GitProjects/product-demo"
    state.subscriptions.push(subscription)
    state.messages[subscription.id] = { messages: [], pending: [], has_more: false }
    state.memory[subscription.id] = {}
    state.dreams[subscription.id] = []
  },
  requireApproval(state) {
    const subscription = state.subscriptions.find((entry) => entry.id === "sub-zhou")!
    subscription.send_policy = "approval"
  },
  receiveMessage(state) {
    const subscription = state.subscriptions.find((entry) => entry.id === "sub-zhou")!
    const round = createRound(subscription, "round-routine-reply", "周杨", "林岚，新版登录页今天能进入评审吗？麻烦确认一下。", 0)
    round.message.conversation_id = "cid-zhou"
    state.inbox.push(round)
    state.messages[subscription.id] = { messages: [round.message], pending: [round], has_more: false }
  },
  processMessage(state) {
    const round = demoItem(state, "round-routine-reply")
    round.status = "processing"
    round.decision = { action: "reply", reasoning: "周杨询问评审时间，需要核对安排后回复。", reply_draft: "" }
    round.events = [demoEvent("text", "正在核对今天的评审安排…", { role: "proxy", done: false })]
  },
  organizeRoutineDraft(state) {
    const round = demoItem(state, "round-routine-reply")
    round.status = "draft"
    round.decision = { action: "reply", reasoning: "评审时间已有明确安排，可以直接回复。", reply_draft: "可以，今天 16:00 评审，我会提前发会议链接。" }
    round.execution_result = "已根据评审安排组织一条简洁回复。"
    round.events = [demoEvent("text", "评审时间已有明确安排，可以直接回复。", { role: "proxy" }), demoEvent("result", round.execution_result)]
    createReplyPlan(round, "可以，今天 16:00 评审，我会提前发会议链接。")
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
export const demoScripts = [routineReplyScript, ...scenarios]
