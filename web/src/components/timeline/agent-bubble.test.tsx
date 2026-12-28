import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"
import type { InboxItem } from "@/types/api"
import { api } from "@/api/client"
import { TooltipProvider } from "@/components/ui/tooltip"
import { setCallHistoryCollapseEnabled } from "@/lib/agent-bubble-ux"
import { AgentBubble, hasAgentOutput } from "./agent-bubble"

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  localStorage.removeItem("cc-stand-call-history-collapse")
})

function renderBubble(item: InboxItem, onOpenMission?: (id: string) => void) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(
    <AgentBubble item={item} onOpenMission={onOpenMission} />,
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>
          <TooltipProvider>{children}</TooltipProvider>
        </QueryClientProvider>
      ),
    },
  )
}

function draftActionPlan(): InboxItem {
  return {
    id: "round-1",
    revision: 2,
    subscription_id: "sub-1",
    subscription: "测试群",
    status: "draft",
    created_at: "2026-07-15T10:00:00+08:00",
    updated_at: "2026-07-15T10:00:01+08:00",
    message: {
      id: "m-1",
      open_message_id: "m-1",
      sender: "A",
      sender_open_id: "open-a",
      content: "报价是多少",
    },
    source: { type: "group", target: "cid-1" },
    mode: "translate_with_source",
    send_policy: "auto",
    reply_draft: "报价是 95",
    action_plan: {
      item_id: "round-1",
      revision: 2,
      plan_id: "plan-1",
      plan_hash: "hash-1",
      actions: [{ action_id: "action-1", ref: "reply-1", type: "reply", content: "报价是 95" }],
    },
    action_attempts: [{ plan_id: "plan-1", action_id: "action-1", type: "reply", payload_hash: "hash", status: "pending" }],
  }
}

function pendingReply(replyDraft = ""): InboxItem {
  return {
    id: "round-pending",
    revision: 1,
    subscription_id: "sub-1",
    subscription: "测试群",
    status: "pending_reply",
    created_at: "2026-07-17T10:00:00+08:00",
    updated_at: "2026-07-17T10:00:01+08:00",
    message: {
      id: "m-pending",
      open_message_id: "m-pending",
      sender: "A",
      sender_open_id: "open-a",
      content: "执行任务",
    },
    source: { type: "group", target: "cid-1" },
    mode: "translate_with_source",
    send_policy: "approval",
    reply_draft: replyDraft,
  }
}

function sentReplyActionPlan(): InboxItem {
  return {
    id: "round-1",
    revision: 2,
    subscription_id: "sub-1",
    subscription: "测试群",
    status: "sent",
    created_at: "2026-07-15T10:00:00+08:00",
    updated_at: "2026-07-15T10:00:01+08:00",
    message: {
      id: "m-1",
      open_message_id: "m-1",
      sender: "A",
      sender_open_id: "open-a",
      content: "报价是多少",
    },
    source: { type: "group", target: "cid-1" },
    mode: "translate_with_source",
    send_policy: "auto",
    reply_draft: "报价是 95",
    action_plan: {
      item_id: "round-1",
      revision: 2,
      plan_id: "sent-plan",
      plan_hash: "sent-hash",
      actions: [{ action_id: "sent-action", ref: "reply", type: "reply", content: "报价是 95" }],
    },
    action_attempts: [{
      plan_id: "sent-plan",
      action_id: "sent-action",
      type: "reply",
      payload_hash: "sent-payload",
      status: "sent",
    }],
  }
}

