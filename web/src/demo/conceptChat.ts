import type { RouteDecision } from "@/api/stands"
import type { InboxItem } from "@/types/api"
import {
  addDemoConversation, createReplyPlan, createRound, createSubscription, demoAgo, demoEvent,
  demoItem, demoMessage, demoNow, demoSelf, markDemoSent, removeDemoConversation,
} from "./data"
import type { DemoScript, DemoState } from "./types"

const directId = "sub-xiaoman"
const direct = `/subscriptions/${directId}`
const invitation = "《雨后码头》能参展吗？我们还想印在画册里。"
const request = "帮我拟个回复"
const limit = "只答应参展，画册等我确认"
export const photoReply = "可以参展。画册的事我再确认一下。"

function draft(item: InboxItem, text: string, reason: string) {
  item.status = "draft"
  item.updated_at = demoAgo(0.1)
  item.decision = { action: "reply", reasoning: reason, reply_draft: text }
  item.events = [demoEvent("result", reason, { at: item.updated_at })]
  createReplyPlan(item, text)
  item.action_plan!.actions[0].review_basis = reason
}

export const steerReply: DemoScript = {
  id: "steer-reply",
  name: "第三类气泡",
  subtitle: "IM 是替身的孵化器",
  goal: "在小满的对话里，单独交代 Stand 只答应参展。",
  trigger: invitation,
  outcome: "两次交代和草稿仅自己可见。对外只发送确认后的答复。",
  setup(state) {
    removeDemoConversation(state, "sub-product")
    const sub = createSubscription(directId, "小满")
    sub.source = { type: "user", target: sub.name, target_open_id: "open-小满", conversation_id: "cid-xiaoman", profile: "" }
    addDemoConversation(state, sub, {
      when: { trigger_scope: "none" },
      boundary: { allowed_actions: ["reply"], send_policy: "approval" },
    })
  },
  steps: [
    {
      title: "把问题交给 Stand",
      caption: "在原对话里，私下交办。",
      plot: "小满想把同一张照片用在展览和画册里。",
      operation: `输入「${request}」，点「交给 Stand」。`,
      focus: "agentButton",
      compose: request,
      route: direct,
      apply(state) {
        const message = demoMessage("invitation", "小满", invitation, 3)
        message.conversation_id = "cid-xiaoman"
        state.messages[directId].messages.push(message)
      },
    },
    {
      title: "趁它还在处理，补一句",
      caption: "处理中也能补充要求。",
      plot: "先同意参展，暂缓画册授权。",
      operation: `输入「${limit}」，再点「交给 Stand」。`,
      focus: "agentButton",
      compose: limit,
      route: direct,
      apply(state) {
        const sub = state.subscriptions.find(s => s.id === directId)!
        const [message] = state.messages[directId].messages
        const item = createRound(state, sub, "photo-reply", "小满", invitation, 1)
        item.message = message
        item.messages = [message]
        item.triggered_message_ids = [message.id]
        item.instructions = [{ at: item.created_at, content: request, owner_authored: true }]
        item.status = "processing"
        item.events = [demoEvent("text", "正在核对照片的两种用途。", { at: demoAgo(0.9), role: "proxy", done: false })]
        state.inbox.push(item)
      },
    },
    {
      title: "看看草稿",
      caption: "核对草稿，仍可修改。",
      plot: "Stand 收到补充，把参展和印刷分开回答。",
      operation: "核对草稿。点「批准发送」前，也可以选「无需回复」。",
      focus: "plan",
      draft: photoReply,
      route: direct,
      apply(state) {
        const item = demoItem(state, "photo-reply")
        item.instructions!.push({ at: demoAgo(0.5), content: limit, owner_authored: true })
        draft(item, photoReply, "已同意参展，画册还需另行确认。")
      },
    },
    {
      title: "确认发送",
      caption: "只发出确认后的答复。",
      plot: "参展已确认，画册授权仍待商量。",
      operation: "回看这轮处理过程，两次交代都留在这里。",
      focus: "receipt",
      route: direct,
      apply(state) {
        const item = demoItem(state, "photo-reply")
        markDemoSent(item)
        item.updated_at = demoNow()
      },
    },
  ],
}

export const xiaolan = { id: "xiaolan", name: "小岚", character: "creative", path: "小岚", parent_id: "root" }
export const guide = "小岚/AGENTS.md"
export const duty = "帮我核对照片的使用范围。"
const groupId = "sub-photo"
const ccId = "cc-photo-rights"
const groupRoute = `/subscriptions/${groupId}`
const editor = `${groupRoute}?side=cc&rule=${ccId}`
const activity = `${groupRoute}?side=activity`
const trigger = "有人征求使用我照片的许可，排除进度通知"
const news = "去年的画册已经寄出"
const permission = "可以把《雨后码头》印进今年的画册吗？"

