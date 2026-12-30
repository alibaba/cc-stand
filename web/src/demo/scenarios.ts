import support from "./group-support.script.json"
import review from "./code-review.script.json"
import approval from "./approval-routing.script.json"
import todo from "./personal-todo.script.json"
import handoff from "./agent-handoff.script.json"
import registration from "./registration.script.json"
import { installTodoPlugin } from "./eventTodos"
import { addDemoConversation, createReplyPlan, createRound, createSubscription, demoEvent, demoMessage, demoSelf, markDemoSent, removeDemoConversation } from "./data"
import type { DemoScript, DemoScriptText, DemoState } from "./types"

type Frame = DemoScriptText["steps"][number] & {
  decision: string
  incoming?: string
  history?: string
  notices?: string[]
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
  // 一人群绑定了全局 Stand：只有自己发的消息触发，外发替我决定。
  // 其余对话交给自己的 Stand，剧本里的规则写在接管 CC 的「要求」里，群聊只处理别人的 @。
  const cc = addDemoConversation(state, sub, manager ? {
    stand_id: "root", when: { trigger_scope: "me" }, prompt: "按本人转来的反馈核对待办。仅有一条匹配时才提议完成，执行前先出草稿。",
    boundary: { allowed_actions: ["reply", "todo_create", "todo_update", "todo_done"], send_policy: "auto" },
  } : {
    when: { trigger_scope: scene.id === registration.id ? "none" : "others", ...(group ? { trigger_keywords: ["{me}"] } : {}) },
    prompt: scene.rules,
    ...([registration.id, support.id, review.id, handoff.id].includes(scene.id)
      ? { boundary: { allowed_actions: ["reply"], send_policy: "approval" as const } } : {}),
  })
  if (scene.id === approval.id) {
    // 审批结果由外部系统发回，Stand 只向本人汇报。
    cc.boundary = { allowed_actions: [], send_policy: "approval" }
  }
  if (scene.id === todo.id && !manager) {
    // 插件页只能给已命名的 Stand 授权，给方晴单聊的 Stand 起名后保留其对话身份。
    const stand = state.stands.find(entry => entry.id === cc.stand_id)!
    const oldGuide = stand.path + "/AGENTS.md"
    stand.name = stand.path = "联调助手"
    delete stand.placeholder
    state.files[stand.path + "/AGENTS.md"] = { ...state.files[oldGuide], content: scene.rules }
    delete state.files[oldGuide]
    cc.boundary = { allowed_actions: ["reply", "todo_create", "todo_update", "todo_done"], send_policy: "approval" }
    installTodoPlugin(state, [stand.id, "root"])
  }
  return sub
}

// 播放和手动批准都依据同一张执行回执更新待办列表。
export function syncPersonalTodo(state: DemoState, item: DemoState["inbox"][number]) {
  const tasks = state.todoDemo?.tasks
  if (!tasks || !item.id.startsWith("personal-todo-")) return
  const attempt = item.action_attempts?.find(a => a.status === "sent" && (a.type === "todo_create" || a.type === "todo_done"))
  if (!attempt) return
  const action = item.action_plan?.actions.find(a => a.action_id === attempt.action_id)
  if (!action) return
  delete attempt.remote_message_id
  if (action.type === "todo_create") {
    attempt.resource_id = "todo-1042"
    if (!tasks.some(task => task.id === attempt.resource_id)) {
      tasks.push({ id: attempt.resource_id, title: action.title!, done: false })
    }
  } else {
    const task = tasks.find(task => task.id === action.target?.task_id)
    if (task) {
      task.done = true
      attempt.resource_id = task.id
    }
  }
}

function applyFrame(state: DemoState, scene: Scenario, frame: Frame, index: number) {
  // 路由里可以带对话侧栏的参数（?side=cc&rule=…），认对话只看路径。
  const sub = state.subscriptions.find(s => frame.route.split("?")[0] === "/subscriptions/" + s.id) ?? addConversation(state, scene, frame.manager)
  const messages = state.messages[sub.id].messages
  const sender = frame.manager ? demoSelf.name : scene.sender
  const key = scene.id + "-" + index
  // 跳步时一次性生成多轮对话，给每一幕留出独立的时间段。
  const at = Date.now() - (scene.steps.length - index) * 60000
  const time = new Date(at).toISOString()
  const finish = (entry: DemoState["inbox"][number]) => {
    markDemoSent(entry)
    entry.sent_at = time
    if (scene.id === todo.id) syncPersonalTodo(state, entry)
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
    const item = createRound(state, sub, key, demoSelf.name, frame.direct, 0)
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
  if (frame.notices) {
    // 先展示原始对话，等本人主动交办后才有 Stand 轮次。
    frame.notices.forEach(text => append(sender, text))
    append(sender, frame.incoming!)
    return
  }
  if (frame.history) append(sender, frame.history)
  if (frame.self) append(demoSelf.name, frame.self)
  // 这个对话的 Stand 自己记下的长期记忆，在它的「知识与技能」里能看到。
  if (frame.memory) {
    const own = state.stands.find(stand => stand.conversation_id === sub.id)!
    state.files[own.path + "/MEMORY.md"] = { content: "# 长期记忆\n\n- " + frame.memory + "\n", modified_at: time }
  }
  if (frame.instruction && !state.inbox.length) {
    const message = messages.at(-1)!
    const round = createRound(state, sub, key, sender, message.content, 0)
    round.message = message
    round.messages = [message]
    round.triggered_message_ids = [message.id]
    round.created_at = round.updated_at = time
    state.inbox.push(round)
  }
  if (frame.incoming || index === 0) {
    const previous = state.inbox.at(-1)
    if (previous?.status === "draft") finish(previous)
    else if (previous && previous.status !== "sent") previous.status = "ignored"
    const item = createRound(state, sub, key, frame.incoming ? sender : demoSelf.name, frame.incoming ?? scene.goal, 0)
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
    if (frame.manager) item.action_plan!.force_draft = !!frame.completeTodo
    if (frame.sent) finish(item)
  }
}

function scenario(scene: Scenario): DemoScript {
  return {
    ...scene,
    setup(state) {
      // 每个场景只留「我自己」和本场景的对话。
      state.subscriptions.filter(s => s.id !== "sub-direct").forEach(s => removeDemoConversation(state, s.id))
    },
    steps: scene.steps.map((frame, index) => ({
      ...frame,
      compose: frame.focus === "agentButton" ? scene.steps[index + 1].instruction
        : frame.focus === "directButton" ? scene.steps[index + 1].direct : undefined,
      apply: (state) => applyFrame(state, scene, frame, index),
    })),
  }
}

export const registrationScript = scenario(registration)
export const scenarios = [...[handoff, todo, support, review, approval].map(scenario), registrationScript]
