import type { ComponentProps } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { CCRule, StandInfo } from "@/api/stands"
import type { InboxItem, Subscription } from "@/types/api"
import { formatTime } from "@/lib/time"
import { useAppStore } from "@/stores/app-store"
import { useAllActivity, type ActivityEntry } from "./activity"
import { ActivityList, ConversationActivity } from "./ConversationActivity"

const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", cc_count: 1 },
  // sub-a 自己的、还没起名的 Stand：界面上叫「路过的 Stand」（按对话 id 固定挑的）
  { id: "own-a", name: "conv-sub-a", path: "conversations/sub-a", parent_id: "root", conversation_id: "sub-a", placeholder: true, cc_count: 1 },
]
const ownName = "路过的 Stand"
// Stand 头像是 40×40 的画布；没起名的是虚线轮廓
const standAvatars = (row: HTMLElement) => Array.from(row.querySelectorAll('svg[viewBox="0 0 40 40"]'), avatar => avatar.querySelector("g[stroke-dasharray]") ? "dashed" : "solid")
const at = "2026-12-16T08:00:00Z"

function reply(id: string, patch: Partial<ActivityEntry> = {}): ActivityEntry {
  return { id: `reply-${id}`, kind: "reply", status: "done", title: `回复 ${id}`, at: "2026-12-16T08:00:00Z", subscriptionId: "sub-a", standIds: [], target: { inboxId: id }, ...patch }
}
function mission(id: string, patch: Partial<ActivityEntry> = {}): ActivityEntry {
  return { id: `mission-${id}`, kind: "mission", status: "active", title: `事项 ${id}`, at: "2026-12-16T07:00:00Z", subscriptionId: "sub-a", standIds: [], target: { missionId: id }, ...patch }
}

function draftCard(id: string) {
  const item = {
    id, revision: 1, status: "draft", subscription: "产品群", subscription_id: "sub-a", updated_at: at,
    message: { id: "trigger", content: "什么时候能有结论？" },
    action_plan: { plan_id: "plan-9", actions: [{ action_id: "a", type: "reply", content: "周五前给结论" }] },
  } as InboxItem
  vi.spyOn(api, "get").mockImplementation(async path => path === "/api/stands" ? { stands } : item)
  return reply(id, { item, status: "pending", planId: "plan-9", title: "摘要" })
}

function mount(props: Partial<ComponentProps<typeof ActivityList>> & { entries: ActivityEntry[] }) {
  const onOpenReply = vi.fn()
  const onOpenMission = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><ActivityList onOpenReply={onOpenReply} onOpenMission={onOpenMission} {...props} /></QueryClientProvider>)
  return { onOpenReply, onOpenMission }
}

beforeEach(() => {
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/stands") return { stands }
    throw new Error(`Unexpected GET ${path}`)
  })
})
afterEach(() => { cleanup(); vi.restoreAllMocks() })