describe("AgentBubble running trace", () => {
  const instruction = "检查这条指令的处理结果"
  const thinking = "正在核对测试上下文"

  it.each([
    ["queued", true],
    ["queued", false],
    ["processing", true],
    ["processing", false],
  ] as const)("renders instruction and thinking once while %s (collapse history: %s)", (status, collapseHistory) => {
    setCallHistoryCollapseEnabled(collapseHistory)
    const item = pendingReply()
    item.status = status
    item.instructions = [{ at: item.created_at, content: instruction }]
    item.events = [{ at: item.updated_at, role: "proxy", type: "thinking", content: thinking, done: false }]

    renderBubble(item)

    expect(screen.getAllByRole("button", { name: instruction })).toHaveLength(1)
    expect(screen.getAllByText("思考")).toHaveLength(1)
    expect(screen.getAllByText(thinking)).toHaveLength(1)
  })

  it.each([true, false])("keeps instructions visible as thinking arrives and the trace is toggled (collapse history: %s)", (collapseHistory) => {
    setCallHistoryCollapseEnabled(collapseHistory)
    const item = pendingReply()
    item.status = "processing"
    item.instructions = [{ at: item.created_at, content: instruction }]
    const view = renderBubble(item)

    expect(screen.getAllByRole("button", { name: instruction })).toHaveLength(1)
    expect(screen.queryByText("思考")).not.toBeInTheDocument()

    const thinkingItem: InboxItem = {
      ...item,
      events: [{ at: item.updated_at, role: "proxy", type: "thinking", content: thinking, done: false }],
    }
    view.rerender(<AgentBubble item={thinkingItem} />)
    expect(screen.getAllByRole("button", { name: instruction })).toHaveLength(1)
    expect(screen.getAllByText("思考")).toHaveLength(1)

    fireEvent.click(screen.getByRole("button", { name: /^Agent/ }))
    expect(screen.getAllByRole("button", { name: instruction })).toHaveLength(1)
    expect(screen.queryAllByText("思考")).toHaveLength(collapseHistory ? 1 : 0)

    fireEvent.click(screen.getByRole("button", { name: /^Agent/ }))
    expect(screen.getAllByRole("button", { name: instruction })).toHaveLength(1)
    expect(screen.getAllByText("思考")).toHaveLength(1)

    view.rerender(<AgentBubble item={{
      ...thinkingItem,
      events: [...thinkingItem.events!, { at: item.updated_at, role: "proxy", type: "text", content: "核对完成", done: false }],
    }} />)
    expect(screen.getAllByRole("button", { name: instruction })).toHaveLength(1)
    expect(screen.getAllByText("思考")).toHaveLength(1)
  })
})

describe("AgentBubble action plan approval", () => {
  it("renders the whole plan with one group-level decision", () => {
    const item = draftActionPlan()
    item.reply_draft = "已经给你加好待办了。"
    item.action_plan = {
      item_id: item.id,
      revision: item.revision,
      plan_id: "action-plan-1",
      plan_hash: "hash-1",
      actions: [
        { action_id: "a-1", ref: "创建待办", type: "todo_create", title: "提交报价", assignee: { kind: "message_sender", message_id: "m-1" } },
        { action_id: "a-2", ref: "回复", type: "reply", depends_on: ["创建待办"], content: "已经给你加好待办了。" },
      ],
    }
    item.action_attempts = [
      { plan_id: "action-plan-1", action_id: "a-1", type: "todo_create", payload_hash: "1", status: "pending" },
      { plan_id: "action-plan-1", action_id: "a-2", type: "reply", payload_hash: "2", status: "pending" },
    ]

    renderBubble(item)

    expect(screen.getByRole("region", { name: "整组行动方案" })).toBeInTheDocument()
    expect(screen.getAllByRole("button", { name: "批准并执行" })).toHaveLength(1)
    expect(screen.getAllByRole("button", { name: "整组忽略" })).toHaveLength(1)
    expect(screen.getByRole("button", { name: "编辑回复内容" })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "发送草稿" })).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "改写草稿" })).not.toBeInTheDocument()
  })

  it("posts an edited reply with the visible plan and action IDs", async () => {
    const item = draftActionPlan()
    const post = vi.spyOn(api, "post").mockResolvedValue({ status: "updated", plan_id: "plan-2" })

    renderBubble(item)
    fireEvent.click(screen.getByRole("button", { name: "编辑回复内容" }))
    fireEvent.change(screen.getByRole("textbox", { name: "回复内容" }), {
      target: { value: "报价调整为 95，请确认。" },
    })
    fireEvent.click(screen.getByRole("button", { name: "保存修改" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/inbox/round-1/action-plan/reply", {
      plan_id: "plan-1",
      action_id: "action-1",
      content: "报价调整为 95，请确认。",
    }))
  })
})

