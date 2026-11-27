import * as React from "react"
import { AlertTriangle, CheckCircle2, Download, Play, Plus, RefreshCw, Sparkles, Wrench, XCircle } from "lucide-react"
import { toast } from "sonner"
import { errorToast } from "@/lib/error-toast"
import {
  type PromptProfileCatalog,
  useDaemonControl,
  useDaemonStatus,
  useDwsStatus,
  useDwsInstall,
  useFixDws,
  useGlobalSettings,
  usePromptProfiles,
  useUpdateGlobalSettings,
} from "@/api/queries"
import { DwsDeviceLogin } from "@/components/dws-device-login"
import { DwsIdentityRepair, needsIdentityRepair } from "@/components/dws-identity-repair"
import { Button } from "@/components/ui/button"
import { Segmented } from "@/components/ui/segmented"
import { cn } from "@/lib/utils"
import { buildPromptProfileSource } from "@/lib/prompt-profile"
import type { DWSInstallState, PromptRisk, PromptRole } from "@/types/api"

export function OnboardingPanel({ onAddSubscription }: { onAddSubscription: () => void }) {
  const daemon = useDaemonStatus()
  const daemonControl = useDaemonControl()
  const dws = useDwsStatus()
  const installDws = useDwsInstall()
  const fixDws = useFixDws()
  const [installResult, setInstallResult] = React.useState<DWSInstallState | null>(null)
  const promptProfiles = usePromptProfiles()
  const globalSettings = useGlobalSettings()
  const updateGlobalSettings = useUpdateGlobalSettings()

  const status = dws.data
  const daemonRunning = daemon.data?.running ?? false
  const dwsHealthy = !!status?.installed && !!status.authenticated && !!status.self_ok
  const offline = !daemonRunning || !dwsHealthy
  const issue = status?.auth_error ?? status?.self_error
  const [promptRole, setPromptRole] = React.useState<PromptRole>("general")
  const [promptRisk, setPromptRisk] = React.useState<PromptRisk>("balanced")


  const savedPromptRole = globalSettings.data?.prompt_profile?.role ?? promptProfiles.data?.defaults.role
  const savedPromptRisk = globalSettings.data?.prompt_profile?.risk ?? promptProfiles.data?.defaults.risk

  React.useEffect(() => {
    if (!savedPromptRole || !savedPromptRisk) return
    setPromptRole(savedPromptRole)
    setPromptRisk(savedPromptRisk)
  }, [savedPromptRole, savedPromptRisk])

  const promptProfileDirty = Boolean(
    savedPromptRole && savedPromptRisk &&
    (promptRole !== savedPromptRole || promptRisk !== savedPromptRisk),
  )
  const promptProfileLoading = promptProfiles.isLoading || globalSettings.isLoading

  const handleAddSubscription = () => {
    if (!promptProfileDirty || !globalSettings.data) {
      onAddSubscription()
      return
    }
    updateGlobalSettings.mutate(
      {
        prompt_profile: {
          role: promptRole,
          risk: promptRisk,
          source: buildPromptProfileSource(
            promptProfiles.data?.roles.find((entry) => entry.id === promptRole),
            promptProfiles.data?.risks.find((entry) => entry.id === promptRisk),
          ),
          role_instructions: "",
          risk_instructions: "",
        },
      },
      {
        onSuccess: () => {
          toast.success("工作方式已保存为全局默认")
          onAddSubscription()
        },
        onError: (error) => errorToast(`工作方式保存失败：${error.message}`),
      },
    )
  }

  const handleStartDaemon = () => {
    daemonControl.start.mutate(undefined, {
      onSuccess: () => toast.success("daemon 已启动"),
      onError: (e) => errorToast(`启动失败：${e.message}`),
    })
  }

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
        const msg = data.daemon === "restarted" ? "缓存已刷新，Daemon 已重启" : "DWS 缓存已刷新"
        toast.success(`${msg}，正在重新检测…`)
        void dws.refetch()
      },
      onError: (e) => errorToast(`修复失败：${e.message}`),
    })
  }

  return (
    <div className="flex w-full max-w-3xl flex-col gap-4">
      <div className="rounded-lg border border-border bg-surface p-5 shadow-sm">
        <div className="flex flex-col gap-4 md:flex-row md:items-start md:justify-between">
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              {offline ? (
                <AlertTriangle className="h-5 w-5 shrink-0 text-warning" aria-hidden />
              ) : (
                <CheckCircle2 className="h-5 w-5 shrink-0 text-success" aria-hidden />
              )}
              <h2 className="text-base font-semibold text-text-primary">
                {offline ? "先让 cc-stand 连上钉钉" : "设置工作方式，再创建第一个订阅"}
              </h2>
            </div>
            <p className="mt-2 max-w-2xl text-sm leading-6 text-text-secondary">
              {offline
                ? "当前还没有订阅，并且运行环境未就绪。先处理下面的可用性问题，再选择要监听的单聊或群聊。"
                : "先选择 Agent 的工作重点和谨慎程度，作为所有订阅的全局默认；然后再选择要监听的单聊或群聊。"}
            </p>
          </div>
          <Button
            onClick={handleAddSubscription}
            disabled={offline || promptProfileLoading}
            loading={updateGlobalSettings.isPending}
          >
            <Plus className="h-4 w-4" aria-hidden />
            {promptProfileDirty ? "保存并添加订阅" : "添加订阅"}
          </Button>
        </div>

        {offline ? (
          <>
          <div className="mt-5 grid gap-3 md:grid-cols-2">
            <StatusCard
              title="后台 daemon"
              ok={daemonRunning}
              description={daemonRunning ? "正在轮询和处理消息。" : "未运行时不会处理新消息。"}
              meta={daemon.isLoading ? "正在检测…" : daemon.data?.pid ? `pid ${daemon.data.pid}` : undefined}
              action={
                !daemonRunning ? (
                  <Button size="sm" loading={daemonControl.start.isPending} onClick={handleStartDaemon}>
                    <Play className="h-3 w-3" aria-hidden />
                    启动 daemon
                  </Button>
                ) : null
              }
            />
            <StatusCard
              title="DWS 可用性"
              ok={dwsHealthy}
              description={dwsDescription(status, issue?.hint)}
              meta={status?.bin}
              action={
                <div className="flex flex-wrap gap-2">
                  {status?.installed && <DwsDeviceLogin />}
                  {!status?.installed && (
                    <Button size="sm" loading={installDws.isPending} onClick={handleInstall}>
                      <Download className="h-3 w-3" aria-hidden />
                      {installDws.isPending ? "安装中…" : "一键安装"}
                    </Button>
                  )}
                  {status?.installed && status.authenticated && !status.self_ok && (
                    <Button size="sm" loading={fixDws.isPending} onClick={handleFix}>
                      <Wrench className="h-3 w-3" aria-hidden />
                      修复连接
                    </Button>
                  )}
                  <Button variant="secondary" size="sm" loading={dws.isFetching} onClick={() => void dws.refetch()}>
                    <RefreshCw className="h-3 w-3" aria-hidden />
                    重新检测
                  </Button>
                </div>
              }
            />
          </div>
          {installResult && installResult.status !== "opened" && (
            <p className={cn("mt-3 text-xs", installResult.status === "success" ? "text-success" : "text-destructive")}>
              {installResult.status === "success"
                ? `DWS ${installResult.version} 已安装：${installResult.path}`
                : `DWS 安装失败：${installResult.error ?? "未知错误"}`}
            </p>
          )}
          </>
        ) : (
          <>
            <PromptProfileSetup
              profiles={promptProfiles.data}
              loading={promptProfileLoading}
              error={promptProfiles.error ?? globalSettings.error}
              role={promptRole}
              risk={promptRisk}
              onRoleChange={setPromptRole}
              onRiskChange={setPromptRisk}
              disabled={updateGlobalSettings.isPending}
            />
            <div className="mt-4 grid gap-3 md:grid-cols-3">
              <GuideStep number="1" title="选择工作方式" description="不确定时从“通用 + 适当”开始，之后随时可改。" />
              <GuideStep number="2" title="添加订阅" description="搜索人或群，默认先生成草稿并等待审批。" />
              <GuideStep number="3" title="处理消息" description="待审批、失败和执行中的任务会集中出现在这里。" />
            </div>
          </>
        )}

        {needsIdentityRepair(status) && <DwsIdentityRepair status={status} />}
      </div>
    </div>
  )
}

