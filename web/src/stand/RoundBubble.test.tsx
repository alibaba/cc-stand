import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { InboxItem } from "@/types/api"
import { DraftBubble } from "./DraftBubble"
import { RoundBubble } from "./RoundBubble"
import { useProcessView } from "./stands"

// 完整处理记录和处理过程另有测试；这里只看它们被收在哪里
vi.mock("@/components/timeline/agent-bubble", () => ({
  AgentBubble: ({ item }: { item: InboxItem }) => <p>完整处理记录 {item.id}</p>,
  ProcessTrace: ({ item }: { item: InboxItem }) => <p>处理过程 {item.id}</p>,
}))

beforeEach(() => useProcessView.setState({ expanded: false }))
afterEach(() => { cleanup(); vi.restoreAllMocks() })

function round(patch: Partial<InboxItem>): InboxItem {
  return {
    id: "round-1", revision: 1, subscription_id: "sub-1", subscription: "曲为", status: "ignored",
    created_at: "2026-12-17T10:00:00Z", updated_at: "2026-12-17T10:01:00Z",
    message: { id: "m1", content: "有空聊聊细节", sender: "曲为" },
    ...patch,
  } as InboxItem
}

const plan = { plan_id: "p1", actions: [{ action_id: "a1", type: "reply", content: "好" }, { action_id: "a2", type: "react", emoji: "赞" }] }

function mount(ui: ReactNode) {
  render(<QueryClientProvider client={new QueryClient()}>{ui}</QueryClientProvider>)
  return userEvent.setup()
}

it("shows what the Stand said and the result, with the process folded away", async () => {
  const user = mount(<RoundBubble item={round({ execution_result: "你们在接着聊，这轮我不插话。", decision: { action: "ignore", reasoning: "本人正在亲自回复" } as InboxItem["decision"] })}
    signature={<span>路过的 Stand</span>} refs={[{ label: "路过的 Stand 的工作指南", open: vi.fn() }]} />)

  const bubble = screen.getByRole("article", { name: "Stand 处理气泡" })
  expect(within(bubble).getByText("路过的 Stand")).toBeInTheDocument()
  expect(within(bubble).getByText("你们在接着聊，这轮我不插话。")).toBeInTheDocument()
  expect(within(bubble).getByText("无需回复")).toBeInTheDocument()
  expect(screen.getByText("处理过程 round-1")).not.toBeVisible()
  expect(screen.queryByText(/完整处理记录/)).not.toBeInTheDocument()

  await user.click(screen.getByText("参考"))
  expect(within(screen.getByRole("list")).getAllByRole("listitem").map(line => line.textContent)).toEqual(["本人正在亲自回复", "路过的 Stand 的工作指南 ›"])
  await user.click(screen.getByText("处理过程"))
  expect(screen.getByText("处理过程 round-1")).toBeVisible()
})

it("合并后没有内容时不留空气泡，有记录时只留一行可展开的提示", async () => {
  const user = mount(<>
    <RoundBubble item={round({ status: "superseded" })} />
    <RoundBubble item={round({ id: "merged", status: "superseded", instructions: [{ content: "补充说明" }] })}
      signature={<span>全局 Stand</span>} />
  </>)
  expect(screen.queryByRole("article")).toBeNull()
  expect(screen.queryByText("全局 Stand")).toBeNull()
  expect(screen.queryByText("处理过程")).toBeNull()
  expect(screen.getByText("处理过程 merged")).not.toBeVisible()
  await user.click(screen.getByText("已并入新轮次"))
  expect(screen.getByText("处理过程 merged")).toBeVisible()
})

it("opens every process when 外观 says 展开", () => {
  useProcessView.setState({ expanded: true })
  mount(<>
    <RoundBubble item={round({ execution_result: "不插话" })} />
    <DraftBubble item={round({ id: "round-2", status: "draft", action_plan: { plan_id: "p2", actions: [{ action_id: "a1", type: "reply", content: "周五" }] } } as Partial<InboxItem>)} />
  </>)
  expect(screen.getByText("处理过程 round-1")).toBeVisible()
  expect(screen.getByText("处理过程 round-2")).toBeVisible()
})

