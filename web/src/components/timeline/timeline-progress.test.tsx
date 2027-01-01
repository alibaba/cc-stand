import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import { startEventStream, stopEventStream } from "@/api/events"
import { TooltipProvider } from "@/components/ui/tooltip"
import type { AgentEvent, InboxItem, Subscription } from "@/types/api"
import { Timeline } from "./timeline"
import { useAppStore } from "@/stores/app-store"
import { AggregationProgress } from "@/stand/ConversationProgress"

vi.mock("@/components/composer/composer", () => ({ UnifiedComposer: () => <div>输入框</div> }))

class FakeEventSource extends EventTarget {
  static latest: FakeEventSource
  constructor() { super(); FakeEventSource.latest = this }
  close() {}
  emit(name: string, data: unknown) {
    this.dispatchEvent(new MessageEvent(name, { data: JSON.stringify(data) }))
  }
}

const subscription = { id: "synthetic", source: { type: "group", target: "synthetic-group" } } as Subscription
const at = "2026-09-22T10:00:00Z"
const message = { id: "synthetic-message", open_message_id: "synthetic-message", sender: "合成联系人", content: "请检查合成任务", create_time: at }
const retry: AgentEvent = {
  at, role: "proxy", type: "control", control: "acp_prompt_recovery", done: false,
  content: "Qoder 执行遇到内部错误（ACP 500），正在恢复并重试（2/3）",
}
let client: QueryClient
let current: InboxItem

beforeEach(() => {
  vi.stubGlobal("EventSource", FakeEventSource)
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  Element.prototype.scrollTo = vi.fn()
  localStorage.clear()
  current = {
    id: "synthetic-round", subscription_id: subscription.id, subscription: "合成订阅", revision: 1,
    status: "queued", created_at: at, updated_at: at, message,
    source: subscription.source, mode: "translate_with_source", send_policy: "approval", events: [],
  } as InboxItem
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(["inbox", subscription.id], snapshot([current]))
  client.setQueryData(["inbox", "blocked"], [])
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.includes("/messages")) return { messages: [message], has_more: false }
    if (path === "/api/inbox/blocked") return []
    if (path === "/api/inbox?subscription_id=synthetic&view=timeline&limit=80") return [structuredClone(current)]
    throw new Error(`Unexpected GET ${path}`)
  })
  vi.spyOn(api, "post")
})

afterEach(() => {
  stopEventStream()
  cleanup()
  client.clear()
  localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function snapshot(items: InboxItem[]) {
  return { pages: [{ items }], pageParams: [""] }
}

function mount(item: InboxItem | null = current) {
  client.setQueryData(["inbox", subscription.id], snapshot(item ? [item] : []))
  render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={subscription} onOpenMission={vi.fn()} />
  </TooltipProvider></QueryClientProvider>)
}

async function publish(patch: Partial<InboxItem>, event = "inbox_updated") {
  current = { ...current, ...patch }
  act(() => FakeEventSource.latest.emit(event, event === "agent_event" ? current.events?.at(-1) : current))
  await waitFor(() => expect(client.getQueryData(["inbox", subscription.id])).toEqual(snapshot([current])), { timeout: 2_000 })
}

it("shows scoped routing and conversation waiting above the composer until each finishes", async () => {
  let routing = false
  let pending = false
  const previous = vi.mocked(api.get).getMockImplementation()!
  vi.mocked(api.get).mockImplementation(async path => {
    if (path === "/api/stands") return { stands: [{ id: "review", name: "评审助手", path: "review" }] }
    if (path === "/api/cc?source_kind=conversation&source_ref=synthetic") {
      return { cc: [{ id: "cc-test", stand_id: "review" }], pending_trigger: pending,
        routing: routing ? { "cc-test": [{ status: "routing", at: Date.now() - 2000 }] } : {} }
    }
    return previous(path)
  })
  render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={subscription} onOpenMission={vi.fn()} bubbleIdentity={() => undefined} />
  </TooltipProvider></QueryClientProvider>)
  await screen.findByText(message.content)
  startEventStream(client)
  const emit = (name: string) => act(() => FakeEventSource.latest.emit(name, { subscription_id: subscription.id }))
  routing = true
  emit("cc_routing")
  const progress = await screen.findByRole("status", { name: "Stand 处理进度" })
  expect(progress).toHaveTextContent("语义匹配中")
  await within(progress).findByText("评审助手")
  expect(progress).toHaveTextContent(/\d+ 秒/)
  pending = true
  emit("cc_trigger_pending")
  await within(progress).findByText("对话 Stand 已触发，等待处理")
  routing = false
  emit("cc_routing")
  await waitFor(() => expect(progress).not.toHaveTextContent("语义匹配中"), { timeout: 2200 })
  expect(progress).toHaveTextContent("对话 Stand 已触发")
  pending = false
  emit("inbox_created")
  await waitFor(() => expect(progress).not.toBeInTheDocument(), { timeout: 2200 })
  expect(api.post).not.toHaveBeenCalled()
})

