import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import { afterEach, describe, expect, it, vi } from "vitest"
import type { InboxItem, Subscription } from "@/types/api"
import { TooltipProvider } from "@/components/ui/tooltip"
import { SubscriptionCard } from "./inbox-card"

const { approve, ignore, messages, navigate } = vi.hoisted(() => ({
  approve: vi.fn(),
  ignore: vi.fn(),
  messages: vi.fn(() => ({ data: undefined, isLoading: false })),
  navigate: vi.fn(),
}))

vi.mock("@/api/queries", () => ({
  useApproveItem: () => ({ mutate: approve, isPending: false }),
  useIgnoreItem: () => ({ mutate: ignore, isPending: false }),
  useReprocessItem: () => ({ mutate: vi.fn(), isPending: false }),
  useInterruptItem: () => ({ mutate: vi.fn(), isPending: false }),
  useSubscriptionMessages: messages,
}))
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigate }))
vi.mock("sonner", () => ({ toast: { success: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

const subscription: Subscription = {
  id: "talk-sub-1",
  name: "临时联系人",
  platform: "dingtalkdws",
  source: { type: "user", target: "peer", target_open_id: "open-peer", profile: "test-org" },
  mode: "transparent",
  send_policy: "approval",
  rules: "",
  execution_rules: "",
  reply_rules: "",
}

function item(overrides: Partial<InboxItem> = {}): InboxItem {
  const message = {
    id: "talk-message-body-1",
    open_message_id: "talk-message-body-1",
    sender: "Agent App",
    sender_open_id: "self",
    content: "请确认测试任务的交付时间。",
  }
  return {
    id: "talk-message-1",
    talk_id: "talk-1",
    revision: 1,
    subscription_id: subscription.id,
    subscription: subscription.name,
    status: "draft",
    created_at: "2026-10-21T10:00:00+08:00",
    updated_at: "2026-10-21T10:00:01+08:00",
    message,
    messages: [message],
    source: subscription.source,
    mode: subscription.mode,
    send_policy: subscription.send_policy,
    reply_draft: message.content,
    action_plan: { plan_id: "talk-plan-1", item_id: "talk-message-1", revision: 1, plan_hash: "test-plan-hash", actions: [] },
    ...overrides,
  }
}

function renderCard(items = [item()], temporary = true) {
  return render(
    <TooltipProvider>
      <SubscriptionCard subscription={subscription} items={items} temporary={temporary} autoExpandFirst />
    </TooltipProvider>,
  )
}

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe("SubscriptionCard temporary talk", () => {
  it("approves and ignores the exact talk item without exposing subscription navigation", () => {
    renderCard()

    expect(screen.getByText("临时对话")).toBeInTheDocument()
    expect(screen.getByText("联系人：open-peer")).toBeInTheDocument()
    expect(screen.getByText("组织：test-org")).toBeInTheDocument()
    expect(screen.getByText("请求批准")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: "批准" })).toBeEnabled()
    expect(screen.getByRole("button", { name: /临时联系人/ })).toBeDisabled()
    expect(screen.getAllByText("请确认测试任务的交付时间。").length).toBeGreaterThan(0)
    expect(screen.queryByRole("button", { name: "上下文" })).not.toBeInTheDocument()
    expect(messages).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole("button", { name: "批准" }))
    expect(approve).toHaveBeenCalledWith({
      id: "talk-message-1",
      subscriptionId: "talk-sub-1",
      body: { plan_id: "talk-plan-1" },
    }, expect.any(Object))

    fireEvent.click(screen.getByRole("button", { name: "忽略" }))
    expect(ignore).toHaveBeenCalledWith({
      id: "talk-message-1",
      subscriptionId: "talk-sub-1",
    }, expect.any(Object))
    expect(navigate).not.toHaveBeenCalled()
  })

  it("does not offer proxy reprocessing for failed talk outbound items", () => {
    renderCard([item({ status: "failed", error: "delivery unknown" })])
    expect(screen.queryByRole("button", { name: "重试" })).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: "忽略" })).toBeInTheDocument()
  })

  it("preserves normal subscription context navigation", () => {
    renderCard([item({ talk_id: undefined })], false)
    expect(screen.queryByText("临时对话")).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: /临时联系人/ })).toBeEnabled()
    expect(messages).toHaveBeenCalledWith("talk-sub-1")

    fireEvent.click(screen.getByRole("button", { name: "上下文" }))
    expect(navigate).toHaveBeenCalledWith({
      to: "/subscriptions/$subscriptionId",
      params: { subscriptionId: "talk-sub-1" },
    })
  })
})