describe("AgentBubble sent reply recall", () => {
  it("requires confirmation and posts the exact plan action target", async () => {
    const item = sentReplyActionPlan()
    item.action_attempts![0].remote_message_id = "open-message-1"
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(true)
    const post = vi.spyOn(api, "post").mockResolvedValue({ status: "recalled" })

    renderBubble(item)
    expect(screen.getByText("报价是 95")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "撤回" })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "Agent 处理记录" }))
    fireEvent.click(screen.getByRole("button", { name: "撤回" }))

    expect(confirm).toHaveBeenCalledWith("确定撤回这条已发送的钉钉消息吗？撤回后无法恢复。")
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/inbox/round-1/recall", {
      plan_id: "sent-plan",
      action_id: "sent-action",
    }))
  })

  it("keeps unbound and recalled replies non-actionable", () => {
    const item = sentReplyActionPlan()

    const view = renderBubble(item)
    expect(view.getByText("正在关联远端消息")).toBeInTheDocument()
    expect(view.queryByRole("button", { name: "撤回" })).not.toBeInTheDocument()

    cleanup()
    item.action_attempts![0].remote_message_id = "open-message-1"
    item.action_attempts![0].recall_status = "recalled"
    renderBubble(item)
    expect(screen.getByText("已撤回")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "撤回" })).not.toBeInTheDocument()
  })
})

describe("AgentBubble no-output completion", () => {
  it("shows a failed no-output round with the existing explicit retry", async () => {
    const item = pendingReply()
    item.status = "failed"
    item.error = "Agent 未产生最终文本，也未提交终态动作"
    const post = vi.spyOn(api, "post").mockResolvedValue({ status: "queued" })

    renderBubble(item)

    expect(screen.getByRole("status", { name: "Agent 状态：失败" })).toBeInTheDocument()
    expect(screen.getByText(item.error)).toBeInTheDocument()
    expect(screen.queryByText("已完成")).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "重跑" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/inbox/round-pending/reprocess", undefined))
  })

  it("does not label a legacy empty pending reply as completed", () => {
    const view = renderBubble(pendingReply("   \n\t"))

    expect(view.queryByText("已完成")).not.toBeInTheDocument()
    expect(view.queryByRole("button", { name: "编辑这条 Agent 消息" })).not.toBeInTheDocument()
    expect(view.queryByRole("button", { name: "发送这条 Agent 消息" })).not.toBeInTheDocument()
    expect(view.queryByRole("button", { name: "复制消息" })).not.toBeInTheDocument()
  })

  it("copies the visible Agent reply without its trace or a send request", async () => {
    const user = userEvent.setup()
    const post = vi.spyOn(api, "post")
    const item = pendingReply("旧草稿")
    const content = "**执行结果**\n\n```sh\necho ok\n```"
    item.events = [
      { at: item.created_at, role: "proxy", type: "thinking", content: "过程信息", done: false },
      { at: item.updated_at, role: "proxy", type: "result", content, done: true },
    ]
    renderBubble(item)

    await user.click(screen.getByRole("button", { name: "复制消息" }))
    expect(await navigator.clipboard.readText()).toBe(content)
    await user.click(screen.getByRole("button", { name: "复制代码块" }))
    expect(await navigator.clipboard.readText()).toBe("echo ok")
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument()
    expect(post).not.toHaveBeenCalled()
  })

  it("keeps non-empty pending replies editable and sendable", () => {
    renderBubble(pendingReply("这是给你的说明"))

    expect(screen.getByText("这是给你的说明")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "编辑这条 Agent 消息" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "发送这条 Agent 消息" })).toBeInTheDocument()
  })

  it("previews a private Agent image without sending and edits the exact original Markdown", () => {
    const post = vi.spyOn(api, "post")
    const original = "这是给你的说明\n\n![分析图](/tmp/analysis.png)\n\n**请检查**"
    renderBubble(pendingReply(original))
    expect(screen.getByRole("img", { name: "分析图" })).toHaveAttribute("src", "/api/inbox/round-pending/image?source=%2Ftmp%2Fanalysis.png")
    fireEvent.click(screen.getByRole("button", { name: "查看图片：分析图" }))
    expect(screen.getByRole("dialog", { name: "图片查看器" })).toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "关闭图片" }))
    fireEvent.click(screen.getByRole("button", { name: "编辑这条 Agent 消息" }))
    expect(screen.getByRole("textbox", { name: "编辑消息" })).toHaveValue(original)
    expect(post).not.toHaveBeenCalled()
  })
})

