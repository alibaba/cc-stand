import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import { queryKeys } from "@/api/queries"
import { standKeys } from "@/api/stands"
import { TooltipProvider } from "@/components/ui/tooltip"
import { errorToast } from "@/lib/error-toast"
import type { InboxItem, Subscription } from "@/types/api"
import { Timeline } from "./timeline"

vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

const subscription = {
  id: "synthetic", name: "测试订阅", platform: "dingtalkdws",
  source: { type: "group", target: "synthetic-group" }, mode: "translate_private", send_policy: "approval",
} as Subscription
const content = "查看测试任务进度"
let client: QueryClient
let snapshots: Record<string, InboxItem[]>

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((ok, fail) => { resolve = ok; reject = fail })
  return { promise, resolve, reject }
}

function acceptedItem(): InboxItem {
  const at = new Date().toISOString()
  return {
    id: "accepted-round", revision: 1, subscription_id: subscription.id, subscription: subscription.name,
    status: "processing", created_at: at, updated_at: at, message: {}, console_origin: true,
    source: subscription.source, mode: subscription.mode, send_policy: subscription.send_policy,
    instructions: [{ at, content, owner_authored: true }],
  } as InboxItem
}

function view(sub = subscription) {
  return <QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={sub} onOpenMission={vi.fn()} />
  </TooltipProvider></QueryClientProvider>
}

async function send() {
  const input = screen.getByRole("textbox", { name: "交给 Stand 或直发" })
  fireEvent.change(input, { target: { value: content } })
  fireEvent.click(screen.getByRole("button", { name: "交给 Stand" }))
  await screen.findByRole("status", { name: "Agent 状态：准备中" })
  return input
}

beforeEach(() => {
  URL.createObjectURL = vi.fn(() => "blob:synthetic-image")
  URL.revokeObjectURL = vi.fn()
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} })
  Element.prototype.scrollTo = vi.fn()
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } } })
  snapshots = { synthetic: [], other: [] }
  for (const id of Object.keys(snapshots)) {
    client.setQueryData([...queryKeys.inbox, id], [])
    client.setQueryData(queryKeys.subscriptionMessages(id), { messages: [], has_more: false })
  }
  client.setQueryData(queryKeys.blockedInbox, [])
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.includes("/messages")) return { messages: [], has_more: false }
    if (path === "/api/inbox/blocked") return []
    const id = new URL(path, "http://test.local").searchParams.get("subscription_id")
    if (id && id in snapshots) return snapshots[id]
    throw new Error(`Unexpected GET ${path}`)
  })
})

