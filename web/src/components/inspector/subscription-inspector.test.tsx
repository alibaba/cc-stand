import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"

const {
  useConfig,
  useNewSession,
  useOpenCodexProject,
  useResetExecutionSession,
  useSessionShortcuts,
  useSubscription,
} = vi.hoisted(() => ({
  useConfig: vi.fn(),
  useNewSession: vi.fn(),
  useOpenCodexProject: vi.fn(),
  useResetExecutionSession: vi.fn(),
  useSessionShortcuts: vi.fn(),
  useSubscription: vi.fn(),
}))

vi.mock("@/api/queries", () => ({
  useConfig,
  useNewSession,
  useOpenCodexProject,
  useResetExecutionSession,
  useSessionShortcuts,
  useSubscription,
}))

import {
  AgentSessionSection,
  CrossSubscriptionCoordinationField,
  PreRoundOwnerReplyField,
  SubscriptionRulesEditor,
  SubscriptionAgentProfileSelect,
  crossSubscriptionCoordinationMode,
  effectivePreRoundOwnerReply,
  isCoordinationSource,
  preRoundOwnerReplyMode,
} from "@/components/inspector/subscription-inspector"
import { TooltipProvider } from "@/components/ui/tooltip"
import type { Subscription } from "@/types/api"

function subscription(
  sourceType: "user" | "group",
  overrides: Partial<Subscription> = {},
): Subscription {
  return {
    id: "sub-test",
    name: "测试订阅",
    platform: "dingtalkdws",
    source: { type: sourceType, target: "target-test" },
    mode: "translate_private",
    send_policy: "approval",
    rules: "",
    execution_rules: "",
    reply_rules: "",
    ...overrides,
  }
}

describe("cross-subscription coordination inspector control", () => {
  afterEach(cleanup)

  it("maps omitted, enabled, and disabled overrides to the tri-state control", () => {
    expect(crossSubscriptionCoordinationMode(undefined)).toBe("inherit")
    expect(crossSubscriptionCoordinationMode(null)).toBe("inherit")
    expect(crossSubscriptionCoordinationMode(true)).toBe("on")
    expect(crossSubscriptionCoordinationMode(false)).toBe("off")
  })

  it("is available to every direct and group agent role", () => {
    expect(isCoordinationSource(subscription("user"))).toBe(true)
    expect(isCoordinationSource(subscription("group"))).toBe(true)
    expect(
      isCoordinationSource(subscription("user", { agent_role: "global" })),
    ).toBe(true)
    expect(
      isCoordinationSource(subscription("user", { owner_name: "账号本人" })),
    ).toBe(true)
    expect(
      isCoordinationSource(subscription("group", { agent_role: "global" })),
    ).toBe(true)
  })

  it("emits undefined for inherit and booleans for explicit overrides", async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(
      <TooltipProvider>
        <CrossSubscriptionCoordinationField
          value={undefined}
          globalEnabled={false}
          onChange={onChange}
        />
      </TooltipProvider>,
    )

    expect(screen.getByText("当前继承全局默认：关闭")).toBeInTheDocument()
    await user.click(screen.getByRole("radio", { name: "开启" }))
    await user.click(screen.getByRole("radio", { name: "关闭" }))
    await user.click(screen.getByRole("radio", { name: "继承" }))

    expect(onChange.mock.calls).toEqual([[true], [false], [undefined]])
  })

  it("shows administrator authority and preserves the ordinary override after demotion", () => {
    const onChange = vi.fn()
    const field = (administrator: boolean) => (
      <TooltipProvider>
        <CrossSubscriptionCoordinationField
          value={false}
          globalEnabled={false}
          administrator={administrator}
          onChange={onChange}
        />
      </TooltipProvider>
    )
    const { rerender } = render(field(true))
    expect(screen.getByText("全局管理已开启主动协调；接收和回传始终可用")).toBeInTheDocument()
    expect(screen.queryByRole("radio")).not.toBeInTheDocument()

    rerender(field(false))
    expect(screen.getByRole("radio", { name: "关闭" })).toBeChecked()
    expect(onChange).not.toHaveBeenCalled()
  })
})