describe("AgentBubble internal controls", () => {
  it("does not expose a superseded turn control as Agent output", () => {
    const item = pendingReply()
    item.status = "processing"
    item.events = [{
      at: "2026-07-17T10:00:01+08:00",
      role: "proxy",
      type: "tool_result",
      tool_name: "Bash",
      tool_status: "superseded",
      control: "turn_superseded",
      done: false,
    }]

    expect(hasAgentOutput(item)).toBe(false)
  })
})

describe("AgentBubble Mission command", () => {
  it("shows a compact command result, expands its evidence and opens the shared record", () => {
    const item = pendingReply()
    item.status = "ignored"
    const command = 'cc-stand mission start --stdin <<\'JSON\'\n{"goal":"协调发布准备"}\nJSON'
    const record = { id: "mission-a", goal: "协调发布准备", origin_subscription_id: "sub-1", participants: ["sub-1"] }
    item.events = [
      { at: item.created_at, role: "proxy", type: "tool_use", tool_name: "Bash", tool_call_id: "create-mission", tool_input: command, done: false },
      { at: item.updated_at, role: "proxy", type: "tool_result", tool_name: "Bash", tool_call_id: "create-mission", tool_result: JSON.stringify(record), tool_status: "completed", done: false },
      { at: item.updated_at, role: "proxy", type: "result", content: "已建立事项，后续继续记录协作进展。", done: true },
    ]
    const onOpen = vi.fn()
    const post = vi.spyOn(api, "post")
    renderBubble(item, onOpen)
    expect(screen.getAllByText("创建事项")).toHaveLength(1)
    expect(screen.getByText("记录已保存")).toBeVisible()
    expect(screen.queryByText("命令")).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "查看事项" }))
    expect(onOpen).toHaveBeenCalledWith("mission-a")
    expect(post).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole("button", { name: /创建事项.*记录已保存/ }))
    expect(screen.getByText("命令")).toBeVisible()
    expect(screen.getByText("返回结果")).toBeVisible()
    expect(screen.getByText(command, { normalizer: (text) => text })).toBeVisible()
    expect(screen.queryByText(/事项已完成|Mission 运行中/)).not.toBeInTheDocument()
  })
})

describe("AgentBubble implicit turn failures", () => {
  it("surfaces the safe error category ahead of the generic exit code", () => {
    const item = pendingReply()
    item.status = "failed"
    item.error = "Agent tool failed"
    item.events = [{
      at: "2026-08-05T10:00:00+08:00",
      role: "proxy",
      type: "tool_result",
      tool_name: "Bash",
      tool_result: "implicit_turn_operation_failed: the operation could not be completed; inspect current state before retrying",
      tool_status: "failed",
      error: "tool failed with exit code 1",
      done: false,
    }]

    renderBubble(item)
    fireEvent.click(screen.getByRole("button", { name: /Agent/ }))

    expect(screen.getByText(/implicit_turn_operation_failed:/)).toBeInTheDocument()
  })
})

