import * as React from "react"
import { fetchResponse } from "@/api/transport"
import { api } from "@/api/client"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import {
  AlertTriangle,
  ArrowUpCircle,
  CheckCircle2,
  ChevronDown,
  CircleHelp,
  Copy,
  Download,
  ExternalLink,
  FolderOpen,
  Plus,
  RefreshCw,
  Save,
  Trash2,
  Wrench,
  XCircle,
} from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { isIMEComposing } from "@/lib/ime"
import { dwsRepairLabel, isDwsCoreHealthy } from "@/lib/dws-health"
import { apiOnly, hasSmartMatcher, isWorkerProfile, semanticMatcher, supportsSmartMatching } from "@/stand/cc"
import { useStands } from "@/stand/api"
import { useNavLayout, useProcessView } from "@/stand/stands"
import { DwsRepairProgress } from "@/components/dws-repair-progress"
import {
  useApplyVersionUpdate,
  useConfig,
  useVersionStatus,
  useDaemonControl,
  useDaemonStatus,
  useDeleteDwsProfile,
  useDwsAuthorization,
  useDwsInstall,
  useDwsStatus,
  useFixDws,
  useGrantDwsAuthorization,
  useRepairPreview,
  useStatus,
  useUpdateConfig,
} from "@/api/queries"
import { desktopBridge } from "@/lib/desktop-bridge"
import { cn } from "@/lib/utils"
import { Segmented } from "@/components/ui/segmented"
import { copyToClipboard } from "@/lib/clipboard"
import { DEFAULT_REPLY_DISCLAIMER_TEXT } from "@/lib/reply-disclaimer"
import { AgentModelSelect } from "@/components/agent-model-select"
import { AgentTemplateSelect } from "@/components/agent-template-select"
import { ComboboxSelect } from "@/components/combobox-select"
import { NotificationSettings } from "@/components/notification-settings"
import { ConfigConflictBanner } from "@/components/config-conflict-banner"
import { Button } from "@/components/ui/button"
import { Badge } from "@/components/ui/badge"
import { CopyableError } from "@/components/ui/copyable-error"
import { DwsDeviceLogin } from "@/components/dws-device-login"
import { DwsIdentityRepair, needsIdentityRepair } from "@/components/dws-identity-repair"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"
import type {
  AgentConfig,
  Config,
  DWSAuthorizationGrantResponse,
  DWSInstallState,
} from "@/types/api"

type AgentForm = AgentConfig

const routerProtocols = [
  { value: "openai", label: "OpenAI 兼容", placeholder: "https://api.openai.com/v1" },
  { value: "anthropic", label: "Anthropic 兼容", placeholder: "https://api.anthropic.com/v1" },
  { value: "jev", label: "TypeSafe Jev", placeholder: "https://api.typesafe.ai/v1" },
] as const
export type SettingsSection = "daemon" | "connectors" | "notifications" | "about"
const SETTINGS_TABS = [
  { id: "connectors", label: "服务与连接" },
  { id: "agents", label: "Agent" },
  { id: "notifications", label: "通知" },
  { id: "signature", label: "署名" },
  { id: "appearance", label: "外观" },
  { id: "storage", label: "存储" },
  { id: "about", label: "关于" },
] as const
type SettingsTab = (typeof SETTINGS_TABS)[number]["id"]

export function SettingsPage({ embedded = false, initialSection }: { embedded?: boolean; initialSection?: SettingsSection } = {}) {
  const version = useVersionStatus()
  const tabId = React.useId()
  const [activeTab, setActiveTab] = React.useState<SettingsTab>(initialSection === "daemon" ? "connectors" : initialSection ?? "connectors")
  const content = React.useRef<HTMLDivElement>(null)
  React.useEffect(() => {
    if (initialSection) setActiveTab(initialSection === "daemon" ? "connectors" : initialSection)
  }, [initialSection])

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-background">
      <div className={cn("flex shrink-0 items-center gap-2 px-5 py-4 sm:px-6", embedded && "pr-14 sm:pr-14")}>
        <h1 className="text-xl font-medium leading-7">全局设置</h1>
      </div>
      <div className="flex min-h-0 flex-1">
        <nav aria-label="全局设置分类" className="w-28 shrink-0 overflow-y-auto px-3 pb-6 pt-2 sm:w-36 sm:px-4">
          <div role="tablist" aria-label="设置分类" aria-orientation="vertical" className="space-y-1">
            {SETTINGS_TABS.map(({ id, label }, index) => (
              <button key={id} id={`${tabId}-${id}`} role="tab" type="button"
                aria-selected={activeTab === id} aria-controls={`${tabId}-${id}-panel`} tabIndex={activeTab === id ? 0 : -1}
                onClick={() => { setActiveTab(id); content.current?.scrollTo(0, 0) }}
                onKeyDown={(event) => {
                  let next: number
                  if (event.key === "ArrowDown") next = (index + 1) % SETTINGS_TABS.length
                  else if (event.key === "ArrowUp") next = (index + SETTINGS_TABS.length - 1) % SETTINGS_TABS.length
                  else if (event.key === "Home") next = 0
                  else if (event.key === "End") next = SETTINGS_TABS.length - 1
                  else return
                  event.preventDefault()
                  const nextId = SETTINGS_TABS[next].id
                  setActiveTab(nextId)
                  document.getElementById(`${tabId}-${nextId}`)?.focus()
                  content.current?.scrollTo(0, 0)
                }}
                className={cn("flex min-h-9 w-full items-center rounded-md px-3 text-left text-sm transition-colors",
                  activeTab === id ? "bg-primary-soft font-medium text-primary" : "text-text-secondary hover:bg-surface-muted hover:text-text-primary")}>
                {label}
                {id === "about" && version.data?.has_update && <ArrowUpCircle className="ml-auto size-3.5 text-primary" aria-label="有新版本" />}
              </button>
            ))}
          </div>
        </nav>
        <div ref={content} className="min-h-0 min-w-0 flex-1 space-y-6 overflow-y-auto px-4 pb-8 pt-2 sm:px-6">
          <ConfigConflictBanner />
          {SETTINGS_TABS.map(({ id }) => (
            <div key={id} id={`${tabId}-${id}-panel`} role="tabpanel" aria-labelledby={`${tabId}-${id}`} hidden={activeTab !== id}>
              {id === "connectors" && <div className="space-y-6">
                <DaemonCard />
                <DwsCard />
                <MessagePollingInterval />
              </div>}
              {id === "agents" && <div className="space-y-6">
                <AgentsConfigCard />
              </div>}
              {id === "notifications" && <NotificationSettings />}
              {id === "signature" && <ReplyDisclaimerCard />}
              {id === "appearance" && <AppearanceCard />}
              {id === "storage" && <StorageCard />}
              {id === "about" && <div className="space-y-4">
                <h2 className="text-sm font-medium text-text-primary">关于 cc-stand</h2>
                <ServiceInfoCard />
              </div>}
            </div>
          ))}
        </div>
      </div>
    </div>
  )
}

function Card({
  id,
  title,
  description,
  children,
}: {
  id?: string
  title: string
  description?: string
  children: React.ReactNode
}) {
  return (
    <section id={id} className="scroll-mt-6">
      {title && <h2 className="text-sm font-medium text-text-primary">{title}</h2>}
      {description && (
        <p className="mt-1 text-xs leading-5 text-text-muted">{description}</p>
      )}
      <div className={title ? "mt-4" : undefined}>{children}</div>
    </section>
  )
}

function formatNsDuration(ns: number): string {
  if (ns <= 0) return ""
  const sec = ns / 1e9
  if (sec >= 60 && sec % 60 === 0) return `${sec / 60}m`
  return `${sec}s`
}

function parseDurationToNs(s: string): number | null {
  const t = s.trim().toLowerCase()
  if (!t) return null
  const m = t.match(/^(\d+(?:\.\d+)?)\s*(s|m|h)?$/)
  if (!m) return null
  const val = parseFloat(m[1])
  switch (m[2] ?? "s") {
    case "s": return val * 1e9
    case "m": return val * 60e9
    case "h": return val * 3600e9
    default: return null
  }
}

