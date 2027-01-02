import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { api, ApiError } from "@/api/client"
import { queryKeys } from "@/api/queries"
import { startEventStream, stopEventStream } from "@/api/events"
import { TooltipProvider } from "@/components/ui/tooltip"
import type { InboxItem, Subscription } from "@/types/api"
import { Timeline } from "./timeline"

vi.mock("@/components/composer/composer", () => ({ UnifiedComposer: () => <div>输入框</div> }))

class FakeEventSource extends EventTarget {
  static latest: FakeEventSource
  constructor() { super(); FakeEventSource.latest = this }
  close() {}
  emit(name: string, data: unknown = {}) {
    this.dispatchEvent(new MessageEvent(name, { data: JSON.stringify(data) }))
  }
}

afterEach(() => {
  stopEventStream()
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it("waits for the first round snapshot, keeps messages on failure and retries just the read", async () => {
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  const sub = { id: "slow", source: { type: "group", target: "group" } } as Subscription
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const message = { id: "one", sender: "合成联系人", content: "已加载的普通消息", create_time: "2026-09-09T10:00:00Z" }
  client.setQueryData(queryKeys.subscriptionMessages(sub.id), { messages: [message], has_more: false })
  let fail!: (error: Error) => void
  let finishRetry!: (rows: InboxItem[]) => void
  const get = vi.spyOn(api, "get").mockImplementationOnce(() => new Promise((_, reject) => { fail = reject }))
    .mockImplementationOnce(() => new Promise(resolve => { finishRetry = resolve }))
    .mockRejectedValueOnce(new Error("refresh failed"))
  const post = vi.spyOn(api, "post")
  const mounted = render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={sub} onOpenMission={vi.fn()} />
  </TooltipProvider></QueryClientProvider>)
  try {
    expect(screen.getByRole("status", { name: "正在加载对话" })).toBeVisible()
    expect(screen.queryByText("还没有消息")).not.toBeInTheDocument()
    expect(screen.queryByText(message.content)).not.toBeInTheDocument()
    await act(async () => fail(new Error("initial read failed")))
    expect(await screen.findByRole("alert")).toHaveTextContent("处理记录加载失败")
    expect(screen.getByText(message.content)).toBeVisible()
    fireEvent.click(screen.getByRole("button", { name: "重新加载处理记录" }))
    expect(await screen.findByText("正在重新加载处理记录…")).toBeVisible()
    expect(screen.getByText(message.content)).toBeVisible()
    await act(async () => finishRetry([]))
    await waitFor(() => expect(screen.queryByText("正在重新加载处理记录…")).not.toBeInTheDocument())
    await act(() => client.invalidateQueries({ queryKey: [...queryKeys.inbox, sub.id] }))
    expect(await screen.findByRole("alert")).toHaveTextContent("处理记录刷新失败")
    expect(screen.getByText(message.content)).toBeVisible()
    expect(get.mock.calls.map(([path]) => path)).toEqual(Array(3).fill("/api/inbox?subscription_id=slow&view=timeline&limit=80"))
    expect(post).not.toHaveBeenCalled()
  } finally {
    mounted.unmount()
    client.clear()
  }
})

it("refreshes only matching panes on a scoped event, then refreshes both when scope is unknown", async () => {
  vi.stubGlobal("EventSource", FakeEventSource)
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const subscriptions = ["left", "right"].map(id => ({ id, source: { type: "group", target: id } } as Subscription))
  const get = vi.spyOn(api, "get").mockImplementation(async path => {
    if (path.includes("/messages")) return { messages: [], has_more: false }
    if (path.startsWith("/api/inbox?")) return []
    throw new Error(`Unexpected GET ${path}`)
  })
  const mounted = render(<QueryClientProvider client={client}><TooltipProvider>
    {subscriptions.map(sub => <Timeline key={sub.id} subscription={sub} onOpenMission={vi.fn()} />)}
  </TooltipProvider></QueryClientProvider>)
  try {
    await waitFor(() => expect(screen.getAllByText("还没有消息")).toHaveLength(2))
    startEventStream(client)
    get.mockClear()
    act(() => FakeEventSource.latest.emit("inbox_updated", { subscription_id: "left" }))
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(get.mock.calls.map(([path]) => path).sort()).toEqual([
      "/api/inbox?subscription_id=left&view=timeline&limit=80", "/api/subscriptions/left/messages?limit=80&view=timeline",
    ])
    get.mockClear()
    act(() => FakeEventSource.latest.emit("agent_event", { type: "result", done: true, subscription_id: "left" }))
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(get.mock.calls.map(([path]) => path)).toEqual(["/api/inbox?subscription_id=left&view=timeline&limit=80"])
    get.mockClear()
    act(() => FakeEventSource.latest.emit("agent_event", { type: "result", done: true }))
    await waitFor(() => expect(client.isFetching()).toBe(0))
    expect(get.mock.calls.map(([path]) => path).sort()).toEqual([
      "/api/inbox?subscription_id=left&view=timeline&limit=80", "/api/inbox?subscription_id=right&view=timeline&limit=80",
    ])
  } finally {
    mounted.unmount()
    client.clear()
  }
})

it("loads older rounds on demand, keeping the current page on error and retrying the same cursor", async () => {
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  const sub = { id: "paged", source: { type: "group", target: "group" } } as Subscription
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(queryKeys.subscriptionMessages(sub.id), { messages: [], has_more: false })
  const round = (id: string, content: string) => ({
    id, subscription_id: sub.id, status: "sent", direct: true, message: { id, content },
    created_at: "2026-09-09T10:00:00Z", updated_at: "2026-09-09T10:00:00Z",
  })
  const get = vi.spyOn(api, "get")
    .mockResolvedValueOnce({ items: [round("a/b", "最新轮次")], next_before: "a/b" })
    .mockRejectedValueOnce(new Error("read failed"))
    .mockResolvedValueOnce({ items: [round("older", "更早轮次")] })
  const mounted = render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={sub} onOpenMission={vi.fn()} />
  </TooltipProvider></QueryClientProvider>)
  try {
    const more = await screen.findByRole("button", { name: "加载更早的处理记录" })
    expect(get).toHaveBeenCalledTimes(1)
    fireEvent.click(more)
    expect(await screen.findByRole("alert")).toHaveTextContent("更早的处理记录加载失败")
    expect(screen.getByText("最新轮次")).toBeVisible()
    fireEvent.click(more)
    expect(await screen.findByText("更早轮次")).toBeVisible()
    expect(screen.getAllByText("最新轮次")).toHaveLength(1)
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
    expect(screen.queryByText("加载更早的处理记录")).not.toBeInTheDocument()
    const head = "/api/inbox?subscription_id=paged&view=timeline&limit=80"
    expect(get.mock.calls.map(([url]) => url)).toEqual([head, head + "&before=a%2Fb", head + "&before=a%2Fb"])
  } finally {
    mounted.unmount()
    client.clear()
  }
})

