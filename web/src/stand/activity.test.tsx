import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, renderHook, waitFor } from "@testing-library/react"
import { afterEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { CCRule, StandInfo } from "@/api/stands"
import type { InboxItem, MissionRecord, Subscription } from "@/types/api"
import { useAllActivity, useConversationActivity, usePendingActivityCount } from "./activity"
import { useStandRounds } from "./api"

const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 1 },
  { id: "review", name: "评审助手", path: "评审助手", parent_id: "root", cc_count: 1 },
  // 每个对话自带一个 Stand，都还没起名
  { id: "own-a", name: "conv-sub-a", path: "conversations/sub-a", parent_id: "root", conversation_id: "sub-a", placeholder: true, cc_count: 0 },
  { id: "own-b", name: "conv-sub-b", path: "conversations/sub-b", parent_id: "root", conversation_id: "sub-b", placeholder: true, cc_count: 1 },
]

function subscription(id: string, name: string, type: "group" | "user"): Subscription {
  return { id, name, platform: "dingtalkdws", source: { type, target: name }, mode: "transparent", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "", enabled: true }
}
const subscriptions = [subscription("sub-a", "产品评审群", "group"), subscription("sub-b", "周蕾", "user")]

// 每个对话一条接管 CC：sub-a 绑定给了评审助手，sub-b 是它自己的 Stand；sub-b 另有一条叠加的交给全局 Stand
const rules: CCRule[] = [
  { id: "cc_mention", stand_id: "review", folder: "产品评审群", takeover: true, state: "active", source: { kind: "conversation", ref: "sub-a" }, when: { trigger_scope: "others", trigger_keywords: ["{me}"] } },
  { id: "cc_take_b", stand_id: "own-b", folder: "周蕾", takeover: true, state: "active", source: { kind: "conversation", ref: "sub-b" }, when: { trigger_scope: "others" } },
  { id: "cc_keywords", stand_id: "root", folder: "周蕾", state: "active", source: { kind: "conversation", ref: "sub-b" }, when: { trigger_scope: "all", trigger_keywords: ["发布", "上线"] } },
]

function round(id: string, patch: Partial<InboxItem> = {}): InboxItem {
  return {
    id, revision: 1, subscription_id: "sub-a", subscription: "产品评审群", status: "sent",
    created_at: "2026-12-16T08:00:00Z", updated_at: "2026-12-16T08:01:00Z",
    message: { id: `m-${id}`, open_message_id: `om-${id}`, sender: "周蕾", content: `消息 ${id}` },
    source: { type: "group", target: "产品评审群" }, mode: "transparent", send_policy: "approval",
    ...patch,
  } as InboxItem
}

function mission(id: string, patch: Partial<MissionRecord> = {}): MissionRecord {
  return { id, origin_subscription_id: "sub-a", participants: ["sub-a"], goal: `事项 ${id}`, created_at: "2026-12-16T07:00:00Z", updated_at: "2026-12-16T07:30:00Z", ...patch }
}

function mockBackend({ inbox = [], missions = {}, cc = rules }: { inbox?: InboxItem[]; missions?: Record<string, MissionRecord[]>; cc?: CCRule[] }) {
  return vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/stands") return { stands }
    if (path === "/api/cc") return { cc }
    if (path === "/api/subscriptions") return subscriptions
    if (path === "/api/inbox?view=activity") return inbox
    if (path.startsWith("/api/missions?")) {
      const sub = new URLSearchParams(path.split("?")[1]).get("subscription_id")
      return { records: sub ? missions[sub] ?? [] : Object.values(missions).flat() }
    }
    throw new Error(`Unexpected GET ${path}`)
  })
}

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

afterEach(() => { cleanup(); vi.restoreAllMocks() })