export function ServiceInfoCard() {
  const status = useStatus()
  const versionCheck = useVersionStatus()
  const versionUpdate = useApplyVersionUpdate()
  const [restartWaiting, setRestartWaiting] = React.useState(false)
  const [desktopAvailable, setDesktopAvailable] = React.useState(false)
  const [desktopBusy, setDesktopBusy] = React.useState("")
  const [desktopUrl, setDesktopUrl] = React.useState("")
  const serverAddress = status.data?.server_addr || window.location.origin
  const serverUrl = /^https?:\/\//.test(serverAddress)
    ? serverAddress
    : `http://${serverAddress.startsWith(":") ? window.location.hostname : ""}${serverAddress}`
  const serviceUrl = new URL(serverUrl)
  if (serviceUrl.hostname === "0.0.0.0" || serviceUrl.hostname === "[::]") {
    serviceUrl.hostname = window.location.hostname
  }
  const rows = [
    ["版本", status.data?.version || "dev"],
    ["地址", serviceUrl.origin],
  ]

  React.useEffect(() => {
    const available = desktopBridge.isAvailable()
    setDesktopAvailable(available)
    if (!available) return
    void desktopBridge.serviceStatus().then(
      (state) => setDesktopUrl(state.url),
      () => setDesktopUrl(""),
    )
  }, [])

  const runDesktopAction = async (label: string, fn: () => Promise<unknown>) => {
    setDesktopBusy(label)
    try {
      await fn()
      toast.success(`${label}完成`)
    } catch (error) {
      errorToast(`${label}失败：${error instanceof Error ? error.message : String(error)}`)
    } finally {
      setDesktopBusy("")
    }
  }

  const applyLatestVersion = () => {
    if (!versionResult?.has_update) return
    versionUpdate.mutate(versionResult.update_token, {
      onSuccess: async (result) => {
        const target = result.installed_version || result.latest_version
        if (!result.restarting) {
          toast.success(`当前已是最新版本 ${target}`)
          void status.refetch()
          return
        }
        setRestartWaiting(true)
        toast.success(`已更新到 ${target}，服务正在重启`)
        try {
          await waitForServerVersion(target)
          window.location.reload()
        } catch (error) {
          const message = error instanceof Error ? error.message : String(error)
          if (message.startsWith("更新未生效")) {
            errorToast(message)
            void status.refetch()
          } else {
            errorToast(`等待服务恢复超时：${message}`)
          }
        } finally {
          setRestartWaiting(false)
        }
      },
      onError: (error) =>
        errorToast(`更新失败：${error instanceof Error ? error.message : String(error)}`),
    })
  }

  const versionResult = versionCheck.data
  const releaseDate = formatReleaseDate(versionResult?.pub_date)
  const updating = versionUpdate.isPending || restartWaiting
  const canApplyUpdate = versionResult?.update_action
    ? versionResult.update_action === "apply" && versionResult.can_apply_update === true
    : Boolean(versionResult?.download_url)

  return (
    <Card title="">
      <dl className="grid gap-y-3 text-sm">
        {rows.map(([label, value]) => (
          <div key={label} className="grid min-w-0 grid-cols-[4.5rem_minmax(0,1fr)] items-baseline gap-3">
            <dt className="text-xs text-text-muted">{label}</dt>
            <dd className="break-all font-mono text-xs leading-5 text-text-primary">
              {label === "地址" ? (
                <a href={serviceUrl.href} target="_blank" rel="noopener noreferrer"
                  className="text-primary hover:underline">{value}</a>
              ) : label === "版本" ? (
                <span className="inline-flex flex-wrap items-center gap-2">
                  <span>{value}</span>

                </span>
              ) : value}
            </dd>
          </div>
        ))}
      </dl>
      <div className={versionResult?.has_update ? "mt-4 flex flex-wrap items-center gap-2" : undefined}>
        {versionResult?.has_update && canApplyUpdate
          && (versionResult.update_token || versionResult.download_url) && (
          <Button
            size="sm"
            loading={updating}
            disabled={updating}
            onClick={applyLatestVersion}
          >
            <ArrowUpCircle className="h-3 w-3" aria-hidden />
            更新到 {versionResult.latest_version}
          </Button>
        )}
        {versionResult?.has_update && (
          <span
            className={cn(
              "flex items-center gap-1.5 text-xs",
              versionResult.has_update ? "text-warning" : "text-success",
            )}
          >
            {versionResult.has_update ? (
              <CircleHelp className="h-3.5 w-3.5" aria-hidden />
            ) : (
              <CheckCircle2 className="h-3.5 w-3.5" aria-hidden />
            )}
            {versionResult.has_update
              ? `最新版本 ${versionResult.latest_version} 可用`
              : `已是最新版本 ${versionResult.latest_version}`}
          </span>
        )}
      </div>
      {versionResult?.has_update && (
        <div
          className={cn(
            "mt-3 rounded-md border px-3 py-2 text-xs",
            versionResult.has_update
              ? "border-warning/30 bg-warning-soft text-warning"
              : "border-success/20 bg-success-soft text-success",
          )}
        >
          <div className="flex flex-wrap gap-x-4 gap-y-1">
            <span>当前：{versionResult.current_version || "-"}</span>
            <span>发布：{versionResult.latest_version}</span>
            {releaseDate && <span>时间：{releaseDate}</span>}
          </div>
          {(versionResult.current_commit || versionResult.latest_commit) && (
            <p className="mt-1 font-mono text-[11px] opacity-80">
              commit: {versionResult.current_commit || "-"} → {versionResult.latest_commit || "-"}
            </p>
          )}
          {versionResult.reason && (
            <p className="mt-1 opacity-80">{versionResult.reason}</p>
          )}
          {versionResult.has_update && versionResult.update_guidance && (
            <p className="mt-1 opacity-80">{versionResult.update_guidance}</p>
          )}
          {versionResult.notes && (
            <details className="mt-2 text-text-secondary">
              <summary className="cursor-pointer text-xs font-medium">发布说明</summary>
              <div className="prose prose-neutral dark:prose-invert mt-1 max-h-48 max-w-none overflow-auto text-xs leading-5 prose-p:my-1 prose-ol:my-1 prose-ol:pl-5 prose-li:my-0.5">
                <Markdown remarkPlugins={[remarkGfm]}>{versionResult.notes}</Markdown>
              </div>
            </details>
          )}
        </div>
      )}
      {status.data?.pending_update?.unconfirmed && (
        <div
          role="alert"
          className="mt-3 rounded-md border border-warning/30 bg-warning-soft px-3 py-2 text-xs text-warning"
        >
          更新到 {status.data.pending_update.expected_version} 未生效，请重试。
          当前服务仍在 {status.data?.version || "旧版本"}
          ，可重新点击「检查最新版本」后再次更新。
        </div>
      )}
      {desktopAvailable && (
        <div className="mt-3 flex flex-wrap gap-2">
          {desktopUrl && (
            <span className="mr-auto self-center text-xs text-text-muted">
              Desktop: {desktopUrl}
            </span>
          )}
          <Button
            variant="secondary"
            size="sm"
            loading={desktopBusy === "打开日志"}
            onClick={() => void runDesktopAction("打开日志", desktopBridge.openLogDir)}
          >
            <FolderOpen className="h-3 w-3" aria-hidden />
            打开日志
          </Button>
          <Button
            variant="secondary"
            size="sm"
            loading={desktopBusy === "打开数据目录"}
            onClick={() => void runDesktopAction("打开数据目录", desktopBridge.openDataDir)}
          >
            <FolderOpen className="h-3 w-3" aria-hidden />
            数据目录
          </Button>
          <Button
            variant="secondary"
            size="sm"
            loading={desktopBusy === "复制诊断"}
            onClick={() =>
              void runDesktopAction("复制诊断", async () => {
                const text = await desktopBridge.diagnosticSummary()
                const result = await copyToClipboard(text, { successMessage: "诊断信息已复制" })
                if (!result.ok) {
                  throw new Error("clipboard copy failed")
                }
              })
            }
          >
            <Copy className="h-3 w-3" aria-hidden />
            复制诊断
          </Button>
          <Button
            variant="secondary"
            size="sm"
            loading={desktopBusy === "重启服务"}
            onClick={() => void runDesktopAction("重启服务", desktopBridge.restartService)}
          >
            <RefreshCw className="h-3 w-3" aria-hidden />
            重启服务
          </Button>
        </div>
      )}
    </Card>
  )
}

