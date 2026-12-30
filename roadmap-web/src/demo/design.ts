import { createDemoState, createReplyPlan, demoAgo, demoEvent, demoLater } from "./data"
import { routineReplyScript } from "./scripts"
import type { DemoScript, DemoState } from "./types"

export interface DemoDesignCase {
  id: string
  title: string
  group: string
  description: string
  step: number
  route?: string
  action?: "add-subscription" | "connection" | "edit-reply" | "fullscreen-rule" | "delete" | "memory" | "runtime-tools" | "toast" | "inspector" | "dark" | "disconnected" | "global-assistant" | "subscription-filters" | "mission-list" | "mission-detail"
  patch?: (state: DemoState) => void
}

const currentRound = (state: DemoState) => state.inbox.find((entry) => entry.id === "round-routine-reply")!
const currentSubscription = (state: DemoState) => state.subscriptions.find((entry) => entry.id === "sub-zhou")!

export const demoDesignCases: DemoDesignCase[] = [
  { id: "workspace-empty", title: "空工作台", group: "消息状态", description: "没有待处理消息时的空状态与订阅侧栏。", step: 0 },
  { id: "message-queued", title: "消息排队", group: "消息状态", description: "消息已接收，等待 Agent 受理。", step: 1, patch(state) { currentRound(state).status = "queued" } },
  { id: "agent-processing", title: "Agent 处理中", group: "消息状态", description: "进行中的 Agent 气泡、决策与输入区状态。", step: 2 },
  { id: "draft-approval", title: "草稿待审批", group: "消息状态", description: "回复草稿、审核依据和发送操作。", step: 3 },
  { id: "sent-success", title: "发送成功", group: "消息状态", description: "已发送状态、回执和可撤回操作。", step: 4 },
  { id: "failed-retry", title: "失败与重试", group: "消息状态", description: "发送失败、完整错误和重试入口。", step: 3, patch(state) {
    const round = currentRound(state)
    round.status = "failed"
    round.error = "演示：发送通道确认超时，本条消息未外发。"
    round.action_attempts?.forEach((attempt) => { attempt.status = "failed"; attempt.error = round.error })
    round.events = [...(round.events ?? []), demoEvent("error", round.error)]
  } },
  { id: "ignored-no-reply", title: "无需回复", group: "消息状态", description: "无需回复状态与可展开的决策理由。", step: 2, patch(state) {
    const round = currentRound(state)
    round.status = "ignored"
    round.decision = { action: "ignore", reasoning: "这条消息只是确认收到，无需继续打扰对方。" }
  } },
  { id: "pending-reply", title: "等待用户回复", group: "消息状态", description: "Agent 需要本人补充信息时的等待状态。", step: 2, patch(state) {
    const round = currentRound(state)
    round.status = "pending_reply"
    round.events = [demoEvent("text", "需要你确认评审时间后才能继续。", { done: false })]
  } },
  { id: "action-plan-multiple", title: "多动作整组审批", group: "Agent / Action Plan", description: "回复、表情和待办组成的完整行动方案。", step: 3, patch(state) {
    const round = currentRound(state)
    createReplyPlan(round, "可以，今天 16:00 评审。我也创建了会前材料复核待办。", [
      { action_id: "design-react", ref: "react", type: "react", emoji: "👍", anchor_message_id: round.message.id },
      { action_id: "design-todo", ref: "todo", type: "todo_create", title: "复核评审材料", background: "确认流程、视觉和依赖检查结论", due_at: demoLater(120), priority: 3, assignee: { kind: "self", message_id: round.message.id }, reminder: { kind: "before_due", offset_minutes: 30 } },
    ])
  } },
  { id: "action-plan-partial", title: "行动方案部分失败", group: "Agent / Action Plan", description: "同组动作中成功与失败并存的投递状态。", step: 3, patch(state) {
    const round = currentRound(state)
    createReplyPlan(round, "可以，今天 16:00 评审。", [{ action_id: "design-react", ref: "react", type: "react", emoji: "👍" }])
    round.status = "failed"
    round.error = "演示：回复已发送，但表情确认失败。"
    if (round.action_attempts?.[0]) round.action_attempts[0].status = "sent"
    if (round.action_attempts?.[1]) { round.action_attempts[1].status = "failed"; round.action_attempts[1].error = round.error }
  } },
  { id: "runtime-overview", title: "运行会话", group: "Agent / Action Plan", description: "查看原有运行会话列表、执行会话和 Agent Window。", step: 2, route: "/runtime" },
  { id: "runtime-events", title: "Runtime 工具事件", group: "Agent / Action Plan", description: "真实 Runtime 中的工具调用与会话环境。", step: 2, route: "/runtime/sub-zhou::proxy", action: "runtime-tools", patch(state) {
    currentRound(state).events = [demoEvent("tool_call", "读取评审安排", { tool_name: "read_file", tool_call_id: "design-read", tool_input: "docs/release-plan.md", tool_result: "今天 16:00 评审", tool_status: "completed", role: "proxy" })]
  } },
  { id: "runtime-command", title: "运行命令工具", group: "Agent / Action Plan", description: "Runtime 中运行命令工具的输入与进行态。", step: 2, route: "/runtime/sub-zhou::proxy", patch(state) {
    currentRound(state).events = [demoEvent("tool_call", "运行只读依赖检查", { tool_name: "run_command", tool_input: "npm outdated", request_id: "design-command", role: "proxy", done: false })]
  } },
  { id: "loading-skeleton", title: "历史消息加载", group: "异常与反馈", description: "真实时间线的初始加载骨架。", step: 1 },
  { id: "history-error", title: "历史消息错误", group: "异常与反馈", description: "消息接口失败时的错误提示与恢复入口。", step: 1 },
  { id: "sync-warning", title: "同步异常警告", group: "异常与反馈", description: "已有消息但增量同步异常时的行内警告。", step: 1, patch(state) {
    state.messages["sub-zhou"].sync_error = { kind: "demo", message: "演示：增量同步暂时不可用。", hint: "检查连接后重试。", action: "retry" }
  } },
  { id: "sse-disconnected", title: "事件流断开", group: "异常与反馈", description: "SSE 断开时顶部的全局重连提示。", step: 3, action: "disconnected" },
  { id: "toast-feedback", title: "操作反馈 Toast", group: "异常与反馈", description: "拉取消息完成后的真实操作反馈。", step: 4, action: "toast" },
  { id: "mission-list", title: "关联事项", group: "协作事项", description: "从对话打开关联事项列表，查看同一对话关联的多个目标。", step: 4, route: "/subscriptions/sub-product", action: "mission-list", patch(state) {
    const review = state.missions[0]
    state.missions.push({
      ...review,
      id: "mission-release-dependencies",
      goal: "核对发布前依赖",
      context: "确认发布前的前端依赖检查。",
      progress: "依赖检查已完成，等待确认发布窗口。",
      updated_at: demoAgo(12),
    })
  } },
  { id: "mission-detail", title: "事项详情", group: "协作事项", description: "查看协作目标、最新进展、参与对话和内部往来。", step: 4, route: "/subscriptions/sub-product", action: "mission-detail", patch(state) {
    const review = state.missions[0]
    review.participants = [...review.participants, "sub-zhou"]
    state.missionHistory[review.id] = [
      { id: "design-mission-question", mission_id: review.id, from: review.origin_subscription_id, to: "sub-zhou", content: "请确认周杨是否能参加今天 16:00 的评审。", created_at: demoAgo(18) },
      { id: "design-mission-answer", mission_id: review.id, from: "sub-zhou", to: review.origin_subscription_id, content: "周杨已确认参加，会议链接会前发出。", created_at: demoAgo(10) },
    ]
  } },
  { id: "add-subscription", title: "添加订阅窗口", group: "窗口与编辑", description: "平台、搜人、搜群与置顶入口。", step: 0, action: "add-subscription" },
  { id: "connection-repair", title: "刷新连接窗口", group: "窗口与编辑", description: "连接检查与修复反馈窗口。", step: 0, action: "connection" },
  { id: "reply-editing", title: "回复内容编辑", group: "窗口与编辑", description: "Action Plan 中的真实回复编辑状态。", step: 3, action: "edit-reply" },
  { id: "fullscreen-rule", title: "全屏规则编辑", group: "窗口与编辑", description: "订阅规则的全屏源码与预览编辑器。", step: 3, action: "fullscreen-rule" },
  { id: "delete-confirmation", title: "删除订阅确认", group: "窗口与编辑", description: "高级配置中的危险操作确认。", step: 4, action: "delete" },
  { id: "memory-panel", title: "Agent 知识与 Memory", group: "配置与环境", description: "AGENTS.md、Memory 与 Dream 配置面板。", step: 4, action: "memory" },
  { id: "inspector-open", title: "订阅 Inspector", group: "配置与环境", description: "三栏布局下的完整订阅配置面板。", step: 3, action: "inspector" },
  { id: "settings-overview", title: "设置与诊断", group: "配置与环境", description: "服务、Daemon、DWS、Prompt 与 Agent 配置。", step: 0, route: "/settings" },
  { id: "paused-subscription", title: "订阅已暂停", group: "配置与环境", description: "暂停订阅的标签与侧栏状态。", step: 0, route: "/subscriptions/sub-zhou", patch(state) { currentSubscription(state).enabled = false } },
  { id: "subscription-filters", title: "订阅组合筛选", group: "配置与环境", description: "在统一列表里按会话类型、启用状态和发送策略筛选订阅。", step: 4, action: "subscription-filters" },
  { id: "global-assistant", title: "全局助理", group: "窗口与编辑", description: "通过圆形浮标打开「我自己」会话，收起后回到当前页面。", step: 4, action: "global-assistant" },
  { id: "external-org", title: "外部组织提醒", group: "配置与环境", description: "跨组织对话的数据安全提示。", step: 1, patch(state) { currentSubscription(state).external_org = true } },
  { id: "dark-mode", title: "暗色主题", group: "配置与环境", description: "同一草稿审批状态的暗色视觉样板。", step: 3, action: "dark" },
]

export const defaultDesignScript = routineReplyScript
export const designPlaylistId = "design-states"
export const designPlaylistScript: DemoScript = {
  id: designPlaylistId,
  name: "设计状态样板",
  subtitle: `${demoDesignCases.length} 个真实组件状态`,
  goal: "逐项检查当前产品的界面状态。",
  trigger: "从播放列表选择一个状态。",
  outcome: "完成状态检查。",
  steps: demoDesignCases.map((entry) => ({
    title: entry.title,
    caption: entry.description,
    plot: entry.description,
    route: entry.route ?? defaultDesignScript.steps[entry.step].route,
    operation: entry.description,
    apply(state) {
      Object.assign(state, createDemoState())
      for (let index = 0; index <= entry.step; index += 1) defaultDesignScript.steps[index].apply(state)
      entry.patch?.(state)
    },
  })),
}
