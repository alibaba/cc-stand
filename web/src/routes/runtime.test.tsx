import type { ReactNode } from "react"
import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import type { ExecutionSessionInfo, InboxItem } from "@/types/api"
import { TooltipProvider } from "@/components/ui/tooltip"

const { useInbox, useExecutionSessions, useParams } = vi.hoisted(() => ({
  useInbox: vi.fn(),
  useExecutionSessions: vi.fn(),
  useParams: vi.fn(),
}))

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, className }: { children: ReactNode; className?: string }) => (
    <a href="#" className={className}>{children}</a>
  ),
  useParams,
}))

vi.mock("@/api/queries", () => ({
  useInbox,
  useExecutionSessions,
  useSubscriptions: () => ({ data: [] }),
  useSubscription: () => ({ data: undefined }),
  useConfig: () => ({ data: { agents: { pi_execution: { type: "pi" } } } }),
  useSessionShortcuts: () => ({ data: [] }),
  useAddInstruction: () => ({ isPending: false }),
  useInterruptItem: () => ({ isPending: false }),
  useReprocessItem: () => ({ isPending: false }),
  useExecutionCommand: () => ({ isPending: false }),
  useNewExecutionCommand: () => ({ isPending: false }),
  useOpenCodexProject: () => ({ isPending: false }),
}))
vi.mock("@/components/sidebar/sidebar", () => ({
  Sidebar: ({ runtimeSessions }: { runtimeSessions: ReactNode }) => runtimeSessions,
}))

import { RuntimePage } from "./runtime"

function recoveredItem(role: "proxy" | "execution"): InboxItem {
  return {
    id: "synthetic-round",
    revision: 1,
    subscription_id: "synthetic-sub",
    subscription: "测试订阅",
    status: "sent",
    created_at: "2026-10-15T02:00:00Z",
    updated_at: "2026-10-15T02:00:03Z",
    message: { id: "synthetic-message", open_message_id: "synthetic-open-message", content: "检查工具恢复" },
    source: { type: "user", target: "synthetic-user" },
    mode: "translate_with_source",
    send_policy: "approval",
    events: [
      {
        at: "2026-10-15T02:00:01Z", role, type: "tool_result",
        tool_name: "Bash", error: "临时工具错误（合成）", done: true,
        execution_session_id: "synthetic-execution",
      },
      {
        at: "2026-10-15T02:00:02Z", role, type: "tool_result",
        tool_name: "Read", tool_input: '{"path":"/synthetic/missing.txt"}',
        tool_status: "error", tool_result: "未找到临时文件（合成）", done: true,
        execution_session_id: "synthetic-execution",
      },
      {
        at: "2026-10-15T02:00:03Z", role, type: "text",
        content: "已恢复并完成任务", done: true,
        execution_session_id: "synthetic-execution",
      },
    ],
  }
}

beforeEach(() => {
  useParams.mockReturnValue({})
  useExecutionSessions.mockReturnValue({ data: [], isLoading: false })
})

afterEach(cleanup)

it.each(["proxy", "execution"] as const)("keeps %s tool failures inspectable without thread error summaries", async (role) => {
  const user = userEvent.setup()
  useInbox.mockReturnValue({ data: [recoveredItem(role)], isLoading: false })
  if (role === "execution") {
    const execution: ExecutionSessionInfo = {
      key: "execution:synthetic", session_id: "synthetic-execution",
      work_dir: "/synthetic/workspace", name: "测试执行",
      status: "idle", subscriptions: ["synthetic-sub"],
    }
    useParams.mockReturnValue({ sessionKey: execution.key })
    useExecutionSessions.mockReturnValue({ data: [execution], isLoading: false })
  }

  render(<TooltipProvider><RuntimePage /></TooltipProvider>)

  const list = screen.getByLabelText("Runtime thread 列表")
  expect(within(list).queryByLabelText("包含错误")).not.toBeInTheDocument()
  expect(screen.queryByText("有错误")).not.toBeInTheDocument()
  expect(screen.getByText("环境信息")).toBeInTheDocument()
  expect(screen.getByText("临时工具错误（合成）")).toBeInTheDocument()
  expect(screen.getByText("已恢复并完成任务")).toBeInTheDocument()

  await user.click(screen.getByRole("button", { name: "Read file" }))
  await user.click(screen.getByRole("button", { name: "Read file synthetic/missing.txt" }))
  expect(screen.getByText("未找到临时文件（合成）")).toBeInTheDocument()
})

it("labels Pi in the execution environment", () => {
  useInbox.mockReturnValue({ data: [recoveredItem("execution")], isLoading: false })
  const execution: ExecutionSessionInfo = {
    key: "execution:pi", session_id: "pi-execution", agent_session_id: "pi-native",
    agent_type: "pi", work_dir: "/synthetic/workspace", name: "Pi 执行",
    status: "idle", subscriptions: ["synthetic-sub"],
  }
  useParams.mockReturnValue({ sessionKey: execution.key })
  useExecutionSessions.mockReturnValue({ data: [execution], isLoading: false })

  render(<TooltipProvider><RuntimePage /></TooltipProvider>)

  expect(screen.getByText("Provider").parentElement).toHaveTextContent("Pi")
})

it("labels Pi when choosing an agent for a new execution", async () => {
  const user = userEvent.setup()
  useInbox.mockReturnValue({ data: [], isLoading: false })
  render(<TooltipProvider><RuntimePage /></TooltipProvider>)

  await user.click(screen.getByRole("button", { name: "新建 Execution" }))

  expect(screen.getByRole("option", { name: "pi_execution · Pi" })).toHaveValue("pi_execution")
})

it("preserves the failed task status, error and retry action", () => {
  const item: InboxItem = {
    ...recoveredItem("proxy"), status: "failed", error: "任务最终失败（合成）",
  }
  useInbox.mockReturnValue({ data: [item], isLoading: false })

  render(<TooltipProvider><RuntimePage /></TooltipProvider>)

  expect(screen.getAllByText("失败").length).toBeGreaterThan(0)
  expect(screen.getByText("任务最终失败（合成）")).toBeInTheDocument()
  expect(screen.getByRole("button", { name: "重跑" })).toBeInTheDocument()
  expect(screen.queryByLabelText("包含错误")).not.toBeInTheDocument()
  expect(screen.queryByText("有错误")).not.toBeInTheDocument()
})
