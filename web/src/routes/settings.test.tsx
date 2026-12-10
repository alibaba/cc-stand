import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"

const {
  useConfig,
  useCheckVersion,
  useDeleteDwsProfile,
  useDwsAuthorization,
  useDwsStatus,
  useApplyVersionUpdate,
  useFixDws,
  useGrantDwsAuthorization,
  useDwsInstall,
  useOverrideSelf,
  usePromptPreview,
  usePromptProfiles,
  useSessionShortcuts,
  useOpenSessionTerminal,
  useStatus,
  useSubscriptions,
  useUpdateConfig,
  useGlobalSettings,
  useUpdateGlobalSettings,
} = vi.hoisted(() => ({
  useConfig: vi.fn(),
  useCheckVersion: vi.fn(),
  useDeleteDwsProfile: vi.fn(),
  useDwsAuthorization: vi.fn(),
  useDwsStatus: vi.fn(),
  useApplyVersionUpdate: vi.fn(),
  useFixDws: vi.fn(),
  useGrantDwsAuthorization: vi.fn(),
  useDwsInstall: vi.fn(),
  useOverrideSelf: vi.fn(),
  usePromptPreview: vi.fn(),
  usePromptProfiles: vi.fn(),
  useSessionShortcuts: vi.fn(),
  useOpenSessionTerminal: vi.fn(),
  useStatus: vi.fn(),
  useSubscriptions: vi.fn(),
  useUpdateConfig: vi.fn(),
  useGlobalSettings: vi.fn(),
  useUpdateGlobalSettings: vi.fn(),
}))

vi.mock("@/api/queries", () => ({
  queryKeys: { config: ["config"] },
  useConfig,
  useCheckVersion,
  useDeleteDwsProfile,
  useDwsAuthorization,
  useDwsStatus,
  useApplyVersionUpdate,
  useFixDws,
  useGrantDwsAuthorization,
  useDwsInstall,
  useOverrideSelf,
  usePromptPreview,
  usePromptProfiles,
  useSessionShortcuts,
  useOpenSessionTerminal,
  useStatus,
  useSubscriptions,
  useUpdateConfig,
  useGlobalSettings,
  useUpdateGlobalSettings,
}))
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))
vi.mock("@/components/dws-device-login", () => ({
  DwsDeviceLogin: ({ label = "登录 DWS" }: { label?: string }) => <button>{label}</button>,
}))

import type { AgentConfig, Config, VersionCheckResponse } from "@/types/api"
import {
  AgentsConfigCard,
  CrossSubscriptionCoordinationCard,
  DefaultSubscriptionsCard,
  DwsCard,
  PromptProfileCard,
  ServiceInfoCard,
  SessionsCard,
  waitForServerVersion,
} from "@/routes/settings"
import { TooltipProvider } from "@/components/ui/tooltip"
import { AgentModelSelect } from "@/components/agent-model-select"

// 显式类型标注：AgentConfig 若新增必填字段，测试 fixture 会被 tsc 立即拦下，
// 避免测试通过但生产渲染路径依赖字段缺失。
const emptyAgent: AgentConfig = {
  type: "claudecode",
  work_dir: "",
  permission_mode: "bypassPermissions",
  system_prompt: "",
  model: "",
  options: {},
}

function baseConfig(overrides: Partial<Config> = {}): Config {
  return {
    global_execution_rules: "",
    global_reply_rules: "",
    runtime: {},
    agents: {},
    platforms: {},
    subscriptions: [],
    notifications: {
      enabled: false,
      reply_sent: false,
      draft_ready: false,
      execution_done: false,
      failed: false,
      agent_notify: false,
    },
    ...overrides,
  }
}

function versionCheckResponse(
  overrides: Partial<VersionCheckResponse> = {},
): VersionCheckResponse {
  return {
    current_version: "v2.3.0",
    latest_version: "v2.3.1",
    manifest_url: "https://example.invalid/latest.json",
    has_update: true,
    ...overrides,
  }
}

function mockConfig(config: Config) {
  useConfig.mockReturnValue({ data: config, isLoading: false, isError: false })
  useStatus.mockReturnValue({ data: { registered_agents: [] } })
  useUpdateConfig.mockReturnValue({ mutate: vi.fn(), isPending: false })
}

function renderAgentsCard(config: Config, registeredAgents: string[] = []) {
  mockConfig(config)
  useStatus.mockReturnValue({ data: { registered_agents: registeredAgents } })
  return render(
    <TooltipProvider>
      <AgentsConfigCard />
    </TooltipProvider>,
  )
}

describe("ACP model selection", () => {
  afterEach(cleanup)

  it("explains the Antigravity CLI default and ACP model option", () => {
    render(<AgentModelSelect id="agy-model" agentType="antigravity" value="synthetic-model" onChange={vi.fn()} />)
    expect(screen.getByText(/留空沿用 agy 的模型/)).toBeVisible()
    expect(screen.getByPlaceholderText("输入完整 ACP 模型 ID")).toHaveValue("synthetic-model")
  })

  it("explains the opaque ID and preserves its exact contents", async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    const model = '["synthetic-provider", "synthetic-model"]'
    render(<AgentModelSelect id="deepseek-model" agentType="deepseek" value={model} onChange={onChange} />)
    expect(screen.getByText(/完整 ACP 模型 ID/)).toBeVisible()
    const input = screen.getByPlaceholderText("输入完整 ACP 模型 ID")
    expect(input).toHaveValue(model)
    await user.clear(input)
    await user.paste(model)
    await user.tab()
    expect(onChange).toHaveBeenCalledWith(model)
  })

  it("preserves padded incoming IDs on mount and when the profile changes", () => {
    const model = String.raw`  ["synthetic-provider",  "synthetic-\\model\"name"]  `
    const next = String.raw` ["synthetic-provider", "synthetic-\u006dodel"] `
    const { rerender } = render(<AgentModelSelect id="deepseek-raw" agentType="deepseek" value={model} onChange={vi.fn()} />)
    expect(screen.getByPlaceholderText("输入完整 ACP 模型 ID")).toHaveValue(model)
    rerender(<AgentModelSelect id="deepseek-raw" agentType="deepseek" value={next} onChange={vi.fn()} />)
    expect(screen.getByPlaceholderText("输入完整 ACP 模型 ID")).toHaveValue(next)
  })

  it.each(["blur", "Enter"])("emits a padded opaque ID unchanged through onChange and onCommit on %s", async (action) => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    const onCommit = vi.fn()
    const model = String.raw`  ["synthetic-provider",  "synthetic-\\model\"name"]  `
    render(<AgentModelSelect id="deepseek-commit" agentType="deepseek" value={model.trim()} onChange={onChange} onCommit={onCommit} />)
    const input = screen.getByPlaceholderText("输入完整 ACP 模型 ID")
    await user.clear(input)
    await user.paste(model)
    if (action === "Enter") await user.keyboard("{Enter}")
    else await user.tab()
    expect(onChange).toHaveBeenCalledExactlyOnceWith(model)
    expect(onCommit).toHaveBeenCalledExactlyOnceWith(model)
  })

  it("does not commit an unchanged padded opaque ID", async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    const onCommit = vi.fn()
    const model = String.raw`  ["synthetic-provider",  "synthetic-\\model\"name"]  `
    render(<AgentModelSelect id="deepseek-unchanged" agentType="deepseek" value={model} onChange={onChange} onCommit={onCommit} />)
    await user.tab()
    expect(onChange).toHaveBeenCalledExactlyOnceWith(model)
    expect(onCommit).not.toHaveBeenCalled()
  })

  it.each(["codex", "claudecode", "qoder", "hermes"])("retains legacy incoming and custom value trimming for %s", async (agentType) => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    const onCommit = vi.fn()
    const model = "  synthetic-model  "
    const next = "  another-synthetic-model  "
    render(<AgentModelSelect id="legacy-model" agentType={agentType} value={model} onChange={onChange} onCommit={onCommit} />)
    const input = screen.getByPlaceholderText("输入供应商模型名")
    expect(input).toHaveValue(model.trim())
    await user.clear(input)
    await user.paste(next)
    await user.tab()
    expect(onChange).toHaveBeenCalledExactlyOnceWith(next.trim())
    expect(onCommit).toHaveBeenCalledExactlyOnceWith(next.trim())
  })

  it("keeps the native default when the model is empty", () => {
    render(<AgentModelSelect id="deepseek-default" agentType="deepseek" value="" onChange={vi.fn()} />)
    expect(screen.getByRole("combobox")).toHaveTextContent("留空使用 agent 默认模型")
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument()
    expect(screen.getByText(/完整 ACP 模型 ID/)).toBeVisible()
  })
})

