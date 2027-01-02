import type { ReactNode } from "react"
import { CopyButton } from "@/components/ui/copy-button"
import { formatTime } from "@/lib/time"

export function AgentInputBar({ sender, kind, at, content, action, footer, children }: {
  sender: string
  kind: "交给 Stand" | "内部消息"
  at?: string | number
  content: string
  action?: ReactNode
  footer?: ReactNode
  children?: ReactNode
}) {
  return (
    <article className="flex w-full min-w-0 flex-col items-start py-1" aria-label={kind === "内部消息" ? "对话内部消息" : "交给 Stand 的消息"}>
      <header className="mb-1 flex w-full flex-wrap items-center gap-x-2 gap-y-1 px-1 text-[11px] text-text-subtle">
        <span className="w-4 shrink-0 border-t border-warning/40" aria-hidden />
        <span className="min-w-0 break-words font-medium text-text-muted">{sender}</span>
        <span className="text-warning">{kind}</span>
        <time>{formatTime(at)}</time>
        <span className="min-w-4 flex-1 border-t border-warning/40" aria-hidden />
        <CopyButton text={content} className="-my-1" />
        {action}
      </header>
      <div className="w-full border-b border-warning/30 bg-warning/5 px-4 py-3 text-sm leading-relaxed text-text-primary">
        {content && <p className="whitespace-pre-wrap break-words">{content}</p>}
        {children}
      </div>
      {footer}
    </article>
  )
}