export function setupPhoto(state: DemoState) {
  removeDemoConversation(state, "sub-product")
  const group = createSubscription(groupId, "摄影群")
  group.source.conversation_id = "cid-photo"
  group.source.target_open_id = "demo-photo"
  addDemoConversation(state, group)
  const stand = { ...xiaolan }
  state.stands.push(stand)
  state.files[guide] = { content: duty, modified_at: demoAgo(30) }
  return { stand, group }
}

export function assignPhotoRule(state: DemoState) {
  const { stand, group } = setupPhoto(state)
  state.config.default_router_agent = "codex"
  state.cc.push({
    id: ccId,
    stand_id: stand.id,
    folder: group.name,
    source: { kind: "conversation", ref: group.id },
    when: { trigger_scope: "others", semantic_trigger: { description: trigger } },
    prompt: "列出用途，没确认的先问我",
    boundary: { allowed_actions: ["reply"], send_policy: "approval" },
    state: "active",
    created_by: demoSelf.name,
  })
  return { stand, group }
}

function postNews(state: DemoState) {
  const message = demoMessage("photo-news", "小满", news, 3)
  message.conversation_id = "cid-photo"
  state.messages[groupId].messages.push(message)
}

function askPermission(state: DemoState) {
  const group = state.subscriptions.find(s => s.id === groupId)!
  const item = createRound(state, group, "photo-permission", "小满", permission, 1)
  item.cc_id = ccId
  item.stand_id = xiaolan.id
  item.cc_stacked = true
  item.message.conversation_id = group.source.conversation_id
  state.messages[groupId].messages.push(item.message)
  draft(item, "画册印刷的事，我再确认一下。", "尚未同意印刷。")
  state.inbox.push(item)
}

function declineReply(state: DemoState) {
  const item = demoItem(state, "photo-permission")
  item.status = "ignored"
  item.updated_at = demoNow()
}

// 后续剧本从同一段摄影群记录开始。
export function photoMessages(state: DemoState) {
  postNews(state)
  askPermission(state)
  declineReply(state)
}

export function semanticCcRouting(state: DemoState) {
  if (!state.cc.some(rule => rule.id === ccId)) return {}
  const decisions: RouteDecision[] = []
  for (const message of state.messages[groupId].messages) {
    if (message.id !== "msg-photo-news" && message.id !== "msg-photo-permission") continue
    const round = state.inbox.find(item => item.cc_id === ccId && item.message.id === message.id)
    const time = message.create_time_unix_milli!
    const elapsed = round ? 380 : 220
    decisions.push({
      id: `route-${message.id}`, message_id: message.id,
      message_at: time, at: time + elapsed, elapsed_ms: elapsed,
      status: round ? "matched" : "unmatched",
      stage: round ? "opened" : "closed",
      round_id: round?.id,
    })
  }
  return { semantic_trigger: true, routing: { [ccId]: decisions } }
}

export const semanticCc: DemoScript = {
  id: "semantic-cc",
  name: "CC",
  subtitle: "处处可 CC，每一次都是一份托付",
  goal: "把摄影群里征求照片使用许可的消息交给小岚。",
  trigger: "摄影群里接连发来寄送进度和照片授权请求。",
  outcome: "只处理授权请求，可选择不回复。",
  setup: assignPhotoRule,
  steps: [
    {
      title: "交给小岚",
      caption: "用一句话写明接手条件。",
      plot: "同样提到画册，只需处理征求许可的消息。",
      operation: `在摄影群打开「CC → + Stand」，选小岚和「收到消息 → 他人」，勾选「语义匹配」，填入「${trigger}」。`,
      focus: "semanticTrigger",
      route: editor,
      apply() {},
    },
    {
      title: "划定边界",
      caption: "可以拟稿，发送前需批准。",
      plot: "列出照片的用途，逐项确认授权范围。",
      operation: "在「边界」只允许回复，外发选「请求批准」，保存。",
      focus: "outbound",
      route: editor,
      apply() {},
    },
    {
      title: "一条进度通知",
      caption: "仅通知寄送进度，跳过。",
      plot: news,
      operation: "看摄影群里的第一条消息。它提到了画册，没有征求许可。",
      focus: "incoming",
      route: groupRoute,
      apply: postNews,
    },
    {
      title: "同样提到画册",
      caption: "同样提到画册，只匹配到授权请求。",
      plot: permission,
      operation: "打开「动态 → 语义匹配」，对照两条记录。点开命中的轮次，查看小岚的草稿。",
      focus: "routing",
      route: activity,
      apply: askPermission,
    },
    {
      title: "这次不用回复",
      caption: "选择「无需回复」，仍可查到匹配记录。",
      plot: "先私下商量，暂不在群里答复。",
      operation: "点「无需回复」。回到动态查看匹配记录，也可以在 CC 列表单独停用这条规则。",
      focus: "routing",
      route: activity,
      apply: declineReply,
    },
  ],
}
