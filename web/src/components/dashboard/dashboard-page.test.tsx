import { cleanup, fireEvent, render, screen, within } from "@testing-library/react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

const {
  useInbox,
  useSubscriptions,
  useDismissAll,
  useBlockedInbox,
  useBatchRetryActionPlans,
  useBatchDismissItems,
} = vi.hoisted(() => ({
  useInbox: vi.fn(),
  useSubscriptions: vi.fn(),
  useDismissAll: vi.fn(),
  useBlockedInbox: vi.fn(),
  useBatchRetryActionPlans: vi.fn(),
  useBatchDismissItems: vi.fn(),
}))

const navigate = vi.hoisted(() => vi.fn())

vi.mock("@/api/queries", () => ({
  useInbox,
  useSubscriptions,
  useDismissAll,
  useBlockedInbox,
  useBatchRetryActionPlans,
  useBatchDismissItems,
}))
vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  useNavigate: () => navigate,
  useParams: () => ({}),
}))
vi.mock("@/components/sidebar/sidebar", () => ({ Sidebar: () => null }))
vi.mock("@/components/dashboard/inbox-card", () => ({
  SubscriptionCard: ({ subscription, temporary }: { subscription: { name: string }; temporary?: boolean }) => (
    <div data-testid="subscription-card" data-temporary={temporary}>{subscription.name}</div>
  ),
}))
vi.mock("@/components/dashboard/onboarding-panel", () => ({
  OnboardingPanel: () => <div data-testid="onboarding-panel" />,
}))
vi.mock("sonner", () => ({ toast: { success: vi.fn(), warning: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

import type { BlockedInboxEntry, InboxItem, Subscription } from "@/types/api"
import { useAppStore } from "@/stores/app-store"
import { DashboardPage } from "@/components/dashboard/dashboard-page"

function inboxItem(overrides: Partial<InboxItem> = {}): InboxItem {
  return {
    id: "round-failed",
    revision: 1,
    subscription_id: "sub-1",
    subscription: "SVIP 支持群",
    status: "failed",
    created_at: "2026-08-16T10:00:00+08:00",
    updated_at: "2026-08-16T10:00:01+08:00",
    message: {
      id: "m-1",
      open_message_id: "m-1",
      sender: "A",
      sender_open_id: "open-a",
      content: "报价是多少",
    },
    source: { type: "group", target: "cid-1" },
    mode: "translate_with_source",
    send_policy: "auto",
    ...overrides,
  }
}

function blockedEntry(overrides: Partial<BlockedInboxEntry> = {}): BlockedInboxEntry {
  return {
    id: "round-blocked-1",
    subscription_id: "sub-1",
    subscription: "SVIP 支持群",
    status: "processing",
    delivery_state: "uncertain",
    error: "dws timeout",
    age_seconds: 7200,
    suggested_action: "reconcile",
    ...overrides,
  }
}

const subscription: Subscription = {
  id: "sub-1",
  name: "SVIP 支持群",
  platform: "dingtalkdws",
  source: { type: "group", target: "cid-1" },
  mode: "translate_with_source",
  send_policy: "auto",
  enabled: true,
} as Subscription

function renderDashboard(opts: {
  inbox?: InboxItem[]
  subscriptions?: Subscription[]
  blocked?: BlockedInboxEntry[]
  retry?: (ids: string[], opts: { onSuccess: (data: unknown) => void }) => void
}) {
  useInbox.mockReturnValue({ data: opts.inbox ?? [], isLoading: false })
  useSubscriptions.mockReturnValue({ data: opts.subscriptions ?? [subscription], isLoading: false })
  useDismissAll.mockReturnValue({ mutate: vi.fn(), isPending: false })
  useBlockedInbox.mockReturnValue({ data: opts.blocked ?? [], isLoading: false })
  useBatchRetryActionPlans.mockReturnValue({
    mutate: opts.retry ?? vi.fn(),
    isPending: false,
  })
  useBatchDismissItems.mockReturnValue({ mutate: vi.fn(), isPending: false })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <DashboardPage />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  useAppStore.setState({ statusFilter: "all", sendPolicyFilter: "all" })
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe("DashboardPage blocked filter", () => {
  it("shows the blocked chip count from the blocked API, not item status", () => {
    // 1 条 failed（状态维度）+ 2 条阻塞（投递维度，其中 1 条 item 状态是 processing）。
    renderDashboard({
      inbox: [inboxItem()],
      blocked: [
        blockedEntry(),
        blockedEntry({ id: "round-blocked-2", delivery_state: "sending", suggested_action: "restart" }),
      ],
    })

    const blockedChip = screen.getByRole("option", { name: /阻塞/ })
    expect(blockedChip).toHaveTextContent("2")
    const failedChip = screen.getByRole("option", { name: /失败/ })
    expect(failedChip).toHaveTextContent("1")
  })

  it("switching to the blocked filter shows the blocked panel instead of subscription cards", () => {
    renderDashboard({
      inbox: [inboxItem()],
      blocked: [blockedEntry()],
    })

    // 默认全部视图：失败条目以订阅卡片呈现。
    expect(screen.queryByText("先核对远端结果")).not.toBeInTheDocument()

    fireEvent.change(screen.getByRole("combobox", { name: "消息处理状态筛选" }), { target: { value: "blocked" } })

    expect(screen.getByText("先核对远端结果")).toBeInTheDocument()
    expect(screen.getByText("dws timeout")).toBeInTheDocument()
    expect(screen.getByRole("checkbox", { name: "全选阻塞条目" })).toBeInTheDocument()
    // 阻塞视图不显示“全部忽略”快捷入口。
    expect(screen.queryByRole("button", { name: "全部忽略" })).not.toBeInTheDocument()
  })

  it("batch retry is usable inside the blocked filter view", () => {
    const retry = vi.fn()
    renderDashboard({
      blocked: [
        blockedEntry({ id: "round-ok", delivery_state: "failed", status: "failed", suggested_action: "retry" }),
        blockedEntry({ id: "round-rejected" }),
      ],
      retry: (ids, opts) => {
        retry(ids)
        opts.onSuccess({
          retried: 1,
          results: [
            { id: "round-ok", ok: true },
            { id: "round-rejected", ok: false, reason: "unknown delivery state" },
          ],
        })
      },
    })

    fireEvent.change(screen.getByRole("combobox", { name: "消息处理状态筛选" }), { target: { value: "blocked" } })
    fireEvent.click(screen.getByRole("checkbox", { name: "全选阻塞条目" }))
    fireEvent.click(screen.getByRole("button", { name: /批量重试（2）/ }))

    expect(retry).toHaveBeenCalledWith(["round-ok", "round-rejected"])
  })

  it("switching back to 全部 hides the blocked panel", () => {
    renderDashboard({
      inbox: [inboxItem()],
      blocked: [blockedEntry()],
    })

    fireEvent.change(screen.getByRole("combobox", { name: "消息处理状态筛选" }), { target: { value: "blocked" } })
    expect(screen.getByText("先核对远端结果")).toBeInTheDocument()

    fireEvent.change(screen.getByRole("combobox", { name: "消息处理状态筛选" }), { target: { value: "all" } })
    expect(screen.queryByText("先核对远端结果")).not.toBeInTheDocument()
  })
})

describe("DashboardPage send_policy filter", () => {
  it("narrows subscription cards by the selected send policy", () => {
    const approvalSub = { ...subscription, id: "sub-approval", name: "审批群", send_policy: "approval" as const }
    const autoSub = { ...subscription, id: "sub-auto", name: "自动群", send_policy: "auto" as const }
    useSubscriptions.mockReturnValue({ data: [approvalSub, autoSub], isLoading: false })
    useInbox.mockReturnValue({
      data: [
        inboxItem({ id: "i-approval", subscription_id: "sub-approval", status: "failed" }),
        inboxItem({ id: "i-auto", subscription_id: "sub-auto", status: "failed" }),
      ],
      isLoading: false,
    })
    useDismissAll.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useBlockedInbox.mockReturnValue({ data: [], isLoading: false })
    useBatchRetryActionPlans.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useBatchDismissItems.mockReturnValue({ mutate: vi.fn(), isPending: false })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <DashboardPage />
      </QueryClientProvider>,
    )

    // 默认两份订阅卡片都在。
    expect(screen.getAllByTestId("subscription-card")).toHaveLength(2)

    const policyGroup = screen.getByRole("radiogroup", { name: "发送策略筛选" })
    fireEvent.click(within(policyGroup).getByRole("radio", { name: /替我审批/ }))

    // 只剩 send_policy=auto 的订阅；approval 被收窄掉。
    const cards = screen.getAllByTestId("subscription-card")
    expect(cards).toHaveLength(1)
    expect(cards[0]).toHaveTextContent("自动群")
  })

  it("empty state names the active send policy filter instead of 一切正常", () => {
    // 唯一订阅是 auto 策略；筛「请求批准」后工作台收窄为空。
    renderDashboard({ inbox: [inboxItem({ status: "failed" })] })

    const policyGroup = screen.getByRole("radiogroup", { name: "发送策略筛选" })
    fireEvent.click(within(policyGroup).getByRole("radio", { name: /请求批准/ }))

    // 不能再报「一切正常」误导用户全局无待办，要点名当前策略筛选。
    expect(screen.queryByText("一切正常")).not.toBeInTheDocument()
    expect(screen.getByText("没有匹配的消息")).toBeInTheDocument()
    expect(screen.getByText(/当前发送策略筛选为「请求批准」/)).toBeInTheDocument()
    expect(screen.getByText(/其它策略下可能仍有待办/)).toBeInTheDocument()
  })
})

describe("DashboardPage temporary talk approvals", () => {
  const talk = () => inboxItem({
    id: "talk-message-1",
    talk_id: "talk-1",
    subscription_id: "talk-sub-1",
    subscription: "临时联系人",
    source: { type: "user", target: "open-peer", profile: "test-org" },
    status: "draft",
    send_policy: "approval",
  })

  it("shows verified talk items without YAML subscriptions and keeps ordinary orphans hidden", () => {
    renderDashboard({
      subscriptions: [],
      inbox: [talk(), inboxItem({ id: "orphan", subscription: "已删除订阅", status: "draft" })],
    })

    const cards = screen.getAllByTestId("subscription-card")
    expect(cards).toHaveLength(1)
    expect(cards[0]).toHaveTextContent("临时联系人")
    expect(cards[0]).toHaveAttribute("data-temporary", "true")
    expect(screen.queryByText("已删除订阅")).not.toBeInTheDocument()
    expect(screen.queryByTestId("onboarding-panel")).not.toBeInTheDocument()

    fireEvent.change(screen.getByRole("combobox", { name: "消息处理状态筛选" }), { target: { value: "draft" } })
    fireEvent.click(screen.getByRole("radio", { name: /请求批准/ }))
    expect(screen.getByTestId("subscription-card")).toHaveTextContent("临时联系人")
  })

  it("offers filter recovery instead of first-subscription onboarding when a talk is filtered out", () => {
    renderDashboard({ subscriptions: [], inbox: [talk()] })

    fireEvent.click(screen.getByRole("radio", { name: /替我审批/ }))
    expect(screen.getByText("没有匹配的消息")).toBeInTheDocument()
    expect(screen.queryByTestId("onboarding-panel")).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "查看全部待处理" }))
    expect(screen.getByTestId("subscription-card")).toHaveTextContent("临时联系人")
  })

  it("does not turn ordinary unknown subscriptions into temporary cards", () => {
    renderDashboard({ subscriptions: [], inbox: [inboxItem()] })
    expect(screen.queryByTestId("subscription-card")).not.toBeInTheDocument()
    expect(screen.getByTestId("onboarding-panel")).toBeInTheDocument()
  })
})


describe("DashboardPage compact toolbar", () => {
  it("combines the state dropdown with the send policy selection and clears both", () => {
    const approvalSub = { ...subscription, id: "sub-approval", name: "审批群", send_policy: "approval" as const }
    renderDashboard({
      subscriptions: [subscription, approvalSub],
      inbox: [
        inboxItem(),
        inboxItem({ id: "running-auto", status: "processing" }),
        inboxItem({ id: "failed-approval", subscription_id: approvalSub.id }),
      ],
    })
    fireEvent.click(screen.getByRole("radio", { name: /替我审批/ }))
    fireEvent.change(screen.getByRole("combobox", { name: "消息处理状态筛选" }), { target: { value: "running" } })
    expect(screen.getAllByTestId("subscription-card")).toHaveLength(1)
    expect(screen.getByTestId("subscription-card")).toHaveTextContent("SVIP 支持群")
    expect(screen.getByRole("heading", { name: "执行中" })).toBeInTheDocument()

    fireEvent.click(screen.getByRole("button", { name: "清除筛选" }))
    expect(screen.getByRole("combobox", { name: "消息处理状态筛选" })).toHaveValue("all")
    expect(screen.getByRole("radio", { name: /全部策略/ })).toBeChecked()
    expect(screen.getAllByTestId("subscription-card")).toHaveLength(2)
  })

  it("recovers from an empty filter through the visible reset action", () => {
    renderDashboard({ inbox: [inboxItem()] })
    fireEvent.click(screen.getByRole("radio", { name: /请求批准/ }))
    expect(screen.getByText("没有匹配的消息")).toBeInTheDocument()
    fireEvent.click(screen.getByRole("button", { name: "查看全部待处理" }))
    expect(screen.getByTestId("subscription-card")).toHaveTextContent("SVIP 支持群")
  })
})
