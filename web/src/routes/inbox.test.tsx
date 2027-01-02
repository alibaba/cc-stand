import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { TooltipProvider } from "@/components/ui/tooltip"
import type { Subscription } from "@/types/api"
import type { ConversationSideTab } from "@/stand/ConversationSidePanel"

const { useParams, useSearch, useSubscriptions } = vi.hoisted(() => ({
  useParams: vi.fn(),
  useSearch: vi.fn(),
  useSubscriptions: vi.fn(),
}))

vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn(), useParams, useSearch }))
vi.mock("@/api/queries", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api/queries")>()),
  useSubscriptions,
}))
vi.mock("@/api/missions", () => ({
  useMissionRecords: () => ({ data: { records: [] }, isPending: false, isError: false }),
  useMissionDetail: () => ({ isError: false }),
}))
vi.mock("@/stand/bubble-identity", () => ({ useBubbleIdentity: () => () => undefined }))
// CC 胶囊和两页内容各自有测试，这里只看对话页怎么把它们摆在一起
vi.mock("@/stand/ConversationStandControl", () => ({
  ConversationStandButton: ({ tab, onOpen }: { tab: ConversationSideTab | null; onOpen: (tab: ConversationSideTab | null) => void }) => (
    <div role="group" aria-label="CC">
      <button type="button" aria-expanded={tab === "delegation"} onClick={() => onOpen(tab === "delegation" ? null : "delegation")}>打开 CC</button>
      <button type="button" aria-expanded={tab === "missions"} onClick={() => onOpen(tab === "missions" ? null : "missions")}>打开动态</button>
    </div>
  ),
  ConversationStandPanel: ({ initialRuleId }: { initialRuleId?: string }) => <p>CC 面板{initialRuleId ? `：${initialRuleId}` : ""}</p>,
}))
vi.mock("@/stand/ConversationActivity", () => ({
  ConversationActivity: ({ onListMissions }: { onListMissions: () => void }) => <><p>动态列表</p><button type="button" onClick={onListMissions}>全部事项</button></>,
}))
vi.mock("@/components/sidebar/sidebar", () => ({ Sidebar: () => null }))
vi.mock("@/components/timeline/timeline", () => ({ Timeline: () => <p>时间线</p> }))
vi.mock("@/components/missions/mission-panel", () => ({
  MissionPanelBody: ({ view, onSelect }: { view: { kind: string }; onSelect: (id: string) => void }) =>
    view.kind === "list" ? <button type="button" onClick={() => onSelect("ended")}>事项列表</button> : <p>事项详情</p>,
}))
vi.mock("@/components/inbox/cross-org-notice", () => ({
  CrossOrgAuthorizeBar: () => null,
  ExternalOrgBadge: () => <span>外部组织</span>,
  ExternalOrgSecurityNotice: () => null,
}))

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
  const client = new QueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <TooltipProvider>{children}</TooltipProvider>
    </QueryClientProvider>
  )
  return render(<InboxPage />, { wrapper })
}

beforeEach(() => {
  vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener: vi.fn(), removeEventListener: vi.fn() }))
  useParams.mockReturnValue({ subscriptionId: subscription.id })
  useSearch.mockReturnValue({})
  useSubscriptions.mockReturnValue({ data: [subscription] })
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.clearAllMocks()
})

describe("InboxPage", () => {
  it("keeps the panel open when continuation activity links to a Mission", () => {
    useSearch.mockReturnValue({ side: "activity" })
    const view = renderInbox()
    expect(screen.getByText("动态列表")).toBeVisible()
    useSearch.mockReturnValue({ mission: "linked" })
    view.rerender(<InboxPage />)
    expect(screen.getByText("事项详情")).toBeVisible()
  })

  it("从动态进到全部事项，点开一件，返回都回到动态", async () => {
    const user = userEvent.setup()
    useSearch.mockReturnValue({ side: "activity" })
    renderInbox()
    await user.click(screen.getByRole("button", { name: "全部事项" }))
    await user.click(screen.getByRole("button", { name: "返回动态" }))
    await user.click(screen.getByRole("button", { name: "全部事项" }))
    await user.click(screen.getByRole("button", { name: "事项列表" }))
    expect(screen.getByText("事项详情")).toBeVisible()
    await user.click(screen.getByRole("button", { name: "返回动态" }))
    expect(screen.getByText("动态列表")).toBeVisible()
  })

  it("keeps the CC controls and conversation actions within reach", () => {
    renderInbox()
    const title = screen.getByRole("heading", { name: "测试群", level: 1 })
    const row = within(title.parentElement!)
    expect(row.getByRole("group", { name: "CC" })).toBeInTheDocument()
    const tools = within(screen.getByRole("group", { name: "当前对话操作" }))
    expect(tools.getByRole("button", { name: "拉取消息" })).toBeInTheDocument()
    expect(tools.getByRole("button", { name: "初始化记忆" })).toBeInTheDocument()
    expect(tools.getByRole("button", { name: "全部忽略" })).toBeDisabled()
    expect(row.getAllByRole("button").map(button => button.textContent)).toEqual(["打开 CC", "打开动态"])
    expect(screen.getByText("时间线")).toBeInTheDocument()
    expect(screen.queryByRole("complementary", { name: "对话侧栏" })).not.toBeInTheDocument()
  })

  it("marks a paused conversation, an external one and the owner's own", () => {
    useSubscriptions.mockReturnValue({ data: [{ ...subscription, enabled: false, external_org: true }] })
    const view = renderInbox()
    expect(screen.getByText("暂停")).toBeInTheDocument()
    expect(screen.getByText("外部组织")).toBeInTheDocument()
    view.unmount()

    useSubscriptions.mockReturnValue({ data: [{ ...subscription, owner_name: "林岚" }] })
    renderInbox()
    expect(screen.getByRole("heading", { name: "我自己", level: 1 })).toBeInTheDocument()
  })

  it("opens CC, 动态 and 订阅配置 in the same side panel", async () => {
    const user = userEvent.setup()
    renderInbox()
    await user.click(screen.getByRole("button", { name: "打开 CC" }))
    const side = within(screen.getByRole("complementary", { name: "对话侧栏" }))
    expect(side.getAllByRole("tab").map(tab => tab.textContent)).toEqual(["CC", "动态", "订阅配置"])
    await user.click(side.getByRole("tab", { name: "订阅配置" }))
    expect(side.getByRole("button", { name: "暂停订阅" })).toBeInTheDocument()
    await user.click(side.getByRole("button", { name: "管理 CC 规则" }))
    expect(side.getByText("CC 面板")).toBeInTheDocument()

    await user.click(side.getByRole("tab", { name: "动态" }))
    expect(side.getByText("动态列表")).toBeInTheDocument()
    await user.click(side.getByRole("button", { name: "返回对话" }))
    expect(screen.queryByRole("complementary", { name: "对话侧栏" })).not.toBeInTheDocument()
  })

  it("opens the side panel the link asks for", () => {
    useSearch.mockReturnValue({ rule: "cc_1" })
    const view = renderInbox()
    expect(screen.getByText("CC 面板：cc_1")).toBeInTheDocument()
    view.unmount()

    useSearch.mockReturnValue({ side: "activity" })
    renderInbox()
    expect(screen.getByText("动态列表")).toBeInTheDocument()
  })

  it("asks to pick a conversation when none is selected", () => {
    useParams.mockReturnValue({})
    renderInbox()
    expect(screen.getByText("选择一个对话")).toBeInTheDocument()
  })
})
