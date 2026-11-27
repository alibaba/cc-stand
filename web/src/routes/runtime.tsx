import * as React from "react"
import { Link, useParams } from "@tanstack/react-router"
import {
  Activity,
  ArrowLeft,
  ArrowUp,
  Check,
  Copy,
  ExternalLink,
  GitBranch,
  HardDrive,
  Loader2,
  MessageSquare,
  MoreHorizontal,
  Pause,
  Plus,
  RotateCcw,
  SquareTerminal,
  Terminal,
  UploadCloud,
} from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { resumeCommand, subscriptionResumeOptions } from "@/lib/agent-resume"
import { isIMEComposing } from "@/lib/ime"
import {
  useAddInstruction,
  useConfig,
  useExecutionCommand,
  useNewExecutionCommand,
  useExecutionSessions,
  useInbox,
  useInterruptItem,
  useOpenCodexProject,
  useReprocessItem,
  useSessionShortcuts,
  useSubscription,
  useSubscriptions,
} from "@/api/queries"
import {
  buildConversationSessions,
  buildExecutionSessions,
  groupEventsIntoBlocks,
} from "@/lib/sessions"
import type { ConversationSession, ExecutionRuntimeSession } from "@/lib/sessions"
import type { AgentConfig, Subscription } from "@/types/api"
import type { SessionShortcut } from "@/api/queries"
import {
  agentTypeLabel,
  isOpenItem,
  sendPolicyLabel,
  statusLabel,
  statusTone,
} from "@/lib/labels"
import { cn } from "@/lib/utils"
import { copyToClipboard } from "@/lib/clipboard"
import { codexThreadURL } from "@/lib/codex"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { EmptyState } from "@/components/ui/empty-state"
import {
  SessionList,
  type RuntimeThreadGroup,
  type RuntimeThreadItem,
} from "@/components/runtime/session-list"
import { AgentWindow } from "@/components/runtime/event-stream"

