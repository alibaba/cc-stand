import { useNavigate, useSearch } from "@tanstack/react-router"
import { History } from "lucide-react"
import { useStands, standLabel } from "@/api/stands"
import { useSubscriptions } from "@/api/queries"
import { ActivityList } from "@/components/stand/activity-list"

/** 动态：每一轮处理记录，可按对话、Stand 筛 */
export function ActivityPage() {
  const search = useSearch({ from: "/activity" })
  const navigate = useNavigate({ from: "/activity" })
  const { stands } = useStands()
  const { data: subscriptions } = useSubscriptions()
  const set = (patch: { subscription?: string; stand?: string }) =>
    navigate({ search: (prev) => ({ ...prev, ...patch }) })

  return (
    <div className="min-h-0 flex-1 overflow-auto p-4 md:p-6">
      <div className="mx-auto flex max-w-4xl flex-col gap-4">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="flex items-center gap-2 text-lg font-semibold text-text-primary">
            <History className="h-5 w-5" aria-hidden />动态
          </h1>
          <div className="ml-auto flex flex-wrap items-center gap-2 text-sm">
            <select
              aria-label="按对话筛选"
              className="h-8 rounded-md border border-border bg-surface px-2"
              value={search.subscription ?? ""}
              onChange={(e) => set({ subscription: e.target.value || undefined })}
            >
              <option value="">全部对话</option>
              {(subscriptions ?? []).map((s) => <option key={s.id} value={s.id}>{s.name || s.id}</option>)}
            </select>
            <select
              aria-label="按 Stand 筛选"
              className="h-8 rounded-md border border-border bg-surface px-2"
              value={search.stand ?? ""}
              onChange={(e) => set({ stand: e.target.value || undefined })}
            >
              <option value="">全部 Stand</option>
              {stands.map((s) => <option key={s.id} value={s.id}>{standLabel(s)}</option>)}
            </select>
          </div>
        </div>
        <ActivityList filter={{ subscription_id: search.subscription, stand_id: search.stand, limit: 200 }} />
      </div>
    </div>
  )
}