describe("useAllActivity", () => {
  it("maps every inbox status onto the four activity statuses", async () => {
    const statuses = ["draft", "pending_reply", "queued", "processing", "failed", "sent", "ignored", "superseded"] as const
    mockBackend({ inbox: statuses.map(status => round(status, { status })) })
    const { result } = renderHook(() => useAllActivity(), { wrapper })
    await waitFor(() => expect(result.current).toHaveLength(statuses.length))
    expect(Object.fromEntries(result.current.map(entry => [entry.id, entry.status]))).toEqual({
      "reply-draft": "pending", "reply-pending_reply": "done",
      "reply-queued": "active", "reply-processing": "active",
      "reply-failed": "failed",
      "reply-sent": "done", "reply-ignored": "done", "reply-superseded": "done",
    })
    expect(result.current.every(entry => entry.kind === "reply")).toBe(true)
  })

  it("attributes a round to the Stand and CC it carries, and an unrecorded one to the conversation's own Stand", async () => {
    mockBackend({
      inbox: [
        round("by-stand", {
          status: "draft", stand_id: "review", cc_id: "cc_mention", updated_at: "2026-12-16T10:00:00Z", reply_draft: "周五前给结论",
          action_plan: { item_id: "by-stand", revision: 1, plan_id: "plan-1", plan_hash: "h", actions: [{ action_id: "a1", ref: "r1", type: "reply", content: "周五前给结论" }] },
        }),
        // 没记下 Stand 的旧轮次
        round("direct", { updated_at: "2026-12-16T09:00:00Z", sent_at: "2026-12-16T09:30:00Z" }),
        // 对话自己那个没起名的 Stand 按接管 CC 处理的
        round("by-own", { subscription_id: "sub-b", subscription: "周蕾", stand_id: "own-b", cc_id: "cc_take_b", updated_at: "2026-12-16T06:00:00Z" }),
        // 带着 Stand，但 CC 已经删了：仍然算这个 Stand 做的，只是说不出因为哪条 CC
        round("orphan", { stand_id: "review", cc_id: "cc_deleted", updated_at: "2026-12-16T08:00:00Z" }),
        round("other", { subscription_id: "sub-b", subscription: "周蕾", stand_id: "root", cc_id: "cc_keywords", updated_at: "2026-12-16T07:00:00Z" }),
      ],
    })
    const { result } = renderHook(() => useAllActivity(), { wrapper })
    // CC 比收件箱晚到时 trigger 先是空的：等拼好再断言
    await waitFor(() => expect(result.current.find(entry => entry.id === "reply-other")?.trigger).toBeDefined())
    const byId = Object.fromEntries(result.current.map(entry => [entry.id, entry]))

    expect(byId["reply-by-stand"]).toEqual({
      item: expect.objectContaining({ id: "by-stand", status: "draft" }),
      id: "reply-by-stand", kind: "reply", status: "pending", title: "周五前给结论", at: "2026-12-16T10:00:00Z",
      subscriptionId: "sub-a", planId: "plan-1", standIds: ["review"], trigger: "有人 @ 我时", target: { inboxId: "by-stand" },
    })
    expect(byId["reply-direct"]).toMatchObject({ standIds: ["own-a"], trigger: undefined, planId: undefined, at: "2026-12-16T09:30:00Z", title: "消息 direct" })
    expect(byId["reply-orphan"]).toMatchObject({ standIds: ["review"], trigger: undefined })
    expect(byId["reply-other"]).toMatchObject({ standIds: ["root"], trigger: "包含关键词：发布、上线 · 所有人", subscriptionId: "sub-b" })
    expect(byId["reply-by-own"]).toMatchObject({ standIds: ["own-b"], trigger: "收到新消息时", subscriptionId: "sub-b" })
  })

  it("titles a reply by its draft, then the planned reply, then the reasoning, then the incoming message", async () => {
    const plan = { item_id: "x", revision: 1, plan_id: "p", plan_hash: "h", actions: [{ action_id: "a", ref: "r", type: "reply" as const, content: "方案里的回复" }] }
    mockBackend({
      inbox: [
        round("draft", { reply_draft: "草稿", action_plan: plan, decision: { action: "reply", reasoning: "理由" } }),
        round("planned", { action_plan: plan, decision: { action: "reply", reasoning: "理由" } }),
        round("reasoned", { decision: { action: "ignore", reasoning: "只是闲聊" } }),
        round("bare"),
      ],
    })
    const { result } = renderHook(() => useAllActivity(), { wrapper })
    await waitFor(() => expect(result.current).toHaveLength(4))
    expect(Object.fromEntries(result.current.map(entry => [entry.id, entry.title]))).toEqual({
      "reply-draft": "草稿", "reply-planned": "方案里的回复", "reply-reasoned": "只是闲聊", "reply-bare": "消息 bare",
    })
  })

  it("turns missions into entries and lists a mission shared by two conversations once", async () => {
    const shared = mission("shared", { participants: ["sub-a", "sub-b"], progress: "已对齐排期", updated_at: "2026-12-16T11:00:00Z" })
    const archived = mission("archived", { origin_subscription_id: "sub-b", participants: ["sub-b"], archived_at: "2026-12-16T06:00:00Z", updated_at: "2026-12-16T06:00:00Z" })
    const get = mockBackend({ missions: { "sub-a": [shared], "sub-b": [shared, archived] } })
    const { result } = renderHook(() => useAllActivity(), { wrapper })
    await waitFor(() => expect(result.current).toHaveLength(2))

    expect(result.current).toEqual([
      { id: "mission-shared", kind: "mission", status: "active", title: "事项 shared", detail: "已对齐排期", at: "2026-12-16T11:00:00Z", subscriptionId: "sub-a", standIds: [], target: { missionId: "shared" } },
      { id: "mission-archived", kind: "mission", status: "done", title: "事项 archived", detail: undefined, at: "2026-12-16T06:00:00Z", subscriptionId: "sub-b", standIds: [], target: { missionId: "archived" } },
    ])
    // 不按订阅数量放大请求。
    expect(get.mock.calls.map(([path]) => path).filter(path => path.startsWith("/api/missions?")).sort()).toEqual([
      "/api/missions?include_archived=false&offset=0&limit=100",
    ])
  })

  it("sorts replies and missions together, newest first", async () => {
    mockBackend({
      inbox: [
        round("old", { updated_at: "2026-12-16T08:00:00Z" }),
        round("new", { updated_at: "2026-12-16T12:00:00Z" }),
        // 已发出的按发出时间排，不按最后更新时间
        round("sent", { updated_at: "2026-12-16T13:00:00Z", sent_at: "2026-12-16T09:00:00Z" }),
      ],
      missions: { "sub-a": [mission("mid", { updated_at: "2026-12-16T10:00:00Z" })] },
    })
    const { result } = renderHook(() => useAllActivity(), { wrapper })
    await waitFor(() => expect(result.current).toHaveLength(4))
    expect(result.current.map(entry => entry.id)).toEqual(["reply-new", "mission-mid", "reply-sent", "reply-old"])
  })

  it("orders entries by the instant they happened even when timestamps use different UTC offsets", async () => {
    mockBackend({
      inbox: [round("local-0900", { updated_at: "2026-12-16T09:00:00+08:00" })],
      missions: { "sub-a": [mission("utc-0200", { updated_at: "2026-12-16T02:00:00Z" })] },
    })
    const { result } = renderHook(() => useAllActivity(), { wrapper })
    await waitFor(() => expect(result.current).toHaveLength(2))
    expect(result.current.map(entry => entry.id)).toEqual(["mission-utc-0200", "reply-local-0900"])
  })
})

