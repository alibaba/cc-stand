import { useState, type ComponentProps } from "react"
import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { TriggerFields } from "./DelegationFields"

const agent = { type: "codex" }
vi.mock("@/api/queries", () => ({
  useConfig: () => ({ data: { runtime: {}, agents: { semantic_matcher: agent } } }),
}))

afterEach(() => {
  cleanup()
  agent.type = "codex"
})
function Fields() {
  const [value, set] = useState<ComponentProps<typeof TriggerFields>["value"]>({ condition: "mention", keywords: "" })
  return <TriggerFields name="test" group reactions={[]} value={value} onChange={patch => set({ ...value, ...patch })} />
}

it("按需显示描述，规则优先，全量触发关闭语义匹配", () => {
  render(<Fields />)
  const smart = screen.getByLabelText("语义匹配")
  expect(screen.queryByLabelText("触发描述")).toBeNull()
  fireEvent.click(smart)
  expect(screen.getByText("请填写触发描述")).toBeVisible()
  expect(screen.getByPlaceholderText("描述哪些消息需要这个 Stand 处理")).toHaveValue("")
  fireEvent.change(screen.getByLabelText("触发描述"), { target: { value: "有人请我确认时间" } })
  expect(screen.getByText("规则未命中时，再由 AI 判断。")).toBeVisible()
  expect(screen.queryByText(/设置|未配置/)).toBeNull()
  expect(screen.queryByText("测试触发条件")).toBeNull()
  fireEvent.click(screen.getByLabelText("收到新消息时"))
  expect(smart).toBeDisabled()
  expect(smart).not.toBeChecked()
  fireEvent.click(screen.getByLabelText("规则匹配"))
  expect(screen.getByText("请至少选择一种匹配方式")).toBeVisible()
  fireEvent.click(smart)
  expect(screen.queryByText(/规则未命中时/)).toBeNull()
  expect(screen.getByLabelText("触发描述")).toBeVisible()
})

it("只在当前 Agent 不兼容时提示更换配置", () => {
  agent.type = "qoder"
  render(<Fields />)
  fireEvent.click(screen.getByLabelText("语义匹配"))
  expect(screen.getByText(/当前 Agent 不支持语义匹配/)).toBeVisible()
})
