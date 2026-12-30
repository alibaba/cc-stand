import * as React from "react"
import { Check, Copy } from "lucide-react"
import { copyToClipboard } from "@/lib/clipboard"
import { cn } from "@/lib/utils"
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"

const RESET_DELAY_MS = 1800

export function ErrorCopyButton({
  copyText,
  className,
}: {
  copyText: string
  className?: string
}) {
  const [status, setStatus] = React.useState<"idle" | "copied" | "failed">("idle")
  const resetTimer = React.useRef<ReturnType<typeof setTimeout>>()

  React.useEffect(() => () => clearTimeout(resetTimer.current), [])

  const copy = async () => {
    const result = await copyToClipboard(copyText, { showToast: false })
    setStatus(result.ok ? "copied" : "failed")
    clearTimeout(resetTimer.current)
    resetTimer.current = setTimeout(() => setStatus("idle"), RESET_DELAY_MS)
  }

  const feedback = status === "copied" ? "已复制" : status === "failed" ? "复制失败，请手动复制" : "复制完整错误"

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <button
          type="button"
          aria-label="复制完整错误"
          onClick={() => void copy()}
          className={cn(
            "inline-flex h-7 w-7 shrink-0 cursor-pointer items-center justify-center rounded-md text-current/70 transition-colors hover:bg-background/70 hover:text-current focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
            className,
          )}
        >
          {status === "copied" ? (
            <Check className="h-3.5 w-3.5 text-success" aria-hidden />
          ) : (
            <Copy className="h-3.5 w-3.5" aria-hidden />
          )}
          <span className="sr-only" aria-live="polite">{feedback}</span>
        </button>
      </TooltipTrigger>
      <TooltipContent>{feedback}</TooltipContent>
    </Tooltip>
  )
}

export function CopyableError({
  copyText,
  children,
  className,
  contentClassName,
  buttonClassName,
}: {
  copyText: string
  children?: React.ReactNode
  className?: string
  contentClassName?: string
  buttonClassName?: string
}) {
  return (
    <div role="alert" className={cn("relative min-w-0 max-w-full pr-10", className)}>
      <div
        data-copyable-error-content=""
        className={cn(
          "min-w-0 max-w-full [overflow-wrap:anywhere]! [&_*]:min-w-0 [&_*]:[overflow-wrap:anywhere]!",
          contentClassName,
        )}
      >
        {children ?? copyText}
      </div>
      <ErrorCopyButton
        copyText={copyText}
        className={cn("absolute right-1.5 top-1.5", buttonClassName)}
      />
    </div>
  )
}