it("工作区同一对话打开两次，首次定位待处理消息只滚动当前窗格", async () => {
  current = { ...current, status: "failed", error: "合成任务失败" }
  client.setQueryData(["inbox", subscription.id], snapshot([current]))
  const focused = useAppStore.getState().focusedInboxId
  const { container } = render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={subscription} compact onOpenMission={vi.fn()} bubbleIdentity={() => undefined} />
    <Timeline subscription={subscription} compact onOpenMission={vi.fn()} bubbleIdentity={() => undefined} />
  </TooltipProvider></QueryClientProvider>)
  const buttons = await screen.findAllByRole("button", { name: "失败 1 条，点击定位" })
  const rows = container.querySelectorAll<HTMLElement>('[data-round="agent"]')
  expect(rows).toHaveLength(2)
  rows.forEach(row => { row.scrollIntoView = vi.fn() })
  fireEvent.click(buttons[1])
  expect(rows[1].scrollIntoView).toHaveBeenCalledTimes(1)
  expect(rows[0].scrollIntoView).not.toHaveBeenCalled()
  expect(useAppStore.getState().focusedInboxId).toBe(focused)
})

it("聚合倒计时按截止时间刷新，重新触发时延长，到期不再显示聚合", () => {
  vi.useFakeTimers()
  try {
    const now = Date.now()
    const { rerender } = render(<AggregationProgress until={now + 7500} />)
    expect(screen.getByText("消息聚合中 · 剩余 8 秒")).toBeVisible()
    act(() => vi.advanceTimersByTime(1500))
    expect(screen.getByText("消息聚合中 · 剩余 6 秒")).toBeVisible()
    rerender(<AggregationProgress until={now + 9000} />)
    expect(screen.getByText("消息聚合中 · 剩余 8 秒")).toBeVisible()
    act(() => vi.advanceTimersByTime(7500))
    expect(screen.getByText("已触发，等待处理")).toBeVisible()
  } finally {
    vi.useRealTimers()
  }
})

it("按 CC 展示判断重试和聚合进度", async () => {
  const previous = vi.mocked(api.get).getMockImplementation()!
  vi.mocked(api.get).mockImplementation(async path => {
    if (path === "/api/stands") return { stands: [{ id: "one", name: "评审", path: "one" }, { id: "two", name: "安排", path: "two" }] }
    if (path.startsWith("/api/cc?")) return {
      cc: [{ id: "a", stand_id: "one" }, { id: "b", stand_id: "two" }], pending_cc_ids: ["b"],
      aggregate_until_ms: { b: Date.now() + 7500 },
      routing: { a: [{ status: "routing", stage: "retry_wait", at: Date.now() - 5000 }] },
    }
    return previous(path)
  })
  render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={subscription} onOpenMission={vi.fn()} bubbleIdentity={() => undefined} />
  </TooltipProvider></QueryClientProvider>)
  const progress = await screen.findByRole("status", { name: "Stand 处理进度" })
  expect(await within(progress).findByText("评审")).toBeVisible()
  expect(progress).toHaveTextContent("正在重试 1/1")
  expect(progress).toHaveTextContent("语义匹配中")
  expect(progress).toHaveTextContent(/安排消息聚合中 · 剩余 \d+ 秒/)
})

it("creates the bubble on inbound acceptance without reloading a history-only conversation", async () => {
  mount(null)
  await screen.findByText(message.content)
  expect(screen.queryByRole("article", { name: "Agent 处理气泡" })).not.toBeInTheDocument()
  startEventStream(client)
  await publish({ status: "queued" }, "inbox_created")
  expect(screen.getByRole("article", { name: "Agent 处理气泡" })).toHaveTextContent("排队中")
  expect(api.post).not.toHaveBeenCalled()
})

