import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { Link, useParams } from "@tanstack/react-router"
import { ArrowLeft, Pin, PinOff, RefreshCw, ShieldAlert } from "lucide-react"
import { toast } from "sonner"
import { api } from "@/api/client"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { useAppStore } from "@/stores/app-store"
import { usePlugins } from "./api"
import { pageBody } from "./layout"
import { pluginActionFor, type PluginEntry } from "./plugins"
import { resolvePluginIcon, usePluginPinStore } from "./plugin-ui"

type OriginLike = {
  readonly opaque: boolean
  isSameOrigin(other: OriginLike): boolean
}

type OriginConstructor = {
  new (): OriginLike
  from(value: unknown): OriginLike
}

type SandboxOriginState = {
  pinned: OriginLike | null
  isPinned: boolean
}

function getOriginCtor(): OriginConstructor | undefined {
  const g = globalThis as unknown as { Origin?: OriginConstructor }
  return typeof g.Origin === "function" && typeof g.Origin.from === "function" ? g.Origin : undefined
}

function createSandboxOriginState(): SandboxOriginState {
  const OriginCtor = getOriginCtor()
  return {
    pinned: OriginCtor ? new OriginCtor() : null,
    isPinned: false,
  }
}

/**
 * 校验来自沙箱 iframe（opaque origin）的 postMessage：
 * - 始终要求 event.source 严格等于目标 iframe 的 contentWindow；
 * - 浏览器支持 Origin API 时，首次收到目标窗口消息即固定其不透明 Origin，后续严格比对 isSameOrigin，
 *   避免不同沙箱 iframe 同为 "null" 序列化字符串时发生混淆；
 * - 浏览器不支持 Origin API 或测试环境构造合成 MessageEvent 时，安全降级到 event.source 校验。
 */
export function verifySandboxedIframeMessage(
  event: MessageEvent,
  expectedWindow: Window | null | undefined,
  state: SandboxOriginState,
): boolean {
  if (!expectedWindow || event.source !== expectedWindow) {
    return false
  }
  const OriginCtor = getOriginCtor()
  if (!OriginCtor) {
    return true
  }
  try {
    const senderOrigin = OriginCtor.from(event)
    if (!state.isPinned) {
      state.pinned = senderOrigin
      state.isPinned = true
      return true
    }
    return state.pinned ? senderOrigin.isSameOrigin(state.pinned) : false
  } catch {
    // 测试环境中手动创建的 synthetic MessageEvent 不含浏览器内部 origin；已通过 event.source 校验。
    return true
  }
}

type PluginCallMessage = {
  type: "cc-stand:plugin-call"
  request_id: string
  action: string
  params?: Record<string, unknown>
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value)
}

export function isActiveHtmlPlugin(plugin: PluginEntry | undefined): boolean {
  return Boolean(
    plugin &&
      plugin.installed &&
      plugin.enabled &&
      (!plugin.status || plugin.status === "active") &&
      plugin.page_kind === "html",
  )
}

