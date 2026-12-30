import { CheckCheck, CircleAlert, CircleCheck, Clock3, FilePenLine, MinusCircle, ShieldQuestion } from "lucide-react"
import { cn } from "@/lib/utils"
import type { InboxRow } from "@/types/api"
import { stateLabel, type ReviewState } from "./review"

// 颜色和图标始终配文字，浅色和深色模式分别调节对比度。
export const reviewColors = {
  draft: "bg-amber-100/80 text-amber-900 dark:bg-amber-400/15 dark:text-amber-200",
  unknown: "bg-violet-100 text-violet-800 dark:bg-violet-400/15 dark:text-violet-200",
  failed: "bg-rose-100/90 text-rose-800 dark:bg-rose-400/15 dark:text-rose-200",
  active: "bg-sky-100 text-sky-800 dark:bg-sky-400/15 dark:text-sky-200",
  sent: "bg-emerald-100/80 text-emerald-800 dark:bg-emerald-400/15 dark:text-emerald-200",
  done: "bg-surface-muted text-text-secondary",
}
const icons = { draft: FilePenLine, unknown: ShieldQuestion, failed: CircleAlert, active: Clock3, sent: CheckCheck, done: CircleCheck }

export function ReviewBadge({ state, item, label }: { state: ReviewState; item?: InboxRow; label?: string }) {
  const tone = state === "done" && item?.status === "sent" ? "sent" : state
  const Icon = item?.status === "ignored" && state === "done" ? MinusCircle : icons[tone]
  return (
    <span className={cn("inline-flex shrink-0 items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] font-medium leading-4", reviewColors[tone])}>
      <Icon className="size-3" aria-hidden />{label ?? stateLabel(state, item)}
    </span>
  )
}
