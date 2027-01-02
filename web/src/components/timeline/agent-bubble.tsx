import { uiInstruction } from "@/a2ui/instruction"
import * as React from "react"
import {
  AlertCircle,
  ArrowUpRight,
  Bot,
  BookmarkPlus,
  BrainCircuit,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  CircleSlash,
  CornerDownRight,
  FileCode,
  FileEdit,
  FileText,
  Loader2,
  PencilLine,
  RotateCcw,
  MessageSquare,
  Search,
  Send,
  Square,
  TerminalSquare,
  Wrench,
} from "lucide-react"
import type { LucideIcon } from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { useAppendRequirement } from "@/stand/requirement"
import {
  useApproveItem,
  useEditActionPlanReply,
  useIgnoreItem,
  useInterruptItem,
  useReplyItem,
  useReconcileActionPlan,
  useReprocessItem,
  useRetryActionPlan,
  useRecallSentAction,
} from "@/api/queries"
import type { AgentEvent, InboxItem, UserInstruction } from "@/types/api"
import { decisionActionLabel, statusLabel, statusTone } from "@/lib/labels"
import { formatClock, formatTime, toMillis } from "@/lib/time"
import { cn } from "@/lib/utils"
import { isCallHistoryCollapseEnabled } from "@/lib/agent-bubble-ux"
import { isACPProgressEvent } from "@/lib/sessions"
import { mergeMissionCommandEvents, missionCommand, type MissionCommand } from "@/lib/mission-command"
import { ccStandArguments, ccStandCommandDisplay } from "@/lib/cc-stand-command"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { CodeBlock } from "@/components/ui/code-block"
import { AgentMarkdown } from "@/components/ui/agent-markdown"
import { CopyableError } from "@/components/ui/copyable-error"
import { Textarea } from "@/components/ui/input"
import { ActionPlanPreview } from "@/components/timeline/action-plan-preview"
import { MyBubble } from "@/components/timeline/message-bubble"

/**
 * Agent 气泡（D2/D6）：已受理的活动轮次、失败和 Agent 产出都可见。
 * 气泡 = 叙事：折叠态 ≤4 行调用链 + 草稿区；证据（raw JSON）留在 Runtime。
 * 草稿双态（D1）：approval=虚线+发送按钮 / auto=已发实心。
 */

interface ChainStep {
  key: string
  label: string
  detail: string
  error?: string
  type?: "tool" | "text" | "result" | "progress"
  content?: string
}

function chainSteps(events: AgentEvent[] | undefined, abbreviateResult?: boolean): ChainStep[] {
  if (!events) return []
  const steps: ChainStep[] = []
  events.forEach((ev, i) => {
    if (ev.control) {
      if (isACPProgressEvent(ev)) {
        steps.push({ key: `${i}`, label: "系统进度", detail: ev.content ?? "", type: "progress" })
      }
      return
    }
    const isTool = !!ev.tool_name
    const isText = ev.type === "text" && ev.role === "proxy"
    const isResult = ev.type === "result" && ev.role === "proxy"
    if (!isTool && !isText && !isResult) return
    if (isTool) {
      const display = getToolEventDisplay(ev)
      const detail =
        implicitTurnFailureDetail(ev) ||
        (display.mission ? display.detail : "") ||
        ev.tool_status ||
        (ev.tool_result ? firstLine(ev.tool_result, 48) : "") ||
        display.detail
      steps.push({ key: `${i}`, label: display.label, detail, error: ev.error, type: "tool" })
    } else if (isText) {
      steps.push({ key: `${i}`, label: "消息", detail: firstLine(ev.content ?? "", 48), error: ev.error, type: "text", content: ev.content })
    } else {
      steps.push({ key: `${i}`, label: "完成", detail: firstLine(ev.content ?? "", 48), error: ev.error, type: "result", content: ev.content })
    }
  })
  // Trailing text+result pair is structurally duplicate; keep only 完成
  if (steps.length >= 2) {
    const prev = steps[steps.length - 2]
    const last = steps[steps.length - 1]
    if (prev.type === "text" && last.type === "result") {
      steps.splice(steps.length - 2, 1)
    }
  }
  // Body already shows this content — abbreviate to just the 完成 label
  if (abbreviateResult && steps.length > 0 && steps[steps.length - 1].type === "result") {
    const r = steps[steps.length - 1]
    r.detail = ""
    r.content = undefined
  }
  return steps
}

function firstLine(text: string, max: number): string {
  const line = text.split("\n")[0]?.trim() ?? ""
  return line.length > max ? line.slice(0, max) + "…" : line
}

function implicitTurnFailureDetail(event: AgentEvent): string {
  if (event.type !== "tool_result" || !event.tool_result) return ""
  const line = firstLine(event.tool_result, 160)
  const marker = line.indexOf("implicit_turn_")
  if (marker < 0) return ""
  const detail = line.slice(marker)
  const categories = [
    "implicit_turn_context_missing",
    "implicit_turn_context_expired",
    "implicit_turn_forbidden",
    "implicit_turn_delivery_unknown",
    "implicit_turn_service_unavailable",
    "implicit_turn_protocol_error",
    "implicit_turn_request_invalid",
    "implicit_turn_operation_failed",
  ]
  return categories.some((category) => detail === category || detail.startsWith(`${category}:`)) ? detail : ""
}

function parseToolInput(raw: string | undefined): Record<string, unknown> | null {
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw)
    return parsed && typeof parsed === "object" && !Array.isArray(parsed)
      ? parsed as Record<string, unknown>
      : null
  } catch {
    return null
  }
}

function cleanRawToolInput(raw: string | undefined): string {
  if (!raw) return ""
  return raw.trim()
}

function shortPath(path: string): string {
  return path.split("/").filter(Boolean).slice(-2).join("/") || path
}

function compactCommand(command: string): string {
  const args = ccStandArguments(command)
  if (args) return `cc-stand ${args.slice(0, ["mission", "subs", "execution"].includes(args[0]) ? 2 : 1).join(" ")}`
  return firstLine(command, 96)
}

interface ToolEventDisplay {
  Icon: LucideIcon
  label: string
  detail: string
  inputTitle: string
  inputText: string
  resultTitle: string
  mission?: MissionCommand
}

function getToolEventDisplay(event: AgentEvent): ToolEventDisplay {
  const mission = missionCommand(event)
  if (mission) return {
    Icon: TerminalSquare, label: mission.label, detail: mission.title,
    inputTitle: "命令", inputText: mission.command, resultTitle: "返回结果", mission,
  }
  const name = event.tool_name ?? "tool"
  const nameLower = name.toLowerCase()
  const input = event.raw_tool_input ?? parseToolInput(event.tool_input) ?? undefined
  const rawInput = cleanRawToolInput(event.tool_input)
  const value = (keys: string[]) => {
    for (const key of keys) {
      const candidate = input?.[key]
      if (typeof candidate === "string" && candidate.trim()) return candidate.trim()
    }
    return ""
  }

  const structuredCommand = value(["command", "cmd"])
  if (["bash", "shell", "execute", "run_command", "exec_command"].includes(nameLower) || structuredCommand || ccStandArguments(name)) {
    const command = structuredCommand || rawInput || name
    const ccDisplay = ccStandCommandDisplay(command)
    return {
      Icon: TerminalSquare,
      label: ccDisplay?.label || (event.type === "tool_result" ? "命令输出" : "运行命令"),
      detail: ccDisplay?.detail || compactCommand(command) || name,
      inputTitle: "完整命令",
      inputText: command || rawInput,
      resultTitle: "返回结果",
    }
  }

  if (["read", "read_file", "readfile"].includes(nameLower)) {
    const path = value(["path", "file_path", "filename"])
    return {
      Icon: FileCode,
      label: "读取文件",
      detail: shortPath(path) || name,
      inputTitle: "Input",
      inputText: path || rawInput,
      resultTitle: "Content",
    }
  }

  if (["write", "write_file", "writefile", "create_file"].includes(nameLower)) {
    const path = value(["path", "file_path", "filename"])
    return {
      Icon: FileEdit,
      label: "写入文件",
      detail: shortPath(path) || name,
      inputTitle: "Input",
      inputText: rawInput,
      resultTitle: "Result",
    }
  }

  if (["edit", "str_replace", "str_replace_editor", "strreplace"].includes(nameLower)) {
    const path = value(["path", "file_path", "filename"])
    return {
      Icon: FileEdit,
      label: "编辑文件",
      detail: shortPath(path) || name,
      inputTitle: "Input",
      inputText: rawInput,
      resultTitle: "Result",
    }
  }

  if (["grep", "search", "ripgrep", "glob", "find_files"].includes(nameLower)) {
    const pattern = value(["pattern", "query", "glob_pattern"])
    return {
      Icon: Search,
      label: "搜索",
      detail: pattern || name,
      inputTitle: "Input",
      inputText: rawInput,
      resultTitle: "Matches",
    }
  }

  return {
    Icon: Wrench,
    label: name,
    detail: rawInput ? firstLine(rawInput, 96) : firstLine(event.content ?? "", 96),
    inputTitle: "Input",
    inputText: rawInput,
    resultTitle: "Output",
  }
}