function formatReleaseDate(value: string | undefined): string {
  if (!value) return ""
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleString()
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => window.setTimeout(resolve, ms))
}

export async function waitForServerVersion(version: string, timeoutMs = 45_000): Promise<void> {
  const deadline = Date.now() + timeoutMs
  let lastError = ""
  let sawVersionMismatch = false
  while (Date.now() < deadline) {
    try {
      const res = await fetchResponse("/api/status", { cache: "no-store" })
      if (res.ok) {
        const status = (await res.json()) as {
          version?: string
          pending_update?: { expected_version?: string; unconfirmed?: boolean }
        }
        if (version && status.version === version) return
        if (version) {
          sawVersionMismatch = true
          lastError = `当前服务版本 ${status.version || "unknown"}`
          // Reachable server still on another version and the backend already
          // flagged the restart as unconfirmed (successor gave up, e.g. exit
          // code 3): stop waiting and report that the update did not take
          // effect (issue #694432).
          if (status.pending_update?.unconfirmed) {
            throw new Error(`更新未生效，请重试（服务仍在 ${status.version || "unknown"}）`)
          }
        }
      }
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error)
      if (message.startsWith("更新未生效")) throw error
      lastError = message
    }
    await sleep(1000)
  }
  if (sawVersionMismatch) {
    throw new Error(`更新未生效，请重试（${lastError}）`)
  }
  throw new Error(lastError || "服务未恢复")
}

function DaemonCard() {
  const status = useDaemonStatus()
  const { start, stop } = useDaemonControl()
  const running = status.data?.running ?? false

  return (
    <Card
      id="daemon"
      title=""
    >
      <div className="flex items-center gap-3">
        <h2 className="text-sm font-medium text-text-primary">Daemon</h2>
        <span
          className={cn(
            "flex items-center gap-1.5 text-sm",
            running ? "text-success" : "text-destructive",
          )}
        >
          <span
            className={cn(
              "h-2 w-2 rounded-full",
              running ? "bg-success" : "bg-destructive",
            )}
            aria-hidden
          />
          {running ? "运行中" : "已停止"}
        </span>
        <div className="ml-auto flex gap-2">
          {running ? (
            <Button
              variant="ghost"
              size="default"
              className="font-normal"
              loading={stop.isPending}
              onClick={() =>
                stop.mutate(undefined, {
                  onSuccess: () => toast.success("daemon 已停止"),
                  onError: (e) => errorToast(`停止失败：${e.message}`),
                })
              }
            >
              停止
            </Button>
          ) : (
            <Button
              variant="ghost"
              size="default"
              className="font-normal"
              loading={start.isPending}
              onClick={() =>
                start.mutate(undefined, {
                  onSuccess: () => toast.success("daemon 已启动"),
                  onError: (e) => errorToast(`启动失败：${e.message}`),
                })
              }
            >
              启动
            </Button>
          )}
        </div>
      </div>
    </Card>
  )
}

export function MessagePollingInterval() {
  const id = React.useId()
  const config = useConfig()
  const updateConfig = useUpdateConfig()
  const runtime = config.data?.runtime as Record<string, unknown> | undefined

  const savedNs = runtime?.listen_interval as number | undefined
  const [interval, setInterval] = React.useState("")
  React.useEffect(() => {
    if (savedNs != null && savedNs > 0) setInterval(formatNsDuration(savedNs))
  }, [savedNs])

  const saveInterval = () => {
    if (!config.data) return
    const ns = parseDurationToNs(interval)
    if (ns == null || ns <= 0) {
      errorToast("无效的时间格式，示例：1s、30s、1m")
      return
    }
    if (ns === savedNs) return
    const next: Config = {
      ...config.data,
      runtime: { ...config.data.runtime, listen_interval: ns },
    }
    updateConfig.mutate(next, {
      onSuccess: () => toast.success("轮询间隔已更新"),
      onError: (e) => errorToast(`更新失败：${e.message}`),
    })
  }

  return (
    <div className="flex min-h-8 items-center gap-3">
      <label htmlFor={id} className="text-sm text-text-secondary">消息轮询间隔</label>
      <Input
        id={id}
        value={interval}
        disabled={!config.data || updateConfig.isPending}
        onChange={(e) => setInterval(e.target.value)}
        onBlur={saveInterval}
        onKeyDown={(e) => { if (isIMEComposing(e)) return; if (e.key === "Enter") saveInterval() }}
        placeholder="3s"
        title="消息拉取间隔，同时也是消息聚合窗口。支持 3s、30s、1m。"
        className="w-20"
      />
    </div>
  )
}

function ReplyDisclaimerCard() {
  const config = useConfig()
  const updateConfig = useUpdateConfig()
  const [text, setText] = React.useState("")
  const [dirty, setDirty] = React.useState(false)

  const rt = config.data?.runtime as Record<string, unknown> | undefined
  const enabled = rt?.reply_disclaimer === true
  const savedText = (rt?.reply_disclaimer_text as string) ?? ""

  React.useEffect(() => {
    setText(savedText)
    setDirty(false)
  }, [savedText])

  const patchRuntime = (patch: Record<string, unknown>, opts?: { onSuccess?: () => void }) => {
    if (!config.data) return
    const next = cloneConfig(config.data)
    Object.assign(next.runtime as Record<string, unknown>, patch)
    updateConfig.mutate(next, {
      onSuccess: opts?.onSuccess,
      onError: (e) => errorToast(`保存失败：${e.message}`),
    })
  }

  const handleToggle = (checked: boolean) => {
    if (checked && text.trim() === "") {
      setText(DEFAULT_REPLY_DISCLAIMER_TEXT)
      setDirty(false)
      patchRuntime(
        { reply_disclaimer: checked, reply_disclaimer_text: DEFAULT_REPLY_DISCLAIMER_TEXT },
        { onSuccess: () => toast.success("已开启 stand 署名") },
      )
      return
    }
    patchRuntime(
      { reply_disclaimer: checked },
      { onSuccess: () => toast.success(checked ? "已开启 stand 署名" : "已关闭 stand 署名") },
    )
  }

  const handleSaveText = () => {
    patchRuntime(
      { reply_disclaimer_text: text },
      { onSuccess: () => { toast.success("附加声明已保存"); setDirty(false) } },
    )
  }

  return (
    <Card title="">
      <div className="flex items-center justify-between">
        <label htmlFor="stand-disclaimer" className="text-sm font-medium text-text-primary">全局 stand 署名</label>
        <Switch
          id="stand-disclaimer"
          checked={enabled}
          onCheckedChange={handleToggle}
          disabled={updateConfig.isPending}
          aria-label="stand 署名开关"
        />
      </div>
      {enabled && (
        <div className="mt-3 space-y-2 pt-3">
          <Field
            label="附加声明文本"
            tooltip="这段文字会追加到消息末尾；清空后只使用钉钉“通过 AI 发送”角标。"
          >
            <div className="flex items-start gap-2">
              <Input
                value={text}
                onChange={(e) => { setText(e.target.value); setDirty(e.target.value !== savedText) }}
                placeholder={DEFAULT_REPLY_DISCLAIMER_TEXT}
                aria-label="附加声明文本"
                className="flex-1"
              />
              <Button
                size="sm"
                disabled={!dirty}
                loading={updateConfig.isPending}
                onClick={handleSaveText}
              >
                <Save className="h-3 w-3" aria-hidden />
                保存
              </Button>
            </div>
          </Field>
        </div>
      )}
    </Card>
  )
}

