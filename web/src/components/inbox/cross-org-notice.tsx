import { AlertTriangle, Building2, ShieldAlert } from "lucide-react"
import { cn } from "@/lib/utils"
import type { Subscription } from "@/types/api"

export function isCrossOrgUnauthorized(subscription: Pick<Subscription, "ingest_issue">) {
  return subscription.ingest_issue?.kind === "cross_org_unauthorized"
}

/**
 * 外部组织会话的数据安全提示语。徽标 tooltip、常驻提示条和授权提示条共用同一句，
 * 避免同一风险在不同入口出现不同说法。
 */
export const EXTERNAL_ORG_SECURITY_HINT = "外部组织对话订阅请注意数据安全"

/** 外部组织标记：会话归属另一个组织，授权成功后仍保留。 */
export function ExternalOrgBadge({ className }: { className?: string }) {
  return (
    <span
      title={`该会话属于外部组织。${EXTERNAL_ORG_SECURITY_HINT}`}
      className={cn(
        "inline-flex shrink-0 items-center gap-1 rounded bg-surface-muted px-1.5 py-0.5 text-[11px] text-text-muted",
        className,
      )}
    >
      <Building2 className="h-3 w-3" aria-hidden />
      外部组织
    </span>
  )
}

/**
 * 外部组织会话的常驻数据安全提示。
 *
 * 授权已完成时提示条会消失，但会话仍在持续把外部组织的消息拉到本地并交给 agent，
 * 因此这条提示不随授权状态消失。未授权时让位给 CrossOrgAuthorizeBar，那里已经
 * 完整交代了范围与风险，不重复展示。
 */
export function ExternalOrgSecurityNotice({
  subscription,
  className,
}: {
  subscription: Subscription
  className?: string
}) {
  if (!subscription.external_org || isCrossOrgUnauthorized(subscription)) return null

  return (
    <div
      className={cn(
        "flex items-start gap-2 rounded-md border border-border bg-surface-muted px-3 py-2 text-xs text-text-muted",
        className,
      )}
    >
      <ShieldAlert className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden />
      <p>
        {EXTERNAL_ORG_SECURITY_HINT}：消息内容会落到本地消息库并进入 agent 上下文，
        转述、执行和外发前请确认符合双方组织的数据管理要求。
      </p>
    </div>
  )
}

/**
 * 缺少跨组织数据授权时的提示条。v2.2 起授权统一走顶部「刷新连接」（固定
 * 24 小时、账号级、只读），这里不再提供独立的授权按钮入口。
 */
export function CrossOrgAuthorizeBar({
  subscription,
  className,
}: {
  subscription: Subscription
  className?: string
}) {
  if (!isCrossOrgUnauthorized(subscription)) return null

  const issue = subscription.ingest_issue
  return (
    <div
      role="alert"
      className={cn(
        "rounded-lg border border-warning/40 bg-warning-soft p-3 text-xs text-warning",
        className,
      )}
    >
      <div className="flex items-start gap-2">
        <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden />
        <div className="min-w-0 flex-1 space-y-1">
          <p className="font-medium">跨组织未授权，消息暂时拉不到</p>
          <p className="text-text-muted">
            {issue?.message ?? "跨组织未授权（会话属于其他组织）"}
          </p>
          <p className="text-text-muted">请通过顶部「刷新连接」修复</p>
          <p className="text-text-muted">
            授权生效后，这段时间拉不到的消息会在后续轮询里自动补齐。
          </p>
        </div>
      </div>
    </div>
  )
}
