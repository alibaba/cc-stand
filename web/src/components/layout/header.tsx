import { Link, useRouterState } from "@tanstack/react-router"
import { BarChart3, Activity, BookOpen, Bot, History, Inbox, RefreshCw, Settings, Wifi, WifiOff } from "lucide-react"
import * as React from "react"
import { dwsRepairLabel, isDwsCoreHealthy } from "@/lib/dws-health"
import {
  useDaemonStatus,
  useDwsInstall,
  useDwsStatus,
  useFixDws,
  useRepairPreview,
} from "@/api/queries"
import { useAppStore } from "@/stores/app-store"
import { cn } from "@/lib/utils"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { ErrorCopyButton } from "@/components/ui/copyable-error"
import { DwsDeviceLogin } from "@/components/dws-device-login"
import { DwsIdentityRepair, needsIdentityRepair } from "@/components/dws-identity-repair"
import { Button } from "@/components/ui/button"
import { ThemeToggle } from "@/components/layout/theme-toggle"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

const NAV = [
  { to: "/", label: "对话", icon: Inbox, match: (p: string) => p === "/" || p.startsWith("/subscriptions") },
  { to: "/stands", label: "Stand", icon: Bot, match: (p: string) => p.startsWith("/stands") },
  { to: "/knowledge", label: "知识库", icon: BookOpen, match: (p: string) => p.startsWith("/knowledge") },
  { to: "/activity", label: "动态", icon: History, match: (p: string) => p.startsWith("/activity") },
  { to: "/runtime", label: "运行时", icon: Activity, match: (p: string) => p.startsWith("/runtime") },
  { to: "/settings", label: "设置", icon: Settings, match: (p: string) => p.startsWith("/settings") },
  { to: "/usage", label: "用量", icon: BarChart3, match: (p: string) => p.startsWith("/usage") },
]

type ConnStatus = "online" | "degraded" | "offline"

function useConnectionStatus(): { status: ConnStatus; label: string; detail: string } {
  const daemon = useDaemonStatus()
  const dws = useDwsStatus()
  const sseConnected = useAppStore((s) => s.sseConnected)

  const daemonRunning = daemon.data?.running ?? false
  const dwsOk = isDwsCoreHealthy(dws.data)

  if (!daemonRunning) {
    return { status: "offline", label: "离线", detail: "Daemon 未运行，无法处理消息" }
  }
  if (!dws.data?.installed) {
    return { status: "offline", label: "离线", detail: "DWS CLI 未安装" }
  }
  if (!dws.data.version_ok) {
    return {
      status: "offline",
      label: "离线",
      detail: dws.data.version_error?.message ?? `DWS 版本过低，最低要求 ${dws.data.minimum_version}`,
    }
  }
  if (!dws.data?.authenticated) {
    return { status: "offline", label: "离线", detail: "DWS 后台未登录；终端已登录时请重启 launchd 同步环境" }
  }
  if (!dwsOk) {
    return { status: "degraded", label: "身份待补全", detail: "已登录；已验证的 @我可触发。点刷新连接可自动补全账号身份。" }
  }
  if (!sseConnected) {
    return { status: "degraded", label: "重连中", detail: "事件流断开，正在自动重连" }
  }
  return { status: "online", label: "在线", detail: "Daemon 运行中，DWS 正常，事件流已连接" }
}