it("drops local history pages and in-flight pages after subscription cleanup", async () => {
  let intersect!: IntersectionObserverCallback
  vi.stubGlobal("IntersectionObserver", class {
    constructor(callback: IntersectionObserverCallback) { intersect = callback }
    observe() {}
    disconnect() {}
  })
  Element.prototype.scrollTo = vi.fn()
  const subscription = { id: "synthetic", source: { type: "group", target: "synthetic-group" } } as Subscription
  const message = { id: "old", open_message_id: "old", sender: "合成联系人", content: "本地分页的合成正文", create_time: "2026-09-09T10:00:00Z" }
  let resolvePage!: (value: unknown) => void
  let page = 0
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.includes("before=")) {
      if (page++ === 0) return { messages: [message], has_more: true, next_before: "legacy-before", next_cursor: "page:synthetic-cursor" }
      expect(path).toContain("before=page%3Asynthetic-cursor")
      return new Promise((resolve) => { resolvePage = resolve })
    }
    if (path.includes("/messages")) return { messages: [], has_more: true }
    if (path.startsWith("/api/inbox")) return []
    throw new Error(`Unexpected GET ${path}`)
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const mounted = render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={subscription} onOpenMission={vi.fn()} />
  </TooltipProvider></QueryClientProvider>)
  const loadPage = () => intersect([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver)
  try {
    await waitFor(() => expect(intersect).toBeTypeOf("function"))
    expect(client.getQueryData(queryKeys.subscriptionMessages(subscription.id))).toBeDefined()
    act(loadPage)
    expect(await screen.findByText(message.content)).toBeVisible()
    act(loadPage)
    await waitFor(() => expect(resolvePage).toBeDefined())
    await act(async () => {
      client.setQueryData(queryKeys.subscriptionCleanupVersion(subscription.id), 1)
      await client.resetQueries({ queryKey: queryKeys.subscriptionMessages(subscription.id) })
    })
    await waitFor(() => expect(screen.queryByText(message.content)).not.toBeInTheDocument())
    await act(async () => resolvePage({ messages: [{ ...message, id: "late", content: "清理前的在途正文" }], has_more: false }))
    expect(screen.queryByText("清理前的在途正文")).not.toBeInTheDocument()
  } finally {
    mounted.unmount()
    client.clear()
  }
})

