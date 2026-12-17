import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { TooltipProvider } from "@/components/ui/tooltip"
import type { Subscription } from "@/types/api"
import { useAppStore } from "@/stores/app-store"

const { apiPost, useParams, useSubscriptions, initMemoryMutate, dismissMutate } = vi.hoisted(() => ({
  apiPost: vi.fn(),
  useParams: vi.fn(),
  useSubscriptions: vi.fn(),
  initMemoryMutate: vi.fn(),
  dismissMutate: vi.fn(),
}))

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
  useParams,
  useSearch: () => ({}),
}))
vi.mock("@/api/client", async (importOriginal) => {
  const original = await importOriginal<typeof import("@/api/client")>()
  return { ...original, api: { ...original.api, post: apiPost } }
})
vi.mock("@/api/queries", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api/queries")>()),
  useSubscriptions,
  useInbox: () => ({ data: [] }),
  useInitMemory: () => ({ mutate: initMemoryMutate, isPending: false }),
  useDismissSubscription: () => ({ mutate: dismissMutate, isPending: false }),
}))
vi.mock("@/api/missions", () => ({
  useMissionRecords: () => ({ data: { records: [] }, isPending: false, isError: false }),
  useMissionDetail: () => ({ isError: false }),
}))
vi.mock("@/stand/api", () => ({ useStands: () => [], useStandRounds: () => ({}) }))
vi.mock("@/stand/ConversationStandControl", () => ({ ConversationStandButton: () => null, ConversationStandPanel: () => null }))
vi.mock("@/stand/ConversationActivity", () => ({ ConversationActivity: () => null }))
vi.mock("@/components/sidebar/sidebar", () => ({ Sidebar: () => null }))
vi.mock("@/components/timeline/timeline", () => ({ Timeline: () => null }))
vi.mock("@/components/inspector/subscription-inspector", () => ({ SubscriptionInspector: () => null }))
vi.mock("@/components/missions/mission-panel", () => ({ MissionPanelBody: () => null }))
vi.mock("@/components/inbox/cross-org-notice", () => ({
  CrossOrgAuthorizeBar: () => null,
  ExternalOrgBadge: () => null,
  ExternalOrgSecurityNotice: () => null,
}))
vi.mock("sonner", () => ({ toast: { success: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

import { queryKeys } from "@/api/queries"
import { InboxPage } from "./inbox"

const subscription: Subscription = {
  id: "sub-1",
  name: "测试群",
  platform: "dingtalkdws",
  source: { type: "group", target: "cid-1" },
  mode: "transparent",
  send_policy: "approval",
  rules: "",
  execution_rules: "",
  reply_rules: "",
  enabled: true,
}

function renderInbox() {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <TooltipProvider>{children}</TooltipProvider>
    </QueryClientProvider>
  )
  return { ...render(<InboxPage />, { wrapper }), client }
}

beforeEach(() => {
  apiPost.mockReset()
  useParams.mockReturnValue({ subscriptionId: subscription.id })
  useSubscriptions.mockReturnValue({ data: [subscription] })
  useAppStore.setState({ inspectorOpen: false, focusedInboxId: null })
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe("InboxPage conversation message sync", () => {
  it("keeps conversation actions in the menu", async () => {
    const user = userEvent.setup()
    renderInbox()
    expect(screen.queryByRole("button", { name: "拉取消息" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "会话菜单" }))
    const memory = screen.getByRole("button", { name: "初始化记忆" })
    const sync = screen.getByRole("button", { name: "拉取消息" })
    const configuration = screen.getByRole("button", { name: "展开对话设置" })

    expect(memory.nextElementSibling).toBe(sync)
    expect(sync.nextElementSibling).toBe(configuration)
    expect(sync.parentElement).toBe(screen.getByRole("group", { name: "会话操作" }))
    expect(sync).toBeEnabled()
    expect(sync).toHaveAttribute("aria-busy", "false")
    expect(sync.querySelector("svg")).toHaveClass("lucide-refresh-cw", "h-3.5", "w-3.5")
    expect(sync.querySelector("svg")).toHaveAttribute("aria-hidden", "true")
    expect(sync.querySelector("svg")).not.toHaveClass("animate-spin")

    // 选了就收起菜单；再打开时这一项显示为已展开
    await user.click(configuration)
    expect(screen.queryByRole("group", { name: "会话操作" })).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "会话菜单" }))
    expect(screen.getByRole("button", { name: "收起对话设置" })).toHaveAttribute("aria-pressed", "true")
    expect(apiPost).not.toHaveBeenCalled()
  })

  it.each([
    [3, "新增 3 条消息"],
    [0, "暂无新消息"],
  ])("shows the Chinese success toast for %i new messages", async (newMessages, message) => {
    const user = userEvent.setup()
    apiPost.mockResolvedValue({ subscription_id: subscription.id, new_messages: newMessages })
    renderInbox()
    await user.click(screen.getByRole("button", { name: "会话菜单" }))

    await user.click(screen.getByRole("button", { name: "拉取消息" }))

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith(message))
    expect(apiPost).toHaveBeenCalledTimes(1)
    expect(apiPost).toHaveBeenCalledWith("/api/subscriptions/sub-1/messages/sync")
    expect(initMemoryMutate).not.toHaveBeenCalled()
    expect(dismissMutate).not.toHaveBeenCalled()
    expect(errorToast).not.toHaveBeenCalled()
  })

  it("disables duplicate clicks and shows busy text and a spinner while pending", async () => {
    let resolve!: (value: { subscription_id: string; new_messages: number }) => void
    apiPost.mockReturnValue(new Promise((done) => { resolve = done }))
    const user = userEvent.setup()
    renderInbox()
    await user.click(screen.getByRole("button", { name: "会话菜单" }))

    await user.click(screen.getByRole("button", { name: "拉取消息" }))

    const pending = await screen.findByRole("button", { name: "拉取中" })
    expect(pending).toBeDisabled()
    expect(pending).toHaveAttribute("aria-busy", "true")
    expect(pending.querySelector("svg")).toHaveClass("animate-spin")
    fireEvent.click(pending)
    fireEvent.click(pending)
    expect(apiPost).toHaveBeenCalledTimes(1)
    expect(toast.success).not.toHaveBeenCalled()
    expect(screen.getByRole("button", { name: "初始化记忆" })).toBeEnabled()
    expect(screen.getByRole("button", { name: "展开对话设置" })).toBeEnabled()

    await act(async () => resolve({ subscription_id: subscription.id, new_messages: 0 }))
    const idle = await screen.findByRole("button", { name: "拉取消息" })
    expect(idle).toBeEnabled()
    expect(idle).toHaveAttribute("aria-busy", "false")
    expect(idle.querySelector("svg")).not.toHaveClass("animate-spin")
  })

  it("shows errorToast and lets the user retry after a failure", async () => {
    const user = userEvent.setup()
    apiPost.mockRejectedValueOnce(new Error("网络超时"))
    renderInbox()
    await user.click(screen.getByRole("button", { name: "会话菜单" }))

    await user.click(screen.getByRole("button", { name: "拉取消息" }))

    await waitFor(() => expect(errorToast).toHaveBeenCalledWith("拉取失败：网络超时"))
    expect(toast.success).not.toHaveBeenCalled()
    const retry = await screen.findByRole("button", { name: "拉取消息" })
    expect(retry).toBeEnabled()
    expect(retry).toHaveAttribute("aria-busy", "false")
    apiPost.mockResolvedValueOnce({ subscription_id: subscription.id, new_messages: 1 })

    await user.click(retry)

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("新增 1 条消息"))
    expect(apiPost).toHaveBeenCalledTimes(2)
  })

  it("can pull messages from a paused subscription", async () => {
    const user = userEvent.setup()
    useSubscriptions.mockReturnValue({ data: [{ ...subscription, enabled: false }] })
    apiPost.mockResolvedValue({ subscription_id: subscription.id, new_messages: 2 })
    renderInbox()

    expect(screen.getByText("暂停")).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "会话菜单" }))
    const sync = screen.getByRole("button", { name: "拉取消息" })
    expect(sync).toBeEnabled()
    await user.click(sync)

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("新增 2 条消息"))
    expect(apiPost).toHaveBeenCalledWith("/api/subscriptions/sub-1/messages/sync")
  })

  it("does not carry pending state across routes or invalidate the newly selected subscription", async () => {
    let resolve!: (value: { subscription_id: string; new_messages: number }) => void
    apiPost.mockReturnValueOnce(new Promise((done) => { resolve = done }))
    const user = userEvent.setup()
    const next = { ...subscription, id: "sub-next", name: "另一个测试群" }
    useSubscriptions.mockReturnValue({ data: [subscription, next] })
    const { client, rerender } = renderInbox()
    const invalidate = vi.spyOn(client, "invalidateQueries")
    await user.click(screen.getByRole("button", { name: "会话菜单" }))

    await user.click(screen.getByRole("button", { name: "拉取消息" }))
    expect(await screen.findByRole("button", { name: "拉取中" })).toBeDisabled()
    useParams.mockReturnValue({ subscriptionId: next.id })
    rerender(<InboxPage />)

    expect(screen.getByRole("heading", { name: next.name })).toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "会话菜单" }))
    expect(screen.getByRole("button", { name: "拉取消息" })).toBeEnabled()
    expect(screen.queryByRole("button", { name: "拉取中" })).not.toBeInTheDocument()

    await act(async () => resolve({ subscription_id: subscription.id, new_messages: 1 }))
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({
      queryKey: queryKeys.subscriptionMessages(subscription.id), exact: true,
    }))
    expect(invalidate).toHaveBeenCalledTimes(1)
    expect(apiPost).toHaveBeenCalledTimes(1)
    expect(screen.getByRole("button", { name: "拉取消息" })).toBeEnabled()

    apiPost.mockResolvedValueOnce({ subscription_id: next.id, new_messages: 0 })
    await user.click(screen.getByRole("button", { name: "拉取消息" }))
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("暂无新消息"))
    expect(apiPost).toHaveBeenLastCalledWith("/api/subscriptions/sub-next/messages/sync")
  })
})