function agentResultTone(
  status: InboxItem["status"],
  rewriteOpen: boolean,
): {
  icon: string
  bubble: string
  pill: string
  StatusIcon: LucideIcon
} {
  if (rewriteOpen || status === "draft") {
    return {
      icon: "text-warning",
      bubble: "agent-border-draft",
      pill: "agent-status-tab-draft",
      StatusIcon: PencilLine,
    }
  }
  if (status === "sent") {
    return {
      icon: "text-success",
      bubble: "agent-border-sent",
      pill: "agent-status-tab-sent",
      StatusIcon: CheckCircle2,
    }
  }
  if (status === "failed") {
    return {
      icon: "text-destructive",
      bubble: "agent-border-error",
      pill: "agent-status-tab-error",
      StatusIcon: AlertCircle,
    }
  }
  if (status === "pending_reply") {
    return {
      icon: "text-decision",
      bubble: "agent-border-draft",
      pill: "agent-status-tab-draft",
      StatusIcon: MessageSquare,
    }
  }
  return {
    icon: "text-text-muted",
    bubble: "agent-border-ignored",
    pill: "agent-status-tab-ignored",
    StatusIcon: CircleSlash,
  }
}

/** 是否已有 Agent 产出；系统进度和轮次状态不算产出。 */
export function hasAgentOutput(item: InboxItem): boolean {
  if (item.direct) return false
  if (item.action_plan) return true
  const draft = item.decision?.reply_draft || item.reply_draft
  if (draft) return true
  if (item.execution_result) return true
  if (item.events?.some((e) => !e.control && e.tool_name)) return true
  if (item.events?.some(
    (e) => !e.control && e.role === "proxy" && (e.type === "text" || e.type === "result"),
  )) return true
  return false
}

/** 轮次可展示受理气泡；忙时本人输入由 Timeline 移到待发栏。 */
export function shouldShowAgentBubble(item: InboxItem): boolean {
  if (item.direct || item.steered_to) return false
  return !!(item.console_origin || item.instructions?.some((instruction) => instruction.owner_authored) ||
    item.status === "queued" || item.status === "processing" || item.status === "failed" ||
    item.status === "pending_reply" || hasAgentOutput(item))
}

/** 尚未受理的请求只展示发送状态，不提供轮次操作。 */
export function PendingAgentBubble({ at }: { at: number }) {
  return (
    <div className="flex flex-col items-end">
      <article className="agent-border ml-12 w-[85%] rounded-lg px-3 py-2" aria-label="Agent 处理气泡">
        <div className="flex items-center gap-2">
          <Bot className="h-3.5 w-3.5 text-primary" aria-hidden />
          <span className="text-xs font-medium text-text-secondary">Agent</span>
          <Badge className="bg-primary-soft text-[11px] text-primary" role="status" aria-label="Agent 状态：准备中">
            <Loader2 className="h-2.5 w-2.5 animate-spin" aria-hidden />
            准备中
          </Badge>
          <time className="text-[11px] text-text-subtle">{formatTime(at)}</time>
        </div>
      </article>
    </div>
  )
}

export function agentOutputTime(item: InboxItem): string | number {
  if (item.status === "sent") return item.sent_at || latestEventTime(item) || item.updated_at
  return latestEventTime(item) || item.created_at || item.updated_at
}

function latestEventTime(item: InboxItem): string {
  if (!item.events?.length) return ""
  for (let i = item.events.length - 1; i >= 0; i--) {
    if (item.events[i].at) return item.events[i].at
  }
  return ""
}