export function Header() {
  const pathname = useRouterState({ select: (s) => s.location.pathname })
  const dws = useDwsStatus()
  const fixDws = useFixDws()
  const installDws = useDwsInstall()
  const preview = useRepairPreview()
  const conn = useConnectionStatus()
  const [repairOpen, setRepairOpen] = React.useState(false)
  const [repairStage, setRepairStage] = React.useState<"install" | "login" | "fixing" | "done" | "error">("fixing")
  const [repairError, setRepairError] = React.useState("")
  const [installNote, setInstallNote] = React.useState("")

  const fixing = fixDws.isPending || installDws.isPending

  const counts = preview.data
  const orgUnclear = counts?.org_unclear_total ?? 0
  const crossOrg = counts?.cross_org_unauthorized ?? 0
  const identityMissing = dws.data?.identity_profiles?.filter((identity) => !identity.ready).length
    ?? (needsIdentityRepair(dws.data) ? 1 : 0)
  const issueTotal = orgUnclear + crossOrg + identityMissing

  const runInstall = React.useCallback(() => {
    setInstallNote("正在安装内置 DWS 并校验版本…")
    installDws.mutate(undefined, {
      onSuccess: (state) => {
        if (state.status === "success") {
          setInstallNote(`DWS ${state.version} 已安装到 ${state.path}；请关闭弹窗后重新点「刷新连接」完成登录。`)
          void dws.refetch()
        } else if (state.status === "failed") {
          setInstallNote(`DWS 安装失败：${state.error ?? "未知错误"}`)
        } else {
          setInstallNote("已打开终端，请按提示安装 DWS，装好后重新点「刷新连接」")
        }
      },
      onError: (e) => setInstallNote(`DWS 安装失败：${e.message}`),
    })
  }, [dws, installDws])

  const runFix = React.useCallback(() => {
    setRepairStage("fixing")
    setRepairError("")
    fixDws.mutate(undefined, {
      // v2.2：修复结果只在弹窗里说，不再弹 toast。
      onSuccess: () => setRepairStage("done"),
      onError: (e) => {
        setRepairError(e.message)
        setRepairStage("error")
      },
    })
  }, [fixDws])

  // 唯一修复入口：状态 chip 与刷新图标都打开同一个弹窗；前置条件缺失时
  // 同一弹窗原地换成安装/登录引导，修复失败换成原因 + 重试。
  const handleFix = () => {
    const status = dws.data
    setRepairError("")
    setInstallNote("")
    setRepairOpen(true)
    if (status && !status.installed) {
      setRepairStage("install")
      runInstall()
    } else if (status?.installed && !status.authenticated) {
      setRepairStage("login")
    } else {
      runFix()
    }
  }

  const statusColor = {
    online: "text-success",
    degraded: "text-warning",
    offline: "text-destructive",
  }[conn.status]

  const refreshLabel = conn.status !== "online"
    ? dwsRepairLabel(dws.data)
    : issueTotal > 0
      ? `刷新连接并修复 ${issueTotal} 个问题`
      : "刷新连接"

  return (
    <header className="flex h-12 shrink-0 items-center gap-1 border-b border-border bg-surface px-2 sm:gap-4 sm:px-4">
      <Link
        to="/"
        className="flex shrink-0 items-center gap-2 text-sm font-semibold text-text-primary"
      >
        <span className="flex h-9 w-9 items-center justify-center rounded-lg border border-cyan-100 bg-white shadow-sm dark:border-border dark:bg-surface">
          <svg
            viewBox="0 0 36 36"
            className="h-8 w-8"
            aria-hidden
          >
            <defs>
              <linearGradient id="ccStandHeaderMark" x1="9" y1="2" x2="27" y2="30" gradientUnits="userSpaceOnUse">
                <stop stopColor="#0891B2" />
                <stop offset="0.55" stopColor="#10B981" />
                <stop offset="1" stopColor="#C026D3" />
              </linearGradient>
            </defs>
            <path
              d="M18 3.8c-5 3-7.4 7.6-6.4 12.2.5 2.5 2.3 4 4.5 5.1 2.8 1.4 4.7 2.5 4.1 5.2-.4 2-2.2 3.3-4.7 3.9"
              fill="#FFFFFF"
              stroke="url(#ccStandHeaderMark)"
              strokeWidth="2.7"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
            <path
              d="M21.6 6.8c-3.6.9-6.3 2.8-6.9 5.5-.8 3.6 2.5 5 5.9 6.6 3.5 1.7 5.7 3.5 4.5 7.1-.8 2.4-3.2 4.2-6.7 4.7"
              stroke="#FFFFFF"
              strokeWidth="4.8"
              strokeLinecap="round"
            />
            <path
              d="M21.6 6.8c-3.6.9-6.3 2.8-6.9 5.5-.8 3.6 2.5 5 5.9 6.6 3.5 1.7 5.7 3.5 4.5 7.1-.8 2.4-3.2 4.2-6.7 4.7"
              stroke="url(#ccStandHeaderMark)"
              strokeWidth="2.7"
              strokeLinecap="round"
            />
            <rect x="4.3" y="19.4" width="22.8" height="12" rx="3" fill="#0F172A" stroke="#0891B2" strokeWidth="1.8" />
            <circle cx="7.9" cy="22.4" r="1.1" fill="#C026D3" />
            <circle cx="11" cy="22.4" r="1.1" fill="#10B981" />
            <circle cx="14.1" cy="22.4" r="1.1" fill="#06B6D4" />
            <path
              d="M8.3 27.3l3.6-2.4-3.6-2.4"
              fill="none"
              stroke="#a7f3d0"
              strokeLinecap="round"
              strokeLinejoin="round"
              strokeWidth="2.2"
            />
            <path
              d="M14.5 27.4h7.5"
              stroke="#f8fafc"
              strokeLinecap="round"
              strokeWidth="2.2"
            />
            <path d="M28.4 13.8h4M29.7 17.6h5M28.4 21.4h4.5" stroke="#10B981" strokeWidth="2" strokeLinecap="round" />
          </svg>
        </span>
        <span className="hidden sm:inline">cc-stand</span>
      </Link>

      <nav className="flex items-center gap-1" aria-label="主导航">
        {NAV.map(({ to, label, icon: Icon, match }) => (
          <Link
            key={to}
            to={to}
            className={cn(
              "flex h-7 items-center gap-1.5 rounded-md px-2 text-sm transition-colors duration-150 sm:px-2.5",
              match(pathname)
                ? "bg-primary-soft font-medium text-primary"
                : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
            )}
          >
            <Icon className="h-3.5 w-3.5" aria-hidden />
            <span className="hidden min-[480px]:inline">{label}</span>
          </Link>
        ))}
      </nav>

      <div className="ml-auto flex shrink-0 items-center gap-1 sm:gap-2">
        <Tooltip>
          <TooltipTrigger asChild>
            <a href="/help/demo" target="_blank" rel="noopener" aria-label="使用帮助"
              className="inline-flex h-9 w-9 items-center justify-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary">
              <BookOpen className="h-4 w-4" aria-hidden />
            </a>
          </TooltipTrigger>
          <TooltipContent>使用帮助</TooltipContent>
        </Tooltip>
        <ThemeToggle />
        {conn.status === "online" && issueTotal > 0 ? (
          <Tooltip>
            <TooltipTrigger asChild>
              <button
                type="button"
                onClick={handleFix}
                className="flex items-center gap-1.5 rounded-md px-1 text-xs text-warning transition-colors hover:bg-surface-muted"
              >
                <Wifi className="h-3.5 w-3.5" aria-hidden />
                <span className="hidden sm:inline">在线 · {issueTotal} 个问题</span>
              </button>
            </TooltipTrigger>
            <TooltipContent>{issueTotal} 个连接或订阅问题，点按查看并修复</TooltipContent>
          </Tooltip>
        ) : (
          <Tooltip>
            <TooltipTrigger asChild>
              <span className={cn("flex items-center gap-1.5 text-xs", statusColor)}>
                {conn.status === "online" ? (
                  <Wifi className="h-3.5 w-3.5" aria-hidden />
                ) : (
                  <WifiOff className="h-3.5 w-3.5" aria-hidden />
                )}
                <span className="hidden sm:inline">{conn.label}</span>
              </span>
            </TooltipTrigger>
            <TooltipContent>{conn.detail}</TooltipContent>
          </Tooltip>
        )}
        {conn.status === "offline" && (
          <ErrorCopyButton copyText={conn.detail} className="h-6 w-6 text-destructive" />
        )}

        <Tooltip>
          <TooltipTrigger asChild>
            <button
              type="button"
              disabled={fixing}
              onClick={handleFix}
              className={cn(
                "inline-flex h-6 w-6 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-surface-muted hover:text-text-primary disabled:opacity-50",
                fixing && "animate-spin",
              )}
            >
              <RefreshCw className="h-3.5 w-3.5" aria-hidden />
              <span className="sr-only">{refreshLabel}</span>
            </button>
          </TooltipTrigger>
          <TooltipContent>{refreshLabel}</TooltipContent>
        </Tooltip>
      </div>

      <Dialog open={repairOpen} onOpenChange={setRepairOpen}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>刷新连接</DialogTitle>
            <DialogDescription>
              修复操作在 cc-stand 后台环境中执行，完成后会自动复查连接。
            </DialogDescription>
          </DialogHeader>

          {repairStage === "install" && (
            <div className="space-y-3">
              <p className="rounded-md bg-warning-soft px-3 py-2 text-sm text-warning">
                DWS CLI 未安装，拉消息和发送都依赖它。
                {installDws.isPending ? "正在安装并校验内置 DWS…" : "点击下方按钮开始受控安装。"}
              </p>
              {installNote && (
                <p className="text-sm text-text-secondary">{installNote}</p>
              )}
              <div className="flex justify-end">
                <Button size="sm" loading={installDws.isPending} onClick={runInstall}>
                  {installDws.isPending ? "安装中…" : "重新安装"}
                </Button>
              </div>
            </div>
          )}

          {repairStage === "login" && (
            <div>
              <p className="rounded-md bg-warning-soft px-3 py-2 text-sm text-warning">
                后台 DWS 登录态不可用，可能是 token 已过期，或 launchd 与终端使用了不同的认证环境。请登录后台 DWS，可扫码或直接打开授权链接。
              </p>
              <DwsDeviceLogin autoStart onSuccess={runFix} />
            </div>
          )}

          {repairStage === "fixing" && (
            <div className="space-y-2 text-sm">
              {issueTotal > 0 && (
                <div className="space-y-1">
                  <p className="font-medium text-text-primary">{issueTotal} 个订阅问题</p>
                  <div className="space-y-1 text-text-secondary">
                    {orgUnclear > 0 && (
                      <div className="flex items-baseline justify-between">
                        <span>组织不明确</span>
                        <span className="text-text-primary">{orgUnclear}</span>
                      </div>
                    )}
                    {crossOrg > 0 && (
                      <div className="flex items-baseline justify-between">
                        <span>跨组织未授权</span>
                        <span className="text-text-primary">{crossOrg}</span>
                      </div>
                    )}
                  </div>
                </div>
              )}
              <p className="text-text-muted">
                {issueTotal > 0 ? "正在修复…" : "正在刷新连接…"}
              </p>
            </div>
          )}

          {repairStage === "done" && (() => {
            const unified = fixDws.data?.unified_repair
            const identities = fixDws.data?.identity_repair ?? []
            const needsIdentity = fixDws.data?.status === "needs_identity"
            const repairStatus = fixDws.data?.health ?? dws.data
            const background = unified?.status === "background"
            const orgBound = unified && !unified.rebound_pending
              ? unified.rebound + (unified.org_bound ?? 0)
              : null
            const crossApplied = unified?.cross_org_applied ?? 0
            const manualCount = unified?.manual_required?.length ?? 0
            const nothing = !background
              && identities.length === 0
              && (orgBound ?? 0) === 0
              && crossApplied === 0
              && manualCount === 0
            let repairTitle = "修复完成"
            if (needsIdentity) {
              repairTitle = "连接已检查，账号身份待补全"
            } else if (nothing) {
              repairTitle = "没有需要修复的问题"
            }
            return (
              <div className="space-y-3">
                <div className="space-y-1.5 text-sm">
                  <p className="font-medium text-text-primary">
                    {repairTitle}
                  </p>
                  {!nothing && (
                    <div className="space-y-1 text-text-secondary">
                      {orgBound === null ? (
                        <p>订阅重新绑定后台进行中</p>
                      ) : (
                        orgBound > 0 && (
                          <div className="flex items-baseline justify-between">
                            <span>组织已绑定</span>
                            <span className="text-text-primary">{orgBound}</span>
                          </div>
                        )
                      )}
                      {background ? (
                        <p>跨组织权限申请后台进行中，稍后刷新查看</p>
                      ) : (
                        crossApplied > 0 && (
                          <>
                            <div className="flex items-baseline justify-between">
                              <span>跨组织权限已申请</span>
                              <span className="text-text-primary">{crossApplied}</span>
                            </div>
                            <p className="text-text-muted">钉钉弹确认就点一下</p>
                          </>
                        )
                      )}
                      {manualCount > 0 && (
                        <p className="text-warning">{manualCount} 个需手动处理，见订阅页</p>
                      )}
                    </div>
                  )}
                </div>
                {identities.filter((identity) => identity.ready).map((identity) => (
                  <p key={identity.profile} className="text-sm text-success">{identity.message}</p>
                ))}
                {needsIdentity && <DwsIdentityRepair status={repairStatus} onSaved={runFix} />}
                <div className="flex justify-end">
                  <Button size="sm" onClick={() => setRepairOpen(false)}>{needsIdentity ? "稍后补全" : "完成"}</Button>
                </div>
              </div>
            )
          })()}

          {repairStage === "error" && (
            <div className="space-y-3">
              <p role="alert" className="rounded-md bg-destructive-soft px-3 py-3 text-sm text-destructive">
                修复失败：{repairError || "未知原因，请重试"}
              </p>
              {needsIdentityRepair(dws.data) && <DwsIdentityRepair status={dws.data} onSaved={runFix} />}
              <div className="flex flex-wrap justify-end gap-2">
                <Button variant="secondary" size="sm" onClick={() => setRepairStage("login")}>
                  重新登录 DWS
                </Button>
                <Button size="sm" onClick={runFix}>重试</Button>
              </div>
            </div>
          )}
        </DialogContent>
      </Dialog>
    </header>
  )
}
