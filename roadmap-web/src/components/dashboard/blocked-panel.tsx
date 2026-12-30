import * as React from "react"
import { useNavigate } from "@tanstack/react-router"
import { CheckCheck, Inbox as InboxIcon, RotateCcw } from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import {
  useBatchDismissItems,
  useBatchRetryActionPlans,
  useBlockedInbox,
} from "@/api/queries"
import type { BatchActionResult, BlockedInboxEntry } from "@/types/api"
import { statusLabel } from "@/lib/labels"
import { Button } from "@/components/ui/button"
import { Badge } from "@/components/ui/badge"
import { EmptyState } from "@/components/ui/empty-state"
import { useAppStore } from "@/stores/app-store"
import { cn } from "@/lib/utils"

const DELIVERY_STATE_LABEL: Record<BlockedInboxEntry["delivery_state"], string> = {
  failed: "明确失败",
  uncertain: "结果待核对",
  sending: "发送中卡住",
}

const SUGGESTED_ACTION_LABEL: Record<BlockedInboxEntry["suggested_action"], string> = {
  retry: "可批量重试",
  reconcile: "先核对远端结果",
  restart: "建议重启后核对",
}

function formatAge(seconds: number): string {
  if (seconds < 60) return "不到 1 分钟"
  const min = Math.floor(seconds / 60)
  if (min < 60) return `${min} 分钟`
  const hr = Math.floor(min / 60)
  if (hr < 24) return `${hr} 小时`
  return `${Math.floor(hr / 24)} 天`
}

function deliveryStateClass(state: BlockedInboxEntry["delivery_state"]): string {
  switch (state) {
    case "failed":
      return "bg-destructive-soft text-destructive"
    case "uncertain":
      return "bg-warning-soft text-warning"
    default:
      return "bg-surface-muted text-text-secondary"
  }
}

function summarizeRejections(results: BatchActionResult[]): string {
  const rejected = results.filter((r) => !r.ok)
  if (rejected.length === 0) return ""
  const reasons = rejected.slice(0, 3).map((r) => `${r.id}: ${r.reason ?? "未知原因"}`)
  const more = rejected.length > 3 ? `（另有 ${rejected.length - 3} 条）` : ""
  return `${reasons.join("；")}${more}`
}