export function RuntimePage() {
  const [showNewExecution, setShowNewExecution] = React.useState(false)
  const params = useParams({ strict: false }) as { sessionKey?: string }
  const inbox = useInbox({ includeSystem: true })
  const subscriptionsQuery = useSubscriptions()
  const execSessionsQuery = useExecutionSessions()
  const instruct = useAddInstruction()
  const interrupt = useInterruptItem()
  const reprocess = useReprocessItem()

  const subscriptionById = React.useMemo(() => {
    return new Map((subscriptionsQuery.data ?? []).map((sub) => [sub.id, sub]))
  }, [subscriptionsQuery.data])

  const conversationSessions = React.useMemo(
    () => buildConversationSessions(inbox.data ?? []),
    [inbox.data],
  )

  const executionSessions = React.useMemo(
    () => buildExecutionSessions(inbox.data ?? [], execSessionsQuery.data ?? []),
    [inbox.data, execSessionsQuery.data],
  )

  const executionBySubscription = React.useMemo(
    () => buildExecutionBySubscription(executionSessions),
    [executionSessions],
  )

  const threadGroups = React.useMemo(
    () =>
      buildRuntimeThreadGroups(
        conversationSessions,
        executionSessions,
        subscriptionById,
        executionBySubscription,
      ),
    [conversationSessions, executionSessions, subscriptionById, executionBySubscription],
  )

  const firstThreadKey = threadGroups[0]?.threads[0]?.key
  const requestedKey = params.sessionKey
  const activeKey =
    requestedKey && findThread(threadGroups, requestedKey)
      ? requestedKey
      : firstThreadKey

  const activeThread = activeKey ? findThread(threadGroups, activeKey) : undefined
  const activeExecSession =
    activeKey ? executionSessions.find((s) => s.key === activeKey) ?? null : null
  const session =
    activeExecSession || !activeKey
      ? null
      : conversationSessions.find((s) => s.key === activeKey) ?? null
  const activeSubscription = session
    ? subscriptionById.get(session.subscriptionId) ?? null
    : null
  const activeSubscriptionDetail = useSubscription(session?.subscriptionId)
  const effectiveSubscription = session
    ? activeSubscriptionDetail.data ?? activeSubscription
    : null
  const linkedExecSession = session
    ? executionBySubscription.get(session.subscriptionId) ?? null
    : null

  const activeEvents = activeExecSession?.events ?? session?.events ?? []
  const blocks = React.useMemo(
    () => groupEventsIntoBlocks(activeEvents),
    [activeEvents],
  )

  const targetItem = session
    ? (session.items.find(isOpenItem) ?? session.items[0] ?? null)
    : null
  const isProcessing =
    targetItem != null &&
    (targetItem.status === "processing" || targetItem.status === "queued")
  const isLoading = inbox.isLoading || execSessionsQuery.isLoading

  return (
    <div className="flex min-h-0 flex-1 bg-background text-text-primary">
      <SessionList groups={threadGroups} activeKey={activeKey} />

      <section className="flex min-w-0 flex-1 flex-col bg-background">
        <RuntimeTitleBar
          activeThread={activeThread}
          session={session}
          activeExecSession={activeExecSession}
          targetItemFailed={targetItem?.status === "failed"}
          reprocessPending={reprocess.isPending}
          onReprocess={() => {
            if (!targetItem) return
            reprocess.mutate(
              { id: targetItem.id, subscriptionId: targetItem.subscription_id },
              {
                onSuccess: () => toast.success("已重新进入处理队列"),
                onError: (err) => errorToast(`重跑失败：${err.message}`),
              },
            )
          }}
          onNewExecution={() => setShowNewExecution((value) => !value)}
        />

        {showNewExecution && <NewExecutionPanel onClose={() => setShowNewExecution(false)} />}

        <div className="relative flex min-h-0 flex-1 flex-col">
          {blocks.length > 0 ? (
            <AgentWindow blocks={blocks} />
          ) : (
            <div className="flex min-h-0 flex-1 items-center justify-center">
              <EmptyState
                icon={Terminal}
                title={isLoading ? "加载中…" : "选择一个 runtime thread"}
                description={
                  isLoading
                    ? undefined
                    : "Proxy 和 Execution 的运行流会像 Codex thread 一样显示在这里。"
                }
              />
            </div>
          )}

          {activeThread && (
            <EnvironmentPanel
              thread={activeThread}
              session={session}
              execSession={activeExecSession}
              linkedExecSession={linkedExecSession}
              subscription={effectiveSubscription}
            />
          )}
        </div>

        {session && (
          <AgentComposer
            placeholder={
              isProcessing
                ? "Agent 处理中… 输入消息排队注入"
                : targetItem
                  ? "要求后续变更"
                  : "当前没有活跃的处理轮次"
            }
            disabled={!targetItem}
            loading={instruct.isPending}
            isProcessing={isProcessing}
            interruptPending={interrupt.isPending}
            onInterrupt={() => {
              if (!targetItem) return
              interrupt.mutate(
                { id: targetItem.id, subscriptionId: targetItem.subscription_id },
                {
                  onSuccess: () => toast.success("已中断"),
                  onError: (err) => errorToast(`中断失败：${err.message}`),
                },
              )
            }}
            onSubmit={(content) => {
              if (!targetItem) return
              instruct.mutate(
                {
                  id: targetItem.id,
                  subscriptionId: targetItem.subscription_id,
                  body: { content },
                },
                {
                  onSuccess: () => toast.success("已注入"),
                  onError: (err) => errorToast(`失败：${err.message}`),
                },
              )
            }}
          />
        )}

        {activeExecSession && (
          <ExecutionComposer execSession={activeExecSession} />
        )}
      </section>
    </div>
  )
}

function RuntimeTitleBar({
  activeThread,
  session,
  activeExecSession,
  targetItemFailed,
  reprocessPending,
  onReprocess,
  onNewExecution,
}: {
  activeThread?: RuntimeThreadItem
  session: ConversationSession | null
  activeExecSession: ExecutionRuntimeSession | null
  targetItemFailed: boolean
  reprocessPending: boolean
  onReprocess: () => void
  onNewExecution: () => void
}) {
  const Icon = activeExecSession ? SquareTerminal : MessageSquare
  const statusClass =
    activeExecSession?.status === "running"
      ? "bg-primary-soft text-primary"
      : activeExecSession?.status === "failed"
        ? "bg-destructive-soft text-destructive"
        : activeExecSession?.status === "unknown"
          ? "bg-warning-soft text-warning"
          : session
            ? cn(statusTone(session.latestStatus).bg, statusTone(session.latestStatus).text)
            : "bg-surface-muted text-text-muted"

  return (
    <div className="flex h-12 shrink-0 items-center gap-2 border-b border-border bg-surface/80 px-4 backdrop-blur">
      <Icon className="h-4 w-4 shrink-0 text-text-muted" aria-hidden />
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-center gap-2">
          <h1 className="truncate text-[14px] font-semibold text-text-primary">
            {activeThread?.title ?? "Runtime"}
          </h1>
          {activeThread && (
            <Badge className={cn("h-5 rounded-md px-1.5 text-[10px]", statusClass)}>
              {activeThread.status}
            </Badge>
          )}
          {activeExecSession && (
            <Badge
              className={cn(
                "h-5 rounded-md px-1.5 text-[10px]",
                activeExecSession.kind === "external"
                  ? "bg-warning-soft text-warning"
                  : "bg-surface-muted text-text-secondary",
              )}
            >
              {activeExecSession.kind === "external" ? "External" : "Managed"}
            </Badge>
          )}
        </div>
        {activeThread?.subtitle && (
          <p className="truncate text-[11px] text-text-muted">
            {activeThread.subtitle}
          </p>
        )}
      </div>

      <div className="ml-auto flex items-center gap-1">
        <Button size="sm" variant="ghost" onClick={onNewExecution}>
          <Plus className="h-3.5 w-3.5" aria-hidden />
          新建 Execution
        </Button>
        {targetItemFailed && (
          <Button
            size="sm"
            variant="ghost"
            loading={reprocessPending}
            onClick={onReprocess}
          >
            <RotateCcw className="h-3.5 w-3.5" aria-hidden />
            重跑
          </Button>
        )}
        {session && (
          <Link
            to="/subscriptions/$subscriptionId"
            params={{ subscriptionId: session.subscriptionId }}
            className="inline-flex h-7 items-center gap-1.5 rounded-md px-2 text-xs text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary"
          >
            <ArrowLeft className="h-3.5 w-3.5" aria-hidden />
            对话
          </Link>
        )}
        <button
          type="button"
          className="inline-flex h-7 w-7 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary"
          aria-label="更多操作"
        >
          <MoreHorizontal className="h-4 w-4" aria-hidden />
        </button>
      </div>
    </div>
  )
}