describe("subscription rules editor", () => {
  afterEach(cleanup)

  it("keeps subscription customization to two compact per-turn rule fields", async () => {
    const user = userEvent.setup()
    const onExecutionRulesChange = vi.fn()
    const onReplyRulesChange = vi.fn()
    const onSave = vi.fn()
    const onReset = vi.fn()

    render(
      <TooltipProvider>
        <SubscriptionRulesEditor
          executionRules="先核对范围"
          replyRules="先说结论"
          dirty
          onExecutionRulesChange={onExecutionRulesChange}
          onReplyRulesChange={onReplyRulesChange}
          onSave={onSave}
          onReset={onReset}
        />
      </TooltipProvider>,
    )

    const execution = screen.getByLabelText("执行规则")
    const reply = screen.getByLabelText("回复规则")
    expect(execution).toHaveAttribute("rows", "4")
    expect(reply).toHaveAttribute("rows", "4")
    expect(screen.getByText(/随每个订阅 turn 传入/)).toBeInTheDocument()
    expect(screen.queryByText("Prompt 角色")).not.toBeInTheDocument()
    expect(screen.queryByText("继承全局 Prompt")).not.toBeInTheDocument()

    await user.type(execution, "，再执行")
    await user.type(reply, "，保持简短")
    await user.click(screen.getByRole("button", { name: "保存规则" }))
    await user.click(screen.getByRole("button", { name: "还原" }))

    expect(onExecutionRulesChange).toHaveBeenCalled()
    expect(onReplyRulesChange).toHaveBeenCalled()
    expect(onSave).toHaveBeenCalledTimes(1)
    expect(onReset).toHaveBeenCalledTimes(1)
  })

  // 单对话规则和全局规则一样是 Markdown，实际会长到几十行。全屏入口必须覆盖这两个
  // 字段，且全屏里的编辑要回流到同一个 onChange，否则「保存规则」会存下旧值。
  it("opens each per-conversation rule field fullscreen and keeps the same onChange binding", async () => {
    const user = userEvent.setup()
    const onExecutionRulesChange = vi.fn()
    const onReplyRulesChange = vi.fn()

    render(
      <TooltipProvider>
        <SubscriptionRulesEditor
          executionRules={"## 执行规则\n\n- 用 <system-reminder> 包裹提示\n"}
          replyRules="先说结论"
          dirty={false}
          onExecutionRulesChange={onExecutionRulesChange}
          onReplyRulesChange={onReplyRulesChange}
          onSave={vi.fn()}
          onReset={vi.fn()}
        />
      </TooltipProvider>,
    )

    expect(screen.getByLabelText("执行规则")).toHaveAttribute(
      "id",
      "sub-execution-rules-edit",
    )
    expect(screen.getByLabelText("回复规则")).toHaveAttribute(
      "id",
      "sub-reply-rules-edit",
    )

    const triggers = screen.getAllByTitle("全屏编辑")
    expect(triggers).toHaveLength(2)
    await user.click(triggers[0])

    const dialog = screen.getByRole("dialog")
    expect(within(dialog).getByText("执行规则")).toBeInTheDocument()
    const fullscreenInput = within(dialog).getByRole("textbox", {
      name: "执行规则",
    })
    expect(fullscreenInput).toHaveValue(
      "## 执行规则\n\n- 用 <system-reminder> 包裹提示\n",
    )

    await user.type(fullscreenInput, "!")
    expect(onExecutionRulesChange).toHaveBeenCalled()

    await user.click(within(dialog).getByRole("button", { name: /预览/ }))
    const preview = screen.getByLabelText("执行规则 预览")
    expect(preview.querySelector("h2")).toHaveTextContent("执行规则")
    expect(preview).toHaveTextContent("<system-reminder>")

    await user.click(within(dialog).getByRole("button", { name: "退出全屏" }))
    await waitFor(() =>
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
    )

    // 两个字段各自绑定自己的 onChange，串线会让「保存规则」把内容写进另一个字段。
    onExecutionRulesChange.mockClear()
    await user.click(screen.getAllByTitle("全屏编辑")[1])

    const replyDialog = screen.getByRole("dialog")
    expect(within(replyDialog).getByText("回复规则")).toBeInTheDocument()
    const replyInput = within(replyDialog).getByRole("textbox", {
      name: "回复规则",
    })
    expect(replyInput).toHaveValue("先说结论")

    await user.type(replyInput, "！")
    expect(onReplyRulesChange).toHaveBeenCalled()
    expect(onExecutionRulesChange).not.toHaveBeenCalled()

    await user.click(within(replyDialog).getByRole("button", { name: "退出全屏" }))
    await waitFor(() =>
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
    )
  })

  // 规则正文是自由文本，预览必须把 HTML 当字面量渲染。react-markdown 默认不解析原始
  // HTML，所以现在是安全的；这条用例把它钉住——以后谁给共享编辑器加上 rehype-raw，
  // 会在这里失败，而不是静默引入 XSS。
  it("renders raw HTML in the rule preview as literal text instead of live DOM", async () => {
    const user = userEvent.setup()

    render(
      <TooltipProvider>
        <SubscriptionRulesEditor
          executionRules={
            '# 探针\n\n<img src=x onerror="window.__xss=true">\n\n<a href="javascript:void 0">click</a>\n'
          }
          replyRules=""
          dirty={false}
          onExecutionRulesChange={vi.fn()}
          onReplyRulesChange={vi.fn()}
          onSave={vi.fn()}
          onReset={vi.fn()}
        />
      </TooltipProvider>,
    )

    await user.click(screen.getAllByTitle("全屏编辑")[0])
    const dialog = screen.getByRole("dialog")
    await user.click(within(dialog).getByRole("button", { name: /预览/ }))

    const preview = screen.getByLabelText("执行规则 预览")
    expect(preview.querySelectorAll("img")).toHaveLength(0)
    expect(preview.querySelectorAll("script")).toHaveLength(0)
    expect(preview.querySelectorAll("a")).toHaveLength(0)
    expect(preview).toHaveTextContent('<img src=x onerror="window.__xss=true">')
  })
})