function PromptProfileSetup({
  profiles,
  loading,
  error,
  role,
  risk,
  onRoleChange,
  onRiskChange,
  disabled,
}: {
  profiles?: PromptProfileCatalog
  loading: boolean
  error: unknown
  role: PromptRole
  risk: PromptRisk
  onRoleChange: (role: PromptRole) => void
  onRiskChange: (risk: PromptRisk) => void
  disabled: boolean
}) {
  const selectedRole = profiles?.roles.find((entry) => entry.id === role)
  const selectedRisk = profiles?.risks.find((entry) => entry.id === risk)

  return (
    <section className="mt-5 rounded-lg border border-primary/20 bg-primary-soft/30 p-4">
      <div className="flex items-start gap-3">
        <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-md bg-primary-soft text-primary">
          <Sparkles className="h-4 w-4" aria-hidden />
        </span>
        <div className="min-w-0">
          <h3 className="text-sm font-semibold text-text-primary">Agent 应该怎么替你工作？</h3>
          <p className="mt-1 text-xs leading-5 text-text-secondary">
            角色决定关注重点，风险偏好决定何时直接推进或先确认；这里保存为全局默认，单个订阅仍可覆盖。
          </p>
        </div>
      </div>

      {loading ? (
        <p className="mt-4 text-xs text-text-muted">正在加载工作方式…</p>
      ) : error || !profiles ? (
        <p className="mt-4 rounded-md bg-warning-soft px-3 py-2 text-xs text-warning">
          工作方式暂时无法加载；可以先添加订阅，之后在设置页补充。
        </p>
      ) : (
        <div className="mt-4 grid gap-4 md:grid-cols-2">
          <div className="space-y-2">
            <div>
              <p className="text-xs font-medium text-text-secondary">主要拿它做什么</p>
              <p className="mt-0.5 text-[11px] text-text-muted">不确定时选“通用”。</p>
            </div>
            <Segmented<PromptRole>
              aria-label="首次配置工作角色"
              value={role}
              onChange={onRoleChange}
              options={profiles.roles.map((entry) => ({
                value: entry.id,
                label: entry.label,
                description: entry.description,
              }))}
              disabled={disabled}
            />
            <p className="min-h-10 text-[11px] leading-5 text-text-muted">{selectedRole?.description}</p>
          </div>

          <div className="space-y-2">
            <div>
              <p className="text-xs font-medium text-text-secondary">希望它多谨慎</p>
              <p className="mt-0.5 text-[11px] text-text-muted">不确定时选“适当”。</p>
            </div>
            <Segmented<PromptRisk>
              aria-label="首次配置风险偏好"
              value={risk}
              onChange={onRiskChange}
              options={profiles.risks.map((entry) => ({
                value: entry.id,
                label: entry.label,
                description: entry.description,
              }))}
              disabled={disabled}
            />
            <p className="min-h-10 text-[11px] leading-5 text-text-muted">{selectedRisk?.description}</p>
          </div>
        </div>
      )}

      <p className="mt-3 text-[11px] leading-5 text-text-muted">
        三档风险都不会覆盖系统固定的最终提交边界；消息是否直接发送仍由每个订阅的发送策略单独决定。模板正文可稍后在设置页查看和编辑。
      </p>
    </section>
  )
}

