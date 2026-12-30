import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"

const {
  createMutate,
  fetchActiveProfiles,
  fetchTopConversations,
  forkMutate,
  initSubscriptionMemory,
  navigate,
  searchGroup,
  searchPerson,
  useStatus,
  useCreateSubscription,
  useForkSubscription,
} = vi.hoisted(() => ({
  createMutate: vi.fn(),
  fetchActiveProfiles: vi.fn(),
  fetchTopConversations: vi.fn(),
  forkMutate: vi.fn(),
  initSubscriptionMemory: vi.fn(),
  navigate: vi.fn(),
  searchGroup: vi.fn(),
  searchPerson: vi.fn(),
  useStatus: vi.fn(() => ({data:{platform_instances:[{name:"dingtalkdws",type:"dingtalkdws",display_name:"钉钉",directory:true}]}})),
  useCreateSubscription: vi.fn(),
  useForkSubscription: vi.fn(),
}))

vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigate }))
vi.mock("@/api/queries", () => ({
  fetchActiveProfiles,
  fetchTopConversations,
  initSubscriptionMemory,
  searchGroup,
  searchPerson,
  useStatus,
  useCreateSubscription,
  useForkSubscription,
}))
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

import { AddSubscriptionDialog } from "@/components/sidebar/add-subscription-dialog"
import { TooltipProvider } from "@/components/ui/tooltip"

describe("AddSubscriptionDialog", () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
    fetchActiveProfiles.mockReset()
  })

  it("omits the cross-subscription override so a new subscription inherits", async () => {
    const user = userEvent.setup()
    useCreateSubscription.mockReturnValue({ mutate: createMutate, isPending: false })
    useForkSubscription.mockReturnValue({ mutate: forkMutate, isPending: false })
    fetchActiveProfiles.mockResolvedValue([])
    searchPerson.mockResolvedValue([
      {
        name: "测试同事",
        nick: "小测",
        department: "测试部门",
        userId: "user-test",
        openDingTalkId: "open-test",
      },
    ])

    render(
      <TooltipProvider>
        <AddSubscriptionDialog open onOpenChange={vi.fn()} />
      </TooltipProvider>,
    )

    await user.type(screen.getByLabelText("搜索花名或工号"), "测试同事")
    await user.click(screen.getByRole("button", { name: "搜索" }))
    await user.click(await screen.findByRole("button", { name: /测试同事/ }))
    await user.click(screen.getByRole("button", { name: "创建订阅" }))

    const payload = createMutate.mock.calls[0]?.[0] as Record<string, unknown>
    expect(payload).toBeDefined()
    expect(
      Object.prototype.hasOwnProperty.call(
        payload,
        "allow_cross_subscription_coordination",
      ),
    ).toBe(false)
  })

  it("labels the primary-org candidate with the current organization name", async () => {
    const user = userEvent.setup()
    useCreateSubscription.mockReturnValue({ mutate: createMutate, isPending: false })
    useForkSubscription.mockReturnValue({ mutate: forkMutate, isPending: false })
    fetchActiveProfiles.mockResolvedValue([
      { profile: "", organization: "淘宝闪购", primary: true, current: true },
      { profile: "corp-second", organization: "外部公司", primary: false, current: false },
    ])
    // 主组织候选（空 profile）不显示为无标签：必须显式标当前组织名。
    searchPerson.mockResolvedValue([
      {
        name: "主组织同事",
        department: "闪购部门",
        userId: "user-primary",
        openDingTalkId: "open-primary",
        profile: "",
      },
    ])

    render(
      <TooltipProvider>
        <AddSubscriptionDialog open onOpenChange={vi.fn()} />
      </TooltipProvider>,
    )

    await user.type(screen.getByLabelText("搜索花名或工号"), "主组织同事")
    await user.click(screen.getByRole("button", { name: "搜索" }))
    const row = await screen.findByRole("button", { name: /主组织同事/ })
    expect(row).toHaveTextContent("[淘宝闪购·当前]")
  })

  it("shows multi-org candidates side by side with distinct org labels", async () => {
    const user = userEvent.setup()
    useCreateSubscription.mockReturnValue({ mutate: createMutate, isPending: false })
    useForkSubscription.mockReturnValue({ mutate: forkMutate, isPending: false })
    fetchActiveProfiles.mockResolvedValue([
      { profile: "", organization: "淘宝闪购", primary: true, current: true },
      { profile: "corp-second", organization: "外部公司", primary: false, current: false },
    ])
    // 同一单聊候选在两个组织都能发现：两行并排，各带组织标签，不合并。
    searchPerson.mockResolvedValue([
      {
        name: "双组织同事",
        department: "闪购部门",
        userId: "user-both",
        openDingTalkId: "open-both",
        profile: "",
      },
      {
        name: "双组织同事",
        department: "外部部门",
        userId: "user-both",
        openDingTalkId: "open-both",
        profile: "corp-second",
      },
    ])

    render(
      <TooltipProvider>
        <AddSubscriptionDialog open onOpenChange={vi.fn()} />
      </TooltipProvider>,
    )

    await user.type(screen.getByLabelText("搜索花名或工号"), "双组织同事")
    await user.click(screen.getByRole("button", { name: "搜索" }))
    const rows = await screen.findAllByRole("button", { name: /双组织同事/ })
    expect(rows).toHaveLength(2)
    const text = rows.map((row) => row.textContent).join("\n")
    expect(text).toContain("[淘宝闪购·当前]")
    expect(text).toContain("[外部公司]")

    // 选择第二行（外部组织）创建：payload 携带该组织的显式 profile。
    await user.click(rows[1])
    await user.click(screen.getByRole("button", { name: "创建订阅" }))
    const payload = createMutate.mock.calls[0]?.[0] as {
      source?: { profile?: string }
    }
    expect(payload.source?.profile).toBe("corp-second")
  })
})

it("creates a subscription on a platform without directory search", async () => {
 const user=userEvent.setup()
 useStatus.mockReturnValue({data:{platform_instances:[{name:"team-chat",type:"synthetic",display_name:"测试平台",directory:false}]}})
 useCreateSubscription.mockReturnValue({mutate:createMutate,isPending:false})
 useForkSubscription.mockReturnValue({mutate:forkMutate,isPending:false})
 render(<TooltipProvider><AddSubscriptionDialog open onOpenChange={vi.fn()} /></TooltipProvider>)
 await user.type(screen.getByLabelText("会话 ID"),"room-1")
 await user.type(screen.getByLabelText("账号"),"account-1")
 await user.click(screen.getByRole("button",{name:"下一步"}))
 await user.click(screen.getByRole("button",{name:"创建订阅"}))
 expect(createMutate.mock.calls.at(-1)?.[0]).toMatchObject({platform:"team-chat",source:{target:"room-1",profile:"account-1"}})
 expect(fetchActiveProfiles).not.toHaveBeenCalled()
 useStatus.mockReturnValue({data:{platform_instances:[{name:"dingtalkdws",type:"dingtalkdws",display_name:"钉钉",directory:true}]}})
})
