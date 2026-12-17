import * as React from "react"
import { Link, useNavigate } from "@tanstack/react-router"
import * as Collapsible from "@radix-ui/react-collapsible"
import {
  Activity,
  Check,
  ChevronDown,
  ChevronRight,
  CircleHelp,
  Copy,
  ExternalLink,
  Eraser,
  File,
  FolderCode,
  GitFork,
  Pause,
  Play,
  Terminal,
  Trash2,
} from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { resumeCommand, subscriptionResumeOptions } from "@/lib/agent-resume"
import { notifyMemoryInitResult } from "@/lib/memory-init-toast"
import {
  useAgentsMd,
  useConfig,
  useDeleteMemoryFile,
  useDeleteSubscription,
  useDream,
  useDreams,
  useInitMemory,
  useMemoryFile,
  useMemoryFiles,
  useNewSession,
  useOpenCodexProject,
  useResetExecutionSession,
  useReactionEmojis,
  useRunDream,
  useSaveAgentsMd,
  useSaveMemoryFile,
  useSessionShortcuts,
  useSubscription,
  useSubscriptionInbox,
  useUpdateSubscription,
} from "@/api/queries"
import type {
  AgentRole,
  ExecutionPolicy,
  ReplyMode,
  SendPolicy,
  Subscription,
} from "@/types/api"
import {
  agentTypeLabel,
  EXECUTION_POLICY_OPTIONS,
  REPLY_MODE_OPTIONS,
  SEND_POLICY_OPTIONS,
  isOpenItem,
  statusLabel,
  statusTone,
} from "@/lib/labels"
import { sessionKeyOfItem } from "@/lib/sessions"
import { formatTime, toMillis } from "@/lib/time"
import { cn } from "@/lib/utils"
import { copyToClipboard } from "@/lib/clipboard"
import { codexThreadURL } from "@/lib/codex"
import { isIMEComposing } from "@/lib/ime"
import { DEFAULT_REPLY_DISCLAIMER_TEXT } from "@/lib/reply-disclaimer"
import { useAppStore } from "@/stores/app-store"
import { AddSubscriptionDialog } from "@/components/sidebar/add-subscription-dialog"
import { SubscriptionCleanupDialog } from "@/components/inspector/subscription-cleanup-dialog"
import { ConversationCCPanel } from "@/components/cc/conversation-cc-panel"
import { ComboboxSelect } from "@/components/combobox-select"
import { FullscreenRuleEditor } from "@/components/fullscreen-rule-editor"
import { ReactionScopeControl } from "@/components/reaction-scope-control"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input, Textarea } from "@/components/ui/input"
import { Segmented } from "@/components/ui/segmented"
import { Switch } from "@/components/ui/switch"
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"

type ReplyDisclaimerMode = "inherit" | "on" | "off"
export type CrossSubscriptionCoordinationMode = "inherit" | "on" | "off"

// scrollTriggerIntoView 在 Collapsible 展开时把 trigger 滚到最近滚动容器的顶部，
// 保证展开的 content 出现在视口内。inspector 面板高度有限、折叠区在底部时最需要它，
// 否则用户看到 chevron 变化了但内容"在屏幕外"，会误以为点击没生效。
function scrollTriggerIntoView(ref: React.RefObject<HTMLElement | null>) {
  requestAnimationFrame(() => {
    ref.current?.scrollIntoView({ behavior: "smooth", block: "start" })
  })
}

function replyDisclaimerMode(subscription: Subscription): ReplyDisclaimerMode {
  if (subscription.reply_disclaimer == null) return "inherit"
  return subscription.reply_disclaimer ? "on" : "off"
}

export function crossSubscriptionCoordinationMode(
  value: boolean | null | undefined,
): CrossSubscriptionCoordinationMode {
  if (value == null) return "inherit"
  return value ? "on" : "off"
}

export function isCoordinationSource(subscription: Subscription): boolean {
  return subscription.source.type === "user" || subscription.source.type === "group"
}

export type PreRoundOwnerReplyMode = "inherit" | "on" | "off"

export function preRoundOwnerReplyMode(
  value: boolean | null | undefined,
): PreRoundOwnerReplyMode {
  if (value == null) return "inherit"
  return value ? "on" : "off"
}

/**
 * 继承态下 pre-round 闸的实际生效值。
 *
 * 与 Go 侧 `SubscriptionConfig.ShouldSkipPreRoundOwnerReplied()` 逐位一致：
 * 未显式设置则跟随发送时闸 `skip_if_owner_replied`，后者本身缺省为开。
 * 两侧必须同步修改，否则控件上显示的“继承”会与后端实际行为不符。
 */
export function effectivePreRoundOwnerReply(
  preRound: boolean | null | undefined,
  sendTime: boolean | null | undefined,
): boolean {
  if (preRound != null) return preRound
  return sendTime ?? true
}

/**
 * pre-round owner-reply 闸的三态控件。
 *
 * 必须是三态而不是开关：这个字段缺省的语义是“继承发送时闸”，而 Switch 只能产出
 * 显式 true/false——一旦在 UI 上拨过一次就永久脱离继承，且界面上没有任何回去的
 * 入口（CLI 可以：`subs edit -skip-pre-round-if-owner-replied inherit`）。
 * 显示三态、写入两态会被理解成“关不掉”。“继承”写入 undefined，使该键从
 * PUT body 中缺省，服务端 *bool 解为 nil，即恢复继承。
 */
export function PreRoundOwnerReplyField({
  preRound,
  sendTime,
  disabled,
  onChange,
}: {
  preRound: boolean | null | undefined
  sendTime: boolean | null | undefined
  disabled?: boolean
  onChange: (value: boolean | undefined) => void
}) {
  const mode = preRoundOwnerReplyMode(preRound)
  const inherited = effectivePreRoundOwnerReply(preRound, sendTime)
  return (
    <>
      <Segmented<PreRoundOwnerReplyMode>
        aria-label="轮次开始前跳过已回复轮次"
        value={mode}
        onChange={(next) =>
          onChange(next === "inherit" ? undefined : next === "on")
        }
        options={[
          { value: "inherit", label: "跟随" },
          { value: "on", label: "开启" },
          { value: "off", label: "关闭" },
        ]}
        disabled={disabled}
      />
      <p className="mt-1 text-[11px] text-text-muted">
        {mode === "inherit"
          ? `当前跟随“本人回复后不再自动回复”：${inherited ? "开启" : "关闭"}`
          : `已显式${mode === "on" ? "开启" : "关闭"}，不再跟随上级开关`}
      </p>
    </>
  )
}

export function CrossSubscriptionCoordinationField({
  value,
  globalEnabled,
  administrator = false,
  disabled,
  onChange,
}: {
  value: boolean | null | undefined
  globalEnabled: boolean
  administrator?: boolean
  disabled?: boolean
  onChange: (value: boolean | undefined) => void
}) {
  const mode = crossSubscriptionCoordinationMode(value)
  return (
    <ConfigField
      label="跨订阅协作"
      tooltip="控制本订阅能否主动发起跨订阅协调。关闭后仍可接收请求并向原请求方回传；开启全局管理即具备主动协调资格。钉钉外发仍遵循目标订阅的扩展发送、审批与发送策略。"
    >
      {administrator ? (
        <p className="text-[11px] text-text-muted">
          全局管理已开启主动协调；接收和回传始终可用
        </p>
      ) : (
        <>
          <Segmented<CrossSubscriptionCoordinationMode>
            aria-label="跨订阅协作"
            value={mode}
            onChange={(next) =>
              onChange(next === "inherit" ? undefined : next === "on")
            }
            options={[
              { value: "inherit", label: "继承" },
              { value: "on", label: "开启" },
              { value: "off", label: "关闭" },
            ]}
            disabled={disabled}
          />
          {mode === "inherit" && (
            <p className="mt-1 text-[11px] text-text-muted">
              当前继承全局默认：{globalEnabled ? "开启" : "关闭"}
            </p>
          )}
        </>
      )}
    </ConfigField>
  )
}