it("uses the first page cursor even if the top sentinel is visible on the first render", async () => {
  let triggered = false
  vi.stubGlobal("IntersectionObserver", class {
    constructor(private callback: IntersectionObserverCallback) {}
    observe() {
      if (triggered) return
      triggered = true
      this.callback([{ isIntersecting: true } as IntersectionObserverEntry], this as unknown as IntersectionObserver)
    }
    disconnect() {}
  })
  Element.prototype.scrollTo = vi.fn()
  const sub = { id: "preloaded", source: { type: "group", target: "group" } } as Subscription
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const latest = { id: "last", sender: "合成联系人", content: "同毫秒，后到", create_time: "2026-09-09T10:00:00Z" }
  client.setQueryData(queryKeys.subscriptionMessages(sub.id), {
    messages: [latest], next_cursor: "page:exact", next_before: latest.create_time, has_more: true,
  })
  const requests: string[] = []
  vi.spyOn(api, "get").mockImplementation(async path => {
    if (path.startsWith("/api/inbox")) return []
    if (!path.includes("before=")) throw new Error(path)
    requests.push(new URL(path, "http://localhost").searchParams.get("before")!)
    return { messages: [{ ...latest, id: "first", content: "同毫秒，先到" }], has_more: false }
  })
  const mounted = render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={sub} onOpenMission={vi.fn()} />
  </TooltipProvider></QueryClientProvider>)
  try {
    expect(await screen.findByText("同毫秒，先到")).toBeVisible()
    expect(requests).toEqual(["page:exact"])
  } finally {
    mounted.unmount()
    client.clear()
  }
})

it("refreshes the timeline after cursor expiry without falling back to an ambiguous timestamp", async () => {
  let intersect!: IntersectionObserverCallback
  vi.stubGlobal("IntersectionObserver", class {
    constructor(callback: IntersectionObserverCallback) { intersect = callback }
    observe() {}
    disconnect() {}
  })
  Element.prototype.scrollTo = vi.fn()
  const sub = { id: "cursor-test", source: { type: "group", target: "group" } } as Subscription
  const message = { id: "latest", sender: "合成联系人", content: "最新一页", create_time: "2026-09-09T10:00:00Z" }
  let reads = 0
  const cursors: string[] = []
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.startsWith("/api/inbox")) return []
    if (path.includes("before=")) {
      const cursor = new URL(path, "http://localhost").searchParams.get("before")!
      cursors.push(cursor)
      if (cursor === "page:old") throw new ApiError(409, "游标失效")
      return { messages: [{ ...message, id: "older", content: "上一页" }], has_more: false }
    }
    if (path.includes("/messages")) {
      return { messages: [message], has_more: true, next_cursor: ++reads === 1 ? "page:old" : "page:new" }
    }
    throw new Error(path)
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const mounted = render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={sub} onOpenMission={vi.fn()} />
  </TooltipProvider></QueryClientProvider>)
  const more = () => intersect([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver)
  try {
    expect(await screen.findByText(message.content)).toBeVisible()
    await waitFor(() => expect(intersect).toBeTypeOf("function"))
    act(more)
    await waitFor(() => expect(reads).toBe(2))
    await waitFor(() => expect(screen.getByText(/已刷新时间线/)).toBeVisible())
    act(more)
    expect(await screen.findByText("上一页")).toBeVisible()
    expect(cursors).toEqual(["page:old", "page:new"])
  } finally {
    mounted.unmount()
    client.clear()
  }
})

