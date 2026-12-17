import { createDemoState, createReplyPlan, demoEvent, demoLater } from "./data"
import { routineReplyScript } from "./scripts"
import type { DemoScript, DemoState } from "./types"

export interface DemoDesignCase {
  id: string
  title: string
  group: string
  description: string
  step: number
  route?: string
  action?: "add-subscription" | "connection" | "edit-reply" | "fullscreen-rule" | "delete" | "memory" | "runtime-tools" | "toast" | "inspector" | "dark" | "disconnected"
  patch?: (state: DemoState) => void
}

const currentRound = (state: DemoState) => state.inbox.find((entry) => entry.id === "round-routine-reply")!
const currentSubscription = (state: DemoState) => state.subscriptions.find((entry) => entry.id === "sub-zhou")!

export const demoDesignCases: DemoDesignCase[] = [
  { id: "workspace-empty", title: "全局动态", group: "消息状态", description: "没有待处理回复时的动态页，左侧是 Stand 和对话列表。", step: 0 },
  { id: "message-queued", title: "消息排队", group: "消息状态", description: "消息已接收，等待 Agent 受理。", step: 2, patch(state) { currentRound(state).status = "queued" } },
  { id: "agent-processing", title: "Agent 处理中", group: "消息状态", description: "进行中的 Agent 气泡、决策与输入区状态。", step: 3 },
  { id: "draft-approval", title: "草稿待审批", group: "消息状态", description: "回复草稿、审核依据和发送操作。", step: 4 },
  { id: "sent-success", title: "发送成功", group: "消息状态", description: "已发出的回复与「已发送」标记。", step: 5 },
  { id: "failed-retry", title: "失败与重试", group: "消息状态", description: "发送失败、完整错误和重试入口。", step: 4, patch(state) {
    const round = currentRound(state)
    round.status = "failed"
    round.error = "演示：发送通道确认超时，本条消息未外发。"
    round.action_attempts?.forEach((attempt) => { attempt.status = "failed"; attempt.error = round.error })
    round.events = [...(round.events ?? []), demoEvent("error", round.error)]
  } },
  { id: "ignored-no-reply", title: "无需回复", group: "消息状态", description: "无需回复状态与可展开的决策理由。", step: 3, patch(state) {
    const round = currentRound(state)
    round.status = "ignored"
    round.decision = { action: "ignore", reasoning: "这条消息只是确认收到，无需继续打扰对方。" }
  } },
  { id: "pending-reply", title: "等待用户回复", group: "消息状态", description: "Agent 需要本人补充信息时的等待状态。", step: 3, patch(state) {
    const round = currentRound(state)
    round.status = "pending_reply"
    round.events = [demoEvent("text", "需要你确认评审时间后才能继续。", { done: false })]
  } },
  { id: "action-plan-multiple", title: "多动作整组审批", group: "Agent / Action Plan", description: "回复、表情和待办组成的完整行动方案。", step: 4, patch(state) {
    const round = currentRound(state)
    createReplyPlan(round, "可以，今天 16:00 评审。我也创建了会前材料复核待办。", [
      { action_id: "design-react", ref: "react", type: "react", emoji: "👍", anchor_message_id: round.message.id },
      { action_id: "design-todo", ref: "todo", type: "todo_create", title: "复核评审材料", background: "确认流程、视觉和依赖检查结论", due_at: demoLater(120), priority: 3, assignee: { kind: "self", message_id: round.message.id }, reminder: { kind: "before_due", offset_minutes: 30 } },
    ])
  } },
  { id: "action-plan-partial", title: "行动方案部分失败", group: "Agent / Action Plan", description: "同组动作中成功与失败并存的投递状态。", step: 4, patch(state) {
    const round = currentRound(state)
    createReplyPlan(round, "可以，今天 16:00 评审。", [{ action_id: "design-react", ref: "react", type: "react", emoji: "👍" }])
    round.status = "failed"
    round.error = "演示：回复已发送，但表情确认失败。"
    if (round.action_attempts?.[0]) round.action_attempts[0].status = "sent"
    if (round.action_attempts?.[1]) { round.action_attempts[1].status = "failed"; round.action_attempts[1].error = round.error }
  } },
  { id: "runtime-events", title: "Runtime 工具事件", group: "Agent / Action Plan", description: "真实 Runtime 中的工具调用与会话环境。", step: 3, route: "/runtime/sub-zhou::proxy", action: "runtime-tools", patch(state) {
    currentRound(state).events = [demoEvent("tool_call", "读取评审安排", { tool_name: "read_file", tool_call_id: "design-read", tool_input: "docs/release-plan.md", tool_result: "今天 16:00 评审", tool_status: "completed", role: "proxy" })]
  } },
  { id: "runtime-command", title: "运行命令工具", group: "Agent / Action Plan", description: "Runtime 中运行命令工具的输入与进行态。", step: 3, route: "/runtime/sub-zhou::proxy", patch(state) {
    currentRound(state).events = [demoEvent("tool_call", "运行只读依赖检查", { tool_name: "run_command", tool_input: "npm outdated", request_id: "design-command", role: "proxy", done: false })]
  } },
  { id: "loading-skeleton", title: "历史消息加载", group: "异常与反馈", description: "真实时间线的初始加载骨架。", step: 2 },
  { id: "history-error", title: "历史消息错误", group: "异常与反馈", description: "消息接口失败时的错误提示与恢复入口。", step: 2 },
  { id: "sync-warning", title: "同步异常警告", group: "异常与反馈", description: "已有消息但增量同步异常时的行内警告。", step: 2, patch(state) {
    state.messages["sub-zhou"].sync_error = { kind: "demo", message: "演示：增量同步暂时不可用。", hint: "检查连接后重试。", action: "retry" }
  } },
  { id: "sse-disconnected", title: "事件流断开", group: "异常与反馈", description: "SSE 断开时顶部的全局重连提示。", step: 4, action: "disconnected" },
  { id: "toast-feedback", title: "操作反馈 Toast", group: "异常与反馈", description: "拉取消息完成后的真实操作反馈。", step: 5, action: "toast" },
  { id: "add-subscription", title: "添加对话窗口", group: "窗口与编辑", description: "找人、找群与我置顶的入口。", step: 0, action: "add-subscription" },
  { id: "connection-repair", title: "全局设置窗口", group: "窗口与编辑", description: "从左下角打开的全局设置，首页是 Daemon 与钉钉连接状态。", step: 0, action: "connection" },
  { id: "reply-editing", title: "回复内容编辑", group: "窗口与编辑", description: "点草稿正文后的回复编辑状态。", step: 4, action: "edit-reply" },
  { id: "fullscreen-rule", title: "全屏规则编辑", group: "窗口与编辑", description: "对话规则的全屏源码与预览编辑器。", step: 4, action: "fullscreen-rule" },
  { id: "delete-confirmation", title: "删除订阅确认", group: "窗口与编辑", description: "高级配置中的危险操作确认。", step: 5, action: "delete" },
  { id: "memory-panel", title: "Agent 知识与 Memory", group: "配置与环境", description: "AGENTS.md、Memory 与 Dream 配置面板。", step: 5, action: "memory" },
  { id: "inspector-open", title: "对话设置", group: "配置与环境", description: "对话侧栏「设置」页里的完整对话配置。", step: 4, action: "inspector" },
  { id: "settings-overview", title: "设置与诊断", group: "配置与环境", description: "服务与连接、Agent、新对话、提示词等设置分类。", step: 0, route: "/settings" },
  { id: "paused-subscription", title: "对话已暂停", group: "配置与环境", description: "暂停对话的标签与对话列表状态。", step: 0, route: "/subscriptions/sub-zhou", patch(state) { currentSubscription(state).enabled = false } },
  { id: "external-org", title: "外部组织提醒", group: "配置与环境", description: "跨组织对话的数据安全提示。", step: 2, patch(state) { currentSubscription(state).external_org = true } },
  { id: "dark-mode", title: "暗色主题", group: "配置与环境", description: "同一草稿审批状态的暗色视觉样板。", step: 4, action: "dark" },
]

export const defaultDesignScript = routineReplyScript
export const designPlaylistId = "design-states"
export const designPlaylistScript: DemoScript = {
  id: designPlaylistId,
  stepDurationMs: 2600,
  name: "界面预览",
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
