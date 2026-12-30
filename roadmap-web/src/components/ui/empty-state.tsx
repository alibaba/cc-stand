import type { LucideIcon } from "lucide-react"
import { cn } from "@/lib/utils"
import { ErrorCopyButton } from "@/components/ui/copyable-error"

export function EmptyState({
  icon: Icon,
  title,
  description,
  action,
  className,
  copyText,
}: {
  icon: LucideIcon
  title: string
  description?: string
  action?: React.ReactNode
  className?: string
  copyText?: string
}) {
  return (
    <div
      className={cn(
        "relative flex flex-col items-center justify-center gap-2 p-8 text-center",
        className,
      )}
    >
      {copyText && <ErrorCopyButton copyText={copyText} className="absolute right-2 top-2" />}
      <Icon className="h-8 w-8 text-text-subtle" aria-hidden />
      <p className="text-sm font-medium text-text-secondary">{title}</p>
      {description && (
        <p className="max-w-xs text-xs text-text-muted">{description}</p>
      )}
      {action}
    </div>
  )
}