/** 「阻塞」筛选视图：跨订阅阻塞条目列表 + 多选 + 批量重试/忽略。 */
export function BlockedPanel() {
  const navigate = useNavigate()
  const setFocusedInboxId = useAppStore((s) => s.setFocusedInboxId)
  const blocked = useBlockedInbox()
  const batchRetry = useBatchRetryActionPlans()
  const batchDismiss = useBatchDismissItems()
  const [selected, setSelected] = React.useState<ReadonlySet<string>>(new Set())

  const entries = blocked.data ?? []
  const selectedIDs = entries.filter((e) => selected.has(e.id)).map((e) => e.id)
  const allSelected = entries.length > 0 && selectedIDs.length === entries.length
  const busy = batchRetry.isPending || batchDismiss.isPending

  // 条目被恢复后清掉已失效的选中项。
  React.useEffect(() => {
    setSelected((prev) => {
      const valid = new Set(entries.map((e) => e.id))
      const next = new Set([...prev].filter((id) => valid.has(id)))
      return next.size === prev.size ? prev : next
    })
  }, [entries])

  const toggle = (id: string) => {
    setSelected((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  const toggleAll = () => {
    setSelected(allSelected ? new Set() : new Set(entries.map((e) => e.id)))
  }

  const openItem = (entry: BlockedInboxEntry) => {
    setFocusedInboxId(entry.id)
    navigate({
      to: "/subscriptions/$subscriptionId",
      params: { subscriptionId: entry.subscription_id },
    })
  }

  const runBatchRetry = () => {
    batchRetry.mutate(selectedIDs, {
      onSuccess: (data) => {
        const rejected = data.results.filter((r) => !r.ok).length
        if (rejected === 0) {
          toast.success(`已重试 ${data.retried} 条`)
        } else {
          toast.warning(`重试 ${data.retried} 条，${rejected} 条被拒绝（unknown/sending 需先核对）`)
          const detail = summarizeRejections(data.results)
          if (detail) errorToast(detail)
        }
        setSelected((prev) => {
          const next = new Set(prev)
          for (const r of data.results) if (r.ok) next.delete(r.id)
          return next
        })
      },
      onError: (e) => errorToast(`批量重试失败：${e.message}`),
    })
  }

  const runBatchDismiss = () => {
    batchDismiss.mutate(selectedIDs, {
      onSuccess: (data) => {
        const rejected = data.results.filter((r) => !r.ok).length
        if (rejected === 0) {
          toast.success(`已忽略 ${data.dismissed} 条`)
        } else {
          toast.warning(`忽略 ${data.dismissed} 条，${rejected} 条被拒绝`)
          const detail = summarizeRejections(data.results)
          if (detail) errorToast(detail)
        }
        setSelected((prev) => {
          const next = new Set(prev)
          for (const r of data.results) if (r.ok) next.delete(r.id)
          return next
        })
      },
      onError: (e) => errorToast(`批量忽略失败：${e.message}`),
    })
  }

  if (blocked.isLoading) {
    return <p className="p-4 text-xs text-text-subtle">加载中…</p>
  }

  if (entries.length === 0) {
    return (
      <div className="flex flex-1 items-center justify-center">
        <EmptyState
          icon={InboxIcon}
          title="当前没有阻塞条目"
          description="failed / unknown / sending 会阻塞所属订阅的 Round 推进，恢复后这里会自动清空。"
        />
      </div>
    )
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-center gap-2 pb-2">
        <p className="text-xs text-text-subtle">
          只有明确失败的条目可批量重试；结果待核对 / 发送中卡住需先在单条视图核对或重启 daemon。
        </p>
        <div className="ml-auto flex items-center gap-2">
          <Button
            size="sm"
            variant="secondary"
            disabled={selectedIDs.length === 0 || busy}
            loading={batchRetry.isPending}
            onClick={runBatchRetry}
          >
            <RotateCcw className="h-3.5 w-3.5" aria-hidden />
            批量重试{selectedIDs.length > 0 ? `（${selectedIDs.length}）` : ""}
          </Button>
          <Button
            size="sm"
            variant="destructive"
            disabled={selectedIDs.length === 0 || busy}
            loading={batchDismiss.isPending}
            onClick={runBatchDismiss}
          >
            <CheckCheck className="h-3.5 w-3.5" aria-hidden />
            批量忽略{selectedIDs.length > 0 ? `（${selectedIDs.length}）` : ""}
          </Button>
        </div>
      </div>

      <div className="min-h-0 flex-1 overflow-auto rounded-lg border border-border bg-surface">
        <table className="w-full border-collapse text-xs">
          <thead className="sticky top-0 bg-surface-muted text-text-subtle">
            <tr>
              <th className="w-8 px-3 py-2">
                <input
                  type="checkbox"
                  aria-label="全选阻塞条目"
                  checked={allSelected}
                  onChange={toggleAll}
                  className="h-3.5 w-3.5 accent-primary"
                />
              </th>
              <th className="px-2 py-2 text-left font-medium">订阅</th>
              <th className="px-2 py-2 text-left font-medium">投递状态</th>
              <th className="px-2 py-2 text-left font-medium">错误</th>
              <th className="px-2 py-2 text-left font-medium">账龄</th>
              <th className="px-2 py-2 text-left font-medium">建议操作</th>
            </tr>
          </thead>
          <tbody>
            {entries.map((entry) => (
              <tr
                key={entry.id}
                className={cn(
                  "border-b border-border hover:bg-surface-muted",
                  selected.has(entry.id) && "bg-primary-soft/50",
                )}
              >
                <td className="px-3 py-2 align-top">
                  <input
                    type="checkbox"
                    aria-label={`选择 ${entry.subscription} 的条目`}
                    checked={selected.has(entry.id)}
                    onChange={() => toggle(entry.id)}
                    className="h-3.5 w-3.5 accent-primary"
                  />
                </td>
                <td className="px-2 py-2 align-top">
                  <button
                    type="button"
                    onClick={() => openItem(entry)}
                    className="cursor-pointer text-left font-medium text-primary hover:underline"
                  >
                    {entry.subscription || entry.subscription_id}
                  </button>
                </td>
                <td className="px-2 py-2 align-top">
                  <span className="flex flex-wrap items-center gap-1">
                    <Badge className={deliveryStateClass(entry.delivery_state)}>
                      {DELIVERY_STATE_LABEL[entry.delivery_state]}
                    </Badge>
                    <span className="text-text-subtle">{statusLabel(entry.status)}</span>
                  </span>
                </td>
                <td className="max-w-[28rem] px-2 py-2 align-top">
                  <span className="line-clamp-2 break-all text-text-secondary">
                    {entry.error || "—"}
                  </span>
                </td>
                <td className="whitespace-nowrap px-2 py-2 align-top text-text-secondary">
                  {formatAge(entry.age_seconds)}
                </td>
                <td className="whitespace-nowrap px-2 py-2 align-top text-text-secondary">
                  {SUGGESTED_ACTION_LABEL[entry.suggested_action]}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}