export function SubscriptionRulesEditor({
  executionRules,
  replyRules,
  dirty,
  saving,
  onExecutionRulesChange,
  onReplyRulesChange,
  onSave,
  onReset,
}: {
  executionRules: string
  replyRules: string
  dirty: boolean
  saving?: boolean
  onExecutionRulesChange: (value: string) => void
  onReplyRulesChange: (value: string) => void
  onSave: () => void
  onReset: () => void
}) {
  return (
    <>
      <ConfigField label="执行规则" htmlFor="sub-execution-rules-edit">
        <FullscreenRuleEditor
          id="sub-execution-rules-edit"
          label="执行规则"
          ariaLabel="执行规则"
          rows={4}
          value={executionRules}
          onChange={onExecutionRulesChange}
          placeholder="什么时候需要执行、任务边界、需要确认的条件、不要做什么。"
          className="font-mono text-xs"
        />
      </ConfigField>

      <ConfigField label="回复规则" htmlFor="sub-reply-rules-edit">
        <FullscreenRuleEditor
          id="sub-reply-rules-edit"
          label="回复规则"
          ariaLabel="回复规则"
          rows={4}
          value={replyRules}
          onChange={onReplyRulesChange}
          placeholder="回复语气、字数、分段、是否多次发送、称呼和禁用表达。"
          className="font-mono text-xs"
        />
      </ConfigField>

      <p className="text-[11px] leading-5 text-text-muted">
        这两项会作为当前配置快照随每个订阅 turn 传入，不会写进全局 system Prompt。
      </p>

      {dirty && (
        <div className="flex gap-2">
          <Button size="sm" onClick={onSave} loading={saving}>
            保存规则
          </Button>
          <Button size="sm" variant="ghost" onClick={onReset}>
            还原
          </Button>
        </div>
      )}
    </>
  )
}

/**
 * Subscription Session inspector：
 * 实例级规则跟订阅走；agent 模板选择收进 disclosure。
 */
