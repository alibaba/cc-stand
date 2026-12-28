import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { InboxItem } from "@/types/api"
import { StandChatLog, useStandChatLog } from "./StandChatLog"
import type { Stand } from "./stands"

function Log({ stand, items, compact, sessionId }: { stand: Stand; items: InboxItem[]; compact?: boolean; sessionId?: string }) {
  const log = useStandChatLog(stand.id, items, sessionId)
  return <StandChatLog stand={stand} compact={compact} {...log} />
}

vi.mock("./RoundBubble", () => ({ RoundBubble: () => <div>处理记录</div> }))
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

it("只在目标轮显示本人补充，排队输入单独标明状态", () => {
  vi.spyOn(api, "get").mockResolvedValue({ surfaces: [] })
  const stand = { id: "review", name: "评审", path: "", parentId: "", description: "", ccCount: 0 }
  const source = {
    id: "source", created_at: new Date().toISOString(), status: "superseded", steered_to: "active",
    instructions: [{ content: "只看第二节", owner_authored: true }],
  } as InboxItem
  render(<QueryClientProvider client={new QueryClient()}><Log stand={stand} items={[
    { ...source, id: "active", status: "processing", steered_to: undefined },
    source,
    { ...source, id: "queued", status: "queued", steered_to: undefined, instructions: [{ content: "再看附录" }] },
  ]} /></QueryClientProvider>)
  expect(screen.getByText("只看第二节")).toHaveTextContent("我：只看第二节")
  expect(screen.getByText("再看附录")).toBeVisible()
  expect(screen.getByText("排队中")).toBeVisible()
  expect(screen.getAllByText("处理记录")).toHaveLength(1)
})

it("页面与浮窗复用当前会话的快照，旧会话界面不可操作", async () => {
  const stand = { id: "review", name: "评审", path: "", parentId: "", description: "", ccCount: 0 }
  const client = new QueryClient()
  const card = {
    item_id: "created", instance_id: "surface-a", chat_session: "current", version: 4, summary: "审核范围",
    messages: [{ version: "1.0", createSurface: { surfaceId: "pick", catalogId: "cc-stand", components: [
      { id: "root", component: "Button", child: "label", action: { event: { name: "review" } } },
      { id: "label", component: "Text", text: "只看本周" },
    ] } }],
  }
  const stale = { ...card, chat_session: "previous", instance_id: "surface-b", summary: "旧界面" }
  const get = vi.spyOn(api, "get").mockImplementation(async path =>
    path.startsWith("/api/ui/surfaces?") ? { surfaces: [card, stale] } : { enabled: true })
  const post = vi.spyOn(api, "post").mockResolvedValue({ accepted: true })
  const item = { id: "created", status: "processing", created_at: new Date().toISOString() } as InboxItem
  render(<QueryClientProvider client={client}>
    <Log stand={stand} items={[item]} sessionId="current" />
    <Log stand={stand} items={[item]} sessionId="current" compact />
  </QueryClientProvider>)
  const controls = await screen.findAllByRole("button", { name: "只看本周" })
  expect(controls).toHaveLength(2)
  expect(screen.queryByText("旧界面")).toBeNull()
  expect(get.mock.calls.filter(([path]) => path === "/api/ui/surfaces?stand_id=review")).toHaveLength(1)
  fireEvent.click(controls[1])
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/ui/action", expect.objectContaining({
    version: 4, instance_id: "surface-a", operation_id: expect.any(String), message: expect.objectContaining({
      action: expect.objectContaining({ name: "review", sourceComponentId: "root" }),
    }),
  })))
  get.mockResolvedValue({ surfaces: [] })
  await act(() => client.invalidateQueries({ queryKey: ["ui-surfaces"] }))
  await waitFor(() => expect(screen.queryByText("只看本周")).toBeNull())
})

