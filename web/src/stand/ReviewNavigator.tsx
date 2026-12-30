import { useMemo } from "react"
import { LocateFixed } from "lucide-react"
import { cn } from "@/lib/utils"
import { useAppStore } from "@/stores/app-store"
import type { InboxItem } from "@/types/api"
import { reviewColors } from "./ReviewBadge"
import { needsReview, reviewState, stateLabel } from "./review"

const order = ["draft", "unknown", "failed"] as const

export function ReviewNavigator({ items, onRepeat }: { items: InboxItem[]; onRepeat: (id: string) => void }) {
  const focused = useAppStore(state => state.focusedInboxId)
  const focus = useAppStore(state => state.setFocusedInboxId)
  const groups = useMemo(() => {
    const attention = items.filter(needsReview)
    return order.map(state => ({ state, rows: attention.filter(item => reviewState(item) === state) }))
      .filter(group => group.rows.length)
  }, [items])
  if (!groups.length) return null
  return (
    <div role="group" aria-label="定位待处理消息" className="mx-auto flex w-full max-w-conversation-input shrink-0 flex-wrap items-center gap-1.5 px-4 pt-1 text-xs sm:px-6">
      <span className="mr-1 inline-flex items-center gap-1 text-text-muted"><LocateFixed className="size-3.5" aria-hidden />定位消息</span>
      {groups.map(({ state, rows }) => {
        const index = rows.findIndex(item => item.id === focused)
        const next = rows[(index + 1) % rows.length]
        const label = stateLabel(state)
        return <button key={state} type="button" title={"定位下一条" + label} aria-label={label + " " + rows.length + " 条，点击定位"}
          className={cn("cursor-pointer rounded-md px-2 py-1 text-xs font-medium tabular-nums hover:underline", reviewColors[state])}
          onClick={() => next.id === focused ? onRepeat(next.id) : focus(next.id)}>
          {label} {index >= 0 && rows.length > 1 ? (index + 1) + "/" : ""}{rows.length}
        </button>
      })}
    </div>
  )
}