afterEach(() => {
  cleanup()
  client.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it("uploads image-only input and hands preview over to the durable private instruction", async () => {
  const request = deferred<InboxItem>()
  const post = vi.spyOn(api, "post").mockReturnValue(request.promise)
  render(view())
  const file = new File(["synthetic-image"], "截图.png", { type: "image/png" })
  fireEvent.paste(screen.getByRole("textbox", { name: "交给 Stand 或直发" }), {
    clipboardData: { items: [{ kind: "file", getAsFile: () => file }] },
  })
  fireEvent.click(screen.getByRole("button", { name: "交给 Stand" }))
  await screen.findByRole("status", { name: "Agent 状态：准备中" })
  const form = post.mock.calls[0][1] as FormData
  expect(form).toBeInstanceOf(FormData)
  expect(form.get("content")).toBe("")
  expect(form.getAll("images")).toEqual([file])
  expect(within(screen.getByRole("article", { name: "交给 Stand 的消息" })).getByRole("img", { name: "截图.png" })).toBeVisible()
  const item = acceptedItem()
  item.instructions = [{ content: "", owner_authored: true, attachments: [{ kind: "image", type: "image/png", resource_id: "", local_path: "/synthetic/attachments/image.png", file_name: "截图.png" }] }]
  snapshots.synthetic = [item]
  await act(async () => request.resolve(item))
  await waitFor(() => expect(screen.queryByRole("status", { name: "Agent 状态：准备中" })).not.toBeInTheDocument())
  const article = screen.getByRole("article", { name: "交给 Stand 的消息" })
  expect(within(article).getByRole("img", { name: "截图.png" })).toHaveAttribute("src", expect.stringContaining("/api/attachments?path="))
  expect(screen.queryByRole("button", { name: "存为规则" })).not.toBeInTheDocument()
})

it("shows the input and Agent immediately, then accepts the round before the next snapshot or first output", async () => {
  const request = deferred<InboxItem>()
  vi.spyOn(api, "post").mockReturnValue(request.promise)
  render(view())
  const input = await send()
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
  expect(screen.getByRole("article", { name: "交给 Stand 的消息" })).toHaveTextContent(content)
  expect(screen.queryByRole("button", { name: "中断" })).not.toBeInTheDocument()

  // An older query is already in flight when the POST is accepted.
  const stale = deferred<InboxItem[]>()
  const refresh = deferred<InboxItem[]>()
  vi.mocked(api.get).mockImplementationOnce(() => stale.promise).mockImplementationOnce(() => refresh.promise)
  let oldRead!: Promise<void>
  act(() => { oldRead = client.refetchQueries({ queryKey: [...queryKeys.inbox, subscription.id], exact: true }) })
  const item = acceptedItem()
  await act(async () => request.resolve(item))
  await waitFor(() => expect(screen.queryByRole("status", { name: "Agent 状态：准备中" })).not.toBeInTheDocument())
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
  expect(screen.getByRole("article", { name: "Agent 处理气泡" })).toHaveTextContent("处理中")
  expect(input).toHaveValue("")

  await act(async () => { stale.resolve([]); await oldRead })
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
  const flow = screen.getByRole("list", { name: "对话时间线" })
  const articles = within(flow).getAllByRole("article")
  expect(articles[0]).toHaveAccessibleName("交给 Stand 的消息")
  expect(articles[1]).toHaveAccessibleName("Agent 处理气泡")

  await act(async () => refresh.resolve([{ ...item, events: [{ at: item.created_at, role: "proxy", type: "text", content: "正在核对进度", done: false }] }]))
  await screen.findByText("正在核对进度")
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
})

it("removes the sending bubble on failure and preserves the input for retry", async () => {
  const request = deferred<InboxItem>()
  const post = vi.spyOn(api, "post").mockReturnValue(request.promise)
  render(view())
  const input = await send()
  await act(async () => request.reject(new Error("服务暂不可用")))
  await waitFor(() => expect(screen.queryByRole("article", { name: "Agent 处理气泡" })).not.toBeInTheDocument())
  expect(input).toHaveValue(content)
  expect(errorToast).toHaveBeenCalledWith("发起失败：服务暂不可用")
  const item = acceptedItem()
  snapshots.synthetic = [item]
  post.mockResolvedValue(item)
  fireEvent.click(screen.getByRole("button", { name: "交给 Stand" }))
  await waitFor(() => expect(input).toHaveValue(""))
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
})

it("ignores repeated Enter and direct-send shortcuts while the request is pending", async () => {
  const request = deferred<InboxItem>()
  const post = vi.spyOn(api, "post").mockReturnValue(request.promise)
  render(view())
  const input = await send()
  fireEvent.keyDown(input, { key: "Enter" })
  fireEvent.keyDown(input, { key: "Enter" })
  fireEvent.keyDown(input, { key: "Enter", metaKey: true })
  expect(post).toHaveBeenCalledTimes(1)
  expect(input).toHaveValue(content)
  expect(screen.queryByText(/即将直发/)).not.toBeInTheDocument()
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
})

it("keeps a pending send in its subscription and does not clear input in another subscription", async () => {
  const request = deferred<InboxItem>()
  vi.spyOn(api, "post").mockReturnValue(request.promise)
  const mounted = render(view())
  await send()
  mounted.rerender(view({ ...subscription, id: "other" }))
  expect(screen.queryByRole("article", { name: "Agent 处理气泡" })).not.toBeInTheDocument()
  const otherInput = screen.getByRole("textbox", { name: "交给 Stand 或直发" })
  fireEvent.change(otherInput, { target: { value: "另一个订阅的草稿" } })
  const item = acceptedItem()
  snapshots.synthetic = [item]
  await act(async () => request.resolve(item))
  await waitFor(() => expect(client.getQueryData<InboxItem[]>([...queryKeys.inbox, subscription.id])).toHaveLength(1))
  expect(otherInput).toHaveValue("另一个订阅的草稿")
  expect(screen.queryByRole("article", { name: "Agent 处理气泡" })).not.toBeInTheDocument()
  mounted.rerender(view())
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
})

it("does not recreate an evicted timeline when a submission returns after navigation", async () => {
  const request = deferred<InboxItem>()
  vi.spyOn(api, "post").mockReturnValue(request.promise)
  const mounted = render(view())
  await send()
  mounted.rerender(view({ ...subscription, id: "other" }))
  const key = [...queryKeys.inbox, subscription.id]
  client.removeQueries({ queryKey: key, exact: true })
  const item = acceptedItem()
  snapshots.synthetic = [item]
  await act(async () => request.resolve(item))
  await waitFor(() => expect(client.isMutating()).toBe(0))
  expect(client.getQueryState(key)).toBeUndefined()
  expect(screen.queryByText(content)).not.toBeInTheDocument()
  mounted.rerender(view())
  expect(await screen.findByRole("article", { name: "交给 Stand 的消息" })).toHaveTextContent(content)
  expect(client.getQueryCache().find({ queryKey: key })?.gcTime).toBe(15_000)
})

it("does not duplicate a round delivered by a snapshot before the POST returns, or regress its result", async () => {
  const request = deferred<InboxItem>()
  vi.spyOn(api, "post").mockReturnValue(request.promise)
  const accepted = acceptedItem()
  const finished: InboxItem = { ...accepted, revision: 2, status: "pending_reply", events: [{ at: accepted.created_at, role: "proxy", type: "result", content: "进度已核对", done: true }] }
  render(view())
  await send()
  snapshots.synthetic = [finished]
  await act(async () => { client.setQueryData([...queryKeys.inbox, subscription.id], [finished]) })
  await screen.findByRole("article", { name: "Agent 对你说" })
  expect(screen.queryByRole("status", { name: "Agent 状态：准备中" })).not.toBeInTheDocument()
  expect(screen.getAllByRole("article", { name: "交给 Stand 的消息" })).toHaveLength(1)
  await act(async () => request.resolve(accepted))
  expect(screen.getAllByRole("article", { name: "Agent 对你说" })).toHaveLength(1)
  expect(screen.getByRole("article", { name: "Agent 对你说" })).toHaveTextContent("进度已核对")
})

it("does not mistake an older identical instruction for the new send", async () => {
  const previous = { ...acceptedItem(), id: "previous", status: "ignored" as const }
  client.setQueryData([...queryKeys.inbox, subscription.id], [previous])
  vi.spyOn(api, "post").mockReturnValue(deferred<InboxItem>().promise)
  render(view())
  await send()
  expect(screen.getAllByRole("article", { name: "交给 Stand 的消息" })).toHaveLength(2)
  expect(screen.getByRole("status", { name: "Agent 状态：准备中" })).toBeVisible()
})

it("keeps a console failure visible even when no Agent events were emitted", async () => {
  const item = { ...acceptedItem(), status: "failed" as const, error: "Agent 启动失败" }
  client.setQueryData([...queryKeys.inbox, subscription.id], [item])
  render(view())
  expect(screen.getByRole("article", { name: "Agent 处理气泡" })).toHaveTextContent("Agent 启动失败")
  expect(screen.getByRole("status", { name: "Agent 状态：失败" })).toBeVisible()
})

it("自动引导快照先于提交回执时只展示一次输入，不出现调整方向按钮", async () => {
  const active = { ...acceptedItem(), id: "active", instructions: [] }
  snapshots.synthetic = [active]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  const submit = deferred<InboxItem>()
  vi.spyOn(api, "post").mockReturnValue(submit.promise)
  render(view())
  const input = screen.getByRole("textbox", { name: "交给 Stand 或直发" })
  fireEvent.change(input, { target: { value: content } })
  fireEvent.keyDown(input, { key: "Enter" })
  await screen.findByText("正在加入队列…")
  const source = { ...acceptedItem(), status: "superseded" as const, steered_to: active.id }
  snapshots.synthetic = [{ ...active, revision: 2, instructions: source.instructions }, source]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  await screen.findByRole("article", { name: "交给 Stand 的消息" })
  expect(screen.queryByRole("region", { name: "待处理消息" })).toBeNull()
  await act(async () => submit.resolve(source))
  expect(screen.queryByRole("button", { name: "调整方向" })).toBeNull()
  expect(screen.getAllByText(content)).toHaveLength(1)
})

it("queues a busy console submission without a second running bubble, then explicitly guides exactly once", async () => {
  const active = { ...acceptedItem(), id: "active", instructions: [{ at: new Date().toISOString(), content: "正在处理的合成任务", owner_authored: true }] }
  snapshots.synthetic = [active]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  const submit = deferred<InboxItem>()
  const guide = deferred<{ status: string }>()
  const post = vi.spyOn(api, "post").mockImplementation((path) => path.endsWith("/steer") ? guide.promise : submit.promise)
  render(view())
  const input = screen.getByRole("textbox", { name: "交给 Stand 或直发" })
  fireEvent.change(input, { target: { value: content } })
  fireEvent.keyDown(input, { key: "Enter" })
  await screen.findByText("正在加入队列…")
  expect(post).toHaveBeenCalledWith("/api/subscriptions/synthetic/agent", { content })
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
  const queued = { ...acceptedItem(), status: "queued" as const }
  snapshots.synthetic = [active, queued]
  await act(async () => submit.resolve(queued))
  const button = await screen.findByRole("button", { name: "调整方向" })
  const message = screen.getByRole("region", { name: "待处理消息" })
  expect(message).toHaveTextContent("排队中")
  expect(message).toHaveTextContent(content)
  expect(screen.getByRole("list", { name: "对话时间线" })).not.toContainElement(message)
  expect(message.compareDocumentPosition(input) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(screen.getAllByRole("article", { name: "交给 Stand 的消息" })).toHaveLength(1)
  expect(message.querySelector(".animate-spin")).toBeNull()
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
  fireEvent.click(button)
  await waitFor(() => expect(button).toBeDisabled())
  fireEvent.click(button)
  expect(post).toHaveBeenCalledTimes(2)
  expect(post).toHaveBeenLastCalledWith("/api/inbox/accepted-round/steer", { target_id: "active" })
  snapshots.synthetic = [
    { ...active, revision: 2, instructions: [...active.instructions!, ...queued.instructions!] },
    { ...queued, revision: 2, status: "superseded", steered_to: active.id },
  ]
  await act(async () => guide.resolve({ status: "ok" }))
  await waitFor(() => expect(screen.queryByRole("button", { name: "调整方向" })).not.toBeInTheDocument())
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
  expect(screen.getAllByRole("article", { name: "交给 Stand 的消息" }).filter((node) => node.textContent?.includes(content))).toHaveLength(1)
})

it.each([false, true])("引导点名 CC 的活跃任务，忽略之后启动的其他 Stand，叠加 CC %s", async stacked => {
  const rule = { id: "cc-dev", stand_id: "dev", active_task: { id: "run-1", summary: "核对文档" }, takeover: !stacked }
  const filter = { source_ref: subscription.id }
  client.setQueryData(standKeys.ccList(filter), { cc: [rule] })
  client.setQueryData(standKeys.stands, { stands: [] })
  const running = { ...acceptedItem(), id: "run-1", cc_id: "cc-dev", stand_id: "dev", cc_stacked: stacked, console_origin: false }
  const newer = { ...running, id: "run-2", cc_id: "cc-b", stand_id: "other", cc_stacked: !stacked, created_at: "2040-01-02T12:00:00Z" }
  const queued = { ...acceptedItem(), id: "queued", status: "queued" as const, cc_id: rule.id, stand_id: "dev", cc_stacked: stacked, console_target_task_id: "run-1" }
  snapshots.synthetic = [newer, running, queued]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  const post = vi.spyOn(api, "post").mockResolvedValue({ status: "ok" })
  render(<QueryClientProvider client={client}><TooltipProvider>
    <Timeline subscription={subscription} onOpenMission={vi.fn()} bubbleIdentity={item => ({ signature: null, name: item.stand_id })} />
  </TooltipProvider></QueryClientProvider>)
  const queue = screen.getByRole("region", { name: "待处理消息" })
  expect(queue).toHaveTextContent("@dev")
  fireEvent.click(within(queue).getByRole("button", { name: "调整方向" }))
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/inbox/queued/steer", { target_id: "run-1" }))
  act(() => client.setQueryData(standKeys.ccList(filter), { cc: [{ ...rule, active_task: { id: "replacement" } }] }))
  await waitFor(() => expect(screen.queryByRole("button", { name: "调整方向" })).not.toBeInTheDocument())
})

it("空闲的对话 Stand 不显示其他 CC 的调整按钮", () => {
  const running = { ...acceptedItem(), id: "dev", cc_id: "cc-dev", stand_id: "dev", cc_stacked: true }
  const queued = { ...acceptedItem(), status: "queued" as const }
  client.setQueryData([...queryKeys.inbox, subscription.id], [running, queued])
  render(view())
  expect(screen.queryByRole("button", { name: "调整方向" })).not.toBeInTheDocument()
  expect(screen.queryByRole("region", { name: "待处理消息" })).not.toBeInTheDocument()
})

it("keeps the queued input when guiding loses a race with a changed target", async () => {
  const active = { ...acceptedItem(), id: "active", instructions: [] }
  const queued = { ...acceptedItem(), status: "queued" as const }
  snapshots.synthetic = [active, queued]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  vi.spyOn(api, "post").mockRejectedValue(new Error("消息或当前轮次状态已变化，请刷新后重试"))
  render(view())
  fireEvent.click(screen.getByRole("button", { name: "调整方向" }))
  await waitFor(() => expect(errorToast).toHaveBeenCalledWith("干预失败：消息或当前轮次状态已变化，请刷新后重试"))
  expect(screen.getByRole("region", { name: "待处理消息" })).toHaveTextContent(content)
  expect(screen.getByRole("button", { name: "调整方向" })).toBeEnabled()
})

it("shows preparation rather than a queue when an accepted console input is idle", async () => {
  const queued = { ...acceptedItem(), status: "queued" as const }
  snapshots.synthetic = [queued]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  render(view())
  expect(screen.getByRole("status", { name: "Agent 状态：准备中" })).toBeInTheDocument()
  expect(screen.queryByRole("region", { name: "待处理消息" })).not.toBeInTheDocument()
  expect(screen.queryByRole("button", { name: "调整方向" })).not.toBeInTheDocument()
  snapshots.synthetic = [{ ...queued, status: "processing" }]
  await act(async () => client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic))
  await screen.findByRole("article", { name: "Agent 处理气泡" })
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
  expect(screen.queryByRole("region", { name: "待处理消息" })).not.toBeInTheDocument()
})


it("keeps identical queued messages distinct and only intervenes with the selected message", async () => {
  const active = { ...acceptedItem(), id: "active", instructions: [] }
  const first = { ...acceptedItem(), id: "first", status: "queued" as const, created_at: "2026-09-23T01:00:00Z" }
  const second = { ...first, id: "second", created_at: "2026-09-23T01:00:01Z" }
  snapshots.synthetic = [second, active, first]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  const post = vi.spyOn(api, "post").mockImplementation(async () => {
    snapshots.synthetic = [first, { ...active, instructions: second.instructions }, { ...second, status: "superseded", steered_to: active.id }]
    return { status: "ok" }
  })
  render(view())
  const queue = screen.getByRole("list", { name: "排队消息" })
  const messages = within(queue).getAllByRole("listitem")
  expect(messages).toHaveLength(2)
  expect(messages.map((message) => message.dataset.inboxId)).toEqual(["first", "second"])
  fireEvent.click(within(messages[1]).getByRole("button", { name: "调整方向" }))
  await waitFor(() => expect(within(queue).getAllByRole("listitem")).toHaveLength(1))
  expect(post).toHaveBeenCalledWith("/api/inbox/second/steer", { target_id: "active" })
  expect(within(queue).getByRole("listitem")).toHaveAttribute("data-inbox-id", "first")
  expect(screen.getByRole("article", { name: "交给 Stand 的消息" })).toHaveTextContent(content)
})

it("hands a pending queue message over to an early snapshot without duplication and isolates subscriptions", async () => {
  const active = { ...acceptedItem(), id: "active", instructions: [] }
  snapshots.synthetic = [active]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  const submit = deferred<InboxItem>()
  vi.spyOn(api, "post").mockReturnValue(submit.promise)
  const mounted = render(view())
  const input = screen.getByRole("textbox", { name: "交给 Stand 或直发" })
  fireEvent.change(input, { target: { value: content } })
  fireEvent.keyDown(input, { key: "Enter" })
  await screen.findByText("正在加入队列…")
  expect(screen.queryByRole("button", { name: "调整方向" })).not.toBeInTheDocument()
  const queued = { ...acceptedItem(), status: "queued" as const }
  snapshots.synthetic = [active, queued]
  await act(async () => client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic))
  await screen.findByRole("button", { name: "调整方向" })
  expect(within(screen.getByRole("list", { name: "排队消息" })).getAllByRole("listitem")).toHaveLength(1)
  expect(screen.queryByText("正在加入队列…")).not.toBeInTheDocument()
  mounted.rerender(view({ ...subscription, id: "other" }))
  expect(screen.queryByRole("region", { name: "待处理消息" })).not.toBeInTheDocument()
  await act(async () => submit.resolve(queued))
  mounted.rerender(view())
  expect(within(screen.getByRole("list", { name: "排队消息" })).getAllByRole("listitem")).toHaveLength(1)
})

it("removes a failed pending queue message and preserves text for retry", async () => {
  const active = { ...acceptedItem(), id: "active", instructions: [] }
  snapshots.synthetic = [active]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  const submit = deferred<InboxItem>()
  vi.spyOn(api, "post").mockReturnValue(submit.promise)
  render(view())
  const input = screen.getByRole("textbox", { name: "交给 Stand 或直发" })
  fireEvent.change(input, { target: { value: content } })
  fireEvent.keyDown(input, { key: "Enter" })
  await screen.findByText("正在加入队列…")
  await act(async () => submit.reject(new Error("服务暂不可用")))
  await waitFor(() => expect(screen.queryByRole("region", { name: "待处理消息" })).not.toBeInTheDocument())
  expect(input).toHaveValue(content)
  expect(screen.getAllByRole("article", { name: "Agent 处理气泡" })).toHaveLength(1)
})


it("allows a queued message to expand inline without starting or steering a turn", () => {
  const queued = { ...acceptedItem(), status: "queued" as const }
  const active = { ...acceptedItem(), id: "active", instructions: [] }
  client.setQueryData([...queryKeys.inbox, subscription.id], [active, queued])
  const post = vi.spyOn(api, "post")
  render(view())
  const message = within(screen.getByRole("list", { name: "排队消息" })).getByRole("button", { name: content })
  expect(message).toHaveAttribute("aria-expanded", "false")
  fireEvent.click(message)
  expect(message).toHaveAttribute("aria-expanded", "true")
  expect(post).not.toHaveBeenCalled()
  fireEvent.click(message)
  expect(message).toHaveAttribute("aria-expanded", "false")
})

it("queues only verified owner IM commands while busy and shows their preparation when idle", async () => {
  const active = { ...acceptedItem(), id: "active", instructions: [] }
  const command: InboxItem = { ...acceptedItem(), id: "command", console_origin: false, status: "queued",
    instructions: [], owner_command: { message_id: "im-command", content: "先核对第二部分" },
    message: { id: "proactive-command", open_message_id: "", content: "来源：钉钉会话内命令\n\n先核对第二部分" },
  }
  const ordinary: InboxItem = { ...command, id: "ordinary", owner_command: undefined,
    message: { id: "ordinary-message", open_message_id: "ordinary-message", content: "/cc-stand 其他人发的文本", sender: "合成联系人" },
  }
  const scheduled: InboxItem = { ...command, id: "scheduled", owner_command: undefined,
    message: { id: "proactive-scheduled", open_message_id: "", content: "定时任务" },
  }
  snapshots.synthetic = [active, command, ordinary, scheduled]
  client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic)
  const post = vi.spyOn(api, "post").mockResolvedValue({ status: "ok" })
  render(view())
  const queue = screen.getByRole("list", { name: "排队消息" })
  expect(within(queue).getAllByRole("listitem")).toHaveLength(1)
  expect(queue).toHaveTextContent("先核对第二部分")
  expect(queue).not.toHaveTextContent("来源：")
  expect(queue).not.toHaveTextContent("其他人发的文本")
  expect(queue).not.toHaveTextContent("定时任务")
  expect(within(screen.getByRole("list", { name: "对话时间线" })).queryByText("先核对第二部分", { exact: true })).not.toBeInTheDocument()
  fireEvent.click(within(queue).getByRole("button", { name: "调整方向" }))
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/inbox/command/steer", { target_id: "active" }))
  snapshots.synthetic = [command]
  await act(async () => client.setQueryData([...queryKeys.inbox, subscription.id], snapshots.synthetic))
  await waitFor(() => expect(screen.queryByRole("region", { name: "待处理消息" })).not.toBeInTheDocument())
  expect(screen.getByRole("status", { name: "Agent 状态：准备中" })).toBeVisible()
})