it("同一轮次的两张卡独立更新，未载入的轮次与本人创建的卡在末尾展示", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] })
  const stand = { id: "host", name: "主持人", path: "", parentId: "", description: "", ccCount: 0 }
  const items = ["first", "second"].map(id => ({ id, status: "sent", created_at: new Date().toISOString() } as InboxItem))
  const card = (id: string, item_id: string, text: string, version = 1) => ({
    instance_id: id, item_id, chat_session: "session", version, summary: id,
    messages: [{ version: "1.0", createSurface: { surfaceId: id, catalogId: "cc-stand",
      components: [{ id: "root", component: "Text", text }] } }],
  })
  let progress = card("progress", "first", "整理中")
  vi.spyOn(api, "get").mockImplementation(async () => ({ surfaces: [
    card("plan", "first", "排期"), progress, card("direct", "", "本人创建"), card("old", "older", "更早的计划"),
  ] }))
  render(<QueryClientProvider client={new QueryClient()}>
    <Log stand={stand} items={items} sessionId="session" />
  </QueryClientProvider>)
  const plan = await screen.findByText("排期")
  const second = screen.getAllByText("处理记录")[1]
  expect(plan.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  for (const text of ["本人创建", "更早的计划"]) {
    expect(second.compareDocumentPosition(screen.getByText(text)) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  }
  progress = card("progress", "first", "已完成", 2)
  await act(() => vi.advanceTimersByTimeAsync(30_000))
  expect((await screen.findByText("已完成")).compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(screen.getByText("排期")).toBe(plan)
})

it("只把界面产生的指令转成操作摘要，区分本人和渲染器，隐藏表单原文", () => {
  vi.spyOn(api, "get").mockResolvedValue({ surfaces: [] })
  const stand = { id: "review", name: "评审", path: "", parentId: "", description: "", ccCount: 0 }
  const content = 'A2UI · owner · {"message":{"action":{"name":"选择时间","context":{"日期":"周五"}}},"data_model":{"private":"仅内部"}}'
  const item = { id: "choice", status: "processing", created_at: new Date().toISOString(),
    ui_instance_id: "demo", instructions: [{ content }] } as InboxItem
  render(<QueryClientProvider client={new QueryClient()}>
    <Log stand={stand} items={[item, { ...item, id: "width", ui_actor: "renderer", instructions: [
      { content: 'A2UI · renderer · {"message":{"rendererFunctionResponse":{"value":600}}}' },
    ] }, { ...item, id: "participant", ui_actor: "guest:seat1", instructions: [
      { content: 'A2UI · guest:seat1 · {"message":{"action":{"name":"confirm","context":{"note":"个人备注"}}}}' },
    ] }, { ...item, id: "manual", ui_instance_id: undefined, instructions: [{ content: "A2UI · owner · 示例原文" }] }]} />
  </QueryClientProvider>)
  expect(screen.getByText("界面")).toBeVisible()
  expect(screen.getByText("界面已返回结果")).toBeVisible()
  expect(screen.getByText("受邀参与者")).toBeVisible()
  expect(screen.getByText("已操作卡片")).toBeVisible()
  expect(screen.getByText("选择时间")).toHaveTextContent("我：选择时间")
  expect(screen.getByText("A2UI · owner · 示例原文")).toBeVisible()
  expect(screen.queryByText(/仅内部|个人备注|周五|seat1|confirm/)).toBeNull()
})

it("同一会话的对话页和浮窗只接一次渲染器调用，共用未提交的字段", async () => {
  const stand = { id: "review", name: "评审", path: "", parentId: "", description: "", ccCount: 0 }
  const snapshot = { instance_id: "same", item_id: "", version: 2, chat_session: "session", summary: "表单",
    messages: [
      { version: "1.0", createSurface: { surfaceId: "form", catalogId: "cc-stand",
        components: [{ id: "root", component: "TextField", label: "备注", value: { "@path": "/note" } }],
        dataModel: { note: "原始" } } },
      { version: "1.0", callRendererFunction: { functionCallId: "width",
        callFunction: { catalogId: "cc-stand", "@call": "viewportWidth", args: {} } } },
    ] }
  vi.spyOn(api, "get").mockImplementation(async path =>
    path.startsWith("/api/ui/surfaces?") ? { surfaces: [snapshot] } : { enabled: true })
  const post = vi.spyOn(api, "post").mockResolvedValue({ accepted: true })
  render(<QueryClientProvider client={new QueryClient()}>
    <Log stand={stand} items={[]} sessionId="session" />
    <Log stand={stand} items={[]} sessionId="session" compact />
  </QueryClientProvider>)
  const fields = await screen.findAllByLabelText("备注")
  fireEvent.change(fields[0], { target: { value: "待确认" } })
  expect(fields[1]).toHaveValue("待确认")
  await waitFor(() => expect(post).toHaveBeenCalledTimes(1))
})

it("不支持的卡片只呈现一次摘要，缺少子组件时不显示无文字按钮", async () => {
  const stand = { id: "review", name: "评审", path: "", parentId: "", description: "", ccCount: 0 }
  const card = (id: string, root: unknown) => ({
    instance_id: id, item_id: "", version: 1, summary: id,
    messages: [{ version: "1.0", createSurface: { surfaceId: id, catalogId: "cc-stand", components: [root] } }],
  })
  vi.spyOn(api, "get").mockResolvedValue({ surfaces: [
    card("查看进度", { id: "root", component: "Image", url: "https://example.org/" }),
    card("缺少标题", { id: "root", component: "Button", child: "missing", action: { event: { name: "continue" } } }),
    card("正常卡片", { id: "root", component: "Text", text: "正常内容" }),
  ] })
  render(<QueryClientProvider client={new QueryClient()}><Log stand={stand} items={[]} /></QueryClientProvider>)
  await screen.findByText("正常内容")
  expect(screen.queryByRole("button", { name: "" })).toBeNull()
  expect(screen.getByText("查看进度")).toBeVisible()
  expect(screen.getByText("缺少标题")).toBeVisible()
})
