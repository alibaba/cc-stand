import * as React from "react"
import { Check, Copy, MousePointerClick } from "lucide-react"
import type { RuntimeEvent, NarrativeKind } from "@/lib/sessions"
import { formatFullTime } from "@/lib/time"
import { decisionActionLabel } from "@/lib/labels"
import { copyToClipboard } from "@/lib/clipboard"
import { CodeBlock } from "@/components/ui/code-block"
import { CopyableError } from "@/components/ui/copyable-error"
import { EmptyState } from "@/components/ui/empty-state"
import JsonViewer from "@/components/runtime/json-viewer"

function tryPretty(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2)
  } catch {
    return text
  }
}

/** 叙事事件角色标签 */
const NARRATIVE_LABELS: Record<NarrativeKind, string> = {
  message_received: "消息",
  decision: "决策",
  instruction: "引导",
  reply_draft: "草稿",
  execution_result: "结果",
}

/** Event Inspector：选中事件的完整详情（tool input/output、叙事事件上下文、错误信息） */
export function EventInspector({ event }: { event: RuntimeEvent | null }) {
  const [copied, setCopied] = React.useState(false)

  const rawJson = React.useMemo(() => {
    if (!event) return ""
    // 移除内部 key，保留其他所有字段
    const { key: _omit, ...rest } = event
    return JSON.stringify(rest, null, 2)
  }, [event])

  const prettyToolInput = React.useMemo(
    () => (event?.tool_input ? tryPretty(event.tool_input) : null),
    [event?.tool_input],
  )

  const prettyToolResult = React.useMemo(
    () => (event?.tool_result ? tryPretty(event.tool_result) : null),
    [event?.tool_result],
  )

  if (!event) {
    return (
      <aside
        className="hidden w-[420px] shrink-0 flex-col border-l border-border bg-surface xl:flex"
        aria-label="事件详情"
      >
        <EmptyState
          icon={MousePointerClick}
          title="选择一条事件"
          description="点击事件流中的任意事件，查看完整详情和 JSON。"
          className="flex-1"
        />
      </aside>
    )
  }

  const isNarrative = event.kind === "narrative"

  const copyRaw = async () => {
    // copyToClipboard 已带 fallback + toast,只需切换按钮 icon 状态。
    const result = await copyToClipboard(rawJson)
    if (result.ok) {
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    }
  }

  // 标题行：叙事事件用中文标签，代理事件用 role
  const headerRole = isNarrative
    ? (NARRATIVE_LABELS[event.role as NarrativeKind] ?? event.role)
    : event.role === "proxy" ? "决策过程" : event.role

  return (
    <aside
      className="hidden w-[420px] shrink-0 flex-col overflow-y-auto border-l border-border bg-surface xl:flex"
      aria-label="事件详情"
    >
      <div className="flex items-center justify-between border-b border-border px-4 py-2.5">
        <div className="min-w-0">
          <h2 className="text-xs font-semibold uppercase tracking-wide text-text-subtle">
            Event Inspector
          </h2>
          <p className="truncate font-mono text-[11px] text-text-muted">
            {headerRole}
            {isNarrative && event.decisionAction
              ? ` · ${decisionActionLabel(event.decisionAction)}`
              : ""}
            {" · "}
            {event.type}
            {" · "}
            {formatFullTime(event.at)}
          </p>
        </div>
        <button
          type="button"
          onClick={copyRaw}
          aria-label="复制 raw JSON"
          title="复制 raw JSON"
          className="cursor-pointer rounded p-1.5 text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary"
        >
          {copied ? (
            <Check className="h-3.5 w-3.5 text-success" />
          ) : (
            <Copy className="h-3.5 w-3.5" />
          )}
        </button>
      </div>

      <div className="space-y-3 p-4">
        {/* 发送者（消息事件） */}
        {event.sender && (
          <div className="rounded-md border border-border bg-surface-muted/60 px-3 py-2 font-mono text-xs text-text-secondary">
            <span className="text-text-muted">发送者：</span>
            {event.sender}
          </div>
        )}

        {/* 错误 */}
        {event.error && (
          <CopyableError
            copyText={event.error}
            className="rounded-md border border-destructive/40 bg-destructive-soft px-3 py-2 font-mono text-xs text-destructive"
          >
            {event.error}
          </CopyableError>
        )}

        {/* 叙事事件内容 */}
        {isNarrative && event.content && (
          <CodeBlock
            title={NARRATIVE_LABELS[event.role as NarrativeKind] ?? "内容"}
            text={event.content}
            collapseAt={24}
          />
        )}

        {/* 代理事件：tool input / output / content */}
        {!isNarrative && prettyToolInput && (
          <CodeBlock
            title={`tool input · ${event.tool_name ?? ""}`}
            text={prettyToolInput}
            collapseAt={16}
          />
        )}

        {!isNarrative && prettyToolResult && (
          <CodeBlock
            title="tool output"
            text={prettyToolResult}
            collapseAt={16}
          />
        )}

        {!isNarrative && event.content && (
          <CodeBlock title="content" text={event.content} collapseAt={16} />
        )}

        {/* Raw JSON */}
        <div className="overflow-hidden rounded-lg border border-border">
          <div className="flex h-7 items-center border-b border-border bg-surface px-2">
            <span className="font-mono text-[11px] text-text-muted">
              raw JSON
            </span>
          </div>
          <JsonViewer value={rawJson} />
        </div>
      </div>
    </aside>
  )
}