describe("useConversationActivity", () => {
  it("only includes that conversation's rounds and missions", async () => {
    const get = mockBackend({
      inbox: [round("mine"), round("theirs", { subscription_id: "sub-b", subscription: "周蕾" })],
      missions: { "sub-a": [mission("a-only")], "sub-b": [mission("b-only", { origin_subscription_id: "sub-b", participants: ["sub-b"] })] },
    })
    const { result } = renderHook(() => useConversationActivity("sub-a"), { wrapper })
    await waitFor(() => expect(result.current).toHaveLength(2))
    expect(result.current.map(entry => entry.id).sort()).toEqual(["mission-a-only", "reply-mine"])
    expect(get.mock.calls.map(([path]) => path).filter(path => path.startsWith("/api/missions?"))).toEqual([
      "/api/missions?subscription_id=sub-a&limit=100",
    ])
  })
})

describe("usePendingActivityCount", () => {
  it("counts only what is waiting for the user in that conversation", async () => {
    mockBackend({
      inbox: [
        round("draft", { status: "draft" }),
        round("pending-reply", { status: "pending_reply" }),
        round("processing", { status: "processing" }),
        round("failed", { status: "failed" }),
        round("sent"),
        round("elsewhere", { status: "draft", subscription_id: "sub-b", subscription: "周蕾" }),
      ],
      // 进行中的事项不算待你处理
      missions: { "sub-a": [mission("running")] },
    })
    const { result } = renderHook(() => usePendingActivityCount("sub-a"), { wrapper })
    // 待审核与失败都需要处理。「对你说」和处理中的轮次不算。
    await waitFor(() => expect(result.current).toBe(2))
  })

  it("停住的事项也算，和侧栏里的待你处理同一个数", async () => {
    mockBackend({
      inbox: [round("draft", { status: "draft" })],
      missions: { "sub-a": [mission("running"), mission("quiet", { work: { status: "waiting", stopped: [{ reason: "listen_stopped" }] } })] },
    })
    const { result } = renderHook(() => usePendingActivityCount("sub-a"), { wrapper })
    await waitFor(() => expect(result.current).toBe(2))
  })
})