function ExecutionComposer({ execSession }: { execSession: ExecutionRuntimeSession }) {
  const [subscriptionId, setSubscriptionId] = React.useState(execSession.subscriptions[0] ?? "")
  const [mode, setMode] = React.useState<"continue" | "fork">("continue")
  const [forkName, setForkName] = React.useState("")
  const execCommand = useExecutionCommand(execSession.key)
  const interrupt = useInterruptItem()
  const interruptItemId = execSession.lastUsedItemId || execSession.events[execSession.events.length - 1]?.sourceItemId || ""

  const fallbackSubscriptionId = execSession.subscriptions[0] ?? ""
  const hasSelectedSubscription = execSession.subscriptions.includes(subscriptionId)
  const canSubmit = mode === "fork"
    ? (!!execSession.agentSessionId && (execSession.canContinue || execSession.kind === "managed"))
    : execSession.canContinue

  React.useEffect(() => {
    if (!hasSelectedSubscription) {
      setSubscriptionId(fallbackSubscriptionId)
    }
  }, [fallbackSubscriptionId, hasSelectedSubscription])

  return (
    <>
      <div className="flex items-center gap-2 border-t border-border bg-surface px-4 py-2 text-xs">
        <button type="button" onClick={() => setMode("continue")} className={cn("rounded-md px-2 py-1", mode === "continue" ? "bg-primary-soft text-primary" : "text-text-muted")}>继续</button>
        <button type="button" onClick={() => setMode("fork")} className={cn("rounded-md px-2 py-1", mode === "fork" ? "bg-primary-soft text-primary" : "text-text-muted")}>分叉</button>
        {mode === "fork" && <input aria-label="分叉会话名称" value={forkName} onChange={(event) => setForkName(event.target.value)} placeholder="新会话名称" className="h-7 min-w-0 flex-1 rounded-md border border-border bg-background px-2 text-xs text-text-primary" />}
      </div>
      {execSession.subscriptions.length > 1 && (
        <div className="border-t border-border bg-surface px-4 py-2 text-xs text-text-muted">
          <label className="flex items-center gap-2">
            <span>结果回投 Proxy</span>
            <select
              value={subscriptionId}
              onChange={(event) => setSubscriptionId(event.target.value)}
              className="h-7 min-w-0 rounded-md border border-border bg-background px-2 text-xs text-text-primary"
              aria-label="选择接收 Execution 结果的 Proxy"
            >
              {execSession.subscriptions.map((id) => (
                <option key={id} value={id}>{id}</option>
              ))}
            </select>
          </label>
        </div>
      )}
      <AgentComposer
        placeholder={
          subscriptionId
            ? canSubmit
              ? execSession.status === "unknown"
                ? "Provider 状态未知；发送后将尝试接管并继续"
                : "要求后续变更"
              : execSession.blockedReason || "当前 session 无法继续"
            : "该执行 session 未关联订阅"
        }
        disabled={!subscriptionId || !canSubmit || (mode === "fork" && !forkName.trim())}
        loading={execCommand.isPending}
        isProcessing={execSession.status === "running"}
        interruptPending={interrupt.isPending}
        onInterrupt={
          interruptItemId
            ? () => {
                interrupt.mutate(
                  { id: interruptItemId, subscriptionId },
                  {
                    onSuccess: () => toast.success("已中断"),
                    onError: (err) => errorToast(`中断失败：${err.message}`),
                  },
                )
              }
            : undefined
        }
        onSubmit={(content) => {
          if (!subscriptionId) return
          execCommand.mutate(
            { content, subscription_id: subscriptionId, mode, name: mode === "fork" ? forkName.trim() : undefined },
            {
              onSuccess: () => toast.success("命令已发送"),
              onError: (err) => errorToast(`命令失败：${err.message}`),
            },
          )
        }}
      />
    </>
  )
}

