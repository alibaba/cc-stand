import * as React from "react"
import Markdown from "react-markdown"
import { AgentMarkdown } from "@/components/ui/agent-markdown"
import remarkGfm from "remark-gfm"
import {
  AlertCircle,
  BrainCircuit,
  Check,
  ChevronDown,
  ChevronRight,
  FileCode,
  FileEdit,
  Loader2,
  MessageSquare,
  MessageSquarePlus,
  Play,
  Search,
  SquareTerminal,
  Terminal,
  Wand2,
  Wrench,
} from "lucide-react"
import type { Block, NarrativeKind, RuntimeEvent } from "@/lib/sessions"
import { decisionActionLabel } from "@/lib/labels"
import { formatClock } from "@/lib/time"
import { cn } from "@/lib/utils"
import { CodeBlock, MarkdownCodeBlock } from "@/components/ui/code-block"
import { CopyButton } from "@/components/ui/copy-button"
import { CopyableError } from "@/components/ui/copyable-error"
import { EmptyState } from "@/components/ui/empty-state"

function tryPretty(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2)
  } catch {
    return text
  }
}

export function AgentWindow({ blocks, compact = false, fullWidth = false }: {
  blocks: Block[]
  compact?: boolean
  fullWidth?: boolean
}) {
  const scrollRef = React.useRef<HTMLDivElement>(null)
  const userScrolledUpRef = React.useRef(false)

  React.useEffect(() => {
    const el = scrollRef.current
    if (!el) return
    const handleScroll = () => {
      const { scrollTop, scrollHeight, clientHeight } = el
      userScrolledUpRef.current = scrollHeight - scrollTop - clientHeight > 80
    }
    el.addEventListener("scroll", handleScroll, { passive: true })
    return () => el.removeEventListener("scroll", handleScroll)
  }, [])

  React.useEffect(() => {
    if (!userScrolledUpRef.current && scrollRef.current) {
      scrollRef.current.scrollTop = scrollRef.current.scrollHeight
    }
  }, [blocks.length])

  if (blocks.length === 0) {
    return (
      <div className="flex min-h-0 flex-1 items-center justify-center">
        <EmptyState
          icon={Terminal}
          title="该 thread 暂无事件"
          description="消息到达后，agent 运行流会出现在这里。"
        />
      </div>
    )
  }

  return (
    <div
      ref={scrollRef}
      className={cn("min-h-0 flex-1 overflow-x-hidden overflow-y-auto", !compact && "bg-background 2xl:pr-[400px]")}
      role="log"
      aria-label="Agent Window"
    >
      <div className={cn("mx-auto flex w-full min-w-0 flex-col", !fullWidth && "max-w-conversation",
        compact ? "px-2.5" : "px-6 py-4")}>
        {blocks.map((block) => (
          <BlockRenderer key={block.key} block={block} />
        ))}
      </div>
    </div>
  )
}

const BlockRenderer = React.memo(function BlockRenderer({ block }: { block: Block }) {
  switch (block.kind) {
    case "harness":
      return (
        <div role="status" className="flex min-w-0 items-start gap-2 py-2 text-[13px] text-text-secondary">
          {block.done ? <Check className="mt-0.5 h-4 w-4 shrink-0" aria-hidden /> : <Loader2 className="mt-0.5 h-4 w-4 shrink-0 animate-spin" aria-hidden />}
          <span className="min-w-0 [overflow-wrap:anywhere]">{block.content}</span>
        </div>
      )
    case "text":
      return <TextBlock content={block.content} role={block.role} itemId={block.sourceItemId} />
    case "thinking":
      return <ThinkingBlock content={block.content} />
    case "tool_group":
      return <ToolGroupBlock tools={block.tools} />
    case "narrative":
      return <NarrativeBlock event={block.event} />
    case "error":
      return <ErrorBlock error={block.error} />
    case "result":
      return <ResultBlock content={block.content} itemId={block.sourceItemId} />
    default:
      return null
  }
})