describe("AgentsConfigCard model save", () => {
  afterEach(cleanup)

  it.each(["antigravity", "deepseek", "codex"])("saves an existing %s model with agent-specific normalization when another field changes", async (type) => {
    const user = userEvent.setup()
    const mutate = vi.fn()
    const model = String.raw`  ["synthetic-provider",  "synthetic-\\model\"name"]  `
    const config = baseConfig({
      agents: {
        profile: { ...emptyAgent, type, model, options: { command: "synthetic-cli" } },
        sibling: { ...emptyAgent, model: "  untouched  " },
      },
    })
    mockConfig(config)
    useUpdateConfig.mockReturnValue({ mutate, isPending: false })
    render(<TooltipProvider><AgentsConfigCard /></TooltipProvider>)

    const permission = screen.getByPlaceholderText("留空使用 agent 默认权限")
    await user.clear(permission)
    await user.paste("  default  ")
    await user.click(screen.getByRole("button", { name: /^保存$/ }))

    expect(mutate).toHaveBeenCalledTimes(1)
    const saved = mutate.mock.calls[0][0] as Config
    expect(saved.agents.profile).toEqual({
      ...config.agents.profile,
      permission_mode: "default",
      model: type === "deepseek" ? model : model.trim(),
    })
    expect(saved.agents.sibling).toEqual(config.agents.sibling)
    expect(config.agents.profile.model).toBe(model)
    expect(config.agents.profile.permission_mode).toBe(emptyAgent.permission_mode)
  })

  it("saves a pasted DeepSeek ID unchanged through the real model input and profile save", async () => {
    const user = userEvent.setup()
    const mutate = vi.fn()
    const model = String.raw`  ["synthetic-provider",  "synthetic-\\model\"name"]  `
    const config = baseConfig({ agents: { profile: { ...emptyAgent, type: "deepseek", model: model.trim() } } })
    mockConfig(config)
    useUpdateConfig.mockReturnValue({ mutate, isPending: false })
    render(<TooltipProvider><AgentsConfigCard /></TooltipProvider>)

    const input = screen.getByPlaceholderText("输入完整 ACP 模型 ID")
    await user.clear(input)
    await user.paste(model)
    await user.tab()
    await user.click(screen.getByRole("button", { name: /^保存$/ }))

    expect(mutate).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({ agents: { profile: { ...config.agents.profile, model } } }),
      expect.any(Object),
    )
  })
})

describe("CrossSubscriptionCoordinationCard", () => {
  afterEach(cleanup)

  it("persists the global default without changing sibling runtime fields", async () => {
    const user = userEvent.setup()
    const mutate = vi.fn()
    const config = baseConfig({
      runtime: {
        listen_interval: 3_000_000_000,
        allow_cross_subscription_coordination: false,
      },
    })
    useConfig.mockReturnValue({ data: config, isLoading: false, isError: false })
    useUpdateConfig.mockReturnValue({ mutate, isPending: false })

    render(
      <TooltipProvider>
        <CrossSubscriptionCoordinationCard />
      </TooltipProvider>,
    )

    expect(screen.getByText("全局默认已关闭")).toBeInTheDocument()
    expect(screen.getByText(/通过内部消息沟通/)).toBeInTheDocument()
    expect(screen.getByText(/不按 Agent 角色区分/)).toBeInTheDocument()
    await user.click(screen.getByRole("switch", { name: "跨订阅协作全局开关" }))

    expect(mutate).toHaveBeenCalledWith(
      expect.objectContaining({
        runtime: {
          listen_interval: 3_000_000_000,
          allow_cross_subscription_coordination: true,
        },
      }),
      expect.any(Object),
    )
  })
})

describe("ServiceInfoCard", () => {
  afterEach(cleanup)

  it("shows source deployment guidance without an in-app update button", () => {
    useStatus.mockReturnValue({
      data: { version: "v2.3.0", pid: 42, server_addr: ":8420", data_dir: "/tmp/data" },
      refetch: vi.fn(),
    })
    useCheckVersion.mockReturnValue({
      data: versionCheckResponse({
        update_action: "source_restart",
        can_apply_update: false,
        update_guidance: "这是源码部署，请在仓库目录执行 git pull && make restart。",
        runtime_owner: "source-launchd",
        web_source: "embedded",
      }),
      mutate: vi.fn(),
      isPending: false,
    })
    useApplyVersionUpdate.mockReturnValue({ mutate: vi.fn(), isPending: false })

    render(
      <TooltipProvider>
        <ServiceInfoCard />
      </TooltipProvider>,
    )

    expect(screen.queryByRole("button", { name: /更新到/ })).not.toBeInTheDocument()
    expect(screen.getByText(/git pull && make restart/)).toBeInTheDocument()
  })

  it("submits the checked plan token for a standalone update", async () => {
    const user = userEvent.setup()
    const mutate = vi.fn()
    useStatus.mockReturnValue({
      data: { version: "v2.3.0", pid: 42 },
      refetch: vi.fn(),
    })
    useCheckVersion.mockReturnValue({
      data: versionCheckResponse({
        update_action: "apply",
        can_apply_update: true,
        update_token: "v1.checked-plan",
        update_guidance: "可在此处更新并重启服务。",
        runtime_owner: "standalone",
        web_source: "embedded",
      }),
      mutate: vi.fn(),
      isPending: false,
    })
    useApplyVersionUpdate.mockReturnValue({ mutate, isPending: false })

    render(
      <TooltipProvider>
        <ServiceInfoCard />
      </TooltipProvider>,
    )

    await user.click(screen.getByRole("button", { name: "更新到 v2.3.1" }))
    expect(mutate).toHaveBeenCalledWith("v1.checked-plan", expect.any(Object))
  })
})

