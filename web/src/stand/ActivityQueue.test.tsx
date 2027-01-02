import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { InboxItem, InboxRow, Subscription } from "@/types/api"
import type { ActivityEntry } from "./activity"
import { ActivityQueue } from "./ActivityQueue"
import { DismissButton } from "./ReviewActions"
import { ConversationTools } from "./ConversationTools"
import { ReviewDetail } from "./ReviewDetail"
import { canDismiss, deliveryState, isConversationRound, needsReview, reviewState } from "./review"

vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn() }))
vi.mock("./api", () => ({ useStands: () => [] }))
vi.mock("./RoundBubble", () => ({ ProcessFold: () => null }))

const sub = { id: "a", name: "版本发布群", send_policy: "approval", source: { type: "group" } } as Subscription
const other = { ...sub, id: "b", name: "周蕾" }
const now = "2026-12-15T12:00:00Z"
function row(id: string, status: InboxRow["status"] = "draft", patch: Partial<InboxRow> = {}): InboxRow {
  return {
    id, revision: 1, status, subscription_id: "a", subscription: sub.name, message: { id: "m", sender: "周蕾", content: "原始消息" },
    created_at: now, updated_at: now, send_policy: "approval", preview: "摘要 " + id, ...patch,
  }
}
function entries(items: InboxRow[]): ActivityEntry[] {
  return items.map(item => ({
    id: "reply-" + item.id, kind: "reply", item, target: { inboxId: item.id }, standIds: [], title: item.preview!,
    subscriptionId: item.subscription_id, status: item.status === "draft" ? "pending" : "done", at: now,
  }))
}
function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const user = userEvent.setup()
  const post = vi.spyOn(api, "post").mockImplementation(async (_path, body) => {
    const ids = (body as { ids: string[] })?.ids ?? []
    return { dismissed: ids.length, retried: ids.length, results: ids.map(id => ({ id, ok: true })) }
  })
  return { client, user, post }
}
const mixed = [
  row("first"), row("other", "draft", { subscription_id: "b" }), row("failure", "failed", { plan_id: "plan1" }),
  row("unknown", "failed", { delivery_state: "uncertain", can_dismiss: false }),
  row("sending", "failed", { delivery_state: "sending" }), row("note", "pending_reply"), row("done", "ignored"),
]

afterEach(() => { cleanup(); vi.restoreAllMocks() })