function TextBlock({ content, role, itemId }: { content: string; role: string; itemId?: string }) {
  const label = roleLabel(role)
  return (
    <article className="py-3">
      <div className="mb-1.5 flex items-center gap-2 text-[12px] font-semibold text-text-muted">
        <AgentRoleIcon role={role} />
        <span>{label}</span>
      </div>
      <div className="prose prose-neutral dark:prose-invert max-w-none break-words text-[15px] leading-7 text-text-primary prose-p:my-2 prose-ul:my-2 prose-ol:my-2 prose-li:my-1 prose-strong:text-text-primary prose-code:rounded-md prose-code:bg-surface-muted prose-code:px-1.5 prose-code:py-0.5 prose-code:text-[13px] prose-code:font-medium prose-code:before:content-none prose-code:after:content-none prose-pre:my-3 prose-pre:overflow-x-auto prose-pre:rounded-xl prose-pre:bg-[#1f1f1d] prose-pre:text-[#f5f5ef]">
        <AgentMarkdown content={content} itemId={itemId} className="text-[15px] leading-7" />
      </div>
    </article>
  )
}

function ThinkingBlock({ content }: { content: string }) {
  const [expanded, setExpanded] = React.useState(false)

  return (
    <section className="py-1">
      <button
        type="button"
        onClick={() => setExpanded((v) => !v)}
        className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-1 py-2 text-left text-text-muted transition-colors hover:bg-surface-muted"
      >
        <BrainCircuit className="h-4 w-4 shrink-0" aria-hidden />
        {expanded ? (
          <ChevronDown className="h-3.5 w-3.5 shrink-0" aria-hidden />
        ) : (
          <ChevronRight className="h-3.5 w-3.5 shrink-0" aria-hidden />
        )}
        <span className="text-[13px] italic">Thinking…</span>
      </button>
      {expanded && (
        <div className="ml-5 mt-1 border-l border-border pl-4">
          <pre className="whitespace-pre-wrap break-words text-[13px] leading-6 text-text-secondary">
            {content}
          </pre>
        </div>
      )}
    </section>
  )
}

function parseToolInput(raw: string | undefined): Record<string, unknown> | null {
  if (!raw) return null
  try {
    return JSON.parse(raw) as Record<string, unknown>
  } catch {
    return null
  }
}

interface ToolDisplay {
  icon: typeof Wrench
  label: string
  detail: string
}

function getToolDisplay(tool: RuntimeEvent): ToolDisplay {
  const name = tool.tool_name ?? "tool"
  const input = parseToolInput(tool.tool_input)
  const nameLower = name.toLowerCase()

  if (nameLower === "bash" || nameLower === "shell" || nameLower === "execute" || nameLower === "run_command") {
    const cmd = (input?.command ?? input?.cmd ?? "") as string
    const firstLine = cmd.split("\n")[0]?.trim() ?? ""
    return { icon: SquareTerminal, label: "Bash", detail: firstLine || cmd }
  }

  if (nameLower === "read" || nameLower === "read_file" || nameLower === "readfile") {
    const path = (input?.path ?? input?.file_path ?? input?.filename ?? "") as string
    const short = path.split("/").slice(-2).join("/")
    return { icon: FileCode, label: "Read file", detail: short || path }
  }

  if (nameLower === "write" || nameLower === "write_file" || nameLower === "writefile" || nameLower === "create_file") {
    const path = (input?.path ?? input?.file_path ?? input?.filename ?? "") as string
    const short = path.split("/").slice(-2).join("/")
    return { icon: FileEdit, label: "Write file", detail: short || path }
  }

  if (nameLower === "edit" || nameLower === "str_replace" || nameLower === "str_replace_editor" || nameLower === "strreplace") {
    const path = (input?.path ?? input?.file_path ?? input?.filename ?? "") as string
    const short = path.split("/").slice(-2).join("/")
    return { icon: FileEdit, label: "Edit file", detail: short || path }
  }

  if (nameLower === "grep" || nameLower === "search" || nameLower === "ripgrep") {
    const pattern = (input?.pattern ?? input?.query ?? "") as string
    return { icon: Search, label: "Search", detail: pattern }
  }

  if (nameLower === "glob" || nameLower === "find_files") {
    const pattern = (input?.glob_pattern ?? input?.pattern ?? "") as string
    return { icon: Search, label: "Glob", detail: pattern }
  }

  const content = tool.content?.split("\n")[0]?.trim() ?? ""
  return { icon: Wrench, label: name, detail: content }
}

