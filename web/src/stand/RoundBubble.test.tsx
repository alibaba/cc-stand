import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { InboxItem } from "@/types/api"
import { RoundBubble } from "./RoundBubble"

// 完整处理过程另有测试；这里只看它被收在哪里
vi.mock("@/components/timeline/agent-bubble", () => ({ AgentBubble: ({ item }: { item: InboxItem }) => <p>完整处理过程 {item.id}</p> }))

afterEach(cleanup)

function round(patch: Partial<InboxItem>): InboxItem {
  return {
    id: "round-1", revision: 1, subscription_id: "sub-1", subscription: "曲为", status: "ignored",
    created_at: "2026-12-17T10:00:00Z", updated_at: "2026-12-17T10:01:00Z",
    message: { id: "m1", content: "有空聊聊细节", sender: "曲为" },
    ...patch,
  } as InboxItem
}

function mount(ui: ReactNode) {
  render(<QueryClientProvider client={new QueryClient()}>{ui}</QueryClientProvider>)
  return userEvent.setup()
}

it("shows what the Stand said and the result, with the full process folded away", async () => {
  const user = mount(<RoundBubble item={round({ execution_result: "你们在接着聊，这轮我不插话。", decision: { action: "ignore", reasoning: "本人正在亲自回复" } as InboxItem["decision"] })}
    signature={<span>路过的 Stand</span>} refs={[{ label: "路过的 Stand 的工作指南", open: vi.fn() }]} />)

  const bubble = screen.getByRole("article", { name: "Stand 处理气泡" })
  expect(within(bubble).getByText("路过的 Stand")).toBeInTheDocument()
  expect(within(bubble).getByText("你们在接着聊，这轮我不插话。")).toBeInTheDocument()
  expect(within(bubble).getByText("无需回复")).toBeInTheDocument()
  // 处理过程默认收起
  expect(screen.getByText("完整处理过程 round-1")).not.toBeVisible()

  await user.click(screen.getByText("参考"))
  expect(within(screen.getByRole("list")).getAllByRole("listitem").map(line => line.textContent)).toEqual(["本人正在亲自回复", "路过的 Stand 的工作指南 ›"])
  await user.click(screen.getByText("处理过程"))
  expect(screen.getByText("完整处理过程 round-1")).toBeVisible()
})

it("says why a round failed and offers 重跑 right there, keeping the process folded", async () => {
  const post = vi.spyOn(api, "post").mockResolvedValue({})
  const user = mount(<RoundBubble item={round({ status: "failed", error: "进程重启导致轮次中断，可点击重跑" })} />)
  expect(screen.getByText("进程重启导致轮次中断，可点击重跑")).toBeInTheDocument()
  expect(screen.getByText("失败")).toBeInTheDocument()
  expect(screen.getByText("完整处理过程 round-1")).not.toBeVisible()
  await user.click(screen.getByRole("button", { name: "重跑" }))
  expect(post).toHaveBeenCalledWith("/api/inbox/round-1/reprocess", undefined)
  post.mockRestore()
})

it("opens the process when you have to act inside it: a multi-action draft or a failed send", () => {
  const plan = { plan_id: "p1", actions: [{ action_id: "a1", type: "reply", content: "好" }, { action_id: "a2", type: "react", emoji: "赞" }] }
  const view = mount(<RoundBubble item={round({ status: "draft", action_plan: plan } as Partial<InboxItem>)} />)
  expect(screen.getByText("待你处理")).toBeInTheDocument()
  expect(screen.getByText("完整处理过程 round-1")).toBeVisible()
  cleanup()
  void view
  mount(<RoundBubble item={round({ status: "failed", action_plan: plan } as Partial<InboxItem>)} />)
  expect(screen.queryByRole("button", { name: "重跑" })).not.toBeInTheDocument()
  expect(screen.getByText("完整处理过程 round-1")).toBeVisible()
})

it("shows a running round as in progress", () => {
  mount(<RoundBubble item={round({ status: "processing" })} />)
  expect(screen.getByRole("status")).toHaveTextContent("正在处理…")
  expect(screen.queryByText("参考")).not.toBeInTheDocument()
})