function NewExecutionPanel({ onClose }: { onClose: () => void }) {
  const config = useConfig()
  const subscriptions = useSubscriptions()
  const create = useNewExecutionCommand()
  const [agent, setAgent] = React.useState("")
  const [subscriptionId, setSubscriptionId] = React.useState("")
  const [name, setName] = React.useState("")
  const [content, setContent] = React.useState("")
  const agents = Object.entries(config.data?.agents ?? {}).filter(([, value]) => value.type)
  const targets = (subscriptions.data ?? []).filter((sub) => sub.enabled !== false && sub.execution_policy !== "disabled")
  const selectedAgent = agents.some(([key]) => key === agent) ? agent : agents[0]?.[0] ?? ""
  const selectedSubscription = targets.some((sub) => sub.id === subscriptionId) ? subscriptionId : targets[0]?.id ?? ""

  return (
    <form
      className="grid gap-2 border-b border-border bg-surface px-4 py-3 text-xs sm:grid-cols-[1fr_1fr_1fr_auto]"
      onSubmit={(event) => {
        event.preventDefault()
        if (!selectedAgent || !selectedSubscription || !name.trim() || !content.trim()) return
        create.mutate(
          { agent: selectedAgent, subscription_id: selectedSubscription, name: name.trim(), content: content.trim() },
          {
            onSuccess: () => { toast.success("新建请求已发给 Proxy"); onClose() },
            onError: (err) => errorToast(`新建失败：${err.message}`),
          },
        )
      }}
    >
      <label className="flex min-w-0 flex-col gap-1 text-text-muted">Agent 配置
        <select aria-label="新会话 Agent 配置" value={selectedAgent} onChange={(event) => setAgent(event.target.value)} className="h-8 rounded-md border border-border bg-background px-2 text-text-primary">
          {agents.map(([key, value]) => <option key={key} value={key}>{key} · {agentTypeLabel(value.type || "")}</option>)}
        </select>
      </label>
      <label className="flex min-w-0 flex-col gap-1 text-text-muted">结果回投 Proxy
        <select aria-label="新会话结果回投 Proxy" value={selectedSubscription} onChange={(event) => setSubscriptionId(event.target.value)} className="h-8 rounded-md border border-border bg-background px-2 text-text-primary">
          {targets.map((sub) => <option key={sub.id} value={sub.id}>{sub.name || sub.id}</option>)}
        </select>
      </label>
      <label className="flex min-w-0 flex-col gap-1 text-text-muted">会话名称
        <input aria-label="新会话名称" value={name} onChange={(event) => setName(event.target.value)} className="h-8 rounded-md border border-border bg-background px-2 text-text-primary" />
      </label>
      <div className="flex items-end gap-1">
        <Button type="submit" size="sm" disabled={!selectedAgent || !selectedSubscription || !name.trim() || !content.trim()} loading={create.isPending}>发起</Button>
        <Button type="button" size="sm" variant="ghost" onClick={onClose}>取消</Button>
      </div>
      <textarea aria-label="新会话任务" value={content} onChange={(event) => setContent(event.target.value)} placeholder="任务描述" rows={2} className="min-h-[64px] resize-y rounded-md border border-border bg-background px-2 py-2 text-text-primary sm:col-span-4" />
    </form>
  )
}