function ToolGroupBlock({ tools }: { tools: RuntimeEvent[] }) {
  const [expanded, setExpanded] = React.useState(false)
  const displays = React.useMemo(() => tools.map(getToolDisplay), [tools])
  const allDone = tools.every((t) => t.done)
  const summary = React.useMemo(() => {
    if (tools.length === 1) return displays[0]?.label ?? "Tool call"
    const uniqueNames = [...new Set(tools.map((t) => t.tool_name ?? "tool"))]
    return `已运行 ${tools.length} 条命令 · ${uniqueNames.join(", ")}`
  }, [displays, tools])
  const SummaryIcon = displays[0]?.icon ?? Wrench

  return (
    <section className="py-2">
      <button
        type="button"
        onClick={() => setExpanded((v) => !v)}
        className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-1 py-2 text-left transition-colors hover:bg-surface-muted"
      >
        <SummaryIcon className="h-4 w-4 shrink-0 text-text-muted" aria-hidden />
        {expanded ? (
          <ChevronDown className="h-3.5 w-3.5 shrink-0 text-text-muted" aria-hidden />
        ) : (
          <ChevronRight className="h-3.5 w-3.5 shrink-0 text-text-muted" aria-hidden />
        )}
        <span className="min-w-0 flex-1 truncate text-[13px] font-medium text-text-secondary">
          {summary}
        </span>
        {allDone ? (
          <Check className="h-3.5 w-3.5 shrink-0 text-success" aria-hidden />
        ) : (
          <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-primary" aria-hidden />
        )}
      </button>
      {expanded && (
        <div className="ml-5 mt-1 border-l border-border pl-3">
          {tools.map((tool, idx) => (
            <ToolCallItem key={tool.key ?? idx} tool={tool} display={displays[idx]} />
          ))}
        </div>
      )}
    </section>
  )
}

function ToolCallItem({ tool, display }: { tool: RuntimeEvent; display: ToolDisplay }) {
  const [showDetail, setShowDetail] = React.useState(false)
  const { icon: Icon, label, detail } = display
  const prettyInput = React.useMemo(
    () => (showDetail && tool.tool_input ? tryPretty(tool.tool_input) : null),
    [showDetail, tool.tool_input],
  )
  const prettyResult = React.useMemo(
    () => (showDetail && tool.tool_result ? tryPretty(tool.tool_result) : null),
    [showDetail, tool.tool_result],
  )

  return (
    <div className="py-1">
      <button
        type="button"
        onClick={() => setShowDetail((v) => !v)}
        className="flex w-full cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-left transition-colors hover:bg-surface-muted"
      >
        <Icon className="h-3.5 w-3.5 shrink-0 text-text-muted" aria-hidden />
        <span className="truncate text-[13px] font-medium text-text-primary">{label}</span>
        {detail && detail !== label && (
          <span className="min-w-0 flex-1 truncate text-[12px] text-text-muted">
            {detail}
          </span>
        )}
        {tool.tool_status === "error" ? (
          <AlertCircle className="h-3.5 w-3.5 shrink-0 text-destructive" aria-hidden />
        ) : tool.done ? (
          <Check className="h-3.5 w-3.5 shrink-0 text-success" aria-hidden />
        ) : (
          <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-primary" aria-hidden />
        )}
      </button>
      {showDetail && (
        <div className="mt-1 space-y-1.5 pb-1 pl-7">
          {prettyInput && (
            <CodeBlock
              title="input"
              text={prettyInput}
              collapseAt={12}
              className="border-primary/15 bg-primary-soft/60"
            />
          )}
          {prettyResult && (
            <CodeBlock
              title="output"
              text={prettyResult}
              collapseAt={12}
              error={tool.tool_status === "error"}
              className="border-border bg-surface-muted/70"
            />
          )}
        </div>
      )}
    </div>
  )
}

const NARRATIVE_CONFIG: Record<
  NarrativeKind,
  { label: string; Icon: typeof MessageSquare; tone: string }
> = {
  message_received: { label: "收到消息", Icon: MessageSquare, tone: "text-text-muted" },
  decision: { label: "决策", Icon: Wand2, tone: "text-decision" },
  instruction: { label: "用户指令", Icon: MessageSquarePlus, tone: "text-warning" },
  reply_draft: { label: "草稿", Icon: MessageSquare, tone: "text-primary" },
  execution_result: { label: "执行结果", Icon: Play, tone: "text-success" },
}

function NarrativeBlock({ event }: { event: RuntimeEvent }) {
  const kind = event.role as NarrativeKind
  if (kind === "message_received" || kind === "instruction") {
    return <UserBubble event={event} kind={kind} />
  }
  if (kind === "decision") {
    return <DecisionBlock event={event} />
  }
  return <SystemNarrative event={event} />
}