export function DwsCard() {
  const detailsId = React.useId()
  const [connectorExpanded, setConnectorExpanded] = React.useState(true)
  const dws = useDwsStatus()
  const repairPreview = useRepairPreview()
  const installDws = useDwsInstall()
  const fixDws = useFixDws()
  const [installResult, setInstallResult] = React.useState<DWSInstallState | null>(null)
  const status = dws.data
  const coreHealthy = isDwsCoreHealthy(status)
  const unclearSubscriptions = repairPreview.data?.org_unclear_total ?? 0
  const unauthorizedSubscriptions = repairPreview.data?.cross_org_unauthorized ?? 0
  const needsSubscriptionRepair = unclearSubscriptions + unauthorizedSubscriptions > 0
  const repaired = fixDws.data?.unified_repair
  const issue = status?.version_error ?? status?.auth_error ?? status?.self_error
  const dwsErrorText = issue
    ? [issue.message, issue.hint, issue.action].filter(Boolean).join("\n")
    : dws.isError
      ? (dws.error instanceof Error ? dws.error.message : String(dws.error))
      : ""
  let unavailableStatusText = "DWS 未登录"
  if (status && !status.installed) {
    unavailableStatusText = "DWS 未安装"
  } else if (status && !status.version_ok) {
    unavailableStatusText = `DWS 版本过低（最低 ${status.minimum_version}）`
  } else if (status?.authenticated) {
    unavailableStatusText = "已登录，身份待补全"
  }
  const canInspectAuthorization = !!status?.installed
    && !!status.authenticated
    && !!status.version_ok
    && status.authorization?.login === "ready"


  const handleInstall = () => {
    setInstallResult(null)
    installDws.mutate(undefined, {
      onSuccess: (state) => {
        setInstallResult(state)
        if (state.status === "success") {
          toast.success(`DWS ${state.version} 已安装`)
        } else if (state.status === "failed") {
          errorToast(`DWS 安装失败：${state.error}`)
        } else {
          toast.success("已打开终端安装 DWS")
        }
        void dws.refetch()
      },
      onError: (e) => {
        setInstallResult({ status: "failed", error: e.message })
        errorToast(`DWS 安装失败：${e.message}`)
      },
    })
  }

  const handleFix = () => {
    fixDws.mutate(undefined, {
      onSuccess: (data) => {
        toast.success(data.status === "needs_identity" ? "连接已检查，请补全下方账号身份"
          : data.action === "upgrade" ? "钉钉连接器已升级"
            : "钉钉连接器已检查")
        void dws.refetch()
      },
      onError: (e) => errorToast(`修复失败：${e.message}`),
    })
  }

  const content = (
    <>
      <div className="flex flex-wrap items-center gap-3">
        {status && !coreHealthy && (
          <span className="flex items-center gap-1.5 text-sm text-destructive">
            <XCircle className="h-4 w-4" aria-hidden />
            {unavailableStatusText}
          </span>
        )}
        {dws.isLoading && (
          <span className="text-sm text-text-muted">正在检测…</span>
        )}
      </div>
      {(dws.isError || issue) && (
        <CopyableError
          copyText={dwsErrorText}
          className="mt-2 rounded-md bg-destructive-soft px-3 py-2 text-xs text-destructive"
        >
          {issue?.message ?? (dws.error instanceof Error ? dws.error.message : String(dws.error))}
          {issue?.hint && (
            <>
              <br />
              {issue.hint}
            </>
          )}
          {issue?.action && (
            <>
              <br />
              {issue.action}
            </>
          )}
          {status?.installed && !status.authenticated && (
            <>
              <br />
              请点击上方「登录」，可扫码或打开授权链接，直接恢复 cc-stand 后台使用的登录态。
            </>
          )}
        </CopyableError>
      )}
      {status && !coreHealthy && (
        <div className="mt-3 flex flex-wrap gap-2">
          {!status.installed && (
            <Button size="sm" loading={installDws.isPending} onClick={handleInstall}>
              <Download className="h-3 w-3" aria-hidden />
              {installDws.isPending ? "安装中…" : "一键安装"}
            </Button>
          )}
          {status.installed && status.authenticated && (!status.version_ok || !status.self_ok) && (
            <Button size="sm" loading={fixDws.isPending} onClick={handleFix}>
              <Wrench className="h-3 w-3" aria-hidden />
              {dwsRepairLabel(status)}
            </Button>
          )}
        </div>
      )}
      {status?.installed && status.authenticated && needsSubscriptionRepair && (
        <div className="mt-3 flex flex-wrap items-center justify-between gap-2 text-xs text-text-muted">
          <p>{[
            unclearSubscriptions > 0 && `${unclearSubscriptions} 个对话的组织未确认`,
            unauthorizedSubscriptions > 0 && `${unauthorizedSubscriptions} 个对话缺少跨组织授权`,
          ].filter(Boolean).join("，")}</p>
          {coreHealthy && (
            <Button size="sm" variant="secondary" loading={fixDws.isPending} onClick={handleFix}>
              修复对话连接
            </Button>
          )}
        </div>
      )}
      {installResult && installResult.status !== "opened" && (
        <p className={`mt-2 text-xs ${installResult.status === "success" ? "text-success" : "text-destructive"}`}>
          {installResult.status === "success"
            ? `DWS ${installResult.version} 已安装：${installResult.path}`
            : `DWS 安装失败：${installResult.error ?? "未知错误"}`}
        </p>
      )}
      {fixDws.isPending && (
        <DwsRepairProgress status={status} className="mt-3" />
      )}
      {repaired && !fixDws.isPending && (
        <div className="mt-2 space-y-1 text-xs text-text-muted">
          {repaired.rebound_pending && <p>对话绑定正在后台处理。</p>}
          {repaired.cross_org_applied ? <p>已申请 {repaired.cross_org_applied} 项跨组织权限，请在钉钉确认。</p> : null}
          {!!repaired.manual_required?.length && <p>{repaired.manual_required.length} 个对话需手动处理，见对话页。</p>}
        </div>
      )}
      {status && !coreHealthy && (
        <div className="mt-2 space-y-1 rounded-md bg-surface-muted px-3 py-2 text-xs text-text-muted">
          <p>
            安装命令：<code className="font-mono">{status.install_command}</code>
          </p>
          <p>
            登录命令：<code className="font-mono">{status.login_command}</code>
          </p>
        </div>
      )}
      {needsIdentityRepair(status) && <DwsIdentityRepair status={status} />}
      {canInspectAuthorization && status?.authorization && (
        <DwsAuthorizationCenter onVerified={() => void dws.refetch()} />
      )}
    </>
  )

  const connectorStatus = dws.isLoading ? "检测中"
    : dws.isError ? "检测失败"
      : coreHealthy ? "已连接"
        : status?.authenticated ? "需检查" : "未连接"
  return (
    <Card id="connectors" title="">
      <div className="grid grid-cols-[minmax(0,1fr)_auto_2rem] items-start gap-x-1">
        <button type="button" aria-expanded={connectorExpanded} aria-controls={detailsId}
          onClick={() => setConnectorExpanded((value) => !value)}
          className="col-span-3 col-start-1 row-start-1 grid min-h-8 grid-cols-subgrid items-center rounded-md text-left text-sm">
          <span className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
            <span className="text-sm font-medium text-text-primary">钉钉DWS</span>
            <span className={cn("inline-flex items-center gap-1.5 text-sm", coreHealthy ? "text-success" : dws.isLoading ? "text-text-muted" : "text-destructive")}>
              <span className={cn("size-2 rounded-full", coreHealthy ? "bg-success" : dws.isLoading ? "bg-text-muted" : "bg-destructive")} aria-hidden />
              {connectorStatus}
            </span>
          </span>
          <ChevronDown className={cn("col-start-3 size-4 justify-self-center text-text-muted transition-transform", connectorExpanded && "rotate-180")} aria-hidden />
        </button>
        <div className="relative col-start-2 row-start-1 min-w-0 max-w-full">
          {status?.installed && <DwsDeviceLogin compact label="登录" />}
        </div>
      </div>
      <div id={detailsId} hidden={!connectorExpanded} className="pb-1 pt-3">{content}</div>
    </Card>
  )
}