function StatusCard({
  title,
  ok,
  description,
  meta,
  action,
}: {
  title: string
  ok: boolean
  description: string
  meta?: string
  action?: React.ReactNode
}) {
  return (
    <div className="rounded-md border border-border bg-background p-4">
      <div className="flex items-center gap-2">
        {ok ? (
          <CheckCircle2 className="h-4 w-4 shrink-0 text-success" aria-hidden />
        ) : (
          <XCircle className="h-4 w-4 shrink-0 text-destructive" aria-hidden />
        )}
        <p className={cn("text-sm font-medium", ok ? "text-text-primary" : "text-destructive")}>{title}</p>
      </div>
      <p className="mt-2 text-xs leading-5 text-text-secondary">{description}</p>
      {meta && <p className="mt-1 truncate text-[11px] text-text-muted">{meta}</p>}
      {action && <div className="mt-3">{action}</div>}
    </div>
  )
}

function GuideStep({ number, title, description }: { number: string; title: string; description: string }) {
  return (
    <div className="rounded-md border border-border bg-background p-4">
      <span className="inline-flex h-6 w-6 items-center justify-center rounded bg-primary-soft text-xs font-semibold text-primary">
        {number}
      </span>
      <p className="mt-3 text-sm font-medium text-text-primary">{title}</p>
      <p className="mt-1 text-xs leading-5 text-text-secondary">{description}</p>
    </div>
  )
}

function dwsDescription(status: ReturnType<typeof useDwsStatus>["data"], hint?: string): string {
  if (!status) return "正在检测本机 DWS CLI、登录态和当前用户信息。"
  if (!status.installed) return "未找到 DWS CLI。点击一键安装，或在终端安装后重新检测。"
  if (!status.authenticated) return "DWS 后台未登录。请登录 DWS，可扫码或打开授权链接，直接恢复后台认证环境。"
  if (!status.self_ok) return hint ?? "DWS 已登录，但当前用户信息读取失败。"
  return `DWS 正常${status.self?.nick || status.self?.name ? `：${status.self.nick || status.self.name}` : "。"}`
}