describe("动态和对话的审核范围", () => {
  it("separates pending approvals, uncertain deliveries and failures, even with mixed attempts", () => {
    expect(mixed.filter(needsReview).map(item => item.id)).toEqual(["first", "other", "failure", "unknown"])
    expect(mixed.filter(canDismiss).map(item => item.id)).toEqual(["first", "other", "failure"])
    const uncertain = row("x", "failed", { action_attempts: [
      { status: "sending" }, { status: "failed", delivery_uncertain: true },
    ] as InboxItem["action_attempts"] })
    expect(deliveryState(uncertain)).toBe("uncertain")
    expect(canDismiss(uncertain)).toBe(false)
    expect(canDismiss(row("paused", "draft", { can_dismiss: false }))).toBe(false)
    expect(isConversationRound(row("own", "draft", { chat_session: "session" }))).toBe(false)
    expect(isConversationRound(row("internal", "failed", { internal_continuation: true }))).toBe(false)
  })

  it("keeps historical unknown attempts in the detail without re-opening an ignored round", async () => {
    const { client, post } = setup()
    const history = row("old", "ignored", { delivery_state: "uncertain", can_dismiss: false, plan_id: "old-plan" })
    expect(needsReview(history)).toBe(false)
    expect(reviewState(history)).toBe("done")
    vi.spyOn(api, "get").mockResolvedValue({
      ...history, delivery_state: undefined,
      action_plan: { plan_id: "old-plan", actions: [{ action_id: "a", type: "reply", content: "旧回复" }] },
      action_attempts: [{ action_id: "a", status: "unknown" }],
    })
    render(<QueryClientProvider client={client}><ReviewDetail name="历史对话" row={history} /></QueryClientProvider>)
    expect(await screen.findByText("已忽略")).toBeVisible()
    expect(screen.getAllByText("结果待核对").length).toBeGreaterThan(0)
    expect(screen.queryByRole("button", { name: /确认已执行|确认未执行后重试|批准发送|重试失败步骤/ })).toBeNull()
    expect(post).not.toHaveBeenCalled()
  })

  it("freezes exactly the filtered ids, retains arrivals and never posts a global dismiss", async () => {
    const { client, user, post } = setup()
    const view = (rows: InboxRow[]) => <QueryClientProvider client={client}><ActivityQueue entries={entries(rows)} subscriptions={[sub, other]} /></QueryClientProvider>
    const page = render(view(mixed))
    expect(screen.getByRole("button", { name: "全部忽略 3" })).toBeEnabled()
    expect(screen.queryByText(/一键已读|全部已读/)).toBeNull()
    const tabs = within(screen.getByRole("group", { name: "动态状态" }))
    expect(tabs.getByRole("button", { name: "待审核 2" })).toBeInTheDocument()
    expect(tabs.getByRole("button", { name: "待核对 1" })).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "筛选" }))
    await user.selectOptions(screen.getByLabelText("按对话筛选"), "a")
    await user.click(screen.getByRole("button", { name: "全部忽略 2" }))
    expect(screen.getByRole("dialog")).toHaveTextContent("1 条待审核草稿、1 条失败记录")
    expect(screen.getByRole("dialog")).toHaveTextContent("1 条待核对记录会保留")
    page.rerender(view([row("arrived"), ...mixed]))
    expect(post).not.toHaveBeenCalled()
    await user.click(screen.getByRole("button", { name: "确认忽略 2 条" }))
    expect(post).toHaveBeenCalledExactlyOnceWith("/api/inbox/batch-dismiss", { ids: ["first", "failure"] })
  })

  it("停住的事项排进需要你处理并写明停住了，全部忽略不带上它", async () => {
    const { client, user, post } = setup()
    const stopped: ActivityEntry = {
      id: "mission-quiet", kind: "mission", status: "pending", outcome: "停住了", title: "对齐字段口径", detail: "事项停住了：很久没有进展",
      at: now, subscriptionId: "a", standIds: [], target: { missionId: "quiet" },
    }
    render(<QueryClientProvider client={client}><ActivityQueue entries={[stopped, ...entries([row("first"), row("done", "ignored")])]} subscriptions={[sub, other]} /></QueryClientProvider>)
    expect(screen.getByRole("heading", { name: "需要你处理 2" })).toBeInTheDocument()
    const line = within(screen.getByRole("list", { name: "动态列表" })).getByText("对齐字段口径").closest("button")!
    expect(line).toHaveTextContent("停住了")
    const tabs = within(screen.getByRole("group", { name: "动态状态" }))
    expect(tabs.getByRole("button", { name: "待核对 1" })).toBeInTheDocument()
    expect(tabs.getByRole("button", { name: "失败 0" })).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "全部忽略 1" }))
    await user.click(screen.getByRole("button", { name: "确认忽略 1 条" }))
    expect(post).toHaveBeenCalledExactlyOnceWith("/api/inbox/batch-dismiss", { ids: ["first"] })
  })

  it("only selects eligible rows and offers retry for confirmed failed plans", async () => {
    const { client, user, post } = setup()
    render(<QueryClientProvider client={client}><ActivityQueue entries={entries(mixed)} subscriptions={[sub, other]} /></QueryClientProvider>)
    await user.click(screen.getByRole("button", { name: "多选" }))
    const boxes = within(screen.getByRole("list", { name: "动态列表" })).getAllByRole("checkbox") as HTMLInputElement[]
    expect(boxes.filter(box => !box.disabled)).toHaveLength(3)
    await user.click(screen.getByRole("checkbox", { name: "全选可忽略项" }))
    expect(screen.queryByRole("button", { name: "重试所选" })).toBeNull()
    await user.click(screen.getByRole("button", { name: "忽略所选 3" }))
    await user.click(screen.getByRole("button", { name: "取消" }))
    expect(post).not.toHaveBeenCalled()
    await user.click(screen.getByRole("checkbox", { name: "全选可忽略项" }))
    await user.click(boxes[2])
    await user.click(screen.getByRole("button", { name: "重试所选" }))
    expect(post).not.toHaveBeenCalled()
    await user.click(screen.getByRole("button", { name: "确认重试 1 条" }))
    expect(post).toHaveBeenCalledExactlyOnceWith("/api/inbox/batch-retry", { ids: ["failure"] })
  })

  it("deduplicates beyond the first rendered page and stops at the server batch limit", async () => {
    const { client, user, post } = setup()
    const items = Array.from({ length: 501 }, (_, i) => row(String(i)))
    render(<QueryClientProvider client={client}><DismissButton scope="测试" rows={[...items, items[0]]} /></QueryClientProvider>)
    await user.click(screen.getByRole("button", { name: "全部忽略 501" }))
    await user.click(screen.getByRole("button", { name: "确认忽略 501 条" }))
    await waitFor(() => expect(post).toHaveBeenCalledTimes(2))
    expect(post.mock.calls[0][1]).toEqual({ ids: items.slice(0, 500).map(item => item.id) })
    expect(post.mock.calls[1][1]).toEqual({ ids: ["500"] })
  })

  it("never approves a summary or a newer plan without reloading the activity", async () => {
    const { client, post } = setup()
    const preview = row("round", "draft", { plan_id: "old" })
    vi.spyOn(api, "get").mockResolvedValue({
      ...preview, action_plan: { plan_id: "new", actions: [{ type: "reply", content: "完整的新草稿", action_id: "a" }] },
    })
    render(<QueryClientProvider client={client}><ReviewDetail row={preview} name="测试" /></QueryClientProvider>)
    expect(screen.queryByRole("button", { name: "批准发送" })).toBeNull()
    expect(await screen.findByText("完整的新草稿")).toBeVisible()
    expect(screen.getByText(/这条动态已经变化/)).toBeVisible()
    expect(screen.queryByRole("button", { name: "批准发送" })).toBeNull()
    expect(post).not.toHaveBeenCalled()
  })

  it("scopes history sync, memory initialization and dismiss to this conversation", async () => {
    const { client, user, post } = setup()
    vi.spyOn(api, "get").mockResolvedValue([...mixed, row("private", "draft", { chat_session: "private" })])
    render(<QueryClientProvider client={client}><ConversationTools subscription={sub} /></QueryClientProvider>)
    await user.click(await screen.findByRole("button", { name: "全部忽略 2" }))
    await user.click(screen.getByRole("button", { name: "确认忽略 2 条" }))
    expect(post).toHaveBeenCalledExactlyOnceWith("/api/inbox/batch-dismiss", { ids: ["first", "failure"] })
    await user.click(screen.getByRole("button", { name: "拉取消息" }))
    expect(post).toHaveBeenLastCalledWith("/api/subscriptions/a/messages/sync")
    await user.click(screen.getByRole("button", { name: "初始化记忆" }))
    await user.selectOptions(screen.getByLabelText("记忆回溯范围"), "14")
    await user.click(screen.getByRole("button", { name: "开始初始化" }))
    expect(post).toHaveBeenLastCalledWith("/api/subscriptions/a/init-memory", { async: true, since: expect.any(String) })
    expect(post).toHaveBeenCalledTimes(3)
  })
})