describe("pre-round owner-reply tri-state control", () => {
  afterEach(cleanup)

  it("maps omitted, enabled, and disabled overrides to the tri-state control", () => {
    expect(preRoundOwnerReplyMode(undefined)).toBe("inherit")
    expect(preRoundOwnerReplyMode(null)).toBe("inherit")
    expect(preRoundOwnerReplyMode(true)).toBe("on")
    expect(preRoundOwnerReplyMode(false)).toBe("off")
  })

  // The inheritance rule must match Go's
  // SubscriptionConfig.ShouldSkipPreRoundOwnerReplied bit for bit, otherwise the
  // control displays a "跟随" state the backend does not honour.
  it("resolves inheritance exactly like the Go accessor", () => {
    // unset + unset -> on (send-time gate defaults to true)
    expect(effectivePreRoundOwnerReply(undefined, undefined)).toBe(true)
    expect(effectivePreRoundOwnerReply(null, null)).toBe(true)
    // unset inherits an explicit send-time false
    expect(effectivePreRoundOwnerReply(undefined, false)).toBe(false)
    expect(effectivePreRoundOwnerReply(null, false)).toBe(false)
    // unset inherits an explicit send-time true
    expect(effectivePreRoundOwnerReply(undefined, true)).toBe(true)
    // explicit values win over the parent in both directions
    expect(effectivePreRoundOwnerReply(true, false)).toBe(true)
    expect(effectivePreRoundOwnerReply(false, true)).toBe(false)
  })

  it("shows 跟随 and the inherited outcome when the field is unset", () => {
    render(
      <TooltipProvider>
        <PreRoundOwnerReplyField
          preRound={undefined}
          sendTime={false}
          onChange={vi.fn()}
        />
      </TooltipProvider>,
    )
    const control = screen.getByRole("radiogroup", {
      name: "轮次开始前跳过已回复轮次",
    })
    expect(within(control).getByRole("radio", { name: "跟随" })).toHaveAttribute(
      "aria-checked",
      "true",
    )
    expect(screen.getByText(/当前跟随.*关闭/)).toBeInTheDocument()
  })

  // The combination the reviewer called out: an explicit true under a false
  // parent must display as 开启, not as 跟随 — that is the whole point of the
  // two gates being independent.
  it("shows 开启 for an explicit true under a disabled parent", () => {
    render(
      <TooltipProvider>
        <PreRoundOwnerReplyField
          preRound={true}
          sendTime={false}
          onChange={vi.fn()}
        />
      </TooltipProvider>,
    )
    const control = screen.getByRole("radiogroup", {
      name: "轮次开始前跳过已回复轮次",
    })
    expect(within(control).getByRole("radio", { name: "开启" })).toHaveAttribute(
      "aria-checked",
      "true",
    )
    expect(screen.getByText(/已显式开启，不再跟随上级开关/)).toBeInTheDocument()
  })

  // The one-way-door bug: a two-state Switch could leave 跟随 but never return
  // to it, while the CLI can (`-skip-pre-round-if-owner-replied inherit`).
  it("writes undefined when the operator returns to 跟随", async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(
      <TooltipProvider>
        <PreRoundOwnerReplyField
          preRound={true}
          sendTime={true}
          onChange={onChange}
        />
      </TooltipProvider>,
    )
    const control = screen.getByRole("radiogroup", {
      name: "轮次开始前跳过已回复轮次",
    })
    await user.click(within(control).getByRole("radio", { name: "跟随" }))
    expect(onChange).toHaveBeenCalledWith(undefined)
  })

  it("writes explicit booleans for 开启 and 关闭", async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(
      <TooltipProvider>
        <PreRoundOwnerReplyField
          preRound={undefined}
          sendTime={true}
          onChange={onChange}
        />
      </TooltipProvider>,
    )
    const control = screen.getByRole("radiogroup", {
      name: "轮次开始前跳过已回复轮次",
    })
    await user.click(within(control).getByRole("radio", { name: "关闭" }))
    expect(onChange).toHaveBeenLastCalledWith(false)
    await user.click(within(control).getByRole("radio", { name: "开启" }))
    expect(onChange).toHaveBeenLastCalledWith(true)
  })
})

