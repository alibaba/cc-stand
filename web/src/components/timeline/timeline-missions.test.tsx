import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, render, screen, within } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { DingMessage, InboxItem, MissionRecord, Subscription } from "@/types/api"
import { Timeline } from "./timeline"

vi.mock("@/components/timeline/internal-message-card", () => ({
  InternalMessageCard: ({ item }: { item: InboxItem }) => <article aria-label="对话内部消息">{item.subscription_message?.content}</article>,
}))
vi.mock("@/components/timeline/message-bubble", async (importOriginal) => ({
  ...await importOriginal<typeof import("./message-bubble")>(),
  TheirBubble: ({ message }: { message: DingMessage }) => <p>{message.content}</p>,
  MyBubble: ({ content }: { content: string }) => <p>{content}</p>,
  StatusAnnotation: () => null,
}))
vi.mock("@/components/composer/composer", () => ({ UnifiedComposer: () => <div>输入框</div> }))

afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals() })

it("renders only communication events and does not anchor Mission records in the timeline", async () => {
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  Element.prototype.scrollTo = vi.fn()
  const subscription = { id: "a", source: { type: "group", target: "group-a" } } as Subscription
  const record: MissionRecord = { id: "mission", origin_subscription_id: "a", participants: ["a", "b"], goal: "协调任务", progress: "等待回复", created_at: "2026-09-08T10:01:00Z", updated_at: "2026-09-08T10:01:00Z" }
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.startsWith("/api/missions?")) return { records: [record] }
    if (path.startsWith("/api/subscriptions/a/messages")) return { messages: [{ id: "m", content: "请协调一下", create_time: "2026-09-08T10:00:00Z" }], has_more: false }
    if (path === "/api/inbox/blocked") return []
    if (path.startsWith("/api/inbox?")) return [{
      id: "internal", subscription_id: "a", status: "ignored", created_at: "2026-09-08T10:02:00Z", updated_at: "2026-09-08T10:02:00Z",
      message: { id: "synthetic", content: "内部内容不可冒充联系人" },
      subscription_message: { id: "ba", from: "b", to: "a", content: "收到反馈", mission_id: "mission" },
    }]
    throw new Error(`Unexpected GET ${path}`)
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Timeline subscription={subscription} onOpenMission={vi.fn()} /></QueryClientProvider>)
  await screen.findByText("收到反馈")
  expect(screen.queryByText("内部内容不可冒充联系人")).not.toBeInTheDocument()
  const flow = screen.getByRole("list", { name: "对话时间线" })
  const before = flow.textContent!
  expect(before.indexOf("请协调一下")).toBeLessThan(before.indexOf("收到反馈"))
  expect(screen.queryByText("协调任务")).not.toBeInTheDocument()
  client.setQueryData(["missions", "list", "a", "", false, 0], { records: [{ ...record, progress: "更新了摘要", updated_at: "2026-09-08T10:03:00Z" }] })
  expect(flow.textContent).toBe(before)
  expect(screen.queryByText("更新了摘要")).not.toBeInTheDocument()
  expect(api.get).not.toHaveBeenCalledWith(expect.stringContaining("/api/missions"))
})

