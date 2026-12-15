import * as React from "react"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import { Code2, Eye, Maximize2, Minimize2 } from "lucide-react"

import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogTitle,
} from "@/components/ui/dialog"
import { Textarea } from "@/components/ui/input"
import { cn } from "@/lib/utils"

type RuleViewMode = "source" | "preview"

export function FullscreenRuleEditor({
  value,
  onChange,
  placeholder,
  label,
  ariaLabel,
  id,
  rows = 5,
  className = "text-xs",
}: {
  value: string
  onChange: (value: string) => void
  placeholder?: string
  label: string
  ariaLabel: string
  id?: string
  rows?: number
  className?: string
}) {
  const [fullscreen, setFullscreen] = React.useState(false)
  const [viewMode, setViewMode] = React.useState<RuleViewMode>("source")

  return (
    <>
      <div className="relative">
        <Textarea
          id={id}
          aria-label={ariaLabel}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          rows={rows}
          placeholder={placeholder}
          className={className}
        />
        <button
          type="button"
          onClick={() => { setViewMode("source"); setFullscreen(true) }}
          className="absolute right-1.5 top-1.5 rounded p-1 text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary"
          title="全屏编辑"
        >
          <Maximize2 className="h-3.5 w-3.5" aria-hidden />
        </button>
      </div>
      <Dialog open={fullscreen} onOpenChange={setFullscreen}>
        <DialogContent
          showClose={false}
          className="inset-0 left-0 top-0 h-full max-h-none w-full max-w-none translate-x-0 translate-y-0 rounded-none border-0 bg-background p-0 shadow-none"
        >
          <header className="flex shrink-0 items-center justify-between border-b border-border px-4 py-2">
            <DialogTitle className="text-sm">{label}</DialogTitle>
            <div className="flex items-center gap-1">
              <div className="flex overflow-hidden rounded-md border border-border">
                <button
                  type="button"
                  onClick={() => setViewMode("source")}
                  className={cn(
                    "inline-flex items-center gap-1 px-2.5 py-1 text-xs transition-colors",
                    viewMode === "source"
                      ? "bg-primary text-white"
                      : "bg-background text-text-muted hover:bg-surface-muted",
                  )}
                >
                  <Code2 className="h-3 w-3" aria-hidden />
                  源码
                </button>
                <button
                  type="button"
                  onClick={() => setViewMode("preview")}
                  className={cn(
                    "inline-flex items-center gap-1 px-2.5 py-1 text-xs transition-colors",
                    viewMode === "preview"
                      ? "bg-primary text-white"
                      : "bg-background text-text-muted hover:bg-surface-muted",
                  )}
                >
                  <Eye className="h-3 w-3" aria-hidden />
                  预览
                </button>
              </div>
              <DialogClose
                className="ml-1 cursor-pointer rounded p-1 text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary"
                title="退出全屏 (Esc)"
                aria-label="退出全屏"
              >
                <Minimize2 className="h-4 w-4" aria-hidden />
              </DialogClose>
            </div>
          </header>
          <div className="min-h-0 flex-1">
            {viewMode === "source" ? (
              <textarea
                aria-label={ariaLabel}
                value={value}
                onChange={(e) => onChange(e.target.value)}
                placeholder={placeholder}
                className="h-full w-full resize-none bg-background px-5 py-4 font-mono text-xs leading-5 text-text-primary placeholder:text-text-subtle focus:outline-none"
                autoFocus
              />
            ) : (
              <article
                aria-label={`${label} 预览`}
                className="prose prose-neutral dark:prose-invert h-full max-w-none overflow-auto break-words px-5 py-4 text-[13px] leading-6 text-text-primary prose-headings:scroll-mt-4 prose-headings:text-text-primary prose-h1:mb-4 prose-h1:mt-0 prose-h1:text-xl prose-h2:mb-2 prose-h2:mt-6 prose-h2:border-b prose-h2:border-border prose-h2:pb-1.5 prose-h2:text-base prose-h3:text-sm prose-p:my-2 prose-ul:my-2 prose-ol:my-2 prose-li:my-1 prose-strong:text-text-primary prose-code:rounded prose-code:bg-surface-muted prose-code:px-1 prose-code:py-0.5 prose-code:text-[11px] prose-code:before:content-none prose-code:after:content-none prose-pre:max-w-full prose-pre:overflow-x-auto prose-pre:rounded-lg prose-pre:bg-[#1f1f1d] prose-pre:text-[#f5f5ef] [&_pre_code]:block [&_pre_code]:whitespace-pre-wrap [&_pre_code]:break-words [&_pre_code]:rounded-none [&_pre_code]:bg-transparent [&_pre_code]:p-0 [&_pre_code]:text-inherit"
              >
                {value.trim() ? (
                  <Markdown remarkPlugins={[remarkGfm]}>{value}</Markdown>
                ) : (
                  <p className="text-text-muted">暂无内容</p>
                )}
              </article>
            )}
          </div>
        </DialogContent>
      </Dialog>
    </>
  )
}
