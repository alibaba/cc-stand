import { setupPhoto } from "./conceptChat"
import { createRound, demoEvent, demoMessage, demoSelf } from "./data"
import { approveExhibitTodo, installTodos, todoTitle } from "./eventTodos"
import type { DemoScript, DemoState } from "./types"

const groupId = "sub-photo"
const conversation = "/subscriptions/" + groupId
const timerEditor = conversation + "?side=cc&rule=cc-brief"
const timerPrompt = "核对今天最后一次通知，只向我汇报要交什么、几点截止。"
const report = "明天 17:00 前交 80 字展签简介。中午的截止时间已作废。"

// 两幕用同一个本地周四、周五，待办页用浏览器时钟判断逾期。
function photoTime(day: 4 | 5, hour: number, minute = 0) {
  const date = new Date()
  const thursday = (4 - date.getDay() + 7) % 7
  date.setDate(date.getDate() + thursday + day - 4)
  date.setHours(hour, minute, 0, 0)
  return date.toISOString()
}

function notices(state: DemoState) {
  const { group } = setupPhoto(state)
  const messages = state.messages[group.id].messages
  for (const [id, minute, content] of [
    ["brief-first", 0, "周五中午前交展签简介。"],
    ["brief-correction", 20, "截止时间延至周五 17:00，每人交一份 80 字简介。"],
  ] as const) {
    const at = photoTime(4, 16, minute)
    messages.push({
      ...demoMessage(id, "小满", content), conversation_id: group.source.conversation_id,
      create_time: at, create_time_unix_milli: Date.parse(at),
    })
    group.last_active_at = at
  }
}

// 定时、插件两种轮次有独立的来源消息，不向群聊的收信记录追加内容。
function eventRound(state: DemoState, id: string, ccId: string, messageId: string, sender: string, content: string, at: string) {
  const group = state.subscriptions.find(sub => sub.id === groupId)!
  const turn = createRound(state, group, id, sender, content, 0)
  turn.stand_id = "xiaolan"
  turn.cc_id = ccId
  turn.cc_stacked = true
  turn.created_at = turn.updated_at = at
  Object.assign(turn.message, {
    id: messageId, open_message_id: messageId, conversation_id: group.source.conversation_id,
    create_time: at, create_time_unix_milli: Date.parse(at),
  })
  turn.triggered_message_ids = []
  turn.status = "pending_reply"
  state.inbox.push(turn)
  return turn
}

export const timedBrief: DemoScript = {
  id: "timed-brief",
  name: "Proactive & Always-On",
  subtitle: "不止于主动，更要始终在线",
  goal: "让小岚在周四傍晚核对最后一条通知。",
  trigger: "摄影群更正了展签简介的截止时间。",
  outcome: "18:00 收到私下汇报，群里没有新回帖。",
  setup: notices,
  steps: [
    {
      title: "两条通知", focus: "briefNotice", route: conversation,
      plot: "小满把交展签简介的时间从中午推迟到了下午。",
      caption: "以 16:20 的更正为准。",
      operation: "对比两条通知的截止时间。",
      apply() {},
    },
    {
      title: "只执行一次", focus: "briefTimer", route: timerEditor,
      plot: "摄影群里加一条定时 CC，交给小岚。",
      caption: "选「仅一次」，设为周四 18:00。",
      operation: "在「CC → + Stand」里选小岚，按时间触发。只汇报，不对外发消息。",
      apply(state) {
        const at = photoTime(4, 18)
        state.cc.push({
          id: "cc-brief", stand_id: "xiaolan", folder: "摄影群", state: "active",
          source: { kind: "timer", ref: groupId }, when: { schedule: { once_at: at } },
          prompt: timerPrompt, next_at: at, boundary: { allowed_actions: [], send_policy: "approval" },
        })
      },
    },
    {
      title: "核对下次执行时间", focus: "briefNext", route: timerEditor,
      plot: "按约定时间私下汇报，保留群聊原样。",
      caption: "核对执行时间和汇报对象。",
      operation: "核对「下次执行」和「要求」，保持后台服务运行。",
      apply() {},
    },
    {
      title: "18:00，群里没有新消息", focus: "briefReport", route: conversation,
      plot: "定时 CC 唤起小岚，汇报留在原对话里。",
      caption: "到点私下汇报，群里没有新回帖。",
      operation: "对照 16:20 的更正，核实交什么、几点截止。",
      apply(state) {
        const timer = state.cc.find(rule => rule.id === "cc-brief")!
        const at = timer.next_at!
        delete timer.next_at
        timer.disabled_reason = "已结束"
        const turn = eventRound(state, "brief-report", timer.id, "proactive-timer-1", "定时 CC", timerPrompt, at)
        turn.timer_due_at = at
        turn.reply_draft = report
        turn.events = [demoEvent("result", report, { at })]
      },
    },
    {
      title: "核对汇报记录", focus: "briefActivity", route: conversation + "?side=activity",
      plot: "这次汇报已经完成，群里仍只有小满的两条通知。",
      caption: "在「动态」核对汇报时间和内容。",
      operation: "对照汇报时间和内容，单次规则的「已结束」仅表示没有下次计划。",
      apply() {},
    },
  ],
}