export function AgentBubble({
  item,
  processItem,
  onOpenMission,
  replyContext,
  signature,
  agentName,
  headerAction,
}: {
  item: InboxItem
  processItem?: InboxItem
  replyContext?: { destination: string; author?: string }
  onOpenMission?: (id: string) => void
  /** 替换头部的「Agent」身份，例如由哪个 Stand 处理 */
  signature?: React.ReactNode
  /** 替身名称：用于折叠记录和「代你发出」标注 */
  agentName?: string
  /** 头部最前的附加操作，例如点击打开对应 CC */
  headerAction?: React.ReactNode
}) {
  const approve = useApproveItem()
  const reply = useReplyItem()
  const ignore = useIgnoreItem()
  const retryActionPlan = useRetryActionPlan()
  const editActionPlanReply = useEditActionPlanReply()
  const confirmActionPlanExecuted = useReconcileActionPlan()
  const confirmActionPlanNotExecuted = useReconcileActionPlan()
  const reprocess = useReprocessItem()
  const interrupt = useInterruptItem()
  const recallSentAction = useRecallSentAction()

  const [recallingActionID, setRecallingActionID] = React.useState<string>()

  const collapseHistory = isCallHistoryCollapseEnabled()
  const [manualExpand, setManualExpand] = React.useState<boolean | null>(null)
  const [rewriteOpen, setRewriteOpen] = React.useState(false)
  const [rewriteText, setRewriteText] = React.useState("")

  const traceItem = processItem ?? item
  const msgs = traceItem.messages?.length ? traceItem.messages : traceItem.message?.content ? [traceItem.message] : []
  const isProactive = msgs[0]?.id?.startsWith("proactive-")

  // 本人输入已在对话里单独展示，气泡内不重复，详情仍保留完整记录。
  // round_event_offset / delivered_instr_count are backend delivery cursors
  // — only lastProxyTextOrResult still uses them to find the latest output.
  const currentRoundEvents = React.useMemo(() => mergeMissionCommandEvents(traceItem.events ?? [])
    .filter((event) => event.role !== "user" && (!event.control || isACPProgressEvent(event))), [traceItem.events])
  const allInstructions = React.useMemo(() => {
    const raw = traceItem.instructions ?? []
    const current = raw.filter(ins => !ins.owner_authored && !uiInstruction(traceItem, ins.content))
    if (isProactive && msgs[0]?.content) {
      current.unshift({ at: traceItem.created_at, content: msgs[0].content })
    }
    return current
  }, [traceItem, isProactive, msgs])
  const draft = [item.decision?.reply_draft, item.reply_draft].find((value) => value?.trim()) || ""
  const hasActionPlan = !!item.action_plan
  const lastProxyTextOrResult = React.useMemo(() => {
    if (!item.events) return null
    const off = item.round_event_offset ?? 0
    for (let i = item.events.length - 1; i >= off; i--) {
      const ev = item.events[i]
      if (!ev.control && ev.role === "proxy" && (ev.type === "result" || ev.type === "text") && ev.content?.trim()) {
        return ev.content
      }
    }
    return null
  }, [item.events, item.round_event_offset])
  const isDraft = item.status === "draft"
  const isFailed = item.status === "failed"
  const failureMessage = item.error || "处理失败，未提供错误详情"
  const isPendingReply = item.status === "pending_reply"
  const isUserInterrupted = !!item.user_interrupted
  const hasFinishedExecution = React.useMemo(
    () => item.events?.some((e) => e.role === "execution" && e.type === "result" && e.done) ?? false,
    [item.events],
  )
  const isExecutionHandoff =
    !isUserInterrupted &&
    hasFinishedExecution &&
    (item.status === "superseded" || (isDraft && !draft))
  const execResultLabel = React.useMemo(() => {
    const refs = item.exec_results ?? []
    if (refs.length === 0) return ""
    const ids = refs.map((r) => r.exec_id).filter(Boolean).slice(0, 2)
    const suffix = ids.length > 0 ? ` · ${ids.join(", ")}` : ""
    return `执行结果${suffix}`
  }, [item.exec_results])
  const isRunning = item.status === "queued" || item.status === "processing"
  // Bubble body will display lastProxyTextOrResult — abbreviate trailing result in trace
  // only when agent only printed (no tool calls), otherwise result is a meaningful conclusion
  const bodyShowsProxyResult = !!lastProxyTextOrResult && (isPendingReply || (!draft && !isFailed))
  const steps = chainSteps(currentRoundEvents, bodyShowsProxyResult)
  const tone = statusTone(item.status)
  const resultTone = agentResultTone(item.status, rewriteOpen)
  const vars = { id: item.id, subscriptionId: item.subscription_id }

  const replyAction = item.action_plan?.actions.length === 1 ? item.action_plan.actions[0] : undefined
  const sentReply = item.status === "sent" && replyAction?.type === "reply"
    && item.action_attempts?.some((attempt) => attempt.action_id === replyAction.action_id
      && attempt.status === "sent" && attempt.remote_message_id && !attempt.recall_status)
    ? replyAction.content?.trim()
    : undefined
  const hasProcessDetails =
    !!sentReply || steps.length > 0 || allInstructions.length > 0 || (currentRoundEvents?.length ?? 0) > 0 || !!traceItem.decision
  const showInlineProcess = isRunning && hasProcessDetails
  const isCompactComplete = !isRunning

  // 过程信息在运行态自动展开；完成态默认收起到摘要，保留手动展开入口。
  const autoExpand = showInlineProcess
  const expanded = hasProcessDetails ? manualExpand ?? autoExpand : false
  const setExpanded = (v: boolean | ((prev: boolean) => boolean)) => {
    if (!hasProcessDetails) return
    const next = typeof v === "function" ? v(expanded) : v
    setManualExpand(next)
  }
  const prevRunningRef = React.useRef(isRunning)
  React.useEffect(() => {
    if (prevRunningRef.current && !isRunning) setManualExpand(false)
    prevRunningRef.current = isRunning
  }, [isRunning])

  const collapsedSteps = expanded ? steps : steps.slice(-3)
  const handoffSummary = isExecutionHandoff
    ? "执行结果已转入后续轮次"
    : isUserInterrupted
      ? "已中断"
      : statusLabel(item.status)
  const finalSummary =
    item.status === "ignored"
      ? item.decision?.reasoning || "无需回复"
      : isExecutionHandoff
        ? handoffSummary
      : isDraft && !draft
        ? handoffSummary
        : statusLabel(item.status)
  const statusText = rewriteOpen
    ? "改写中"
    : item.status === "queued"
      ? (item.console_origin || item.owner_command) && !hasAgentOutput(item) ? "准备中" : "排队中"
    : item.status === "processing"
      ? "处理中"
    : isExecutionHandoff || (isDraft && !draft)
        ? handoffSummary
        : statusLabel(item.status)
  const StatusIcon = resultTone.StatusIcon
  const pendingReplyText = (isPendingReply ? lastProxyTextOrResult : "") || draft || ""

  const onError = (action: string) => (err: Error) =>
    errorToast(`${action}失败：${err.message}`)

  const statusCorner = isCompactComplete ? (
    <span
      role="status"
      aria-label={`Agent 状态：${statusText}`}
      className={cn("agent-status-tab", resultTone.pill)}
    >
      <StatusIcon className="h-2.5 w-2.5" aria-hidden />
      <span>{statusText}</span>
    </span>
  ) : null

  const compactProcessTrace = isCompactComplete && (showInlineProcess || expanded || collapseHistory) ? (
    <div className="agent-process-trace mb-3 space-y-0.5 border-b border-border/60 pb-3">
      {traceItem.decision && (
        <p
          className={cn(
            "font-mono text-xs text-text-muted",
            !expanded && "line-clamp-1",
          )}
        >
          <span className="text-text-secondary">
            {decisionActionLabel(traceItem.decision.action)}
          </span>
          {traceItem.decision.reasoning && ` · ${traceItem.decision.reasoning}`}
        </p>
      )}
      {!expanded && !collapseHistory && steps.length > 3 && (
        <p className="font-mono text-[11px] text-text-subtle">
          … 前 {steps.length - 3} 步
        </p>
      )}
      {!expanded && !collapseHistory && collapsedSteps.map((step) => (
        <p
          key={step.key}
          className={cn(
            "flex min-w-0 items-center gap-1.5 font-mono text-xs",
            step.error ? "text-destructive" : "text-text-muted",
          )}
        >
          {stepIcon(step)}
          <span className="min-w-0 max-w-full truncate text-text-secondary">{step.label}</span>
          {step.detail && <span className="min-w-0 truncate">→ {step.detail}</span>}
          {step.error && <AlertCircle className="h-3 w-3 shrink-0" aria-hidden />}
        </p>
      ))}
      {!expanded && !collapseHistory && steps.length === 0 && allInstructions.map((ins, i) => (
        <InlineInstructionRow key={i} content={ins.content} subscriptionId={item.subscription_id} isLast={i === allInstructions.length - 1} />
      ))}
      {(expanded || collapseHistory) && (currentRoundEvents?.length ?? 0) > 0 && (
        <InlineEventTrace events={currentRoundEvents!} instructions={allInstructions} subscriptionId={traceItem.subscription_id} itemId={traceItem.id} onOpenMission={onOpenMission} collapseToLast={collapseHistory && !expanded ? 3 : undefined} abbreviateResult={bodyShowsProxyResult} />
      )}
      {(expanded || collapseHistory) && (currentRoundEvents?.length ?? 0) === 0 && allInstructions.map((ins, i) => (
        <InlineInstructionRow key={i} content={ins.content} subscriptionId={traceItem.subscription_id} isLast={i === allInstructions.length - 1} />
      ))}
    </div>
  ) : null

  if (isPendingReply) {
    return (
      <div className="flex flex-col items-end">
        <article className="w-[78%]" aria-label="Agent 对你说">
          <button
            type="button"
            onClick={() => setExpanded((v) => !v)}
            aria-expanded={expanded}
            className={cn(
              "flex w-full items-center gap-1.5 px-3 pt-2 pb-1 text-left",
              hasProcessDetails ? "cursor-pointer" : "cursor-default",
            )}
          >
            {signature ?? <>
              <Bot className="h-3 w-3 text-decision" aria-hidden />
              <span className="text-xs font-medium text-decision">Agent</span>
            </>}
            <time className="text-[11px] text-text-subtle">{formatTime(agentOutputTime(item))}</time>
            {hasProcessDetails && (
              <span className="ml-auto text-text-subtle">
                {expanded ? (
                  <ChevronDown className="h-3.5 w-3.5" aria-hidden />
                ) : (
                  <ChevronRight className="h-3.5 w-3.5" aria-hidden />
                )}
              </span>
            )}
          </button>

          <div className="agent-border-pending-reply relative rounded-lg px-4 pb-8 pt-3">
            <span
              role="status"
              aria-label="Agent 状态：对你说"
              className="agent-status-tab agent-status-tab-pending-reply"
            >
              <MessageSquare className="h-2.5 w-2.5" aria-hidden />
              <span>对你说</span>
            </span>
            {!rewriteOpen && pendingReplyText && (
              <button
                type="button"
                aria-label="编辑这条 Agent 消息"
                title="编辑"
                onClick={() => {
                  setRewriteText(pendingReplyText)
                  setRewriteOpen(true)
                }}
                className="absolute right-2 top-1.5 z-20 inline-flex h-7 w-7 items-center justify-center rounded text-text-muted/60 transition-colors hover:bg-surface-muted/70 hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-decision/30"
              >
                <PencilLine className="h-3.5 w-3.5" aria-hidden />
              </button>
            )}
            {compactProcessTrace}
            {rewriteOpen ? (
              <div>
                <label htmlFor={`pending-rewrite-${item.id}`} className="sr-only">
                  编辑消息
                </label>
                <Textarea
                  id={`pending-rewrite-${item.id}`}
                  rows={3}
                  value={rewriteText}
                  onChange={(e) => setRewriteText(e.target.value)}
                  autoFocus
                  className="outline-none focus:border-decision focus:ring-1 focus:ring-decision/30 focus-visible:outline-none"
                />
              </div>
            ) : pendingReplyText ? (
              <AgentMarkdown content={pendingReplyText} itemId={item.id} className="[&>p:first-child]:pr-10 [&>div:first-child]:mt-7" />
            ) : null}
          </div>

          {(pendingReplyText || rewriteOpen) && (
            <div className="flex items-center justify-end gap-1 pr-2 pt-1">
              {rewriteOpen && (
                <button
                  type="button"
                  className="inline-flex h-7 cursor-pointer items-center justify-center whitespace-nowrap rounded px-1.5 text-xs font-medium text-text-muted transition-colors duration-150 hover:bg-surface-muted hover:text-text-primary"
                  onClick={() => {
                    setRewriteOpen(false)
                    setRewriteText("")
                  }}
                >
                  取消
                </button>
              )}
              <button
                type="button"
                aria-label="发送这条 Agent 消息"
                className="inline-flex h-7 cursor-pointer items-center justify-center gap-1.5 whitespace-nowrap rounded px-1.5 text-xs font-semibold text-decision transition-colors duration-150 hover:bg-decision/8 hover:text-decision focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-decision/30 disabled:pointer-events-none disabled:opacity-50"
                disabled={reply.isPending || (rewriteOpen && !rewriteText.trim())}
                onClick={() =>
                  reply.mutate(
                    { ...vars, body: { content: rewriteOpen ? rewriteText.trim() : pendingReplyText } },
                    {
                      onSuccess: () => toast.success("已发送"),
                      onError: onError("发送"),
                    },
                  )
                }
              >
                {reply.isPending && <Loader2 className="h-3 w-3 animate-spin" aria-hidden />}
                <Send className="h-3.5 w-3.5" aria-hidden />
                {reply.isPending ? "发送中..." : "发送"}
              </button>
            </div>
          )}
        </article>
      </div>
    )
  }

  if (sentReply && !expanded) return (
    <article className="space-y-3" aria-label="Agent 处理气泡">
      <button type="button" aria-expanded={false} onClick={() => setExpanded(true)}
        className="flex items-center gap-1.5 rounded px-1 py-1 text-xs text-text-muted hover:text-text-primary">
        <ChevronRight className="size-3.5" aria-hidden />
        {agentName ?? "Agent"} 处理记录
      </button>
      <MyBubble content={sentReply} at={item.sent_at}
        annotation={<span className="mt-1 px-1 text-[11px] text-primary" role="status">{agentName ? `已发送 · ${agentName} 代你发出` : "已发送"}</span>} />
    </article>
  )

  return (
    <div className="flex flex-col items-end">
      <article
        className={cn(
          "ml-12",
          isCompactComplete
            ? "w-[78%]"
            : cn("w-[85%] rounded-lg", isFailed ? "agent-border-error" : "agent-border"),
        )}
        aria-label="Agent 处理气泡"
      >
        {/* 头部：身份 + 状态；headerAction 放在最前，例如可点击的 CC 触发器 */}
        <div className={cn(headerAction && cn("flex items-center gap-1.5", isCompactComplete ? "mb-1 justify-end px-1" : "pl-3"))}>
        {headerAction}
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          aria-expanded={expanded}
          aria-label={sentReply ? "Agent 处理记录" : undefined}
          className={cn(
            "flex w-full min-w-0 items-center gap-2 text-left transition-colors focus-visible:outline-none focus-visible:text-primary",
            headerAction && (isCompactComplete ? "mb-0 w-auto px-0" : "flex-1 pl-2"),
            isCompactComplete
              ? "mb-1 justify-end px-1 text-[11px] text-text-subtle"
              : "px-3 pt-2 pb-1",
            hasProcessDetails ? "cursor-pointer" : "cursor-default",
          )}
        >
          {signature ?? <>
            <Bot className={cn(isCompactComplete ? resultTone.icon : "text-primary", isCompactComplete ? "h-3 w-3" : "h-3.5 w-3.5")} aria-hidden />
            <span
              className={cn(
                "font-medium text-text-secondary",
                isCompactComplete ? "text-[11px]" : "text-xs",
              )}
            >
              Agent
            </span>
          </>}
          {!isCompactComplete && (
            <Badge role="status" aria-label={`Agent 状态：${statusText}`} className={cn("text-[11px]", tone.bg, tone.text)}>
              {isRunning && <Loader2 className="h-2.5 w-2.5 animate-spin" aria-hidden />}
              {statusText}
            </Badge>
          )}
          <time className="text-[11px] text-text-subtle">
            {formatTime(agentOutputTime(item))}
          </time>
          {hasProcessDetails && (
            <span
              className={cn(
                "flex items-center gap-1.5 text-text-subtle",
                !isCompactComplete && "ml-auto",
              )}
            >
              {expanded ? (
                <ChevronDown className="h-3.5 w-3.5" aria-hidden />
              ) : (
                <ChevronRight className="h-3.5 w-3.5" aria-hidden />
              )}
            </span>
          )}
        </button>
        </div>

        {isRunning && currentRoundEvents.length === 0 && !hasAgentOutput(traceItem) && (
          <p className="px-3 pb-2 text-xs text-text-muted">
            {item.status === "queued" ? "任务已受理，等待开始处理" : "处理中，等待 Agent 输出"}
          </p>
        )}

        {/* 运行态才显示调用链；完成态只保留最终状态和产出。 */}
        {!isCompactComplete && (showInlineProcess || expanded || collapseHistory) && (
          <div className="space-y-0.5 px-3 pb-1.5">
            {traceItem.decision && (
              <p
                className={cn(
                  "font-mono text-xs text-text-muted",
                  !expanded && "line-clamp-1",
                )}
              >
                <span className="text-text-secondary">
                  {decisionActionLabel(traceItem.decision.action)}
                </span>
                {traceItem.decision.reasoning && ` · ${traceItem.decision.reasoning}`}
              </p>
            )}
            {!expanded && !collapseHistory && steps.length > 3 && (
              <p className="font-mono text-[11px] text-text-subtle">
                … 前 {steps.length - 3} 步
              </p>
            )}
            {!expanded && !collapseHistory && collapsedSteps.map((step) => (
              <p
                key={step.key}
                className={cn(
                  "flex min-w-0 items-center gap-1.5 font-mono text-xs",
                  step.error ? "text-destructive" : "text-text-muted",
                )}
              >
                {stepIcon(step)}
                <span className="min-w-0 max-w-full truncate text-text-secondary">{step.label}</span>
                {step.detail && <span className="min-w-0 truncate">→ {step.detail}</span>}
                {step.error && <AlertCircle className="h-3 w-3 shrink-0" aria-hidden />}
              </p>
            ))}
            {/* 时间线已包含指令；只有未展示时间线且没有步骤时才补充指令。 */}
            {(expanded || collapseHistory) && currentRoundEvents.length > 0 ? (
              <InlineEventTrace events={currentRoundEvents!} instructions={allInstructions} subscriptionId={traceItem.subscription_id} itemId={traceItem.id} onOpenMission={onOpenMission} collapseToLast={collapseHistory && !expanded ? 3 : undefined} abbreviateResult={bodyShowsProxyResult} />
            ) : steps.length === 0 && !traceItem.decision && allInstructions.map((ins, i) => (
              <InlineInstructionRow key={i} content={ins.content} subscriptionId={traceItem.subscription_id} isLast={i === allInstructions.length - 1} />
            ))}
          </div>
        )}

        {/*
          [已废弃] InlineComposer - 引导输入框
          原设计：在 Agent 气泡内嵌入引导输入框，让用户直接引导该轮次。
          废弃原因：routeInstruction 逻辑使引导总是路由到最活跃的 item，
                   导致 InlineComposer 和底部 UnifiedComposer 行为一致，
                   增加理解成本但无实际功能差异。
          替代方案：统一使用底部 UnifiedComposer 输入引导。
        */}

        {/* 错误 */}
        {isFailed && (
          <CopyableError
            copyText={failureMessage}
            className={cn(
              "text-xs text-destructive",
              isCompactComplete
                ? "agent-border-error relative rounded-lg px-4 pb-7 pt-3"
                : "mx-3 mb-2 rounded-md px-2.5 py-1.5",
            )}
          >
            {statusCorner}
            {compactProcessTrace}
            <div className="flex items-start gap-1.5">
              <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden />
              <span className="break-words">{failureMessage}</span>
            </div>
          </CopyableError>
        )}

        {/* Action Plan 是一组不可拆分的外部动作，审批和恢复都只在组级发生。 */}
        {!isRunning && hasActionPlan && item.action_plan && !rewriteOpen && (
          <div className={cn("relative rounded-lg px-4 pb-7 pt-3", resultTone.bubble)}>
            {statusCorner}
            {compactProcessTrace}
            {replyContext && item.action_plan.actions.some((action) => action.type === "reply") && (
              <p className="mb-2 text-xs text-text-muted">
                {replyContext.author && `${replyContext.author} · `}回复至 {replyContext.destination}
              </p>
            )}
            <ActionPlanPreview
              plan={item.action_plan}
              attempts={item.action_attempts ?? []}
              recallingActionID={recallingActionID}
              onEditReply={isDraft ? async (action, content) => {
                if (!item.action_plan) return
                try {
                  await editActionPlanReply.mutateAsync({
                    ...vars,
                    body: {
                      plan_id: item.action_plan.plan_id,
                      action_id: action.action_id,
                      content,
                    },
                  })
                  toast.success("回复内容已更新")
                } catch (error) {
                  onError("更新回复")(error instanceof Error ? error : new Error(String(error)))
                  throw error
                }
              } : undefined}
              onRecall={(action) => {
                if (!item.action_plan || !window.confirm("确定撤回这条已发送的钉钉消息吗？撤回后无法恢复。")) return
                setRecallingActionID(action.action_id)
                recallSentAction.mutate(
                  { ...vars, body: { plan_id: item.action_plan.plan_id, action_id: action.action_id } },
                  {
                    onSuccess: () => toast.success("消息已撤回"),
                    onError: onError("撤回"),
                    onSettled: () => setRecallingActionID(undefined),
                  },
                )
              }}
              pendingAction={
                approve.isPending ? "approve"
                  : ignore.isPending ? "reject"
                    : retryActionPlan.isPending ? "retry"
                      : confirmActionPlanExecuted.isPending ? "confirm_executed"
                        : confirmActionPlanNotExecuted.isPending ? "confirm_not_executed"
                          : undefined
              }
              onApprove={isDraft ? () => approve.mutate(
                { ...vars, body: { plan_id: item.action_plan?.plan_id } },
                { onSuccess: () => toast.success("行动方案已执行"), onError: onError("执行") },
              ) : undefined}
              onReject={isDraft ? () => ignore.mutate(
                { ...vars },
                { onSuccess: () => toast.success("已整组忽略"), onError: onError("忽略") },
              ) : undefined}
              onRetry={isFailed ? () => retryActionPlan.mutate(
                { ...vars },
                { onSuccess: () => toast.success("已重试失败步骤"), onError: onError("重试") },
              ) : undefined}
              onConfirmExecuted={isFailed ? () => confirmActionPlanExecuted.mutate(
                { ...vars, body: { executed: true } },
                { onSuccess: () => toast.success("已按执行成功继续"), onError: onError("核对") },
              ) : undefined}
              onConfirmNotExecuted={isFailed ? () => confirmActionPlanNotExecuted.mutate(
                { ...vars, body: { executed: false } },
                { onSuccess: () => toast.success("已确认未执行并重试"), onError: onError("核对") },
              ) : undefined}
            />
          </div>
        )}

        {/* 草稿区（D1 三态） */}
        {!hasActionPlan && !isRunning && draft && !rewriteOpen && (
          isCompactComplete ? (
            <div className={cn("relative rounded-lg px-4 pb-7 pt-3", resultTone.bubble)}>
              {statusCorner}
              {execResultLabel && <ExecutionResultMarker label={execResultLabel} />}
              {isDraft && (
                <div className="absolute right-2 top-1.5 z-20 flex items-center gap-0.5">
                  <button
                    type="button"
                    aria-label="改写草稿"
                    title="改写"
                    onClick={(e) => {
                      e.stopPropagation()
                      setRewriteText(draft)
                      setRewriteOpen(true)
                    }}
                    className="inline-flex h-7 w-7 items-center justify-center rounded text-text-muted/60 transition-colors hover:bg-surface-muted/70 hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-decision/30"
                  >
                    <PencilLine className="h-3.5 w-3.5" aria-hidden />
                  </button>
                  <button
                    type="button"
                    aria-label="标记为无需回复"
                    title="无需回复"
                    disabled={ignore.isPending}
                    onClick={(e) => {
                      e.stopPropagation()
                      ignore.mutate(
                        { ...vars },
                        {
                          onSuccess: () => toast.success("已标记为无需回复"),
                          onError: onError("标记"),
                        },
                      )
                    }}
                    className="inline-flex h-7 w-7 items-center justify-center rounded text-text-muted/50 transition-colors hover:bg-surface-muted/70 hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-decision/30 disabled:pointer-events-none disabled:opacity-40"
                  >
                    {ignore.isPending ? (
                      <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden />
                    ) : (
                      <CircleSlash className="h-3.5 w-3.5" aria-hidden />
                    )}
                  </button>
                </div>
              )}
              {compactProcessTrace}
              <AgentMarkdown content={draft} itemId={item.id} className="[&>p:first-child]:pr-14 [&>div:first-child]:mt-7" />
            </div>
          ) : (
            <AgentMarkdown content={draft} itemId={item.id} className="mx-3 mb-2 rounded-md bg-surface-muted/60 px-2.5 py-2" />
          )
        )}
        {!hasActionPlan && isDraft && draft && !rewriteOpen && (
          <div className="flex items-center justify-end pr-2 pt-1">
            <button
              type="button"
              aria-label="发送草稿"
              className="inline-flex h-7 cursor-pointer items-center justify-center gap-1.5 whitespace-nowrap rounded px-1.5 text-xs font-semibold text-primary transition-colors duration-150 hover:bg-primary/8 hover:text-primary disabled:pointer-events-none disabled:opacity-50"
              disabled={approve.isPending}
              onClick={() =>
                approve.mutate(
                  { ...vars },
                  {
                    onSuccess: () => toast.success("已发送"),
                    onError: onError("发送"),
                  },
                )
              }
            >
              {approve.isPending && <Loader2 className="h-3 w-3 animate-spin" aria-hidden />}
              <Send className="h-3.5 w-3.5" aria-hidden />
              {approve.isPending ? "发送中..." : isFailed ? "重试未发送动作" : "发送"}
            </button>
          </div>
        )}
        {isCompactComplete && !hasActionPlan && !draft && !rewriteOpen && !isFailed && (
          isCompactComplete ? (
            <div className={cn("relative rounded-lg px-4 pb-7 pt-3", resultTone.bubble)}>
              {statusCorner}
              {isExecutionHandoff && <ExecutionHandoffMarker />}
              {execResultLabel && <ExecutionResultMarker label={execResultLabel} />}
              {compactProcessTrace}
              {lastProxyTextOrResult ? (
                <>
                  <AgentMarkdown content={lastProxyTextOrResult} itemId={item.id} />
                  <div className="absolute bottom-2 right-3">
                    <button
                      type="button"
                      onClick={() =>
                        reply.mutate(
                          { ...vars, body: { content: lastProxyTextOrResult } },
                          {
                            onSuccess: () => toast.success("已转发"),
                            onError: onError("转发"),
                          },
                        )
                      }
                      disabled={reply.isPending}
                      className="flex items-center gap-1 text-[11px] text-text-muted transition-colors hover:text-decision disabled:opacity-40"
                    >
                      <Send className="h-3 w-3" aria-hidden />
                      {reply.isPending ? "转发中…" : "转发"}
                    </button>
                  </div>
                </>
              ) : (
                <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-text-primary select-text">
                  {finalSummary}
                </p>
              )}
            </div>
          ) : (
            <p className="mx-3 mb-2 whitespace-pre-wrap break-words rounded-md bg-surface-muted/60 px-2.5 py-2 text-sm leading-relaxed text-text-primary select-text">
              {lastProxyTextOrResult || finalSummary}
            </p>
          )
        )}
        {rewriteOpen && (
          <div
            className={cn(
              isCompactComplete
                ? cn("relative rounded-lg px-4 pb-7 pt-3", resultTone.bubble)
                : "mx-3 mb-2",
            )}
          >
            {statusCorner}
            {compactProcessTrace}
            <label htmlFor={`rewrite-${item.id}`} className="sr-only">
              改写草稿
            </label>
            <Textarea
              id={`rewrite-${item.id}`}
              rows={3}
              value={rewriteText}
              onChange={(e) => setRewriteText(e.target.value)}
              autoFocus
              className="outline-none focus:border-warning focus:ring-1 focus:ring-warning/30 focus-visible:outline-none"
            />
            <div className="mt-1.5 flex gap-2">
              <Button
                size="sm"
                onClick={() =>
                  reply.mutate(
                    { ...vars, body: { content: rewriteText.trim() } },
                    {
                      onSuccess: () => {
                        setRewriteOpen(false)
                        toast.success("已发送")
                      },
                      onError: onError("发送"),
                    },
                  )
                }
                loading={reply.isPending}
                disabled={!rewriteText.trim()}
              >
                <Send className="h-3 w-3" aria-hidden />
                发送改写内容
              </Button>
              <Button size="sm" variant="ghost" onClick={() => setRewriteOpen(false)}>
                取消
              </Button>
            </div>
          </div>
        )}

        {/* 操作区：失败态保留重跑；草稿态动作贴近气泡呈现。 */}
        {isFailed && !hasActionPlan && !rewriteOpen && (
          <div className="flex items-center justify-end px-3 py-2">
            {isFailed && (
              <Button
                size="sm"
                loading={reprocess.isPending}
                onClick={() =>
                  reprocess.mutate(
                    { ...vars },
                    {
                      onSuccess: () => toast.success("已重新进入处理队列"),
                      onError: onError("重跑"),
                    },
                  )
                }
              >
                <RotateCcw className="h-3 w-3" aria-hidden />
                重跑
              </Button>
            )}
          </div>
        )}

        {/* 中断按钮：仅 Agent 运行中显示 */}
        {isRunning && (
          <div className="flex items-center justify-end border-t border-border px-3 py-2">
            <button
              type="button"
              onClick={() =>
                interrupt.mutate(vars, {
                  onSuccess: () => toast.success("已发送中断"),
                  onError: onError("中断"),
                })
              }
              disabled={interrupt.isPending}
              className="flex shrink-0 cursor-pointer items-center gap-0.5 rounded px-1.5 py-0.5 text-[11px] text-destructive transition-colors hover:bg-destructive-soft disabled:opacity-40"
              aria-label="中断 Agent"
            >
              <Square className="h-2.5 w-2.5" aria-hidden />
              中断
            </button>
          </div>
        )}
      </article>
    </div>
  )
}

