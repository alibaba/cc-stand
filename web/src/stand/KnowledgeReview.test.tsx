import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from "@tanstack/react-router"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast } from "sonner"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { ApiError, api } from "@/api/client"
import type { CCRule, KnowledgeProposal, KnowledgeVersion, RecentFile, StandKnowledgeInfo, TreeEntry } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import type { InboxItem } from "@/types/api"
import { DraftBubble } from "./DraftBubble"
import { DistillDraftButton, editedReplyDiff } from "./KnowledgeReview"
import { KnowledgePage } from "./KnowledgePage"
import { StandDocuments } from "./StandDocuments"
import type { Stand } from "./stands"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

const draft = {
  id: "round-1", revision: 1, subscription_id: "sub-1", subscription: "产品群", status: "draft", stand_id: "root",
  created_at: "2026-12-16T08:00:00Z", updated_at: "2026-12-16T08:01:00Z", message: { id: "m1", content: "谁值班？", sender: "周蕾" },
  action_plan: { plan_id: "plan-1", actions: [{ action_id: "a1", type: "reply", content: "小王。" }] },
} as unknown as InboxItem

const proposal: KnowledgeProposal & { content: string; diff: string } = {
  id: "p1", path: "资料/值班.md", reason: "补上请假时找谁", stand_id: "root", item_id: "round-1", created_at: "2026-12-16T08:00:00Z", status: "pending",
  content: "小王\n请假找小李\n", diff: "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1,2 @@\n 小王\n+请假找小李\n",
}

function backend(over: Partial<typeof proposal> = {}, knowledge?: StandKnowledgeInfo) {
  const state = {
    proposal: { ...proposal, ...over }, knowledge, shared: [] as string[],
    docCCs: [] as CCRule[],
    entries: [{ kind: "folder", name: "资料", path: "资料" }] as TreeEntry[],
    origin: { created: null, updated: null } as { created: KnowledgeVersion | null; updated: KnowledgeVersion | null },
    recent: [] as RecentFile[], changes: {} as Record<string, KnowledgeVersion>,
  }
  const sharedInfo = () => ({ refs: state.shared.map((path) => ({ path, folder: !path.endsWith(".md") })), auto_send: true })
  const get = vi.spyOn(api, "get").mockImplementation(async (raw) => {
    const url = new URL(raw, "http://test")
    switch (url.pathname) {
      case "/api/knowledge/proposals": return { proposals: state.proposal.status === "pending" ? [state.proposal] : [] }
      case "/api/knowledge/proposals/p1": return state.proposal
      case "/api/knowledge/doc-cc": return { cc: state.docCCs, statuses: [] }
      case "/api/knowledge/snapshot": return { content: "当时写的是**小王**", current: false, exists: true }
      case "/api/stands/s1/knowledge": return state.knowledge
      case "/api/stands": return { stands: [{ id: "root", name: "root", path: "", parent_id: "", cc_count: 0 }] }
      case "/api/tree": return { entries: url.searchParams.get("path") ? [] : state.entries }
      case "/api/tree/recent": return { files: state.recent }
      case "/api/knowledge/shared": return sharedInfo()
      case "/api/knowledge/origin": return state.origin
      case "/api/knowledge/recent-changes": return { changes: state.changes }
      case "/api/knowledge/history": if (url.searchParams.get("commit_sha")) return { ...state.origin.updated, content: "小王", diff: "" }
        return { versioned: true, versions: state.origin.updated ? [state.origin.updated] : [] }
      case "/api/tree/file": return { path: url.searchParams.get("path"), content: "小王", etag: "e1" }
    }
    throw new Error(`Unexpected GET ${raw}`)
  })
  const post = vi.spyOn(api, "post").mockImplementation(async (raw, body) => {
    if (raw === "/api/knowledge/proposals/p1/decision") {
      state.proposal.status = (body as { decision: string }).decision === "approve" ? "applied" : "rejected"
      return { ...state.proposal, version_recorded: true }
    }
    if (raw === "/api/knowledge/doc-cc") {
      const req = body as { path: string; stand_id: string; prompt?: string }
      const created: CCRule = { id: `cc_doc_${state.docCCs.length + 1}`, stand_id: req.stand_id, folder: "文档跟进/1", state: "active", source: { kind: "document", ref: req.path }, prompt: req.prompt ?? "" }
      state.docCCs.push(created)
      return created
    }
    if (raw === "/api/knowledge/distill-draft") {
      return { status: "queued", stand_id: "root", item_id: "chat-distill-1" }
    }
    return { status: "ok" }
  })
  const put = vi.spyOn(api, "put").mockImplementation(async (raw, body) => {
    if (raw === "/api/knowledge/shared") {
      state.shared = (body as { paths: string[] }).paths
      return sharedInfo()
    }
    if (raw.startsWith("/api/knowledge/doc-cc/")) {
      const id = raw.slice("/api/knowledge/doc-cc/".length)
      const hit = state.docCCs.find((c) => c.id === id)
      if (!hit) throw new ApiError(404, "not found")
      const patch = body as { prompt?: string; state?: "active" | "paused" }
      if (patch.prompt !== undefined) hit.prompt = patch.prompt
      if (patch.state !== undefined) hit.state = patch.state
      return hit
    }
    state.knowledge = { ...state.knowledge!, refs: (body as { paths: string[] }).paths.map((path) => ({ path, folder: !path.endsWith(".md") })) }
    return state.knowledge
  })
  const del = vi.spyOn(api, "delete").mockImplementation(async (raw) => {
    if (raw.startsWith("/api/knowledge/doc-cc/")) {
      const id = raw.slice("/api/knowledge/doc-cc/".length)
      state.docCCs = state.docCCs.filter((c) => c.id !== id)
      return { status: "ok" }
    }
    throw new Error(`Unexpected DELETE ${raw}`)
  })
  return { state, get, post, put, del }
}