function DwsAuthorizationCenter({
  onVerified,
}: {
  onVerified: () => void
}) {
  const [authorizationProfile, setAuthorizationProfile] = React.useState<string | null>(null)
  const [deleteProfile, setDeleteProfile] = React.useState<string | null>(null)
  const [confirmed, setConfirmed] = React.useState(false)
  const [deleteConfirmed, setDeleteConfirmed] = React.useState(false)
  const [lastGrant, setLastGrant] = React.useState<DWSAuthorizationGrantResponse | null>(null)
  const authorization = useDwsAuthorization(true)
  const grant = useGrantDwsAuthorization()
  const removeProfile = useDeleteDwsProfile()
  const details = authorization.data
  const profiles = (details?.profiles ?? []).map((profile) => ({
    ...profile,
    account: profile.account || "账号名称不可用",
    status: profile.status || "active",
    active: profile.active ?? true,
    exact_profile: profile.exact_profile ?? profile.profile.includes(":"),
    deletable: profile.deletable ?? false,
    referenced_subscriptions: profile.referenced_subscriptions ?? 0,
    items: profile.items ?? [],
    selected_scopes: profile.selected_scopes ?? [],
    skipped_scopes: profile.skipped_scopes ?? [],
    pending_scopes: profile.pending_scopes ?? [],
  }))

  const submitGrant = (profile: string) => {
    if (!confirmed) return
    grant.mutate({
      profile,
      grant_type: "permanent",
      confirmed: true,
    }, {
      onSuccess: (data) => {
        setLastGrant(data)
        setConfirmed(false)
        setAuthorizationProfile(null)
        if (data.status === "pending") {
          toast.success("授权请求已创建；请在 DWS 授权页面继续")
        } else if (data.status === "completed") {
          toast.success("DWS 推荐能力授权已提交")
          onVerified()
        } else {
          errorToast("DWS 行为授权失败，请查看结果后重试")
        }
      },
      onError: (error) => errorToast(`授权失败：${error.message}`),
    })
  }

  const submitDelete = (profile: string) => {
    if (!deleteConfirmed) return
    removeProfile.mutate({ profile, confirmed: true }, {
      onSuccess: () => {
        setDeleteProfile(null)
        setDeleteConfirmed(false)
        toast.success("DWS profile 已删除")
        onVerified()
      },
      onError: (error) => errorToast(`删除失败：${error.message}`),
    })
  }

  return (
    <div className="mt-1">
      {authorization.isLoading && <p className="mt-3 text-sm text-text-muted">正在读取账号…</p>}
      {authorization.isError && (
        <CopyableError
          copyText={authorization.error instanceof Error ? authorization.error.message : String(authorization.error)}
          className="mt-3 rounded-md bg-destructive-soft px-3 py-2 text-xs text-destructive"
        >
          {authorization.error instanceof Error ? authorization.error.message : String(authorization.error)}
        </CopyableError>
      )}

      {!authorization.isLoading && profiles.length === 0 && (
        <p className="mt-3 text-sm text-text-muted">暂无已连接账号。</p>
      )}

      <div role="list" aria-label="DWS profiles" className="space-y-2">
        {profiles.map((profile) => {
          const granting = authorizationProfile === profile.profile
          const deleting = deleteProfile === profile.profile
          const result = lastGrant?.results.find((item) => item.profile === profile.profile)
          const deleteButton = (
            <Button
              variant="ghost"
              className="size-8 text-text-muted/70 hover:text-destructive"
              size="icon"
              aria-label={`删除账号 ${profile.account}`}
              title="删除账号"
              disabled={!profile.deletable}
              onClick={() => {
                setDeleteProfile(deleting ? null : profile.profile)
                setAuthorizationProfile(null)
                setConfirmed(false)
                setDeleteConfirmed(false)
              }}
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden />
            </Button>
          )
          return (
            <section key={profile.profile} role="listitem" className="py-3 first:pt-0 last:pb-0">
              <div className="flex flex-wrap items-center gap-2">
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
                    <h3 className="text-sm font-medium text-text-primary">{profile.account}</h3>
                    <span className="text-xs text-text-muted">{profile.organization}</span>
                    {!profile.active && <Badge className="bg-warning-soft text-warning">{profile.status === "expired" ? "已失效" : profile.status}</Badge>}
                  </div>
                </div>
                <Button
                  variant="ghost"
                  className="font-normal text-text-muted"
                  size="sm"
                  disabled={!profile.active || !profile.exact_profile}
                  onClick={() => {
                    setAuthorizationProfile(granting ? null : profile.profile)
                    setDeleteProfile(null)
                    setConfirmed(false)
                    setDeleteConfirmed(false)
                  }}
                >
                  申请授权
                </Button>
                {profile.referenced_subscriptions > 0 ? (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <span
                        tabIndex={0}
                        className="inline-flex cursor-not-allowed"
                        aria-label={`删除不可用：仍被 ${profile.referenced_subscriptions} 个对话使用`}
                      >
                        {deleteButton}
                      </span>
                    </TooltipTrigger>
                    <TooltipContent side="top">
                      仍被 {profile.referenced_subscriptions} 个对话使用
                    </TooltipContent>
                  </Tooltip>
                ) : deleteButton}
              </div>
              {granting && (
                <div className="mt-3 space-y-3 rounded-md bg-warning-soft px-3 py-3 text-xs text-text-secondary">
                  <div role="note" aria-label="授权风险说明" className="flex items-start gap-2">
                    <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-warning" aria-hidden />
                    <p>
                      <span className="font-medium text-text-primary">授权风险说明：</span>
                      本操作不预先检测或展示具体 scope；DWS 将按当前服务端推荐计划授予该 profile 的全部长期授权，可能读取、创建或修改相关业务数据。请确认账号、组织策略和数据合规要求，并持续监控、合理约束 Agent 行为，避免未经确认或超出预期的操作。cc-stand 不保存 DWS 凭证。
                    </p>
                  </div>
                  <code aria-label={`授权命令 ${profile.profile}`} className="block break-all font-mono text-[11px] text-text-muted">
                    {dwsRecommendedAuthorizationCommand(profile.profile)}
                  </code>
                  <label className="flex items-start gap-2">
                    <input
                      type="checkbox"
                      checked={confirmed}
                      onChange={(event) => setConfirmed(event.target.checked)}
                      className="mt-0.5"
                    />
                    <span>我已阅读风险说明，并确认授权该 profile 当前服务端推荐的全部长期能力。</span>
                  </label>
                  <div className="flex justify-end gap-2">
                    <Button variant="secondary" size="sm" onClick={() => { setAuthorizationProfile(null); setConfirmed(false) }}>取消</Button>
                    <Button size="sm" disabled={!confirmed} loading={grant.isPending} onClick={() => submitGrant(profile.profile)}>
                      确认并授权
                    </Button>
                  </div>
                </div>
              )}

              {deleting && (
                <div className="mt-3 space-y-3 rounded-md bg-destructive-soft px-3 py-3 text-xs text-text-secondary">
                  <p>删除后，{profile.organization} · {profile.account} 的本地 DWS 登录态会被清除；cc-stand 不会删除本地消息或自动改绑对话。</p>
                  <code aria-label={`删除命令 ${profile.profile}`} className="block break-all font-mono text-[11px] text-text-muted">
                    {dwsDeleteProfileCommand(profile.profile)}
                  </code>
                  <label className="flex items-start gap-2">
                    <input
                      type="checkbox"
                      checked={deleteConfirmed}
                      onChange={(event) => setDeleteConfirmed(event.target.checked)}
                      className="mt-0.5"
                    />
                    <span>我确认删除这个 DWS profile。</span>
                  </label>
                  <div className="flex justify-end gap-2">
                    <Button variant="secondary" size="sm" onClick={() => { setDeleteProfile(null); setDeleteConfirmed(false) }}>取消</Button>
                    <Button variant="destructive" size="sm" disabled={!deleteConfirmed} loading={removeProfile.isPending} onClick={() => submitDelete(profile.profile)}>
                      确认删除
                    </Button>
                  </div>
                </div>
              )}

              {result && (result.authorization_url || result.status === "failed") && (
                <div className="mt-2 flex flex-wrap items-center gap-2 text-xs text-text-secondary">
                  <span>{result.message || result.status}</span>
                  {result.authorization_url && (
                    <a href={result.authorization_url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-primary hover:underline">
                      打开授权页面
                      <ExternalLink className="h-3 w-3" aria-hidden />
                    </a>
                  )}
                </div>
              )}
            </section>
          )
        })}
      </div>
    </div>
  )
}

function dwsRecommendedAuthorizationCommand(profile: string): string {
  return ["dws", "pat", "chmod", "--recommend", "--grant-type", "permanent", "--yes", "--format", "json", "--profile", profile]
    .map(quoteDwsCommandArgument)
    .join(" ")
}

function dwsDeleteProfileCommand(profile: string): string {
  return ["dws", "auth", "logout", "--yes", "--format", "json", "--profile", profile]
    .map(quoteDwsCommandArgument)
    .join(" ")
}

function quoteDwsCommandArgument(value: string): string {
  if (/^[A-Za-z0-9._:@/+\-]+$/.test(value)) return value
  return `'${value.replaceAll("'", `'"'"'`)}'`
}

export function AgentsConfigCard() {
  const defaultFieldId = React.useId()
  const config = useConfig()
  const status = useStatus()
  const updateConfig = useUpdateConfig()
  // 要知道哪些 Stand 还在用某个 Agent 配置
  const stands = useStands()
  const agentTypes = React.useMemo(() => {
    const set = new Set(status.data?.registered_agents ?? [])
    return [...set].sort()
  }, [status.data])
  const agentNames = React.useMemo(
    () => Object.keys(config.data?.agents ?? {}).sort(),
    [config.data],
  )
  const [requestedName, setSelected] = React.useState("")
  const selected = requestedName && config.data?.agents?.[requestedName] ? requestedName : agentNames[0] ?? ""
  const [form, setForm] = React.useState<AgentForm | null>(null)
  const [formName, setFormName] = React.useState("")
  const [confirmDelete, setConfirmDelete] = React.useState(false)
  const [renaming, setRenaming] = React.useState(false)
  const [renameInput, setRenameInput] = React.useState("")
  const [renameWidth, setRenameWidth] = React.useState<number>()

  React.useEffect(() => {
    if (!config.data) return
    setForm(agentToForm(config.data.agents?.[selected]))
    setFormName(selected)
  }, [config.data, selected])

  // 切换选中的 agent 时，收起未确认的删除 / 重命名操作，避免跨 agent 误触。
  React.useEffect(() => {
    setConfirmDelete(false)
  }, [selected])

  const defaultProxy = config.data?.default_proxy_agent || "subscription_proxy"
  const defaultExecution = config.data?.default_execution_agent || "execution"
  const isBuiltinMatcher = selected === semanticMatcher
  const workerNames = agentNames.filter(name => isWorkerProfile(name, config.data?.agents[name]?.type))
  const matcherChoices = [semanticMatcher, ...agentNames.filter(name => name !== semanticMatcher && supportsSmartMatching(config.data?.agents[name]?.type))]
  const isGlobalDefault = selected === defaultProxy || selected === defaultExecution || selected === config.data?.default_router_agent
  const referencingStand = stands.find(({ proxyAgent, executionAgent }) =>
    proxyAgent === selected || executionAgent === selected,
  )

  const isBuiltinTemplate =
    selected === "subscription_proxy" || selected === "execution" || isBuiltinMatcher

  const referencingSubs = React.useMemo(() => {
    if (!config.data || !selected) return [] as string[]
    return (config.data.subscriptions ?? [])
      .filter(
        (sub) =>
          sub.proxy_agent === selected || sub.execution_agent === selected,
      )
      .map((sub) => sub.name || sub.id)
  }, [config.data, selected])

  // a2a.backend_agent 同样按 key 名引用 agents map。删除/重命名时若不检查，
  // A2A 桥接会静默指向不存在的 agent。这里单独暴露给护栏使用，方便区分文案。
  const isReferencedByA2A = React.useMemo(() => {
    if (!config.data || !selected) return false
    return config.data.a2a?.backend_agent === selected
  }, [config.data, selected])

  // 删除与重命名共享同一套护栏：内置模板改动会破坏订阅缺省引用；
  // 订阅或 A2A 桥接显式引用时，任何 key 变动都会让上游指向不存在的 agent。
  const keyChangeBlockedReason = React.useMemo(() => {
    if (!selected) return "先选中一个 agent"
    if (isBuiltinTemplate)
      return "内置模板可修改配置，不能删除或重命名。"
    if (isGlobalDefault) return "该 Profile 正在作为全局默认，请先选择其他默认 Profile。"
    if (referencingStand) return `${referencingStand.name} 正在使用此 Agent，请先在 Stand 中切换。`
    if (referencingSubs.length > 0) {
      const preview = referencingSubs.slice(0, 3).join("、")
      const more = referencingSubs.length > 3 ? ` 等 ${referencingSubs.length} 个对话` : ""
      return `${preview}${more}仍显式引用该 agent，请先在对话里改成其他 agent 再修改。`
    }
    if (isReferencedByA2A) {
      return `a2a.backend_agent 仍显式引用该 agent，请先在 A2A 配置里改成其他 agent 再修改。`
    }
    return ""
  }, [selected, isBuiltinTemplate, isGlobalDefault, referencingStand, referencingSubs, isReferencedByA2A])

  const canModifyKey = !!selected && keyChangeBlockedReason === ""

  const canUseAPI = (isBuiltinMatcher || !isBuiltinTemplate) && selected !== defaultProxy && selected !== defaultExecution
    && !referencingStand && !referencingSubs.length && !isReferencedByA2A
  const isAPI = form?.type === apiOnly
  const protocol = routerProtocols.find(item => item.value === form?.api_protocol) ?? routerProtocols[0]
  const savedProfile = config.data?.agents[selected]
  const keepKey = savedProfile?.type === apiOnly && savedProfile.base_url === form?.base_url?.trim()
  const incompleteAPI = isAPI && (!form.model.trim() || !form.base_url?.trim() || (!keepKey && !form.api_key?.trim()))
  const availableTypes = isBuiltinMatcher || selected === config.data?.default_router_agent
    ? agentTypes.filter(supportsSmartMatching) : agentTypes
  const trimmedNewName = renameInput.trim()
  const renameInputInvalid = React.useMemo(() => {
    if (!renaming) return ""
    if (!trimmedNewName) return "名称不能为空"
    if (!/^[A-Za-z_][A-Za-z0-9_-]*$/.test(trimmedNewName))
      return "只允许字母、数字、下划线、连字符，且必须以字母或下划线开头"
    if (trimmedNewName === selected) return "" // 允许保留原名以便直接取消
    if (
      trimmedNewName === "subscription_proxy" ||
      trimmedNewName === "execution" ||
      trimmedNewName === semanticMatcher
    )
      return "不能使用内置模板名"
    if (config.data?.agents?.[trimmedNewName]) return "已存在同名 agent"
    return ""
  }, [renaming, trimmedNewName, selected, config.data])
  const renameSubmitDisabled =
    !canModifyKey ||
    !!renameInputInvalid ||
    trimmedNewName === selected ||
    updateConfig.isPending

  const dirty = React.useMemo(() => {
    if (!config.data || !form || formName !== selected) return false
    return JSON.stringify(agentToForm(config.data.agents[selected])) !== JSON.stringify(form)
  }, [config.data, form, formName, selected])

  const setDefault = (role: "proxy" | "execution" | "router", name: string) => {
    if (!config.data || !name || dirty) return
    const next = cloneConfig(config.data)
    const key = `default_${role}_agent` as const
    next[key] = name
    updateConfig.mutate(next, {
      onSuccess: (saved) => {
        if (saved[key] !== name) {
          errorToast("当前服务未保存全局默认，请更新服务后重试")
          return
        }
        toast.success("全局默认已更新")
      },
      onError: (e) => errorToast(`设置默认失败：${e.message}`),
    })
  }

  const addAgent = () => {
    if (!config.data) return
    const base = "custom_runtime"
    let index = 1
    let name = base
    while (config.data.agents[name]) {
      index += 1
      name = `${base}_${index}`
    }
    const next = cloneConfig(config.data)
    next.agents[name] = {
      type: agentTypes[0] ?? "codex",
      work_dir: "",
      permission_mode: "",
      system_prompt: "",
      model: "",
      options: {},
    }
    updateConfig.mutate(next, {
      onSuccess: () => {
        setSelected(name)
        toast.success("Agent 已创建")
      },
      onError: (e) => errorToast(`创建失败：${e.message}`),
    })
  }

  const removeAgent = () => {
    if (!config.data || !selected || !canModifyKey) return
    const target = selected
    const next = cloneConfig(config.data)
    delete next.agents[target]
    const remaining = Object.keys(next.agents).sort()
    updateConfig.mutate(next, {
      onSuccess: () => {
        setSelected(remaining[0] ?? "")
        setConfirmDelete(false)
        toast.success(`Agent "${target}" 已删除`)
      },
      onError: (e) => errorToast(`删除失败：${e.message}`),
    })
  }

  const renameAgent = () => {
    if (!config.data || !selected || !canModifyKey) return
    const newName = trimmedNewName
    if (!newName || newName === selected || renameInputInvalid) return
    const oldName = selected
    const next = cloneConfig(config.data)
    // 保留原字段顺序：先按原顺序遍历，命中旧 key 写入新 key。
    const rebuilt: Record<string, AgentConfig> = {}
    for (const [key, value] of Object.entries(next.agents)) {
      if (key === oldName) rebuilt[newName] = value
      else rebuilt[key] = value
    }
    next.agents = rebuilt
    updateConfig.mutate(next, {
      onSuccess: () => {
        setSelected(newName)
        setRenaming(false)
        setRenameInput("")
        toast.success(`Agent 已重命名为 "${newName}"`)
      },
      onError: (e) => errorToast(`重命名失败：${e.message}`),
    })
  }

  const save = () => {
    if (!config.data || !form) return
    const next = cloneConfig(config.data)
    if (selected) {
      next.agents[selected] = isAPI ? {
        type: apiOnly, api_protocol: protocol.value, model: form.model.trim(), base_url: form.base_url?.trim(),
        api_key: form.api_key?.trim(), work_dir: "", system_prompt: "", permission_mode: "", options: {},
      } : {
        type: form.type.trim(),
        work_dir: form.work_dir.trim(),
        permission_mode: form.permission_mode.trim(),
        system_prompt: form.system_prompt,
        model: form.type.trim().toLowerCase() === "deepseek" ? form.model : form.model.trim(),
        options: form.options,
      }
    }
    updateConfig.mutate(next, {
      onSuccess: saved => {
        // 仅更新密钥时，脱敏后的配置可能没有变化，须主动清空输入。
        if (isAPI) setForm(current => current === form ? agentToForm(saved.agents[selected]) : current)
        toast.success("配置已保存，之后的处理按新配置来")
      },
      onError: (e) => errorToast(`保存失败：${e.message}`),
    })
  }

  return (
    <Card
      id="agent-profiles"
      title=""
    >
      {config.isLoading && (
        <p className="text-xs text-text-muted">加载配置中…</p>
      )}
      {config.isError && (
        <CopyableError
          copyText={`配置加载失败：${config.error.message}`}
          className="rounded-md bg-destructive-soft px-3 py-2 text-xs text-destructive"
        >
          配置加载失败:{config.error.message}
        </CopyableError>
      )}
      {config.data && (
        <fieldset className="mb-6 min-w-0 space-y-3">
          <legend className="text-sm font-medium text-text-primary">全局默认</legend>
          <div className="grid gap-3 sm:grid-cols-3">
            {([
              ["proxy", "消息处理", defaultProxy, workerNames],
              ["execution", "任务执行", defaultExecution, workerNames],
              ["router", "语义匹配", config.data.default_router_agent || semanticMatcher, matcherChoices],
            ] as const).map(([role, label, value, choices]) => {
              const id = `${defaultFieldId}-${role}`
              return (
                <div key={role} className="min-w-0 space-y-1.5">
                  <label htmlFor={id} className="text-xs font-medium text-text-secondary">{label}</label>
                  <ComboboxSelect id={id} value={value} entries={choices.map((name) => ({ value: name }))}
                    disabled={!choices.length || dirty || updateConfig.isPending}
                    renderButton={() => value || "选择 Agent"}
                    renderEntry={(entry) => entry.value}
                    onChange={(name) => { if (name !== value) setDefault(role, name) }} />
                </div>
              )
            })}
          </div>
          {hasSmartMatcher(config.data)
            ? <p className="text-xs text-text-muted">根据自然语言描述，判断哪些消息需要 Stand 处理。</p>
            : <p role="alert" className="text-xs text-destructive">语义匹配支持「仅 API」、Codex、Claude Code 和 Pi，请选择对应配置。</p>}
          {dirty && <p className="text-xs text-text-muted">保存当前修改后，可以切换全局默认。</p>}
        </fieldset>
      )}
      {config.data && (
        <div className="grid gap-4">
          <h3 className="text-sm font-medium text-text-primary">Agent 配置</h3>
          <div className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2">
            <div className="flex min-w-0 gap-2 overflow-x-auto">
              {agentNames.map((name) => (
                <div key={name} className="flex shrink-0 items-center">
                {renaming && selected === name ? (
                <Input autoFocus aria-label="Agent 名称" value={renameInput}
                  className="h-9 min-w-0 shrink-0 px-3 text-sm font-medium"
                  style={{ width: renameWidth }} disabled={updateConfig.isPending}
                  onFocus={(event) => event.target.select()}
                  onChange={(event) => setRenameInput(event.target.value)}
                  onBlur={() => { if (!updateConfig.isPending) setRenaming(false) }}
                  onKeyDown={(event) => {
                    if (isIMEComposing(event)) return
                    if (event.key === "Escape") { event.preventDefault(); setRenaming(false) }
                    if (event.key === "Enter") {
                      event.preventDefault()
                      if (!renameSubmitDisabled) renameAgent()
                    }
                  }} />
              ) : (
                <button
                  key={name}
                  type="button"
                  aria-pressed={selected === name}
                  onClick={() => {
                    if (name !== selected) {
                      setRenaming(false)
                      setRenameInput("")
                    }
                    setSelected(name)
                  }}
                  onDoubleClick={(event) => {
                    if (!canModifyKey || dirty) {
                      errorToast(dirty ? "请先保存当前修改" : keyChangeBlockedReason)
                      return
                    }
                    setRenameWidth(event.currentTarget.getBoundingClientRect().width)
                    setRenameInput(name)
                    setRenaming(true)
                    setConfirmDelete(false)
                  }}
                  onKeyDown={(event) => {
                    if (event.key === "F2" && canModifyKey && !dirty) {
                      event.preventDefault()
                      setRenameWidth(event.currentTarget.getBoundingClientRect().width)
                      setRenameInput(name)
                      setRenaming(true)
                      setConfirmDelete(false)
                    }
                  }}
                  className={cn(
                    "flex max-w-full cursor-pointer justify-center gap-1.5 rounded-md px-3 text-left transition-colors",
                    "min-h-9 shrink-0 items-center",
                    selected === name
                      ? "border-primary/40 bg-primary-soft text-primary"
                      : "border-transparent bg-surface text-text-secondary hover:bg-surface-muted hover:text-text-primary",
                  )}
                >
                  <span className="max-w-full truncate text-sm font-medium">
                    {name}
                  </span>
                </button>
                )}
                </div>
              ))}
            </div>
            <div className="ml-auto flex shrink-0 items-center gap-1">

            <Button variant="ghost" size="icon" aria-label="新建 Agent" title="新建 Agent"
              loading={updateConfig.isPending && !dirty} onClick={addAgent}>
              {(!updateConfig.isPending || dirty) && <Plus className="size-4" aria-hidden />}
            </Button>
            </div>
          </div>

          {renaming && renameInputInvalid && <p className="text-xs text-destructive">{renameInputInvalid}</p>}
          {form && (
            <div className="min-w-0 space-y-5 pt-2">
              {confirmDelete && selected && canModifyKey && (
                <div className="space-y-2 rounded-md bg-destructive-soft p-2.5">
                  <p className="text-xs text-destructive">
                    删除 agent <code className="font-mono">{selected}</code> 后，任何未显式改到其他 agent 的对话会回退到 <code className="font-mono">subscription_proxy</code> / <code className="font-mono">execution</code>。确认删除？
                  </p>
                  <div className="flex gap-2">
                    <Button
                      size="sm"
                      variant="destructive"
                      loading={updateConfig.isPending}
                      onClick={removeAgent}
                    >
                      确认删除
                    </Button>
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={updateConfig.isPending}
                      onClick={() => setConfirmDelete(false)}
                    >
                      取消
                    </Button>
                  </div>
                </div>
              )}

              {selected && (
                <div className="grid gap-x-6 gap-y-4 sm:grid-cols-2">
                  <Field label="Agent 类型"
                    className="min-w-0 space-y-1.5">
                    <AgentTemplateSelect
                      id="agent-type"
                      value={form.type}
                      options={canUseAPI ? [...availableTypes, apiOnly] : availableTypes}
                      disabled={updateConfig.isPending}
                      onChange={(type) => {
                        if (type !== form.type) setForm({ ...form, type, model: "", api_protocol: undefined, base_url: undefined, api_key: undefined })
                      }}
                    />
                  </Field>
                  {isAPI ? <>
                    <Field label="接口协议" className="min-w-0 space-y-1.5">
                      <ComboboxSelect id="router-protocol" entries={[...routerProtocols]} value={protocol.value}
                        disabled={updateConfig.isPending} renderButton={() => protocol.label} renderEntry={entry => entry.label}
                        onChange={value => {
                          const picked = routerProtocols.find(item => item.value === value)
                          if (picked) setForm({ ...form, api_protocol: picked.value })
                        }} />
                    </Field>
                    <Field label="Base URL" className="min-w-0 space-y-1.5 sm:col-span-2">
                      <Input type="url" required value={form.base_url ?? ""} placeholder={protocol.placeholder}
                        onChange={e => setForm({ ...form, base_url: e.target.value })} />
                    </Field>
                    <Field label="模型名称" className="min-w-0 space-y-1.5">
                      <Input value={form.model} placeholder="输入模型 ID" required
                        onChange={e => setForm({ ...form, model: e.target.value })} />
                    </Field>
                    <Field label="API Key" className="min-w-0 space-y-1.5">
                      <Input type="password" autoComplete="new-password" value={form.api_key ?? ""} required={!keepKey}
                        placeholder={keepKey ? "已保存，留空不变" : "输入 API Key"}
                        onChange={e => setForm({ ...form, api_key: e.target.value })} />
                    </Field>
                    <p className="text-xs text-text-muted sm:col-span-2">语义匹配会把消息和近期对话发给此模型。</p>
                  </> : <Field label="模型" className="min-w-0 space-y-1.5">
                    <AgentModelSelect
                      id="agent-model"
                      agentType={form.type}
                      value={form.model}
                      disabled={updateConfig.isPending}
                      onChange={(model) => setForm({ ...form, model })}
                    />
                  </Field>}
                  {!isBuiltinMatcher && !isAPI && <Field label="权限模式" className="min-w-0 space-y-1.5">
                    <Input
                      value={form.permission_mode}
                      onChange={(e) => setForm({ ...form, permission_mode: e.target.value })}
                      placeholder="留空使用 agent 默认权限"
                    />
                  </Field>}
                </div>
              )}
              <div className="flex items-center justify-end gap-2 pt-1">
                {selected && (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <span>
                        <Button variant="ghost" size="sm"
                          className="text-text-muted hover:text-destructive"
                          disabled={!canModifyKey || updateConfig.isPending}
                          onClick={() => { setConfirmDelete(true); setRenaming(false) }}>
                          <Trash2 className="size-3.5" aria-hidden />
                          删除
                        </Button>
                      </span>
                    </TooltipTrigger>
                    {keyChangeBlockedReason && <TooltipContent>{keyChangeBlockedReason}</TooltipContent>}
                  </Tooltip>
                )}
                <Button size="sm" loading={updateConfig.isPending} disabled={!dirty || incompleteAPI} onClick={save}>
                  <Save className="h-3 w-3" aria-hidden />
                  保存
                </Button>
              </div>
            </div>
          )}
        </div>
      )}
    </Card>
  )
}

function Field({
  label,
  tooltip,
  className,
  children,
}: {
  label: string
  tooltip?: React.ReactNode
  className?: string
  children: React.ReactNode
}) {
  const generatedId = React.useId()
  const child = React.isValidElement<{ id?: string }>(children) ? children : null
  const controlId = child?.props.id ?? generatedId
  return (
    <div className={cn("block space-y-1", className)}>
      <span className="inline-flex items-center gap-1 text-xs font-medium text-text-secondary">
        <label htmlFor={controlId}>{label}</label>
        {tooltip && (
          <Tooltip>
            <TooltipTrigger asChild onClick={(e) => e.preventDefault()}>
              <CircleHelp className="h-3.5 w-3.5 cursor-help text-text-muted/60" />
            </TooltipTrigger>
            <TooltipContent side="top" className="max-w-xs">
              {tooltip}
            </TooltipContent>
          </Tooltip>
        )}
      </span>
      {child ? React.cloneElement(child, { id: controlId }) : children}
    </div>
  )
}

function agentToForm(agent: AgentConfig | undefined): AgentForm {
  return {
    ...(agent?.type === apiOnly ? { api_protocol: agent.api_protocol ?? "openai", base_url: agent.base_url ?? "" } : {}),
    type: String(agent?.type ?? ""),
    work_dir: String(agent?.work_dir ?? ""),
    permission_mode: String(agent?.permission_mode ?? ""),
    system_prompt: String(agent?.system_prompt ?? ""),
    model: String(agent?.model ?? ""),
    options: agent?.options ?? {},
  }
}

function cloneConfig(config: Config): Config {
  return {
    ...config,
    prompt_profile: config.prompt_profile ? { ...config.prompt_profile } : undefined,
    runtime: { ...config.runtime },
    agents: Object.fromEntries(
      Object.entries(config.agents ?? {}).map(([name, agent]) => [
        name,
        {
          ...agent,
          options: { ...(agent.options ?? {}) },
        },
      ]),
    ),
    platforms: { ...config.platforms },
    subscriptions: (config.subscriptions ?? []).map((subscription) => ({
      ...subscription,
      prompt_profile: subscription.prompt_profile
        ? { ...subscription.prompt_profile }
        : undefined,
    })),
    notifications: { ...(config.notifications ?? {}) },
  }
}

/** 外观：导航放在哪、气泡里的处理过程默认收起还是展开；都存在本机，只改显示 */
function AppearanceCard() {
  const rail = useNavLayout((state) => state.rail)
  const setRail = useNavLayout((state) => state.setRail)
  const expanded = useProcessView((state) => state.expanded)
  const setExpanded = useProcessView((state) => state.setExpanded)
  // 和通知、署名等设置同一种行：左边名字和一句说明，右边控件，行间一条细线
  return (
    <div className="divide-y divide-border/60">
      <SettingRow label="导航位置" description="主导航放在顶部还是左侧">
        <Segmented aria-label="导航位置" value={rail ? "rail" : "top"} onChange={(value) => setRail(value === "rail")}
          options={[{ value: "top", label: "顶部" }, { value: "rail", label: "左侧" }]} />
      </SettingRow>
      <SettingRow label="处理过程" description="Stand 回复里的处理过程默认收起还是展开">
        <Segmented aria-label="处理过程" value={expanded ? "expanded" : "collapsed"} onChange={(value) => setExpanded(value === "expanded")}
          options={[{ value: "collapsed", label: "收起" }, { value: "expanded", label: "展开" }]} />
      </SettingRow>
    </div>
  )
}

function SettingRow({ label, description, children }: { label: string; description?: string; children: React.ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-4 py-3 first:pt-0">
      <div className="min-w-0">
        <p className="text-sm font-medium">{label}</p>
        {description && <p className="mt-0.5 text-xs text-text-muted">{description}</p>}
      </div>
      <div className="shrink-0">{children}</div>
    </div>
  )
}

/** 存储：数据都在本机这个目录里 */
function StorageCard() {
  const status = useStatus()
  const dir = status.data?.data_dir
  const openDataDir = () => api.post("/api/data-dir/open").catch((error: unknown) => errorToast(error instanceof Error ? error.message : "打不开数据目录"))
  return (
    <div className="divide-y divide-border/60">
      <SettingRow label="数据目录" description={dir || "读取中…"}>
        <Button variant="secondary" size="sm" disabled={!dir} onClick={() => void openDataDir()}>
          <FolderOpen className="size-3.5" aria-hidden />打开文件夹
        </Button>
      </SettingRow>
    </div>
  )
}
