import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, describe, expect, it, vi } from "vitest"
import { api, ApiError } from "@/api/client"
import type { CCRule } from "@/api/stands"
import type { Subscription } from "@/types/api"
import { ConversationCCPanel } from "./conversation-cc-panel"
import { folderError } from "./cc-labels"

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
  Link: ({ children, params, to: _to, ...rest }: { children: React.ReactNode; params?: { standId: string }; to: string }) => (
    <a href={`/stands/${params?.standId ?? ""}`} {...rest}>
      {children}
    </a>
  ),
}))
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

// Radix Switch 量尺寸要用 ResizeObserver，jsdom 没有
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

const stands = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "stand-1", name: "评审", path: "评审", parent_id: "root", cc_count: 1 },
  { id: "stand-2", name: "前端", path: "评审/前端", parent_id: "stand-1", cc_count: 0 },
]

const subscription = {
  id: "sub-1",
  name: "项目 群/聊",
  platform: "dingtalkdws",
  source: { type: "group", target: "g-1" },
  mode: "translate_private",
  send_policy: "approval",
  rules: "",
  execution_rules: "",
  reply_rules: "",
} as Subscription

const takeoverRule: CCRule = {
  id: "cc_take",
  stand_id: "stand-1",
  folder: "评审请求",
  takeover: true,
  state: "active",
  source: { kind: "conversation", ref: "sub-1" },
  prompt: "帮我看",
  boundary: { send_policy: "auto" },
  created_by: "user",
  created_at: 100,
}

