import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, describe, expect, it, vi } from "vitest"
import { ApiError, api } from "@/api/client"
import { errorToast } from "@/lib/error-toast"
import { formatTime } from "@/lib/time"
import type { MissionLedgerEntry, MissionRecord } from "@/types/api"
import { MissionDetail } from "./mission-panel"

vi.mock("@tanstack/react-router", () => ({ Link: ({ children }: { children: ReactNode }) => <a>{children}</a> }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

const base: MissionRecord = {
  id: "m1", origin_subscription_id: "sub", origin_cc_id: "cc", origin_stand_id: "review", participants: ["sub"],
  goal: "定命名", created_at: "2026-12-01T09:00:00Z", updated_at: "2026-12-05T09:00:00Z",
  requester: { user_id: "u1", name: "甲", source_message_id: "s1", text: "看下命名" },
  assignment: { state: "active", stand_id: "review", confirmed_stand_id: "review" },
  work: { status: "following" },
}
const messages = [
  { id: "1", open_message_id: "1", sender: "甲", sender_user_id: "u1", content: "a" },
  { id: "2", open_message_id: "2", sender: "乙", sender_user_id: "u2", content: "b" },
  { id: "3", open_message_id: "3", sender: "只有显示名", content: "c" },
  { id: "4", open_message_id: "4", sender: "我", sender_user_id: "me", is_self: true, content: "d" },
]

function show(patch: Partial<MissionRecord> = {}, ledger: MissionLedgerEntry[] = [], more = false) {
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/subscriptions") return [{ id: "sub", name: "评审群" }]
    if (path === "/api/stands") return { stands: [
      { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", cc_count: 1 },
      { id: "ops", name: "值班助手", path: "值班助手", parent_id: "root", cc_count: 1 },
    ] }
    if (path.startsWith("/api/missions/m1?")) return { record: { ...base, ...patch }, ledger, ledger_more: more, messages: [] }
    if (path.startsWith("/api/subscriptions/sub/messages")) return { messages, pending: [] }
    throw new Error(`Unexpected GET ${path}`)
  })
  const post = vi.spyOn(api, "post").mockResolvedValue({})
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><MissionDetail id="m1" subscriptionId="sub" /></QueryClientProvider>)
  return post
}
const sent = (post: ReturnType<typeof show>, op: string, body: unknown) =>
  waitFor(() => expect(post).toHaveBeenLastCalledWith(`/api/missions/m1/${op}`, body))
const entry = (seq: number, kind: string, patch: Partial<MissionLedgerEntry> = {}): MissionLedgerEntry =>
  ({ seq, kind, created_at: `2026-12-0${seq}T09:00:00Z`, by: "stand", stand_id: "review", ...patch })

afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.mocked(errorToast).mockClear() })

describe("停住的事项", () => {
  it("照常进行的事不出提示", async () => {
    show()
    expect(await screen.findByLabelText("现在的状态")).toHaveTextContent(/^Stand 跟进中$/)
    expect(screen.queryByRole("region", { name: "等你定" })).not.toBeInTheDocument()
  })

  it("已改派：写明从谁换给谁，确认时带回看到的那个 Stand，也能直接结束", async () => {
    const post = show({ assignment: { state: "unconfirmed", stand_id: "ops", confirmed_stand_id: "review" } })
    const box = await screen.findByRole("region", { name: "等你定" })
    expect(box).toHaveTextContent("已改派，等你确认")
    await waitFor(() => expect(box).toHaveTextContent("从 评审助手 换给了 值班助手"))
    fireEvent.click(within(box).getByRole("button", { name: "由 值班助手 接着跟" }))
    await sent(post, "confirm-stand", { stand_id: "ops" })
    await waitFor(() => expect(within(box).getByRole("button", { name: "结束" })).toBeEnabled())
    fireEvent.click(within(box).getByRole("button", { name: "结束" }))
    await sent(post, "archive", {})
  })

  it("确认时 CC 又换了人：说清楚，并重新读一遍", async () => {
    const post = show({ assignment: { state: "unconfirmed", stand_id: "ops", confirmed_stand_id: "review" } })
    post.mockRejectedValue(new ApiError(409, "mission_stand_changed"))
    fireEvent.click(await screen.findByRole("button", { name: "由 值班助手 接着跟" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("这条 CC 又换了 Stand，请看过现在的再确认"))
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.filter(([path]) => path.startsWith("/api/missions/m1?"))).toHaveLength(2))
  })

  it("Stand 提议结束：不结束带上那条提议的序号，结束沿用它的原因", async () => {
    const proposal = entry(9, "pending", { purpose: "end", reason: "cancelled" })
    const post = show({ follow: { since: "2026-12-01T09:00:00Z", reminder_days: 7 }, work: { status: "following", stopped: [{ reason: "end_proposed", entry: proposal }] } })
    const box = await screen.findByRole("region", { name: "等你定" })
    fireEvent.click(within(box).getByRole("button", { name: "不结束" }))
    await sent(post, "decline-end", { seq: 9 })
    await waitFor(() => expect(within(box).getByRole("button", { name: "结束" })).toBeEnabled())
    fireEvent.click(within(box).getByRole("button", { name: "结束" }))
    await sent(post, "archive", { reason: "cancelled" })
  })

  it("很久没有进展：写明最后一条是什么时候，点知道了", async () => {
    const last = entry(5, "followup", { text: "已经催过一次" })
    const post = show({ follow: { since: "2026-12-01T09:00:00Z", reminder_days: 3 }, work: { status: "following", stopped: [{ reason: "no_progress", entry: last }] } })
    const box = await screen.findByRole("region", { name: "等你定" })
    expect(box).toHaveTextContent(`超过 3 天没有新记录。最后一条记录是 ${formatTime(last.created_at)}`)
    fireEvent.click(within(box).getByRole("button", { name: "知道了" }))
    await sent(post, "note", {})
  })

  it("没开长期跟进、等了 7 天：可以再等，也可以开长期跟进；不说成已经在听", async () => {
    const post = show({ work: { status: "waiting", waiting: [{ seq: 3, who: "requester", text: "给样例", since: "2026-12-03T09:00:00Z", by: "stand" }],
      stopped: [{ reason: "listen_stopped", entry: entry(3, "question") }] } })
    const box = await screen.findByRole("region", { name: "等你定" })
    expect(box).toHaveTextContent("等了 7 天没有新记录")
    expect(document.body).not.toHaveTextContent("多听")
    fireEvent.click(within(box).getByRole("button", { name: "再等 7 天" }))
    await sent(post, "note", {})
    await waitFor(() => expect(within(box).getByRole("button", { name: "开长期跟进" })).toBeEnabled())
    fireEvent.click(within(box).getByRole("button", { name: "开长期跟进" }))
    await sent(post, "follow", { on: true })
  })

  it("几个原因同时在时逐条列出；不认识的原因不列", async () => {
    show({
      assignment: { state: "unconfirmed", stand_id: "ops", confirmed_stand_id: "review" },
      work: { status: "following", stopped: [{ reason: "end_proposed", entry: entry(1, "pending") }, { reason: "later" as "no_progress" }] },
    })
    const box = await screen.findByRole("region", { name: "等你定" })
    expect(box).toHaveTextContent("已改派，等你确认")
    expect(box).toHaveTextContent("Stand 提议结束")
    expect(box.childElementCount).toBe(2)
  })
})