it("renders ongoing and final Agent output from SSE without reloading, including same-timestamp deltas", async () => {
  vi.stubGlobal("EventSource", FakeEventSource)
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  Element.prototype.scrollTo = vi.fn()
  const subscription = { id: "synthetic", source: { type: "group", target: "synthetic-group" } } as Subscription
  const at = "2026-09-09T10:00:00Z"
  let current = {
    id: "synthetic-round", subscription_id: subscription.id, status: "processing",
    created_at: at, updated_at: at, message: { id: "synthetic-message", content: "执行只读检查" },
    events: [{ at, role: "proxy", type: "text", content: "开始检查", done: false }],
  } as InboxItem
  const reads: (() => void)[] = []
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.startsWith("/api/subscriptions/synthetic/messages")) return { messages: [], has_more: false }
    if (path === "/api/inbox/blocked") return []
    if (path === "/api/inbox?subscription_id=synthetic&view=timeline&limit=80") {
      const snapshot = structuredClone(current)
      return new Promise((resolve) => { reads.push(() => resolve([snapshot])) })
    }
    throw new Error(`Unexpected GET ${path}`)
  })
  const post = vi.spyOn(api, "post")
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(["inbox", subscription.id], { pages: [{ items: [current] }], pageParams: [""] })
  const mounted = render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={subscription} onOpenMission={vi.fn()} />
  </TooltipProvider></QueryClientProvider>)
  try {
    const bubble = await screen.findByRole("article", { name: "Agent 处理气泡" })
    const scroller = screen.getByRole("list", { name: "对话时间线" }).closest(".overflow-y-auto")!
    Object.defineProperty(scroller, "scrollHeight", { configurable: true, get: () => 800 + bubble.textContent!.length * 10 })
    startEventStream(client)
    current = { ...current, events: [{ ...current.events![0], content: "第一步完成，继续核对结果" }] }
    act(() => FakeEventSource.latest.emit("agent_event", { type: "text" }))
    current = { ...current, events: [{ ...current.events![0], content: "第二步完成，正在准备最终结果" }] }
    act(() => {
      for (let i = 0; i < 20; i++) FakeEventSource.latest.emit("agent_event", { type: "text" })
    })
    expect(reads).toHaveLength(1)
    await act(async () => reads[0]())
    await waitFor(() => expect(bubble).toHaveTextContent("第一步完成，继续核对结果"))
    expect(scroller.scrollTop).toBe(scroller.scrollHeight)
    // Continuous text now schedules the trailing snapshot at the 1s boundary.
    await waitFor(() => expect(reads).toHaveLength(2), { timeout: 2_000 })
    await act(async () => reads[1]())
    await waitFor(() => expect(bubble).toHaveTextContent("第二步完成，正在准备最终结果"))

    current = { ...current, status: "ignored", events: [{ ...current.events![0], type: "result", content: "检查已完成，无需回复", done: true }] }
    act(() => FakeEventSource.latest.emit("inbox_updated", current))
    await waitFor(() => expect(reads).toHaveLength(3))
    await act(async () => reads[2]())
    await waitFor(() => expect(bubble).toHaveTextContent("检查已完成，无需回复"))
    expect(screen.getByRole("status", { name: "Agent 状态：无需回复" })).toBeVisible()
    expect(post).not.toHaveBeenCalled()
  } finally {
    mounted.unmount()
    client.clear()
  }
})