function ExecutionResultMarker({ label }: { label: string }) {
  return (
    <p className="mb-2 flex items-center gap-1.5 text-[11px] font-medium text-success">
      <CheckCircle2 className="h-3 w-3" aria-hidden />
      <span>{label}</span>
    </p>
  )
}

function ExecutionHandoffMarker() {
  return (
    <p className="mb-2 flex items-center gap-1.5 text-[11px] font-medium text-text-muted">
      <CornerDownRight className="h-3 w-3" aria-hidden />
      <span>执行结果已转入后续轮次</span>
    </p>
  )
}

function tryPretty(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2)
  } catch {
    return text
  }
}

type TraceItem =
  | { kind: "event"; at: number; event: AgentEvent }
  | { kind: "instruction"; at: number; content: string }

function InlineEventTrace({
  events,
  instructions,
  subscriptionId,
  itemId,
  collapseToLast,
  abbreviateResult,
  onOpenMission,
}: {
  events: AgentEvent[]
  instructions?: UserInstruction[]
  subscriptionId: string
  itemId: string
  collapseToLast?: number
  abbreviateResult?: boolean
  onOpenMission?: (id: string) => void
}) {
  const items = React.useMemo(() => {
    const list: TraceItem[] = events
      .filter((ev) => ev.role !== "user" && (!ev.control || isACPProgressEvent(ev)))
      .map((ev) => ({
        kind: "event",
        at: toMillis(ev.at),
        event: ev,
      }))
    for (const ins of instructions ?? []) {
      list.push({ kind: "instruction", at: toMillis(ins.at), content: ins.content })
    }
    list.sort((a, b) => a.at - b.at)
    // Trailing text+result pair is structurally duplicate; keep only result
    const ev = (idx: number) => (list[idx] as { kind: "event"; event: AgentEvent }).event
    let lastIdx = -1, penultIdx = -1
    for (let i = list.length - 1; i >= 0; i--) {
      if (list[i].kind !== "event") continue
      if (lastIdx === -1) { lastIdx = i } else if (penultIdx === -1) { penultIdx = i; break }
    }
    if (penultIdx >= 0 && ev(penultIdx).type === "text" && ev(lastIdx).type === "result") {
      list.splice(penultIdx, 1)
    }
    return list
  }, [events, instructions])
  const allItems = items
  const shouldCollapse = !!collapseToLast && allItems.length > collapseToLast
  const visibleItems = shouldCollapse ? allItems.slice(-collapseToLast) : allItems

  const hiddenCount = shouldCollapse ? allItems.length - collapseToLast : 0

  return (
    <div className="mt-1">
      {hiddenCount > 0 && (
        <p className="mb-1 font-mono text-[11px] text-text-subtle">
          … 前 {hiddenCount} 步
        </p>
      )}
      {visibleItems.map((item, i) => {
        const origIdx = shouldCollapse ? allItems.length - collapseToLast! + i : i
        const prev = visibleItems[i - 1]
        const isLast = i === visibleItems.length - 1
        const showMeta =
          item.kind === "instruction" ||
          !prev ||
          prev.kind !== "event" ||
          (item.kind === "event" && prev.kind === "event" && prev.event.role !== item.event.role)

        return item.kind === "event" ? (
          <InlineEventRow key={origIdx} event={item.event} itemId={itemId} onOpenMission={onOpenMission} showMeta={showMeta} isLast={isLast} defaultOpen={shouldCollapse && isLast} compact={!!abbreviateResult && isLast && item.event.type === "result"} />
        ) : (
          <InlineInstructionRow key={origIdx} content={item.content} subscriptionId={subscriptionId} isLast={isLast} />
        )
      })}
    </div>
  )
}

