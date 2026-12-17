import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, it, vi } from "vitest"
import type { InboxItem } from "@/types/api"
import { DraftBubble } from "./DraftBubble"

afterEach(cleanup)

const item = {
  id: "round-1", revision: 1, subscription_id: "sub-1", subscription: "产品群", status: "draft",
  created_at: "2026-12-16T08:00:00Z", updated_at: "2026-12-16T08:01:00Z",
  message: { id: "m1", content: "评审什么时候？", sender: "周蕾" },
  decision: { action: "reply", reasoning: "对方在问评审时间" },
  action_plan: { plan_id: "plan-1", actions: [{ action_id: "a1", type: "reply", content: "周五下午。", review_basis: "日历里评审排在周五 15:00" }] },
} as unknown as InboxItem

function mount(ui: ReactNode) {
  const client = new QueryClient()
  render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
  return userEvent.setup()
}

it("lists what the draft is based on and where to adjust it, one per line", async () => {
  const openRule = vi.fn()
  const user = mount(<DraftBubble item={item} refs={[{ label: "CC：有人 @ 我时", open: openRule }, { label: "评审助手 的工作指南", open: vi.fn() }]} />)

  await user.click(screen.getByText("参考"))
  const lines = within(screen.getByRole("list")).getAllByRole("listitem").map(line => line.textContent)
  expect(lines).toEqual(["对方在问评审时间", "日历里评审排在周五 15:00", "CC：有人 @ 我时 ›", "评审助手 的工作指南 ›"])

  await user.click(screen.getByRole("button", { name: "CC：有人 @ 我时 ›" }))
  expect(openRule).toHaveBeenCalledTimes(1)
})

it("leaves 参考 out when there is nothing to list", () => {
  mount(<DraftBubble item={{ ...item, decision: undefined, action_plan: { ...item.action_plan!, actions: [{ ...item.action_plan!.actions[0], review_basis: undefined }] } } as InboxItem} />)
  expect(screen.queryByText("参考")).not.toBeInTheDocument()
  expect(screen.queryByRole("list")).not.toBeInTheDocument()
})