export function SubscriptionInspector({
  subscription,
}: {
  subscription: Subscription
}) {
  const navigate = useNavigate()
  const inspectorOpen = useAppStore((s) => s.inspectorOpen)
  const update = useUpdateSubscription()
  const remove = useDeleteSubscription()
  const inbox = useSubscriptionInbox(subscription.id)
  const configQuery = useConfig()
  const effectiveAgentRole: AgentRole = subscription.owner_name || subscription.agent_role === "global"
    ? "global"
    : "standard"
  const isGlobalGroup = effectiveAgentRole === "global" && subscription.source.type === "group"
  const hasGlobalRoleNameMarker = subscription.name.toLowerCase().includes("cc-stand")
  const canEnableGlobalRole = subscription.source.type === "group" && hasGlobalRoleNameMarker

  const [triggerKeywords, setTriggerKeywords] = React.useState(
    (subscription.trigger_keywords ?? []).join("; "),
  )
  const reactionEmojisQuery = useReactionEmojis(subscription.platform)
  const reactionEmojiEntries = React.useMemo(() => {
    const configured = subscription.reaction_emoji ?? ""
    const randomValue = reactionEmojisQuery.data?.random_value ?? "random"
    const supported = reactionEmojisQuery.data?.emojis ?? []
    const entries = [
      { value: "", label: "关闭", detail: "不自动贴表情" },
      ...(supported.length > 0 ? [{ value: randomValue, label: "随机", detail: "每次从支持列表中随机选择" }] : []),
      ...supported.map((value) => ({ value, label: value, detail: "" })),
    ]
    if (configured && configured !== randomValue && !supported.includes(configured)) {
      const optionsLoaded = reactionEmojisQuery.data != null
      entries.splice(2, 0, {
        value: configured,
        label: optionsLoaded ? `未知配置：${configured}` : configured,
        detail: optionsLoaded ? "请改选为支持的表情" : "正在加载支持列表",
      })
    }
    return entries
  }, [
    reactionEmojisQuery.data?.emojis,
    reactionEmojisQuery.data?.random_value,
    subscription.reaction_emoji,
  ])
  const [executionRules, setExecutionRules] = React.useState(
    subscription.execution_rules ?? "",
  )
  const [replyRules, setReplyRules] = React.useState(
    subscription.reply_rules || subscription.rules || "",
  )
  const [replyDisclaimerText, setReplyDisclaimerText] = React.useState(
    subscription.reply_disclaimer_text ?? "",
  )
  const [proxyWorkDir, setProxyWorkDir] = React.useState(
    subscription.proxy?.work_dir ?? "",
  )
  const [executionWorkDir, setExecutionWorkDir] = React.useState(
    subscription.execution?.work_dir ?? "",
  )
  const [advancedOpen, setAdvancedOpen] = React.useState(false)
  const [confirmDelete, setConfirmDelete] = React.useState(false)
  const [cleanupSubscriptionId, setCleanupSubscriptionId] = React.useState<string>()
  React.useEffect(() => setCleanupSubscriptionId(undefined), [subscription.id])
  const [confirmGlobalRole, setConfirmGlobalRole] = React.useState(false)
  const [forkOpen, setForkOpen] = React.useState(false)
  const advancedTriggerRef = React.useRef<HTMLButtonElement>(null)

  // 切换订阅时同步本地编辑态
  React.useEffect(() => {
    setTriggerKeywords((subscription.trigger_keywords ?? []).join("; "))
    setExecutionRules(subscription.execution_rules ?? "")
    setReplyRules(subscription.reply_rules || subscription.rules || "")
    setReplyDisclaimerText(subscription.reply_disclaimer_text ?? "")
    setProxyWorkDir(subscription.proxy?.work_dir ?? "")
    setExecutionWorkDir(subscription.execution?.work_dir ?? "")
    setConfirmDelete(false)
    setConfirmGlobalRole(false)
  }, [
    subscription.id,
    subscription.execution_rules,
    subscription.reply_rules,
    subscription.reply_disclaimer,
    subscription.reply_disclaimer_text,
    subscription.rules,
    subscription.proxy_agent,
    subscription.execution_agent,
    subscription.proxy?.model,
    subscription.proxy?.work_dir,
    subscription.execution?.model,
    subscription.execution?.work_dir,
  ])

  const patch = (p: Partial<Subscription>, label: string) =>
    update.mutate(
      { id: subscription.id, patch: p },
      {
        onSuccess: () => toast.success(`${label}已更新`),
        onError: (err) => errorToast(`${label}更新失败：${err.message}`),
      },
    )

  const currentExecutionRules = subscription.execution_rules ?? ""
  const currentReplyRules = subscription.reply_rules || subscription.rules || ""
  const rulesDirty =
    executionRules !== currentExecutionRules || replyRules !== currentReplyRules
  const currentReplyDisclaimerMode = replyDisclaimerMode(subscription)
  const replyDisclaimerTextDirty =
    replyDisclaimerText !== (subscription.reply_disclaimer_text ?? "")
  const patchReplyDisclaimerMode = (mode: ReplyDisclaimerMode) => {
    if (mode === "inherit") {
      patch(
        { reply_disclaimer: undefined, reply_disclaimer_text: "" },
        "AI 发送标识",
      )
      return
    }
    if (mode === "on") {
      const nextText =
        replyDisclaimerText.trim() === ""
          ? DEFAULT_REPLY_DISCLAIMER_TEXT
          : replyDisclaimerText
      setReplyDisclaimerText(nextText)
      patch(
        { reply_disclaimer: true, reply_disclaimer_text: nextText },
        "AI 发送标识",
      )
      return
    }
    patch({ reply_disclaimer: false }, "AI 发送标识")
  }

  const openItems = (inbox.data ?? [])
    .filter((i) => i.subscription_id === subscription.id && isOpenItem(i))
    .sort((a, b) => toMillis(b.updated_at) - toMillis(a.updated_at))
  const current = openItems[0]

  return (
    <aside
    className={cn(
      "w-[380px] shrink-0 flex-col overflow-y-auto border-l border-border bg-surface",
      inspectorOpen ? "flex" : "hidden",
    )}
      aria-label="订阅配置面板"
    >
      {/* 订阅启用/暂停状态栏 */}
      <section className="flex items-center justify-between border-b border-border px-4 py-2.5">
        <div className="flex items-center gap-2">
          <span className={cn(
            "h-2 w-2 rounded-full",
            subscription.enabled === false && !subscription.owner_name ? "bg-text-muted" : "bg-emerald-500",
          )} />
          <span className="text-xs text-text-secondary">
            {subscription.owner_name
              ? "始终运行"
              : subscription.enabled === false
                ? "已暂停"
                : "运行中"}
          </span>
        </div>
        {!subscription.owner_name && (
          <div className="flex items-center gap-2">
            {effectiveAgentRole === "standard" && (
              <Button
                size="sm"
                variant="secondary"
                className="gap-1.5"
                onClick={() => setForkOpen(true)}
              >
                <GitFork className="h-3 w-3" aria-hidden />
                Fork
              </Button>
            )}
            <Button
              size="sm"
              variant={subscription.enabled === false ? "default" : "secondary"}
              className="gap-1.5"
              onClick={() =>
                update.mutate(
                  { id: subscription.id, patch: { enabled: subscription.enabled === false } },
                  {
                    onSuccess: () =>
                      toast.success(
                        `${subscription.name || subscription.source.target} 已${subscription.enabled === false ? "启用" : "暂停"}`,
                      ),
                    onError: (err) =>
                      errorToast(`更新失败：${err.message}`),
                  },
                )
              }
              loading={update.isPending}
            >
              {subscription.enabled === false
                ? <><Play className="h-3 w-3" aria-hidden />启用</>
                : <><Pause className="h-3 w-3" aria-hidden />暂停</>
              }
            </Button>
          </div>
        )}
      </section>

      {/* CC：交给哪个 Stand、叠加的 CC */}
      <ConversationCCPanel subscription={subscription} />

      {/* 当前处理状态 */}
      <section className="border-b border-border p-4">
        <h2 className="mb-3 text-xs font-semibold uppercase tracking-wide text-text-subtle">
          当前处理
        </h2>

        {current ? (
          <div className="space-y-2 rounded-lg border border-border bg-surface-muted/50 p-2.5">
            <div className="flex items-center gap-2">
              <Badge
                className={cn(
                  statusTone(current.status).bg,
                  statusTone(current.status).text,
                )}
              >
                {statusLabel(current.status)}
              </Badge>
              <time className="text-[11px] text-text-subtle">
                {formatTime(current.updated_at)}
              </time>
            </div>
            <p className="line-clamp-2 text-xs text-text-secondary">
              {current.message.content}
            </p>
            {current.decision && (
              <p className="line-clamp-2 text-xs text-text-muted">
                决策：{current.decision.reasoning}
              </p>
            )}
            <Link
              to="/runtime/$sessionKey"
              params={{ sessionKey: sessionKeyOfItem(current) }}
              className="inline-flex items-center gap-1 text-xs text-primary hover:underline"
            >
              <Activity className="h-3 w-3" aria-hidden />
              查看执行
            </Link>
          </div>
        ) : (
          <p className="text-xs text-text-muted">当前没有待处理消息。</p>
        )}
      </section>

      {/* Agent Session —— 回复 session + 执行 session */}
      <AgentSessionSection subscriptionId={subscription.id} />

      {/* 触发 / 发送策略 / 实例规则 —— 当前订阅长期生效 */}
      <section className="space-y-4 border-b border-border p-4">
        <ConfigField
          label="触发范围"
          tooltip="选择处理谁发的消息：他人（默认）、所有人、仅自己；暂不触发只展示消息，不唤醒 Agent。"
        >
          <Segmented<string>
            aria-label="触发范围"
            value={subscription.trigger_scope || "others"}
            onChange={(trigger_scope) =>
              patch(
                { trigger_scope: trigger_scope === "others" ? undefined : trigger_scope } as Partial<Subscription>,
                "触发范围",
              )
            }
            options={[
              { value: "others", label: "他人" },
              { value: "all", label: "所有人" },
              { value: "me", label: "仅自己" },
              { value: "none", label: "暂不触发" },
            ]}
            disabled={update.isPending}
          />
        </ConfigField>

        <ConfigField
          label="触发关键词"
          tooltip="消息包含任意关键词时才触发 Agent。{me} 匹配 @你的真名（钉钉 @人 的文本格式）。留空则所有消息都触发。"
        >
          <Input
            value={triggerKeywords}
            onChange={(e) => setTriggerKeywords(e.target.value)}
            onBlur={() => {
              const keywords = triggerKeywords
                ? triggerKeywords.split(";").map((s) => s.trim()).filter(Boolean)
                : []
              patch(
                { trigger_keywords: keywords.length ? keywords : undefined },
                "触发关键词",
              )
            }}
            placeholder="如：{me}; @mobai; help"
          />
          {!(subscription.trigger_keywords ?? []).length && (
            <p className="mt-1 text-[11px] text-text-muted">未配置，始终触发</p>
          )}
        </ConfigField>

        <ConfigField
          label="触发表情"
          tooltip="消息命中触发条件后、Agent 启动前添加的钉钉默认表情。可指定、随机或关闭；失败不会阻断 Agent。"
        >
          <ComboboxSelect
            id={`reaction-emoji-${subscription.id}`}
            value={subscription.reaction_emoji ?? ""}
            entries={reactionEmojiEntries}
            disabled={update.isPending}
            onChange={(reaction_emoji) =>
              patch({ reaction_emoji: reaction_emoji || undefined }, "触发表情")
            }
            renderButton={() => {
              const current = reactionEmojiEntries.find(
                (entry) => entry.value === (subscription.reaction_emoji ?? ""),
              )
              return <span>{current?.label ?? "关闭"}</span>
            }}
            renderEntry={(entry) => (
              <span className="flex w-full items-center justify-between gap-3">
                <span>{entry.label}</span>
                {entry.detail ? (
                  <span className="text-[11px] text-text-muted">{entry.detail}</span>
                ) : null}
              </span>
            )}
          />
        </ConfigField>

        {subscription.source.type === "group" ? (
          <ConfigField
            label="表情范围"
            tooltip="所有触发消息都会贴表情，或仅在群消息 @ 你时贴；该设置不改变 Agent 的触发范围。"
          >
            <ReactionScopeControl
              sourceType={subscription.source.type}
              value={subscription.reaction_scope}
              disabled={update.isPending}
              onChange={(reaction_scope) =>
                patch({ reaction_scope }, "表情范围")
              }
            />
          </ConfigField>
        ) : null}

        <ConfigField label="发送策略">
          <Segmented<SendPolicy>
            aria-label="发送策略"
            value={subscription.send_policy}
            onChange={(send_policy) => patch({ send_policy }, "发送策略")}
            options={SEND_POLICY_OPTIONS}
            disabled={update.isPending}
          />
        </ConfigField>

        {isCoordinationSource(subscription) && (
          <CrossSubscriptionCoordinationField
            value={subscription.allow_cross_subscription_coordination}
            administrator={effectiveAgentRole === "global"}
            globalEnabled={
              configQuery.data?.runtime.allow_cross_subscription_coordination === true
            }
            disabled={update.isPending}
            onChange={(allow_cross_subscription_coordination) =>
              patch(
                { allow_cross_subscription_coordination },
                "跨订阅协作",
              )
            }
          />
        )}

        <ConfigField
          label="执行方式"
          tooltip="自主选择允许 Proxy 直接处理或按需委派；仅 Proxy 会在后端拒绝 execute。"
        >
          <Segmented<ExecutionPolicy>
            aria-label="执行方式"
            value={subscription.execution_policy || "required"}
            onChange={(execution_policy) =>
              patch({ execution_policy }, "执行方式")
            }
            options={EXECUTION_POLICY_OPTIONS}
            disabled={update.isPending}
          />
        </ConfigField>

        <ConfigField
          label="回复模式"
          tooltip="仅回复：只发送最终回复，不透传中间过程；完整透传：实时发送 💭思考 / 🔧工具调用 / 📎执行结果等中间过程。"
        >
          <Segmented<ReplyMode>
            aria-label="回复模式"
            value={subscription.reply_mode || "result_only"}
            onChange={(reply_mode) => patch({ reply_mode }, "回复模式")}
            options={REPLY_MODE_OPTIONS}
            disabled={update.isPending}
          />
        </ConfigField>

        <ConfigField
          label="AI 发送标识"
          tooltip="可覆盖全局 AI 发送标识。开启时使用钉钉“通过 AI 发送”角标；文本为空时不额外追加订阅专属后缀。"
        >
          <Segmented<ReplyDisclaimerMode>
            aria-label="AI 发送标识"
            value={currentReplyDisclaimerMode}
            onChange={patchReplyDisclaimerMode}
            options={[
              { value: "inherit", label: "继承" },
              { value: "on", label: "开启" },
              { value: "off", label: "关闭" },
            ]}
            disabled={update.isPending}
          />
          {currentReplyDisclaimerMode === "on" && (
            <div className="mt-2 flex items-center gap-2">
              <Input
                value={replyDisclaimerText}
                onChange={(e) => setReplyDisclaimerText(e.target.value)}
                onBlur={() => {
                  if (replyDisclaimerTextDirty) {
                    patch(
                      { reply_disclaimer_text: replyDisclaimerText },
                      "附加声明",
                    )
                  }
                }}
                onKeyDown={(e) => {
                  if (isIMEComposing(e)) return
                  if (e.key === "Enter") {
                    e.currentTarget.blur()
                  }
                }}
                placeholder={DEFAULT_REPLY_DISCLAIMER_TEXT}
                className="h-8 text-xs"
              />
              {replyDisclaimerTextDirty && (
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() =>
                    patch(
                      { reply_disclaimer_text: replyDisclaimerText },
                      "附加声明",
                    )
                  }
                  loading={update.isPending}
                >
                  保存
                </Button>
              )}
            </div>
          )}
        </ConfigField>

        <SubscriptionRulesEditor
          executionRules={executionRules}
          replyRules={replyRules}
          dirty={rulesDirty}
          saving={update.isPending}
          onExecutionRulesChange={setExecutionRules}
          onReplyRulesChange={setReplyRules}
          onSave={() =>
            patch(
              {
                execution_rules: executionRules,
                reply_rules: replyRules,
                rules: replyRules,
              },
              "实例规则",
            )
          }
          onReset={() => {
            setExecutionRules(currentExecutionRules)
            setReplyRules(currentReplyRules)
          }}
        />

      </section>

      {/* 先验知识 (AGENTS.md) + 后验记忆 (memory/) */}
      <AgentKnowledgeSection subscription={subscription} />

      {/* 高级配置 disclosure */}
      <section className="p-4">
        <Collapsible.Root
          open={advancedOpen}
          onOpenChange={(next) => {
            setAdvancedOpen(next)
            if (next) scrollTriggerIntoView(advancedTriggerRef)
          }}
        >
          <Collapsible.Trigger
            ref={advancedTriggerRef}
            className="flex w-full cursor-pointer items-center gap-1 text-xs font-semibold uppercase tracking-wide text-text-subtle transition-colors hover:text-text-secondary"
          >
            {advancedOpen ? (
              <ChevronDown className="h-3.5 w-3.5" aria-hidden />
            ) : (
              <ChevronRight className="h-3.5 w-3.5" aria-hidden />
            )}
            高级配置
          </Collapsible.Trigger>
          <Collapsible.Content className="mt-3 space-y-4">
            <ConfigField
              label="扩展发送"
              tooltip="允许 Agent 在主动轮次（包括定时任务）对外发送，并在群回复中指定 @一个或多个成员。默认开启；关闭后仍可普通回复和 @原发送者。"
            >
              <div className="flex items-center justify-between rounded-md border border-border bg-surface-muted/40 px-3 py-2">
                <span className="text-xs text-text-secondary">
                  允许主动发送和指定 @成员
                </span>
                <Switch
                  checked={subscription.allow_extended_send ?? true}
                  onCheckedChange={(allow_extended_send) =>
                    patch({ allow_extended_send }, "扩展发送")
                  }
                  disabled={update.isPending}
                  aria-label="允许主动发送和指定 @成员"
                />
              </div>
            </ConfigField>

            {subscription.source.type !== "group" && (
              <ConfigField
                label="本人回复后不再自动回复"
                tooltip="单聊中，若你本人在触发消息之后已手动回复对方，则默认不再自动发送本轮 AI 回复（auto / always 策略），该轮标记为已忽略。本人明确触发 Proxy 的指令本身不算手工回复；随后你又亲自回复时仍会拦截。审批发送、手动发送不受影响。默认开启。关闭本开关后，**发信时刻**不再拦截；但若下面的“轮次开始前”被单独置为开启，它仍会在轮次开始前拦截——两者是独立开关。同一个钉钉账号被多个消费方共用时（例如云端数字员工实例 + 本机 cc-stand），另一个实例发出的消息也算“本人消息”，此时典型做法是把“轮次开始前”置为关闭、保留发信前防重复。"
              >
                <div className="flex items-center justify-between rounded-md border border-border bg-surface-muted/40 px-3 py-2">
                  <span className="text-xs text-text-secondary">
                    默认本人回复后不再自动回复
                  </span>
                  <Switch
                    checked={subscription.skip_if_owner_replied ?? true}
                    onCheckedChange={(skip_if_owner_replied) =>
                      patch({ skip_if_owner_replied }, "本人回复后不再自动回复")
                    }
                    disabled={update.isPending}
                    aria-label="默认本人回复后不再自动回复"
                  />
                </div>
                <div className="mt-2 rounded-md border border-border bg-surface-muted/40 px-3 py-2">
                  <div className="text-xs text-text-secondary">
                    轮次开始前先跳过（省 token）
                  </div>
                  <div className="mt-2">
                    <PreRoundOwnerReplyField
                      preRound={subscription.skip_pre_round_if_owner_replied}
                      sendTime={subscription.skip_if_owner_replied}
                      disabled={update.isPending}
                      onChange={(skip_pre_round_if_owner_replied) =>
                        patch(
                          { skip_pre_round_if_owner_replied },
                          "轮次开始前先跳过",
                        )
                      }
                    />
                  </div>
                </div>
              </ConfigField>
            )}

            <ConfigField
              label="Agent 角色"
              tooltip="全局助手保留普通订阅能力，并允许该群按触发范围进入的消息管理订阅和 cc-stand 全局配置。"
            >
              <Segmented<AgentRole>
                aria-label="Agent 角色"
                value={effectiveAgentRole}
                onChange={(agent_role) => {
                  if (agent_role === "global" && !canEnableGlobalRole) {
                    errorToast("只有名称包含 cc-stand 的群聊才能设为全局助手")
                    return
                  }
                  if (agent_role === "global") {
                    setConfirmGlobalRole(true)
                    return
                  }
                  patch({ agent_role }, "Agent 角色")
                }}
                options={[
                  { value: "standard", label: "普通" },
                  { value: "global", label: "全局助手" },
                ]}
                disabled={
                  update.isPending ||
                  !!subscription.owner_name ||
                  (effectiveAgentRole !== "global" && !canEnableGlobalRole)
                }
              />
              {isGlobalGroup && (
                <p className="mt-1 text-[11px] text-warning">高权限：该群触发的消息可以操作全局配置</p>
              )}
              {!subscription.owner_name && subscription.source.type !== "group" && (
                <p className="mt-1 text-[11px] text-text-muted">只有群订阅可以切换为全局助手</p>
              )}
              {subscription.source.type === "group" && !hasGlobalRoleNameMarker && (
                <p className="mt-1 text-[11px] text-text-muted">
                  开启前请先将群名称改为包含 cc-stand；已开启的角色仍可关闭
                </p>
              )}
            </ConfigField>

            <Dialog open={confirmGlobalRole} onOpenChange={setConfirmGlobalRole}>
              <DialogContent className="max-w-md">
                <DialogHeader>
                  <DialogTitle>确认设为全局助手？</DialogTitle>
                  <DialogDescription>
                    此操作会让「{subscription.name}」拥有管理订阅和 cc-stand
                    全局配置的能力。
                  </DialogDescription>
                </DialogHeader>
                <div className="rounded-md bg-warning-soft px-3 py-2 text-xs leading-5 text-warning">
                  该群仍按“触发范围”处理普通订阅消息；所有被触发的群消息同时可以请求管理全部订阅和
                  cc-stand 全局配置。请只对受信任成员的群开启。
                </div>
                <div className="mt-4 flex justify-end gap-2">
                  <Button
                    variant="ghost"
                    onClick={() => setConfirmGlobalRole(false)}
                  >
                    取消
                  </Button>
                  <Button
                    loading={update.isPending}
                    onClick={() =>
                      update.mutate(
                        {
                          id: subscription.id,
                          patch: { agent_role: "global" },
                        },
                        {
                          onSuccess: () => {
                            setConfirmGlobalRole(false)
                            toast.success("Agent 角色已更新")
                          },
                          onError: (err) =>
                            errorToast(`Agent 角色更新失败：${err.message}`),
                        },
                      )
                    }
                  >
                    确认开启
                  </Button>
                </div>
              </DialogContent>
            </Dialog>

            <SubscriptionAgentProfileSelect
              defaultProfile={configQuery.data?.default_proxy_agent}
              role="proxy"
              subscription={subscription}
              agents={configQuery.data?.agents}
              disabled={update.isPending || !configQuery.data}
              onChange={(value) => patch(value, "Proxy Profile")}
            />
            <ConfigField
              label="Proxy 工作目录"
              htmlFor="sub-proxy-work-dir"
              tooltip="绑定已有 workspace，proxy agent 会在这里启动；该目录及父级 AGENTS.md 按底层 agent 规则生效。修改后会重置 Proxy Session。"
            >
              <Input
                id="sub-proxy-work-dir"
                value={proxyWorkDir}
                onChange={(e) => setProxyWorkDir(e.target.value)}
                onBlur={() => {
                  const v = proxyWorkDir.trim()
                  if (v !== (subscription.proxy?.work_dir ?? "")) {
                    patch(
                      {
                        proxy: {
                          ...(subscription.proxy ?? {}),
                          work_dir: v,
                        },
                      },
                      "Proxy 工作目录",
                    )
                  }
                }}
                onKeyDown={(e) => {
                  if (isIMEComposing(e)) return
                  if (e.key === "Enter") {
                    e.currentTarget.blur()
                  }
                }}
                placeholder="留空使用 cc-stand 订阅目录；填写已有 workspace"
                className="h-8 font-mono text-xs"
              />
              {proxyWorkDir.trim() && (
                <p className="mt-1 text-[11px] leading-4 text-text-muted">
                  该目录没有 AGENTS.md 也可保存；此时只使用内置协议、近期消息、订阅记忆 snapshot 和底层 agent 默认上下文。
                </p>
              )}
            </ConfigField>
            <SubscriptionAgentProfileSelect
              defaultProfile={configQuery.data?.default_execution_agent}
              role="execution"
              subscription={subscription}
              agents={configQuery.data?.agents}
              disabled={update.isPending || !configQuery.data}
              onChange={(value) => patch(value, "Execution Profile")}
            />
            <ConfigField
              label="Execution 工作目录"
              htmlFor="sub-exec-work-dir"
              tooltip="绑定真实代码仓库目录，execution agent 会在这里运行。session 状态仍保存在 cc-stand 数据目录。"
            >
              <Input
                id="sub-exec-work-dir"
                value={executionWorkDir}
                onChange={(e) => setExecutionWorkDir(e.target.value)}
                onBlur={() => {
                  const v = executionWorkDir.trim()
                  if (v !== (subscription.execution?.work_dir ?? "")) {
                    patch(
                      {
                        execution: {
                          ...(subscription.execution ?? {}),
                          work_dir: v,
                        },
                      },
                      "Execution 工作目录",
                    )
                  }
                }}
                onKeyDown={(e) => {
                  if (isIMEComposing(e)) return
                  if (e.key === "Enter") {
                    e.currentTarget.blur()
                  }
                }}
                placeholder="留空使用默认 agent 工作目录；填写真实代码仓库路径"
                className="h-8 font-mono text-xs"
              />
            </ConfigField>

            <div className="border-t border-border pt-3">
              {confirmDelete ? (
                <div className="space-y-2 rounded-md bg-destructive-soft p-2.5">
                  <p className="text-xs text-destructive">
                    删除后该订阅的消息将不再被处理，确认删除？
                  </p>
                  <div className="flex gap-2">
                    <Button
                      size="sm"
                      variant="destructive"
                      loading={remove.isPending}
                      onClick={() =>
                        remove.mutate(subscription.id, {
                          onSuccess: () => {
                            toast.success("订阅已删除")
                            navigate({ to: "/" })
                          },
                          onError: (err) =>
                            errorToast(`删除失败：${err.message}`),
                        })
                      }
                    >
                      确认删除
                    </Button>
                    <Button
                      size="sm"
                      variant="ghost"
                      onClick={() => setConfirmDelete(false)}
                    >
                      取消
                    </Button>
                  </div>
                </div>
              ) : (
                <div className="flex gap-2">
                  <Button
                    size="sm"
                    variant="destructive"
                    onClick={() => setConfirmDelete(true)}
                  >
                    <Trash2 className="h-3 w-3" aria-hidden />
                    删除订阅
                  </Button>
                  <Button
                    size="sm"
                    variant="destructive"
                    onClick={() => setCleanupSubscriptionId(subscription.id)}
                  >
                    <Eraser className="h-3 w-3" aria-hidden />
                    清理记录
                  </Button>
                </div>
              )}
            </div>
          </Collapsible.Content>
        </Collapsible.Root>
      </section>
      <SubscriptionCleanupDialog
        subscription={subscription}
        open={cleanupSubscriptionId === subscription.id}
        onOpenChange={(open) => setCleanupSubscriptionId(open ? subscription.id : undefined)}
      />
      <AddSubscriptionDialog
        open={forkOpen}
        onOpenChange={setForkOpen}
        forkSource={subscription}
      />
    </aside>
  )
}