describe("PromptProfileCard", () => {
  afterEach(cleanup)

  it("loads a preset, edits its shared Markdown source, and saves one profile", async () => {
    const user = userEvent.setup()
    const mutate = vi.fn()
    usePromptProfiles.mockReturnValue({
      data: {
        roles: [
          { id: "general", label: "通用", description: "通用处理", instructions: "通用官方模板" },
          { id: "engineering", label: "研发", description: "证据优先", instructions: "研发官方模板" },
        ],
        risks: [
          { id: "permissive", label: "放行", description: "明确授权直接做", instructions: "放行官方模板" },
          { id: "balanced", label: "适当", description: "高影响预览一次", instructions: "适当官方模板" },
        ],
        defaults: { role: "general", risk: "balanced" },
        hard_boundaries: ["付款或转账"],
      },
      isLoading: false,
      isError: false,
    })
    useGlobalSettings.mockReturnValue({
      data: {
        prompt_profile: { role: "general", risk: "balanced" },
        global_execution_rules: "",
        global_reply_rules: "",
      },
      isLoading: false,
      isError: false,
    })
    useSubscriptions.mockReturnValue({ data: [] })
    usePromptPreview.mockReturnValue({
      data: {
        subscription_id: "",
        profile: {
          role: { id: "general", label: "通用", source: "builtin", instructions: "通用官方模板" },
          risk: { id: "balanced", label: "适当", source: "builtin", instructions: "适当官方模板" },
        },
        modules: [{ id: "core.identity", title: "身份与使命", content: "固定", editable: false }],
        execution: { sources: [], effective_rules: "", system_prompt: "执行", user_prompt: "{}" },
        reply: {
          sources: [],
          effective_rules: "",
          system_prompt: "# 最终 Prompt\n\n正文\n\n```sh\ncc-stand prompt show\n```",
          user_prompt: "{\"protocol\":\"v2\"}",
        },
      },
      isLoading: false,
      isFetching: false,
      isError: false,
    })
    useUpdateGlobalSettings.mockReturnValue({ mutate, isPending: false })

    render(
      <TooltipProvider>
        <PromptProfileCard />
      </TooltipProvider>,
    )

    await user.click(screen.getByRole("button", { name: /研发/ }))
    await user.click(screen.getByRole("radio", { name: "放行" }))
    await user.click(screen.getByRole("radio", { name: "编辑" }))
    const sourceEditor = screen.getByRole("textbox", { name: "全局 Prompt Markdown" })
    await user.clear(sourceEditor)
    await user.type(sourceEditor, "## 我的研发 Prompt\n\n研发自定义规则")

    await user.click(screen.getByRole("radio", { name: "预览" }))
    const renderedPrompt = screen.getByLabelText("渲染后的 Prompt")
    expect(renderedPrompt).toHaveTextContent("最终 Prompt")
    expect(renderedPrompt.querySelector("pre code")).toHaveTextContent("cc-stand prompt show")
    expect(renderedPrompt.className).toContain("[&_pre_code]:bg-transparent")
    expect(renderedPrompt.className).toContain("[&_pre_code]:whitespace-pre-wrap")
    await user.click(screen.getByRole("radio", { name: "原文" }))
    expect(screen.getByLabelText("Prompt 原文")).toHaveTextContent("# 最终 Prompt")
    await waitFor(() => {
      expect(usePromptPreview).toHaveBeenLastCalledWith(
        expect.objectContaining({
          prompt_profile: expect.objectContaining({
            role: "engineering",
            risk: "permissive",
            source: "## 我的研发 Prompt\n\n研发自定义规则",
          }),
        }),
      )
    })
    await user.click(screen.getByRole("button", { name: "保存 Prompt 配置" }))

    expect(mutate).toHaveBeenCalledWith(
      expect.objectContaining({
        prompt_profile: {
          role: "engineering",
          risk: "permissive",
          source: "## 我的研发 Prompt\n\n研发自定义规则",
          role_instructions: "",
          risk_instructions: "",
        },
      }),
      expect.any(Object),
    )
  })

  // 全屏规则编辑器：预览必须忠实呈现用户写进规则的内容。规则正文经常包含
  // <system-reminder> 这类尖括号标记，预览把它们静默丢掉会让用户以为自己写错了。
  it("previews the fullscreen rule editor without dropping angle-bracket text", async () => {
    const user = userEvent.setup()
    usePromptProfiles.mockReturnValue({
      data: {
        roles: [{ id: "general", label: "通用", description: "通用处理", instructions: "通用官方模板" }],
        risks: [{ id: "balanced", label: "适当", description: "高影响预览一次", instructions: "适当官方模板" }],
        defaults: { role: "general", risk: "balanced" },
        hard_boundaries: ["付款或转账"],
      },
      isLoading: false,
      isError: false,
    })
    useGlobalSettings.mockReturnValue({
      data: {
        prompt_profile: { role: "general", risk: "balanced" },
        global_execution_rules: "## 执行规则\n\n- 用 <system-reminder> 包裹提示\n",
        global_reply_rules: "",
      },
      isLoading: false,
      isError: false,
    })
    useSubscriptions.mockReturnValue({ data: [] })
    usePromptPreview.mockReturnValue({
      data: {
        subscription_id: "",
        profile: {
          role: { id: "general", label: "通用", source: "builtin", instructions: "通用官方模板" },
          risk: { id: "balanced", label: "适当", source: "builtin", instructions: "适当官方模板" },
        },
        modules: [],
        execution: { sources: [], effective_rules: "", system_prompt: "执行", user_prompt: "{}" },
        reply: { sources: [], effective_rules: "", system_prompt: "回复", user_prompt: "{}" },
      },
      isLoading: false,
      isFetching: false,
      isError: false,
    })
    useUpdateGlobalSettings.mockReturnValue({ mutate: vi.fn(), isPending: false })

    render(
      <TooltipProvider>
        <PromptProfileCard />
      </TooltipProvider>,
    )

    await user.click(screen.getByText("补充规则"))
    const triggers = screen.getAllByTitle("全屏编辑")
    await user.click(triggers[0])

    const dialog = screen.getByRole("dialog")
    expect(within(dialog).getByText("全局执行规则")).toBeInTheDocument()
    expect(within(dialog).getByRole("textbox", { name: "全局执行规则" })).toHaveValue(
      "## 执行规则\n\n- 用 <system-reminder> 包裹提示\n",
    )

    await user.click(within(dialog).getByRole("button", { name: /预览/ }))
    const preview = screen.getByLabelText("全局执行规则 预览")
    expect(preview.querySelector("h2")).toHaveTextContent("执行规则")
    expect(preview).toHaveTextContent("<system-reminder>")

    await user.click(within(dialog).getByRole("button", { name: "退出全屏" }))
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
  })
})