describe("subscription agent sessions", () => {
  afterEach(cleanup)

  it("labels a Pi proxy session when no profile name is available", () => {
    useSubscription.mockReturnValue({ data: subscription("user", {
      session_id: "pi-native",
      session_work_dir: "/workspace/pi",
      session_agent_type: "pi",
    }) })
    useNewSession.mockReturnValue({ data: undefined, mutate: vi.fn(), isPending: false })
    useResetExecutionSession.mockReturnValue({ mutate: vi.fn(), isPending: false })
    useConfig.mockReturnValue({ data: { agents: {} } })
    useSessionShortcuts.mockReturnValue({ data: [] })
    useOpenCodexProject.mockReturnValue({ mutateAsync: vi.fn() })

    render(<TooltipProvider><AgentSessionSection subscriptionId="sub-test" /></TooltipProvider>)

    expect(screen.getByText("Pi")).toBeInTheDocument()
    expect(screen.getByText("pi-native")).toBeInTheDocument()
  })
})

describe("subscription agent profiles", () => {
  afterEach(cleanup)

  it.each(["proxy", "execution"] as const)("selects a saved %s profile and preserves its directory", async (role) => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    const override = { type: "codex", model: "old-model", work_dir: "/workspace/demo", options: { reasoning_effort: "high" } }
    render(
      <TooltipProvider>
        <SubscriptionAgentProfileSelect
          role={role}
          subscription={subscription("group", { [role]: override })}
          agents={{ fast: { type: "pi", model: "profile-model" }, subscription_proxy: { type: "codex" }, execution: { type: "codex" } }}
          onChange={onChange}
        />
      </TooltipProvider>,
    )
    expect(screen.getByRole("link", { name: "管理" })).toHaveAttribute("href", "/settings#agent-profiles")
    expect(onChange).not.toHaveBeenCalled()
    await user.click(screen.getByRole("combobox"))
    expect(screen.getAllByRole("option")).toHaveLength(3)
    expect(screen.queryByRole("option", { name: /全局默认/ })).not.toBeInTheDocument()
    await user.click(screen.getByRole("option", { name: "fast · Pi · profile-model" }))
    expect(onChange).toHaveBeenLastCalledWith({
      [`${role}_agent`]: "fast",
      [role]: { ...override, type: "", model: "" },
    })
    await user.click(screen.getByRole("combobox"))
    await user.click(screen.getByRole("option", { name: /（默认）/ }))
    expect(onChange).toHaveBeenLastCalledWith({
      [`${role}_agent`]: role === "proxy" ? "subscription_proxy" : "execution",
      [role]: { ...override, type: "", model: "" },
    })
  })
})