function mount(ui: ReactNode, url = "/") {
  const root = createRootRoute()
  const router = createRouter({
    routeTree: root.addChildren([
      createRoute({ getParentRoute: () => root, path: "/", component: () => <>{ui}</> }),
      createRoute({ getParentRoute: () => root, path: "/knowledge", component: KnowledgePage,
        validateSearch: (search: Record<string, unknown>): { path?: string } => ({ path: typeof search.path === "string" && search.path ? search.path : undefined }) }),
      createRoute({ getParentRoute: () => root, path: "/stand-chats/$standId", component: () => <p>Stand 对话页</p> }),
      createRoute({ getParentRoute: () => root, path: "/subscriptions/$subscriptionId", component: () => <p>订阅对话页</p> }),
    ]), history: createMemoryHistory({ initialEntries: [url] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, user: userEvent.setup() }
}

beforeEach(() => { vi.spyOn(window, "scrollTo").mockImplementation(() => {}); sessionStorage.clear() })
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.mocked(errorToast).mockClear(); vi.mocked(toast.success).mockClear() })

describe("what a draft is based on", () => {
  it("names the documents and shows what the Stand read, saying when they changed since", async () => {
    const { get } = backend()
    const { user } = mount(<DraftBubble item={{ ...draft, knowledge_reads: [
      { path: "资料/值班.md", commit_sha: "c1", version_at: "2020-12-16T02:00:00Z" }, { path: "资料/很长.md", version_at: "2020-12-16T02:00:00Z", partial: true },
    ] }} />)
    expect(await screen.findByText(/^查过：/)).toHaveTextContent(/^查过：值班（12\D16\D* \d+:00 的版本）、很长（.*的版本，只读了一部分）$/)
    await user.click(screen.getByRole("button", { name: "值班" }))
    const dialog = within(await screen.findByRole("dialog", { name: "值班" }))
    expect(await dialog.findByText("小王")).toBeInTheDocument()
    expect(dialog.getByText("小王").closest("[data-doc-body]")).not.toBeNull()
    expect(dialog.getByText("这份文档后来又改过，下面是 Stand 当时读到的内容。")).toBeInTheDocument()
    expect(get).toHaveBeenCalledWith(`/api/knowledge/snapshot?${new URLSearchParams({ path: "资料/值班.md", commit_sha: "c1" })}`)
    await user.keyboard("{Escape}")
    await user.click(screen.getByRole("button", { name: "很长" }))
    expect(await screen.findByText("当时没能记下版本，看不到 Stand 读到的内容。")).toBeInTheDocument()
  })

  it("says so when nothing was looked up, only on drafts of a Stand", async () => {
    backend()
    mount(<><DraftBubble item={draft} /><DraftBubble item={{ ...draft, stand_id: undefined }} /><DraftBubble item={{ ...draft, status: "sent" }} /></>)
    expect(await screen.findAllByText("没有通过知识工具查阅的记录")).toHaveLength(1)
  })
})

describe("proposals", () => {
  const card = async () => within(await screen.findByRole("region", { name: /资料：值班$/ }))
  const bubble = <DraftBubble item={{ ...draft, knowledge_proposals: ["p1"] }} />

  it("shows what would change, provenance in header before approval, and applies it", async () => {
    const { post } = backend({ stand_name: "值班助手", conversation: "产品群", subscription_id: "sub-1" })
    const { user } = mount(bubble)
    const region = await card()
    expect(await region.findByText("+请假找小李")).toBeInTheDocument()
    expect(region.getByText("补上请假时找谁")).toBeInTheDocument()
    // 审批前即可在卡片头部看到提出建议的 Stand 与来源对话链接
    expect(region.getByText(/值班助手提出/)).toHaveTextContent("值班助手提出 · 来自对话 产品群")
    expect(region.getByRole("link", { name: "产品群" })).toHaveAttribute("href", "/subscriptions/sub-1")
    await user.click(region.getByRole("button", { name: "入库" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/proposals/p1/decision", { decision: "approve" }))
    expect(await (await card()).findByText("已入库")).toBeInTheDocument()
    expect((await card()).queryByRole("button", { name: "入库" })).not.toBeInTheDocument()
    expect(toast.success).toHaveBeenCalledWith("已入库")
  })

  it("shows a new document in full and can be rejected", async () => {
    const { post } = backend({ create: true })
    const { user } = mount(bubble)
    expect(await (await card()).findByText(/小王\s*请假找小李/)).toBeInTheDocument()
    await user.click((await card()).getByRole("button", { name: "拒绝" }))
    expect(await (await card()).findByText("没有采纳")).toBeInTheDocument()
    expect(post).toHaveBeenCalledTimes(1)
  })

  it("hands remarks back to the Stand before dropping the proposal, and keeps it when that fails", async () => {
    const { post } = backend()
    const { user } = mount(bubble)
    await user.click(await (await card()).findByRole("button", { name: "重写" }))
    await user.type((await card()).getByRole("textbox", { name: "想怎么改" }), "写短一点")
    const decide = post.getMockImplementation()!
    post.mockRejectedValueOnce(new ApiError(500, "忙"))
    await user.click((await card()).getByRole("button", { name: "交给 Stand" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("没能让 Stand 重写：忙"))
    expect(post).toHaveBeenCalledTimes(1)
    post.mockImplementation(decide)
    await user.click((await card()).getByRole("button", { name: "交给 Stand" }))
    await waitFor(() => expect(post).toHaveBeenLastCalledWith("/api/knowledge/proposals/p1/decision", { decision: "reject" }))
    expect(post.mock.calls.at(-2)).toEqual(["/api/inbox/round-1/instruction", { content: expect.stringContaining("我的意见：写短一点") }])
  })

  it("explains a conflict and offers a rewrite based on the latest version", async () => {
    const { post } = backend()
    const decide = post.getMockImplementation()!
    post.mockRejectedValueOnce(new ApiError(409, "和你后来的修改有冲突"))
    const { user } = mount(bubble)
    await user.click(await (await card()).findByRole("button", { name: "入库" }))
    expect(await (await card()).findByRole("alert")).toHaveTextContent("和你后来的修改有冲突，没有入库，文档没有变。")
    post.mockImplementation(decide)
    await user.click((await card()).getByRole("button", { name: "让 Stand 按最新的重写" }))
    expect(await (await card()).findByText("没有采纳")).toBeInTheDocument()
  })

  it("lists pending proposals on the knowledge page and on their document only", async () => {
    backend()
    const { router } = mount(null, "/knowledge")
    expect(await screen.findByRole("region", { name: "等你批准的修改建议" })).toBeInTheDocument()
    await router.navigate({ to: "/knowledge", search: { path: "资料/值班.md" } })
    expect(await screen.findByRole("region", { name: "等你批准的修改建议" })).toBeInTheDocument()
    await router.navigate({ to: "/knowledge", search: { path: "资料/别的.md" } })
    await waitFor(() => expect(screen.queryByRole("region", { name: "等你批准的修改建议" })).not.toBeInTheDocument())
  })
})

describe("documents of a Stand", () => {
  const stand = { id: "s1", name: "客服", path: "客服" } as Stand
  const info: StandKnowledgeInfo = { docs: ["公开.md", "客服/话术.md", "资料/退款.md"], refs: [{ path: "资料", folder: true }, { path: "旧的.md", missing: true }], shared: [{ path: "公开.md" }], auto_send: true }

  it("tells its own documents from assigned ones, and assigns more", async () => {
    const { put } = backend({}, info)
    const { user } = mount(<StandDocuments stand={stand} />)
    const list = within(await screen.findByRole("region", { name: "资料" }))
    expect((await list.findAllByRole("link")).map((link) => link.textContent)).toEqual(["资料", "旧的", "公开", "话术"])
    expect(list.getByText("所有对话可用")).toBeInTheDocument()
    expect(list.queryByRole("button", { name: "不再指定公开.md" })).not.toBeInTheDocument()
    expect(list.getByText("找不到了")).toBeInTheDocument()
    await user.click(list.getByRole("button", { name: "指定" }))
    expect(list.getByRole("note")).toHaveTextContent("它有不经你批准就发送的对话")
    await user.type(list.getByRole("combobox", { name: "文档或文件夹" }), "/规则.md")
    await user.click(list.getByRole("button", { name: "确定" }))
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/stands/s1/knowledge", { paths: ["资料", "旧的.md", "规则.md"] }))
    expect(await list.findByRole("link", { name: "规则" })).toBeInTheDocument()
    await user.click(list.getByRole("button", { name: "不再指定资料" }))
    await waitFor(() => expect(put).toHaveBeenLastCalledWith("/api/stands/s1/knowledge", { paths: ["旧的.md", "规则.md"] }))
  })

  it("keeps what was typed when it cannot be assigned", async () => {
    const { put } = backend({}, { ...info, refs: [], shared: [], docs: [] })
    put.mockRejectedValue(new ApiError(404, "tree: not found"))
    const { user } = mount(<StandDocuments stand={stand} />)
    expect(await screen.findByText("还没有能查的资料")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "指定" }))
    await user.type(screen.getByRole("combobox", { name: "文档或文件夹" }), "没有")
    await user.click(screen.getByRole("button", { name: "确定" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("没有这份文档或文件夹"))
    expect(screen.getByRole("combobox", { name: "文档或文件夹" })).toHaveValue("没有")
  })

  it("opens KnowledgeDocCCDialog when clicking 变化时触发 on a watched document and deduplicates assigned refs", async () => {
    const { state, put } = backend({}, info)
    state.docCCs = [{
      id: "cc_doc_1", stand_id: "s1", folder: "文档跟进/1", state: "active",
      source: { kind: "document", ref: "客服/话术.md" }, prompt: "更新后同步要点",
    }]
    const { user } = mount(<StandDocuments stand={stand} />)
    const triggerBtn = await screen.findByRole("button", { name: "管理话术.md的文档变化触发" })
    expect(triggerBtn).toHaveTextContent("变化时触发")
    await user.click(triggerBtn)
    const dialog = within(await screen.findByRole("dialog", { name: /文档变化触发 · 话术/ }))
    expect(await dialog.findByText("更新后同步要点")).toBeInTheDocument()
    await user.keyboard("{Escape}")

    // 重复指定已有的 refs 不会发送重复 PUT
    await user.click(screen.getByRole("button", { name: "指定" }))
    await user.type(screen.getByRole("combobox", { name: "文档或文件夹" }), "资料")
    await user.click(screen.getByRole("button", { name: "确定" }))
    expect(put).not.toHaveBeenCalled()
  })

  it("collapses subfolder docs into folder count rows and caps loose root files at 5", async () => {
    const rootStand = { id: "s1", name: "全局 Stand", path: "" } as Stand
    const rootInfo: StandKnowledgeInfo = {
      docs: [
        "技术文档/01.md",
        "技术文档/02.md",
        "技术文档/嵌套/03.md",
        "零散1.md",
        "零散2.md",
        "零散3.md",
        "零散4.md",
        "零散5.md",
        "零散6.md",
        "零散7.md",
      ],
      refs: [],
      shared: [],
      auto_send: false,
    }
    backend({}, rootInfo)
    mount(<StandDocuments stand={rootStand} />)
    const list = within(await screen.findByRole("region", { name: "资料" }))
    const folderLink = await list.findByRole("link", { name: "技术文档" })
    expect(folderLink).toHaveAttribute("href", `/knowledge?path=${encodeURIComponent("技术文档")}`)
    expect(list.getByText("3 份")).toBeInTheDocument()
    expect(list.queryByRole("link", { name: "01" })).not.toBeInTheDocument()
    expect(list.queryByRole("link", { name: "03" })).not.toBeInTheDocument()

    expect(list.getByRole("link", { name: "零散5" })).toBeInTheDocument()
    expect(list.queryByRole("link", { name: "零散6" })).not.toBeInTheDocument()
    expect(list.getByText(/还有 2 份文档/)).toBeInTheDocument()
    expect(list.getByRole("link", { name: "在知识库查看全部" })).toHaveAttribute("href", "/knowledge?path=%2F")
  })
})

describe("documents every conversation can use", () => {
  const menuOn = async (user: ReturnType<typeof userEvent.setup>, path: string) => {
    const row = await waitFor(() => { const link = document.querySelector(`[data-tree-path="${path}"]`); expect(link).not.toBeNull(); return link! })
    await user.pointer({ keys: "[MouseRight]", target: row })
    return within(await screen.findByRole("menu", { name: "目录操作" }))
  }

  it("explains what sharing means before turning it on, marks the entry and turns it off again", async () => {
    const { put, state } = backend()
    state.shared = ["手册.md"]
    const { user } = mount(null, "/knowledge")
    await user.click((await menuOn(user, "资料")).getByRole("menuitem", { name: "所有对话可用…" }))
    const dialog = within(await screen.findByRole("dialog", { name: "所有对话可用" }))
    expect(dialog.getByText(/这个文件夹里的文档，包括以后新增的.*给别人的回复/)).toBeInTheDocument()
    expect(await dialog.findByRole("note")).toHaveTextContent("内容可能直接发给对方")
    expect(put).not.toHaveBeenCalled()
    await user.click(dialog.getByRole("button", { name: "打开" }))
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/knowledge/shared", { paths: ["手册.md", "资料"] }))
    expect(await screen.findByLabelText("所有对话可用")).toBeInTheDocument()

    await user.click((await menuOn(user, "资料")).getByRole("menuitem", { name: "取消所有对话可用" }))
    await waitFor(() => expect(put).toHaveBeenLastCalledWith("/api/knowledge/shared", { paths: ["手册.md"] }))
    await waitFor(() => expect(screen.queryByLabelText("所有对话可用")).not.toBeInTheDocument())
  })

  it.each([
    ["a Stand", { kind: "stand", name: "客服", path: "客服", id: "s1" }], ["memory", { kind: "folder", name: "memory", path: "memory" }],
    ["instructions", { kind: "file", name: "AGENTS.md", path: "AGENTS.md" }], ["something inside a shared folder", { kind: "folder", name: "里面", path: "公开/里面" }],
  ] as [string, TreeEntry][])("is not offered for %s", async (_name, entry) => {
    const { state } = backend()
    state.entries = [entry]
    state.shared = ["公开"]
    const { user } = mount(null, "/knowledge")
    const menu = await menuOn(user, entry.path)
    expect(menu.getByRole("menuitem", { name: "复制路径" })).toBeInTheDocument()
    expect(menu.queryByRole("menuitem", { name: /所有对话可用/ })).not.toBeInTheDocument()
  })
})

describe("where a document comes from", () => {
  const version = (over: Partial<KnowledgeVersion>): KnowledgeVersion => ({ commit_sha: "c1", committed_at: "2020-12-16T02:00:00Z", author: "owner", summary: "新建", ...over })
  const byStand = version({ commit_sha: "c2", author: "stand", summary: "采纳建议：群里定的", proposal: { ...proposal, status: "applied", stand_name: "客服", conversation: "产品群", subscription_id: "sub-1", reason: "群里定的" } })

  it("says who added it, and which Stand changed it, where and why", async () => {
    const { state } = backend({ status: "applied" })
    state.origin = { created: version({ summary: "导入" }), updated: byStand }
    const { user } = mount(null, "/knowledge?path=" + encodeURIComponent("资料/值班.md"))
    const origin = within(await screen.findByRole("region", { name: "出处" }))
    expect(origin.getByText(/^你导入 · /)).toBeInTheDocument()
    expect(origin.getByText(/^客服 最近改过，你批准 · /)).toBeInTheDocument()
    expect(origin.getByText(/来自对话/)).toHaveTextContent("来自对话 产品群：群里定的")
    expect(origin.getByRole("link", { name: "产品群" })).toHaveAttribute("href", "/subscriptions/sub-1")
    await user.click(screen.getByRole("button", { name: "历史" }))
    expect(await screen.findByText("客服 · 本人批准")).toBeInTheDocument()
  })

  it("does not claim to know who wrote what was only picked up afterwards", async () => {
    const { state } = backend({ status: "applied" })
    state.origin = { created: version({ author: "cc-stand" }), updated: version({ author: "cc-stand" }) }
    mount(null, "/knowledge?path=" + encodeURIComponent("资料/值班.md"))
    expect(await screen.findByText("小王")).toBeInTheDocument()
    expect((await screen.findByRole("region", { name: "出处" })).textContent).toBe("")
  })

  it("names the author in 动态 unless the file changed outside since", async () => {
    const { state } = backend({ status: "applied" })
    const at = (path: string, modified_at: string) => ({ path, name: path, modified_at })
    state.recent = [at("a.md", "2020-12-16T02:00:00.900Z"), at("b.md", "2020-12-16T02:00:00Z"), at("c.md", "2020-12-17T02:00:00Z"), at("d.md", "2020-12-16T02:00:00Z")]
    state.changes = { "a.md": byStand, "b.md": version({}), "c.md": version({}) }
    mount(null, "/knowledge")
    expect(await screen.findByRole("link", { name: /^a.*客服 改的：群里定的/ })).toBeInTheDocument()
    expect(screen.getByRole("link", { name: /^b.*你改的/ })).toBeInTheDocument()
    expect(screen.getByRole("link", { name: /^c/ })).not.toHaveTextContent("你改的")
    expect(screen.getByRole("link", { name: /^d/ })).not.toHaveTextContent("·")
  })
})

describe("manual knowledge update after editing a reply draft", () => {
  it("stays hidden when the draft was not edited, and triggers distill-draft on click after edit", async () => {
    const { post } = backend()
    mount(<DraftBubble item={draft} />)
    expect(await screen.findByText("小王。")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "同时更新知识" })).not.toBeInTheDocument()
    cleanup()

    const edited = {
      ...draft,
      action_plan: { plan_id: "plan-2", supersedes_plan_id: "plan-1", actions: [{ action_id: "a1", type: "reply", content: "本周值班改成了小李。" }] },
      action_plan_history: [{ plan: draft.action_plan!, replaced_at: "2026-12-16T08:02:00Z" }],
    } as unknown as InboxItem
    const { user, router } = mount(<DraftBubble item={edited} />)
    const btn = await screen.findByRole("button", { name: "同时更新知识" })
    expect(btn).toBeInTheDocument()
    expect(post).not.toHaveBeenCalledWith("/api/knowledge/distill-draft", expect.anything())

    await user.click(btn)
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/distill-draft", { item_id: "round-1" }))
    expect(await screen.findByRole("button", { name: "已交给 Stand 整理" })).toBeDisabled()

    const toastCall = vi.mocked(toast.success).mock.calls.find(([msg]) => typeof msg === "string" && msg.includes("知识更新建议"))
    const action = (toastCall?.[1] as { action?: { label: string; onClick: () => void } } | undefined)?.action
    expect(action?.label).toBe("去查看")
    action!.onClick()
    await waitFor(() => expect(router.state.location.pathname).toBe("/stand-chats/root"))
  })

  it("walks supersedes_plan_id chain, ignores continue_turn progress replies, and detects edits on secondary reply actions", async () => {
    backend()

    // continue_turn 进度回复 -> 最终回复（无本人改稿）不应出现「同时更新知识」
    const progressTurn = {
      ...draft,
      action_plan: { plan_id: "plan-final", actions: [{ action_id: "a2", type: "reply", content: "最终回复。" }] },
      action_plan_history: [
        { plan: { plan_id: "plan-prog", continue_turn: true, actions: [{ action_id: "a1", type: "reply", content: "正在查…" }] }, replaced_at: "2026-12-16T08:01:00Z" },
      ],
    } as unknown as InboxItem
    mount(<DraftBubble item={progressTurn} />)
    expect(await screen.findByText("最终回复。")).toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "同时更新知识" })).not.toBeInTheDocument()
    cleanup()

    // 前置 reaction + 多条回复中修改了第二条回复：沿 supersedes_plan_id 链准确识别
    const multiReplyEdited = {
      ...draft,
      action_plan: {
        plan_id: "plan-3",
        supersedes_plan_id: "plan-2",
        actions: [
          { action_id: "a1", type: "reply", content: "第一条不变。" },
          { action_id: "a2", type: "reply", content: "第二条已修改。" },
        ],
      },
      action_plan_history: [
        { plan: { plan_id: "plan-1", actions: [{ action_id: "r1", type: "react", emoji: "👍" }] }, replaced_at: "2026-12-16T08:01:00Z" },
        {
          plan: {
            plan_id: "plan-2",
            actions: [
              { action_id: "a1", type: "reply", content: "第一条不变。" },
              { action_id: "a2", type: "reply", content: "第二条原稿。" },
            ],
          },
          replaced_at: "2026-12-16T08:02:00Z",
        },
      ],
    } as unknown as InboxItem
    expect(editedReplyDiff(progressTurn)).toBe(false)
    expect(editedReplyDiff(multiReplyEdited)).toBe(true)
    mount(<DistillDraftButton item={multiReplyEdited} />)
    expect(await screen.findByRole("button", { name: "同时更新知识" })).toBeInTheDocument()
  })
})

describe("document-change CC dialog (#38)", () => {
  it("creates, pauses, edits prompt (preserving draft on failure), and deletes a document-change CC from the document bar", async () => {
    const { post, put, del } = backend({ status: "applied" })
    const { user } = mount(null, "/knowledge?path=" + encodeURIComponent("资料/值班.md"))
    await user.click(await screen.findByRole("button", { name: "变化触发" }))
    const dialog = within(await screen.findByRole("dialog", { name: /文档变化触发/ }))
    await user.click(dialog.getByRole("button", { name: "添加 Stand 跟进" }))
    expect(dialog.getByRole("option", { name: "全局 Stand" })).toBeInTheDocument()
    await user.type(dialog.getByLabelText("变化时要做什么"), "值班调整后整理摘要")
    await user.click(dialog.getByRole("button", { name: "确定" }))
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/knowledge/doc-cc", {
      path: "资料/值班.md",
      stand_id: "root",
      prompt: "值班调整后整理摘要",
    }))
    expect(await dialog.findByText("监听中")).toBeInTheDocument()

    // 内联编辑交办说明：PUT 失败时保留编辑框与草稿，重试成功后关闭
    await user.click(dialog.getByRole("button", { name: "值班调整后整理摘要" }))
    const promptInput = dialog.getByRole("textbox", { name: "编辑交办说明" })
    await user.clear(promptInput)
    await user.type(promptInput, "新交办说明")
    const originalPut = put.getMockImplementation()!
    put.mockRejectedValueOnce(new ApiError(500, "保存失败"))
    await user.click(dialog.getByRole("button", { name: "保存" }))
    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("更新失败：保存失败"))
    expect(dialog.getByRole("textbox", { name: "编辑交办说明" })).toHaveValue("新交办说明")

    put.mockImplementation(originalPut)
    await user.click(dialog.getByRole("button", { name: "保存" }))
    await waitFor(() => expect(dialog.queryByRole("textbox", { name: "编辑交办说明" })).not.toBeInTheDocument())
    expect(await dialog.findByText("新交办说明")).toBeInTheDocument()

    await user.click(dialog.getByRole("button", { name: "暂停全局 Stand" }))
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/knowledge/doc-cc/cc_doc_1", { state: "paused" }))
    expect(await dialog.findByText("已暂停")).toBeInTheDocument()

    await user.click(dialog.getByRole("button", { name: "删除全局 Stand的文档触发" }))
    await waitFor(() => expect(del).toHaveBeenCalledWith("/api/knowledge/doc-cc/cc_doc_1"))
  })
})
