import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, describe, expect, it, vi } from "vitest"

const { useBlockedInbox, useBatchRetryActionPlans, useBatchDismissItems } = vi.hoisted(() => ({
  useBlockedInbox: vi.fn(),
  useBatchRetryActionPlans: vi.fn(),
  useBatchDismissItems: vi.fn(),
}))

const navigate = vi.hoisted(() => vi.fn())
const setFocusedInboxId = vi.hoisted(() => vi.fn())
const toastSuccess = vi.hoisted(() => vi.fn())
const toastWarning = vi.hoisted(() => vi.fn())

vi.mock("@/api/queries", () => ({
  useBlockedInbox,
  useBatchRetryActionPlans,
  useBatchDismissItems,
}))
vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  useNavigate: () => navigate,
}))
vi.mock("@/stores/app-store", () => ({
  useAppStore: (selector: (state: unknown) => unknown) =>
    selector({ setFocusedInboxId }),
}))
vi.mock("sonner", () => ({ toast: { success: toastSuccess, warning: toastWarning } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

import type { BlockedInboxEntry } from "@/types/api"
import { BlockedPanel } from "@/components/dashboard/blocked-panel"

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

function entry(overrides: Partial<BlockedInboxEntry> = {}): BlockedInboxEntry {
  return {
    id: "round-1",
    subscription_id: "sub-1",
    subscription: "SVIP 支持群",
    status: "failed",
    delivery_state: "failed",
    error: "dws send failed",
    age_seconds: 3 * 3600,
    suggested_action: "retry",
    ...overrides,
  }
}

function renderPanel(entries: BlockedInboxEntry[], mutations?: {
  retry?: (ids: string[], opts: { onSuccess: (data: unknown) => void }) => void
  dismiss?: (ids: string[], opts: { onSuccess: (data: unknown) => void }) => void
}) {
  useBlockedInbox.mockReturnValue({ data: entries, isLoading: false })
  useBatchRetryActionPlans.mockReturnValue({
    mutate: mutations?.retry ?? vi.fn(),
    isPending: false,
  })
  useBatchDismissItems.mockReturnValue({
    mutate: mutations?.dismiss ?? vi.fn(),
    isPending: false,
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <BlockedPanel />
    </QueryClientProvider>,
  )
}

describe("BlockedPanel", () => {
  it("renders blocked entries with subscription, state, error and suggestion", () => {
    renderPanel([
      entry(),
      entry({
        id: "round-2",
        subscription: "报价群",
        status: "processing",
        delivery_state: "uncertain",
        error: "dws timeout",
        age_seconds: 2 * 24 * 3600,
        suggested_action: "reconcile",
      }),
      entry({
        id: "round-3",
        subscription: "值班群",
        delivery_state: "sending",
        error: "send stuck",
        age_seconds: 45,
        suggested_action: "restart",
      }),
    ])

    expect(screen.getByText("SVIP 支持群")).toBeInTheDocument()
    expect(screen.getByText("报价群")).toBeInTheDocument()
    expect(screen.getByText("值班群")).toBeInTheDocument()
    expect(screen.getByText("明确失败")).toBeInTheDocument()
    expect(screen.getByText("结果待核对")).toBeInTheDocument()
    expect(screen.getByText("发送中卡住")).toBeInTheDocument()
    expect(screen.getByText("dws send failed")).toBeInTheDocument()
    expect(screen.getByText("3 小时")).toBeInTheDocument()
    expect(screen.getByText("2 天")).toBeInTheDocument()
    expect(screen.getByText("可批量重试")).toBeInTheDocument()
    expect(screen.getByText("先核对远端结果")).toBeInTheDocument()
    expect(screen.getByText("建议重启后核对")).toBeInTheDocument()
  })

  it("shows the empty state when nothing is blocked", () => {
    renderPanel([])
    const title = screen.getByText("当前没有阻塞条目")
    expect(title).toBeInTheDocument()
    // 空态需撑满面板可用高度并垂直居中，而不是贴顶。
    expect(title.closest("div.flex-1.items-center.justify-center")).not.toBeNull()
    expect(screen.queryByRole("button", { name: /批量重试/ })).not.toBeInTheDocument()
  })

  it("batch retries the selected entries and reports mixed results", () => {
    const retry = vi.fn()
    renderPanel([entry(), entry({ id: "round-2" })], {
      retry: (ids, opts) => {
        retry(ids)
        opts.onSuccess({
          retried: 1,
          results: [
            { id: "round-1", ok: true },
            { id: "round-2", ok: false, reason: "unknown delivery state" },
          ],
        })
      },
    })

    const boxes = screen.getAllByRole("checkbox")
    // 第一个是全选框，后两个是条目。
    fireEvent.click(boxes[1])
    fireEvent.click(boxes[2])
    fireEvent.click(screen.getByRole("button", { name: /批量重试（2）/ }))

    expect(retry).toHaveBeenCalledWith(["round-1", "round-2"])
    expect(toastWarning).toHaveBeenCalledWith(
      expect.stringContaining("1 条被拒绝"),
    )
  })

  it("selects all entries and dismisses them in one batch", () => {
    const dismiss = vi.fn()
    renderPanel([entry(), entry({ id: "round-2" })], {
      dismiss: (ids, opts) => {
        dismiss(ids)
        opts.onSuccess({
          dismissed: 2,
          results: [
            { id: "round-1", ok: true },
            { id: "round-2", ok: true },
          ],
        })
      },
    })

    fireEvent.click(screen.getByRole("checkbox", { name: "全选阻塞条目" }))
    fireEvent.click(screen.getByRole("button", { name: /批量忽略（2）/ }))

    expect(dismiss).toHaveBeenCalledWith(["round-1", "round-2"])
    expect(toastSuccess).toHaveBeenCalledWith("已忽略 2 条")
  })

  it("opens the owning subscription timeline for an entry", () => {
    renderPanel([entry()])
    fireEvent.click(screen.getByRole("button", { name: "SVIP 支持群" }))
    expect(setFocusedInboxId).toHaveBeenCalledWith("round-1")
    expect(navigate).toHaveBeenCalledWith({
      to: "/subscriptions/$subscriptionId",
      params: { subscriptionId: "sub-1" },
    })
  })
})