function AgentComposer({
  placeholder,
  disabled,
  loading,
  isProcessing,
  interruptPending,
  onInterrupt,
  onSubmit,
}: {
  placeholder: string
  disabled?: boolean
  loading?: boolean
  isProcessing?: boolean
  interruptPending?: boolean
  onInterrupt?: () => void
  onSubmit: (content: string) => void
}) {
  const [content, setContent] = React.useState("")
  const canSend = !disabled && content.trim().length > 0

  const submit = () => {
    const trimmed = content.trim()
    if (!trimmed || disabled) return
    onSubmit(trimmed)
    setContent("")
  }

  return (
    <div className="min-w-0 shrink-0 overflow-hidden bg-background px-4 pb-4 pt-2 sm:px-5 sm:pb-5">
      <div className="relative mx-auto min-w-0 max-w-full rounded-[22px] border border-border bg-surface shadow-[0_16px_45px_rgba(15,23,42,0.08)] dark:shadow-[0_16px_45px_rgba(0,0,0,0.4)] sm:w-full sm:max-w-[980px] 2xl:ml-[96px] 2xl:mr-[440px]">
        <textarea
          rows={2}
          value={content}
          onChange={(e) => setContent(e.target.value)}
          onKeyDown={(e) => {
            if (isIMEComposing(e)) return
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault()
              submit()
            }
          }}
          disabled={disabled}
          placeholder={placeholder}
          className="min-h-[76px] max-h-[170px] w-full resize-none rounded-t-[22px] border-0 bg-transparent px-5 py-4 text-[15px] leading-relaxed text-text-primary placeholder:text-text-subtle focus:outline-none disabled:cursor-not-allowed"
        />
        <div className="flex h-11 min-w-0 items-center gap-2 px-4 pb-3 pr-14">
          {isProcessing && onInterrupt && (
            <button
              type="button"
              onClick={onInterrupt}
              disabled={interruptPending}
              className="inline-flex h-8 items-center gap-1.5 rounded-full px-2.5 text-[12px] font-medium text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary disabled:opacity-60"
            >
              {interruptPending ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden />
              ) : (
                <Pause className="h-3.5 w-3.5" aria-hidden />
              )}
              中断
            </button>
          )}
          <div className="ml-auto flex shrink-0 items-center gap-2 text-[12px] text-text-subtle">
            {loading && <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden />}
            <span className="hidden sm:inline">Enter 发送</span>
          </div>
        </div>
        <button
          type="button"
          onClick={submit}
          disabled={!canSend || loading}
          className="fixed bottom-7 right-7 z-20 inline-flex h-8 w-8 items-center justify-center rounded-full bg-primary text-primary-foreground shadow-lg shadow-primary/20 transition-colors hover:bg-primary/90 disabled:bg-border-strong md:absolute md:bottom-3 md:right-4 md:z-auto md:shadow-none"
          aria-label="发送"
        >
          {loading ? (
            <Loader2 className="h-4 w-4 animate-spin" aria-hidden />
          ) : (
            <ArrowUp className="h-4 w-4" aria-hidden />
          )}
        </button>
      </div>
    </div>
  )
}

