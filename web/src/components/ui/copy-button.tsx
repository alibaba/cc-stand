import { useEffect, useState } from "react"
import { Check, Copy } from "lucide-react"
import { copyToClipboard } from "@/lib/clipboard"
import { cn } from "@/lib/utils"
import { Button } from "./button"

export function CopyButton({
  text,
  label = "复制消息",
  showLabel = false,
  className,
}: {
  text: string
  label?: string
  showLabel?: boolean
  className?: string
}) {
  const [copiedText, setCopiedText] = useState<string>()
  useEffect(() => {
    if (!copiedText) return
    const timer = setTimeout(() => setCopiedText(undefined), 1500)
    return () => clearTimeout(timer)
  }, [copiedText])

  if (!text.trim()) return null
  const copied = copiedText === text
  const Icon = copied ? Check : Copy
  return (
    <Button
      variant="ghost"
      size="icon"
      title={label}
      aria-label={label}
      className={cn(
        "h-6 w-6 shrink-0 text-text-muted",
        showLabel && "w-auto gap-1 px-1.5 text-[11px]",
        className,
      )}
      onClick={async (event) => {
        event.stopPropagation()
        const result = await copyToClipboard(text)
        setCopiedText(result.ok ? text : undefined)
      }}
    >
      <Icon className={cn("h-3.5 w-3.5", copied && "text-success")} aria-hidden />
      {showLabel && label}
    </Button>
  )
}