describe("长期跟进", () => {
  it("开、改提醒天数、关", async () => {
    const post = show()
    fireEvent.click(await screen.findByRole("switch", { name: "长期跟进" }))
    await sent(post, "follow", { on: true, reminder_days: 7 })
    cleanup()
    const again = show({ follow: { since: "2026-12-01T09:00:00Z", reminder_days: 7 } })
    const days = await screen.findByLabelText("提醒天数")
    fireEvent.change(days, { target: { value: "0" } })
    fireEvent.blur(days)
    expect(days).toHaveValue(7) // 填错了退回原来的，不提交
    expect(again).not.toHaveBeenCalled()
    fireEvent.change(days, { target: { value: "14" } })
    fireEvent.blur(days)
    await sent(again, "follow", { on: true, reminder_days: 14 })
    await waitFor(() => expect(screen.getByRole("switch", { name: "长期跟进" })).toBeEnabled())
    fireEvent.click(screen.getByRole("switch", { name: "长期跟进" }))
    await sent(again, "follow", { on: false })
  })

  it("没有归属、来源 CC 已删除的事开不了，说明原因；结束了的不再显示开关", async () => {
    show({ origin_cc_id: undefined, assignment: undefined, work: undefined })
    expect(await screen.findByRole("switch", { name: "长期跟进" })).toBeDisabled()
    expect(screen.getByText(/没有记下由哪条 CC 建立/)).toBeVisible()
    cleanup()
    show({ assignment: { state: "cc_missing", confirmed_stand_id: "review" } })
    expect(await screen.findByLabelText("现在的状态")).toHaveTextContent("没有归属的 CC")
    expect(screen.getByRole("switch", { name: "长期跟进" })).toBeDisabled()
    cleanup()
    const post = show({ archived_at: "2026-12-06T09:00:00Z", work: { status: "ended" } })
    expect(await screen.findByLabelText("现在的状态")).toHaveTextContent("已结束")
    expect(screen.queryByRole("switch")).not.toBeInTheDocument()
    expect(screen.queryByLabelText("跟进记录")).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "重新打开" }))
    await sent(post, "reopen", {})
  })
})