function EnvironmentPanel({
  thread,
  session,
  execSession,
  linkedExecSession,
  subscription,
}: {
  thread: RuntimeThreadItem
  session: ConversationSession | null
  execSession: ExecutionRuntimeSession | null
  linkedExecSession: ExecutionRuntimeSession | null
  subscription: Subscription | null
}) {
  const [copied, setCopied] = React.useState(false)
  const openCodexProject = useOpenCodexProject()
  // agents carries options.hermes_bin, which the resume command needs for
  // installs outside PATH.
  const config = useConfig()
  const shortcuts = useSessionShortcuts()
  const command = resumeCommandFor(session, execSession, subscription, config.data?.agents, shortcuts.data)
  const nativeSessionId = execSession?.agentSessionId || subscription?.session_id || session?.sessionId
  const nativeAgentType = execSession?.agentType || subscription?.session_agent_type
  const commandRow = shortcuts.data?.find((row) => row.agent_type === nativeAgentType && row.session_id === nativeSessionId)
  const missingCommandText = nativeSessionId
    ? commandRow?.blocked_reason || (shortcuts.isLoading ? "正在读取终端恢复命令。" : "此会话暂不支持终端恢复。")
    : "等待 session 初始化后生成。"
  const runtimeKind = thread.kind === "execution" ? "Execution" : "Proxy"
  const codePath = resolveRuntimeWorkDir(execSession, linkedExecSession, subscription)
  const statePath = resolveRuntimeStateDir(execSession, linkedExecSession, subscription)
  const source = execSession?.providerSource
    ? `${agentTypeLabel(execSession.agentType || "agent")} · ${execSession.providerSource}`
    : subscription?.source.type === "group"
      ? "钉钉群聊"
      : subscription?.source.type === "user"
        ? "钉钉单聊"
        : thread.kind === "execution"
          ? "Execution"
          : "Proxy"
  const sessionID =
    execSession?.agentSessionId ||
    execSession?.sessionId ||
    subscription?.session_id ||
    session?.sessionId ||
    ""
  const agentSessionID = execSession
    ? execSession.agentSessionId || ""
    : subscription?.session_id || (session?.sessionId === "default" ? "" : session?.sessionId) || ""
  const agentType = execSession?.agentType || subscription?.session_agent_type
  const appURL = codePath ? codexThreadURL(agentType, agentSessionID) : ""
  const policy = subscription
    ? sendPolicyLabel(subscription.send_policy)
    : thread.kind === "execution"
      ? "Execution"
      : "Proxy"
  const directoryLabel =
    codePath
      ? workspaceLabel(codePath)
      : statePath
        ? workspaceLabel(statePath)
        : "暂无目录"
  const recentTask = thread.subtitle || session?.items[0]?.decision?.task || execSession?.currentTask || ""
  const linkedExecutionLabel = linkedExecSession
    ? `${linkedExecSession.name || linkedExecSession.sessionId} · ${linkedExecSession.status}`
    : ""
  const copyCommand = async () => {
    if (!command) return
    const result = await copyToClipboard(command, { showToast: false })
    if (result.ok) {
      setCopied(true)
      toast.success("终端命令已复制")
      window.setTimeout(() => setCopied(false), 1600)
    } else if (result.method === "failed") {
      errorToast("终端命令复制失败,请手动选中")
    }
  }
  const handleOpenCodexSession = async (event: React.MouseEvent<HTMLAnchorElement>) => {
    event.preventDefault()
    if (!appURL || !codePath) return
    try {
      await openCodexProject.mutateAsync(codePath)
      window.location.assign(appURL)
    } catch (err) {
      errorToast(`Codex 项目打开失败：${err instanceof Error ? err.message : String(err)}`)
    }
  }

  return (
    <aside className="absolute right-5 top-5 z-10 hidden w-[360px] rounded-[22px] border border-border bg-surface/95 p-5 shadow-[0_18px_55px_rgba(15,23,42,0.12)] dark:shadow-[0_18px_55px_rgba(0,0,0,0.45)] backdrop-blur 2xl:block">
      <div className="mb-4 flex items-center justify-between">
        <h2 className="text-[16px] font-semibold text-text-muted">环境信息</h2>
        <button
          type="button"
          className="inline-flex h-7 w-7 items-center justify-center rounded-full text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary"
          aria-label="展开环境信息"
        >
          <Plus className="h-4 w-4" aria-hidden />
        </button>
      </div>

      <div className="space-y-3">
        <div className="flex items-center gap-3">
          <Activity className="h-4 w-4 shrink-0 text-text-muted" aria-hidden />
          <span className="text-[15px] font-semibold text-text-primary">事件</span>
          <span className="ml-auto text-[14px] text-text-secondary">
            {thread.eventCount.toLocaleString()} 条
          </span>
        </div>
        <EnvRow
          icon={GitBranch}
          label={runtimeKind}
          value={sessionID ? compactID(sessionID) : "未创建"}
          muted={!sessionID}
          href={appURL}
          onLinkClick={handleOpenCodexSession}
        />
        <EnvRow icon={HardDrive} label={codePath ? "工作目录" : "状态目录"} value={directoryLabel} muted={!codePath && !statePath} />
        <EnvRow icon={UploadCloud} label="状态" value={thread.status} />
        <EnvRow icon={MessageSquare} label="来源" value={source} muted={!subscription} />
      </div>

      <div className="my-4 border-t border-border" />

      <div className="space-y-3">
        <PanelSectionTitle>会话上下文</PanelSectionTitle>
        <PanelDetailRow label={execSession ? "名称" : "订阅"} value={thread.title} />
        <PanelDetailRow label="发送策略" value={policy} />
        {execSession && <PanelDetailRow label="Session" value={execSession.kind === "external" ? "External（待接管）" : "Managed（CC Stand）"} />}
        {execSession?.agentType && <PanelDetailRow label="Provider" value={agentTypeLabel(execSession.agentType)} />}
        {execSession?.agentConfigName && <PanelDetailRow label="Agent 配置" value={execSession.agentConfigName} />}
        {execSession?.statusSource && <PanelDetailRow label="状态来源" value={execSession.statusSource} />}
        {execSession && execSession.subscriptions.length > 0 && <PanelDetailRow label="可用 Proxy" value={execSession.subscriptions.join(", ")} />}
        {execSession?.blockedReason && <PanelDetailRow label="无法继续" value={execSession.blockedReason} />}
        {recentTask && <PanelDetailRow label="最近输入" value={recentTask} />}
        {linkedExecutionLabel && <PanelDetailRow label="Execution" value={linkedExecutionLabel} />}
      </div>

      <div className="my-4 border-t border-border" />

      <div>
        <h3 className="mb-2 text-[13px] font-semibold text-text-muted">终端命令</h3>
        {command ? (
          <div className="rounded-lg border border-border bg-background px-3 py-2">
            <p className="truncate font-mono text-[12px] leading-5 text-text-secondary">
              {command}
            </p>
          </div>
        ) : (
          <p className="text-[12px] leading-5 text-text-muted">
            {missingCommandText}
          </p>
        )}
      </div>

      <Button
        size="sm"
        variant="secondary"
        className="mt-4 h-8 w-full rounded-lg bg-background text-[12px]"
        onClick={copyCommand}
        disabled={!command}
      >
        {copied ? <Check className="h-3.5 w-3.5" aria-hidden /> : <Copy className="h-3.5 w-3.5" aria-hidden />}
        {command ? (copied ? "已复制" : "复制终端命令") : "暂无终端命令"}
      </Button>
    </aside>
  )
}