it("keeps the reply draft's process folded too", () => {
  mount(<DraftBubble item={round({ status: "draft", action_plan: { plan_id: "p2", actions: [{ action_id: "a1", type: "reply", content: "周五" }] } } as Partial<InboxItem>)} />)
  expect(screen.getByRole("button", { name: "批准发送" })).toBeInTheDocument()
  expect(screen.getByRole("button", { name: "无需回复" })).toBeInTheDocument()
  expect(screen.getByRole("button", { name: "编辑" })).toBeInTheDocument()
  expect(screen.getByText("处理过程 round-1")).not.toBeVisible()
})

it("says why a round failed and offers 重跑 right there", async () => {
  const post = vi.spyOn(api, "post").mockResolvedValue({})
  const user = mount(<RoundBubble item={round({ status: "failed", error: "进程重启导致轮次中断，可点击重跑" })} />)
  expect(screen.getByText("进程重启导致轮次中断，可点击重跑")).toBeInTheDocument()
  expect(screen.getByText("失败")).toBeInTheDocument()
  expect(screen.getByText("处理过程 round-1")).not.toBeVisible()
  await user.click(screen.getByRole("button", { name: "重跑" }))
  expect(post).not.toHaveBeenCalled()
  await user.click(screen.getByRole("button", { name: "确认重新处理" }))
  expect(post).toHaveBeenCalledWith("/api/inbox/round-1/reprocess", undefined)
})

it("lets you stop a round that is still running", async () => {
  const post = vi.spyOn(api, "post").mockResolvedValue({})
  const user = mount(<RoundBubble item={round({ status: "processing" })} />)
  expect(screen.getByRole("status")).toHaveTextContent("正在处理…")
  await user.click(screen.getByRole("button", { name: "中断" }))
  expect(post).toHaveBeenCalledWith("/api/inbox/round-1/interrupt", undefined)
})

const timer = { cc_id: "daily", timer_due_at: "2026-12-17T10:00:00Z" }
it.each([
  ["普通回复", {}],
  ["定时汇报", timer],
  ["脚本命中", { ...timer, script_result: "条件已满足", script_hit_event_id: 23 }],
  ["脚本异常提醒", { ...timer, script_result: "需要重新登录" }],
] as const)("%s 使用普通的「对你说」气泡，本人可编辑后发送", async (_, source) => {
  const post = vi.spyOn(api, "post").mockResolvedValue({})
  const user = mount(<RoundBubble item={round({ ...source, status: "pending_reply", reply_draft: "周五下午可以" })} />)
  expect(screen.getByText("对你说")).toBeVisible()
  expect(screen.getByText("周五下午可以")).toBeVisible()
  expect(post).not.toHaveBeenCalled()
  await user.click(screen.getByRole("button", { name: "改这句话" }))
  const box = screen.getByRole("textbox", { name: "改这句话" })
  await user.clear(box)
  await user.type(box, "周五下午三点可以")
  expect(post).not.toHaveBeenCalled()
  await user.click(screen.getByRole("button", { name: "发给对方" }))
  expect(post).toHaveBeenCalledTimes(1)
  expect(post).toHaveBeenCalledWith("/api/inbox/round-1/reply", { content: "周五下午三点可以" })
})

it.each([false, true])("与 Stand 私聊时保留回复，省略「对你说」和转发操作（bare=%s）", bare => {
  mount(<RoundBubble item={round({ status: "pending_reply", reply_draft: "好" })} align="left" bare={bare} />)
  expect(screen.getByRole("article", { name: "Stand 处理气泡" })).toHaveClass("mr-auto")
  expect(screen.getByText("好")).toBeVisible()
  expect(screen.queryByText("对你说")).not.toBeInTheDocument()
  expect(screen.queryByRole("button", { name: "发给对方" })).not.toBeInTheDocument()
})

it("puts the full record inside, opened, when you have to approve several actions or a send failed", () => {
  const view = mount(<RoundBubble item={round({ status: "draft", action_plan: plan } as Partial<InboxItem>)} />)
  expect(screen.getByText("待审核")).toBeInTheDocument()
  expect(screen.getByText("完整处理记录 round-1")).toBeVisible()
  cleanup()
  void view
  mount(<RoundBubble item={round({ status: "failed", action_plan: plan } as Partial<InboxItem>)} />)
  expect(screen.queryByRole("button", { name: "重跑" })).not.toBeInTheDocument()
  expect(screen.getByText("完整处理记录 round-1")).toBeVisible()
})