describe("ActivityList", () => {
  it("shows an independent Stand handoff and cancels only the selected scheduled wake", async () => {
    const user = userEvent.setup()
    const cancel = vi.spyOn(api, "post").mockResolvedValue({ status: "cancelled" })
    const continuation = {
      id: "r1", kind: "wake", status: "scheduled", from_scope: "sub-a", to_scope: "sub-a", from_cc: "origin", to_cc: "origin",
      from_stand: "own-a", to_stand: "own-a", updated_at: at, not_before_ms: Date.parse(at) + 600_000,
    } as const
    mount({ entries: [
      mission("release"),
      { ...reply("r1"), kind: "continuation", title: "检查构建", status: "active", standIds: ["own-a"], target: { continuation } },
      { ...reply("r2"), kind: "continuation", title: "请求复核", standIds: ["own-a", "review"], target: {
        continuation: { ...continuation, id: "r2", kind: "delegate", status: "done", returned: true, to_stand: "review", to_scope: "standchat_review" },
      } },
    ] })
    await user.click(screen.getByRole("button", { name: "接力" }))
    expect(screen.queryByText("事项 release")).not.toBeInTheDocument()
    expect(await screen.findByText("已回传")).toBeInTheDocument()
    await waitFor(() => expect(screen.getByText(/→ 评审助手/)).toBeInTheDocument())
    expect(screen.queryByRole("button", { name: "发送" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "取消唤醒" }))
    expect(cancel).not.toHaveBeenCalled()
    await user.click(screen.getByRole("button", { name: "确认取消" }))
    await waitFor(() => expect(cancel).toHaveBeenCalledWith("/api/continuations/r1/cancel", {}))
  })

  it("groups what is waiting for the user under 待你处理 and the rest under 最近", () => {
    mount({ entries: [reply("p1", { status: "pending" }), reply("p2", { status: "pending" }), reply("done"), reply("failed", { status: "failed" }), mission("m1")] })

    const pending = screen.getByRole("region", { name: "待你处理" })
    expect(within(pending).getByRole("heading", { name: "待你处理 · 2" })).toBeInTheDocument()
    expect(within(pending).getAllByRole("listitem").map(item => item.textContent)).toEqual([expect.stringContaining("回复 p1"), expect.stringContaining("回复 p2")])
    // 分组已经说明是待处理：行里不再重复写状态，也没有处理按钮（卡片才有）
    expect(within(pending).queryByText("待你处理", { selector: "span" })).not.toBeInTheDocument()
    expect(within(pending).queryByRole("button", { name: "发送" })).not.toBeInTheDocument()

    const rest = screen.getByRole("region", { name: "最近" })
    const rows = within(rest).getAllByRole("listitem")
    expect(rows).toHaveLength(3)
    expect(rows[0]).toHaveTextContent("完成")
    expect(rows[1]).toHaveTextContent("失败")
    expect(rows[2]).toHaveTextContent("进行中")
  })

  it("leaves out the 待你处理 section and the 最近 heading when nothing is pending", () => {
    mount({ entries: [reply("done")] })
    expect(screen.queryByRole("region", { name: "待你处理" })).not.toBeInTheDocument()
    expect(screen.queryByRole("heading", { name: "最近" })).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: /回复 done/ })).toBeInTheDocument()
  })

  it("says so when there is no activity", () => {
    mount({ entries: [] })
    expect(screen.getByText("还没有动态。")).toBeInTheDocument()
  })

  it("sends a pending reply card through the approve endpoint with its plan id", async () => {
    const post = vi.spyOn(api, "post").mockResolvedValue({ status: "ok" })
    const user = userEvent.setup()
    const { onOpenReply } = mount({ pendingCards: true, entries: [draftCard("r/1"), reply("done")] })

    const card = within(screen.getByRole("region", { name: "待你处理" })).getByRole("listitem")
    expect(await within(card).findByText("周五前给结论")).toBeVisible()
    await user.click(within(card).getByRole("button", { name: "批准发送" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/inbox/r%2F1/approve", { plan_id: "plan-9" }))
    expect(post).toHaveBeenCalledTimes(1)
    // 处理按钮不算打开这一轮
    expect(onOpenReply).not.toHaveBeenCalled()
  })

  it("dismisses a pending reply card through the ignore endpoint", async () => {
    const post = vi.spyOn(api, "post").mockResolvedValue({ status: "ok" })
    const user = userEvent.setup()
    mount({ pendingCards: true, entries: [draftCard("r1")] })

    await user.click(await screen.findByRole("button", { name: "无需回复" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/inbox/r1/ignore", undefined))
    expect(post).toHaveBeenCalledTimes(1)
  })

  it("only offers the card actions on pending cards, not on the recent rows", async () => {
    mount({ pendingCards: true, entries: [draftCard("p"), reply("done"), mission("m1")] })
    expect(await screen.findAllByRole("button", { name: "批准发送" })).toHaveLength(1)
    expect(within(screen.getByRole("region", { name: "最近" })).queryByRole("button", { name: /发送|无需回复/ })).not.toBeInTheDocument()
  })

  it("shows the type filter only when more than one kind is present", () => {
    mount({ entries: [reply("a"), reply("b")] })
    expect(screen.queryByRole("group", { name: "按类型筛选" })).not.toBeInTheDocument()
  })

  it("filters the list by type and back", async () => {
    const user = userEvent.setup()
    mount({ entries: [reply("a", { status: "pending" }), reply("b"), mission("m1")] })
    const filter = screen.getByRole("group", { name: "按类型筛选" })
    expect(within(filter).getAllByRole("button").map(button => button.textContent)).toEqual(["全部", "回复", "事项"])
    expect(within(filter).getByRole("button", { name: "全部" })).toHaveAttribute("aria-pressed", "true")

    await user.click(within(filter).getByRole("button", { name: "事项" }))
    expect(screen.getByRole("button", { name: /事项 m1/ })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: /回复 [ab]/ })).not.toBeInTheDocument()
    expect(screen.queryByRole("region", { name: "待你处理" })).not.toBeInTheDocument()
    expect(within(filter).getByRole("button", { name: "事项" })).toHaveAttribute("aria-pressed", "true")

    await user.click(within(filter).getByRole("button", { name: "回复" }))
    expect(screen.queryByRole("button", { name: /事项 m1/ })).not.toBeInTheDocument()
    expect(screen.getByRole("heading", { name: "待你处理 · 1" })).toBeInTheDocument()

    await user.click(within(filter).getByRole("button", { name: "全部" }))
    expect(screen.getAllByRole("listitem")).toHaveLength(3)
  })

  it("starts on the requested type", () => {
    mount({ initialKind: "mission", entries: [reply("a"), mission("m1")] })
    expect(screen.getByRole("button", { name: /事项 m1/ })).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: /回复 a/ })).not.toBeInTheDocument()
  })

  it("opens a reply or a mission with its own id and conversation", async () => {
    const user = userEvent.setup()
    const { onOpenReply, onOpenMission } = mount({ pendingCards: true, entries: [
      reply("card", { status: "pending", subscriptionId: "sub-b" }), reply("row"), mission("m1", { subscriptionId: "sub-b" }),
    ] })

    await user.click(screen.getByRole("button", { name: /回复 row/ }))
    expect(onOpenReply).toHaveBeenLastCalledWith({ inboxId: "row", subscriptionId: "sub-a" })
    await user.click(screen.getByRole("button", { name: /回复 card/ }))
    expect(onOpenReply).toHaveBeenLastCalledWith({ inboxId: "card", subscriptionId: "sub-b" })
    await user.click(screen.getByRole("button", { name: /事项 m1/ }))
    expect(onOpenMission).toHaveBeenCalledWith({ missionId: "m1", subscriptionId: "sub-b" })
    expect(onOpenReply).toHaveBeenCalledTimes(2)
    expect(onOpenMission).toHaveBeenCalledTimes(1)
  })

  it("names the Stand that handled a round; a round without a Stand shows only the conversation icon and the time", async () => {
    mount({ entries: [
      reply("by-stand", { standIds: ["review"] }), reply("by-global", { standIds: ["root"] }), reply("by-own", { standIds: ["own-a"] }),
      reply("no-stand"), mission("m1", { detail: "已对齐排期" }),
    ] })
    const byStand = await screen.findByRole("button", { name: /回复 by-stand.*评审助手/ })
    expect(byStand.textContent).toBe(`回复 by-stand评审助手 · ${formatTime(at)}完成`)
    expect(standAvatars(byStand)).toEqual(["solid"])
    expect(screen.getByRole("button", { name: /回复 by-global.*全局 Stand/ })).toBeInTheDocument()
    // 对话自己那个没起名的 Stand：用挑好的叫法，头像是虚线的
    const byOwn = screen.getByRole("button", { name: /回复 by-own/ })
    expect(byOwn.textContent).toBe(`回复 by-own${ownName} · ${formatTime(at)}完成`)
    expect(standAvatars(byOwn)).toEqual(["dashed"])
    // 没记下 Stand 的旧轮次：只有对话图标和时间，不再说「这个对话直接处理」
    const noStand = screen.getByRole("button", { name: /回复 no-stand/ })
    expect(noStand.textContent).toBe(`回复 no-stand${formatTime(at)}完成`)
    expect(standAvatars(noStand)).toEqual([])
    // 对话图标和角上的「回复」标都是消息图标：没有 Stand 的那行有两个，有 Stand 的只有角标那一个
    expect(noStand.querySelectorAll("svg.lucide-message-square")).toHaveLength(2)
    expect(byStand.querySelectorAll("svg.lucide-message-square")).toHaveLength(1)
    expect(screen.queryByText(/这个对话直接处理/)).not.toBeInTheDocument()
    // 事项没有处理它的 Stand：标成「事项」
    const missionRow = screen.getByRole("button", { name: /事项 m1/ })
    expect(missionRow.textContent).toBe(`事项 m1已对齐排期事项 · ${formatTime("2026-12-16T07:00:00Z")}进行中`)
    expect(standAvatars(missionRow)).toEqual([])
  })

  it("draws the unnamed Stand's dashed avatar on a pending card too", async () => {
    mount({ pendingCards: true, entries: [reply("card", { status: "pending", standIds: ["own-a"] })] })
    const card = within(screen.getByRole("region", { name: "待你处理" })).getByRole("listitem")
    await waitFor(() => expect(standAvatars(card)).toEqual(["dashed"]))
    expect(within(card).getByRole("button", { name: /回复 card/ })).toHaveTextContent(`${ownName} · ${formatTime(at)}`)
  })

  it("says which conversation an entry came from when given a name lookup", async () => {
    mount({ conversationName: id => ({ "sub-a": "产品评审群" })[id] ?? id, entries: [reply("a"), reply("b", { subscriptionId: "sub-x" }), reply("c", { standIds: ["review"] })] })
    // 没记下 Stand 的：对话名后面直接是时间，中间不留空位
    expect(screen.getByRole("button", { name: /回复 a/ }).textContent).toBe(`回复 a产品评审群 · ${formatTime(at)}完成`)
    expect(screen.getByRole("button", { name: /回复 b/ }).textContent).toBe(`回复 bsub-x · ${formatTime(at)}完成`)
    expect((await screen.findByRole("button", { name: /回复 c.*评审助手/ })).textContent).toBe(`回复 c产品评审群 · 评审助手 · ${formatTime(at)}完成`)
  })
})