function EnvRow({
  icon: Icon,
  label,
  value,
  muted,
  href,
  onLinkClick,
}: {
  icon: typeof Activity
  label: string
  value: string
  muted?: boolean
  href?: string
  onLinkClick?: React.MouseEventHandler<HTMLAnchorElement>
}) {
  return (
    <div className={cn("flex items-center gap-3", muted && "opacity-60")}>
      <Icon className="h-4 w-4 shrink-0 text-text-muted" aria-hidden />
      <span className="text-[15px] font-semibold text-text-primary">{label}</span>
      {href ? (
        <a
          href={href}
          onClick={onLinkClick}
          className="ml-auto flex min-w-0 max-w-[190px] items-center gap-1 text-right text-[14px] text-text-secondary hover:text-primary hover:underline"
          aria-label="在 Codex App 中打开 session"
        >
          <span className="truncate">{value}</span>
          <ExternalLink className="h-3.5 w-3.5 shrink-0" aria-hidden />
        </a>
      ) : (
        <span className="ml-auto max-w-[190px] truncate text-right text-[14px] text-text-secondary">
          {value}
        </span>
      )}
    </div>
  )
}

function PanelSectionTitle({ children }: { children: React.ReactNode }) {
  return (
    <h3 className="pt-1 text-[13px] font-semibold text-text-muted">
      {children}
    </h3>
  )
}

function PanelDetailRow({
  label,
  value,
}: {
  label: string
  value: string
}) {
  return (
    <div className="flex items-start gap-3 text-[13px] leading-5">
      <span className="w-16 shrink-0 text-text-muted">{label}</span>
      <span className="min-w-0 flex-1 truncate text-text-secondary">{value}</span>
    </div>
  )
}

function buildExecutionBySubscription(sessions: ExecutionRuntimeSession[]) {
  const map = new Map<string, ExecutionRuntimeSession>()
  for (const session of sessions) {
    for (const subID of session.subscriptions) {
      const prev = map.get(subID)
      if (!prev || session.lastEventAt > prev.lastEventAt) {
        map.set(subID, session)
      }
    }
  }
  return map
}

function buildRuntimeThreadGroups(
  conversations: ConversationSession[],
  executions: ExecutionRuntimeSession[],
  subscriptionById: Map<string, Subscription>,
  executionBySubscription: Map<string, ExecutionRuntimeSession>,
): RuntimeThreadGroup[] {
  const groups = new Map<string, RuntimeThreadGroup>()

  const addThread = (
    groupKey: string,
    label: string,
    path: string | undefined,
    thread: RuntimeThreadItem,
  ) => {
    const group = groups.get(groupKey) ?? { key: groupKey, label, path, threads: [] }
    group.threads.push(thread)
    groups.set(groupKey, group)
  }

  for (const conversation of conversations) {
    const sub = subscriptionById.get(conversation.subscriptionId)
    const linkedExec = executionBySubscription.get(conversation.subscriptionId)
    const workspacePath =
      linkedExec?.agentWorkDir ||
      cleanWorkspacePath(sub?.execution?.work_dir)
    const label = workspaceLabel(workspacePath)
    const groupKey = workspacePath ? `workspace:${workspacePath}` : "workspace:plain"
    addThread(groupKey, label, workspacePath || undefined, {
      key: conversation.key,
      kind: "proxy",
      title: conversation.subscriptionName,
      subtitle: proxySubtitle(conversation),
      status: statusLabel(conversation.latestStatus),
      lastEventAt: conversation.lastEventAt,
      eventCount: conversation.events.length,
    })
  }

  for (const execution of executions) {
    const workspacePath =
      cleanWorkspacePath(execution.agentWorkDir) ||
      cleanWorkspacePath(execution.workspace) ||
      parentDir(execution.workDir)
    const label = workspaceLabel(workspacePath)
    const groupKey = workspacePath ? `workspace:${workspacePath}` : "workspace:execution"
    addThread(groupKey, label, workspacePath || undefined, {
      key: execution.key,
      kind: "execution",
      executionKind: execution.kind,
      title: execution.name || execution.sessionId,
      subtitle: executionSubtitle(execution),
      status: execution.status,
      lastEventAt: execution.lastEventAt,
      eventCount: execution.events.length,
    })
  }

  const result = [...groups.values()]
  for (const group of result) {
    group.threads.sort((a, b) => b.lastEventAt - a.lastEventAt || a.title.localeCompare(b.title))
  }
  result.sort((a, b) => groupLastEvent(b) - groupLastEvent(a) || a.label.localeCompare(b.label))
  return result
}