export const todoEvent: DemoScript = {
  id: "todo-event",
  name: "插件生态",
  subtitle: "一千个人，一千个替身",
  goal: "把摄影群的约定记入个人待办，临期时私下提醒。",
  trigger: "展签简介周五 17:00 截止。",
  outcome: "只在待办尚未完成时提醒，不向群里发消息。",
  setup: notices,
  steps: [
    {
      title: "把临期检查交给小岚", focus: "todoTrigger", route: "/plugins",
      plot: "待办插件已启用，允许小岚使用。",
      caption: "打开「配置触发器 CC」，设置提前量。",
      operation: "在「哪些 Stand 能用」确认小岚。选择「待办快到期时」，提前 10 分钟，仅私下汇报。",
      apply: installTodos,
    },
    {
      title: "只建待办，不发群消息", focus: "todoPlan", route: conversation,
      plot: "把展签要求记入个人待办。",
      caption: "核对「创建待办」，批准后执行。",
      operation: "在消息 CC 的「边界」勾选「待办」，外发选「请求批准」。交给小岚后核对执行人和截止时间。",
      apply(state) {
        state.cc.push({
          id: "cc-photo-todo", stand_id: "xiaolan", folder: "摄影群", state: "active",
          source: { kind: "conversation", ref: groupId }, when: { trigger_scope: "none" },
          boundary: { allowed_actions: ["todo_create", "todo_update", "todo_done"], send_policy: "approval" },
        })
        const group = state.subscriptions.find(sub => sub.id === groupId)!
        const turn = createRound(state, group, "exhibit-todo", demoSelf.name, "", 0)
        turn.stand_id = "xiaolan"
        turn.cc_id = "cc-photo-todo"
        turn.cc_stacked = true
        turn.console_origin = turn.control_only = true
        turn.message = { id: "", open_message_id: "", content: "" }
        turn.messages = []
        turn.triggered_message_ids = []
        turn.created_at = photoTime(4, 18, 1)
        turn.updated_at = photoTime(4, 18, 2)
        turn.instructions = [{ at: turn.created_at, owner_authored: true, content: "给我建一条个人待办，周五 17:00 前提交 80 字展签简介。别在群里回复。" }]
        turn.status = "draft"
        turn.decision = { action: "execute", reasoning: "只创建个人待办，不发群消息。" }
        turn.events = [demoEvent("result", "已拟好个人待办，等待批准。", { at: turn.updated_at })]
        turn.action_plan = {
          item_id: turn.id, revision: 2, plan_id: "photo-01", plan_hash: "photo-plan", force_draft: true,
          actions: [{
            action_id: "create", type: "todo_create", ref: "todo", title: todoTitle,
            due_at: photoTime(5, 17), assignee: { kind: "self" },
          }],
        }
        turn.action_attempts = [{ plan_id: turn.action_plan.plan_id, action_id: "create", type: "todo_create", payload_hash: "photo-create", status: "pending" }]
        state.inbox.push(turn)
      },
    },
    {
      title: "核对个人待办", focus: "todoOpen", route: "/plugins/todos",
      plot: "批准后，待办保留了最后一次通知里的截止时间。",
      caption: "核对周五 17:00 截止的待办。",
      operation: "查看「提交 80 字展签简介」。标记完成只更新待办状态。",
      apply(state) {
        approveExhibitTodo(state, state.inbox.at(-1)!)
      },
    },
    {
      title: "临期事件唤起小岚", focus: "todoEvent", route: "/",
      plot: "周五 16:50，这件待办仍未完成，进入了提前 10 分钟的检查窗口。",
      caption: "提前十分钟，检查未完成的待办。",
      operation: "核对「触发内容」中的标题和截止时间。插件检查与钉钉自带的提醒各自设置。",
      apply(state) {
        const task = state.todoDemo!.tasks[0]
        const trigger = state.cc.find(rule => rule.id === "cc-todo-due")!
        const at = photoTime(5, 16, 50)
        const message = `待办临近截止（周五 17:00）：「${task.title}」`
        const turn = eventRound(state, "todo-alert", trigger.id, "plugin-event-1", "插件触发", message, at)
        turn.subscription_id = "standchat_xiaolan"
        turn.subscription = "插件触发 · 小岚"
        turn.message.conversation_id = ""
        turn.reply_draft = "展签简介还没勾选完成，17:00 截止。"
        turn.events = [demoEvent("result", turn.reply_draft, { at })]
      },
    },
    {
      title: "交完后勾选完成", focus: "todoCompleted", route: "/plugins/todos",
      plot: "提交展签简介后，回到待办勾选完成。",
      caption: "在「已完成」查看原记录。",
      operation: "勾选完成只更新待办状态，仍需另行提交简介。",
      apply(state) {
        state.todoDemo!.tasks[0].done = true
      },
    },
  ],
}