/** 可复用的第三方 HTML 插件沙箱宿主：独立整页与居中弹窗共用同一套安全桥接 */
export function PluginSandboxFrame({
  plugin,
  reloadNonce,
  onBridgeError,
  className = "min-h-0 w-full flex-1 border-0 bg-background",
}: {
  plugin: PluginEntry
  reloadNonce: number
  onBridgeError?: (err: string | null) => void
  className?: string
}) {
  const theme = useAppStore((s) => s.theme)
  const iframeRef = useRef<HTMLIFrameElement | null>(null)
  const originStateRef = useRef<SandboxOriginState>(createSandboxOriginState())
  const allowedActionIds = useMemo(
    () => new Set((plugin.actions ?? []).filter((act) => pluginActionFor(act, "app")).map((act) => act.id)),
    [plugin.actions],
  )

  const [confirming, setConfirming] = useState<{ name: string; params: Record<string, unknown> } | null>(null)
  const confirmRef = useRef<((approved: boolean) => void) | null>(null)
  const settleConfirm = useCallback((approved: boolean) => {
    confirmRef.current?.(approved)
    confirmRef.current = null
    setConfirming(null)
  }, [])

  useEffect(() => {
    originStateRef.current = createSandboxOriginState()
    onBridgeError?.(null)
    // 换插件、重载或关闭页面时，还没确认的动作按取消处理。
    return () => settleConfirm(false)
  }, [plugin.id, reloadNonce, onBridgeError, settleConfirm])

  useEffect(() => {
    const sendHostInit = () => {
      const target = iframeRef.current?.contentWindow
      if (!target) return
      const css = typeof window !== "undefined" ? getComputedStyle(document.documentElement) : null
      const pick = (name: string) => css?.getPropertyValue(name).trim() || ""
      target.postMessage(
        {
          type: "cc-stand:host-init",
          plugin: {
            id: plugin.id,
            name: plugin.name,
            version: plugin.version ?? "",
            data_dir: plugin.data_dir ?? "",
            granted_permissions: plugin.granted_permissions ?? [],
            actions: (plugin.actions ?? []).map((a) => ({
              id: a.id,
              name: a.name,
              side_effect: a.side_effect ?? "read",
            })),
          },
          theme,
          palette: {
            background: pick("--color-background"),
            surface: pick("--color-surface"),
            surfaceMuted: pick("--color-surface-muted"),
            border: pick("--color-border"),
            textPrimary: pick("--color-text-primary"),
            textSecondary: pick("--color-text-secondary"),
            primary: pick("--color-primary"),
            primaryForeground: pick("--color-primary-foreground"),
          },
        },
        "*",
      )
    }

    const onMessage = async (event: MessageEvent) => {
      const target = iframeRef.current?.contentWindow
      if (!verifySandboxedIframeMessage(event, target, originStateRef.current)) {
        return
      }
      const data = event.data
      if (!isPlainObject(data) || typeof data.type !== "string") return

      if (data.type === "cc-stand:plugin-ready") {
        sendHostInit()
        return
      }

      if (data.type === "cc-stand:plugin-call") {
        const msg = data as PluginCallMessage
        const requestId = typeof msg.request_id === "string" ? msg.request_id : ""
        const actionId = typeof msg.action === "string" ? msg.action.trim() : ""
        const reply = (ok: boolean, payload: { data?: unknown; error?: string }) => {
          iframeRef.current?.contentWindow?.postMessage(
            {
              type: "cc-stand:plugin-result",
              request_id: requestId,
              ok,
              ...payload,
            },
            "*",
          )
        }

        if (!actionId || !allowedActionIds.has(actionId)) {
          reply(false, { error: `动作 ${actionId || "(empty)"} 没有在插件清单里开放给页面` })
          return
        }
        const params = isPlainObject(msg.params) ? msg.params : {}
        const action = plugin.actions?.find((a) => a.id === actionId)
        if (action?.side_effect === "external_write") {
          // 页面加载时就能发消息，所以对外写入必须由本人在宿主这边点确认，不能只凭页面请求。
          if (confirmRef.current) {
            reply(false, { error: "已有一个动作在等本人确认" })
            return
          }
          const approved = await new Promise<boolean>((resolve) => {
            confirmRef.current = resolve
            setConfirming({ name: action.name || actionId, params })
          })
          if (!approved) {
            reply(false, { error: "本人取消了这个动作" })
            return
          }
        }
        try {
          const result = await api.post<unknown>(
            `/api/plugins/${encodeURIComponent(plugin.id)}/actions/${encodeURIComponent(actionId)}`,
            { params },
          )
          onBridgeError?.(null)
          reply(true, { data: result })
        } catch (err) {
          const message = err instanceof Error ? err.message : String(err)
          onBridgeError?.(message)
          reply(false, { error: message })
        }
      }
    }

    window.addEventListener("message", onMessage)
    return () => window.removeEventListener("message", onMessage)
  }, [plugin, allowedActionIds, theme, onBridgeError])

  const iframeSrc = `/api/plugin-pages/${encodeURIComponent(plugin.id)}?v=${reloadNonce}`

  return (
    <>
      <iframe
        key={`${plugin.id}-${reloadNonce}`}
        ref={iframeRef}
        title={plugin.name}
        src={iframeSrc}
        sandbox="allow-scripts"
        referrerPolicy="no-referrer"
        allow="camera 'none'; geolocation 'none'; microphone 'none'"
        className={className}
      />
      <Dialog open={Boolean(confirming)} onOpenChange={(open) => { if (!open) settleConfirm(false) }}>
        {confirming && (
          <DialogContent className="max-w-md">
            <DialogTitle className="text-base">执行「{confirming.name}」？</DialogTitle>
            <DialogDescription className="mt-1">
              插件「{plugin.name}」的页面请求执行这个动作，会写入外部系统。
            </DialogDescription>
            {Object.keys(confirming.params).length > 0 && (
              <pre className="mt-3 max-h-60 overflow-auto whitespace-pre-wrap break-all rounded-md bg-surface-muted/60 px-3 py-2 font-mono text-[11px] text-text-secondary">
                {JSON.stringify(confirming.params, null, 2)}
              </pre>
            )}
            <div className="mt-5 flex justify-end gap-2">
              <Button type="button" variant="ghost" onClick={() => settleConfirm(false)}>取消</Button>
              <Button type="button" onClick={() => settleConfirm(true)}>确认执行</Button>
            </div>
          </DialogContent>
        )}
      </Dialog>
    </>
  )
}