function findThread(groups: RuntimeThreadGroup[], key: string): RuntimeThreadItem | undefined {
  for (const group of groups) {
    const found = group.threads.find((thread) => thread.key === key)
    if (found) return found
  }
  return undefined
}

function groupLastEvent(group: RuntimeThreadGroup): number {
  return Math.max(...group.threads.map((thread) => thread.lastEventAt), 0)
}

function proxySubtitle(session: ConversationSession): string {
  const latest = session.items[0]
  const task = latest?.decision?.task
  if (task) return truncateOneLine(task, 54)
  const messages = latest?.messages && latest.messages.length > 0
    ? latest.messages
    : latest?.message
      ? [latest.message]
      : []
  const content = messages[messages.length - 1]?.content
  if (content) return truncateOneLine(content, 54)
  return `${session.events.length} events`
}

function executionSubtitle(session: ExecutionRuntimeSession): string {
  return truncateOneLine(
    session.currentTask ||
      session.lastResultSummary ||
      session.summary ||
      session.agentWorkDir ||
      session.workDir ||
      session.status,
    54,
  )
}

function truncateOneLine(value: string, max: number): string {
  const text = value.replace(/\s+/g, " ").trim()
  if (text.length <= max) return text
  return `${text.slice(0, max - 1)}…`
}

function cleanWorkspacePath(path?: string): string {
  const trimmed = path?.trim() ?? ""
  if (!trimmed || trimmed === ".") return trimmed
  return trimmed.replace(/\/+$/, "")
}

function isAbsolutePath(path?: string): boolean {
  return !!path && path.startsWith("/")
}

function firstAbsolutePath(...paths: Array<string | undefined>): string {
  for (const path of paths) {
    const clean = cleanWorkspacePath(path)
    if (isAbsolutePath(clean)) return clean
  }
  return ""
}

function resolveRuntimeWorkDir(
  execSession: ExecutionRuntimeSession | null,
  linkedExecSession: ExecutionRuntimeSession | null,
  subscription: Subscription | null,
): string {
  return firstAbsolutePath(
    execSession?.agentWorkDir,
    execSession?.workDir,
    linkedExecSession?.agentWorkDir,
    linkedExecSession?.workDir,
    subscription?.execution?.work_dir,
  )
}

function resolveRuntimeStateDir(
  execSession: ExecutionRuntimeSession | null,
  linkedExecSession: ExecutionRuntimeSession | null,
  subscription: Subscription | null,
): string {
  return firstAbsolutePath(
    execSession?.workspace,
    execSession?.workDir,
    linkedExecSession?.workspace,
    linkedExecSession?.workDir,
    subscription?.session_work_dir,
  )
}

function workspaceLabel(path?: string): string {
  if (!path) return "普通对话"
  if (path === ".") return "本地"
  const clean = cleanWorkspacePath(path)
  const parts = clean.split("/").filter(Boolean)
  return parts[parts.length - 1] || clean || "本地"
}

function parentDir(path: string): string {
  const clean = cleanWorkspacePath(path)
  const idx = clean.lastIndexOf("/")
  return idx > 0 ? clean.slice(0, idx) : ""
}

function compactID(id: string): string {
  if (id.length <= 24) return id
  return `${id.slice(0, 10)}…${id.slice(-8)}`
}

function resumeCommandFor(
  session: ConversationSession | null,
  execSession: ExecutionRuntimeSession | null,
  subscription: Subscription | null,
  agents: Record<string, Partial<AgentConfig>> | undefined,
  shortcuts: readonly SessionShortcut[] = [],
): string {
  if (execSession) return executionResumeCommand(execSession, subscription, agents, shortcuts)
  const sessionId = subscription?.session_id || session?.sessionId || ""
  const workDir = firstAbsolutePath(subscription?.session_work_dir)
  if (!sessionId || sessionId === "default" || !workDir) return ""
  return resumeCommand(
    subscription?.session_agent_type || "claudecode",
    workDir,
    sessionId,
    subscriptionResumeOptions(subscription, agents, "proxy"),
    shortcuts,
  )
}

function executionResumeCommand(
  session: ExecutionRuntimeSession,
  subscription: Subscription | null,
  agents: Record<string, Partial<AgentConfig>> | undefined,
  shortcuts: readonly SessionShortcut[] = [],
): string {
  if (!session.agentSessionId) return ""
  const workDir = firstAbsolutePath(session.agentWorkDir, session.workDir, session.workspace)
  if (!workDir) return ""
  return resumeCommand(
    session.agentType || "claudecode",
    workDir,
    session.agentSessionId,
    subscriptionResumeOptions(subscription, agents, "execution"),
    shortcuts,
  )
}