it("shows an accepted internal round while queued, then updates it with actual Agent output", async () => {
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  Element.prototype.scrollTo = vi.fn()
  const subscription = { id: "a", source: { type: "group", target: "group-a" } } as Subscription
  const item = {
    id: "internal-feedback", subscription_id: "a", status: "queued", created_at: "2026-09-08T10:34:00Z", updated_at: "2026-09-08T10:34:00Z",
    message: {}, subscription_message: { id: "ba", from: "b", to: "a", content: "补贴和排期已确认", mission_id: "mission" },
  } as InboxItem
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.startsWith("/api/subscriptions/a/messages")) return { messages: [], has_more: false }
    if (path === "/api/inbox/blocked") return []
    if (path.startsWith("/api/inbox?")) return [item]
    throw new Error(`Unexpected GET ${path}`)
  })
  const post = vi.spyOn(api, "post")
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Timeline subscription={subscription} onOpenMission={vi.fn()} /></QueryClientProvider>)
  await screen.findByText("补贴和排期已确认")
  const bubble = screen.getByRole("article", { name: "Agent 处理气泡" })
  expect(bubble).toHaveTextContent("排队中")
  const outcome = "进展已记录，继续等待数据监控反馈。"
  client.setQueryData(["inbox", "a"], { pageParams: [""], pages: [{ items: [{
    ...item, status: "ignored", events: [{ at: "2026-09-08T10:35:00Z", role: "proxy", type: "result", content: outcome, done: true }],
  }] }] })
  await screen.findByText(outcome)
  const flow = screen.getByRole("list", { name: "对话时间线" })
  expect(flow.textContent!.indexOf("补贴和排期已确认")).toBeLessThan(flow.textContent!.indexOf(outcome))
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
  expect(screen.getByRole("article", { name: "Agent 处理气泡" })).toBe(bubble)
  expect(post).not.toHaveBeenCalled()
})

it("identifies owner instructions, preserves task sources and follows the input with its Agent output", async () => {
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  Element.prototype.scrollTo = vi.fn()
  const subscription = { id: "a", source: { type: "group", target: "group-a" } } as Subscription
  const input = "不用重复催问，等监控反馈。"
  const output = "将等待新的监控消息。"
  const base = { subscription_id: "a", status: "ignored", message: {}, created_at: "2026-09-08T10:36:00Z", updated_at: "2026-09-08T10:37:00Z" }
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.startsWith("/api/subscriptions/a/messages")) return { messages: [], has_more: false }
    if (path === "/api/inbox/blocked") return []
    if (path.startsWith("/api/inbox?")) return [
      { ...base, id: "owner", console_origin: true, instructions: [{ at: base.created_at, content: input, owner_authored: true }], events: [{ at: base.updated_at, role: "proxy", type: "result", content: output, done: true }] },
      { ...base, id: "scheduled", message: { id: "proactive-scheduled", sender: "你（定时任务）", content: "核实监控进展。" } },
      { ...base, id: "daily", timer_due_at: base.created_at, status: "pending_reply", reply_draft: "监控正常。",
        message: { id: "proactive-timer-1", sender: "定时 CC", content: "汇总监控情况。" } },
      { ...base, id: "legacy", instructions: [{ at: base.created_at, content: "历史引导。" }] },
    ]
    throw new Error(`Unexpected GET ${path}`)
  })
  const post = vi.spyOn(api, "post")
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><Timeline subscription={subscription} onOpenMission={vi.fn()} /></QueryClientProvider>)
  const inputs = await screen.findAllByRole("article", { name: "交给 Stand 的消息" })
  const owner = inputs.find((entry) => within(entry).queryByText(input))!
  expect(within(owner).getByText("你")).toBeVisible()
  expect(within(owner).getByText("交给 Stand")).toBeVisible()
  const scheduled = screen.getByText("核实监控进展。").closest("article")!
  expect(within(scheduled).getByText("你（定时任务）")).toBeVisible()
  expect(within(scheduled).queryByText("你")).not.toBeInTheDocument()
  const timer = inputs.find((entry) => within(entry).queryByText("汇总监控情况。"))!
  expect(timer.closest("li")).toHaveAttribute("data-inbox-id", "daily")
  expect(screen.getByText("监控正常。").closest("li")).toHaveAttribute("data-inbox-id", "daily")
  const legacy = screen.getByText("历史引导。").closest("article")!
  expect(within(legacy).getByText("引导")).toBeVisible()
  expect(within(legacy).queryByText("你")).not.toBeInTheDocument()
  const reply = screen.getByText(output)
  expect(owner.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(owner.closest("li")).toHaveAttribute("data-inbox-id", "owner")
  expect(reply.closest("li")).toHaveAttribute("data-inbox-id", "owner")
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
  expect(post).not.toHaveBeenCalled()
})
