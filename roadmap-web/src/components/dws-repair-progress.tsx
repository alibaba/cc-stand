import { Loader2 } from "lucide-react"
import * as React from "react"
import type { DWSStatusResponse } from "@/types/api"
import { cn } from "@/lib/utils"

const UPGRADE_STEPS = [
  "下载新版 DWS 实二进制并检查版本",
  "保留并恢复 cc-stand DWS wrapper",
  "刷新 DWS 缓存与 Profile",
  "按原状态重启 Daemon",
  "复检登录身份、人员搜索和消息拉取",
]

const REPAIR_STEPS = [
  "刷新 DWS 缓存",
  "按原状态重启 Daemon",
  "重新检查登录身份与连接",
]

export function DwsRepairProgress({
  status,
  className,
}: {
  status?: DWSStatusResponse
  className?: string
}) {
  const upgrading = !!status?.installed && !status.version_ok
  const steps = upgrading ? UPGRADE_STEPS : REPAIR_STEPS
  const [elapsedSeconds, setElapsedSeconds] = React.useState(0)

  React.useEffect(() => {
    const startedAt = Date.now()
    const timer = window.setInterval(() => {
      setElapsedSeconds(Math.floor((Date.now() - startedAt) / 1000))
    }, 1000)
    return () => window.clearInterval(timer)
  }, [])

  return (
    <div
      role="status"
      aria-live="polite"
      className={cn("space-y-3 rounded-md bg-surface-muted px-3 py-3", className)}
    >
      <div className="flex items-start gap-2">
        <Loader2 className="mt-0.5 h-4 w-4 shrink-0 animate-spin text-primary" aria-hidden />
        <div>
          <p className="text-sm font-medium text-text-primary">
            {upgrading ? "正在升级并修复 DWS" : "正在修复连接"}
          </p>
          <p aria-hidden className="mt-0.5 text-xs text-text-muted">
            已用时 {elapsedSeconds} 秒，通常需要 30–120 秒；网络较慢时可能更久。
          </p>
          <span className="sr-only">后台修复仍在执行，请等待完成。</span>
        </div>
      </div>

      <ol className="space-y-1.5" aria-label="后台执行步骤">
        {steps.map((step, index) => (
          <li key={step} className="flex items-center gap-2 text-xs text-text-secondary">
            <span className="flex h-4 w-4 shrink-0 items-center justify-center rounded-full border border-border-strong text-[10px] text-text-muted">
              {index + 1}
            </span>
            {step}
          </li>
        ))}
      </ol>
    </div>
  )
}