export function SubscriptionAgentProfileSelect({
  role, subscription, agents, defaultProfile, disabled, onChange,
}: {
  role: "proxy" | "execution"
  defaultProfile?: string
  subscription: Subscription
  agents: Record<string, { type?: string; model?: string }> | undefined
  disabled?: boolean
  onChange: (patch: Partial<Subscription>) => void
}) {
  const defaultName = defaultProfile || (role === "proxy" ? "subscription_proxy" : "execution")
  const label = role === "proxy" ? "Proxy" : "Execution"
  const value = subscription[`${role}_agent`] || defaultName
  const override = subscription[role]
  const entries = [
    ...Object.entries(agents ?? {}).sort(([a], [b]) => a.localeCompare(b)).map(([name, agent]) => ({
      value: name,
      label: `${name}${name === defaultName ? "（默认）" : ""} · ${agentTypeLabel(agent.type || "未设置类型")} · ${agent.model || "默认模型"}`,
    })),
  ]
  return (
    <ConfigField
      label={`${label} Profile`}
      htmlFor={`sub-${role}-profile`}
      action={<a href="/settings#agent-profiles" className="text-xs text-primary hover:underline">管理</a>}
    >
      <ComboboxSelect
        id={`sub-${role}-profile`}
        value={value}
        entries={entries}
        disabled={disabled}
        renderButton={() => entries.find((entry) => entry.value === value)?.label ?? `${value}（未配置）`}
        renderEntry={(entry) => entry.label}
        onChange={(name) => onChange({
          [`${role}_agent`]: name,
          [role]: { ...override, type: "", model: "" },
        })}
      />
      {(override?.type || override?.model) && (
        <p className="mt-1 text-[11px] leading-4 text-text-muted">
          当前仍有历史类型或模型覆盖，选择 Profile 后清除。
        </p>
      )}
    </ConfigField>
  )
}

