import * as React from "react"
import { Check, ChevronDown, ChevronRight, Copy } from "lucide-react"
import { cn } from "@/lib/utils"
import { copyToClipboard } from "@/lib/clipboard"
import { ErrorCopyButton } from "@/components/ui/copyable-error"

interface CodeBlockProps {
  title?: string
  text: string
  /** 超过该行数默认折叠 */
  collapseAt?: number
  className?: string
  error?: boolean
}

/** 等宽代码块：tool input/output、raw JSON。支持复制；大文本默认折叠。 */
export function CodeBlock({
  title,
  text,
  collapseAt = 20,
  className,
  error = false,
}: CodeBlockProps) {
  const lines = React.useMemo(() => text.split("\n"), [text])
  const collapsible = lines.length > collapseAt
  const [expanded, setExpanded] = React.useState(!collapsible)
  const [copied, setCopied] = React.useState(false)

  const copy = async () => {
    // copyToClipboard 内部已经带 fallback + toast,无需重复处理错误。
    // 只根据结果控制"Copy → Check"图标切换。
    const result = await copyToClipboard(text)
    if (result.ok) {
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    }
  }

  const shown = expanded ? text : lines.slice(0, collapseAt).join("\n")

  return (
    <div
      className={cn(
        "overflow-hidden rounded-lg border border-border bg-surface-muted",
        className,
      )}
    >
      <div className="flex h-7 items-center justify-between border-b border-border bg-surface px-2">
        <span className="font-mono text-[11px] text-text-muted">
          {title ?? "text"}
        </span>
        {error ? (
          <ErrorCopyButton copyText={text} className="h-6 w-6" />
        ) : (
          <button
            type="button"
            onClick={copy}
            aria-label="复制内容"
            className="cursor-pointer rounded p-1 text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary"
          >
            {copied ? (
              <Check className="h-3 w-3 text-success" />
            ) : (
              <Copy className="h-3 w-3" />
            )}
          </button>
        )}
      </div>
      <pre className="max-w-full whitespace-pre-wrap break-words p-2.5 font-mono text-xs leading-relaxed text-text-secondary">
        {shown}
        {!expanded && "\n…"}
      </pre>
      {collapsible && (
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          className="flex w-full cursor-pointer items-center gap-1 border-t border-border bg-surface px-2 py-1 text-xs text-text-muted transition-colors hover:text-text-primary"
        >
          {expanded ? (
            <ChevronDown className="h-3 w-3" />
          ) : (
            <ChevronRight className="h-3 w-3" />
          )}
          {expanded ? "收起" : `展开全部 ${lines.length} 行`}
        </button>
      )}
    </div>
  )
}
