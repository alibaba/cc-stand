import * as React from "react"
import { QRCodeSVG } from "qrcode.react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { CheckCircle2, ExternalLink, Loader2, QrCode, RefreshCw, XCircle } from "lucide-react"
import { Button, buttonVariants } from "@/components/ui/button"
import { CopyableError } from "@/components/ui/copyable-error"
import { cn } from "@/lib/utils"
import {
  cancelDeviceLogin,
  getDeviceLoginStatus,
  startDeviceLogin,
} from "@/api/queries"
import type { DeviceLoginState } from "@/types/api"

// DwsDeviceLogin：在认证卡片里发起 DWS 设备授权登录。
// 点击「登录 DWS」→ 后端起 `dws auth login --device` → 展示二维码和授权链接 →
// 用户扫码或打开链接确认 → 轮询到 success 后刷新登录态。无需 SSH 隧道。
interface DwsDeviceLoginProps {
  autoStart?: boolean
  label?: string
  onSuccess?: () => void
  compact?: boolean
}

export function DwsDeviceLogin({ autoStart = false, label = "登录 DWS", onSuccess, compact = false }: DwsDeviceLoginProps) {
  const qc = useQueryClient()
  const [open, setOpen] = React.useState(false)
  const [state, setState] = React.useState<DeviceLoginState | null>(null)
  const autoStarted = React.useRef(false)
  const successNotified = React.useRef(false)

  const start = useMutation({
    mutationFn: startDeviceLogin,
    onSuccess: (s) => {
      successNotified.current = false
      setState(s)
      setOpen(true)
    },
  })

  React.useEffect(() => {
    if (!autoStart || autoStarted.current) return
    autoStarted.current = true
    start.mutate()
  }, [autoStart, start])

  const active =
    open && (state?.status === "starting" || state?.status === "pending")

  const poll = useQuery({
    queryKey: ["dws", "device-login", "status"],
    queryFn: getDeviceLoginStatus,
    enabled: active,
    refetchInterval: active ? 2500 : false,
  })

  React.useEffect(() => {
    if (poll.data) setState(poll.data)
  }, [poll.data])

  React.useEffect(() => {
    if (state?.status !== "success") return
    qc.invalidateQueries({ queryKey: ["dws", "status"] })
    qc.invalidateQueries({ queryKey: ["auth", "check"] })
    if (!successNotified.current) {
      successNotified.current = true
      onSuccess?.()
    }

    if (onSuccess) return
    const timer = window.setTimeout(() => {
      setOpen(false)
      setState(null)
    }, 3000)
    return () => window.clearTimeout(timer)
  }, [state?.status, qc, onSuccess])

  const close = () => {
    setOpen(false)
    setState(null)
  }

  if (!open) {
    return (
      <div className={compact ? "max-w-64 space-y-2" : "space-y-2"}>
        <Button
          variant={compact ? "ghost" : "secondary"}
          size={compact ? "default" : "sm"}
          className={compact ? "font-normal" : undefined}
          loading={start.isPending}
          onClick={() => start.mutate()}
        >
          {!compact && <QrCode className="h-3 w-3" aria-hidden />}
          {start.isError ? "重新发起登录" : label}
        </Button>
        {start.isError && (
          <p role="alert" className="rounded-md bg-destructive-soft px-3 py-2 text-xs text-destructive">
            启动后台 DWS 登录失败：{start.error.message}。请重试；若仍失败，请检查 DWS CLI 或查看 cc-stand 日志。
          </p>
        )}
      </div>
    )
  }

  if (state?.status === "success") {
    return (
      <span
        role="status"
        className={cn(
          buttonVariants({ variant: "secondary", size: "sm" }),
          "border-success bg-success text-white",
        )}
      >
        <CheckCircle2 className="h-3.5 w-3.5" aria-hidden />
        登录成功
      </span>
    )
  }

  const url = state?.verification_uri_complete
  return (
    <div className={cn("mt-3 w-64 rounded-lg border border-border bg-surface-muted p-4", compact && "max-w-full")}>
      {(state?.status === "starting" || (!url && state?.status === "pending")) && (
        <div className="flex items-center gap-2 text-sm text-text-muted">
          <Loader2 className="h-4 w-4 animate-spin" aria-hidden />
          正在准备登录…
        </div>
      )}

      {state?.status === "pending" && url && (
        <div className="flex flex-col items-center gap-3 text-center">
          <a
            href={url}
            target="_blank"
            rel="noreferrer"
            className={buttonVariants({ className: "w-full" })}
          >
            <ExternalLink className="h-3.5 w-3.5" aria-hidden />
            打开授权链接
          </a>

          <div className="flex w-full items-center gap-2 text-xs text-text-muted">
            <span className="h-px flex-1 bg-border" />
            或用钉钉扫码登录
            <span className="h-px flex-1 bg-border" />
          </div>

          <div className="rounded-lg bg-white p-2">
            <QRCodeSVG value={url} size={168} level="M" />
          </div>

          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              void cancelDeviceLogin()
              close()
            }}
          >
            取消
          </Button>
        </div>
      )}

      {state?.status === "error" && (
        <CopyableError
          copyText={state.message || "登录失败"}
          className="flex flex-col items-center gap-2 text-center"
        >
          <span className="flex items-center gap-1.5 text-sm text-destructive">
            <XCircle className="h-4 w-4" aria-hidden />
            {state.message || "登录失败"}
          </span>
          <Button
            variant="secondary"
            size="sm"
            loading={start.isPending}
            onClick={() => {
              successNotified.current = false
              start.mutate()
            }}
          >
            <RefreshCw className="h-3 w-3" aria-hidden />
            重新登录
          </Button>
        </CopyableError>
      )}
    </div>
  )
}