describe("Agent type display labels", () => {
  afterEach(cleanup)

  it("labels Pi in configured profiles and the registered type selector", () => {
    renderAgentsCard(baseConfig({
      agents: { pi_profile: { ...emptyAgent, type: "pi" } },
    }), ["pi"])

    expect(screen.getByRole("button", { name: /pi_profile/ })).toHaveTextContent("Pi")
    expect(screen.getByRole("combobox", { name: "Agent 类型" })).toHaveTextContent("Pi")
  })
})

// key 变动护栏：删除/重命名如果放开被引用的 agent，会让上游（subscriptions
// 或 a2a.backend_agent）指向不存在的 agent，静默破坏运行时。这些用例把每种
// 引用来源单独钉住。
describe("AgentsConfigCard key-change guardrail", () => {
  afterEach(cleanup)

  it("disables rename and delete for built-in templates", async () => {
    const user = userEvent.setup()
    renderAgentsCard(
      baseConfig({
        agents: {
          subscription_proxy: { ...emptyAgent },
          execution: { ...emptyAgent },
        },
      }),
    )

    // 默认选中排序后的第一个 agent（execution）；先切到 subscription_proxy
    await user.click(screen.getByRole("button", { name: /subscription_proxy/ }))

    expect(screen.getByRole("button", { name: /重命名/ })).toBeDisabled()
    expect(screen.getByRole("button", { name: /删除/ })).toBeDisabled()
  })

  it("disables rename and delete when a subscription still references the agent", async () => {
    const user = userEvent.setup()
    renderAgentsCard(
      baseConfig({
        agents: { custom_ref: { ...emptyAgent } },
        subscriptions: [
          {
            id: "sub-1",
            name: "线上答疑",
            proxy_agent: "custom_ref",
          } as unknown as Config["subscriptions"][number],
        ],
      }),
    )

    await user.click(screen.getByRole("button", { name: /custom_ref/ }))

    expect(screen.getByRole("button", { name: /重命名/ })).toBeDisabled()
    expect(screen.getByRole("button", { name: /删除/ })).toBeDisabled()
  })

  // 回归：a2a.backend_agent 同样按 key 名引用 agents map，之前 referencingSubs
  // 只覆盖 subscriptions 两个字段导致此路径悬空。
  it("disables rename and delete when a2a.backend_agent references the agent", async () => {
    const user = userEvent.setup()
    renderAgentsCard(
      baseConfig({
        agents: { bridge_backend: { ...emptyAgent } },
        a2a: { backend_agent: "bridge_backend" },
      }),
    )

    await user.click(screen.getByRole("button", { name: /bridge_backend/ }))

    expect(screen.getByRole("button", { name: /重命名/ })).toBeDisabled()
    expect(screen.getByRole("button", { name: /删除/ })).toBeDisabled()
  })

  it("allows rename and delete when nothing references the agent", async () => {
    const user = userEvent.setup()
    renderAgentsCard(
      baseConfig({
        agents: {
          free_agent: { ...emptyAgent },
          other: { ...emptyAgent },
        },
        a2a: { backend_agent: "other" }, // 引用别人，不影响 free_agent
      }),
    )

    await user.click(screen.getByRole("button", { name: /free_agent/ }))

    expect(screen.getByRole("button", { name: /重命名/ })).toBeEnabled()
    expect(screen.getByRole("button", { name: /删除/ })).toBeEnabled()
  })
})

// 重命名输入校验：非空 / 合法字符集 / 不撞内置名 / 不撞已有名。合法值放行。
describe("AgentsConfigCard rename validation", () => {
  afterEach(cleanup)

  async function openRenameFor(agent: string, extraAgents: Record<string, typeof emptyAgent> = {}) {
    const user = userEvent.setup()
    renderAgentsCard(
      baseConfig({
        agents: {
          [agent]: { ...emptyAgent },
          ...extraAgents,
        },
      }),
    )
    await user.click(screen.getByRole("button", { name: new RegExp(agent) }))
    await user.click(screen.getByRole("button", { name: /重命名/ }))
    return user
  }

  it("rejects empty and invalid names", async () => {
    const user = await openRenameFor("editable")

    const input = screen.getByPlaceholderText(/新的 agent 名/)
    // 输入非法字符
    await user.clear(input)
    await user.type(input, "1bad")
    expect(screen.getByText(/只允许字母、数字、下划线、连字符/)).toBeInTheDocument()
    expect(screen.getByRole("button", { name: /^确认重命名$/ })).toBeDisabled()

    // 清空 → 名称不能为空
    await user.clear(input)
    expect(screen.getByText("名称不能为空")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: /^确认重命名$/ })).toBeDisabled()
  })

  it("rejects built-in names and existing keys", async () => {
    const user = await openRenameFor("editable", { taken: { ...emptyAgent } })

    const input = screen.getByPlaceholderText(/新的 agent 名/)
    await user.clear(input)
    await user.type(input, "subscription_proxy")
    expect(screen.getByText("不能使用内置模板名")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: /^确认重命名$/ })).toBeDisabled()

    await user.clear(input)
    await user.type(input, "taken")
    expect(screen.getByText("已存在同名 agent")).toBeInTheDocument()
    expect(screen.getByRole("button", { name: /^确认重命名$/ })).toBeDisabled()
  })

  it("enables submit for a valid new name", async () => {
    const user = await openRenameFor("editable")

    const input = screen.getByPlaceholderText(/新的 agent 名/)
    await user.clear(input)
    await user.type(input, "new_name")
    expect(screen.queryByText(/只允许|不能|已存在|不能为空/)).not.toBeInTheDocument()
    expect(screen.getByRole("button", { name: /^确认重命名$/ })).toBeEnabled()
  })
})