/** 事件类型 → 图标映射 */
function eventTypeIcon(type: string, hasError: boolean) {
  if (hasError) return <AlertCircle className="h-3 w-3 text-destructive" aria-hidden />
  switch (type) {
    case "thinking":
      return <BrainCircuit className="h-3 w-3 text-text-subtle" aria-hidden />
    case "tool_use":
      return <Wrench className="h-3 w-3 text-text-muted" aria-hidden />
    case "tool_result":
      return <CheckCircle2 className="h-3 w-3 text-text-subtle" aria-hidden />
    case "text":
      return <MessageSquare className="h-3 w-3 text-primary" aria-hidden />
    case "result":
      return <CheckCircle2 className="h-3 w-3 text-success" aria-hidden />
    default:
      return <FileText className="h-3 w-3 text-text-subtle" aria-hidden />
  }
}

/** ChainStep 类型 → 图标映射 */
function stepIcon(step: ChainStep) {
  if (step.error) return <AlertCircle className="h-3 w-3 shrink-0" aria-hidden />
  switch (step.type) {
    case "progress":
      return <RotateCcw className="h-3 w-3 shrink-0 text-text-muted" aria-hidden />
    case "text":
      return <MessageSquare className="h-3 w-3 shrink-0 text-primary" aria-hidden />
    case "result":
      return <CheckCircle2 className="h-3 w-3 shrink-0 text-success" aria-hidden />
    case "tool":
    default:
      return <Wrench className="h-3 w-3 shrink-0" aria-hidden />
  }
}

