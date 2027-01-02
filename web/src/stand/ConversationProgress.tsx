import { useEffect, useState } from "react"
import { Clock3, LoaderCircle } from "lucide-react"
import { useCCList, type RouteDecision } from "@/api/stands"
import { useStands } from "./api"
import { pageFrame } from "./layout"

// 固定在输入框上方，即使消息还没刷新到时间线也能看到判断过程。
export function ConversationProgress({ subscriptionId }: { subscriptionId: string }) {
  const { data, rules } = useCCList({ source_ref: subscriptionId }, { enabled: !!subscriptionId, watchProgress: true })
  const stands = useStands()
  const nameOf = (id: string) => stands.find(s => s.id === id)?.name || "Stand"
  const running = rules.filter(rule => data?.routing?.[rule.id]?.some(route => route.status === "routing"))
  const pending = rules.filter(rule => data?.pending_cc_ids?.includes(rule.id))
  if (!running.length && !data?.pending_trigger && !pending.length) return null
  return (
    <div role="status" aria-label="Stand 处理进度" className={`${pageFrame} max-h-28 shrink-0 space-y-1 overflow-y-auto py-1.5 text-xs`}>
      {running.map(rule => (
        <div key={`match-${rule.id}`} className="flex items-center gap-1.5 text-primary">
          <LoaderCircle className="size-3.5 shrink-0 motion-safe:animate-spin" aria-hidden />
          <span className="truncate">{nameOf(rule.stand_id)}</span>
          <span className="shrink-0 font-medium">语义匹配中</span>
          <RouteElapsed routes={data?.routing?.[rule.id]} />
        </div>
      ))}
      {pending.map(rule => (
        <div key={rule.id} className="flex items-center gap-1.5 text-text-secondary">
          <Clock3 className="size-3.5 shrink-0" aria-hidden />
          <span className="truncate">{nameOf(rule.stand_id)}</span>
          <AggregationProgress until={data?.aggregate_until_ms?.[rule.id]} />
        </div>
      ))}
      {data?.pending_trigger && !pending.some(rule => rule.takeover) && (
        <div className="flex items-center gap-1.5 text-text-secondary">
          <Clock3 className="size-3.5 shrink-0" aria-hidden />
          对话 Stand 已触发，等待处理
        </div>
      )}
    </div>
  )
}

// 只显示服务端实际的聚合窗口。窗口结束后仍可能等待当前轮次或表情操作。
export function AggregationProgress({ until }: { until?: number }) {
  const [, tick] = useState(0)
  const remaining = (until ?? 0) - Date.now()
  const seconds = Math.ceil(remaining / 1000)
  useEffect(() => {
    if (!until || seconds <= 0) return
    const delay = until - Date.now() - (seconds - 1) * 1000
    const timer = window.setTimeout(() => tick(n => n + 1), Math.max(1, delay))
    return () => window.clearTimeout(timer)
  }, [until, seconds])
  return <span className="shrink-0 tabular-nums">
    {seconds > 0 ? `消息聚合中 · 剩余 ${seconds} 秒` : "已触发，等待处理"}
  </span>
}

export function RouteElapsed({ routes = [] }: { routes?: RouteDecision[] }) {
  const active = routes.filter(route => route.status === "routing")
  const started = Math.min(...active.map(route => route.at))
  const retrying = active.some(route => route.stage === "retry_wait" || !!route.retry_count)
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(id)
  }, [])
  return <span className="shrink-0 tabular-nums text-text-muted">
    {retrying && "正在重试 1/1 · "}已用 {Math.max(0, Math.floor((now - started) / 1000))} 秒
  </span>
}