describe("AgentBubble command and token presentation", () => {
  const reason = "已有同事处理，无需介入"
  const command = `/demo/cc-stand --context-file /demo/subscriptions/${"a".repeat(128)}/tool-context.json ignore "${reason}"`

  it.each([true, false])("summarizes an ACP command and preserves the full command on expansion (structured input: %s)", (structured) => {
    const item = pendingReply()
    item.status = "ignored"
    item.events = [
      { at: item.created_at, role: "proxy", type: "tool_use", tool_name: command, raw_tool_input: structured ? { command } : undefined, done: false },
      { at: item.updated_at, role: "proxy", type: "result", content: "本轮保持沉默。", done: true },
    ]
    renderBubble(item)

    expect(screen.getByText("忽略本轮")).toBeVisible()
    expect(screen.getByText(reason)).toBeVisible()
    expect(screen.queryByText(command)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: new RegExp(`忽略本轮.*${reason}`) }))
    expect(screen.getByText("完整命令")).toBeVisible()
    expect(screen.getByText(command)).toBeVisible()
    expect(screen.getByText("本轮保持沉默。")).toBeVisible()
  })

  it.each([false, true])("labels reported input/output usage with exact counts and an explanation (first event: %s)", (first) => {
    const item = pendingReply()
    item.status = "ignored"
    item.events = [
      ...first ? [] : [{ at: item.created_at, role: "proxy", type: "thinking" as const, content: "检查是否需要回复", done: false }],
      { at: item.updated_at, role: "proxy", type: "result", content: "本轮无需回复。", input_tokens: 94981, output_tokens: 1077, done: true },
    ]
    renderBubble(item)

    expect(screen.getByText("输入 9.5 万")).toBeVisible()
    expect(screen.getByText("输出 1,077")).toBeVisible()
    expect(screen.getByText("token")).toBeVisible()
    const usage = screen.getByLabelText(/输入：94,981 token；输出：1,077 token/)
    expect(usage).toHaveAttribute("title", expect.stringContaining("不等同于字数"))
    expect(screen.queryByText(/→.*tok/)).not.toBeInTheDocument()
  })

  it("distinguishes an unreported count from a reported zero", () => {
    const item = pendingReply()
    item.status = "ignored"
    item.events = [{ at: item.updated_at, role: "proxy", type: "result", content: "本轮无需回复。", input_tokens: 0, done: true }]
    renderBubble(item)

    expect(screen.getByText("输入 0")).toBeVisible()
    expect(screen.getByText("输出 未提供")).toBeVisible()
    expect(screen.queryByText("输出 0")).not.toBeInTheDocument()
  })

  it("uses structured Codex counts while preserving null and zero", () => {
    const item = pendingReply()
    item.status = "ignored"
    item.events = [{ at: item.updated_at, role: "proxy", type: "result", content: "本轮无需回复。", input_tokens: 999, output_tokens: 999, token_usage: { input_tokens: 0, output_tokens: null, cache_read_tokens: 0, cache_write_tokens: null, reasoning_tokens: null }, done: true }]
    renderBubble(item)
    expect(screen.getByText("输入 0")).toBeVisible()
    expect(screen.getByText("输出 未提供")).toBeVisible()
    expect(screen.queryByText("输入 999")).not.toBeInTheDocument()
    expect(screen.queryByText("输出 999")).not.toBeInTheDocument()
  })
})

it("渲染器的指令不在处理过程展开原始模型", () => {
  const item = pendingReply()
  item.status = "processing"
  item.ui_actor = "renderer"
  item.ui_instance_id = "width"
  item.instructions = [{ content: 'A2UI · renderer · {"message":{"rendererFunctionResponse":{"value":900}},"data_model":{"note":"隐藏原文"}}' }]
  renderBubble(item)
  expect(screen.queryByText(/隐藏原文/)).toBeNull()
})