describe("停住的事项", () => {
  it("列进待你处理并写明原因，处理完回到进行中；结束了的不算", async () => {
    const stopped = { status: "waiting" as const, stopped: [{ reason: "listen_stopped" as const }] }
    mockBackend({ missions: { "sub-a": [
      mission("running", { progress: "照常" }),
      mission("moved", { assignment: { state: "unconfirmed", stand_id: "review", confirmed_stand_id: "own-a" }, work: { status: "following", stopped: [{ reason: "end_proposed" }] } }),
      mission("quiet", { progress: "问过了", work: stopped }),
      mission("ended", { archived_at: "2026-12-16T09:00:00Z", work: stopped }),
      mission("orphan", { assignment: { state: "cc_missing" } }),
    ] } })
    const { result } = renderHook(() => useConversationActivity("sub-a"), { wrapper })
    await waitFor(() => expect(result.current).toHaveLength(5))
    expect(Object.fromEntries(result.current.map(entry => [entry.id, [entry.status, entry.detail]]))).toEqual({
      "mission-running": ["active", "照常"],
      "mission-moved": ["pending", "事项停住了：已改派，等你确认、Stand 提议结束"],
      "mission-quiet": ["pending", "事项停住了：等了 7 天没有新记录"],
      "mission-ended": ["done", undefined],
      "mission-orphan": ["active", undefined],
    })
  })
})

describe("useStandRounds", () => {
  it("records who handled each round and under which CC; rounds that carry no Stand go to the conversation's own Stand", async () => {
    mockBackend({
      inbox: [
        round("handled", { stand_id: "review", cc_id: "cc_mention", created_at: "2026-12-16T08:00:00Z" }),
        round("no-cc", { stand_id: "root", subscription_id: "sub-b", created_at: "2026-12-16T09:00:00Z" }),
        round("by-own", { stand_id: "own-b", cc_id: "cc_take_b", subscription_id: "sub-b", created_at: "2026-12-16T10:00:00Z" }),
        // 没记下 Stand 的旧轮次：算在这个对话自己的 Stand 名下，说不出因为哪条 CC
        round("direct", { created_at: "2026-12-16T07:00:00Z" }),
        // 对话已经不在了（没有它自己的 Stand）：不记
        round("gone", { subscription_id: "sub-gone" }),
      ],
    })
    const { result } = renderHook(() => useStandRounds(), { wrapper })
    await waitFor(() => expect(result.current.handled?.trigger).toBe("有人 @ 我时"))
    expect(result.current).toEqual({
      handled: { standIds: ["review"], ruleId: "cc_mention", subscriptionId: "sub-a", at: "2026-12-16T08:00:00Z", trigger: "有人 @ 我时" },
      "no-cc": { standIds: ["root"], ruleId: "", subscriptionId: "sub-b", at: "2026-12-16T09:00:00Z", trigger: "" },
      // 对话自己的 Stand 按接管 CC 处理的，和别的 Stand 一样记
      "by-own": { standIds: ["own-b"], ruleId: "cc_take_b", subscriptionId: "sub-b", at: "2026-12-16T10:00:00Z", trigger: "收到新消息时" },
      direct: { standIds: ["own-a"], ruleId: "", subscriptionId: "sub-a", at: "2026-12-16T07:00:00Z", trigger: "" },
    })
  })

  it("labels a CC that has no trigger of its own with the conversation's trigger", async () => {
    const following: CCRule = { id: "cc_follow", stand_id: "review", folder: "周蕾", state: "active", source: { kind: "conversation", ref: "sub-b" } }
    vi.spyOn(api, "get").mockImplementation(async (path) => {
      if (path === "/api/cc") return { cc: [following] }
      if (path === "/api/subscriptions") return [{ ...subscriptions[1], trigger_scope: "all", trigger_keywords: ["报销"] }]
      if (path === "/api/inbox?view=activity") return [round("followed", { subscription_id: "sub-b", stand_id: "review", cc_id: "cc_follow" })]
      throw new Error(`Unexpected GET ${path}`)
    })
    const { result } = renderHook(() => useStandRounds(), { wrapper })
    await waitFor(() => expect(result.current.followed?.trigger).toBe("包含关键词：报销 · 所有人"))
  })
})
