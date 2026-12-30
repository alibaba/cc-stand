import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, describe, expect, it, vi } from "vitest"
import type { ActionAttempt, ActionPlan } from "@/types/api"
import { ActionPlanPreview } from "./action-plan-preview"

afterEach(cleanup)

const plan: ActionPlan = {
  item_id: "round-1",
  revision: 2,
  plan_id: "plan-1",
  plan_hash: "hash-1",
  actions: [
    {
      action_id: "action-1",
      ref: "创建待办",
      type: "todo_create",
      title: "提交最终报价",
      background: "客户需要在评审会前确认最终报价。",
      assignee: { kind: "message_sender", message_id: "m-1" },
      due_at: "2026-07-22T10:00:00+08:00",
      reminder: { kind: "before_due", offset_minutes: -30 },
      recurrence: { frequency: "weekly", interval: 1, weekday: "WED" },
      priority: 30,
    },
    {
      action_id: "action-2",
      ref: "确认回复",
      type: "reply",
      depends_on: ["创建待办"],
      anchor_message_id: "m-1",
      content: "已经给你加好待办了。",
    },
  ],
}

const pendingAttempts: ActionAttempt[] = [
  { plan_id: "plan-1", action_id: "action-1", type: "todo_create", status: "pending", payload_hash: "a" },
  { plan_id: "plan-1", action_id: "action-2", type: "reply", status: "pending", payload_hash: "b" },
]