describe("SessionsCard", () => {
  afterEach(cleanup)
  const row = (index: number) => ({ key: `key-${index}`, name: `任务 ${index}`, role: "execution", source: "示例群", agent_type: "codex", session_id: `native-${index}`, work_dir: "/workspace/project", state_dir: "/state/session", status: "idle", blocked_reason: "" })

  it("shows eight sessions, expands the rest and sends only the selected identity", async () => {
    const user = userEvent.setup()
    const mutate = vi.fn()
    useOpenSessionTerminal.mockReturnValue({ mutate, isPending: false })
    useSessionShortcuts.mockReturnValue({ data: Array.from({ length: 10 }, (_, i) => row(i)) })
    render(<SessionsCard />)
    expect(screen.getAllByRole("listitem")).toHaveLength(8)
    await user.click(screen.getByRole("button", { name: "查看其余 2 个会话" }))
    expect(screen.getAllByRole("listitem")).toHaveLength(10)
    await user.click(screen.getByRole("button", { name: "继续对话：任务 9" }))
    expect(mutate).toHaveBeenCalledWith({ key: "key-9", session_id: "native-9" }, expect.any(Object))
    await user.click(screen.getByRole("button", { name: "收起会话" }))
    expect(screen.getAllByRole("listitem")).toHaveLength(8)
  })

  it("labels Pi sessions while retaining their backend identity", () => {
    useOpenSessionTerminal.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useSessionShortcuts.mockReturnValue({ data: [{ ...row(1), agent_type: "pi" }] })
    render(<SessionsCard />)
    expect(screen.getByText("Pi")).toBeInTheDocument()
    expect(screen.getByText("native-1")).toBeInTheDocument()
  })

  it("disables unsupported sessions and preserves diagnostics in details", () => {
    useOpenSessionTerminal.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useSessionShortcuts.mockReturnValue({ data: [{ ...row(1), agent_type: "loopat", blocked_reason: "暂不支持 TUI 恢复" }] })
    render(<SessionsCard />)
    expect(screen.getByRole("button", { name: "继续对话：任务 1" })).toBeDisabled()
    expect(screen.getByText("暂不支持 TUI 恢复")).toBeVisible()
    expect(screen.getByText("native-1").closest("details")).not.toHaveAttribute("open")
  })

  it.each([
    ["deepseek", /DeepSeek Harness/],
    ["antigravity", /Antigravity/],
  ] as const)("labels %s while keeping unsupported terminal recovery disabled", (type, label) => {
    useOpenSessionTerminal.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useSessionShortcuts.mockReturnValue({ data: [{ ...row(2), agent_type: type, blocked_reason: "暂不支持 TUI 恢复" }] })
    render(<SessionsCard />)
    expect(screen.getByText(label)).toBeVisible()
    expect(screen.getByRole("button", { name: "继续对话：任务 2" })).toBeDisabled()
  })

  it("distinguishes loading, error and empty states", () => {
    useOpenSessionTerminal.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useSessionShortcuts.mockReturnValue({ isLoading: true })
    const view = render(<SessionsCard />)
    expect(screen.getByText("正在加载会话…")).toBeVisible()
    useSessionShortcuts.mockReturnValue({ isError: true, refetch: vi.fn() })
    view.rerender(<SessionsCard />)
    expect(screen.getByRole("button", { name: "重试" })).toBeVisible()
    useSessionShortcuts.mockReturnValue({ data: [] })
    view.rerender(<SessionsCard />)
    expect(screen.getByText("暂无会话。")).toBeVisible()
  })
})