function mount(rules: CCRule[]) {
  vi.spyOn(api, "get").mockImplementation(async (path: string) => {
    if (path.startsWith("/api/stands")) return { stands }
    if (path.startsWith("/api/cc")) return { cc: rules }
    throw new Error(`unexpected GET ${path}`)
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <ConversationCCPanel subscription={subscription} />
    </QueryClientProvider>,
  )
  return client
}

async function waitStands() {
  await screen.findByRole("option", { name: "前端（评审/前端）" })
}

describe("ConversationCCPanel", () => {
  it("creates a takeover CC that inherits the conversation trigger", async () => {
    const put = vi.spyOn(api, "put").mockImplementation(async (_path, body) => body)
    mount([])
    const user = userEvent.setup()
    expect(await screen.findByText("按原来的方式处理")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "交给 Stand…" }))
    await waitStands()
    expect(screen.getByLabelText("工作子目录")).toHaveValue("项目-群-聊")
    await user.selectOptions(screen.getByLabelText("交给哪个 Stand"), "stand-1")
    await user.type(screen.getByLabelText("交办说明"), "  整理评审  ")
    await user.click(screen.getByRole("button", { name: "保存" }))

    expect(put).toHaveBeenCalledTimes(1)
    const [path, body] = put.mock.calls[0] as [string, CCRule]
    expect(path).toBe(`/api/cc/${encodeURIComponent(body.id)}`)
    expect(body.id).toMatch(/^cc_/)
    expect(body).toEqual({
      id: body.id,
      stand_id: "stand-1",
      folder: "项目-群-聊",
      takeover: true,
      state: "active",
      source: { kind: "conversation", ref: "sub-1" },
      when: undefined,
      prompt: "整理评审",
      boundary: undefined,
    })
  })

  it("edits a takeover CC keeping id and created fields", async () => {
    const put = vi.spyOn(api, "put").mockImplementation(async (_path, body) => body)
    mount([takeoverRule])
    const user = userEvent.setup()
    expect(await screen.findByRole("link", { name: "评审" })).toHaveAttribute("href", "/stands/stand-1")
    expect(screen.getByText("子目录：评审请求")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "修改" }))
    await waitStands()
    await user.clear(screen.getByLabelText("工作子目录"))
    await user.type(screen.getByLabelText("工作子目录"), "评审/")
    await user.click(screen.getByRole("switch", { name: "全部允许" }))
    await user.click(screen.getByRole("checkbox", { name: "撤回消息" }))
    await user.click(screen.getByRole("button", { name: "保存" }))

    const [path, body] = put.mock.calls[0] as [string, CCRule]
    expect(path).toBe("/api/cc/cc_take")
    expect(body).toMatchObject({
      id: "cc_take",
      created_by: "user",
      created_at: 100,
      takeover: true,
      folder: "评审",
      prompt: "帮我看",
      boundary: {
        send_policy: "auto",
        allowed_actions: ["reply", "react", "react_text", "unreact", "todo_create", "todo_update", "todo_done", "attachment"],
      },
    })
  })

  it("deletes the takeover CC after confirmation", async () => {
    const del = vi.spyOn(api, "delete").mockResolvedValue({ status: "ok" })
    mount([takeoverRule])
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "撤销" }))
    expect(del).not.toHaveBeenCalled()
    await user.click(screen.getByRole("button", { name: "确认撤销" }))
    expect(del).toHaveBeenCalledWith("/api/cc/cc_take")
  })

  it("pauses a CC by writing state paused", async () => {
    const put = vi.spyOn(api, "put").mockImplementation(async (_path, body) => body)
    mount([takeoverRule])
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "暂停" }))
    expect(put).toHaveBeenCalledWith("/api/cc/cc_take", { ...takeoverRule, state: "paused" })
  })

  it("shows 409 as the conversation already being handed over", async () => {
    vi.spyOn(api, "put").mockRejectedValue(new ApiError(409, "source already has a takeover cc: cc_x"))
    mount([])
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "交给 Stand…" }))
    await waitStands()
    await user.selectOptions(screen.getByLabelText("交给哪个 Stand"), "stand-1")
    await user.click(screen.getByRole("button", { name: "保存" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("这个对话已经交给了别的 Stand")
  })

  it("shows backend 400 messages", async () => {
    vi.spyOn(api, "put").mockRejectedValue(new ApiError(400, "invalid cc: folder is required"))
    mount([])
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "交给 Stand…" }))
    await waitStands()
    await user.selectOptions(screen.getByLabelText("交给哪个 Stand"), "stand-1")
    await user.click(screen.getByRole("button", { name: "保存" }))
    expect(await screen.findByRole("alert")).toHaveTextContent("invalid cc: folder is required")
  })

  it("requires a trigger for a stacked CC", async () => {
    const put = vi.spyOn(api, "put").mockImplementation(async (_path, body) => body)
    mount([])
    const user = userEvent.setup()
    await user.click(await screen.findByRole("button", { name: "加一条 CC" }))
    await waitStands()
    const dialog = screen.getByRole("dialog")
    expect(within(dialog).queryByRole("switch", { name: "沿用对话的触发条件" })).toBeNull()
    expect(screen.getByLabelText("工作子目录")).toHaveValue("项目-群-聊-叠加")
    await user.selectOptions(screen.getByLabelText("交给哪个 Stand"), "root")
    await user.click(screen.getByRole("button", { name: "保存" }))
    expect(screen.getByText("至少选一个触发范围或填写关键词")).toBeInTheDocument()
    expect(put).not.toHaveBeenCalled()

    await user.type(screen.getByLabelText("触发关键词"), "评审; 上线")
    await user.click(screen.getByRole("button", { name: "保存" }))
    const body = put.mock.calls[0][1] as CCRule
    expect(body.takeover).toBeUndefined()
    expect(body.stand_id).toBe("root")
    expect(body.when).toEqual({ trigger_keywords: ["评审", "上线"] })
  })

  it("lists stacked CCs with their trigger summary", async () => {
    mount([
      {
        id: "cc_s",
        stand_id: "stand-2",
        folder: "上线",
        state: "paused",
        source: { kind: "conversation", ref: "sub-1" },
        when: { trigger_scope: "all", trigger_keywords: ["上线"] },
        boundary: { allowed_actions: [] },
      },
    ])
    expect(await screen.findByText("触发：所有人的消息 · 含 上线")).toBeInTheDocument()
    expect(screen.getByText("已暂停")).toBeInTheDocument()
    expect(screen.getByText(/只整理信息/)).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "恢复" })).toBeInTheDocument()
  })
})

describe("folderError", () => {
  it("rejects absolute, parent and nested-Stand paths", () => {
    expect(folderError("/a", "stand-1", stands)).not.toBe("")
    expect(folderError("a/../b", "stand-1", stands)).not.toBe("")
    expect(folderError(".stand/x", "stand-1", stands)).not.toBe("")
    expect(folderError("前端/记录", "stand-1", stands)).toContain("前端")
    expect(folderError("评审/x", "root", stands)).toContain("评审")
    expect(folderError("记录", "stand-1", stands)).toBe("")
  })
})
