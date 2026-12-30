import * as React from "react"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"
import {
  AlertTriangle,
  ArrowRightLeft,
  ArrowUpCircle,
  BriefcaseBusiness,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  CircleHelp,
  Copy,
  Code2,
  Download,
  ExternalLink,
  FolderOpen,
  Plus,
  RefreshCw,
  RotateCcw,
  Pencil,
  Save,
  ShieldCheck,
  Trash2,
  Terminal,
  Wrench,
  Users,
  XCircle,
} from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import { isIMEComposing } from "@/lib/ime"
import { dwsRepairLabel, isDwsCoreHealthy } from "@/lib/dws-health"
import { demoAwareFetch, isDemoMode } from "@/demo/transport"
import { isRoadmapMode } from "@/demo/roadmap/mode"
import { useStands } from "@/demo/roadmap/session-triggers/api"
import { useRoadmapDebug, useRoadmapNav, type Stand } from "@/demo/roadmap/session-triggers/stands"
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
  usePromptPreview,
  usePromptProfiles,
  useRepairPreview,
  useSessionShortcuts,
  useOpenSessionTerminal,
  useStatus,
  useSubscriptions,
  useUpdateConfig,
  useGlobalSettings,
  useUpdateGlobalSettings,
} from "@/api/queries"
import { desktopBridge } from "@/lib/desktop-bridge"
import { SEND_POLICY_OPTIONS } from "@/lib/labels"
import { cn } from "@/lib/utils"
import { copyToClipboard } from "@/lib/clipboard"
import { buildPromptProfileSource } from "@/lib/prompt-profile"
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
import { FullscreenRuleEditor } from "@/components/fullscreen-rule-editor"
import { Input, Textarea } from "@/components/ui/input"
import { Segmented } from "@/components/ui/segmented"
import { Switch } from "@/components/ui/switch"
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"
import type {
  AgentConfig,
  Config,
  DefaultSubscriptionRule,
  DWSAuthorizationGrantResponse,
  DWSInstallState,
  FirstMatch,
  PromptProfile,
  PromptRole,
  SendPolicy,
} from "@/types/api"

type AgentForm = AgentConfig
export type SettingsSection = "daemon" | "connectors" | "notifications" | "about"
const SETTINGS_TABS = [
  { id: "connectors", label: "服务与连接" },
  { id: "agents", label: "Agent" },
  { id: "notifications", label: "通知" },
  { id: "signature", label: "署名" },
  { id: "debug", label: "调试" },
  { id: "about", label: "关于" },
] as const
type SettingsTab = (typeof SETTINGS_TABS)[number]["id"]

export function SettingsPage({ embedded = false, initialSection }: { embedded?: boolean; initialSection?: SettingsSection } = {}) {
  const roadmap = isDemoMode && isRoadmapMode()
  const version = useVersionStatus()
  const tabId = React.useId()
  const [activeTab, setActiveTab] = React.useState<SettingsTab>(initialSection === "daemon" ? "connectors" : initialSection ?? "connectors")
  const content = React.useRef<HTMLDivElement>(null)
  React.useEffect(() => {
    if (!initialSection) return
    if (roadmap) setActiveTab(initialSection === "daemon" ? "connectors" : initialSection)
    else content.current?.querySelector(`#${initialSection}`)?.scrollIntoView({ block: "start" })
  }, [initialSection, roadmap])

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-background">
      <div className={cn("flex shrink-0 items-center gap-2 px-5 py-4 sm:px-6", embedded && "pr-14 sm:pr-14")}>
        <h1 className="text-xl font-medium leading-7">全局设置</h1>
      </div>
      {roadmap ? (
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
                  <DwsCard roadmap expanded />
                </div>}
                {id === "agents" && <AgentsConfigCard roadmap />}
                {id === "notifications" && <NotificationSettings />}
                {id === "signature" && <ReplyDisclaimerCard />}
                {id === "debug" && <RoadmapDebugCard />}
                {id === "about" && <div className="space-y-4">
                  <h2 className="text-sm font-medium text-text-primary">关于 cc-stand</h2>
                  <ServiceInfoCard showTitle={false} />
                </div>}
              </div>
            ))}
          </div>
        </div>
      ) : (
      <div className="min-h-0 flex-1 overflow-y-auto">
      <div ref={content} className="mx-auto max-w-5xl space-y-8 px-5 pb-10 pt-2 sm:px-6">
        <ConfigConflictBanner />
        <DaemonCard />
        <DwsCard roadmap={roadmap} expanded={initialSection === "connectors"} />
        {/* 路线图：消息轮询间隔从默认规则页挪回这里，挨着钉钉连接 */}
        {roadmap && <MessagePollingInterval />}
        {roadmap && <AgentsConfigCard roadmap />}
        {!roadmap && (
          <>
            <DefaultSubscriptionsCard />
            <CrossSubscriptionCoordinationCard />
          </>
        )}
        <Card id="notifications" title="">
          <NotificationSettings />
        </Card>
        {/* inline events 已作为唯一模式，不再需要开关 */}
        {!roadmap && (
          <>
            <PromptProfileCard />
            <AgentsConfigCard />
            <SessionsCard />
          </>
        )}
        <ReplyDisclaimerCard />
      </div>
      </div>
      )}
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

