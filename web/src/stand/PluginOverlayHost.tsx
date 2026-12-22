import { useState } from "react"
import { Link, useNavigate } from "@tanstack/react-router"
import { AlertTriangle, Maximize2, Pin, PinOff, RefreshCw, ShieldAlert } from "lucide-react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { cn } from "@/lib/utils"
import { useInstallPlugin, usePlugins, useUpdatePlugin } from "./api"
import { permissionRiskLabel } from "./plugins"
import { PluginExternalCalls } from "./PluginExternalCalls"
import { PluginSandboxFrame, isActiveHtmlPlugin } from "./PluginSandboxPage"
import {
  isPluginPendingReapproval,
  resolvePluginIcon,
  usePluginOverlayStore,
  usePluginPinStore,
} from "./plugin-ui"

/**
 * 全局插件弹层宿主（挂载在 RootLayout）：
 * 1. 居中宽弹窗打开未固定的第三方 HTML 插件页面，不打断当前对话/知识库上下文；
 * 2. 原地弹出权限确认窗，供顶栏插件菜单、Stand 浮标、待你处理卡片和插件页统一复用。
 */
export function PluginOverlayHost() {
  return (
    <>
      <PluginSandboxModal />
      <PluginPermissionModal />
    </>
  )
}

function PluginSandboxModal() {
  const modalPluginId = usePluginOverlayStore((s) => s.modalPluginId)
  const closePluginModal = usePluginOverlayStore((s) => s.closePluginModal)
  const plugins = usePlugins()
  const navigate = useNavigate()
  const [reloadNonce, setReloadNonce] = useState(0)
  const [bridgeError, setBridgeError] = useState<string | null>(null)
  const pinOverrides = usePluginPinStore((s) => s.overrides)
  const togglePin = usePluginPinStore((s) => s.togglePin)

  const plugin = modalPluginId ? plugins.find((p) => p.id === modalPluginId) : undefined
  const activeHtml = isActiveHtmlPlugin(plugin)

  if (!modalPluginId || !plugin) return null

  const Icon = resolvePluginIcon(plugin)
  const pinned = plugin.id in pinOverrides ? pinOverrides[plugin.id] : usePluginPinStore.getState().isPinned(plugin)

  return (
    <Dialog open onOpenChange={(open) => { if (!open) closePluginModal() }}>
      <DialogContent
        className="flex h-[min(82dvh,760px)] w-[calc(100vw-2.5rem)] max-w-5xl flex-col gap-0 overflow-hidden p-0"
      >
        <header className="flex h-11 shrink-0 items-center justify-between border-b border-border bg-surface pl-4 pr-11">
          <div className="flex min-w-0 items-center gap-2">
            <Icon className="size-4 shrink-0 text-primary" aria-hidden />
            <DialogTitle className="truncate text-sm font-semibold text-text-primary">
              {plugin.name}
            </DialogTitle>
            {plugin.version && <span className="text-xs text-text-muted">v{plugin.version}</span>}
          </div>
          <div className="flex items-center gap-1">
            {bridgeError && (
              <span role="status" className="max-w-[220px] truncate text-xs text-destructive" title={bridgeError}>
                {bridgeError}
              </span>
            )}
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-7 px-2 text-xs text-text-secondary"
              title={pinned ? "从导航栏移出" : "固定到导航栏"}
              onClick={() => {
                const next = togglePin(plugin)
                toast.success(next ? `已将「${plugin.name}」固定到导航栏` : `已从导航栏移出「${plugin.name}」`)
              }}
            >
              {pinned ? <PinOff className="mr-1 size-3.5" aria-hidden /> : <Pin className="mr-1 size-3.5" aria-hidden />}
              {pinned ? "取消固定" : "固定导航"}
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-7 px-2 text-xs text-text-secondary"
              onClick={() => setReloadNonce((n) => n + 1)}
            >
              <RefreshCw className="mr-1 size-3.5" aria-hidden />
              重载
            </Button>
            {plugin.page && (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="h-7 px-2 text-xs text-text-secondary"
                onClick={() => {
                  const target = plugin.page as string
                  closePluginModal()
                  void navigate({ to: target })
                }}
              >
                <Maximize2 className="mr-1 size-3.5" aria-hidden />
                整页打开
              </Button>
            )}
            <Link
              to="/plugins"
              onClick={closePluginModal}
              className="inline-flex h-7 items-center rounded-md px-2 text-xs text-text-secondary transition-colors hover:bg-surface-muted hover:text-text-primary"
            >
              插件设置
            </Link>
          </div>
        </header>
        <DialogDescription className="sr-only">
          插件「{plugin.name}」独立页面视图
        </DialogDescription>
        {activeHtml ? (
          <PluginSandboxFrame
            plugin={plugin}
            reloadNonce={reloadNonce}
            onBridgeError={setBridgeError}
          />
        ) : (
          <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
            <ShieldAlert className="size-8 text-text-muted" aria-hidden />
            <p className="text-sm font-medium text-text-primary">插件「{plugin.name}」当前未启用或权限待确认</p>
            <Link
              to="/plugins"
              onClick={closePluginModal}
              className="inline-flex h-8 items-center rounded-md border border-border bg-surface px-3 text-xs text-text-primary hover:bg-surface-muted"
            >
              前往插件页查看
            </Link>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

function PluginPermissionModal() {
  const confirmPluginId = usePluginOverlayStore((s) => s.confirmPluginId)
  const closePermissionModal = usePluginOverlayStore((s) => s.closePermissionModal)
  const openPluginModal = usePluginOverlayStore((s) => s.openPluginModal)
  const plugins = usePlugins()
  const install = useInstallPlugin()
  const update = useUpdatePlugin()
  const navigate = useNavigate()

  const plugin = confirmPluginId ? plugins.find((p) => p.id === confirmPluginId) : undefined
  if (!confirmPluginId || !plugin) return null

  const isReapproval = isPluginPendingReapproval(plugin)
  const Icon = resolvePluginIcon(plugin)
  const perms = plugin.permissions ?? []
  const grantedSet = new Set(plugin.granted_permissions ?? [])
  const busy = install.isPending || update.isPending

  function handleConfirm() {
    if (!plugin) return
    const allIds = perms.map((p) => p.id)
    if (isReapproval) {
      update.mutate(
        { id: plugin.id, grantedPermissions: allIds },
        {
          onSuccess: () => {
            closePermissionModal()
            toast.success(`已重新确认「${plugin.name}」`)
          },
        },
      )
      return
    }
    install.mutate(
      { id: plugin.id, grantedPermissions: allIds },
      {
        onSuccess: (installed) => {
          closePermissionModal()
          const pageKind = installed?.page_kind ?? plugin.page_kind
          const page = installed?.page ?? plugin.page
          if (pageKind === "html") {
            toast.success(`已安装「${plugin.name}」`, {
              action: {
                label: "立即打开",
                onClick: () => openPluginModal(plugin.id),
              },
            })
          } else if (page) {
            toast.success(`已安装「${plugin.name}」`, {
              action: {
                label: "立即打开",
                onClick: () => void navigate({ to: page }),
              },
            })
          } else {
            toast.success(`已安装「${plugin.name}」`)
          }
        },
      },
    )
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open) closePermissionModal() }}>
      <DialogContent className="flex max-h-[85vh] max-w-lg flex-col gap-0 overflow-hidden p-0">
        <div className="flex shrink-0 items-start gap-3 border-b border-border/60 px-5 py-4 pr-11">
          <span className="grid size-9 shrink-0 place-items-center rounded-lg bg-surface-muted text-primary">
            <Icon className="size-5" aria-hidden />
          </span>
          <div className="min-w-0 flex-1">
            <DialogTitle className="text-base">
              {isReapproval ? `重新确认「${plugin.name}」` : `安装「${plugin.name}」`}
            </DialogTitle>
            <DialogDescription className="mt-1">
              {isReapproval
                ? plugin.error || "插件有变化，重新确认后才会继续运行。"
                : plugin.summary || "请核对以下权限，同意后才会启用该插件。"}
            </DialogDescription>
          </div>
        </div>

        <div className="min-h-0 flex-1 space-y-3 overflow-y-auto overscroll-contain px-5 py-4">
          {!plugin.official && (
            <div className="flex items-start gap-2 rounded-lg border border-warning/35 bg-warning-soft/70 px-3 py-2.5 text-xs leading-relaxed text-warning">
              <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
              <div>
                <span className="font-medium">非官方插件：</span>
                来自本地目录{plugin.manifest_path ? `（${plugin.manifest_path}）` : ""}或社区仓库，未经官方审阅。授权后将按声明执行本地命令或访问对应数据；独立数据目录位于{" "}
                <code className="font-mono">plugin-data/{plugin.id}/</code>，不共享主库。
              </div>
            </div>
          )}

          <PluginExternalCalls plugin={plugin} />

          <div className="space-y-2">
            <div className="text-xs font-medium text-text-secondary">
              {isReapproval ? "当前声明的全部权限" : "需要授予的权限"}
            </div>
            {perms.length > 0 ? (
              <ul className="space-y-1.5 text-sm">
                {perms.map((perm) => {
                  const risk = permissionRiskLabel(perm.risk)
                  const isNew = isReapproval && !grantedSet.has(perm.id)
                  return (
                    <li key={perm.id} className="flex items-center justify-between gap-2 rounded-md bg-surface-muted/60 px-3 py-2">
                      <span className="min-w-0 flex-1 text-text-primary">
                        {perm.label}
                        {isNew && (
                          <span className="ml-1.5 rounded bg-warning-soft px-1.5 py-0.5 text-[10px] font-medium text-warning">
                            新增
                          </span>
                        )}
                      </span>
                      <span
                        className={cn(
                          "shrink-0 rounded px-1.5 py-0.5 text-[11px]",
                          risk.tone === "warn" ? "bg-warning-soft text-warning" : "bg-surface text-text-muted",
                        )}
                      >
                        {risk.text}
                      </span>
                    </li>
                  )
                })}
              </ul>
            ) : (
              <p className="rounded-md bg-surface-muted/50 px-3 py-2 text-xs text-text-muted">
                该插件未声明额外敏感权限。
              </p>
            )}
          </div>

          {(Boolean(plugin.triggers?.length) || Boolean(plugin.actions?.length)) && (
            <div className="space-y-1 rounded-md bg-surface-muted/40 px-3 py-2 text-xs text-text-secondary">
              {Boolean(plugin.triggers?.length) && (
                <div>触发器：{plugin.triggers?.map((t) => t.name).join("、")}</div>
              )}
              {Boolean(plugin.actions?.length) && (
                <div>动作：{plugin.actions?.map((a) => a.name).join("、")}</div>
              )}
            </div>
          )}
        </div>

        <div className="flex shrink-0 items-center justify-between gap-2 border-t border-border/60 bg-surface-muted/25 px-5 py-3">
          <Link
            to="/plugins"
            onClick={closePermissionModal}
            className="text-xs text-text-muted hover:text-primary"
          >
            去插件页查看详情
          </Link>
          <div className="flex gap-2">
            <Button type="button" variant="ghost" onClick={closePermissionModal}>
              取消
            </Button>
            <Button type="button" disabled={busy} onClick={handleConfirm}>
              {busy ? "处理中..." : isReapproval ? "同意并恢复" : "同意并安装"}
            </Button>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}
