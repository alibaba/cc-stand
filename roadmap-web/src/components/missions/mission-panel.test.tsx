import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { InboxItem, MissionRecord } from "@/types/api"
import { MissionDetail, MissionPanel } from "./mission-panel"
import { MissionContextBar } from "./mission-context-bar"
import { InternalMessageCard } from "@/components/timeline/internal-message-card"

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, params, search, className }: { children: ReactNode; params: { subscriptionId: string }; search: { mission: string }; className: string }) =>
    <a className={className} href={`/subscriptions/${params.subscriptionId}?mission=${search.mission}`}>{children}</a>,
}))

const record: MissionRecord = {
  id: "mission-a", origin_subscription_id: "a", participants: ["a", "b", "c", "d"],
  goal: "协调发布准备", context: "确认资源、排期和监控。", progress: "资源与排期已确认，等待监控反馈。",
  created_at: "2026-09-08T10:00:00Z", updated_at: "2026-09-08T10:05:00Z",
}
const names = ["分析订阅", "资源订阅", "排期订阅", "监控订阅"]
const subscriptions = record.participants.map((id, i) => ({ id, name: names[i] }))

function renderWithQuery(children: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } } })
  return { client, ...render(<QueryClientProvider client={client}>{children}</QueryClientProvider>) }
}

beforeEach(() => {
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/subscriptions") return subscriptions
    if (path.startsWith("/api/missions?")) return { records: [record] }
    if (path.startsWith("/api/missions/mission-a?")) return {
      record,
      messages: [{ id: "message-bd", from: "b", to: "d", content: "请补充监控情况。", created_at: record.updated_at, status: "ignored" }],
    }
    throw new Error(`Unexpected GET ${path}`)
  })
})
afterEach(() => { cleanup(); vi.restoreAllMocks() })

describe("Mission conversation context", () => {
  it("shows the selected record in the context bar and opens the side panel", () => {
    const onOpen = vi.fn(), onList = vi.fn()
    render(<MissionContextBar record={record} count={2} onOpen={onOpen} onList={onList} />)
    expect(screen.getByText(record.progress!)).toBeVisible()
    fireEvent.click(screen.getByRole("button", { name: `查看事项：${record.goal}` }))
    expect(onOpen).toHaveBeenCalledWith(record.id)
    fireEvent.click(screen.getByRole("button", { name: "切换关联事项" }))
    expect(onList).toHaveBeenCalledOnce()
    expect(api.get).not.toHaveBeenCalled()
  })

  it("hides empty context and lets the user choose among multiple records", () => {
    const props = { count: 0, onOpen: vi.fn(), onList: vi.fn() }
    const view = render(<MissionContextBar {...props} />)
    expect(screen.queryByLabelText("对话事项上下文")).not.toBeInTheDocument()
    view.rerender(<MissionContextBar {...props} loading />)
    expect(screen.queryByLabelText("对话事项上下文")).not.toBeInTheDocument()
    view.rerender(<MissionContextBar {...props} count={3} />)
    expect(screen.getByText("选择要查看的事项")).toBeVisible()
    view.rerender(<MissionContextBar {...props} record={{ ...record, archived_at: record.updated_at }} />)
    expect(screen.getByRole("button", { name: `查看事项：${record.goal}` })).toBeVisible()
    view.rerender(<MissionContextBar {...props} error />)
    expect(screen.getByText("事项加载失败，点击重试")).toBeVisible()
  })

  it("scopes the side list, supports archived lookup and selects without nested details", async () => {
    const select = vi.fn()
    renderWithQuery(<MissionPanel subscriptionId="b" view={{ kind: "list" }} onSelect={select} onList={vi.fn()} onClose={vi.fn()} />)
    fireEvent.change(screen.getByLabelText("事项范围"), { target: { value: "received" } })
    fireEvent.click(screen.getByLabelText("包含已归档"))
    fireEvent.click(await screen.findByRole("button", { name: `选择事项：${record.goal}` }))
    expect(select).toHaveBeenCalledWith(record.id)
    expect(api.get).toHaveBeenCalledWith("/api/missions?subscription_id=b&scope=received&include_archived=true&offset=0&limit=20")
    expect(screen.queryByText("请补充监控情况。")).not.toBeInTheDocument()
  })

  it("keeps the same Mission when following participant links", async () => {
    renderWithQuery(<MissionDetail id={record.id} subscriptionId="a" />)
    expect(await screen.findByText("请补充监控情况。")).toBeVisible()
    expect(screen.getByText("资源订阅 → 监控订阅")).toBeVisible()
    expect(screen.getByRole("link", { name: "监控订阅" })).toHaveAttribute("href", "/subscriptions/d?mission=mission-a")
    expect(screen.queryByText(/运行中|已确认 2 \/ 3|执行成功/)).not.toBeInTheDocument()
  })

  it("updates and archives the record without manipulating Inbox", async () => {
    const post = vi.spyOn(api, "post").mockResolvedValue(record)
    renderWithQuery(<MissionDetail id={record.id} subscriptionId="b" />)
    fireEvent.click(await screen.findByRole("button", { name: "编辑进展" }))
    fireEvent.change(screen.getByLabelText("进展摘要"), { target: { value: "停止推进，保留已有结论。" } })
    fireEvent.click(screen.getByRole("button", { name: "保存" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/missions/mission-a/update", { progress: "停止推进，保留已有结论。" }))
    await waitFor(() => expect(screen.queryByLabelText("进展摘要")).not.toBeInTheDocument())
    fireEvent.click(screen.getByRole("button", { name: "归档事项" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/missions/mission-a/archive", {}))
    expect(post).toHaveBeenCalledTimes(2)
  })

  it("does not show a selected record as context for an unrelated subscription", async () => {
    renderWithQuery(<MissionDetail id={record.id} subscriptionId="unrelated" />)
    expect(await screen.findByText(/此事项未关联当前订阅/)).toBeVisible()
    expect(screen.queryByText(record.goal)).not.toBeInTheDocument()
  })

  it("keeps the source and Mission action outside the received message bubble", async () => {
    const item = {
      id: "inbox-b", status: "processing",
      subscription_message: { id: "message-ab", from: "a", to: "b", content: "请确认资源。", mission_id: record.id, created_at: record.created_at },
    } as InboxItem
    const open = vi.fn()
    renderWithQuery(<InternalMessageCard item={item} onOpenMission={open} />)
    const source = await screen.findByText("分析订阅")
    expect(source).toBeVisible()
    expect(screen.getByText("内部消息")).toBeVisible()
    const body = screen.getByText("请确认资源。")
    expect(body).toBeVisible()
    expect(body.parentElement).not.toContainElement(source)
    expect(body.parentElement).not.toContainElement(screen.getByRole("button", { name: "查看关联事项" }))
    fireEvent.click(screen.getByRole("button", { name: "查看关联事项" }))
    expect(open).toHaveBeenCalledWith(record.id)
    expect(api.get).not.toHaveBeenCalledWith(expect.stringContaining("/api/missions/"))
  })
})