describe("在等什么和听谁的", () => {
  it("列出等谁的什么，可以撤，可以自己记一条", async () => {
    const post = show({ members: [{ user_id: "u2", name: "乙" }], work: { status: "waiting", waiting: [{ seq: 3, who: "requester", text: "给样例", since: "2026-12-03T09:00:00Z", by: "stand" }] } })
    const section = await screen.findByRole("region", { name: "在等什么" })
    expect(screen.getByLabelText("现在的状态")).toHaveTextContent("等对方")
    expect(section).toHaveTextContent("等 甲：给样例")
    fireEvent.click(within(section).getByRole("button", { name: "不再等：给样例" }))
    await sent(post, "drop", { seq: 3 })
    fireEvent.click(within(section).getByRole("button", { name: "记一条" }))
    fireEvent.change(within(section).getByLabelText("等谁"), { target: { value: "member:u2" } })
    fireEvent.change(within(section).getByLabelText("等什么"), { target: { value: " 确认口径 " } })
    await waitFor(() => expect(within(section).getByRole("button", { name: "记下" })).toBeEnabled())
    fireEvent.click(within(section).getByRole("button", { name: "记下" }))
    await sent(post, "expect", { text: "确认口径", wait_for: { who: "member", user_id: "u2" } })
  })

  it("有一样在等本人的，状态说等你", async () => {
    show({ work: { status: "waiting", waiting: [{ seq: 3, who: "external", text: "环境恢复", since: "2026-12-03T09:00:00Z", by: "stand" }, { seq: 4, who: "owner", text: "定排期", since: "2026-12-03T09:00:00Z", by: "stand" }] } })
    expect(await screen.findByLabelText("现在的状态")).toHaveTextContent("等你")
  })

  it("从说过话的人里选：不列自己和只有显示名的，已经是合作方的不能再关注", async () => {
    const post = show()
    const section = await screen.findByRole("region", { name: "听谁的" })
    expect(section).toHaveTextContent("甲主要合作方")
    fireEvent.click(within(section).getByRole("button", { name: "从对话里选人" }))
    const select = await within(section).findByLabelText("对话里的人")
    expect(within(select).getAllByRole("option").map(option => option.textContent)).toEqual(["甲", "乙"])
    expect(within(section).getByRole("button", { name: "关注" })).toBeDisabled()
    fireEvent.change(select, { target: { value: "u2" } })
    fireEvent.click(within(section).getByRole("button", { name: "关注" }))
    await sent(post, "members", { change: "add", user_id: "u2", name: "乙" })
    fireEvent.click(await within(section).findByRole("button", { name: "从对话里选人" }))
    fireEvent.change(await within(section).findByLabelText("对话里的人"), { target: { value: "u2" } })
    await waitFor(() => expect(within(section).getByRole("button", { name: "设为主要合作方" })).toBeEnabled())
    fireEvent.click(within(section).getByRole("button", { name: "设为主要合作方" }))
    await sent(post, "requester", { user_id: "u2", name: "乙" })
  })

  it("移出关注成员", async () => {
    const post = show({ members: [{ user_id: "u2", name: "乙" }] })
    fireEvent.click(await screen.findByRole("button", { name: "移出 乙" }))
    await sent(post, "members", { change: "remove", user_id: "u2" })
  })
})

describe("经过", () => {
  const ledger: MissionLedgerEntry[] = [
    entry(1, "followup", { by: "bridge", part: "progress", text: "第一版", baseline: true }),
    entry(2, "followup", { text: "对方给了口径", message: { name: "甲", text: "口径用下划线", agent_sent: "yes" } }),
    entry(3, "question", { text: "给样例", expects: "condition", wait_for: { who: "requester" } }),
    entry(4, "dismissed", { by: "owner", stand_id: undefined, ref: 3 }),
    entry(5, "members_changed", { by: "owner", state: "requester", person: { name: "丙" }, message: { name: "甲", text: "旧的来源" } }),
    entry(6, "followup", { by: "owner", stand_id: undefined }),
    entry(7, "stand_confirmed", { by: "owner", stand_id: "ops" }),
    entry(8, "brand_new_kind"),
  ]

  it("最近的在前，说清谁做了什么，原话单独引出来，不认识的种类照常列", async () => {
    show({}, ledger, true)
    const section = await screen.findByRole("region", { name: "经过" })
    await waitFor(() => expect(section).toHaveTextContent("确认由 值班助手 接着跟"))
    expect(within(section).getAllByRole("listitem")).toHaveLength(6)
    expect(section).not.toHaveTextContent("更早的记录还在")
    fireEvent.click(within(section).getByRole("button", { name: "展开最近 8 条" }))
    const rows = within(section).getAllByRole("listitem").map(row => row.textContent)
    const says = (i: number, who: string, text: string) => expect(rows[i]).toBe(`${who} · ${formatTime(ledger[7 - i].created_at)}${text}`)
    says(0, "评审助手", "其他记录")
    says(1, "你", "确认由 值班助手 接着跟")
    says(2, "你", "看过了，从这时重新算")
    says(3, "你", "主要合作方改为 丙，原来是 甲")
    says(4, "你", "不再等：给样例")
    says(5, "评审助手", "开始等 甲：给样例")
    says(6, "评审助手", "对方给了口径甲（Agent 代发）：口径用下划线")
    says(7, "系统", "原来的进展：第一版")
    expect(section).toHaveTextContent("更早的记录还在")
  })

  it("本人补一条", async () => {
    const post = show()
    const text = await screen.findByLabelText("跟进记录")
    fireEvent.change(text, { target: { value: "  电话里说定了 " } })
    fireEvent.click(screen.getByRole("button", { name: "记下" }))
    await sent(post, "note", { text: "电话里说定了" })
    await waitFor(() => expect(text).toHaveValue(""))
  })
})