describe("DwsCard", () => {
  afterEach(cleanup)

  it("offers upgrade instead of login or identity override for an authenticated old DWS", async () => {
    const user = userEvent.setup()
    const mutate = vi.fn()
    useDwsStatus.mockReturnValue({
      data: {
        installed: true,
        bin: "/tmp/dws",
        authenticated: true,
        version_ok: false,
        minimum_version: "1.0.55",
        version_error: {
          kind: "version_too_old",
          message: "DWS 1.0.44 版本过低，cc-stand 最低要求 1.0.55。",
          hint: "请点击“一键升级并修复”。",
        },
        self_ok: false,
        install_command: "install dws",
        login_command: "dws auth login",
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useFixDws.mockReturnValue({ mutate, isPending: false })
    useDwsInstall.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useOverrideSelf.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsAuthorization.mockReturnValue({ data: undefined, isLoading: false, isFetching: false, isError: false, refetch: vi.fn() })
    useGrantDwsAuthorization.mockReturnValue({ mutate: vi.fn(), isPending: false })

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <DwsCard />
        </TooltipProvider>
      </QueryClientProvider>,
    )

    expect(screen.getByText("DWS 版本过低（最低 1.0.55）")).toBeInTheDocument()
    expect(screen.queryByText("反推并保存")).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "升级并修复" }))
    expect(mutate).toHaveBeenCalledWith(undefined, expect.any(Object))
  })

  it("manages one profile and requires confirmation before recommended authorization", async () => {
    const user = userEvent.setup()
    const grant = vi.fn()
    useDwsStatus.mockReturnValue({
      data: {
        installed: true,
        bin: "/tmp/fake-dws",
        authenticated: true,
        version_ok: true,
        minimum_version: "1.0.55",
        self_ok: true,
        self: { name: "Tester", nick: "Tester", userId: "u1", openId: "o1" },
        authorization: {
          state: "partial",
          all_granted: false,
          profile_count: 1,
          pending_count: 1,
          blocked_count: 0,
          login: "ready",
          organization_policy: "allowed",
          application_permission: "ready",
          behavior_authorization: "partial",
          message: "部分 DWS 能力可能受影响",
        },
        install_command: "install dws",
        login_command: "dws auth login",
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useFixDws.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsInstall.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useOverrideSelf.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsAuthorization.mockReturnValue({
      data: {
        plan_id: "plan-current",
        summary: {
          state: "partial",
          all_granted: false,
          profile_count: 1,
          pending_count: 1,
          blocked_count: 0,
          login: "ready",
          organization_policy: "allowed",
          application_permission: "ready",
          behavior_authorization: "partial",
          message: "部分 DWS 能力可能受影响",
        },
        profiles: [{
          profile: "corp-a:user-a",
          corp_id: "corp-a",
          organization: "示例组织",
          account: "测试账号",
          status: "active",
          active: true,
          primary: true,
          current: true,
          deletable: true,
          referenced_subscriptions: 0,
          state: "partial",
          all_granted: false,
          pending_count: 1,
          blocked_count: 0,
          items: [{
            scope: "chat.message:send",
            product_code: "chat",
            product_name: "群聊",
            display_name: "发送群消息",
            risk_level: "medium",
            current_status: "not_granted",
            grantable: true,
            plan_status: "selected",
            grant_type: "permanent",
          }],
          selected_scopes: ["chat.message:send"],
          skipped_scopes: [],
          pending_scopes: [],
        }],
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useGrantDwsAuthorization.mockReturnValue({ mutate: grant, isPending: false })
    useDeleteDwsProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <DwsCard />
        </TooltipProvider>
      </QueryClientProvider>,
    )

    expect(screen.getByText("DWS 已登录：Tester")).toBeInTheDocument()
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    const organizationHeading = screen.getByRole("heading", { name: "示例组织" })
    expect(screen.getByLabelText("序号 1")).toHaveTextContent("01")
    expect(organizationHeading.parentElement).not.toHaveTextContent("当前")
    expect(screen.getByText(/测试账号/)).toHaveTextContent("corp-a:user-a")
    expect(screen.queryByText("待处理")).not.toBeInTheDocument()
    expect(screen.queryByText("已全部授权")).not.toBeInTheDocument()
    expect(screen.queryByRole("note", { name: "授权风险说明" })).not.toBeInTheDocument()

    await user.click(screen.getByRole("button", { name: "申请授权" }))
    expect(screen.getByRole("note", { name: "授权风险说明" })).toHaveTextContent("持续监控、合理约束 Agent 行为")
    expect(screen.getByLabelText("授权命令 corp-a:user-a")).toHaveTextContent(
      "dws pat chmod --recommend --grant-type permanent --yes --format json --profile corp-a:user-a",
    )
    expect(screen.getByRole("button", { name: "确认并授权" })).toBeDisabled()
    await user.click(screen.getByRole("checkbox", { name: /我已阅读风险说明/ }))
    await user.click(screen.getByRole("button", { name: "确认并授权" }))
    expect(grant).toHaveBeenCalledWith(
      expect.objectContaining({
        profile: "corp-a:user-a",
        grant_type: "permanent",
        confirmed: true,
      }),
      expect.any(Object),
    )

    await act(async () => {
      grant.mock.calls.at(-1)?.[1]?.onSuccess({
        status: "completed",
        results: [{ profile: "corp-a:user-a", organization: "示例组织", scopes: [], status: "completed" }],
        details: {
          summary: {
            state: "available",
            all_granted: false,
            profile_count: 1,
            pending_count: 0,
            blocked_count: 0,
            login: "ready",
            organization_policy: "unknown",
            application_permission: "unknown",
            behavior_authorization: "unknown",
          },
          profiles: [],
        },
      })
    })
    expect(screen.queryByRole("checkbox", { name: /我已阅读风险说明/ })).not.toBeInTheDocument()
  })

  it.each([
    {
      name: "null profiles",
      details: {
        summary: {
          state: "unavailable",
          all_granted: false,
          profile_count: 1,
          pending_count: 0,
          blocked_count: 0,
          login: "ready",
          organization_policy: "unknown",
          application_permission: "unknown",
          behavior_authorization: "unknown",
          message: "部分 DWS 能力可能受影响",
        },
        profiles: null,
      },
    },
    {
      name: "null profile items",
      details: {
        summary: {
          state: "unavailable",
          all_granted: false,
          profile_count: 1,
          pending_count: 0,
          blocked_count: 0,
          login: "ready",
          organization_policy: "unknown",
          application_permission: "unknown",
          behavior_authorization: "unknown",
          message: "部分 DWS 能力可能受影响",
        },
        profiles: [{
          profile: "corp-a",
          organization: "corp-a",
          primary: true,
          state: "unavailable",
          all_granted: false,
          pending_count: 0,
          blocked_count: 0,
          items: null,
          selected_scopes: null,
          skipped_scopes: null,
          pending_scopes: null,
          issue: {
            kind: "authorization_plan_unavailable",
            message: "DWS 未返回只读行为授权计划。",
            hint: "等待 DWS 提供稳定的只读计划接口。",
          },
        }],
      },
    },
  ])("keeps inline authorization usable for $name", ({ details }) => {
    useDwsStatus.mockReturnValue({
      data: {
        installed: true,
        bin: "/tmp/fake-dws",
        authenticated: true,
        version_ok: true,
        minimum_version: "1.0.55",
        self_ok: true,
        self: { name: "Tester", nick: "Tester", userId: "u1", openId: "o1" },
        authorization: details.summary,
        install_command: "install dws",
        login_command: "dws auth login",
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useFixDws.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsInstall.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useOverrideSelf.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsAuthorization.mockReturnValue({ data: details, isLoading: false, isFetching: false, isError: false, refetch: vi.fn() })
    useGrantDwsAuthorization.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDeleteDwsProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <DwsCard />
        </TooltipProvider>
      </QueryClientProvider>,
    )

    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    expect(screen.getByText("DWS Profile")).toBeInTheDocument()
    expect(screen.queryByText("待处理")).not.toBeInTheDocument()
    expect(screen.queryByRole("note", { name: "授权风险说明" })).not.toBeInTheDocument()
  })

  it("requires an inline confirmation before deleting one exact profile", async () => {
    const user = userEvent.setup()
    const removeProfile = vi.fn()
    const summary = {
      state: "all_granted",
      all_granted: true,
      profile_count: 1,
      pending_count: 0,
      blocked_count: 0,
      login: "ready",
      organization_policy: "allowed",
      application_permission: "ready",
      behavior_authorization: "granted",
      message: "全部 DWS 能力已授权",
    }
    useDwsStatus.mockReturnValue({
      data: {
        installed: true,
        bin: "/tmp/fake-dws",
        authenticated: true,
        version_ok: true,
        minimum_version: "1.0.55",
        self_ok: true,
        self: { name: "Tester", nick: "Tester", userId: "u1", openId: "o1" },
        authorization: summary,
        install_command: "install dws",
        login_command: "dws auth login",
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useFixDws.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsInstall.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useOverrideSelf.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsAuthorization.mockReturnValue({
      data: {
        plan_id: "plan-granted",
        summary,
        profiles: [{
          profile: "corp-a:user-a",
          corp_id: "corp-a",
          organization: "示例组织",
          account: "测试账号",
          status: "active",
          active: true,
          primary: true,
          current: true,
          deletable: true,
          referenced_subscriptions: 0,
          state: "all_granted",
          all_granted: true,
          pending_count: 0,
          blocked_count: 0,
          items: [],
          selected_scopes: [],
          skipped_scopes: [],
          pending_scopes: [],
        }],
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useGrantDwsAuthorization.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDeleteDwsProfile.mockReturnValue({ mutate: removeProfile, isPending: false })

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <DwsCard />
        </TooltipProvider>
      </QueryClientProvider>,
    )

    expect(screen.queryByText("全部 DWS 能力已授权")).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "删除" }))
    expect(screen.getByLabelText("删除命令 corp-a:user-a")).toHaveTextContent(
      "dws auth logout --yes --format json --profile corp-a:user-a",
    )
    expect(screen.getByRole("button", { name: "确认删除" })).toBeDisabled()
    await user.click(screen.getByRole("checkbox", { name: "我确认删除这个 DWS profile。" }))
    await user.click(screen.getByRole("button", { name: "确认删除" }))
    expect(removeProfile).toHaveBeenCalledWith(
      { profile: "corp-a:user-a", confirmed: true },
      expect.any(Object),
    )
  })

  it("keeps every profile visible and explains referenced-profile deletion on hover", async () => {
    const user = userEvent.setup()
    const summary = {
      state: "partial",
      all_granted: false,
      profile_count: 2,
      pending_count: 1,
      blocked_count: 0,
      login: "ready",
      organization_policy: "unknown",
      application_permission: "unknown",
      behavior_authorization: "partial",
      message: "部分 DWS 能力可能受影响",
    }
    useDwsStatus.mockReturnValue({
      data: {
        installed: true,
        bin: "/tmp/fake-dws",
        authenticated: true,
        version_ok: true,
        minimum_version: "1.0.55",
        self_ok: true,
        self: { name: "Tester", nick: "Tester", userId: "u1", openId: "o1" },
        authorization: summary,
        install_command: "install dws",
        login_command: "dws auth login",
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useFixDws.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsInstall.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useOverrideSelf.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsAuthorization.mockReturnValue({
      data: {
        plan_id: "multi-profile-plan",
        summary,
        profiles: [
          {
            profile: "corp-primary:user-a",
            corp_id: "corp-primary",
            organization: "主组织",
            account: "主账号",
            status: "active",
            active: true,
            primary: true,
            current: false,
            deletable: false,
            referenced_subscriptions: 2,
            state: "partial",
            all_granted: false,
            pending_count: 1,
            blocked_count: 0,
            items: [{
              scope: "chat.message:send",
              product_code: "chat",
              product_name: "群聊",
              display_name: "发送群消息",
              risk_level: "medium",
              current_status: "not_granted",
              grantable: true,
              plan_status: "selected",
              grant_type: "permanent",
            }],
            selected_scopes: ["chat.message:send"],
            skipped_scopes: [],
            pending_scopes: [],
          },
          {
            profile: "corp-current:user-b",
            corp_id: "corp-current",
            organization: "当前协作组织",
            account: "协作账号",
            status: "expired",
            active: false,
            primary: false,
            current: true,
            deletable: true,
            referenced_subscriptions: 0,
            state: "unavailable",
            all_granted: false,
            pending_count: 0,
            blocked_count: 0,
            items: [],
            selected_scopes: [],
            skipped_scopes: [],
            pending_scopes: [],
            issue: { kind: "authorization_plan_unavailable", message: "DWS 未返回只读行为授权计划。" },
          },
        ],
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useGrantDwsAuthorization.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDeleteDwsProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <DwsCard />
        </TooltipProvider>
      </QueryClientProvider>,
    )

    const profileList = screen.getByRole("list", { name: "DWS profiles" })
    expect(within(profileList).getAllByRole("listitem")).toHaveLength(2)
    const primaryRow = screen.getByRole("heading", { name: "主组织" }).closest('[role="listitem"]') as HTMLElement
    const expiredRow = screen.getByRole("heading", { name: "当前协作组织" }).closest('[role="listitem"]') as HTMLElement
    expect(within(primaryRow).getByLabelText("序号 1")).toHaveTextContent("01")
    expect(within(expiredRow).getByLabelText("序号 2")).toHaveTextContent("02")
    expect(primaryRow).toHaveTextContent("主账号 · corp-primary:user-a")
    expect(expiredRow).toHaveTextContent("协作账号 · corp-current:user-b")
    expect(within(primaryRow).queryByText("Primary")).not.toBeInTheDocument()
    expect(primaryRow).not.toHaveTextContent("仍被 2 个订阅使用")
    expect(within(primaryRow).getByRole("button", { name: "删除" })).toBeDisabled()
    await user.hover(within(primaryRow).getByLabelText("删除不可用：仍被 2 个订阅使用"))
    expect(await screen.findByRole("tooltip")).toHaveTextContent("仍被 2 个订阅使用")
    expect(within(expiredRow).queryByText("当前", { selector: "span" })).not.toBeInTheDocument()
    expect(expiredRow).toHaveTextContent("已失效")
    expect(within(expiredRow).getByRole("button", { name: "申请授权" })).toBeDisabled()
    expect(within(expiredRow).getByRole("button", { name: "删除" })).toBeEnabled()
    expect(screen.queryByText("待处理")).not.toBeInTheDocument()
  })

  it("keeps authorization available for an authenticated profile with degraded self identity", () => {
    useDwsStatus.mockReturnValue({
      data: {
        installed: true,
        bin: "/tmp/fake-dws",
        authenticated: true,
        version_ok: true,
        minimum_version: "1.0.55",
        self_ok: false,
        authorization: {
          state: "unavailable",
          all_granted: false,
          profile_count: 1,
          pending_count: 0,
          blocked_count: 0,
          login: "ready",
          organization_policy: "unknown",
          application_permission: "unknown",
          behavior_authorization: "unknown",
          message: "部分 DWS 能力可能受影响",
        },
        install_command: "install dws",
        login_command: "dws auth login",
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useFixDws.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsInstall.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useOverrideSelf.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsAuthorization.mockReturnValue({ data: { summary: {}, profiles: [] }, isLoading: false, isFetching: false, isError: false, refetch: vi.fn() })
    useGrantDwsAuthorization.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDeleteDwsProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <DwsCard />
        </TooltipProvider>
      </QueryClientProvider>,
    )

    expect(screen.getByRole("button", { name: "重新登录 DWS" })).toBeInTheDocument()
    expect(screen.getByText("DWS Profile")).toBeInTheDocument()
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
  })

  it("does not render detected scope state even when a legacy payload includes plan items", async () => {
    const user = userEvent.setup()
    const item = (scope: string, planStatus: string, grantable: boolean) => ({
      scope,
      product_code: "chat",
      product_name: "群聊",
      display_name: scope,
      risk_level: "medium",
      current_status: planStatus === "granted" ? "granted" : "not_granted",
      grantable,
      plan_status: planStatus,
      grant_type: "permanent",
    })
    const summary = {
      state: "partial",
      all_granted: false,
      profile_count: 1,
      pending_count: 1,
      blocked_count: 3,
      login: "ready",
      organization_policy: "allowed",
      application_permission: "ready",
      behavior_authorization: "partial",
      message: "部分 DWS 能力可能受影响",
    }
    useDwsStatus.mockReturnValue({
      data: {
        installed: true,
        bin: "/tmp/fake-dws",
        authenticated: true,
        version_ok: true,
        minimum_version: "1.0.55",
        self_ok: true,
        self: { name: "Tester", nick: "Tester", userId: "u1", openId: "o1" },
        authorization: summary,
        install_command: "install dws",
        login_command: "dws auth login",
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useFixDws.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsInstall.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useOverrideSelf.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDwsAuthorization.mockReturnValue({
      data: {
        plan_id: "plan-current",
        summary,
        profiles: [{
          profile: "corp-a:user-a",
          corp_id: "corp-a",
          organization: "示例组织",
          account: "测试账号",
          status: "active",
          active: true,
          primary: true,
          current: true,
          deletable: true,
          referenced_subscriptions: 0,
          state: "partial",
          all_granted: false,
          pending_count: 1,
          blocked_count: 3,
          items: [
            item("scope.selected", "selected", true),
            item("scope.granted", "granted", false),
            item("scope.pending", "pending", false),
            item("scope.skipped", "skipped", false),
            item("scope.unselected", "unselected", false),
            item("scope.not-grantable", "selected", false),
          ],
          selected_scopes: ["scope.selected", "scope.not-grantable"],
          skipped_scopes: ["scope.skipped"],
          pending_scopes: ["scope.pending"],
        }],
      },
      isLoading: false,
      isFetching: false,
      isError: false,
      refetch: vi.fn(),
    })
    useGrantDwsAuthorization.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useDeleteDwsProfile.mockReturnValue({ mutate: vi.fn(), isPending: false })

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <DwsCard />
        </TooltipProvider>
      </QueryClientProvider>,
    )
    expect(screen.queryByText("scope.selected")).not.toBeInTheDocument()
    expect(screen.queryByText(/项待授权/)).not.toBeInTheDocument()
    expect(screen.queryByText("已全部授权")).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "申请授权" }))
    expect(screen.getByRole("note", { name: "授权风险说明" })).toHaveTextContent("不预先检测或展示具体 scope")
  })
})

describe("waitForServerVersion", () => {
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  function stubStatus(body: unknown) {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => ({ ok: true, json: async () => body })),
    )
  }

  it("resolves once the server reports the expected version", async () => {
    stubStatus({ version: "v2.1.8" })
    await expect(waitForServerVersion("v2.1.8", 1000)).resolves.toBeUndefined()
  })

  it("fails fast with 更新未生效 when the backend flags the restart unconfirmed", async () => {
    vi.useFakeTimers()
    stubStatus({
      version: "v2.1.7",
      pending_update: { expected_version: "v2.1.8", unconfirmed: true },
    })
    await expect(waitForServerVersion("v2.1.8", 45_000)).rejects.toThrow("更新未生效，请重试")
  })

  it("reports 更新未生效 instead of a bare timeout when the old version keeps serving", async () => {
    stubStatus({ version: "v2.1.7" })
    await expect(waitForServerVersion("v2.1.8", 50)).rejects.toThrow(
      /更新未生效，请重试.*v2\.1\.7/,
    )
  })

  it("keeps the plain timeout message when the server never answers", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        throw new Error("connection refused")
      }),
    )
    await expect(waitForServerVersion("v2.1.8", 50)).rejects.toThrow("connection refused")
  })
})

describe("Agent Profile global defaults", () => {
  afterEach(cleanup)

  it.each(["Proxy", "Execution"])("sets the selected saved profile as the %s default without rewriting subscriptions", async (role) => {
    const user = userEvent.setup()
    const config = baseConfig({ agents: { custom: { ...emptyAgent } }, default_proxy_agent: "subscription_proxy", default_execution_agent: "execution" })
    renderAgentsCard(config)
    await user.click(screen.getByRole("button", { name: `设为 ${role} 全局默认` }))
    expect(useUpdateConfig().mutate).toHaveBeenCalledWith(
      { ...config, [role === "Proxy" ? "default_proxy_agent" : "default_execution_agent"]: "custom" },
      expect.any(Object),
    )
  })

  it("protects a custom default from deletion and rename", () => {
    renderAgentsCard(baseConfig({ agents: { custom: { ...emptyAgent } }, default_proxy_agent: "custom" }))
    expect(screen.getByRole("button", { name: "Proxy 全局默认" })).toBeDisabled()
    expect(screen.getByRole("button", { name: /重命名/ })).toBeDisabled()
    expect(screen.getByRole("button", { name: /删除/ })).toBeDisabled()
  })
})

describe("DefaultSubscriptionsCard reply rules", () => {
  afterEach(cleanup)

  const rule = (reply_rules = "") => ({
    enabled: true,
    first_match: "create_and_process" as const,
    send_policy: "approval" as const,
    reply_rules,
  })

  function renderCard(config: Config, mutate = vi.fn()) {
    useConfig.mockReturnValue({ data: config, isLoading: false, isError: false })
    useUpdateConfig.mockReturnValue({ mutate, isPending: false })
    render(
      <TooltipProvider>
        <DefaultSubscriptionsCard />
      </TooltipProvider>,
    )
    return mutate
  }

  it("saves trimmed direct reply rules without touching sibling fields", async () => {
    const user = userEvent.setup()
    const mutate = renderCard(
      baseConfig({
        runtime: {
          listen_interval: 3_000_000_000,
          default_subscriptions: { direct: rule(), group_mentions: rule("群规则") },
        },
      }),
    )

    const save = screen.getByRole("button", { name: "保存私聊默认回复规则" })
    expect(save).toBeDisabled()
    await user.type(screen.getByRole("textbox", { name: "私聊默认回复规则" }), "  先给结论  ")
    expect(save).toBeEnabled()
    await user.click(save)

    expect(mutate).toHaveBeenCalledWith(
      expect.objectContaining({
        runtime: {
          listen_interval: 3_000_000_000,
          default_subscriptions: {
            direct: rule("先给结论"),
            group_mentions: rule("群规则"),
          },
        },
      }),
      expect.any(Object),
    )
  })

  it("disables the editor when the panel is off", () => {
    renderCard(
      baseConfig({
        runtime: {
          default_subscriptions: {
            direct: { ...rule("x"), enabled: false },
            group_mentions: rule(),
          },
        },
      }),
    )
    expect(screen.getByRole("textbox", { name: "私聊默认回复规则" })).toBeDisabled()
    expect(screen.getByRole("button", { name: "保存私聊默认回复规则" })).toBeDisabled()
  })

  it("reports an error when the server drops reply_rules", async () => {
    const user = userEvent.setup()
    const { errorToast } = await import("@/lib/error-toast")
    const config = baseConfig({
      runtime: { default_subscriptions: { direct: rule(), group_mentions: rule() } },
    })
    const mutate = vi.fn((_next: Config, opts: { onSuccess?: (saved: Config) => void }) => {
      opts.onSuccess?.(
        baseConfig({
          runtime: {
            default_subscriptions: {
              direct: { enabled: true, first_match: "create_and_process", send_policy: "approval" },
              group_mentions: rule(),
            },
          },
        }),
      )
    })
    renderCard(config, mutate)

    await user.type(screen.getByRole("textbox", { name: "私聊默认回复规则" }), "先给结论")
    const { toast } = await import("sonner")
    vi.mocked(toast.success).mockClear()
    await user.click(screen.getByRole("button", { name: "保存私聊默认回复规则" }))

    expect(errorToast).toHaveBeenCalledWith("服务端未保存回复规则，请升级 cc-stand server")
    expect(toast.success).not.toHaveBeenCalled()
  })
})
