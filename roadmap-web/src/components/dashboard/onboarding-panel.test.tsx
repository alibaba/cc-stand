import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

const { overrideMutate, updateGlobalSettingsMutate, installMutate, useDwsStatusMock } = vi.hoisted(() => ({
  overrideMutate: vi.fn(),
  updateGlobalSettingsMutate: vi.fn(),
  installMutate: vi.fn(),
  useDwsStatusMock: vi.fn(),
}))

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))
vi.mock("@/api/queries", () => ({
  useDaemonStatus: () => ({ data: { running: true }, isLoading: false }),
  useDaemonControl: () => ({ start: { mutate: vi.fn(), isPending: false } }),
  useDwsStatus: useDwsStatusMock,
  useDwsInstall: () => ({ mutate: installMutate, isPending: false }),
  useFixDws: () => ({ mutate: vi.fn(), isPending: false }),
  useOverrideSelf: () => ({ mutate: overrideMutate, isPending: false }),
  usePromptProfiles: () => ({
    data: {
      roles: [
        { id: "general", label: "通用", description: "兼顾日常任务。", instructions: "通用模板" },
        { id: "operations", label: "运营", description: "关注进度和协作。", instructions: "运营模板" },
        { id: "hr", label: "HR", description: "关注候选人与员工体验。", instructions: "HR 模板" },
        { id: "engineering", label: "研发", description: "关注技术事实和验证。", instructions: "研发模板" },
      ],
      risks: [
        { id: "permissive", label: "放行", description: "低风险事项主动推进。", instructions: "放行模板" },
        { id: "balanced", label: "适当", description: "有明显风险时确认。", instructions: "适当模板" },
        { id: "conservative", label: "保守", description: "更多事项先确认。", instructions: "保守模板" },
      ],
      defaults: { role: "general", risk: "balanced" },
      hard_boundaries: [],
    },
    isLoading: false,
    error: null,
  }),
  useGlobalSettings: () => ({
    data: {
      prompt_profile: {
        role: "general",
        risk: "balanced",
        role_instructions: "自定义通用模板",
        risk_instructions: "自定义适当模板",
      },
    },
    isLoading: false,
    error: null,
  }),
  useUpdateGlobalSettings: () => ({ mutate: updateGlobalSettingsMutate, isPending: false }),
}))
vi.mock("@/components/dws-device-login", () => ({ DwsDeviceLogin: () => null }))

import { OnboardingPanel } from "./onboarding-panel"
import { TooltipProvider } from "@/components/ui/tooltip"

afterEach(cleanup)

describe("OnboardingPanel self override", () => {
  beforeEach(() => {
    overrideMutate.mockReset()
    updateGlobalSettingsMutate.mockReset()
    useDwsStatusMock.mockReturnValue({
      data: {
        installed: true,
        authenticated: true,
        version_ok: true,
        self_ok: false,
        self_degraded: true,
        install_command: "",
        login_command: "",
      },
      isLoading: false,
      isFetching: false,
      refetch: vi.fn(),
    })
  })

  it("submits the optional account name with a direct openDingTalkId override", async () => {
    const user = userEvent.setup()
    render(<OnboardingPanel onAddSubscription={vi.fn()} />)

    await user.type(screen.getByPlaceholderText("openDingTalkId"), "OPENID_PUBLIC")
    await user.type(screen.getByPlaceholderText("账号名称（可选）"), "  公共账号  ")
    await user.click(screen.getByRole("button", { name: "直接保存" }))

    expect(overrideMutate).toHaveBeenCalledWith(
      { openId: "OPENID_PUBLIC", name: "公共账号" },
      expect.any(Object),
    )
  })

  // 回归：中文输入法在早期 keyEvent 阶段会把组词提交按键上报为
  // keyCode=229，且此时 nativeEvent.isComposing 可能仍为 false（macOS
  // 系统输入法尤为常见）。onKeyDown 里必须同时兜底两条判断，否则组词
  // 阶段的 Enter 会被当成真正的提交按下，触发 direct-openId 保存。
  it("ignores Enter during IME composition (keyCode 229 fallback)", () => {
    render(<OnboardingPanel onAddSubscription={vi.fn()} />)

    const input = screen.getByPlaceholderText("openDingTalkId") as HTMLInputElement
    // 模拟 IME 组词态：keyCode=229，Enter 键；isComposing 保持 false
    // 以精确覆盖仓库其他 onKeyDown 已有的 keyCode 229 兜底路径。
    fireEvent.keyDown(input, { key: "Enter", keyCode: 229 })
    expect(overrideMutate).not.toHaveBeenCalled()

    // 组词结束后同一 Enter（keyCode=13）应正常触发保存。
    fireEvent.change(input, { target: { value: "OPENID_IME" } })
    fireEvent.submit(input.closest("form")!)
    expect(overrideMutate).toHaveBeenCalledWith(
      { openId: "OPENID_IME", name: undefined },
      expect.any(Object),
    )
  })
})