/** 合并的 Agent Session 区域：Proxy session + Execution session */
export function AgentSessionSection({
  subscriptionId,
  showNewSession = true,
}: {
  subscriptionId: string
  showNewSession?: boolean
}) {
  const sub = useSubscription(subscriptionId)
  const newSession = useNewSession(subscriptionId)
  const resetExec = useResetExecutionSession()
  const config = useConfig()
  const shortcuts = useSessionShortcuts()

  const proxySessionId = sub.data?.session_id || newSession.data?.session_id || ""
  const proxyWorkDir = sub.data?.session_work_dir || newSession.data?.work_dir || ""
  const proxyAgentName = sub.data?.proxy_agent ?? ""
  const proxyConfiguredAgentType = config.data?.agents?.[proxyAgentName]?.type ?? "claudecode"
  const proxySessionAgentType =
    sub.data?.session_agent_type || newSession.data?.agent_type || proxyConfiguredAgentType

  const execSession = sub.data?.execution_session
  const execSessionId = execSession?.session_id || ""
  const execAgentSessionId = execSession?.agent_session_id || ""
  const execWorkDir = execSession?.agent_work_dir || execSession?.work_dir || ""
  const execAgentName = sub.data?.execution_agent ?? ""
  const execConfiguredAgentType = config.data?.agents?.[execAgentName]?.type ?? "claudecode"
  const execSessionAgentType = execSession?.agent_type || execConfiguredAgentType

  // The copyable command must point at the binary this subscription actually
  // runs: options.hermes_bin exists for installs outside PATH, so a bare
  // `hermes` would be command-not-found for exactly those users.
  const proxyResumeOptions = subscriptionResumeOptions(sub.data ?? null, config.data?.agents, "proxy")
  const execResumeOptions = subscriptionResumeOptions(sub.data ?? null, config.data?.agents, "execution")

  const handleNewProxy = () =>
    newSession.mutate(undefined, {
      onSuccess: (data) => {
        if (data.session_id) {
          toast.success(`新 Proxy Session 已就绪：${data.session_id.slice(0, 12)}…`)
        } else {
          toast.success("Proxy Session 已重置")
        }
      },
      onError: (err) => errorToast(`创建失败：${err.message}`),
    })

  const handleNewExec = () => {
    if (!execSession) return
    resetExec.mutate(execSession.key, {
      onSuccess: () => toast.success("Execution Session 已重置"),
      onError: (err) => errorToast(`重置失败：${err.message}`),
    })
  }

  return (
    <section className="border-b border-border p-4">
      <h3 className="mb-3 text-xs font-semibold uppercase tracking-wide text-text-subtle">
        Agent Session
      </h3>
      <div className="space-y-3">
        <SessionCard
          label="Proxy"
          agentName={proxyAgentName || agentTypeLabel(proxySessionAgentType)}
          agentType={proxySessionAgentType}
          sessionId={proxySessionId}
          openSessionId={proxySessionId}
          workDir={proxyWorkDir}
          command={resumeCommand(proxySessionAgentType, proxyWorkDir, proxySessionId, proxyResumeOptions, shortcuts.data)}
          onNew={showNewSession ? handleNewProxy : undefined}
          newPending={newSession.isPending}
        />
        <SessionCard
          label="Execution"
          agentName={execAgentName || agentTypeLabel(execSessionAgentType)}
          agentType={execSessionAgentType}
          sessionId={execSessionId}
          agentSessionId={execAgentSessionId}
          openSessionId={execAgentSessionId}
          workDir={execWorkDir}
          command={resumeCommand(execSessionAgentType, execWorkDir, execAgentSessionId, execResumeOptions, shortcuts.data)}
          status={execSession?.status}
          badge={
            execSession?.subscriptions && execSession.subscriptions.length > 1
              ? `${execSession.subscriptions.length} 订阅共享`
              : undefined
          }
          onNew={showNewSession ? handleNewExec : undefined}
          newPending={resetExec.isPending}
        />
      </div>
    </section>
  )
}

