import * as React from "react"
import { useNavigate } from "@tanstack/react-router"
import { CircleHelp, Loader2, Search, User, Users } from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import {
  fetchActiveProfiles,
  fetchTopConversations,
  initSubscriptionMemory,
  searchGroup,
  searchPerson,
  useStatus,
  useCreateSubscription,
  useForkSubscription,
} from "@/api/queries"
import type {
  ActiveConversation,
  ActiveProfile,
  Contact,
  ExecutionPolicy,
  Group,
  SendPolicy,
  Subscription,
} from "@/types/api"
import { EXECUTION_POLICY_OPTIONS, SEND_POLICY_OPTIONS } from "@/lib/labels"
import { DEFAULT_REPLY_DISCLAIMER_TEXT } from "@/lib/reply-disclaimer"
import { cn } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { CopyableError } from "@/components/ui/copyable-error"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input, Textarea } from "@/components/ui/input"
import { Segmented } from "@/components/ui/segmented"
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"

type SearchTab = "person" | "group" | "top"
type ReplyDisclaimerMode = "inherit" | "on" | "off"

interface Selection {
  type: SearchTab
  label: string
  detail: string
  target: string
  targetOpenId?: string
  conversationId?: string
  profile?: string
}

export function AddSubscriptionDialog({
  open,
  onOpenChange,
  forkSource,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  forkSource?: Subscription
}) {
  const { data: status } = useStatus()
  const instances = status?.platform_instances ?? []
  const [selectedPlatform, setSelectedPlatform] = React.useState("")
  const platform = forkSource?.platform || selectedPlatform || instances[0]?.name || ""
  const instance = instances.find((candidate) => candidate.name === platform)
  const isDWS = instance?.type === "dingtalkdws"
  const canSearch = instance?.directory ?? false
  const [manualAccount, setManualAccount] = React.useState("")
  const searchGeneration = React.useRef(0)
  const navigate = useNavigate()
  const create = useCreateSubscription()
  const fork = useForkSubscription(forkSource?.id)

  const [tab, setTab] = React.useState<SearchTab>("person")
  const [query, setQuery] = React.useState("")
  const [searching, setSearching] = React.useState(false)
  const [searchError, setSearchError] = React.useState<string | null>(null)
  const [persons, setPersons] = React.useState<Contact[]>([])
  const [groups, setGroups] = React.useState<Group[]>([])
  const [topConversations, setTopConversations] = React.useState<ActiveConversation[]>([])
  const [activeProfiles, setActiveProfiles] = React.useState<ActiveProfile[]>([])
  const [selection, setSelection] = React.useState<Selection | null>(null)

  // 第二步：确认配置
  const [name, setName] = React.useState("")
  const [sendPolicy, setSendPolicy] = React.useState<SendPolicy>("approval")
  const [executionPolicy, setExecutionPolicy] =
    React.useState<ExecutionPolicy>("auto")
  const [replyDisclaimer, setReplyDisclaimer] =
    React.useState<ReplyDisclaimerMode>("inherit")
  const [replyDisclaimerText, setReplyDisclaimerText] = React.useState("")
  const [executionRules, setExecutionRules] = React.useState("")
  const [replyRules, setReplyRules] = React.useState("")
  const [initializeMemory, setInitializeMemory] = React.useState(true)
  const [initSince, setInitSince] = React.useState(defaultMemorySince())
  const [enableDream, setEnableDream] = React.useState(false)
  const reset = () => {
    setQuery("")
    setPersons([])
    setGroups([])
    setTopConversations([])
    setActiveProfiles([])
    setSelection(null)
    setSearchError(null)
    setName("")
    setSendPolicy("approval")
    setExecutionPolicy("auto")
    setReplyDisclaimer("inherit")
    setReplyDisclaimerText("")
    setExecutionRules("")
    setReplyRules("")
    setInitializeMemory(true)
    setInitSince(defaultMemorySince())
    setEnableDream(false)
  }

  React.useEffect(() => {
    searchGeneration.current += 1
    setSearching(false)
    setPersons([])
    setGroups([])
    setTopConversations([])
    setActiveProfiles([])
    setSelection(null)
    setSearchError(null)
    setQuery("")
    setManualAccount("")
    setTab("person")
  }, [platform])

  const handleOpenChange = (next: boolean) => {
    onOpenChange(next)
    if (!next) reset()
  }

  const handleReplyDisclaimerChange = (mode: ReplyDisclaimerMode) => {
    setReplyDisclaimer(mode)
    if (mode === "on" && replyDisclaimerText.trim() === "") {
      setReplyDisclaimerText(DEFAULT_REPLY_DISCLAIMER_TEXT)
    }
  }

  // 打开对话框时拉一次活跃组织清单：候选行必须显式标注组织（主组织候选
  // 不再显示为无标签）。拉取失败时退回 profile 原文标签，创建仍由后端
  // 门禁兜底（物化或 400）。
  React.useEffect(() => {
    if (!open || !isDWS || platform !== "dingtalkdws") return
    let cancelled = false
    fetchActiveProfiles()
      .then((items) => {
        if (!cancelled) setActiveProfiles(items)
      })
      .catch(() => {})
    return () => {
      cancelled = true
    }
  }, [open, isDWS, platform])

  // orgLabel 把候选的 profile tag 渲染成显式组织标签：主组织（空 tag）
  // 显示组织名加「·当前」，其余组织显示各自组织名。同一会话在多个组织
  // 都能发现时，各行带各自标签并排展示，不合并。
  const orgLabel = (profile?: string) => {
    const tag = (profile ?? "").trim()
    const entry = activeProfiles.find((p) =>
      tag === "" ? p.primary : p.profile === tag,
    )
    if (entry) {
      const name = entry.organization.trim() || tag || "当前组织"
      return `[${name}${entry.current ? "·当前" : ""}]`
    }
    return tag === "" ? "[当前组织]" : `[${tag}]`
  }

  // 切到「置顶」tab 时自动拉取列表(不需要 query),其它 tab 不预拉。
  React.useEffect(() => {
    if (!open || !canSearch || tab !== "top") return
    let cancelled = false
    setSearching(true)
    setSearchError(null)
    fetchTopConversations(50, false, platform)
      .then((items) => {
        if (!cancelled) setTopConversations(items)
      })
      .catch((err) => {
        if (!cancelled) {
          setSearchError(
            `拉取置顶失败：${err instanceof Error ? err.message : String(err)}。` +
              (isDWS ? "若是登录态失效,请在终端执行 dws auth login 后重试。" : "请检查该平台账号的连接状态。"),
          )
        }
      })
      .finally(() => {
        if (!cancelled) setSearching(false)
      })
    return () => {
      cancelled = true
    }
  }, [open, tab, platform, canSearch])

  const runSearch = async () => {
    const q = query.trim()
    if (!q) return
    const generation = ++searchGeneration.current
    setSearching(true)
    setSearchError(null)
    try {
      if (tab === "person") {
        const results = await searchPerson(q, platform)
        if (generation === searchGeneration.current) setPersons(results)
      } else {
        const results = await searchGroup(q, platform)
        if (generation === searchGeneration.current) setGroups(results)
      }
    } catch (err) {
      if (generation !== searchGeneration.current) return
      // Show the adapter failure for the selected instance.
      setSearchError(
        `搜索失败：${err instanceof Error ? err.message : String(err)}。` +
          (isDWS ? "若是登录态失效，请在终端执行 dws auth login 后重试。" : "请检查该平台账号的连接状态。"),
      )
    } finally {
      if (generation === searchGeneration.current) setSearching(false)
    }
  }

  const pick = (sel: Selection) => {
    setSelection(sel)
    setName(sel.label)
  }

  const submit = () => {
    if (!selection) return
    if (forkSource) {
      fork.mutate(
        {
          type: selection.type === "person" ? "user" : "group",
          target: selection.target,
          target_open_id: selection.targetOpenId,
          conversation_id: selection.conversationId,
          profile: selection.profile,
          name: selection.label,
        },
        {
          onSuccess: (sub) => {
            toast.success(`已基于「${forkSource.name}」创建订阅「${sub.name}」`)
            handleOpenChange(false)
            navigate({
              to: "/subscriptions/$subscriptionId",
              params: { subscriptionId: sub.id },
            })
          },
          onError: (err) => errorToast(`Fork 失败：${err.message}`),
        },
      )
      return
    }
    create.mutate(
      {
        name: name.trim() || selection.label,
        platform,
        source: {
          type: selection.type === "person" ? "user" : "group",
          target: selection.target,
          target_open_id: selection.targetOpenId,
          conversation_id: selection.conversationId,
          profile: selection.profile,
        },
        send_policy: sendPolicy,
        execution_policy: executionPolicy,
        reply_disclaimer:
          replyDisclaimer === "inherit" ? undefined : replyDisclaimer === "on",
        reply_disclaimer_text:
          replyDisclaimer === "on" ? replyDisclaimerText : undefined,
        rules: replyRules,
        execution_rules: executionRules,
        reply_rules: replyRules,
      },
      {
        onSuccess: (sub) => {
          if (initializeMemory) {
            initSubscriptionMemory(sub.id, {
              since: initSince,
              enable_dream: enableDream,
              async: true,
            }).catch((err) => {
              errorToast(`记忆初始化启动失败：${err instanceof Error ? err.message : String(err)}`)
            })
            toast.success(`订阅「${sub.name}」已创建，记忆正在后台初始化…`)
          } else {
            toast.success(`订阅「${sub.name}」已创建`)
          }
          handleOpenChange(false)
          navigate({
            to: "/subscriptions/$subscriptionId",
            params: { subscriptionId: sub.id },
          })
        },
        onError: (err) => errorToast(`创建失败：${err.message}`),
      },
    )
  }

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>{forkSource ? "Fork 订阅" : "添加订阅"}</DialogTitle>
          <DialogDescription>
            {selection
              ? forkSource
                ? `选择目标会话后，将复用「${forkSource.name}」的设置、work dir 和 Proxy 记忆。`
                : "确认订阅配置。发送策略之后可随时在右侧面板调整。"
              : tab === "top"
                ? "从当前平台置顶会话里选择目标，单聊未找到对方身份时请切到「搜人」手动找。"
                : forkSource
                  ? `选择要接收「${forkSource.name}」配置的人或群。`
                  : canSearch ? "搜索当前平台的人或群。" : "请填写平台中的会话 ID 和所属账号。"}
          </DialogDescription>
        </DialogHeader>

        {!selection && (
          <label className="space-y-1 text-sm">
            <span>消息平台</span>
            <select aria-label="消息平台" value={platform} disabled={!!forkSource || instances.length === 0}
              onChange={(event) => setSelectedPlatform(event.target.value)}
              className="w-full rounded-md border border-border bg-surface px-3 py-2">
              {instances.length === 0 && <option value="">正在读取平台目录…</option>}
              {instances.map((entry) => <option key={entry.name} value={entry.name}>{entry.display_name} · {entry.name}</option>)}
            </select>
          </label>
        )}
        {!selection ? (
          <div className="min-h-0 flex-1 space-y-3 overflow-y-auto">
            <Segmented<SearchTab>
              aria-label="搜索类型"
              value={tab}
              onChange={(v) => {
                setTab(v)
                setSearchError(null)
              }}
              options={[
                { value: "person", label: canSearch ? "搜人" : "单聊" },
                { value: "group", label: canSearch ? "搜群" : "群聊" },
                ...(canSearch ? [{ value: "top" as const, label: "置顶" }] : []),
              ]}
              className="w-72"
            />
            {canSearch && tab !== "top" && (
              <form
                className="flex gap-2"
                onSubmit={(e) => {
                  e.preventDefault()
                  void runSearch()
                }}
              >
                <label htmlFor="sub-search" className="sr-only">
                  {tab === "person" ? "搜索花名或工号" : "搜索群名"}
                </label>
                <Input
                  id="sub-search"
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  placeholder={tab === "person" ? "花名 / 姓名 / 工号" : "群名关键字"}
                  autoFocus
                />
                <Button type="submit" loading={searching}>
                  <Search className="h-3.5 w-3.5" aria-hidden />
                  搜索
                </Button>
              </form>
            )}

            {!canSearch && platform && (
              <form className="space-y-2" onSubmit={(event) => {
                event.preventDefault()
                if (query.trim()) pick({ type: tab === "group" ? "group" : "person", label: query.trim(), detail: manualAccount, target: query.trim(), profile: manualAccount.trim() })
              }}>
                <label className="block text-sm">会话 ID<Input aria-label="会话 ID" value={query} onChange={(event) => setQuery(event.target.value)} required /></label>
                <label className="block text-sm">账号<Input aria-label="账号" value={manualAccount} onChange={(event) => setManualAccount(event.target.value)} /></label>
                <Button type="submit">下一步</Button>
              </form>
            )}
            {searchError && (
              <CopyableError copyText={searchError} className="rounded-md bg-destructive-soft px-3 py-2 text-xs text-destructive">
                {searchError}
              </CopyableError>
            )}

            <div className="max-h-64 space-y-1 overflow-y-auto">
              {searching && (
                <div className="flex items-center justify-center gap-2 py-6 text-sm text-text-muted">
                  <Loader2 className="h-4 w-4 animate-spin" aria-hidden />
                  {tab === "top" ? "拉取置顶中…" : "搜索中…"}
                </div>
              )}
              {!searching &&
                tab === "person" &&
                persons.map((c) => (
                  <ResultRow
                    key={`${c.profile || "current"}:${c.openDingTalkId || c.userId}`}
                    icon={<User className="h-4 w-4 text-text-muted" aria-hidden />}
                    title={c.nick ? `${c.name}(${c.nick})` : c.name}
                    detail={`${orgLabel(c.profile)} · ${c.department}`}
                    onPick={() =>
                      pick({
                        type: "person",
                        label: c.nick ? `${c.name}(${c.nick})` : c.name,
                        detail: `${orgLabel(c.profile)} · ${c.department}`,
                        target: c.userId,
                        targetOpenId: c.openDingTalkId,
                        profile: c.profile,
                      })
                    }
                  />
                ))}
              {!searching &&
                tab === "group" &&
                groups.map((g) => (
                  <ResultRow
                    key={`${g.profile || "current"}:${g.openConversationId}`}
                    icon={<Users className="h-4 w-4 text-text-muted" aria-hidden />}
                    title={g.title}
                    detail={`${orgLabel(g.profile)} · ${g.memberCount} 人 · ${g.myRole || g.groupType}`}
                    onPick={() =>
                      pick({
                        type: "group",
                        label: g.title,
                        detail: `${orgLabel(g.profile)} · ${g.memberCount} 人`,
                        target: g.openConversationId,
                        profile: g.profile,
                      })
                    }
                  />
                ))}
              {!searching &&
                tab === "top" &&
                topConversations.map((conv) => {
                  const isDirect = conv.source.type === "user"
                  const resolved =
                    isDirect && (conv.source.target || conv.source.target_open_id)
                  if (isDirect && !resolved) {
                    // 单聊但 aisearch 搜不到对方身份:disabled 行 + Tooltip 引导走「搜人」tab
                    return (
                      <Tooltip key={`${conv.source.profile || "current"}:${conv.id || conv.title}`}>
                        <TooltipTrigger asChild>
                          <div
                            className={cn(
                              "flex w-full cursor-not-allowed items-center gap-2.5 rounded-md border border-transparent px-2.5 py-2 text-left opacity-50",
                            )}
                          >
                            <User className="h-4 w-4 text-text-muted" aria-hidden />
                            <span className="min-w-0">
                              <span className="block truncate text-sm text-text-primary">
                                {conv.title}
                              </span>
                              <span className="block truncate text-xs text-text-muted">
                                单聊 · 未找到用户身份
                              </span>
                            </span>
                          </div>
                        </TooltipTrigger>
                        <TooltipContent side="top" className="max-w-xs">
                          未找到对方身份,无法直接订阅。请切到「搜人」tab 手动搜索。
                        </TooltipContent>
                      </Tooltip>
                    )
                  }
                  return (
                    <ResultRow
                      key={`${conv.source.profile || "current"}:${conv.id || conv.title}`}
                      icon={
                        isDirect ? (
                          <User className="h-4 w-4 text-text-muted" aria-hidden />
                        ) : (
                          <Users className="h-4 w-4 text-text-muted" aria-hidden />
                        )
                      }
                      title={conv.title}
                      detail={`${orgLabel(conv.source.profile)} · ${isDirect ? "单聊 · 置顶" : "群聊 · 置顶"}`}
                      onPick={() =>
                        pick({
                          type: isDirect ? "person" : "group",
                          label: conv.title,
                          detail: `${orgLabel(conv.source.profile)} · ${isDirect ? "单聊" : "群聊"}`,
                          target: conv.source.target,
                          targetOpenId: conv.source.target_open_id || undefined,
                          conversationId: conv.source.conversation_id || conv.id,
                          profile: conv.source.profile,
                        })
                      }
                    />
                  )
                })}
            </div>
          </div>
        ) : (
          <div className="flex min-h-0 flex-1 flex-col gap-4">
          <div className="min-h-0 flex-1 space-y-4 overflow-y-auto">
            <div className="rounded-lg border border-border bg-surface-muted px-3 py-2 text-sm">
              <span className="font-medium">{selection.label}</span>
              <span className="ml-2 text-xs text-text-muted">
                {selection.type === "person" ? "单聊" : "群聊"} · {selection.detail}
              </span>
              <button
                type="button"
                onClick={() => setSelection(null)}
                className="ml-2 cursor-pointer text-xs text-primary hover:underline"
              >
                重新选择
              </button>
            </div>

            {forkSource ? (
              <div className="rounded-md border border-border bg-surface-muted/40 p-3 text-xs text-text-secondary">
                新订阅名称直接使用目标联系人或群名；Agent、规则、发送策略、work dir 和 Proxy
                记忆均从「{forkSource.name}」继承，并创建独立 Proxy session。
              </div>
            ) : (
              <>
            <Field label="订阅名称" htmlFor="sub-name">
              <Input
                id="sub-name"
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>

            <Field label="发送策略">
              <Segmented<SendPolicy>
                aria-label="发送策略"
                value={sendPolicy}
                onChange={setSendPolicy}
                options={SEND_POLICY_OPTIONS}
              />
            </Field>

            <Field
              label="执行方式"
              tooltip="自主选择时，Proxy 可直接完成任务，也可按需启动独立 Execution Session。"
            >
              <Segmented<ExecutionPolicy>
                aria-label="执行方式"
                value={executionPolicy}
                onChange={setExecutionPolicy}
                options={EXECUTION_POLICY_OPTIONS}
              />
            </Field>

            <Field
              label="stand 署名"
              tooltip="默认继承全局 stand 署名；开启时使用钉钉“通过 AI 发送”角标，也可额外填写订阅专属声明后缀。"
            >
              <Segmented<ReplyDisclaimerMode>
                aria-label="stand 署名"
                value={replyDisclaimer}
                onChange={handleReplyDisclaimerChange}
                options={[
                  { value: "inherit", label: "继承" },
                  { value: "on", label: "开启" },
                  { value: "off", label: "关闭" },
                ]}
              />
              {replyDisclaimer === "on" && (
                <Input
                  value={replyDisclaimerText}
                  onChange={(e) => setReplyDisclaimerText(e.target.value)}
                  placeholder={DEFAULT_REPLY_DISCLAIMER_TEXT}
                  className="mt-2 h-8 text-xs"
                />
              )}
            </Field>

            <Field label="执行规则" htmlFor="sub-execution-rules" optional>
              <Textarea
                id="sub-execution-rules"
                rows={3}
                value={executionRules}
                onChange={(e) => setExecutionRules(e.target.value)}
                placeholder="例如：只有涉及代码、排查、确认状态才执行；不替用户做不可逆操作。"
              />
            </Field>

            <Field label="回复规则" htmlFor="sub-reply-rules" optional>
              <Textarea
                id="sub-reply-rules"
                rows={3}
                value={replyRules}
                onChange={(e) => setReplyRules(e.target.value)}
                placeholder="例如：模拟我的语气，少文字，多次发；需要确认时直接问。"
              />
            </Field>

            <div className="space-y-2 rounded-md border border-border bg-surface-muted/40 p-2.5">
              <label className="inline-flex items-center gap-2 text-sm text-text-secondary">
                <input
                  type="checkbox"
                  checked={initializeMemory}
                  onChange={(e) => setInitializeMemory(e.target.checked)}
                />
                创建后初始化记忆
              </label>
              {initializeMemory && (
                <div className="grid gap-2">
                  <Input
                    value={initSince}
                    onChange={(e) => setInitSince(e.target.value)}
                    className="h-8 font-mono text-xs"
                    placeholder="2026-06-08 00:00:00"
                  />
                  <label className="inline-flex items-center gap-2 text-xs text-text-muted">
                    <input
                      type="checkbox"
                      checked={enableDream}
                      onChange={(e) => setEnableDream(e.target.checked)}
                    />
                    同时开启 nightly dream
                  </label>
                </div>
              )}
            </div>
              </>
            )}

          </div>
            <div className="flex shrink-0 justify-end gap-2 border-t border-border pt-4">
              <Button variant="secondary" onClick={() => handleOpenChange(false)}>
                取消
              </Button>
              <Button onClick={submit} loading={forkSource ? fork.isPending : create.isPending}>
                {forkSource ? "Fork 到此会话" : "创建订阅"}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

function defaultMemorySince(): string {
  const d = new Date()
  d.setDate(d.getDate() - 7)
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} 00:00:00`
}

function ResultRow({
  icon,
  title,
  detail,
  onPick,
}: {
  icon: React.ReactNode
  title: string
  detail: string
  onPick: () => void
}) {
  return (
    <button
      type="button"
      onClick={onPick}
      className={cn(
        "flex w-full cursor-pointer items-center gap-2.5 rounded-md border border-transparent px-2.5 py-2 text-left transition-colors duration-150",
        "hover:border-border hover:bg-surface-muted",
      )}
    >
      {icon}
      <span className="min-w-0">
        <span className="block truncate text-sm text-text-primary">{title}</span>
        <span className="block truncate text-xs text-text-muted">{detail}</span>
      </span>
    </button>
  )
}

function Field({
  label,
  htmlFor,
  optional,
  tooltip,
  children,
}: {
  label: string
  htmlFor?: string
  optional?: boolean
  tooltip?: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <div className="space-y-1.5">
      <label
        htmlFor={htmlFor}
        className="inline-flex items-center gap-1 text-xs font-medium text-text-secondary"
      >
        {label}
        {optional && <span className="text-text-subtle">（可选）</span>}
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
      {children}
    </div>
  )
}