const exactTokenCount = new Intl.NumberFormat("zh-CN")
const compactTokenCount = new Intl.NumberFormat("zh-CN", { notation: "compact", maximumFractionDigits: 1 })

function TokenUsage({ event }: { event: AgentEvent }) {
  const input = event.token_usage ? event.token_usage.input_tokens : event.input_tokens
  const output = event.token_usage ? event.token_usage.output_tokens : event.output_tokens
  if (input == null && output == null) return null
  const format = (value?: number | null) => value == null ? "未提供" : value < 10000
    ? exactTokenCount.format(value)
    : compactTokenCount.format(value).replace(/([万亿])$/, " $1")
  const exact = (value?: number | null) => value == null ? "未提供" : exactTokenCount.format(value)
  const explanation = `输入：${exact(input)} token；输出：${exact(output)} token。输入是提供给模型的内容，输出是模型返回的内容。token 是模型计量文本的单位，不等同于字数；数值按 Agent 上报。`
  return (
    <span title={explanation} aria-label={explanation} className="ml-auto inline-flex max-w-full flex-wrap justify-end gap-x-1.5 text-[10px] tabular-nums text-text-subtle">
      <span className="whitespace-nowrap">输入 {format(input)}</span>
      <span className="whitespace-nowrap">输出 {format(output)}</span>
      <span>token</span>
    </span>
  )
}