function UserBubble({ event, kind }: { event: RuntimeEvent; kind: NarrativeKind }) {
  const config = NARRATIVE_CONFIG[kind]
  return (
    <div className="flex justify-end py-5">
      <div className="max-w-[82%] sm:max-w-[68%]">
        <div className="mb-1 flex items-center justify-end gap-2 text-[11px] text-text-muted">
          {event.content && <CopyButton text={event.content} className="-my-1" />}
          {event.sender && <span>{event.sender}</span>}
          <time>{formatClock(event.at)}</time>
        </div>
        <div className="break-words rounded-[18px] bg-surface-muted px-4 py-2.5 text-[15px] leading-6 text-text-primary">
          <Markdown remarkPlugins={[remarkGfm]} components={{ pre: MarkdownCodeBlock }}>{event.content ?? config.label}</Markdown>
        </div>
      </div>
    </div>
  )
}

function DecisionBlock({ event }: { event: RuntimeEvent }) {
  return (
    <section className="my-5 pt-4">
      <div className="mb-3 flex items-center gap-2 text-[13px] font-medium text-text-muted">
        <span>已处理</span>
        {event.decisionAction && (
          <>
            <ChevronRight className="h-3.5 w-3.5" aria-hidden />
            <span>{decisionActionLabel(event.decisionAction)}</span>
          </>
        )}
        <time className="ml-1 text-[12px]">{formatClock(event.at)}</time>
      </div>
      {event.content && (
        <div className="prose prose-neutral dark:prose-invert max-w-none break-words text-[15px] leading-7 text-text-primary prose-p:my-2 prose-code:rounded-md prose-code:bg-surface-muted prose-code:px-1.5 prose-code:py-0.5 prose-code:before:content-none prose-code:after:content-none">
          <Markdown remarkPlugins={[remarkGfm]} components={{ pre: MarkdownCodeBlock }}>{event.content}</Markdown>
        </div>
      )}
    </section>
  )
}

function SystemNarrative({ event }: { event: RuntimeEvent }) {
  const config = NARRATIVE_CONFIG[event.role as NarrativeKind] ?? NARRATIVE_CONFIG.execution_result
  const { Icon } = config

  return (
    <section className="py-3">
      <div className="mb-1.5 flex items-center gap-2 text-[12px] font-semibold text-text-muted">
        <Icon className={cn("h-4 w-4", config.tone)} aria-hidden />
        <span className={config.tone}>{config.label}</span>
        {event.sender && <span className="font-normal text-text-muted">{event.sender}</span>}
        {event.decisionAction && (
          <span className="rounded-md bg-surface-muted px-1.5 py-0.5 text-[11px] font-medium text-text-muted">
            {decisionActionLabel(event.decisionAction)}
          </span>
        )}
        <time className="ml-auto text-[11px] font-normal text-text-subtle">
          {formatClock(event.at)}
        </time>
      </div>
      {event.error ? (
        <ErrorBlock error={event.error} />
      ) : event.content ? (
        <div className="prose prose-neutral dark:prose-invert max-w-none break-words text-[15px] leading-7 text-text-primary prose-p:my-2 prose-code:rounded-md prose-code:bg-surface-muted prose-code:px-1.5 prose-code:py-0.5 prose-code:before:content-none prose-code:after:content-none">
          <AgentMarkdown content={event.content} itemId={event.sourceItemId} className="text-[15px] leading-7" />
        </div>
      ) : null}
    </section>
  )
}

function ErrorBlock({ error }: { error: string }) {
  return (
    <CopyableError
      copyText={error}
      className="my-2 rounded-xl border border-destructive/20 bg-destructive-soft px-3.5 py-2.5 text-[13px] leading-6 text-destructive"
      contentClassName="flex items-start gap-2 whitespace-pre-wrap break-words"
    >
      <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden />
      <p>{error}</p>
    </CopyableError>
  )
}

function ResultBlock({ content, itemId }: { content: string; itemId?: string }) {
  if (!content.trim()) return null
  return (
    <div className="my-2 break-words rounded-xl bg-surface-muted px-3.5 py-2.5 text-[13px] leading-6 text-text-secondary">
      <AgentMarkdown content={content} itemId={itemId} className="text-[13px] leading-6" />
    </div>
  )
}

function roleLabel(role: string): string {
  if (role === "proxy") return "Proxy"
  if (role === "execution") return "Execution"
  return role || "Agent"
}

function AgentRoleIcon({ role }: { role: string }) {
  if (role === "execution") {
    return <SquareTerminal className="h-4 w-4 text-text-muted" aria-hidden />
  }
  if (role === "proxy") {
    return <Wand2 className="h-4 w-4 text-decision" aria-hidden />
  }
  return <MessageSquare className="h-4 w-4 text-text-muted" aria-hidden />
}