function SessionCard({
  label,
  agentName,
  agentType,
  sessionId,
  agentSessionId,
  openSessionId,
  workDir,
  command,
  status,
  badge,
  onNew,
  newPending,
}: {
  label: string
  agentName: string
  agentType: string
  sessionId: string
  agentSessionId?: string
  openSessionId?: string
  workDir: string
  command: string
  status?: string
  badge?: string
  onNew?: () => void
  newPending?: boolean
}) {
  const [copied, setCopied] = React.useState(false)
  const [dirCopied, setDirCopied] = React.useState(false)
  const openCodexProject = useOpenCodexProject()
  const appURL = workDir ? codexThreadURL(agentType, openSessionId) : ""

  if (!sessionId && !workDir) return null

  const handleCopy = async () => {
    if (!command) return
    // showToast=false 让上层保留自定义文案(带 label);失败时手动展示统一错误 Toast。
    const result = await copyToClipboard(command, { showToast: false })
    if (result.ok) {
      setCopied(true)
      toast.success(`${label} 终端命令已复制`)
      setTimeout(() => setCopied(false), 2000)
    } else if (result.method === "failed") {
      errorToast(`${label} 终端命令复制失败,请手动选中`)
    }
    // method=prompt 时 helper 内部已弹 prompt 让用户手动复制,不再重复 toast
  }

  const handleCopyDir = async () => {
    if (!workDir) return
    const result = await copyToClipboard(workDir, { showToast: false })
    if (result.ok) {
      setDirCopied(true)
      toast.success("工作目录已复制")
      setTimeout(() => setDirCopied(false), 2000)
    } else if (result.method === "failed") {
      errorToast("工作目录复制失败,请手动选中")
    }
  }

  const handleOpenCodexSession = async (event: React.MouseEvent<HTMLAnchorElement>) => {
    event.preventDefault()
    if (!appURL || !workDir) return
    try {
      await openCodexProject.mutateAsync(workDir)
      window.location.assign(appURL)
    } catch (err) {
      errorToast(`Codex 项目打开失败：${err instanceof Error ? err.message : String(err)}`)
    }
  }

  const statusColor =
    status === "running" ? "text-primary" :
    status === "failed" ? "text-destructive" :
    "text-text-subtle"

  return (
    <div className="space-y-1.5 rounded-lg border border-border bg-surface-muted/50 p-2.5">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-1.5">
          <Activity className="h-3 w-3 shrink-0 text-text-muted" aria-hidden />
          <span className="text-[11px] font-medium text-text-secondary">{label}</span>
          <span className="text-[11px] text-text-secondary">{agentName}</span>
          {status && <span className={`text-[10px] ${statusColor}`}>{status}</span>}
          {badge && <span className="text-[10px] text-text-muted">({badge})</span>}
        </div>
        {onNew && (
          <button
            type="button"
            className="text-[11px] text-primary hover:underline disabled:opacity-50"
            onClick={onNew}
            disabled={newPending}
          >
            + 新建
          </button>
        )}
      </div>
      {sessionId && (
        <div className="flex items-center gap-2">
          <Terminal className="h-3 w-3 shrink-0 text-text-muted" aria-hidden />
          <Tooltip>
            <TooltipTrigger asChild>
              {appURL && openSessionId === sessionId ? (
                <a
                  href={appURL}
                  onClick={handleOpenCodexSession}
                  className="flex min-w-0 items-center gap-1 font-mono text-[11px] text-text-secondary hover:text-primary hover:underline"
                  aria-label={`在 Codex App 中打开 ${label} session`}
                >
                  <span className="truncate">{sessionId}</span>
                  <ExternalLink className="h-3 w-3 shrink-0" aria-hidden />
                </a>
              ) : (
                <span className="truncate font-mono text-[11px] text-text-secondary">
                  {sessionId}
                </span>
              )}
            </TooltipTrigger>
            <TooltipContent className="max-w-[520px] break-all font-mono">
              {sessionId}
            </TooltipContent>
          </Tooltip>
        </div>
      )}
      {agentSessionId && agentSessionId !== sessionId && (
        <div className="flex items-center gap-2">
          <Terminal className="h-3 w-3 shrink-0 text-text-muted" aria-hidden />
          <Tooltip>
            <TooltipTrigger asChild>
              {appURL && openSessionId === agentSessionId ? (
                <a
                  href={appURL}
                  onClick={handleOpenCodexSession}
                  className="flex min-w-0 items-center gap-1 font-mono text-[10px] text-text-muted hover:text-primary hover:underline"
                  aria-label={`在 Codex App 中打开 ${label} agent session`}
                >
                  <span className="truncate">{agentSessionId}</span>
                  <ExternalLink className="h-3 w-3 shrink-0" aria-hidden />
                </a>
              ) : (
                <span className="truncate font-mono text-[10px] text-text-muted">
                  {agentSessionId}
                </span>
              )}
            </TooltipTrigger>
            <TooltipContent className="max-w-[520px] break-all font-mono">
              {agentSessionId}
            </TooltipContent>
          </Tooltip>
        </div>
      )}
      {workDir && (
        <div className="group flex items-center gap-2">
          <FolderCode className="h-3 w-3 shrink-0 text-text-muted" aria-hidden />
          <Tooltip>
            <TooltipTrigger asChild>
              <span className="truncate font-mono text-[10px] text-text-muted">
                {workDir}
              </span>
            </TooltipTrigger>
            <TooltipContent className="max-w-[520px] break-all font-mono">
              {workDir}
            </TooltipContent>
          </Tooltip>
          <button
            type="button"
            className="shrink-0 text-text-muted opacity-0 transition-opacity hover:text-text-secondary group-hover:opacity-100"
            onClick={handleCopyDir}
            aria-label="复制工作目录"
          >
            {dirCopied ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />}
          </button>
        </div>
      )}
      {command && (
        <Button
          size="sm"
          variant="secondary"
          className="w-full gap-1.5 text-[11px]"
          onClick={handleCopy}
        >
          {copied ? <Check className="h-3 w-3" aria-hidden /> : <Copy className="h-3 w-3" aria-hidden />}
          {copied ? "已复制" : "复制终端命令"}
        </Button>
      )}
    </div>
  )
}