describe("ConversationActivity", () => {
  it("语义匹配单列命中、未命中和异常，命中可定位回复，仅可恢复的异常提供重试", async () => {
    const fields = { at: Date.now(), message_at: Date.now(), elapsed_ms: 30000 }
    const routing = { cc_one: [
      { ...fields, status: "timeout", id: "t1", message_id: "a", retryable: true },
      { ...fields, status: "unmatched", id: "t2", message_id: "b" },
      { ...fields, status: "error", stage: "failed", error_kind: "stale", id: "stale", message_id: "x" },
      { ...fields, status: "error", stage: "failed", error_kind: "input_changed", id: "changed", message_id: "y" },
      { ...fields, status: "matched", id: "t3", message_id: "c", elapsed_ms: 250 },
      { ...fields, status: "routing", id: "t4", message_id: "d" },
    ] }
    vi.spyOn(api, "get").mockImplementation(async path => {
      if (path === "/api/stands") return { stands }
      if (path === "/api/cc") return { cc: [{ id: "cc_one", stand_id: "review", source: { kind: "conversation", ref: "sub-a" }, state: "active" }], routing }
      if (path === "/api/subscriptions") return [{ id: "sub-a" }]
      if (path === "/api/inbox?view=activity") return [{ id: "r", cc_id: "cc_one", subscription_id: "sub-a", triggered_message_ids: ["c"], message: { content: "询问" }, updated_at: at, status: "ignored" }]
      return { records: [] }
    })
    const post = vi.spyOn(api, "post").mockResolvedValue({ status: "queued" })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><ConversationActivity subscriptionId="sub-a" onOpenMission={vi.fn()} /></QueryClientProvider>)
    expect(await screen.findByText("匹配超时")).toBeInTheDocument()
    expect(screen.getByText("失败")).toBeInTheDocument()
    expect(screen.getByText("语义匹配 · 未命中")).toBeInTheDocument()
    expect(screen.getByText("匹配已失效")).toBeVisible()
    expect(screen.getByText("匹配消息或来源已变更")).toBeVisible()
    const user = userEvent.setup()
    expect(await screen.findByText("询问")).toBeVisible()
    await user.click(screen.getByRole("button", { name: "语义匹配" }))
    expect(screen.queryByText("询问")).not.toBeInTheDocument()
    expect(screen.getByText("语义匹配 · 未命中")).toBeVisible()
    expect(screen.getByText("匹配超时")).toBeVisible()
    expect(screen.getAllByText("失败")).toHaveLength(1)
    const hit = screen.getByRole("button", { name: /语义匹配 · 命中/ })
    expect(hit).toHaveTextContent("250 毫秒")
    useAppStore.setState({ focusedInboxId: null })
    await user.click(hit)
    expect(useAppStore.getState().focusedInboxId).toBe("r")
    expect(screen.queryByText("语义匹配中")).not.toBeInTheDocument()
    await userEvent.setup().click(screen.getByRole("button", { name: "重试" }))
    expect(post).toHaveBeenCalledWith("/api/cc/cc_one/retry-route", { route_id: "t1" })
    await user.click(screen.getByRole("button", { name: "回复" }))
    expect(screen.getByText("询问")).toBeVisible()
    expect(screen.queryByText("语义匹配 · 命中")).not.toBeInTheDocument()
  })

  it("显示聚合、续接、分类失败和服务端允许重试的目标", async () => {
    const fields = { at: Date.now(), message_at: Date.now(), elapsed_ms: 50 }
    const routing = { cc_one: [
      { ...fields, status: "matched", id: "a", message_id: "a", stage: "aggregating" },
      { ...fields, status: "matched", id: "b", message_id: "b", stage: "resumed", round_id: "r", retry_count: 1 },
      { ...fields, status: "timeout", id: "c", message_id: "c", retryable: false },
      { ...fields, status: "error", id: "d", message_id: "d", error_kind: "rate_limit", retryable: true, retry_after_ms: 60000 },
      { ...fields, status: "error", id: "e", message_id: "e", error_kind: "network", retryable: true },
      { ...fields, status: "unavailable", id: "f", message_id: "f" },
      { ...fields, status: "error", id: "g", message_id: "g", error_kind: "platform_missing", stage: "failed", retryable: true },
    ] }
    vi.mocked(api.get).mockImplementation(async path => {
      if (path === "/api/stands") return { stands }
      if (path === "/api/cc") return { cc: [{ id: "cc_one", stand_id: "review", source: { kind: "conversation", ref: "sub-a" }, state: "active" }], routing }
      if (path === "/api/subscriptions") return [{ id: "sub-a" }]
      if (path === "/api/inbox?view=activity") return [{ id: "r", cc_id: "cc_one", subscription_id: "sub-a", message: { content: "询问" }, updated_at: at, status: "ignored", decision: { action: "ignore" } }]
      return { records: [] }
    })
    const post = vi.spyOn(api, "post").mockResolvedValue({ status: "queued" })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><ConversationActivity subscriptionId="sub-a" onOpenMission={vi.fn()} /></QueryClientProvider>)
    expect(await screen.findByText("模型服务限流")).toBeVisible()
    expect(screen.getByRole("button", { name: /秒后重试/ })).toBeDisabled()
    expect(screen.getByText("网络连接失败")).toBeVisible()
    expect(screen.getByText("匹配模型未配置")).toBeVisible()
    const restored = screen.getByText("消息平台信息缺失，已补齐").closest("li")!
    expect(screen.getByRole("button", { name: "语义匹配" })).toBeVisible()
    expect(screen.getByText(/聚合中/)).toBeVisible()
    expect(screen.getByText(/已续接当前轮次.*已重试 1 次/)).toBeVisible()
    expect(screen.getAllByText("语义匹配 · 命中")).toHaveLength(2)
    expect(screen.getByRole("button", { name: /语义匹配 · 命中/ })).toHaveTextContent("已续接当前轮次")
    expect(screen.getByText("无需回复")).toBeVisible()
    await userEvent.setup().click(within(restored).getByRole("button", { name: "重试" }))
    expect(post).toHaveBeenCalledWith("/api/cc/cc_one/retry-route", { route_id: "g" })
    await userEvent.setup().click(within(screen.getByText("网络连接失败").closest("li")!).getByRole("button", { name: "重试" }))
    expect(post).toHaveBeenCalledWith("/api/cc/cc_one/retry-route", { route_id: "e" })
  })

  it("接力和语义匹配同时列出，各自可筛选，互不影响操作", async () => {
    vi.mocked(api.get).mockImplementation(async path => {
      if (path === "/api/stands") return { stands }
      if (path === "/api/cc") return {
        cc: [{ id: "cc_one", stand_id: "review", source: { kind: "conversation", ref: "sub-a" }, state: "active" }],
        routing: { cc_one: [{ at: Date.now(), message_at: Date.now(), elapsed_ms: 30000, status: "timeout", id: "t1", message_id: "a", retryable: true }] },
      }
      if (path === "/api/subscriptions") return [{ id: "sub-a" }]
      if (path === "/api/inbox?view=activity") return []
      if (path === "/api/continuations") return { entries: [{
        id: "cont_1", kind: "wake", status: "scheduled", title: "检查构建", updated_at: at, not_before_ms: Date.parse(at) + 600_000,
        from_scope: "sub-a", to_scope: "sub-a", from_cc: "cc_one", to_cc: "cc_one", from_stand: "review", to_stand: "review",
      }] }
      return { records: [] }
    })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><ConversationActivity subscriptionId="sub-a" onOpenMission={vi.fn()} /></QueryClientProvider>)
    expect(await screen.findByText("匹配超时")).toBeVisible()
    expect(await screen.findByText("检查构建")).toBeVisible()
    const user = userEvent.setup()
    await user.click(screen.getByRole("button", { name: "接力" }))
    expect(screen.queryByText("匹配超时")).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "取消唤醒" })).toBeVisible()
    await user.click(screen.getByRole("button", { name: "语义匹配" }))
    expect(screen.queryByText("检查构建")).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "重试" })).toBeVisible()
  })

  it("lists a plugin-triggered round only in the global feed, with its output and what triggered it", async () => {
    const round = {
      id: "round-plugin", subscription_id: "standchat_review", status: "pending_reply", stand_id: "review", cc_id: "cc_cal", cc_stacked: true,
      reply_draft: "准备三份材料", created_at: at, updated_at: at, message: { id: "plugin-event-1", content: "日程即将开始：「产品评审」" },
    } as InboxItem
    vi.spyOn(api, "get").mockImplementation(async (path) => {
      if (path === "/api/stands") return { stands }
      if (path === "/api/cc") return { cc: [] }
      if (path === "/api/subscriptions") return []
      if (path === "/api/inbox?view=activity") return [round]
      if (path === "/api/continuations") return { entries: [] }
      return { records: [] }
    })
    const Global = () => <ActivityList entries={useAllActivity()} onOpenReply={vi.fn()} onOpenMission={vi.fn()} conversationName={id => id} pendingCards />
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><Global /></QueryClientProvider>)
    expect(await screen.findByText("准备三份材料")).toBeInTheDocument()
    expect(await screen.findByText(/^插件触发 · 评审助手/)).toBeInTheDocument()
    expect(screen.getByText("日程即将开始：「产品评审」")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: /准备三份材料/ })).not.toBeInTheDocument() // 没有对话页可跳

    cleanup()
    render(<QueryClientProvider client={client}><ConversationActivity subscriptionId="sub-a" onOpenMission={vi.fn()} /></QueryClientProvider>)
    expect(await screen.findByText("还没有动态。")).toBeInTheDocument()
  })

  it("lists that conversation's rounds and focuses the round when one is opened", async () => {
    const item = {
      id: "round-1", subscription_id: "sub-a", status: "draft", stand_id: "review", cc_id: "cc_review", reply_draft: "周五前给结论",
      created_at: "2026-12-16T08:00:00Z", updated_at: "2026-12-16T08:01:00Z", message: { content: "什么时候给结论？" },
    } as InboxItem
    // sub-a 的接管 CC 交给它自己的 Stand，另有一条叠加的交给评审助手
    const cc: CCRule[] = [
      { id: "cc_take", stand_id: "own-a", folder: "产品评审群", takeover: true, state: "active", source: { kind: "conversation", ref: "sub-a" }, when: { trigger_scope: "others" } },
      { id: "cc_review", stand_id: "review", folder: "产品评审群", state: "active", source: { kind: "conversation", ref: "sub-a" }, when: { trigger_scope: "others", trigger_keywords: ["{me}"] } },
    ]
    const conversation: Subscription = { id: "sub-a", name: "产品评审群", platform: "dingtalkdws", source: { type: "group", target: "cid-a" }, mode: "transparent", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "", enabled: true }
    const ownRound = { ...item, id: "round-own", status: "sent", stand_id: "own-a", cc_id: "cc_take", reply_draft: "已同步给大家", updated_at: "2026-12-16T07:30:00Z" } as InboxItem
    vi.spyOn(api, "get").mockImplementation(async (path) => {
      if (path === "/api/stands") return { stands }
      if (path === "/api/cc") return { cc }
      if (path === "/api/subscriptions") return [conversation]
      if (path === "/api/inbox?view=activity") return [
        item, ownRound, { ...item, id: "round-2", subscription_id: "sub-b", reply_draft: "别的对话" },
        { ...item, id: "daily", cc_id: "cc_daily", status: "pending_reply", timer_due_at: at, reply_draft: "今日评审完成" },
      ]
      if (path.startsWith("/api/missions?subscription_id=sub-a&")) return { records: [{ id: "m1", origin_subscription_id: "sub-a", participants: ["sub-a"], goal: "协调发布", created_at: "2026-12-16T07:00:00Z", updated_at: "2026-12-16T07:00:00Z" }] }
      throw new Error(`Unexpected GET ${path}`)
    })
    useAppStore.setState({ focusedInboxId: null })
    const onOpenMission = vi.fn()
    const user = userEvent.setup()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><ConversationActivity subscriptionId="sub-a" onOpenMission={onOpenMission} /></QueryClientProvider>)

    const row = await screen.findByRole("button", { name: /周五前给结论.*评审助手/ })
    expect(screen.getByRole("heading", { name: "待你处理 · 1" })).toBeInTheDocument()
    expect(screen.queryByText("别的对话")).not.toBeInTheDocument()
    // 对话自己的 Stand 处理的那轮：署它挑好的叫法，虚线头像
    const ownRow = await screen.findByRole("button", { name: new RegExp(`已同步给大家.*${ownName}`) })
    expect(standAvatars(ownRow)).toEqual(["dashed"])
    expect(screen.queryByText(/这个对话直接处理/)).not.toBeInTheDocument()
    // 对话侧栏里是单列的行，不是卡片
    expect(screen.queryByRole("button", { name: "发送" })).not.toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: /今日评审完成.*对你说/ }))
    expect(useAppStore.getState().focusedInboxId).toBe("daily")
    await user.click(row)
    expect(useAppStore.getState().focusedInboxId).toBe("round-1")
    await user.click(await screen.findByRole("button", { name: /协调发布/ }))
    expect(onOpenMission).toHaveBeenCalledWith("m1")
  })
})
