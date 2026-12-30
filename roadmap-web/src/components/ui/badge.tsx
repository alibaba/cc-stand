import * as React from "react"
import { cn } from "@/lib/utils"

export function Badge({
  className,
  ...props
}: React.HTMLAttributes<HTMLSpanElement>) {
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-xs font-medium",
        className,
      )}
      {...props}
    />
  )
}

/** 数字角标（待审批数等） */
export function CountBadge({
  count,
  className,
}: {
  count: number
  className?: string
}) {
  if (count <= 0) return null
  return (
    <span
      className={cn(
        "inline-flex h-4 min-w-4 items-center justify-center rounded bg-warning px-1 font-mono text-[10px] font-semibold leading-none text-white tabular-nums",
        className,
      )}
    >
      {count > 99 ? "99+" : count}
    </span>
  )
}