describe("ActionPlanPreview", () => {
  it("renders ordered todo details and one group approval control", () => {
    render(
      <ActionPlanPreview
        plan={plan}
        attempts={pendingAttempts}
        onApprove={vi.fn()}
        onReject={vi.fn()}
      />,
    )

    expect(screen.getByText("提交最终报价")).toBeInTheDocument()
    expect(screen.getByText("截止前 30 分钟")).toBeInTheDocument()
    expect(screen.getByText("依赖：创建待办")).toBeInTheDocument()
    expect(screen.getAllByRole("button", { name: "批准并执行" })).toHaveLength(1)
    expect(screen.getAllByRole("button", { name: "整组忽略" })).toHaveLength(1)
  })

  it("edits a pending reply without splitting a multi-action plan", async () => {
    const onEditReply = vi.fn().mockResolvedValue(undefined)
    render(
      <ActionPlanPreview
        plan={plan}
        attempts={pendingAttempts}
        onApprove={vi.fn()}
        onReject={vi.fn()}
        onEditReply={onEditReply}
      />,
    )

    fireEvent.click(screen.getByRole("button", { name: "编辑回复内容" }))
    const editor = screen.getByRole("textbox", { name: "回复内容" })
    expect(editor).toHaveValue("已经给你加好待办了。")
    fireEvent.change(editor, { target: { value: "待办已经创建，明天记得提交。" } })
    fireEvent.click(screen.getByRole("button", { name: "保存修改" }))

    await waitFor(() => expect(onEditReply).toHaveBeenCalledWith(
      plan.actions[1],
      "待办已经创建，明天记得提交。",
    ))
    expect(screen.getByRole("button", { name: "批准并执行" })).toBeInTheDocument()
  })

  it("presents a reply-only plan as an editable reply draft", () => {
    render(
      <ActionPlanPreview
        plan={{ ...plan, actions: [plan.actions[1]] }}
        attempts={[pendingAttempts[1]]}
        onApprove={vi.fn()}
        onReject={vi.fn()}
        onEditReply={vi.fn().mockResolvedValue(undefined)}
      />,
    )

    expect(screen.getByRole("region", { name: "回复草稿" })).toBeInTheDocument()
    expect(screen.getByText("回复草稿")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "编辑回复内容" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "发送" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "无需回复" })).toBeInTheDocument()
    expect(screen.queryByText(/行动方案/)).not.toBeInTheDocument()
    expect(screen.queryByText("plan-1")).not.toBeInTheDocument()
  })

  it("does not edit a reply after delivery has started", () => {
    render(
      <ActionPlanPreview
        plan={plan}
        attempts={[pendingAttempts[0], { ...pendingAttempts[1], status: "sending" }]}
        onEditReply={vi.fn().mockResolvedValue(undefined)}
      />,
    )

    expect(screen.queryByRole("button", { name: "编辑回复内容" })).not.toBeInTheDocument()
  })

  it("shows unknown delivery as manual reconciliation, not a direct retry", () => {
    render(
      <ActionPlanPreview
        plan={plan}
        attempts={[{ ...pendingAttempts[0], status: "unknown" }, pendingAttempts[1]]}
        onConfirmExecuted={vi.fn()}
        onConfirmNotExecuted={vi.fn()}
      />,
    )

    expect(screen.getAllByText("结果待核对").length).toBeGreaterThan(0)
    expect(screen.getByRole("button", { name: "已核对并继续" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "确认未执行后重试" })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "重试失败步骤" })).not.toBeInTheDocument()
  })

  it("requires a second confirmation and drops it if the plan changes", () => {
    const retry = vi.fn()
    const view = (id: string) => <ActionPlanPreview plan={{ ...plan, plan_id: id }}
      attempts={[{ ...pendingAttempts[0], status: "unknown" }]} onConfirmNotExecuted={retry} />
    const ui = render(view("old"))
    const open = () => fireEvent.click(screen.getByRole("button", { name: "确认未执行后重试" }))
    open()
    expect(screen.getByRole("dialog")).toHaveTextContent("重复发送")
    expect(retry).not.toHaveBeenCalled()
    ui.rerender(view("new"))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    open()
    fireEvent.click(screen.getByRole("button", { name: "取消" }))
    expect(retry).not.toHaveBeenCalled()
    open()
    fireEvent.click(screen.getByRole("button", { name: "确认未执行并重试" }))
    expect(retry).toHaveBeenCalledOnce()
  })

  it("shows failed todo substeps and only the explicit retry control", () => {
    render(
      <ActionPlanPreview
        plan={plan}
        attempts={[{
          ...pendingAttempts[0],
          status: "partial_failed",
          resource_id: "task-123",
          todo: {
            create: { status: "sent" },
            background_comment: { status: "failed", error: "timeout" },
            reminder: { status: "sent" },
          },
        }]}
        onRetry={vi.fn()}
      />,
    )

    expect(screen.getByText(/task-123/)).toBeInTheDocument()
    expect(screen.getByText("背景备注：失败")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "重试失败步骤" })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "批准并执行" })).not.toBeInTheDocument()
  })

  it("requires reconciliation when a failed attempt has uncertain delivery", () => {
    render(
      <ActionPlanPreview
        plan={plan}
        attempts={[{
          ...pendingAttempts[0],
          status: "failed",
          delivery_uncertain: true,
          error: "request timed out after dispatch",
        }]}
        onRetry={vi.fn()}
        onConfirmExecuted={vi.fn()}
        onConfirmNotExecuted={vi.fn()}
      />,
    )

    expect(screen.getAllByText("结果待核对").length).toBeGreaterThan(0)
    expect(screen.getByRole("button", { name: "已核对并继续" })).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "确认未执行后重试" })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "重试失败步骤" })).not.toBeInTheDocument()
  })

  it("labels an owner-skipped reply attempt", () => {
    render(
      <ActionPlanPreview
        plan={plan}
        attempts={[pendingAttempts[0], { ...pendingAttempts[1], status: "skipped", error: "本人已经回复" }]}
      />,
    )

    expect(screen.getByText("已跳过")).toBeInTheDocument()
    expect(screen.getByText("原因：本人已经回复")).toHaveClass("text-text-muted")
    expect(screen.getByText("原因：本人已经回复")).not.toHaveClass("text-destructive")
  })

  it("shows attachment identity without exposing its full local path", () => {
    render(
      <ActionPlanPreview
        plan={{
          item_id: "round-attachment",
          revision: 1,
          plan_id: "plan-attachment",
          plan_hash: "hash-attachment",
          actions: [{
            action_id: "action-file",
            ref: "bundle",
            type: "attachment",
            media_type: "file",
            file_path: "/private/tmp/customer/bundle.zip",
            sha256: "a".repeat(64),
          }],
        }}
        attempts={[{
          plan_id: "plan-attachment",
          action_id: "action-file",
          type: "attachment",
          status: "pending",
          payload_hash: "payload",
        }]}
      />,
    )

    expect(screen.getByText("发送附件")).toBeInTheDocument()
    expect(screen.getByText("bundle.zip")).toBeInTheDocument()
    expect(screen.queryByText("/private/tmp/customer/bundle.zip")).not.toBeInTheDocument()
    expect(screen.getByText("a".repeat(64))).toBeInTheDocument()
  })
})
