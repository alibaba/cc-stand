import * as React from "react"
import { ChevronDown, ChevronRight } from "lucide-react"
import type { Components } from "react-markdown"
import { cn } from "@/lib/utils"
import { CopyButton } from "@/components/ui/copy-button"
import { ErrorCopyButton } from "@/components/ui/copyable-error"

/** 只替换 Markdown 的 pre，行内 code 保持原样。 */
export const MarkdownCodeBlock: Components["pre"] = ({ children }) => {
  if (
    !React.isValidElement<React.ComponentProps<"code">>(children) ||
    children.type !== "code" ||
    typeof children.props.children !== "string"
  ) {
    return <pre>{children}</pre>
  }
  // mdast 转成 HTML 时会在代码末尾补一个换行，保留原文中的其余空白。
  const text = children.props.children.replace(/\n$/, "")
  const language = children.props.className?.replace(/^language-/, "")
  return (
    <div className="not-prose my-3 min-w-0 max-w-full overflow-hidden rounded-md bg-surface-muted">
      <div className="flex h-8 items-center justify-between gap-2 border-b border-border-strong/50 pl-3 pr-1.5">
        <span className="truncate font-mono text-[11px] text-text-muted">{language || "text"}</span>
        <CopyButton text={text} label="复制代码块" showLabel className="hover:bg-background/70" />
      </div>
      <pre className="overflow-x-auto px-3 py-2.5 font-mono text-[0.875em] leading-relaxed text-text-primary">{children}</pre>
    </div>
  )
}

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
          <CopyButton text={text} label="复制内容" />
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