export function ServiceInfoCard({ showTitle = true }: { showTitle?: boolean } = {}) {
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
    ["数据目录", status.data?.data_dir || "-"],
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
    <Card
      title={showTitle ? "服务信息" : ""}
    >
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
              <div className="prose prose-neutral mt-1 max-h-48 max-w-none overflow-auto text-xs leading-5 prose-p:my-1 prose-ol:my-1 prose-ol:pl-5 prose-li:my-0.5">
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
      const res = await demoAwareFetch("/api/status", { cache: "no-store" })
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

const FIRST_MATCH_OPTIONS: { value: FirstMatch; label: string }[] = [
  { value: "create_and_process", label: "创建并处理" },
  { value: "create_passive", label: "仅创建" },
]

const DEFAULT_DEFAULT_SUBSCRIPTIONS = {
  direct: {
    enabled: true,
    first_match: "create_and_process" as FirstMatch,
    send_policy: "approval" as SendPolicy,
    reply_rules: "",
  },
  group_mentions: {
    enabled: true,
    first_match: "create_and_process" as FirstMatch,
    send_policy: "approval" as SendPolicy,
    reply_rules: "",
  },
}

export function DefaultSubscriptionsCard() {
  return (
    <Card
      title="默认订阅"
      description="未手动订阅的新私聊和群 @ 我消息会自动加入订阅；默认只生成待审批草稿。"
    >
      <DefaultSubscriptionRules />
    </Card>
  )
}

export function DefaultSubscriptionRules({ roadmap = false }: { roadmap?: boolean } = {}) {
  const config = useConfig()
  const updateConfig = useUpdateConfig()
  if (!config.data) {
    return <p role={config.isError ? "alert" : "status"} className="text-sm text-text-muted">
      {config.isError ? `默认规则加载失败：${config.error.message}` : "正在加载默认规则…"}
    </p>
  }
  const defaults =
    config.data.runtime.default_subscriptions ?? DEFAULT_DEFAULT_SUBSCRIPTIONS

  const patchRule = (
    key: "direct" | "group_mentions",
    patch: Partial<DefaultSubscriptionRule>,
    label: string,
  ) => {
    if (!config.data) return
    const currentDefaults =
      config.data.runtime.default_subscriptions ?? DEFAULT_DEFAULT_SUBSCRIPTIONS
    const next: Config = {
      ...config.data,
      runtime: {
        ...config.data.runtime,
        default_subscriptions: {
          ...currentDefaults,
          [key]: {
            ...DEFAULT_DEFAULT_SUBSCRIPTIONS[key],
            ...currentDefaults[key],
            ...patch,
          },
        },
      },
    }
    updateConfig.mutate(next, {
      onSuccess: (saved) => {
        if (
          patch.reply_rules !== undefined &&
          (saved.runtime.default_subscriptions?.[key]?.reply_rules ?? "") !== patch.reply_rules
        ) {
          errorToast("服务端未保存回复规则，请升级 cc-stand server")
          return
        }
        toast.success(`${label}已更新`)
      },
      onError: (e) => errorToast(`${label}更新失败：${e.message}`),
    })
  }

  return (
    <>
      <div className={roadmap ? "space-y-8" : "grid gap-3 lg:grid-cols-2"}>
        <DefaultSubscriptionRulePanel
          roadmap={roadmap}
          title="私聊"
          description={roadmap ? "首次收到私聊时自动建立对话。" : "任何人私聊你时自动创建订阅。"}
          rule={defaults.direct}
          fallback={DEFAULT_DEFAULT_SUBSCRIPTIONS.direct}
          disabled={updateConfig.isPending}
          onPatch={(patch) => patchRule("direct", patch, "私聊默认订阅")}
        />
        <DefaultSubscriptionRulePanel
          roadmap={roadmap}
          title="群 @ 我"
          description={roadmap ? "新群聊的未读消息包含 @你的真名 时自动建立对话。" : "仅当未订阅群的未读消息文本包含 @你的真名 时创建订阅。"}
          rule={defaults.group_mentions}
          fallback={DEFAULT_DEFAULT_SUBSCRIPTIONS.group_mentions}
          disabled={updateConfig.isPending}
          onPatch={(patch) => patchRule("group_mentions", patch, "群 @ 我默认订阅")}
        />
      </div>
      {!roadmap && <p className="mt-3 rounded-md bg-surface-muted px-3 py-2 text-xs text-text-muted">
        自动创建的订阅会初始化基础记忆目录；不会自动跑完整记忆初始化，也不会默认开启 dream。
      </p>}
    </>
  )
}

function DefaultSubscriptionRulePanel({
  roadmap,
  title,
  description,
  rule,
  fallback,
  disabled,
  onPatch,
}: {
  roadmap: boolean
  title: string
  description: string
  rule: DefaultSubscriptionRule
  fallback: DefaultSubscriptionRule
  disabled: boolean
  onPatch: (patch: Partial<DefaultSubscriptionRule>) => void
}) {
  const effective = { ...fallback, ...rule }
  const savedReplyRules = effective.reply_rules ?? ""
  const [replyRulesDraft, setReplyRulesDraft] = React.useState(savedReplyRules)
  React.useEffect(() => setReplyRulesDraft(savedReplyRules), [savedReplyRules])
  const replyRulesDirty = replyRulesDraft.trim() !== savedReplyRules
  const editingDisabled = !effective.enabled || disabled
  return (
    <section className={roadmap ? "space-y-4" : "rounded-md bg-surface-muted/50 p-3"}>
      <div className="mb-3 flex items-start justify-between gap-3">
        <div>
          <h3 className="text-sm font-medium text-text-primary">{title}</h3>
          <p className="mt-1 text-xs leading-5 text-text-muted">{description}</p>
        </div>
        <Switch
          checked={effective.enabled}
          onCheckedChange={(enabled) => onPatch({ enabled })}
          disabled={disabled}
          aria-label={`${title}${roadmap ? "默认规则" : "默认订阅"}`}
        />
      </div>
      <div className={roadmap ? "grid gap-4 md:grid-cols-2" : "space-y-3"}>
        <Field
          label="首次命中"
          tooltip="创建并处理会唤醒 Agent；仅创建会把订阅设为暂不触发，只展示消息。"
        >
          <Segmented<FirstMatch>
            value={effective.first_match}
            options={FIRST_MATCH_OPTIONS}
            onChange={(first_match) => onPatch({ first_match })}
            disabled={editingDisabled}
            aria-label={`${title}首次命中`}
            className={roadmap ? "max-w-56" : "w-56"}
          />
        </Field>
        <Field
          label="发送策略"
          tooltip="默认请求批准；改为自动策略后，新自动订阅会继承该发送策略。"
        >
          <Segmented<SendPolicy>
            value={effective.send_policy}
            options={SEND_POLICY_OPTIONS.map(({ value, label }) => ({ value, label }))}
            onChange={(send_policy) => onPatch({ send_policy })}
            disabled={editingDisabled}
            aria-label={`${title}发送策略`}
            className={roadmap ? "max-w-64" : "w-64"}
          />
        </Field>
        <Field
          label="默认回复规则"
          tooltip="仅在自动创建订阅时复制到新订阅的回复规则；之后修改不影响已有订阅。所有订阅都生效的规则请用全局回复规则。"
          className={roadmap ? "md:col-span-2" : undefined}
        >
          <div className="flex items-start gap-2">
            <Textarea
              value={replyRulesDraft}
              onChange={(e) => setReplyRulesDraft(e.target.value)}
              disabled={editingDisabled}
              aria-label={`${title}默认回复规则`}
              placeholder="例如：回复简短，先给结论"
              rows={3}
              className="flex-1"
            />
            <Button
              size="sm"
              disabled={!replyRulesDirty || editingDisabled}
              onClick={() => onPatch({ reply_rules: replyRulesDraft.trim() })}
              aria-label={`保存${title}默认回复规则`}
            >
              <Save className="h-3 w-3" aria-hidden />
              保存
            </Button>
          </div>
        </Field>
      </div>
    </section>
  )
}

export function CrossSubscriptionCoordinationCard({ roadmap = false }: { roadmap?: boolean } = {}) {
  const labelId = React.useId()
  const config = useConfig()
  const updateConfig = useUpdateConfig()
  const enabled = config.data?.runtime.allow_cross_subscription_coordination === true
  const name = roadmap ? "跨会话协作" : "跨订阅协作"

  const handleToggle = (allowCrossSubscriptionCoordination: boolean) => {
    if (!config.data) return
    const next: Config = {
      ...config.data,
      runtime: {
        ...config.data.runtime,
        allow_cross_subscription_coordination: allowCrossSubscriptionCoordination,
      },
    }
    updateConfig.mutate(next, {
      onSuccess: () =>
        toast.success(
          allowCrossSubscriptionCoordination
            ? `已开启${name}默认权限`
            : `已关闭${name}默认权限`,
        ),
      onError: (error) => errorToast(`${name}更新失败：${error.message}`),
    })
  }

  const content = (
    <div className="flex items-center justify-between gap-4">
      <div className="space-y-0.5">
        <label htmlFor={labelId} className="text-sm text-text-primary">
          {roadmap ? "默认允许主动跨会话协作" : enabled ? "全局默认已开启" : "全局默认已关闭"}
        </label>
        <p id={`${labelId}-description`} className="text-xs text-text-muted">
          {roadmap ? "单个对话可以继承或覆盖。关闭时仍可接收协作请求并回传。" :
            "单聊和群聊订阅可以继承或覆盖。关闭时仍可接收协作请求并回传。"}
        </p>
      </div>
      <Switch
        id={labelId}
        className="shrink-0"
        checked={enabled}
        onCheckedChange={handleToggle}
        disabled={!config.data || updateConfig.isPending}
        aria-label={roadmap ? undefined : "跨订阅协作全局开关"}
        aria-describedby={`${labelId}-description`}
      />
    </div>
  )

  return roadmap ? (
    <section aria-labelledby={`${labelId}-heading`} className="space-y-3">
      <h2 id={`${labelId}-heading`} className="text-sm font-medium text-text-primary">{name}</h2>
      {content}
    </section>
  ) : (
    <Card title={name} description="允许订阅通过内部消息沟通，可在同一事项下共享背景与进展。">{content}</Card>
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

export function DwsCard({ roadmap = false, expanded = false }: { roadmap?: boolean; expanded?: boolean } = {}) {
  const detailsId = React.useId()
  const [connectorExpanded, setConnectorExpanded] = React.useState(expanded)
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
        {!roadmap && coreHealthy && (
          <span className="flex items-center gap-1.5 text-sm text-success">
            <CheckCircle2 className="h-4 w-4" aria-hidden />
            DWS 已登录：{status?.self?.nick || status?.self?.name}
          </span>
        )}
        {status && !coreHealthy && (
          <span className="flex items-center gap-1.5 text-sm text-destructive">
            <XCircle className="h-4 w-4" aria-hidden />
            {unavailableStatusText}
          </span>
        )}
        {dws.isLoading && (
          <span className="text-sm text-text-muted">正在检测…</span>
        )}
        {!roadmap && status?.bin && (
          <span className="truncate text-xs text-text-muted">
            {status.bin}
          </span>
        )}
        {!roadmap && (
          <div className="ml-auto flex items-center gap-2">
            {status?.installed && (
              <DwsDeviceLogin label={status.authenticated ? "重新登录 DWS" : "登录 DWS"} />
            )}
            <Button
              variant="secondary"
              size="sm"
              loading={dws.isFetching}
              onClick={() => void dws.refetch()}
            >
              <ShieldCheck className="h-3 w-3" aria-hidden />
              重新检测
            </Button>
          </div>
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
              请点击上方「{roadmap ? "登录钉钉" : "登录 DWS"}」，可扫码或打开授权链接，直接恢复 cc-stand 后台使用的登录态。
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
            unclearSubscriptions > 0 && `${unclearSubscriptions} 个订阅的组织未确认`,
            unauthorizedSubscriptions > 0 && `${unauthorizedSubscriptions} 个订阅缺少跨组织授权`,
          ].filter(Boolean).join("，")}</p>
          {coreHealthy && (
            <Button size="sm" variant="secondary" loading={fixDws.isPending} onClick={handleFix}>
              修复订阅连接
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
          {repaired.rebound_pending && <p>订阅绑定正在后台处理。</p>}
          {repaired.cross_org_applied ? <p>已申请 {repaired.cross_org_applied} 项跨组织权限，请在钉钉确认。</p> : null}
          {!!repaired.manual_required?.length && <p>{repaired.manual_required.length} 个订阅需手动处理，见订阅页。</p>}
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
        <DwsAuthorizationCenter
          compact={roadmap}
          onVerified={() => void dws.refetch()}
        />
      )}
    </>
  )

  if (!roadmap) {
    return <Card id="connectors" title="DWS 可用性" description="搜索、拉消息、发送依赖本机 DWS CLI 与登录态。">{content}</Card>
  }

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
  compact = false,
}: {
  compact?: boolean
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
    <div className={compact ? "mt-1" : "mt-4 pt-3"}>
      {!compact && (
      <div className="flex items-start gap-2">
        <ShieldCheck className="mt-0.5 h-4 w-4 shrink-0 text-primary" aria-hidden />
        <div className="min-w-0 flex-1">
          <p className="text-sm font-medium text-text-primary">已连接账号</p>
        </div>
        <Button variant="secondary" size="sm" onClick={() => void authorization.refetch()} loading={authorization.isFetching}>
          刷新
        </Button>
      </div>
      )}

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

      <div role="list" aria-label="DWS profiles" className={compact ? "space-y-2" : "mt-4 space-y-4"}>
        {profiles.map((profile, index) => {
          const granting = authorizationProfile === profile.profile
          const deleting = deleteProfile === profile.profile
          const result = lastGrant?.results.find((item) => item.profile === profile.profile)
          const deleteButton = (
            <Button
              variant={compact ? "ghost" : "destructive"}
              className={compact ? "size-8 text-text-muted/70 hover:text-destructive" : undefined}
              size={compact ? "icon" : "sm"}
              aria-label={compact ? `删除账号 ${profile.account}` : undefined}
              title={compact ? "删除账号" : undefined}
              disabled={!profile.deletable}
              onClick={() => {
                setDeleteProfile(deleting ? null : profile.profile)
                setAuthorizationProfile(null)
                setConfirmed(false)
                setDeleteConfirmed(false)
              }}
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden />
              {!compact && "删除"}
            </Button>
          )
          return (
            <section key={profile.profile} role="listitem" className="py-3 first:pt-0 last:pb-0">
              <div className="flex flex-wrap items-center gap-2">
                <div className="min-w-0 flex-1">
                  <div className={compact ? "flex flex-wrap items-baseline gap-x-3 gap-y-1" : "flex flex-wrap items-center gap-2"}>
                    {!compact && <span
                      aria-label={`序号 ${index + 1}`}
                      className="w-5 shrink-0 text-right font-mono text-[11px] tabular-nums text-text-subtle"
                    >
                      {String(index + 1).padStart(2, "0")}
                    </span>}
                    <h3 className="text-sm font-medium text-text-primary">{compact ? profile.account : profile.organization}</h3>
                    {compact && <span className="text-xs text-text-muted">{profile.organization}</span>}
                    {!profile.active && <Badge className="bg-warning-soft text-warning">{profile.status === "expired" ? "已失效" : profile.status}</Badge>}
                  </div>
                  {!compact && <p className="mt-0.5 text-xs text-text-muted">{profile.account}{profile.profile && <> · <code>{profile.profile}</code></>}</p>}
                </div>
                <Button
                  variant={compact ? "ghost" : "secondary"}
                  className={compact ? "font-normal text-text-muted" : undefined}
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
                        aria-label={`删除不可用：仍被 ${profile.referenced_subscriptions} 个订阅使用`}
                      >
                        {deleteButton}
                      </span>
                    </TooltipTrigger>
                    <TooltipContent side="top">
                      仍被 {profile.referenced_subscriptions} 个订阅使用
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
                  <p>删除后，{profile.organization} · {profile.account} 的本地 DWS 登录态会被清除；cc-stand 不会删除本地消息或自动改绑订阅。</p>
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

const PROMPT_ROLE_ICONS: Record<PromptRole, React.ElementType> = {
  general: Users,
  operations: BriefcaseBusiness,
  hr: ShieldCheck,
  engineering: Code2,
  handoff: ArrowRightLeft,
}

type PromptPreviewMode = "edit" | "rendered" | "source"

export function PromptProfileCard() {
  const catalog = usePromptProfiles()
  const settings = useGlobalSettings()
  const subscriptions = useSubscriptions()
  const update = useUpdateGlobalSettings()
  const [profile, setProfile] = React.useState<Required<PromptProfile>>({
    role: "general",
    risk: "balanced",
    source: "",
    role_instructions: "",
    risk_instructions: "",
  })
  const [globalExecutionRules, setGlobalExecutionRules] = React.useState("")
  const [globalReplyRules, setGlobalReplyRules] = React.useState("")
  const [previewSubscriptionID, setPreviewSubscriptionID] = React.useState("")
  const [previewMode, setPreviewMode] = React.useState<PromptPreviewMode>("rendered")
  const [formReady, setFormReady] = React.useState(false)

  React.useEffect(() => {
    if (!catalog.data || !settings.data) return
    const saved = settings.data.prompt_profile ?? {}
    const role = saved.role ?? catalog.data.defaults.role
    const risk = saved.risk ?? catalog.data.defaults.risk
    const roleOfficial = catalog.data.roles.find((entry) => entry.id === role)?.instructions ?? ""
    const riskOfficial = catalog.data.risks.find((entry) => entry.id === risk)?.instructions ?? ""
    const roleTemplate = catalog.data.roles.find((entry) => entry.id === role)
    const riskTemplate = catalog.data.risks.find((entry) => entry.id === risk)
    const source = saved.source?.trim()
      ? saved.source
      : buildPromptProfileSource(
          roleTemplate ? { ...roleTemplate, instructions: saved.role_instructions?.trim() ? saved.role_instructions : roleOfficial } : undefined,
          riskTemplate ? { ...riskTemplate, instructions: saved.risk_instructions?.trim() ? saved.risk_instructions : riskOfficial } : undefined,
        )
    setProfile({
      role,
      risk,
      source,
      role_instructions: saved.role_instructions ?? "",
      risk_instructions: saved.risk_instructions ?? "",
    })
    setGlobalExecutionRules(settings.data.global_execution_rules ?? "")
    setGlobalReplyRules(settings.data.global_reply_rules ?? "")
    setFormReady(true)
  }, [catalog.data, settings.data])

  React.useEffect(() => {
    const available = subscriptions.data ?? []
    if (previewSubscriptionID && !available.some((sub) => sub.id === previewSubscriptionID)) {
      setPreviewSubscriptionID("")
    }
  }, [previewSubscriptionID, subscriptions.data])

  const selectedRisk = catalog.data?.risks.find((entry) => entry.id === profile.risk)
  const persisted = settings.data
  const persistedRole = catalog.data?.roles.find(
    (entry) => entry.id === (persisted?.prompt_profile?.role ?? catalog.data?.defaults.role),
  )
  const persistedRisk = catalog.data?.risks.find(
    (entry) => entry.id === (persisted?.prompt_profile?.risk ?? catalog.data?.defaults.risk),
  )
  const persistedSource = persisted?.prompt_profile?.source?.trim()
    ? persisted.prompt_profile.source
    : buildPromptProfileSource(
        persistedRole
          ? {
              ...persistedRole,
              instructions: persisted?.prompt_profile?.role_instructions?.trim()
                ? persisted.prompt_profile.role_instructions
                : persistedRole.instructions,
            }
          : undefined,
        persistedRisk
          ? {
              ...persistedRisk,
              instructions: persisted?.prompt_profile?.risk_instructions?.trim()
                ? persisted.prompt_profile.risk_instructions
                : persistedRisk.instructions,
            }
          : undefined,
      )
  const previewDraft = React.useMemo(
    () =>
      formReady
        ? {
            subscription_id: previewSubscriptionID || undefined,
            prompt_profile: {
              role: profile.role,
              risk: profile.risk,
              source: profile.source,
              role_instructions: "",
              risk_instructions: "",
            },
            global_execution_rules: globalExecutionRules,
            global_reply_rules: globalReplyRules,
          }
        : undefined,
    [
      formReady,
      globalExecutionRules,
      globalReplyRules,
      previewSubscriptionID,
      profile.risk,
      profile.role,
      profile.source,
    ],
  )
  const deferredPreviewDraft = React.useDeferredValue(previewDraft)
  const promptPreview = usePromptPreview(deferredPreviewDraft)
  const dirty = Boolean(
    persisted &&
      (profile.role !== (persisted.prompt_profile?.role ?? catalog.data?.defaults.role) ||
        profile.risk !== (persisted.prompt_profile?.risk ?? catalog.data?.defaults.risk) ||
        profile.source !== persistedSource ||
        globalExecutionRules !== (persisted.global_execution_rules ?? "") ||
        globalReplyRules !== (persisted.global_reply_rules ?? "")),
  )
  const previewIsUpdating = deferredPreviewDraft !== previewDraft || promptPreview.isFetching
  const previewPrompt = promptPreview.data?.reply.system_prompt ?? ""
  const previewScopeLabel = previewSubscriptionID
    ? subscriptions.data?.find((subscription) => subscription.id === previewSubscriptionID)?.name || previewSubscriptionID
    : "全局默认"
  const hasAdditionalRules = Boolean(globalExecutionRules.trim() || globalReplyRules.trim())
  const copyPrompt = previewMode === "edit" ? profile.source : previewPrompt

  const save = () => {
    update.mutate(
      {
        prompt_profile: {
          role: profile.role,
          risk: profile.risk,
          source: profile.source,
          role_instructions: "",
          risk_instructions: "",
        },
        global_execution_rules: globalExecutionRules,
        global_reply_rules: globalReplyRules,
      },
      {
        onSuccess: () => toast.success("Prompt 配置已保存，将在受影响订阅的下一轮生效"),
        onError: (error) => errorToast(`Prompt 配置保存失败：${error.message}`),
      },
    )
  }

  const loadPreset = (role: PromptRole, risk: Required<PromptProfile>["risk"]) => {
    if (!catalog.data) return
    setProfile({
      role,
      risk,
      source: buildPromptProfileSource(
        catalog.data.roles.find((entry) => entry.id === role),
        catalog.data.risks.find((entry) => entry.id === risk),
      ),
      role_instructions: "",
      risk_instructions: "",
    })
  }

  const restoreDefaults = () => {
    if (!catalog.data) return
    loadPreset(catalog.data.defaults.role, catalog.data.defaults.risk)
    setGlobalExecutionRules("")
    setGlobalReplyRules("")
  }

  return (
    <Card
      title="Prompt 工作台"
      description="左侧选择预设和少量规则；右侧直接编辑全局 Markdown，并实时核对最终 Proxy System Prompt。"
    >
      {(catalog.isLoading || settings.isLoading) && (
        <p className="text-xs text-text-muted">正在加载 Prompt 模板…</p>
      )}
      {(catalog.isError || settings.isError) && (
        <CopyableError
          copyText={`Prompt 配置加载失败：${catalog.error?.message ?? settings.error?.message ?? "未知错误"}`}
          className="rounded-md bg-destructive-soft px-3 py-2 text-xs text-destructive"
        >
          Prompt 配置加载失败：{catalog.error?.message ?? settings.error?.message ?? "未知错误"}
        </CopyableError>
      )}
      {catalog.data && settings.data && (
        <div className="grid items-start gap-4 lg:grid-cols-[minmax(270px,0.31fr)_minmax(0,0.69fr)]">
          <aside className="order-2 space-y-3 lg:order-1">
            <section className="space-y-1.5">
              <div className="flex items-end justify-between gap-2">
                <label htmlFor="prompt-preview-scope" className="text-xs font-semibold text-text-primary">预览范围</label>
                <span className="text-[10px] text-text-subtle">无订阅也可预览</span>
              </div>
              <select
                id="prompt-preview-scope"
                aria-label="Prompt 预览范围"
                value={previewSubscriptionID}
                onChange={(event) => setPreviewSubscriptionID(event.target.value)}
                className="h-8 w-full rounded-md bg-surface px-2.5 text-xs text-text-primary outline-none transition-colors focus:border-primary"
              >
                <option value="">全局默认</option>
                {subscriptions.data?.map((subscription) => (
                  <option key={subscription.id} value={subscription.id}>{subscription.name || subscription.id}</option>
                ))}
              </select>
              <p className="text-[10px] leading-4 text-text-muted">
                选择订阅时会叠加它自己的模板与规则覆盖。
              </p>
            </section>

            <section className="space-y-1.5">
              <div>
                <h3 className="text-xs font-semibold text-text-primary">工作角色</h3>
                <p className="text-[10px] leading-4 text-text-muted">选择会把角色 + 风险预设重新载入右侧编辑器。</p>
              </div>
              <div className="grid grid-cols-2 gap-1.5">
                {catalog.data.roles.map((entry) => {
                  const Icon = PROMPT_ROLE_ICONS[entry.id]
                  const selected = profile.role === entry.id
                  return (
                    <button
                      key={entry.id}
                      type="button"
                      aria-pressed={selected}
                      onClick={() => loadPreset(entry.id, profile.risk)}
                      className={cn(
                        "cursor-pointer rounded-md border px-2.5 py-2 text-left transition-colors",
                        selected
                          ? "border-primary bg-primary-soft ring-1 ring-primary/15"
                          : "border-border bg-background hover:border-primary/40 hover:bg-surface-muted",
                      )}
                    >
                      <span className="flex items-center gap-1.5 text-xs font-semibold text-text-primary">
                        <Icon className={cn("h-3.5 w-3.5", selected ? "text-primary" : "text-text-muted")} aria-hidden />
                        {entry.label}
                      </span>
                      <span className="mt-1 line-clamp-2 block text-[10px] leading-4 text-text-muted">{entry.description}</span>
                    </button>
                  )
                })}
              </div>
            </section>

            <section className="space-y-1.5">
              <div>
                <h3 className="text-xs font-semibold text-text-primary">风险偏好</h3>
                <p className="text-[10px] leading-4 text-text-muted">载入后仍可直接改 Markdown；系统硬边界始终优先。</p>
              </div>
              <Segmented
                aria-label="风险偏好"
                value={profile.risk}
                options={catalog.data.risks.map((entry) => ({
                  value: entry.id,
                  label: entry.label,
                  description: entry.description,
                }))}
                onChange={(risk) => loadPreset(profile.role, risk)}
              />
              <p className="text-[10px] leading-4 text-text-muted">{selectedRisk?.description}</p>
            </section>

            <details className="group rounded-md bg-surface">
              <summary className="flex cursor-pointer list-none items-center justify-between gap-2 px-2.5 py-2 text-xs font-medium text-text-primary">
                <span className="flex min-w-0 items-center gap-2">
                  补充规则
                  {hasAdditionalRules && <Badge className="bg-primary-soft text-[9px] text-primary">已填写</Badge>}
                </span>
                <ChevronDown className="h-3.5 w-3.5 shrink-0 text-text-muted transition-transform group-open:rotate-180" aria-hidden />
              </summary>
              <div className="space-y-3 p-2.5">
                <Field label="全局执行规则">
                  <FullscreenRuleEditor
                    ariaLabel="全局执行规则"
                    label="全局执行规则"
                    value={globalExecutionRules}
                    onChange={setGlobalExecutionRules}
                    placeholder="例如：修改代码前先运行相关测试。"
                  />
                </Field>
                <Field label="全局回复规则">
                  <FullscreenRuleEditor
                    ariaLabel="全局回复规则"
                    label="全局回复规则"
                    value={globalReplyRules}
                    onChange={setGlobalReplyRules}
                    placeholder="例如：回复简洁，并明确下一步。"
                  />
                </Field>
              </div>
            </details>

            <details className="group rounded-md border border-warning/25 bg-warning/5">
              <summary className="flex cursor-pointer list-none items-center justify-between gap-2 px-2.5 py-2 text-xs font-medium text-text-primary">
                <span className="flex min-w-0 items-center gap-1.5">
                  <ShieldCheck className="h-3.5 w-3.5 shrink-0 text-warning" aria-hidden />
                  系统固定边界
                  <span className="font-normal text-text-muted">· {catalog.data.hard_boundaries.length} 项不可覆盖</span>
                </span>
                <ChevronDown className="h-3.5 w-3.5 shrink-0 text-text-muted transition-transform group-open:rotate-180" aria-hidden />
              </summary>
              <div className="border-t border-warning/20 p-2.5">
                <div className="flex flex-wrap gap-1">
                  {catalog.data.hard_boundaries.map((boundary) => (
                    <Badge key={boundary} className="bg-warning/10 text-[9px] text-warning">{boundary}</Badge>
                  ))}
                </div>
                <p className="mt-2 text-[10px] leading-4 text-text-muted">
                  可读取、核对并准备到提交前，但 Agent 不能完成最后的不可逆提交。
                </p>
              </div>
            </details>

            <div className="space-y-2 pt-3">
              <div className="flex gap-2">
                <Button variant="secondary" size="sm" onClick={restoreDefaults} className="shrink-0">
                  <RotateCcw className="h-3.5 w-3.5" aria-hidden />
                  恢复默认
                </Button>
                <Button size="sm" onClick={save} loading={update.isPending} disabled={!dirty} className="min-w-0 flex-1">
                  <Save className="h-3.5 w-3.5" aria-hidden />
                  保存 Prompt 配置
                </Button>
              </div>
              <p className="text-[10px] leading-4 text-text-muted">
                保存不打断当前 turn；受影响 session 在下一轮安全切换。
              </p>
            </div>
          </aside>

          <section className="order-1 min-w-0 overflow-hidden rounded-lg bg-surface lg:order-2 lg:sticky lg:top-4">
            <header className="flex flex-wrap items-start justify-between gap-3 bg-surface-muted/50 px-3.5 py-3">
              <div className="min-w-0">
                <div className="flex flex-wrap items-center gap-2">
                  <h3 className="text-sm font-medium text-text-primary">Prompt 编辑与预览</h3>
                  <Badge className="bg-primary-soft text-[9px] text-primary">编辑全局</Badge>
                  <Badge className="bg-surface text-[9px] text-text-muted">预览：{previewScopeLabel}</Badge>
                </div>
                <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-[10px] text-text-muted">
                  <span className="inline-flex items-center gap-1">
                    <span className={cn("h-1.5 w-1.5 rounded-full", previewIsUpdating ? "animate-pulse bg-warning" : "bg-success")} aria-hidden />
                    {previewIsUpdating ? "正在编译当前修改" : dirty ? "实时 · 包含未保存修改" : "实时 · 已保存"}
                  </span>
                  {promptPreview.data && <span>{promptPreview.data.modules.length} 个模块 · {promptPreview.data.profile.role.label} / {promptPreview.data.profile.risk.label}</span>}
                </div>
              </div>
              <div className="flex items-center gap-2">
                <div className="w-44">
                  <Segmented
                    aria-label="Prompt 预览模式"
                    value={previewMode}
                    options={[
                      { value: "edit", label: "编辑" },
                      { value: "rendered", label: "预览" },
                      { value: "source", label: "原文" },
                    ]}
                    onChange={setPreviewMode}
                  />
                </div>
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={!copyPrompt}
                  onClick={() => void copyToClipboard(copyPrompt, { successMessage: previewMode === "edit" ? "编辑内容已复制" : "最终 Prompt 原文已复制" })}
                >
                  <Copy className="h-3.5 w-3.5" aria-hidden />
                  {previewMode === "edit" ? "复制编辑内容" : "复制最终原文"}
                </Button>
              </div>
            </header>

            <div className="max-h-[720px] min-h-[520px] overflow-y-auto">
              {previewMode === "edit" && (
                <div className="flex min-h-[640px] flex-col gap-3 p-4">
                  <div className="flex flex-wrap items-start justify-between gap-2">
                    <div>
                      <div className="flex items-center gap-1.5 text-xs font-semibold text-text-primary">
                        <Pencil className="h-3.5 w-3.5 text-primary" aria-hidden />
                        全局 Prompt 源（Markdown）
                      </div>
                      <p className="mt-1 text-[10px] leading-4 text-text-muted">
                        这里与 <code>cc-stand prompt edit</code> 编辑同一份内容；角色和风险预设只负责重新载入起始文本。
                      </p>
                    </div>
                    <Badge className="bg-surface-muted text-[9px] text-text-muted">
                      {profile.source.length.toLocaleString()} 字符
                    </Badge>
                  </div>
                  <Textarea
                    aria-label="全局 Prompt Markdown"
                    value={profile.source}
                    onChange={(event) => setProfile((current) => ({
                      ...current,
                      source: event.target.value,
                      role_instructions: "",
                      risk_instructions: "",
                    }))}
                    rows={28}
                    spellCheck={false}
                    placeholder="选择左侧角色和风险预设，或直接在这里编写全局 Prompt。"
                    className="min-h-[540px] flex-1 resize-y whitespace-pre-wrap font-mono text-[12px] leading-5"
                  />
                  <p className="text-[10px] leading-4 text-text-muted">
                    这是所有订阅共享的可编辑层；订阅页面可再追加更具体的 Prompt。身份、工具协议和发送策略由系统生成，只在最终预览中显示。
                  </p>
                </div>
              )}
              {previewMode !== "edit" && promptPreview.isLoading && !promptPreview.data && (
                <div className="flex min-h-[520px] items-center justify-center gap-2 text-xs text-text-muted">
                  <RefreshCw className="h-4 w-4 animate-spin" aria-hidden />
                  正在编译真实 Prompt…
                </div>
              )}
              {previewMode !== "edit" && promptPreview.isError && (
                <CopyableError
                  copyText={`Prompt 预览失败：${promptPreview.error.message}`}
                  className="m-4 rounded-md bg-destructive-soft px-3 py-2 text-xs text-destructive"
                >
                  Prompt 预览失败：{promptPreview.error.message}
                </CopyableError>
              )}
              {previewMode !== "edit" && promptPreview.data && (
                <>
                  {previewMode === "rendered" ? (
                    <article
                      aria-label="渲染后的 Prompt"
                      className="prose prose-neutral max-w-none break-words px-5 py-5 text-[13px] leading-6 text-text-primary prose-headings:scroll-mt-4 prose-headings:text-text-primary prose-h1:mb-4 prose-h1:mt-0 prose-h1:text-xl prose-h2:mb-2 prose-h2:mt-6 prose-h2:border-b prose-h2:border-border prose-h2:pb-1.5 prose-h2:text-base prose-h3:text-sm prose-p:my-2 prose-ul:my-2 prose-ol:my-2 prose-li:my-1 prose-strong:text-text-primary prose-code:rounded prose-code:bg-surface-muted prose-code:px-1 prose-code:py-0.5 prose-code:text-[11px] prose-code:before:content-none prose-code:after:content-none prose-pre:max-w-full prose-pre:overflow-x-auto prose-pre:rounded-lg prose-pre:bg-[#1f1f1d] prose-pre:text-[#f5f5ef] [&_pre_code]:block [&_pre_code]:whitespace-pre-wrap [&_pre_code]:break-words [&_pre_code]:rounded-none [&_pre_code]:bg-transparent [&_pre_code]:p-0 [&_pre_code]:text-inherit"
                    >
                      <Markdown remarkPlugins={[remarkGfm]}>{promptPreview.data.reply.system_prompt}</Markdown>
                    </article>
                  ) : (
                    <pre
                      aria-label="Prompt 原文"
                      className="min-h-[480px] whitespace-pre-wrap break-words px-5 py-5 font-mono text-[11px] leading-5 text-text-secondary"
                    >
                      {promptPreview.data.reply.system_prompt}
                    </pre>
                  )}
                  <details className="group border-t border-border bg-surface-muted/30">
                    <summary className="flex cursor-pointer list-none items-center justify-between gap-2 px-4 py-2.5 text-[11px] font-medium text-text-muted">
                      本轮输入示例（typed JSON，不属于稳定 System Prompt）
                      <ChevronDown className="h-3.5 w-3.5 transition-transform group-open:rotate-180" aria-hidden />
                    </summary>
                    <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-words border-t border-border px-4 py-3 font-mono text-[10px] leading-5 text-text-muted">
                      {promptPreview.data.reply.user_prompt}
                    </pre>
                  </details>
                </>
              )}
            </div>
          </section>
        </div>
      )}
    </Card>
  )
}

export function AgentsConfigCard({ roadmap = false }: { roadmap?: boolean } = {}) {
  return roadmap ? <RoadmapAgentsConfigCard /> : <AgentsConfigCardBody roadmap={false} stands={[]} />
}

// 路线图里要知道哪些 Stand 还在用某个 Agent 配置；Stand 来自 mock 后端
function RoadmapAgentsConfigCard() {
  return <AgentsConfigCardBody roadmap stands={useStands()} />
}

function AgentsConfigCardBody({ roadmap, stands }: { roadmap: boolean; stands: Stand[] }) {
  const defaultFieldId = React.useId()
  const config = useConfig()
  const status = useStatus()
  const updateConfig = useUpdateConfig()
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
  const isGlobalDefault = selected === defaultProxy || selected === defaultExecution
  const referencingStand = roadmap && stands.find(({ settings }) =>
    settings?.proxyProfile === selected || settings?.executionProfile === selected,
  )

  const isBuiltinTemplate =
    selected === "subscription_proxy" || selected === "execution"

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
      return "subscription_proxy 与 execution 是内置模板，订阅缺省引用它们。可修改 type，但不能删除或重命名。"
    if (isGlobalDefault) return "该 Profile 正在作为全局默认，请先选择其他默认 Profile。"
    if (referencingStand) return `${referencingStand.name} 正在使用此 Agent，请先在 Stand 中切换。`
    if (referencingSubs.length > 0) {
      const preview = referencingSubs.slice(0, 3).join("、")
      const more = referencingSubs.length > 3 ? ` 等 ${referencingSubs.length} 个订阅` : ""
      return `${preview}${more}仍显式引用该 agent，请先在订阅里改成其他 agent 再修改。`
    }
    if (isReferencedByA2A) {
      return `a2a.backend_agent 仍显式引用该 agent，请先在 A2A 配置里改成其他 agent 再修改。`
    }
    return ""
  }, [selected, isBuiltinTemplate, isGlobalDefault, referencingStand, referencingSubs, isReferencedByA2A])

  const canModifyKey = !!selected && keyChangeBlockedReason === ""

  const trimmedNewName = renameInput.trim()
  const renameInputInvalid = React.useMemo(() => {
    if (!renaming) return ""
    if (!trimmedNewName) return "名称不能为空"
    if (!/^[A-Za-z_][A-Za-z0-9_-]*$/.test(trimmedNewName))
      return "只允许字母、数字、下划线、连字符，且必须以字母或下划线开头"
    if (trimmedNewName === selected) return "" // 允许保留原名以便直接取消
    if (
      trimmedNewName === "subscription_proxy" ||
      trimmedNewName === "execution"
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

  const setDefault = (role: "proxy" | "execution", name = selected) => {
    if (!config.data || !name || dirty) return
    const next = cloneConfig(config.data)
    if (role === "proxy") next.default_proxy_agent = name
    else next.default_execution_agent = name
    updateConfig.mutate(next, {
      onSuccess: (saved) => {
        const actual = role === "proxy" ? saved.default_proxy_agent : saved.default_execution_agent
        if (actual !== name) {
          errorToast("当前服务未保存全局默认，请更新服务后重试")
          return
        }
        toast.success(`${role === "proxy" ? "Proxy" : "Execution"} 全局默认已更新`)
      },
      onError: (e) => errorToast(`设置默认失败：${e.message}`),
    })
  }

  const addAgent = () => {
    if (!config.data) return
    const base = roadmap ? "custom_runtime" : "custom_agent"
    let index = 1
    let name = base
    while (config.data.agents[name]) {
      index += 1
      name = `${base}_${index}`
    }
    const next = cloneConfig(config.data)
    next.agents[name] = {
      type: roadmap ? agentTypes[0] ?? "codex" : "claudecode",
      work_dir: "",
      permission_mode: roadmap ? "" : "bypassPermissions",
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
      next.agents[selected] = {
        type: form.type.trim(),
        work_dir: form.work_dir.trim(),
        permission_mode: form.permission_mode.trim(),
        system_prompt: form.system_prompt,
        model: form.model.trim(),
        options: form.options,
      }
    }
    updateConfig.mutate(next, {
      onSuccess: () => toast.success("配置已保存，后续 session 将使用新配置"),
      onError: (e) => errorToast(`保存失败：${e.message}`),
    })
  }

  return (
    <Card
      id="agent-profiles"
      title={roadmap ? "" : "Agent Profile"}
      description={roadmap ? undefined : "管理可复用的 Agent 配置，供 Proxy 与 Execution 选择。"}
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
        <div className={cn("grid gap-4", !roadmap && "md:grid-cols-[200px_minmax(0,1fr)]")}>
          {roadmap && <h3 className="text-sm font-medium text-text-primary">Agent 配置</h3>}
          <div className={roadmap ? "grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2" : "space-y-2"}>
            {!roadmap && <div className="flex items-center justify-between">
              <span className="text-xs font-medium text-text-muted">Profiles <span className="ml-1 text-text-muted/60">{agentNames.length}</span></span>
              <Button
                variant="secondary"
                size="sm"
                loading={updateConfig.isPending && !dirty}
                onClick={addAgent}
              >
                <Plus className="size-3" aria-hidden />
                新建
              </Button>
            </div>}
            <div className={roadmap ? "flex min-w-0 gap-2 overflow-x-auto" : "space-y-1"}>
              {agentNames.map((name) => (
                <div key={name} className={roadmap ? "flex shrink-0 items-center" : "contents"}>
                {roadmap && renaming && selected === name ? (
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
                  onDoubleClick={roadmap ? (event) => {
                    if (!canModifyKey || dirty) {
                      errorToast(dirty ? "请先保存当前修改" : keyChangeBlockedReason)
                      return
                    }
                    setRenameWidth(event.currentTarget.getBoundingClientRect().width)
                    setRenameInput(name)
                    setRenaming(true)
                    setConfirmDelete(false)
                  } : undefined}
                  onKeyDown={roadmap ? (event) => {
                    if (event.key === "F2" && canModifyKey && !dirty) {
                      event.preventDefault()
                      setRenameWidth(event.currentTarget.getBoundingClientRect().width)
                      setRenameInput(name)
                      setRenaming(true)
                      setConfirmDelete(false)
                    }
                  } : undefined}
                  className={cn(
                    "flex max-w-full cursor-pointer justify-center gap-1.5 rounded-md px-3 text-left transition-colors",
                    roadmap ? "min-h-9 shrink-0 items-center" : "min-h-16 w-full flex-col items-start border py-2.5",
                    selected === name
                      ? "border-primary/40 bg-primary-soft text-primary"
                      : "border-transparent bg-surface text-text-secondary hover:bg-surface-muted hover:text-text-primary",
                  )}
                >
                  <span className="max-w-full truncate text-sm font-medium">
                    {name}
                  </span>
                  {!roadmap && (
                    <span className="flex max-w-full flex-wrap items-center gap-1.5 text-[10px] text-text-muted">
                      <span>{config.data.agents[name]?.type || "未配置"}</span>
                      {name === defaultProxy && <span className="rounded border border-primary/15 bg-primary-soft px-1.5 py-0.5 text-primary">Proxy 默认</span>}
                      {name === defaultExecution && <span className="rounded border border-border bg-surface-muted px-1.5 py-0.5 text-text-secondary">Execution 默认</span>}
                    </span>
                  )}
                </button>
                )}
                </div>
              ))}
            </div>
            {roadmap && (
              <div className="ml-auto flex shrink-0 items-center gap-1">

              <Button variant="ghost" size="icon" aria-label="新建 Agent" title="新建 Agent"
                loading={updateConfig.isPending && !dirty} onClick={addAgent}>
                {(!updateConfig.isPending || dirty) && <Plus className="size-4" aria-hidden />}
              </Button>
              </div>
            )}
          </div>

          {roadmap && renaming && renameInputInvalid && <p className="text-xs text-destructive">{renameInputInvalid}</p>}
          {form && (
            <div className={roadmap ? "min-w-0 space-y-5 pt-2" : "space-y-4 rounded-lg bg-surface p-4"}>
              {!roadmap && <div className="flex flex-wrap items-start gap-3">
                {!roadmap && <div className="min-w-0 flex-1">
                  <h3 className="truncate text-sm font-medium text-text-primary">
                    {selected || "未选择 Agent"}
                  </h3>
                  {!selected && (
                    <p className="mt-0.5 text-xs text-text-muted">当前没有 Agent，请先新建。</p>
                  )}
                </div>}
                {selected && !roadmap && (
                  <>
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <span>
                          <Button
                            variant="ghost"
                            size="sm"
                            disabled={
                              !canModifyKey || renaming || updateConfig.isPending
                            }
                            onClick={() => {
                              setRenameInput(selected)
                              setRenaming(true)
                              setConfirmDelete(false)
                            }}
                          >
                            <Pencil className="h-3 w-3" aria-hidden />
                            重命名
                          </Button>
                        </span>
                      </TooltipTrigger>
                      {keyChangeBlockedReason && (
                        <TooltipContent side="top" className="max-w-xs">
                          {keyChangeBlockedReason}
                        </TooltipContent>
                      )}
                    </Tooltip>
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <span>
                          <Button
                            variant="ghost"
                            size="sm"
                            disabled={!canModifyKey || updateConfig.isPending}
                            onClick={() => {
                              setConfirmDelete(true)
                              setRenaming(false)
                            }}
                          >
                            <Trash2 className="h-3 w-3" aria-hidden />
                            删除
                          </Button>
                        </span>
                      </TooltipTrigger>
                      {keyChangeBlockedReason && (
                        <TooltipContent side="top" className="max-w-xs">
                          {keyChangeBlockedReason}
                        </TooltipContent>
                      )}
                    </Tooltip>
                  </>
                )}
              </div>}

              {!roadmap && <div className="flex flex-wrap items-center gap-x-3 gap-y-2 py-3">
                <Tooltip>
                  <TooltipTrigger asChild>
                    <span className="inline-flex items-center gap-1 text-xs text-text-muted">全局默认 <CircleHelp className="h-3 w-3" aria-hidden /></span>
                  </TooltipTrigger>
                  <TooltipContent>新建订阅使用全局默认，已有订阅保持所选 Profile。</TooltipContent>
                </Tooltip>
                <div className="flex flex-wrap gap-2">
                  {(["proxy", "execution"] as const).map((role) => {
                    const label = role === "proxy" ? "Proxy" : "Execution"
                    const active = selected === (role === "proxy" ? defaultProxy : defaultExecution)
                    return (
                      <button
                        key={role}
                        type="button"
                        aria-label={active ? `${label} 全局默认` : `设为 ${label} 全局默认`}
                        disabled={!selected || dirty || updateConfig.isPending || active}
                        onClick={() => setDefault(role)}
                        className={cn(
                          "inline-flex min-h-7 items-center gap-1.5 rounded-md border px-2.5 text-xs transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/40",
                          active ? "border-primary/20 bg-primary-soft text-primary" : "border-border bg-surface text-text-secondary hover:border-primary/40 hover:text-primary disabled:opacity-40",
                        )}
                      >
                        {active && <CheckCircle2 className="h-3 w-3" aria-hidden />}
                        {label}{!active && <span className="text-text-muted">设为默认</span>}
                      </button>
                    )
                  })}
                </div>
                {dirty && <span className="text-[11px] text-text-muted">请先保存修改</span>}
              </div>}

              {!roadmap && renaming && selected && canModifyKey && (
                <div className="space-y-2 rounded-md bg-surface-muted p-2.5">
                  <p className="text-xs text-text-muted">
                    重命名 agent <code className="font-mono">{selected}</code>。旧名字将被立即释放，请确认没有外部脚本 / A2A 配置仍在引用它。
                  </p>
                  <div className="flex flex-wrap items-center gap-2">
                    <Input
                      autoFocus
                      value={renameInput}
                      onChange={(e) => setRenameInput(e.target.value)}
                      placeholder="新的 agent 名（字母/数字/下划线/连字符）"
                      className="h-8 max-w-[280px] font-mono text-xs"
                      onKeyDown={(e) => {
                        if (isIMEComposing(e)) return
                        if (e.key === "Enter" && !renameSubmitDisabled) {
                          e.preventDefault()
                          renameAgent()
                        } else if (e.key === "Escape") {
                          e.preventDefault()
                          setRenaming(false)
                          setRenameInput("")
                        }
                      }}
                    />
                    <Button
                      size="sm"
                      loading={updateConfig.isPending}
                      disabled={renameSubmitDisabled}
                      onClick={renameAgent}
                    >
                      确认重命名
                    </Button>
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={updateConfig.isPending}
                      onClick={() => {
                        setRenaming(false)
                        setRenameInput("")
                      }}
                    >
                      取消
                    </Button>
                  </div>
                  {renameInputInvalid && (
                    <p className="text-xs text-destructive">{renameInputInvalid}</p>
                  )}
                </div>
              )}

              {confirmDelete && selected && canModifyKey && (
                <div className="space-y-2 rounded-md bg-destructive-soft p-2.5">
                  <p className="text-xs text-destructive">
                    删除 agent <code className="font-mono">{selected}</code> 后，任何未显式改到其他 agent 的订阅会回退到 <code className="font-mono">subscription_proxy</code> / <code className="font-mono">execution</code>。确认删除？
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
                <div className={roadmap ? "grid gap-x-6 gap-y-4 sm:grid-cols-2" : "grid gap-3 md:grid-cols-2"}>
                  <Field label="Agent 类型"
                    className={roadmap ? "min-w-0 space-y-1.5" : undefined}>
                    <AgentTemplateSelect
                      id="agent-type"
                      value={form.type}
                      options={agentTypes}
                      disabled={updateConfig.isPending}
                      onChange={(type) => setForm({ ...form, type, ...(roadmap ? { model: "" } : {}) })}
                    />
                  </Field>
                  <Field label="模型" className={roadmap ? "min-w-0 space-y-1.5" : undefined}>
                    <AgentModelSelect
                      compact={roadmap}
                      id="agent-model"
                      agentType={form.type}
                      value={form.model}
                      disabled={updateConfig.isPending}
                      onChange={(model) => setForm({ ...form, model })}
                    />
                  </Field>
                  <Field label="权限模式" className={roadmap ? "min-w-0 space-y-1.5" : "md:col-span-2"}>
                    <Input
                      value={form.permission_mode}
                      onChange={(e) => setForm({ ...form, permission_mode: e.target.value })}
                      placeholder="留空使用 agent 默认权限"
                    />
                  </Field>
                </div>
              )}
              <div className="flex items-center justify-end gap-2 pt-1">
                {roadmap && selected && (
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
                <Button size="sm" loading={updateConfig.isPending} disabled={!dirty} onClick={save}>
                  <Save className="h-3 w-3" aria-hidden />
                  保存
                </Button>
              </div>
            </div>
          )}
        </div>
      )}
      {roadmap && config.data && (
        <fieldset className="mt-8 space-y-3">
          <legend className="text-sm font-medium text-text-primary">全局默认</legend>
          <div className="grid gap-3 sm:grid-cols-2">
            {(["proxy", "execution"] as const).map((role) => {
              const id = `${defaultFieldId}-${role}`
              const value = role === "proxy" ? defaultProxy : defaultExecution
              const label = role === "proxy" ? "消息处理" : "任务执行"
              return (
                <div key={role} className="min-w-0 space-y-1.5">
                  <label htmlFor={id} className="text-xs font-medium text-text-secondary">{label}</label>
                  <ComboboxSelect id={id} value={value} entries={agentNames.map((name) => ({ value: name }))}
                    disabled={!agentNames.length || dirty || updateConfig.isPending}
                    renderButton={() => value || "选择 Agent"}
                    renderEntry={(entry) => entry.value}
                    onChange={(name) => { if (name !== value) setDefault(role, name) }} />
                </div>
              )
            })}
          </div>
          {dirty && <p className="text-xs text-text-muted">保存当前修改后，可以切换全局默认。</p>}
        </fieldset>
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

const DEFAULT_VISIBLE_SESSION_COUNT = 8
const agentNames: Record<string, string> = { codex: "Codex", claudecode: "Claude Code", cursor: "Cursor", qoder: "Qoder", qwenwork: "千问办公", opencode: "OpenCode", hermes: "Hermes", openclaw: "OpenClaw", loopat: "Loop.at" }
const sessionRoleNames: Record<string, string> = { proxy: "订阅代理", execution: "执行会话" }
const sessionStatusNames: Record<string, string> = { running: "执行中", idle: "空闲", failed: "失败" }

export function SessionsCard() {
  const sessions = useSessionShortcuts()
  const launch = useOpenSessionTerminal()
  const [expanded, setExpanded] = React.useState(false)
  const entries = sessions.data ?? []
  const visibleEntries = expanded ? entries : entries.slice(0, DEFAULT_VISIBLE_SESSION_COUNT)
  const hiddenCount = entries.length - DEFAULT_VISIBLE_SESSION_COUNT

  function renderContent() {
    if (sessions.isLoading) return <p className="text-xs text-text-muted">正在加载会话…</p>
    if (sessions.isError) return (
      <div className="flex items-center gap-2 text-xs text-text-muted">会话加载失败<Button variant="ghost" size="sm" onClick={() => void sessions.refetch()}>重试</Button></div>
    )
    if (entries.length === 0) return <p className="text-xs text-text-muted">暂无会话。</p>
    return (
      <>
        <ul className="divide-y divide-border">
          {visibleEntries.map((row) => (
            <li key={row.key} className="py-2.5 first:pt-0 last:pb-0">
              <div className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-1 md:grid-cols-[minmax(0,1fr)_90px_minmax(0,1fr)_auto]">
                <div className="min-w-0">
                  <p className="truncate text-sm font-medium text-text-primary" title={row.name}>{row.name}</p>
                  <p className="truncate text-[11px] text-text-muted" title={row.source}>
                    {row.source ? `${row.source} · ` : ""}{sessionRoleNames[row.role] ?? "待识别"} · {sessionStatusNames[row.status] ?? "状态未知"}
                  </p>
                </div>
                <span className="text-xs text-text-secondary">{agentNames[row.agent_type] || row.agent_type || "未记录"}</span>
                <code className="min-w-0 truncate text-xs text-text-muted" title={row.work_dir}>{row.work_dir || "工作目录未记录"}</code>
                <div className="text-right" title={row.blocked_reason || "在本机终端恢复原会话"}>
                  <Button type="button" variant="ghost" size="sm" disabled={!!row.blocked_reason || launch.isPending}
                    aria-label={`继续对话：${row.name}`}
                    onClick={() => launch.mutate({ key: row.key, session_id: row.session_id }, {
                      onSuccess: () => toast.success("已请求打开终端，请在终端确认会话恢复结果"),
                      onError: (error) => { errorToast(error.message); void sessions.refetch() },
                    })}>
                    <Terminal className="h-3.5 w-3.5" aria-hidden />继续对话
                  </Button>
                  {row.blocked_reason && <p className="max-w-48 text-[10px] text-text-muted">{row.blocked_reason}</p>}
                </div>
              </div>
              <details className="mt-1 text-xs text-text-muted">
                <summary className="w-fit cursor-pointer rounded hover:text-text-primary focus-visible:outline focus-visible:outline-2">详情</summary>
                <dl className="mt-2 grid gap-2 rounded-md bg-surface-muted px-3 py-2 sm:grid-cols-[90px_minmax(0,1fr)]">
                  <dt>原生会话 ID</dt><dd className="min-w-0 break-all font-mono">{row.session_id || "未记录"}</dd>
                  <dt>工作目录</dt><dd className="min-w-0 break-all font-mono">{row.work_dir || "未记录"}</dd>
                  <dt>状态目录</dt><dd className="min-w-0 break-all font-mono">{row.state_dir || "未记录"}</dd>
                  <dt>映射标识</dt><dd className="min-w-0 break-all font-mono">{row.key}</dd>
                </dl>
              </details>
            </li>
          ))}
        </ul>
        {hiddenCount > 0 && <Button type="button" variant="ghost" size="sm" className="mt-2" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
          {expanded ? <ChevronUp className="h-3 w-3" aria-hidden /> : <ChevronDown className="h-3 w-3" aria-hidden />}
          {expanded ? "收起会话" : `查看其余 ${hiddenCount} 个会话`}
        </Button>}
      </>
    )
  }

  return (
    <Card title="Agent 会话" description="找到任务，在原 Agent 的终端界面继续对话。">
      {renderContent()}
    </Card>
  )
}

/** 调试模式：对话里显示 Stand 完整的处理过程，排查问题时用 */
function RoadmapDebugCard() {
  const debug = useRoadmapDebug((state) => state.debug)
  const setDebug = useRoadmapDebug((state) => state.setDebug)
  const rail = useRoadmapNav((state) => state.rail)
  const setRail = useRoadmapNav((state) => state.setRail)
  return (
    <div className="space-y-2">
      <label className="flex items-center justify-between gap-4 rounded-lg bg-surface-muted/50 px-4 py-3 text-sm">
        <span>调试模式<span className="ml-2 text-xs text-text-muted">对话里显示完整处理过程</span></span>
        <Switch checked={debug} onCheckedChange={setDebug} aria-label="调试模式" />
      </label>
      <label className="flex items-center justify-between gap-4 rounded-lg bg-surface-muted/50 px-4 py-3 text-sm">
        <span>导航放在左侧<span className="ml-2 text-xs text-text-muted">试验：Stand、对话、知识库排成左侧一列，代替顶部标签</span></span>
        <Switch checked={rail} onCheckedChange={setRail} aria-label="导航放在左侧" />
      </label>
    </div>
  )
}
