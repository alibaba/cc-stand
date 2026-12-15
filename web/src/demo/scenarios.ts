import support from "./group-support.script.json"
import review from "./code-review.script.json"
import approval from "./approval-routing.script.json"
import todo from "./personal-todo.script.json"
import handoff from "./agent-handoff.script.json"
import { createReplyPlan, createRound, createSubscription, demoEvent, demoMessage, demoSelf, markDemoSent } from "./data"
import type { DemoScript, DemoScriptText, DemoState } from "./types"

type Frame = DemoScriptText["steps"][number] & {
  decision: string
  incoming?: string
  history?: string
  self?: string
  instruction?: string
  direct?: string
  manager?: boolean
  sent?: string
  approve?: boolean
  todo?: string
  completeTodo?: boolean
  memory?: string
  waiting?: boolean
  queued?: boolean
  done?: boolean
}

interface Scenario extends Omit<DemoScriptText, "steps"> {
  conversation: string
  sender: string
  rules: string
  steps: Frame[]
}

function addConversation(state: DemoState, scene: Scenario, manager = false) {
  const id = manager ? "sub-manager" : "sub-" + scene.id
  const sub = createSubscription(id, manager ? "cc-stand 助手" : scene.conversation)
  const group = manager || scene.id === support.id
  sub.source = { type: group ? "group" : "user", target: sub.name, target_open_id: id, conversation_id: "cid-" + id, profile: "" }
  sub.trigger_scope = manager ? "me" : "others"
  sub.trigger_keywords = group && !manager ? ["{me}"] : []
  sub.agent_role = manager ? "global" : "standard"
  if (manager) sub.send_policy = "auto"
  sub.rules = sub.execution_rules = manager ? "按本人要求查找待办和来源对话，完成前先征求本人确认。" : scene.rules
  sub.reply_rules = "仅根据已核实的信息回复。"
  state.subscriptions.push(sub)
  state.messages[id] = { messages: [], pending: [], has_more: false }
  state.memory[id] = scene.id === support.id ? { "AGENTS.md": "# 答疑群排查手册\n\n" + scene.rules } : {}
  state.dreams[id] = []
  return sub
}

function applyFrame(state: DemoState, scene: Scenario, frame: Frame, index: number) {
  const sub = state.subscriptions.find(s => frame.route === "/subscriptions/" + s.id) ?? addConversation(state, scene, frame.manager)
  const messages = state.messages[sub.id].messages
  const sender = frame.manager ? demoSelf.name : scene.sender
  const key = scene.id + "-" + index
  // 跳步时一次性生成多轮对话，给每一幕留出独立的时间段。
  const at = Date.now() - (scene.steps.length - index) * 60000
  const time = new Date(at).toISOString()
  const finish = (entry: DemoState["inbox"][number]) => {
    markDemoSent(entry)
    entry.sent_at = time
    const created = entry.action_attempts?.find(action => action.type === "todo_create")
    if (created) created.resource_id = "todo-1042"
  }
  const append = (name: string, text: string) => {
    const message = demoMessage(key + "-" + messages.length, name, text)
    message.conversation_id = sub.source.conversation_id
    message.create_time = time
    message.create_time_unix_milli = at
    messages.push(message)
    return message
  }
  if (frame.direct) {
    const item = createRound(sub, key, demoSelf.name, frame.direct, 0)
    item.message = append(demoSelf.name, frame.direct)
    item.messages = [item.message]
    item.triggered_message_ids = []
    item.direct = true
    item.reply_draft = frame.direct
    item.created_at = item.updated_at = time
    finish(item)
    const pending = state.inbox.at(-1)
    if (pending?.subscription_id === sub.id && pending.status === "queued") {
      pending.status = "ignored"
      pending.decision = { action: "ignore", reasoning: frame.decision }
      pending.updated_at = time
    }
    state.inbox.push(item)
    return
  }
  if (frame.history) append(sender, frame.history)
  if (frame.self) append(demoSelf.name, frame.self)
  if (frame.memory) state.memory[sub.id]["MEMORY.md"] = frame.memory
  if (frame.incoming || index === 0) {
    const previous = state.inbox.at(-1)
    if (previous?.status === "draft") finish(previous)
    else if (previous && previous.status !== "sent") previous.status = "ignored"
    const item = createRound(sub, key, frame.incoming ? sender : demoSelf.name, frame.incoming ?? scene.goal, 0)
    item.created_at = item.updated_at = item.message.create_time = new Date(at + 1000).toISOString()
    item.message.create_time_unix_milli = at + 1000
    item.message.conversation_id = sub.source.conversation_id
    messages.push(item.message)
    state.inbox.push(item)
  }
  if (frame.queued) return
  const item = state.inbox.at(-1)!
  if (frame.instruction) item.instructions = [{ at: new Date(at + 1500).toISOString(), content: frame.instruction, owner_authored: true }]
  if (frame.approve) {
    finish(item)
    item.execution_result = frame.decision
    item.events = [demoEvent("result", frame.decision, { at: time })]
    return
  }
  const reply = frame.draft ?? frame.sent
  item.status = reply ? "draft" : frame.waiting ? "pending_reply" : frame.done ? "ignored" : "processing"
  item.decision = { action: reply ? "reply" : frame.done ? "ignore" : "execute", reasoning: frame.decision, reply_draft: reply }
  item.events = [demoEvent("text", frame.plot, { role: "proxy", at: time }), demoEvent("result", frame.decision, { at: new Date(at + 2000).toISOString() })]
  item.execution_result = frame.plot
  if (reply) {
    const original = frame.completeTodo ? state.inbox.flatMap(entry => entry.action_attempts ?? [])
      .find(attempt => attempt.type === "todo_create" && attempt.status === "sent") : undefined
    if (frame.completeTodo && !original?.resource_id) throw new Error("Missing demo todo receipt")
    createReplyPlan(item, reply, frame.todo ? [{
      action_id: key + "-todo", type: "todo_create", ref: "todo", title: frame.todo,
      background: `来源：单聊「${sub.name}」\n发起人：${sender}\n背景：明天联调前需要测试账号，以方晴确认登录成功为准。`,
      assignee: { kind: "self" },
    }] : original ? [{
      action_id: key + "-done", type: "todo_done", ref: "todo", title: scene.steps.find(step => step.todo)?.todo,
      target: { task_id: original.resource_id }, done: true,
    }] : [])
    item.action_plan!.actions.find(action => action.type === "reply")!.review_basis = frame.decision
    if (frame.manager) item.action_plan!.force_draft = false
    if (frame.sent) finish(item)
  }
}

function scenario(scene: Scenario): DemoScript {
  return {
    ...scene,
    setup(state) {
      state.inbox = []
      state.executionSessions = []
      state.missions = []
      state.subscriptions = state.subscriptions.filter(s => s.id === "sub-direct")
    },
    steps: scene.steps.map((frame, index) => ({
      ...frame,
      compose: frame.focus === "agentButton" ? scene.steps[index + 1].instruction
        : frame.focus === "directButton" ? scene.steps[index + 1].direct : undefined,
      apply: (state) => applyFrame(state, scene, frame, index),
    })),
  }
}

export const scenarios = [handoff, todo, support, review, approval].map(scenario)