export function PluginSandboxPage() {
  const { pluginId } = useParams({ strict: false }) as { pluginId?: string }
  const plugins = usePlugins()
  const [reloadNonce, setReloadNonce] = useState(0)
  const [bridgeError, setBridgeError] = useState<string | null>(null)
  const pinOverrides = usePluginPinStore((s) => s.overrides)
  const togglePin = usePluginPinStore((s) => s.togglePin)

  const plugin = useMemo(
    () => plugins.find((entry) => entry.id === pluginId),
    [plugins, pluginId],
  )
  const isActiveHtml = isActiveHtmlPlugin(plugin)

  if (!plugin || !isActiveHtml) {
    return (
      <section className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        <div className={pageBody}>
          <div className="mx-auto max-w-lg rounded-xl border border-border bg-surface p-6 text-center">
            <ShieldAlert className="mx-auto mb-3 size-8 text-text-muted" aria-hidden />
            <h1 className="text-base font-semibold text-text-primary">
              {plugin ? `插件「${plugin.name}」当前不可打开自定义页面` : "未找到对应的插件页面"}
            </h1>
            <p className="mt-2 text-sm text-text-secondary">
              {plugin?.status === "pending_reapproval"
                ? `${plugin.error || "插件有变化，重新确认后才会继续运行"}。请先到插件页确认。`
                : "请确认插件已安装、处于启用状态，且在 plugin.yaml 中声明了 page.kind: html。"}
            </p>
            <div className="mt-4 flex justify-center">
              <Link
                to="/plugins"
                className="inline-flex h-8 items-center gap-1.5 rounded-md border border-border bg-surface px-3 text-xs font-medium text-text-primary transition-colors hover:bg-surface-muted"
              >
                <ArrowLeft className="size-3.5" aria-hidden />
                前往插件页
              </Link>
            </div>
          </div>
        </div>
      </section>
    )
  }

  const Icon = resolvePluginIcon(plugin)
  const pinned = plugin.id in pinOverrides ? pinOverrides[plugin.id] : usePluginPinStore.getState().isPinned(plugin)

  return (
    <section aria-label={plugin.name} className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background">
      <header className="flex h-11 shrink-0 items-center justify-between border-b border-border bg-surface px-4">
        <div className="flex min-w-0 items-center gap-2">
          <Icon className="size-4 shrink-0 text-primary" aria-hidden />
          <h1 className="truncate text-sm font-semibold text-text-primary">{plugin.name}</h1>
          {plugin.version && <span className="text-xs text-text-muted">v{plugin.version}</span>}
        </div>
        <div className="flex items-center gap-1">
          {bridgeError && (
            <span role="status" className="max-w-xs truncate text-xs text-destructive" title={bridgeError}>
              {bridgeError}
            </span>
          )}
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 px-2 text-xs text-text-secondary"
            title={pinned ? "取消固定到导航栏" : "固定到导航栏"}
            onClick={() => {
              const next = togglePin(plugin)
              toast.success(next ? `已将「${plugin.name}」固定到导航栏` : `已从导航栏移出「${plugin.name}」，可从插件菜单打开`)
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
          <Link
            to="/plugins"
            className="inline-flex h-7 items-center rounded-md px-2 text-xs text-text-secondary transition-colors hover:bg-surface-muted hover:text-text-primary"
          >
            插件设置
          </Link>
        </div>
      </header>
      <PluginSandboxFrame plugin={plugin} reloadNonce={reloadNonce} onBridgeError={setBridgeError} />
    </section>
  )
}