function ConfigField({
  label,
  htmlFor,
  tooltip,
  action,
  children,
}: {
  action?: React.ReactNode
  label: string
  htmlFor?: string
  tooltip?: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <div>
      <div className="mb-1.5 flex items-center justify-between">
        <label
          htmlFor={htmlFor}
          className="inline-flex items-center gap-1 text-xs font-medium text-text-secondary"
        >
          {label}
          {tooltip && (
            <Tooltip>
              <TooltipTrigger asChild onClick={(e) => e.preventDefault()}>
                <CircleHelp className="h-3.5 w-3.5 cursor-help text-text-muted/60" />
              </TooltipTrigger>
              <TooltipContent side="top" className="max-w-xs">
                {tooltip}
              </TooltipContent>
            </Tooltip>
          )}
        </label>
        {action}
      </div>
      {children}
    </div>
  )
}

// ── 先验知识 + 后验记忆 ──

function AgentKnowledgeSection({
  subscription,
}: {
  subscription: Subscription
}) {
  const [open, setOpen] = React.useState(false)
  const triggerRef = React.useRef<HTMLButtonElement>(null)
  const subscriptionId = subscription.id

  return (
    <section className="border-b border-border p-4">
      <Collapsible.Root
        open={open}
        onOpenChange={(next) => {
          setOpen(next)
          if (next) scrollTriggerIntoView(triggerRef)
        }}
      >
        <Collapsible.Trigger
          ref={triggerRef}
          className="flex w-full cursor-pointer items-center gap-1 text-xs font-semibold uppercase tracking-wide text-text-subtle transition-colors hover:text-text-secondary"
        >
          {open ? (
            <ChevronDown className="h-3.5 w-3.5" aria-hidden />
          ) : (
            <ChevronRight className="h-3.5 w-3.5" aria-hidden />
          )}
          Agent 知识
        </Collapsible.Trigger>
        <Collapsible.Content className="mt-3 space-y-4">
          <MemoryActions subscription={subscription} />
          <AgentsMdEditor subscriptionId={subscriptionId} />
          <MemoryFilesPanel subscriptionId={subscriptionId} />
          <DreamsPanel subscriptionId={subscriptionId} />
        </Collapsible.Content>
      </Collapsible.Root>
    </section>
  )
}