it("shows an inbound round before output and updates the same bubble through retry, output and failure via SSE", async () => {
  mount()
  const bubble = screen.getByRole("article", { name: "Agent 处理气泡" })
  expect(within(bubble).getByRole("status", { name: "Agent 状态：排队中" })).toBeVisible()
  expect(bubble).toHaveTextContent("任务已受理，等待开始处理")
  expect(screen.getAllByText(message.content)).toHaveLength(1)
  startEventStream(client)

  await publish({ status: "processing" })
  expect(bubble).toHaveTextContent("处理中，等待 Agent 输出")
  await publish({ events: [retry] }, "agent_event")
  expect(within(bubble).getByLabelText("系统进度")).toHaveTextContent(retry.content!)
  expect(bubble).not.toHaveTextContent("等待 Agent 输出")
  expect(screen.queryByRole("button", { name: "发送这条 Agent 消息" })).not.toBeInTheDocument()

  const output: AgentEvent = { at, role: "proxy", type: "text", content: "正在检查合成任务", done: false }
  await publish({ events: [retry, output] }, "agent_event")
  expect(bubble).toHaveTextContent(output.content!)
  expect(screen.getByRole("article", { name: "Agent 处理气泡" })).toBe(bubble)
  await publish({ status: "failed", error: "Qoder 执行失败，重试次数已用尽" }, "inbox_failed")
  expect(within(bubble).getByRole("status", { name: "Agent 状态：失败" })).toBeVisible()
  expect(bubble).toHaveTextContent(current.error!)
  expect(within(bubble).getByRole("button", { name: "重跑" })).toBeVisible()
  expect(api.post).not.toHaveBeenCalled()
})

it.each([{ events: [] }, { events: [retry] }])("removes an empty inbound bubble after ignore, including system-only history: $events", async ({ events }) => {
  current = { ...current, status: "processing", events }
  mount()
  expect(screen.getByRole("article", { name: "Agent 处理气泡" })).toBeVisible()
  startEventStream(client)
  await publish({ status: "ignored", decision: { action: "ignore", reasoning: "合成通知无需回复" } }, "inbox_ignored")
  expect(screen.queryByRole("article", { name: "Agent 处理气泡" })).not.toBeInTheDocument()
  fireEvent.click(screen.getByRole("button", { name: "无需回复" }))
  expect(screen.getByText("合成通知无需回复")).toBeVisible()
})

it.each(["Agent 初始化失败", undefined])("keeps an inbound startup failure visible without any Agent events: %s", (error) => {
  mount({ ...current, status: "failed", error })
  const bubble = screen.getByRole("article", { name: "Agent 处理气泡" })
  const detail = error || "处理失败，未提供错误详情"
  expect(bubble).toHaveTextContent(detail)
  expect(within(bubble).getByRole("button", { name: "重跑" })).toBeVisible()
  expect(screen.getAllByText(detail)).toHaveLength(1)
})

it("retains feedback for an ignored console request with no output", () => {
  mount({ ...current, status: "ignored", console_origin: true })
  expect(screen.getByRole("article", { name: "Agent 处理气泡" })).toHaveTextContent("无需回复")
})

it("does not create an Agent bubble for history-only messages or direct sends", async () => {
  mount({ ...current, status: "failed", direct: true })
  expect(screen.queryByRole("article", { name: "Agent 处理气泡" })).not.toBeInTheDocument()
  await act(async () => client.setQueryData(["inbox", subscription.id], snapshot([])))
  await screen.findByText(message.content)
  expect(screen.queryByRole("article", { name: "Agent 处理气泡" })).not.toBeInTheDocument()
})

it("hides unrelated controls and keeps retry progress distinct from a final reply", () => {
  const hidden: AgentEvent = { ...retry, control: "turn_superseded", content: "内部控制内容" }
  mount({ ...current, status: "pending_reply", events: [hidden, retry,
    { at, role: "proxy", type: "result", content: "合成检查结果", done: true },
  ] })
  const bubble = screen.getByRole("article", { name: "Agent 对你说" })
  expect(bubble).not.toHaveTextContent(hidden.content!)
  expect(within(bubble).getByLabelText("系统进度")).toHaveTextContent(retry.content!)
  fireEvent.click(within(bubble).getByRole("button", { name: "编辑这条 Agent 消息" }))
  expect(within(bubble).getByRole("textbox", { name: "编辑消息" })).toHaveValue("合成检查结果")
  expect(api.post).not.toHaveBeenCalled()
})

it.each(["acp_initialize_retry", "acp_prompt_recovery", "acp_retry_finished"])("shows supported system progress %s with call-history folding disabled", (control) => {
  localStorage.setItem("cc-stand-call-history-collapse", "false")
  mount({ ...current, status: "processing", events: [{ ...retry, control }] })
  const bubble = screen.getByRole("article", { name: "Agent 处理气泡" })
  expect(within(bubble).getByLabelText("系统进度")).toHaveTextContent(retry.content!)
  fireEvent.click(within(bubble).getByRole("button", { name: /Agent 状态：处理中/ }))
  expect(bubble).toHaveTextContent("系统进度")
  expect(bubble).toHaveTextContent(retry.content!)
})
