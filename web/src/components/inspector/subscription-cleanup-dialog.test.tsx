import * as React from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from "vitest"
import { ApiError, api } from "@/api/client"
import { queryKeys } from "@/api/queries"
import type { CleanupJob, Config, Subscription, SubscriptionCleanupPreview } from "@/types/api"
import { TooltipProvider } from "@/components/ui/tooltip"
import { useAppStore } from "@/stores/app-store"
import { SubscriptionInspector } from "./subscription-inspector"
import { SubscriptionCleanupDialog } from "./subscription-cleanup-dialog"

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
  Link: ({ children }: { children: React.ReactNode }) => <a>{children}</a>,
}))
vi.mock("@/components/sidebar/add-subscription-dialog", () => ({ AddSubscriptionDialog: () => null }))

const subscription = { id: "synthetic /订阅", name: "合成订阅" }
const path = `/api/subscriptions/${encodeURIComponent(subscription.id)}/cleanup`
const categories: SubscriptionCleanupPreview["categories"] = [
  { id: "messages", label: "消息记录", description: "清理本地消息正文" },
  { id: "processing", label: "处理记录", description: "清理处理历史" },
  { id: "memory", label: "记忆", description: "清理本地记忆与审计" },
  { id: "attachments", label: "附件", description: "清理本地附件" },
  { id: "agent_sessions", label: "Agent 会话", description: "清理专属会话" },
  { id: "backups", label: "备份", description: "清理本地备份" },
]
const preview: SubscriptionCleanupPreview = {
  subscription_id: subscription.id,
  preview_token: "synthetic-preview",
  categories,
  requires_restart: false,
  restart_available: true,
  warnings: [],
  blockers: [],
}
const queued: CleanupJob = {
  id: "job /合成",
  subscription_id: subscription.id,
  categories: ["messages"],
  status: "queued",
  requires_restart: false,
}
const completed: CleanupJob = {
  ...queued,
  status: "completed",
  results: [{ category: "messages", status: "completed", message: "本地消息已清理" }],
}
let client: QueryClient
let get: MockInstance<typeof api.get>
let post: MockInstance<typeof api.post>

beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: 3 } } })
  get = vi.spyOn(api, "get").mockImplementation(async (url) => {
    if (url === path) return preview
    if (url === `${path}/${encodeURIComponent(queued.id)}`) return queued
    throw new Error(`Unexpected GET: ${url}`)
  })
  post = vi.spyOn(api, "post").mockResolvedValue(queued)
})
afterEach(() => {
  cleanup()
  client.clear()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function Harness({ sub = subscription }: { sub?: typeof subscription }) {
  const [open, setOpen] = React.useState(true)
  return <>
    <button onClick={() => setOpen(true)}>打开清理</button>
    <SubscriptionCleanupDialog subscription={sub} open={open} onOpenChange={setOpen} />
  </>
}
function mount(sub = subscription) {
  const element = (next: typeof subscription) => <QueryClientProvider client={client}><Harness sub={next} /></QueryClientProvider>
  const result = render(element(sub))
  return { ...result, switchSubscription: (next: typeof subscription) => result.rerender(element(next)) }
}
async function ready() {
  await screen.findByRole("checkbox", { name: "消息记录" })
}
async function tick(ms = 2_000) {
  await act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await act(async () => { await vi.advanceTimersByTimeAsync(1) })
}

describe("SubscriptionCleanupDialog", () => {
  it("places cleanup next to deletion, preserves delete confirmation and closes on subscription switch", async () => {
    const user = userEvent.setup()
    const sub = {
      ...subscription, platform: "dingtalkdws", source: { type: "group", target: "synthetic-group" },
      mode: "translate_private", send_policy: "approval", rules: "", execution_rules: "", reply_rules: "",
    } as Subscription
    vi.spyOn(api, "getWithMeta").mockResolvedValue({ body: { runtime: {}, agents: {}, platforms: {}, subscriptions: [] } as unknown as Config, etag: null })
    Element.prototype.scrollIntoView = vi.fn()
    useAppStore.setState({ inspectorOpen: true })
    const element = (value: Subscription) => <QueryClientProvider client={client}><TooltipProvider>
      <SubscriptionInspector subscription={value} />
    </TooltipProvider></QueryClientProvider>
    const mounted = render(element(sub))
    await user.click(screen.getByRole("button", { name: "高级配置" }))
    const remove = screen.getByRole("button", { name: "删除订阅" })
    expect(remove.parentElement).toContainElement(screen.getByRole("button", { name: "清理记录" }))
    await user.click(remove)
    expect(screen.getByText("删除后该订阅的消息将不再被处理，确认删除？")).toBeVisible()
    await user.click(screen.getByRole("button", { name: "取消" }))
    await user.click(screen.getByRole("button", { name: "清理记录" }))
    await ready()
    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    mounted.rerender(element({ ...sub, id: "synthetic-other", name: "另一合成订阅" }))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(post).not.toHaveBeenCalled()
  })

  it("starts empty, supports individual/all/inverse selection and shows the destructive scope", async () => {
    const user = userEvent.setup()
    mount()
    await ready()
    expect(screen.getByText("订阅：合成订阅")).toBeVisible()
    expect(screen.getByText(/不会删除订阅或钉钉原始记录。清理不可恢复，共享外部资料将保留/)).toBeVisible()
    expect(screen.getByRole("button", { name: "确认清理" })).toBeDisabled()
    expect(screen.getAllByRole("checkbox").every((box) => !(box as HTMLInputElement).checked)).toBe(true)
    for (const category of categories) {
      await user.click(screen.getByRole("checkbox", { name: category.label }))
      expect(screen.getByRole("checkbox", { name: category.label })).toBeChecked()
      await user.click(screen.getByRole("checkbox", { name: category.label }))
    }
    await user.click(screen.getByRole("button", { name: "全选清理类别" }))
    expect(screen.getAllByRole("checkbox").every((box) => (box as HTMLInputElement).checked)).toBe(true)
    await user.click(screen.getByRole("button", { name: "反选清理类别" }))
    expect(screen.getByRole("button", { name: "确认清理" })).toBeDisabled()
    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    await user.click(screen.getByRole("button", { name: "反选清理类别" }))
    expect(screen.getByRole("checkbox", { name: "消息记录" })).not.toBeChecked()
    expect(screen.getAllByRole("checkbox").filter((box) => (box as HTMLInputElement).checked)).toHaveLength(5)
    expect(screen.getByRole("button", { name: "确认清理" })).toBeEnabled()
    expect(post).not.toHaveBeenCalled()
  })

  it("requires a separate consent for interruption of all subscriptions and sends the frozen contract", async () => {
    const user = userEvent.setup()
    get.mockResolvedValue({ ...preview, requires_restart: true })
    post.mockResolvedValue(completed)
    const uuid = vi.spyOn(crypto, "randomUUID").mockReturnValue("00000000-0000-4000-8000-000000000001")
    mount()
    await ready()
    await user.click(screen.getByRole("button", { name: "全选清理类别" }))
    expect(screen.getByText("清理需要重启本机服务，全部订阅将短暂中断。")).toBeVisible()
    expect(screen.getByRole("button", { name: "确认清理" })).toBeDisabled()
    expect(uuid).not.toHaveBeenCalled()
    await user.click(screen.getByRole("checkbox", { name: "我同意必要的服务重启及全部订阅短暂中断" }))
    await user.click(screen.getByRole("button", { name: "确认清理" }))
    await screen.findByText("清理完成")
    expect(post).toHaveBeenCalledExactlyOnceWith(path, {
      categories: categories.map((category) => category.id), confirmed: true, allow_restart: true,
      preview_token: preview.preview_token, request_id: "00000000-0000-4000-8000-000000000001",
    })
    expect(uuid).toHaveBeenCalledTimes(1)
  })

  it.each([
    { blockers: ["另一个清理任务占用服务"], restart_available: true, reason: "另一个清理任务占用服务" },
    { blockers: [], restart_available: false, reason: "当前无法自动重启；清理需要支持自动重启的本机服务。" },
  ])("blocks unsafe submission: $reason", async ({ blockers, restart_available, reason }) => {
    const user = userEvent.setup()
    get.mockResolvedValue({ ...preview, blockers, restart_available, warnings: ["共享目录不属于此订阅，将保留"] })
    mount()
    await ready()
    await user.click(screen.getByRole("button", { name: "全选清理类别" }))
    expect(screen.getByText(reason)).toBeVisible()
    expect(screen.getByText("共享目录不属于此订阅，将保留")).toBeVisible()
    expect(screen.getByRole("button", { name: "确认清理" })).toBeDisabled()
    expect(post).not.toHaveBeenCalled()
  })

  it("fails closed on preview errors, including a failed refresh over cached preview", async () => {
    const user = userEvent.setup()
    get.mockRejectedValueOnce(new Error("预检暂不可用"))
    mount()
    expect(await screen.findByText("预检失败：预检暂不可用")).toBeVisible()
    expect(screen.getByRole("button", { name: "确认清理" })).toBeDisabled()
    await user.click(screen.getByRole("button", { name: "刷新预检" }))
    await ready()
    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    get.mockRejectedValueOnce(new Error("连接中断"))
    await user.click(screen.getByRole("button", { name: "刷新预检" }))
    await screen.findByText("预检失败：连接中断")
    expect(screen.getByRole("button", { name: "确认清理" })).toBeDisabled()
    expect(post).not.toHaveBeenCalled()
  })

  it("refreshes an expired preview and requires manual confirmation with a new request ID", async () => {
    const user = userEvent.setup()
    let resolve!: (value: SubscriptionCleanupPreview) => void
    get.mockResolvedValueOnce(preview).mockReturnValueOnce(new Promise((done) => { resolve = done }))
    post.mockRejectedValueOnce(new ApiError(409, "预检已过期或订阅配置已变化，请重新打开清理弹窗", { code: "cleanup_preview_expired" }))
    post.mockResolvedValue(completed)
    const uuid = vi.spyOn(crypto, "randomUUID")
      .mockReturnValueOnce("00000000-0000-4000-8000-000000000001")
      .mockReturnValueOnce("00000000-0000-4000-8000-000000000002")
    mount()
    await ready()
    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    await user.click(screen.getByRole("button", { name: "确认清理" }))
    await waitFor(() => expect(get).toHaveBeenCalledTimes(2))
    expect(await screen.findByText("预检已失效，请刷新后重新确认")).toBeVisible()
    expect(screen.queryByText(/提交结果待确认/)).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "重试提交" })).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "确认清理" })).toBeDisabled()
    expect(screen.getByRole("checkbox", { name: "消息记录" })).toBeEnabled()
    expect(client.getQueryData(queryKeys.subscriptionCleanupRequest(subscription.id))).toBeNull()

    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    await user.click(screen.getByRole("checkbox", { name: "记忆" }))
    await act(async () => resolve({ ...preview, preview_token: "refreshed-preview" }))
    await waitFor(() => expect(screen.getByRole("button", { name: "确认清理" })).toBeEnabled())
    expect(post).toHaveBeenCalledTimes(1)
    expect(uuid).toHaveBeenCalledTimes(1)

    await user.click(screen.getByRole("button", { name: "确认清理" }))
    await screen.findByText("清理完成")
    expect(post).toHaveBeenCalledTimes(2)
    expect(post.mock.calls[0][1]).toEqual({
      categories: ["messages"], confirmed: true, allow_restart: false,
      preview_token: preview.preview_token, request_id: "00000000-0000-4000-8000-000000000001",
    })
    expect(post).toHaveBeenLastCalledWith(path, {
      categories: ["memory"], confirmed: true, allow_restart: false,
      preview_token: "refreshed-preview", request_id: "00000000-0000-4000-8000-000000000002",
    })
    expect(uuid).toHaveBeenCalledTimes(2)
  })

  it.each([
    new TypeError("网络断开"),
    new ApiError(409, "预检已过期或订阅配置已变化，请重新打开清理弹窗"),
    new ApiError(409, "清理任务冲突", { code: "cleanup_conflict" }),
  ])("never retries POST automatically and preserves the request across remount for $message", async (error) => {
    const user = userEvent.setup()
    const uuid = vi.spyOn(crypto, "randomUUID")
    post.mockRejectedValueOnce(error)
    const mounted = mount()
    await ready()
    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    await user.click(screen.getByRole("button", { name: "确认清理" }))
    expect(await screen.findByText(`提交结果待确认：${error.message}`)).toBeVisible()
    expect(screen.queryByText("预检已失效，请刷新后重新确认")).not.toBeInTheDocument()
    expect(screen.getByRole("checkbox", { name: "消息记录" })).toBeDisabled()
    expect(post).toHaveBeenCalledTimes(1)
    get.mockResolvedValueOnce({ ...preview, preview_token: "refreshed-preview" })
    await user.click(screen.getByRole("button", { name: "关闭窗口" }))
    mounted.unmount()
    mount()
    await ready()
    expect(screen.getByRole("checkbox", { name: "消息记录" })).toBeChecked()
    await user.click(screen.getByRole("button", { name: "重试提交" }))
    await screen.findByText("清理任务已排队")
    expect(post).toHaveBeenCalledTimes(2)
    expect(post.mock.calls[1]).toEqual(post.mock.calls[0])
    expect(uuid).toHaveBeenCalledTimes(1)
  })

  it("restores an already completed job after a lost POST response without mistaking an older job for it", async () => {
    const user = userEvent.setup()
    get.mockResolvedValue({ ...preview, latest_job: { ...completed, id: "older-job" } })
    post.mockRejectedValueOnce(new Error("响应丢失"))
    mount()
    await screen.findByText("清理完成")
    await user.click(screen.getByRole("button", { name: "开始新的清理" }))
    await ready()
    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    await user.click(screen.getByRole("button", { name: "确认清理" }))
    await screen.findByText("提交结果待确认：响应丢失")
    await user.click(screen.getByRole("button", { name: "刷新预检" }))
    expect(screen.queryByText("清理完成")).not.toBeInTheDocument()
    get.mockResolvedValue({ ...preview, latest_job: completed })
    await user.click(screen.getByRole("button", { name: "刷新预检" }))
    await screen.findByText("清理完成")
    expect(post).toHaveBeenCalledTimes(1)
    await user.click(screen.getByRole("button", { name: "开始新的清理" }))
    await ready()
    expect(screen.getByRole("checkbox", { name: "消息记录" })).not.toBeChecked()
    await user.click(screen.getByRole("checkbox", { name: "记忆" }))
    post.mockResolvedValue({ ...completed, id: "next-job" })
    await user.click(screen.getByRole("button", { name: "确认清理" }))
    await screen.findByText("清理完成")
    expect(post.mock.calls[1][1]).not.toEqual(post.mock.calls[0][1])
  })

  it("guards double submission while POST is pending", async () => {
    let resolve!: (job: CleanupJob) => void
    post.mockReturnValue(new Promise((done) => { resolve = done }))
    mount()
    await ready()
    fireEvent.click(screen.getByRole("checkbox", { name: "消息记录" }))
    const confirm = screen.getByRole("button", { name: "确认清理" })
    fireEvent.click(confirm)
    fireEvent.click(confirm)
    await waitFor(() => expect(post).toHaveBeenCalledTimes(1))
    await act(async () => resolve(queued))
    await screen.findByText("清理任务已排队")
  })

  it("polls queued -> disconnected -> completed every 2s without another POST", async () => {
    mount()
    await ready()
    vi.useFakeTimers()
    fireEvent.click(screen.getByRole("checkbox", { name: "消息记录" }))
    fireEvent.click(screen.getByRole("button", { name: "确认清理" }))
    await tick(10)
    expect(screen.getByText("清理任务已排队")).toBeVisible()
    get.mockRejectedValueOnce(new TypeError("Failed to fetch"))
    await tick()
    expect(screen.getByText(/连接恢复中，将继续查询后台任务/)).toBeVisible()
    expect(screen.queryByText("清理失败")).not.toBeInTheDocument()
    get.mockResolvedValue(completed)
    await tick()
    expect(screen.getByText("清理完成")).toBeVisible()
    expect(screen.getByText("本地消息已清理")).toBeVisible()
    const reads = get.mock.calls.length
    await tick(6_000)
    expect(get).toHaveBeenCalledTimes(reads)
    expect(post).toHaveBeenCalledTimes(1)
    expect(get).toHaveBeenCalledWith(`${path}/${encodeURIComponent(queued.id)}`)
  })

  it.each(["queued", "running"] as const)("keeps polling %s with the window closed, then restores latest_job on reopen", async (status) => {
    vi.useFakeTimers()
    const activeJob = { ...queued, status }
    get.mockImplementation(async (url) => url === path ? { ...preview, latest_job: activeJob } : activeJob)
    mount()
    await tick(10)
    expect(screen.getByText(status === "queued" ? "清理任务已排队" : "正在后台清理")).toBeVisible()
    fireEvent.click(screen.getByRole("button", { name: "关闭（后台继续）" }))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    get.mockImplementation(async (url) => url === path ? { ...preview, latest_job: completed } : completed)
    await tick()
    expect(client.getQueryData(queryKeys.subscriptionCleanupJob(subscription.id, queued.id))).toEqual(completed)
    fireEvent.click(screen.getByRole("button", { name: "打开清理" }))
    await tick(10)
    expect(screen.getByText("清理完成")).toBeVisible()
    expect(post).not.toHaveBeenCalled()
  })

  it.each(["partial", "failed"] as const)("shows %s results, retained reasons, warnings and error", async (status) => {
    get.mockResolvedValue({ ...preview, latest_job: {
      ...queued, status, error: "部分目录无法清理", warnings: ["请检查本地目录访问状态"], results: [
        { category: "messages", status: "completed", message: "正文已删除" },
        { category: "attachments", status: "partial", message: "共享外部资料保留" },
        { category: "agent_sessions", status: "skipped", message: "外部 Agent 历史保留" },
        { category: "backups", status: "failed", message: "备份目录仍被占用" },
      ],
    } })
    mount()
    expect(await screen.findByText(status === "partial" ? "部分清理完成" : "清理失败", { selector: "[role=status]" })).toBeVisible()
    for (const text of ["正文已删除", "部分清理", "已保留", "共享外部资料保留", "备份目录仍被占用", "部分目录无法清理", "请检查本地目录访问状态"]) {
      expect(screen.getByText(text)).toBeVisible()
    }
    expect(post).not.toHaveBeenCalled()
  })

  it("resets draft selection on close and isolates late results when switching subscriptions", async () => {
    const user = userEvent.setup()
    const mounted = mount()
    await ready()
    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    await user.click(screen.getByRole("button", { name: "关闭窗口" }))
    await user.click(screen.getByRole("button", { name: "打开清理" }))
    await ready()
    expect(screen.getByRole("checkbox", { name: "消息记录" })).not.toBeChecked()
    let resolve!: (job: CleanupJob) => void
    post.mockReturnValue(new Promise((done) => { resolve = done }))
    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    await user.click(screen.getByRole("button", { name: "确认清理" }))
    const other = { id: "synthetic-other", name: "另一合成订阅" }
    get.mockResolvedValue({ ...preview, subscription_id: other.id, preview_token: "other-token" })
    mounted.switchSubscription(other)
    await ready()
    await act(async () => resolve(completed))
    expect(screen.getByText("订阅：另一合成订阅")).toBeVisible()
    expect(screen.queryByText("清理完成")).not.toBeInTheDocument()
    expect(screen.getByRole("checkbox", { name: "消息记录" })).not.toBeChecked()
    expect(screen.getByRole("button", { name: "确认清理" })).toBeDisabled()
  })

  it("requires a new explicit selection and a new UUID to start a subsequent task", async () => {
    const user = userEvent.setup()
    post.mockResolvedValue(completed)
    const uuid = vi.spyOn(crypto, "randomUUID")
    mount()
    await ready()
    await user.click(screen.getByRole("checkbox", { name: "消息记录" }))
    await user.click(screen.getByRole("button", { name: "确认清理" }))
    await screen.findByText("清理完成")
    await user.click(screen.getByRole("button", { name: "开始新的清理" }))
    await ready()
    expect(screen.getByRole("button", { name: "确认清理" })).toBeDisabled()
    expect(uuid).toHaveBeenCalledTimes(1)
    await user.click(screen.getByRole("checkbox", { name: "记忆" }))
    await user.click(screen.getByRole("button", { name: "确认清理" }))
    await waitFor(() => expect(post).toHaveBeenCalledTimes(2))
    expect(uuid).toHaveBeenCalledTimes(2)
    expect(post.mock.calls[0][1]).not.toEqual(post.mock.calls[1][1])
  })
})