function MemoryActions({ subscription }: { subscription: Subscription }) {
  const subscriptionId = subscription.id
  const initMemory = useInitMemory(subscriptionId)
  const runDream = useRunDream(subscriptionId)
  const update = useUpdateSubscription()
  const defaultSince = React.useMemo(() => {
    const d = new Date()
    d.setDate(d.getDate() - 7)
    const pad = (n: number) => String(n).padStart(2, "0")
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} 00:00:00`
  }, [])
  const [since, setSince] = React.useState(defaultSince)
  const [dryRun, setDryRun] = React.useState(false)
  const dreamEnabled = !!subscription.dream_enabled

  return (
    <div className="space-y-2 rounded-md border border-border bg-surface-muted/40 p-2.5">
      <div className="grid gap-2">
        <Input
          value={since}
          onChange={(e) => setSince(e.target.value)}
          className="h-8 font-mono text-xs"
          placeholder="2026-06-08 00:00:00"
        />
        <div className="flex flex-wrap gap-2">
          <Button
            size="sm"
            variant="secondary"
            loading={initMemory.isPending}
            onClick={() =>
              initMemory.mutate(
                { since, enable_dream: dreamEnabled },
                {
                  onSuccess: (data) => notifyMemoryInitResult(data),
                  onError: (err) => errorToast(`初始化失败：${err.message}`),
                },
              )
            }
          >
            初始化记忆
          </Button>
          <Button
            size="sm"
            variant="secondary"
            loading={runDream.isPending}
            onClick={() =>
              runDream.mutate(
                { dry_run: dryRun },
                {
                  onSuccess: (data) => {
                    if (data.status === "committed") {
                      toast.success(`做梦已提交：${data.message_count} 条消息`)
                      return
                    }
                    if (data.status === "dry_run") {
                      toast.success(`dry-run 已生成：${data.message_count} 条消息`)
                      return
                    }
                    if (data.status === "no_op") {
                      toast.success("没有待处理的新消息，记忆未修改")
                      return
                    }
                    errorToast(`做梦未提交（${data.status}）：${data.error_summary || "请查看运行记录"}`)
                  },
                  onError: (err) => errorToast(`做梦失败：${err.message}`),
                },
              )
            }
          >
            做梦一次
          </Button>
        </div>
      </div>
      <div className="flex flex-wrap gap-3 text-[11px] text-text-muted">
        <label className="inline-flex items-center gap-1.5">
          <input
            type="checkbox"
            checked={dreamEnabled}
            disabled={update.isPending}
            onChange={(e) => {
              const enabled = e.target.checked
              update.mutate(
                { id: subscriptionId, patch: { dream_enabled: enabled } },
                {
                  onSuccess: () =>
                    toast.success(
                      enabled ? "nightly dream 已开启" : "nightly dream 已关闭",
                    ),
                  onError: (err) =>
                    errorToast(`nightly dream 更新失败：${err.message}`),
                },
              )
            }}
          />
          开启 nightly dream
        </label>
        <label className="inline-flex items-center gap-1.5">
          <input
            type="checkbox"
            checked={dryRun}
            onChange={(e) => setDryRun(e.target.checked)}
          />
          dry-run
        </label>
      </div>
    </div>
  )
}

function AgentsMdEditor({ subscriptionId }: { subscriptionId: string }) {
  const agentsMd = useAgentsMd(subscriptionId)
  const saveAgentsMd = useSaveAgentsMd(subscriptionId)
  const [content, setContent] = React.useState("")
  const [initialized, setInitialized] = React.useState(false)

  React.useEffect(() => {
    if (agentsMd.data && !initialized) {
      setContent(agentsMd.data.content)
      setInitialized(true)
    }
  }, [agentsMd.data, initialized])

  React.useEffect(() => {
    setInitialized(false)
  }, [subscriptionId])

  const dirty = initialized && content !== (agentsMd.data?.content ?? "")

  return (
    <div>
      <label className="mb-1.5 flex items-center gap-1.5 text-xs font-medium text-text-secondary">
        <span>AGENTS.md</span>
        <span className="text-[10px] text-text-muted">先验知识</span>
      </label>
      <Textarea
        rows={6}
        value={content}
        onChange={(e) => setContent(e.target.value)}
        placeholder="定义 Agent 的角色、规则和行为准则。&#10;此文件由 Claude Code 原生加载为 AGENTS.md。"
        className="font-mono text-xs"
      />
      {dirty && (
        <div className="mt-2 flex gap-2">
          <Button
            size="sm"
            onClick={() =>
              saveAgentsMd.mutate(content, {
                onSuccess: () => toast.success("AGENTS.md 已保存"),
                onError: (err) =>
                  errorToast(`保存失败：${err.message}`),
              })
            }
            loading={saveAgentsMd.isPending}
          >
            保存
          </Button>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => setContent(agentsMd.data?.content ?? "")}
          >
            还原
          </Button>
        </div>
      )}
    </div>
  )
}

function MemoryFilesPanel({ subscriptionId }: { subscriptionId: string }) {
  const memoryFiles = useMemoryFiles(subscriptionId)
  const deleteFile = useDeleteMemoryFile(subscriptionId)
  const [selectedFile, setSelectedFile] = React.useState<string | null>(null)

  const files = memoryFiles.data ?? []

  return (
    <div>
      <label className="mb-1.5 flex items-center gap-1.5 text-xs font-medium text-text-secondary">
        <span>memory/</span>
        <span className="text-[10px] text-text-muted">
          后验记忆（Agent 自动读写）
        </span>
      </label>
      {files.length === 0 ? (
        <p className="text-xs text-text-muted">
          暂无记忆文件。Agent 处理消息后会自动创建。
        </p>
      ) : (
        <ul className="space-y-1">
          {files.map((f) => (
            <li
              key={f.name}
              className={cn(
                "group flex cursor-pointer items-center gap-2 rounded px-2 py-1 text-xs transition-colors hover:bg-surface-muted",
                selectedFile === f.name && "bg-surface-muted",
              )}
              onClick={() =>
                setSelectedFile(selectedFile === f.name ? null : f.name)
              }
            >
              <File className="h-3 w-3 shrink-0 text-text-muted" aria-hidden />
              <span className="flex-1 truncate font-mono">{f.name}</span>
              <button
                type="button"
                className="invisible text-text-muted transition-colors hover:text-destructive group-hover:visible"
                onClick={(e) => {
                  e.stopPropagation()
                  deleteFile.mutate(f.name, {
                    onSuccess: () => {
                      toast.success(`${f.name} 已删除`)
                      if (selectedFile === f.name) setSelectedFile(null)
                    },
                    onError: (err) =>
                      errorToast(`删除失败：${err.message}`),
                  })
                }}
                aria-label={`删除 ${f.name}`}
              >
                <Trash2 className="h-3 w-3" />
              </button>
            </li>
          ))}
        </ul>
      )}
      {selectedFile && files.some((file) => file.name === selectedFile) && (
        <MemoryFileViewer
          subscriptionId={subscriptionId}
          name={selectedFile}
        />
      )}
    </div>
  )
}

function DreamsPanel({ subscriptionId }: { subscriptionId: string }) {
  const dreams = useDreams(subscriptionId)
  const latest = dreams.data?.[0]
  const dream = useDream(subscriptionId, latest?.date)

  if (!latest) {
    return null
  }

  return (
    <div>
      <label className="mb-1.5 flex items-center gap-1.5 text-xs font-medium text-text-secondary">
        <span>dreams/</span>
        <span className="text-[10px] text-text-muted">最近审计</span>
      </label>
      <div className="space-y-2 rounded-md border border-border bg-surface-muted/40 p-2.5">
        <div className="font-mono text-xs text-text-secondary">{latest.date}</div>
        {dream.data && (
          <>
            <Textarea
              rows={4}
              value={dream.data.report}
              readOnly
              className="font-mono text-xs"
            />
            <Textarea
              rows={4}
              value={dream.data.diff}
              readOnly
              className="font-mono text-xs"
            />
          </>
        )}
        {dream.isLoading && (
          <p className="text-xs text-text-muted">加载 dream 报告…</p>
        )}
      </div>
    </div>
  )
}

function MemoryFileViewer({
  subscriptionId,
  name,
}: {
  subscriptionId: string
  name: string
}) {
  const file = useMemoryFile(subscriptionId, name)
  const saveFile = useSaveMemoryFile(subscriptionId)
  const [content, setContent] = React.useState("")
  const [initialized, setInitialized] = React.useState(false)

  React.useEffect(() => {
    if (file.data) {
      setContent(file.data.content)
      setInitialized(true)
    }
  }, [file.data])

  React.useEffect(() => {
    setInitialized(false)
  }, [name])

  const dirty = initialized && content !== (file.data?.content ?? "")

  if (file.isLoading) {
    return <p className="mt-2 text-xs text-text-muted">加载中…</p>
  }
  if (!file.data) {
    return <p className="mt-2 text-xs text-text-muted">记忆文件已不可用，请刷新列表。</p>
  }

  return (
    <div className="mt-2">
      <Textarea
        rows={5}
        value={content}
        onChange={(e) => setContent(e.target.value)}
        className="font-mono text-xs"
      />
      {dirty && (
        <div className="mt-2 flex gap-2">
          <Button
            size="sm"
            onClick={() =>
              saveFile.mutate(
                { name, content },
                {
                  onSuccess: () => toast.success(`${name} 已保存`),
                  onError: (err) =>
                    errorToast(`保存失败：${err.message}`),
                },
              )
            }
            loading={saveFile.isPending}
          >
            保存
          </Button>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => setContent(file.data?.content ?? "")}
          >
            还原
          </Button>
        </div>
      )}
    </div>
  )
}