/**
 * 时间线事件行（Cursor 风格 compact event row）
 * - 左侧图标作为视觉锚点，快速扫描事件类型
 * - proxy / execution 用不同色调区分
 * - tool call 默认折叠，点击展开 input/output
 */
function InlineEventRow({ event, itemId, showMeta, isLast, defaultOpen, compact, onOpenMission }: { event: AgentEvent; itemId: string; showMeta: boolean; isLast: boolean; defaultOpen?: boolean; compact?: boolean; onOpenMission?: (id: string) => void }) {
  const [open, setOpen] = React.useState(compact ? false : (defaultOpen ?? false))
  // 系统进度只展示后端白名单事件的文案与时间，不作为模型回复或可发送内容。
  if (isACPProgressEvent(event)) {
    return (
      <div aria-label="系统进度" className="border-l border-border/70 py-1 pl-2 text-xs text-text-muted">
        <div className="mb-0.5 flex items-center gap-1.5 text-[11px] text-text-subtle">
          <RotateCcw className="h-3 w-3 shrink-0" aria-hidden />
          <span>系统进度</span>
          <time>{formatClock(event.at)}</time>
        </div>
        <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{event.content}</p>
      </div>
    )
  }
  const isProxy = event.role === "proxy"
  const hasError = !!event.error
  const isTool = !!event.tool_name
  const isThinking = event.type === "thinking"
  const toolDisplay = isTool ? getToolEventDisplay(event) : null
  const EventIcon = toolDisplay?.Icon

  const dotColor = hasError
    ? "bg-destructive"
    : isProxy
      ? "bg-primary"
      : "bg-success"

  const hasExpandable = compact
    ? false
    : !!event.content || !!event.tool_input || !!toolDisplay?.inputText || !!event.tool_result || hasError

  const eventLabel = (() => {
    if (toolDisplay) return toolDisplay.label
    if (event.type === "thinking") return "思考"
    if (event.type === "text") return "消息"
    if (event.type === "result") return "完成"
    return event.type
  })()

  const eventDetail = compact ? "" : (() => {
    const implicitFailure = implicitTurnFailureDetail(event)
    if (implicitFailure) return implicitFailure
    if (hasError) return event.error ?? ""
    if (toolDisplay?.detail) return toolDisplay.detail
    if (event.tool_result) return firstLine(event.tool_result, 96)
    if (event.content) return firstLine(event.content, 96)
    return ""
  })()

  return (
    <div className="flex gap-2">
      {/* 左列：圆点 + 竖线 */}
      <div className="flex w-3 shrink-0 flex-col items-center pt-[6px]">
        <div className={cn(
          "shrink-0 rounded-full",
          showMeta ? cn("h-2 w-2", dotColor) : "h-1.5 w-1.5 bg-border",
        )} />
        {!isLast && <div className="mt-0.5 w-px flex-1 bg-border" />}
      </div>

      {/* 右列：内容 */}
      <div className="min-w-0 flex-1 pb-1">
        {showMeta && (
          <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 pb-0.5 text-[11px]">
            <span className={cn("font-semibold", isProxy ? "text-primary" : "text-success")}>
              {event.role}
            </span>
            <time className="text-text-subtle">{formatClock(event.at)}</time>
            <TokenUsage event={event} />
          </div>
        )}

        <button
          type="button"
          onClick={hasExpandable ? () => setOpen((v) => !v) : undefined}
          aria-expanded={hasExpandable ? open : undefined}
          className={cn(
            "flex min-w-0 w-full items-start gap-1.5 py-0.5 text-left focus-visible:outline-none focus-visible:text-primary",
            hasExpandable && "cursor-pointer transition-colors hover:text-primary",
          )}
        >
          <span className="mt-px shrink-0">
            {EventIcon ? (
              <EventIcon className={cn("h-3 w-3", hasError ? "text-destructive" : "text-text-muted")} aria-hidden />
            ) : (
              eventTypeIcon(event.type, hasError)
            )}
          </span>
          <div className="min-w-0 flex-1">
            <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px]">
              <span className={cn(
                "min-w-0 flex-1 truncate font-medium",
                hasError ? "text-destructive" : isTool ? "text-text-secondary" : "text-text-muted",
              )}>
                {eventLabel}
              </span>
              {toolDisplay?.mission && <span className="text-[10px] text-text-muted">{toolDisplay.mission.outcome}</span>}
              {!showMeta && <TokenUsage event={event} />}
              {hasExpandable && (
                <ChevronRight className={cn(
                  "ml-auto h-2.5 w-2.5 shrink-0 text-text-subtle transition-transform",
                  open && "rotate-90",
                )} aria-hidden />
              )}
            </div>

            {(!open || toolDisplay?.mission) && eventDetail && (
              <p className={cn(
                "line-clamp-1 [overflow-wrap:anywhere] text-xs text-text-secondary",
                hasError && "text-destructive",
                isThinking && "italic",
              )}>
                {eventDetail}
              </p>
            )}
          </div>
        </button>

        {toolDisplay?.mission?.recordId && onOpenMission && (
          <button type="button" onClick={() => onOpenMission(toolDisplay.mission!.recordId!)} className="ml-[18px] inline-flex items-center gap-0.5 rounded py-1 text-[11px] text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/30">
            查看事项<ArrowUpRight className="h-3 w-3" aria-hidden />
          </button>
        )}

        {open && (
          <div className="mt-0.5 mb-1 ml-[18px] space-y-1.5 border-l border-border/70 pl-2">
            {event.error && (
              <CopyableError
                copyText={event.error}
                className="py-1 text-xs text-destructive"
                contentClassName="whitespace-pre-wrap break-words"
              >
                {event.error}
              </CopyableError>
            )}
            {event.content && (!isTool && (event.type === "text" || event.type === "result") && (event.role === "proxy" || event.role === "execution") ? (
              <AgentMarkdown content={event.content} itemId={itemId} className="text-xs" />
            ) : (
              <p className={cn(
                "whitespace-pre-wrap [overflow-wrap:anywhere] text-xs leading-relaxed text-text-primary",
                isThinking && "italic text-text-secondary",
              )}>
                {event.content}
              </p>
            ))}
            {(event.tool_input || toolDisplay?.inputText) && (
              <CodeBlock
                title={toolDisplay?.inputTitle ?? "Input"}
                text={toolDisplay?.inputText || tryPretty(event.tool_input || "")}
                collapseAt={12}
              />
            )}
            {event.tool_result && (
              <CodeBlock
                title={toolDisplay?.resultTitle ?? "Output"}
                text={tryPretty(event.tool_result)}
                collapseAt={12}
              />
            )}
          </div>
        )}
      </div>
    </div>
  )
}

