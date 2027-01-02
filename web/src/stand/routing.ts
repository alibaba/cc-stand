import type { RouteDecision } from "@/api/stands"
import { formatClock } from "@/lib/time"
import type { ActivityEntry } from "./activity"
import type { ConversationTrigger } from "./stands"

const routeErrors: Partial<Record<string, string>> = {
  timeout: "匹配超时", unavailable: "匹配模型未配置", network: "网络连接失败", rate_limit: "模型服务限流",
  service: "模型服务暂不可用", invalid_output: "模型响应格式异常", bad_request: "模型请求参数错误",
  auth: "模型鉴权失败", rejected: "匹配结果被拒绝", cancelled: "匹配已取消", error: "匹配失败",
  queue_full: "匹配队列已满", stale: "匹配已失效", delivery: "交付失败",
  platform_missing: "消息平台信息缺失，已补齐", input_unavailable: "暂时无法读取匹配消息",
  input_changed: "匹配消息或来源已变更",
}

const routeStages: Record<string, string> = {
  ready: "待交付", aggregating: "聚合中", opened: "已创建轮次", resumed: "已续接当前轮次",
}

function routeDetail(route: RouteDecision) {
  const elapsed = route.elapsed_ms < 1000 ? `${route.elapsed_ms} 毫秒` : `${(route.elapsed_ms / 1000).toFixed(1)} 秒`
  return [routeStages[route.stage ?? ""], elapsed, route.retry_count ? `已重试 ${route.retry_count} 次` : ""].filter(Boolean).join(" · ")
}

// 匹配结果独立于后续轮次，即使 Stand 决定无需回复也保留命中记录。
export function routeEntry(rule: ConversationTrigger, route: RouteDecision, subscriptionId: string, fetchedAt: number): ActivityEntry {
  const inactive = route.error_kind === "stale" || route.error_kind === "cancelled" || route.error_kind === "input_changed"
  const failed = !inactive && (route.stage === "failed" || route.status === "error" || route.status === "timeout" || route.status === "unavailable")
  const status = failed ? "failed" : route.stage === "ready" || route.stage === "aggregating" ? "active" : "done"
  const title = failed || inactive ? routeErrors[route.error_kind || route.status] || "匹配失败"
    : route.status === "matched" ? "语义匹配 · 命中" : "语义匹配 · 未命中"
  return {
    id: `route-${rule.id}-${route.id}`, kind: "routing", status, title,
    detail: [formatClock(route.message_at), routeDetail(route)].filter(Boolean).join(" · "),
    at: new Date(route.at).toISOString(), subscriptionId, standIds: rule.standIds,
    target: {
      ccId: rule.id, routeId: route.id, retryable: failed && route.retryable === true,
      retryAt: route.retry_after_ms ? fetchedAt + route.retry_after_ms : undefined,
    },
  }
}