describe("OnboardingPanel DWS install", () => {
  beforeEach(() => {
    installMutate.mockReset()
    useDwsStatusMock.mockReturnValue({
      data: {
        installed: false,
        authenticated: false,
        version_ok: false,
        self_ok: false,
        install_command: "cc-stand dws install",
        login_command: "dws auth login --format json",
      },
      isLoading: false,
      isFetching: false,
      refetch: vi.fn(),
    })
  })

  it("shows the installed version and path after a controlled install", async () => {
    installMutate.mockImplementation((_input: unknown, options?: { onSuccess?: (state: unknown) => void }) => {
      options?.onSuccess?.({
        status: "success",
        action: "installed",
        version: "1.0.58",
        path: "C:\\Users\\me\\.local\\bin\\dws.exe",
      })
    })
    const user = userEvent.setup()
    render(<OnboardingPanel onAddSubscription={vi.fn()} />)

    await user.click(screen.getByRole("button", { name: /一键安装/ }))
    expect(screen.getByText(/DWS 1\.0\.58 已安装/)).toBeTruthy()
  })

  it("shows the install failure reason", async () => {
    installMutate.mockImplementation((_input: unknown, options?: { onSuccess?: (state: unknown) => void }) => {
      options?.onSuccess?.({
        status: "failed",
        error: "DWS 安装包 SHA256 校验失败",
      })
    })
    const user = userEvent.setup()
    render(<OnboardingPanel onAddSubscription={vi.fn()} />)

    await user.click(screen.getByRole("button", { name: /一键安装/ }))
    expect(screen.getByText(/DWS 安装失败：DWS 安装包 SHA256 校验失败/)).toBeTruthy()
  })
})

describe("OnboardingPanel prompt profile", () => {
  beforeEach(() => {
    overrideMutate.mockReset()
    updateGlobalSettingsMutate.mockReset()
    useDwsStatusMock.mockReturnValue({
      data: {
        installed: true,
        authenticated: true,
        self_ok: true,
        self: { name: "测试账号", openId: "OPENID_TEST" },
      },
      isLoading: false,
      isFetching: false,
      refetch: vi.fn(),
    })
  })

  it("saves the selected global role and risk before opening the first subscription dialog", async () => {
    const user = userEvent.setup()
    const onAddSubscription = vi.fn()
    updateGlobalSettingsMutate.mockImplementation((_updates, options) => options.onSuccess())
    render(
      <TooltipProvider>
        <OnboardingPanel onAddSubscription={onAddSubscription} />
      </TooltipProvider>,
    )

    await user.click(screen.getByRole("radio", { name: "研发" }))
    await user.click(screen.getByRole("radio", { name: "放行" }))
    await user.click(screen.getByRole("button", { name: "保存并添加订阅" }))

    expect(updateGlobalSettingsMutate).toHaveBeenCalledWith(
      {
        prompt_profile: {
          role: "engineering",
          risk: "permissive",
          source: "## 工作角色 · 研发\n\n研发模板\n\n## 风险偏好 · 放行\n\n放行模板",
          role_instructions: "",
          risk_instructions: "",
        },
      },
      expect.any(Object),
    )
    expect(onAddSubscription).toHaveBeenCalledOnce()
  })
})
