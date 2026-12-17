import { Link } from "@tanstack/react-router"
import { useActivity, useStands, standLabel, type ActivityFilter } from "@/api/stands"
import { useSubscriptions } from "@/api/queries"
import { statusLabel, statusTone } from "@/lib/labels"
import { cn } from "@/lib/utils"
import type { InboxStatus } from "@/types/api"

const time = (value: string) =>
  new Intl.DateTimeFormat("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" }).format(new Date(value))

/** 处理记录生成的动态：哪个对话、交给了哪个 Stand（经哪条 CC）、结果如何 */
export function ActivityList({ filter, emptyHint = "还没有动态" }: { filter: ActivityFilter; emptyHint?: string }) {
  const { entries, isLoading, error } = useActivity(filter)
  const { stands } = useStands()
  const { data: subscriptions } = useSubscriptions()
  const subName = (id: string) => subscriptions?.find((s) => s.id === id)?.name ?? id

  if (isLoading) return <div className="text-sm text-text-muted">读取中…</div>
  if (error) return <div className="text-sm text-destructive">读取失败：{error instanceof Error ? error.message : String(error)}</div>
  if (entries.length === 0) return <div className="text-sm text-text-muted">{emptyHint}</div>

  return (
    <ul className="divide-y divide-border rounded-md border border-border bg-surface">
      {entries.map((entry) => {
        const tone = statusTone(entry.status as InboxStatus)
        const stand = entry.stand_id ? stands.find((s) => s.id === entry.stand_id) : undefined
        return (
          <li key={entry.id} className="flex items-start gap-3 px-3 py-2 text-sm">
            <span className="w-24 shrink-0 tabular-nums text-xs text-text-muted">{time(entry.at)}</span>
            <div className="min-w-0 flex-1">
              <div className="truncate text-text-primary" title={entry.title}>{entry.title || "（无内容）"}</div>
              <div className="mt-0.5 flex flex-wrap items-center gap-x-2 text-xs text-text-muted">
                <Link to="/subscriptions/$subscriptionId" params={{ subscriptionId: entry.subscription_id }} className="hover:text-text-primary hover:underline">
                  {subName(entry.subscription_id)}
                </Link>
                {entry.stand_id ? (
                  <Link to="/stands/$standId" params={{ standId: entry.stand_id }} className="hover:text-text-primary hover:underline">
                    交给 {stand ? standLabel(stand) : entry.stand_id}
                  </Link>
                ) : (
                  <span>原来的处理方式</span>
                )}
              </div>
            </div>
            <span className={cn("shrink-0 rounded px-1.5 py-0.5 text-xs", tone.bg, tone.text)}>
              {statusLabel(entry.status as InboxStatus) ?? entry.status}
            </span>
          </li>
        )
      })}
    </ul>
  )
}
