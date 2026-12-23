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
import { usePluginOverlayStore, usePluginPinStore } from "./plugin-ui"
import type { ActivityEntry } from "./activity"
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
    const { onOpenReply } = mount({ pendingCards: true, entries: [reply("r/1", { status: "pending", planId: "plan-9", title: "周五前给结论" }), reply("done")] })

    const card = within(screen.getByRole("region", { name: "待你处理" })).getByRole("listitem")
    expect(card).toHaveTextContent("周五前给结论")
    await user.click(within(card).getByRole("button", { name: "发送" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/inbox/r%2F1/approve", { plan_id: "plan-9" }))
    expect(post).toHaveBeenCalledTimes(1)
    // 处理按钮不算打开这一轮
    expect(onOpenReply).not.toHaveBeenCalled()
  })

  it("dismisses a pending reply card through the ignore endpoint", async () => {
    const post = vi.spyOn(api, "post").mockResolvedValue({ status: "ok" })
    const user = userEvent.setup()
    mount({ pendingCards: true, entries: [reply("r1", { status: "pending", planId: "plan-9" })] })

    await user.click(screen.getByRole("button", { name: "无需回复" }))

    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/inbox/r1/ignore", undefined))
    expect(post).toHaveBeenCalledTimes(1)
  })

  it("approves or rejects a pending plugin external_write card", async () => {
    const post = vi.spyOn(api, "post").mockResolvedValue({ ok: true })
    const user = userEvent.setup()
    const pluginEntry: ActivityEntry = {
      id: "plugin-approval-pact_1",
      kind: "plugin_action",
      status: "pending",
      title: "日历 · 创建日程",
      detail: "创建日程「架构评审」（2026-12-20T10:00:00+08:00 ~ 2026-12-20T11:00:00+08:00）",
      at,
      subscriptionId: "standchat_review",
      standIds: ["review"],
      target: { pluginApprovalId: "pact_1" },
    }
    mount({ pendingCards: true, entries: [pluginEntry] })

    const card = within(screen.getByRole("region", { name: "待你处理" })).getByRole("listitem")
    expect(card).toHaveTextContent("日历 · 创建日程")
    expect(card).toHaveTextContent("创建日程「架构评审」")

    await user.click(within(card).getByRole("button", { name: "批准执行" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/plugins/approvals/pact_1/approve"))

    await user.click(within(card).getByRole("button", { name: "拒绝" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/plugins/approvals/pact_1/reject"))
  })

  it("opens the shared permission modal from a pending plugin_install card in 待你处理", async () => {
    usePluginOverlayStore.setState({ modalPluginId: null, confirmPluginId: null })
    usePluginPinStore.setState({ overrides: {} })
    const user = userEvent.setup()
    const installEntry: ActivityEntry = {
      id: "plugin-install-ding-approvals",
      kind: "plugin_install",
      status: "pending",
      title: "插件待确认安装 · 钉钉审批同步",
      detail: "读取个人钉钉审批列表",
      at,
      subscriptionId: "",
      standIds: ["root"],
      target: { pluginInstallId: "ding-approvals", mode: "install" },
    }
    mount({ pendingCards: true, entries: [installEntry] })

    const card = within(screen.getByRole("region", { name: "待你处理" })).getByRole("listitem")
    await user.click(within(card).getByRole("button", { name: "查看权限并安装" }))
    expect(usePluginOverlayStore.getState().confirmPluginId).toBe("ding-approvals")
  })

  it("expands params and result when clicking a completed plugin_action row", async () => {
    const user = userEvent.setup()
    const donePlugin: ActivityEntry = {
      id: "plugin-approval-pact_2",
      kind: "plugin_action",
      status: "done",
      title: "迷你人脉图谱 · 对外发送合作同步",
      detail: "partner=验收伙伴，topic=4.0 插件联调",
      at,
      subscriptionId: "standchat_root",
      standIds: ["root"],
      pluginApprovalDetail: {
        params: { partner: "验收伙伴" },
        result: { ok: true, count: 2 },
      },
      target: { pluginApprovalId: "pact_2" },
    }
    mount({ entries: [donePlugin] })

    const rowBtn = screen.getByRole("button", { name: /迷你人脉图谱 · 对外发送合作同步/ })
    expect(rowBtn).toHaveAttribute("aria-expanded", "false")
    expect(screen.queryByText(/执行结果/)).not.toBeInTheDocument()

    await user.click(rowBtn)
    expect(rowBtn).toHaveAttribute("aria-expanded", "true")
    expect(screen.getByText(/执行结果/)).toBeInTheDocument()
    expect(screen.getByText(/"count": 2/)).toBeInTheDocument()
  })

  it("only offers the card actions on pending cards, not on the recent rows", () => {
    mount({ pendingCards: true, entries: [reply("p", { status: "pending" }), reply("done"), mission("m1")] })
    expect(screen.getAllByRole("button", { name: "发送" })).toHaveLength(1)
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
      if (path === "/api/inbox") return [item, ownRound, { ...item, id: "round-2", subscription_id: "sub-b", reply_draft: "别的对话" }]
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

    await user.click(row)
    expect(useAppStore.getState().focusedInboxId).toBe("round-1")
    await user.click(await screen.findByRole("button", { name: /协调发布/ }))
    expect(onOpenMission).toHaveBeenCalledWith("m1")
  })
})