/** 时间线引导行：amber 圆点标识用户引导在工具链中的位置 */
function InlineInstructionRow({
  content,
  subscriptionId,
  isLast,
}: {
  content: string
  subscriptionId: string
  isLast: boolean
}) {
  const [open, setOpen] = React.useState(false)
  const [saving, setSaving] = React.useState(false)
  const [saved, setSaved] = React.useState(false)

  const appendRequirement = useAppendRequirement(subscriptionId)
  const saveAsRequirement = async () => {
    setSaving(true)
    try {
      await appendRequirement(content)
      setSaved(true)
      setTimeout(() => setSaved(false), 3000)
      toast.success("已追加到这个对话的要求")
    } catch (err) {
      errorToast(`保存失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="flex gap-2">
      {/* 左列：圆点 + 竖线 */}
      <div className="flex w-3 shrink-0 flex-col items-center pt-[6px]">
        <div className="h-2 w-2 shrink-0 rounded-full bg-warning" />
        {!isLast && <div className="mt-0.5 w-px flex-1 bg-border" />}
      </div>

      {/* 右列：内容 */}
      <div className="min-w-0 flex-1 pb-1">
        <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 pb-0.5 text-[11px]">
          <span className="font-semibold text-warning">user</span>
          <MessageSquare className="h-2.5 w-2.5 text-warning" aria-hidden />
          <span className="text-text-muted">instruction</span>
        </div>
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          className="w-full cursor-pointer text-left transition-colors hover:text-primary focus-visible:outline-none focus-visible:text-primary"
        >
          <p className={cn(
            "break-words text-xs text-text-secondary",
            !open && "line-clamp-1",
          )}>
            {content}
          </p>
        </button>
        {open && (
          <div className="mt-1 mb-1 border-l border-border/70 pl-2">
            <p className="whitespace-pre-wrap break-words text-xs leading-relaxed text-text-primary">
              {content}
            </p>
            <div className="mt-1.5 flex items-center gap-2 text-[11px] text-text-subtle">
              {saved ? (
                <span className="flex items-center gap-0.5 text-success">
                  <Check className="h-3 w-3" aria-hidden />
                  已存
                </span>
              ) : (
                <button
                  type="button"
                  disabled={saving}
                  onClick={saveAsRequirement}
                  className="flex cursor-pointer items-center gap-0.5 transition-colors hover:text-primary disabled:opacity-50"
                >
                  <BookmarkPlus className="h-3 w-3" aria-hidden />
                  存为要求
                </button>
              )}
            </div>
          </div>
        )}
      </div>
    </div>
  )
}

/*
  [已废弃] InlineComposer 组件
  原设计：在 Agent 气泡内嵌入引导输入框，让用户直接引导该轮次。
  废弃原因：routeInstruction 逻辑使引导总是路由到最活跃的 item，
           导致 InlineComposer 和底部 UnifiedComposer 行为一致，
           增加理解成本但无实际功能差异。
  替代方案：统一使用底部 UnifiedComposer 输入引导。
*/
/*
  itemId,
  subscriptionId,
  running,
  onInterrupt,
  interruptPending,
}: {
  itemId: string
  subscriptionId: string
  running: boolean
  onInterrupt: () => void
  interruptPending: boolean
}) {
  const instruction = useAddInstruction()
  const [text, setText] = React.useState("")

  const submit = () => {
    const content = text.trim()
    if (!content) return
    instruction.mutate(
      { id: itemId, subscriptionId, body: { content } },
      {
        onSuccess: () => {
          setText("")
          toast.success("引导已注入")
        },
        onError: (err) => errorToast(`引导失败：${err.message}`),
      },
    )
  }

  return (
    <div className="border-t border-border px-3 py-2">
      <div className="flex items-center gap-1.5">
        {running ? (
          <Loader2 className="h-3 w-3 shrink-0 animate-spin text-primary" aria-hidden />
        ) : (
          <MessageSquare className="h-3 w-3 shrink-0 text-text-subtle" aria-hidden />
        )}
        <input
          type="text"
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing || e.keyCode === 229) return
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault()
              submit()
            }
          }}
          placeholder={running ? "引导 Agent… Enter 发送" : "继续引导… Enter 发送并重跑"}
          className="min-w-0 flex-1 bg-transparent font-mono text-xs text-text-primary placeholder:text-text-subtle focus:outline-none"
        />
        <button
          type="button"
          onClick={submit}
          disabled={!text.trim() || instruction.isPending}
          className="flex shrink-0 cursor-pointer items-center gap-0.5 rounded px-1.5 py-0.5 text-[11px] text-primary transition-colors hover:bg-primary-soft disabled:opacity-40"
        >
          <Send className="h-3 w-3" aria-hidden />
          发送
        </button>
        {running && (
          <button
            type="button"
            onClick={onInterrupt}
            disabled={interruptPending}
            className="flex shrink-0 cursor-pointer items-center gap-0.5 rounded px-1.5 py-0.5 text-[11px] text-destructive transition-colors hover:bg-destructive-soft disabled:opacity-40"
          >
            <Square className="h-2.5 w-2.5" aria-hidden />
            中断
          </button>
        )}
      </div>
    </div>
  )
}
*/

/**
 * 一轮的完整处理过程（ACP 事件流加你中途的引导），不带气泡外框。
 * Stand 的气泡把它收在「处理过程」里；processItem 是并进来的上一轮时用它的过程。
 */
export function ProcessTrace({ item, processItem, onOpenMission }: { item: InboxItem; processItem?: InboxItem; onOpenMission?: (id: string) => void }) {
  const traceItem = processItem ?? item
  const events = React.useMemo(() => mergeMissionCommandEvents(traceItem.events ?? [])
    .filter((event) => event.role !== "user" && (!event.control || isACPProgressEvent(event))), [traceItem.events])
  const instructions = traceItem.instructions?.filter(ins => !uiInstruction(traceItem, ins.content)) ?? []
  if (events.length === 0 && instructions.length === 0) return <p className="text-xs text-text-muted">还没有处理过程。</p>
  return events.length > 0
    ? <InlineEventTrace events={events} instructions={instructions} subscriptionId={traceItem.subscription_id} itemId={traceItem.id} onOpenMission={onOpenMission} />
    : <>{instructions.map((ins, i) => <InlineInstructionRow key={i} content={ins.content} subscriptionId={traceItem.subscription_id} isLast={i === instructions.length - 1} />)}</>
}
