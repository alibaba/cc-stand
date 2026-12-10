import { cleanup, render, screen } from "@testing-library/react"
import { afterEach, expect, it } from "vitest"
import { AgentWindow } from "./event-stream"
import { groupEventsIntoBlocks } from "@/lib/sessions"

afterEach(cleanup)

it("preserves each output round when rendering runtime images", () => {
  const blocks = groupEventsIntoBlocks([
    { kind: "agent", key: "a", role: "proxy", type: "text", content: "![过程图](/tmp/a.png)", sourceItemId: "round-a", at: 1, done: false },
    { kind: "agent", key: "b", role: "execution", type: "result", content: "![结果图](/tmp/b.png)", sourceItemId: "round-b", at: 2, done: true },
    { kind: "narrative", key: "c", role: "execution_result", type: "narrative", content: "![执行图](/tmp/c.png)", sourceItemId: "round-c", at: 3, done: true },
  ])
  render(<AgentWindow blocks={blocks} />)
  expect(screen.getByRole("img", { name: "过程图" })).toHaveAttribute("src", "/api/inbox/round-a/image?source=%2Ftmp%2Fa.png")
  expect(screen.getByRole("img", { name: "结果图" })).toHaveAttribute("src", "/api/inbox/round-b/image?source=%2Ftmp%2Fb.png")
  expect(screen.getByRole("img", { name: "执行图" })).toHaveAttribute("src", "/api/inbox/round-c/image?source=%2Ftmp%2Fc.png")
})

it("renders retry and completion as harness status, separate from model output", () => {
  const { rerender } = render(<AgentWindow blocks={[{ kind: "harness", key: "retry", content: "Qoder 执行遇到内部错误（ACP 500），正在恢复并重试（2/2）", done: false, at: 1 }]} />)
  expect(screen.getByRole("status").textContent).toContain("正在恢复")
  expect(screen.queryByText("Thinking…")).toBeNull()
  expect(screen.getByRole("status").querySelector(".animate-spin")).not.toBeNull()
  rerender(<AgentWindow blocks={[{ kind: "harness", key: "done", content: "Qoder 原会话恢复后执行完成（2/2）", done: true, at: 2 }]} />)
  expect(screen.getByRole("status").textContent).toContain("执行完成")
  expect(screen.getByRole("status").querySelector(".animate-spin")).toBeNull()
})
