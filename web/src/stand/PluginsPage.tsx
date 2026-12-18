import { useMemo, useState, type FormEvent } from "react"
import { Link } from "@tanstack/react-router"
import {
  AlertTriangle,
  CalendarDays,
  ExternalLink,
  ListTodo,
  Puzzle,
  Search,
  ShieldAlert,
  Star,
  Trash2,
  Zap,
  type LucideIcon,
} from "lucide-react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { Input, Textarea } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { StandAvatar } from "@/components/stand-avatar"
import { newCCId, useDeleteCC, usePutCC, type CCRule } from "@/api/stands"
import { cn } from "@/lib/utils"
import { pageBody, pageTitle } from "./layout"
import { permissionRiskLabel, type PluginEntry } from "./plugins"
import { globalStandId, isNamedStand } from "./stands"
import { useSendStandChat } from "./chat"
import { useStandLauncherControl } from "./StandLauncher"
import {
  useInstallPlugin,
  usePluginCcRules,
  usePlugins,
  useStands,
  useUninstallPlugin,
  useUpdatePlugin,
} from "./api"

const pluginIcons: Record<string, LucideIcon> = {
  todos: ListTodo,
  calendar: CalendarDays,
}

// 对齐北极星原型（roadmap-web/src/demo/roadmap/session-triggers/PluginsPage.tsx）与 #35 设计文档：
// 顶上是「让 Stand 帮你装」，下面分「已安装」和「插件库（官方 + 社区，支持按 Star / 最近更新排序）」。
export function PluginsPage() {
  const [sortBy, setSortBy] = useState<"stars" | "updated">("stars")
  const [search, setSearch] = useState("")
  const plugins = usePlugins(sortBy)
  const { rules: pluginCCRules } = usePluginCcRules()
  const [confirming, setConfirming] = useState<PluginEntry | null>(null)
  const [uninstalling, setUninstalling] = useState<PluginEntry | null>(null)
  const [purgeData, setPurgeData] = useState(false)
  const [triggerPlugin, setTriggerPlugin] = useState<PluginEntry | null>(null)

  const installPlugin = useInstallPlugin()
  const uninstallPlugin = useUninstallPlugin()

  const installed = plugins.filter((p) => p.installed)
  const available = useMemo(() => {
    const q = search.trim().toLowerCase()
    return plugins.filter((p) => {
      if (p.installed) return false
      if (!q) return true
      return [p.id, p.name, p.summary, p.author, p.source, ...(p.tags ?? [])]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q))
    })
  }, [plugins, search])

  const officialAvailable = available.filter((p) => p.official)
  const communityAvailable = available.filter((p) => !p.official)

  const ccCountByPlugin = useMemo(() => {
    const counts: Record<string, number> = {}
    for (const rule of pluginCCRules) {
      if (rule.source.kind !== "plugin") continue
      const pid = rule.source.ref.split(":")[0]
      if (pid) counts[pid] = (counts[pid] ?? 0) + 1
    }
    return counts
  }, [pluginCCRules])

  const handleConfirmInstall = () => {
    if (!confirming) return
    const target = confirming
    const perms = (target.permissions ?? []).map(({ id }) => id)
    installPlugin.mutate(
      { id: target.id, grantedPermissions: perms, sourceUrl: target.repo_url ?? target.homepage },
      {
        onSuccess: () => {
          toast.success(`已安装「${target.name}」`)
          setConfirming(null)
        },
      },
    )
  }

  const handleConfirmUninstall = () => {
    if (!uninstalling) return
    const target = uninstalling
    uninstallPlugin.mutate(
      { id: target.id, purgeData },
      {
        onSuccess: () => {
          toast.success(`已卸载「${target.name}」`)
          setUninstalling(null)
          setPurgeData(false)
        },
      },
    )
  }

  return (
    <section aria-labelledby="plugins-title" className="min-h-0 min-w-0 flex-1 overflow-y-auto bg-background">
      <div className={cn("space-y-8", pageBody)}>
        <header className="space-y-4">
          <div>
            <h1 id="plugins-title" className={pageTitle}>插件</h1>
            <p className="mt-1 text-sm text-text-muted">
              插件给 Stand 带来新的触发器、动作和产出；有页面的插件出现在导航里，改完目录即生效。
            </p>
          </div>
          <AskStand />
        </header>

        <section aria-labelledby="plugins-installed" className="space-y-3">
          <h2 id="plugins-installed" className="text-sm font-semibold">已安装</h2>
          {installed.length ? (
            installed.map((plugin) => (
              <PluginCard
                key={plugin.id}
                plugin={plugin}
                ccCount={ccCountByPlugin[plugin.id] ?? 0}
                onInstall={setConfirming}
                onUninstall={(p) => { setPurgeData(false); setUninstalling(p) }}
                onManageTriggers={setTriggerPlugin}
              />
            ))
          ) : (
            <p className="text-sm text-text-muted">还没有安装插件，可以从下方插件库直接装。</p>
          )}
        </section>

        <section aria-labelledby="plugins-gallery" className="space-y-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 id="plugins-gallery" className="text-sm font-semibold">插件库</h2>
            <div className="flex items-center gap-2">
              <div className="relative w-44 sm:w-52">
                <Search className="pointer-events-none absolute left-2.5 top-2 size-3.5 text-text-muted" aria-hidden />
                <Input
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  placeholder="搜索插件"
                  aria-label="搜索插件"
                  className="h-8 pl-7 text-xs"
                />
              </div>
              <select
                aria-label="排序方式"
                value={sortBy}
                onChange={(e) => setSortBy(e.target.value as "stars" | "updated")}
                className="h-8 cursor-pointer rounded-md border border-border bg-surface px-2 text-xs text-text-secondary"
              >
                <option value="stars">按 Star 排序</option>
                <option value="updated">按最近更新</option>
              </select>
            </div>
          </div>

          {officialAvailable.length > 0 && (
            <div className="space-y-3">
              {officialAvailable.map((plugin) => (
                <PluginCard
                  key={plugin.id}
                  plugin={plugin}
                  ccCount={0}
                  onInstall={setConfirming}
                  onUninstall={(p) => { setPurgeData(false); setUninstalling(p) }}
                  onManageTriggers={setTriggerPlugin}
                />
              ))}
            </div>
          )}

          {communityAvailable.length > 0 && (
            <div className="space-y-3">
              <div className="text-xs text-text-muted">社区发现（GitHub Topic `cc-stand-plugin` 自动收录，点击 ★ 为贡献者点赞）</div>
              {communityAvailable.map((plugin) => (
                <PluginCard
                  key={plugin.id}
                  plugin={plugin}
                  ccCount={0}
                  onInstall={setConfirming}
                  onUninstall={(p) => { setPurgeData(false); setUninstalling(p) }}
                  onManageTriggers={setTriggerPlugin}
                />
              ))}
            </div>
          )}

          {officialAvailable.length === 0 && communityAvailable.length === 0 && (
            <p className="text-sm text-text-muted">
              {search.trim()
                ? "没有匹配的插件。"
                : "官方插件均已安装。社区插件在 GitHub 仓库打上 cc-stand-plugin Topic 并附 plugin.yaml 与 RECIPE.md 即可被发现，也可以直接贴仓库链接交给上方全局 Stand 安装。"}
            </p>
          )}
        </section>
      </div>

      {/* 安装前权限确认（三档风险：只读 / 本地写入 / 对外写入） */}
      <Dialog open={Boolean(confirming)} onOpenChange={(open) => { if (!open) setConfirming(null) }}>
        {confirming && (
          <DialogContent>
            <DialogTitle>安装「{confirming.name}」</DialogTitle>
            <DialogDescription>
              {[confirming.author, confirming.source, confirming.version ? `v${confirming.version}` : ""].filter(Boolean).join(" · ")}
            </DialogDescription>
            <div className="mt-3 space-y-3 text-sm">
              <div className="rounded-lg bg-surface-muted/55 p-3">
                <div className="mb-1.5 text-xs font-medium text-text-secondary">需要授权</div>
                <ul className="space-y-1.5">
                  {(confirming.permissions ?? []).map((perm) => {
                    const badge = permissionRiskLabel(perm.risk)
                    return (
                      <li key={perm.id} className="flex items-start justify-between gap-2 text-xs">
                        <span>{perm.label}</span>
                        <span
                          className={cn(
                            "shrink-0 rounded px-1.5 py-0.5 text-[11px]",
                            badge.tone === "warn" ? "bg-warning-soft text-warning" : "bg-surface text-text-muted",
                          )}
                        >
                          {badge.text}
                        </span>
                      </li>
                    )
                  })}
                </ul>
              </div>
              <dl className="grid grid-cols-[4rem_minmax(0,1fr)] gap-x-3 gap-y-1.5 text-xs">
                {Boolean(confirming.triggers?.length) && (
                  <>
                    <dt className="text-text-muted">触发器</dt>
                    <dd>{confirming.triggers?.map((t) => t.name).join("、")}</dd>
                  </>
                )}
                {Boolean(confirming.actions?.length) && (
                  <>
                    <dt className="text-text-muted">动作</dt>
                    <dd>{confirming.actions?.map((a) => a.name).join("、")}</dd>
                  </>
                )}
                {confirming.page && (
                  <>
                    <dt className="text-text-muted">页面</dt>
                    <dd>安装后出现在导航（<code>{confirming.page}</code>）</dd>
                  </>
                )}
                <dt className="text-text-muted">放在</dt>
                <dd><code>plugins/{confirming.id}/</code></dd>
              </dl>
            </div>
            <div className="mt-5 flex justify-end gap-2">
              <Button type="button" variant="ghost" onClick={() => setConfirming(null)}>取消</Button>
              <Button type="button" disabled={installPlugin.isPending} onClick={handleConfirmInstall}>
                {installPlugin.isPending ? "安装中..." : "同意并安装"}
              </Button>
            </div>
          </DialogContent>
        )}
      </Dialog>

      {/* 卸载确认：默认保留 plugin-data/<id>/ 独立数据目录 */}
      <Dialog open={Boolean(uninstalling)} onOpenChange={(open) => { if (!open) setUninstalling(null) }}>
        {uninstalling && (
          <DialogContent>
            <DialogTitle>卸载「{uninstalling.name}」</DialogTitle>
            <DialogDescription>
              卸载后会移除 <code>plugins/{uninstalling.id}/</code> 与授权记录，并从导航中移除入口；引用它的 CC 会保留并暂停；外部平台数据不会被删除。
            </DialogDescription>
            <label className="mt-3 flex cursor-pointer items-center gap-2 text-xs text-text-secondary">
              <input
                type="checkbox"
                className="size-3.5 accent-primary"
                checked={purgeData}
                onChange={(e) => setPurgeData(e.target.checked)}
              />
              <span>同时清除插件数据目录（<code>plugin-data/{uninstalling.id}/</code>）</span>
            </label>
            <div className="mt-5 flex justify-end gap-2">
              <Button type="button" variant="ghost" onClick={() => setUninstalling(null)}>取消</Button>
              <Button type="button" variant="destructive" disabled={uninstallPlugin.isPending} onClick={handleConfirmUninstall}>
                {uninstallPlugin.isPending ? "卸载中..." : "确认卸载"}
              </Button>
            </div>
          </DialogContent>
        )}
      </Dialog>

      <PluginTriggerCCDialog plugin={triggerPlugin} onClose={() => setTriggerPlugin(null)} />
    </section>
  )
}

/** 北极星原型核心入口：让全局 Stand 读 plugins/AGENTS.md 和目标仓库 RECIPE.md 协助审计安装 */
function AskStand() {
  const sendChat = useSendStandChat(globalStandId)
  const openLauncher = useStandLauncherControl((state) => state.openForStand)
  const [text, setText] = useState("")

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault()
    const message = text.trim()
    if (!message) return
    const prompt = `请先阅读 plugins/AGENTS.md，按规范审计并协助处理插件需求：${message}\n（完成后运行 cc-stand plugin check 校验，再列出权限由我在插件页点同意安装）`
    sendChat.mutate(prompt, {
      onSuccess: () => {
        setText("")
        openLauncher(globalStandId)
      },
      onError: () => openLauncher(globalStandId),
    })
  }

  return (
    <form onSubmit={handleSubmit} className="flex gap-2 rounded-xl bg-surface-muted/45 p-2">
      <Input
        value={text}
        onChange={(e) => setText(e.target.value)}
        aria-label="让 Stand 帮你装插件"
        placeholder="让 Stand 帮你装：贴插件链接，或说你想要什么，比如「把钉钉审批同步进来」"
        className="border-0 bg-transparent shadow-none focus-visible:ring-0"
      />
      <Button type="submit" className="shrink-0" disabled={sendChat.isPending || !text.trim()}>
        {sendChat.isPending ? "发送中..." : "交给 Stand"}
      </Button>
    </form>
  )
}

function PluginCard({
  plugin,
  ccCount,
  onInstall,
  onUninstall,
  onManageTriggers,
}: {
  plugin: PluginEntry
  ccCount: number
  onInstall: (plugin: PluginEntry) => void
  onUninstall: (plugin: PluginEntry) => void
  onManageTriggers: (plugin: PluginEntry) => void
}) {
  const update = useUpdatePlugin()
  const sendChat = useSendStandChat(globalStandId)
  const openLauncher = useStandLauncherControl((state) => state.openForStand)
  const stands = useStands().filter((stand) => stand.global || isNamedStand(stand))
  const Icon = pluginIcons[plugin.nav_icon ?? plugin.id] ?? Puzzle

  const allAllowed = plugin.stand_ids == null
  const allowed = (standId: string) => allAllowed || (plugin.stand_ids ?? []).includes(standId)
  const toggleStand = (standId: string) => {
    const current = plugin.stand_ids == null ? stands.map(({ id }) => id) : plugin.stand_ids
    const next = current.includes(standId) ? current.filter((id) => id !== standId) : [...current, standId]
    if (next.length === stands.length) {
      update.mutate({ id: plugin.id, resetStandIds: true })
    } else {
      update.mutate({ id: plugin.id, standIds: next })
    }
  }

  const handleReapprove = () => {
    const perms = (plugin.permissions ?? []).map(({ id }) => id)
    update.mutate(
      { id: plugin.id, grantedPermissions: perms },
      { onSuccess: () => toast.success(`已重新确认「${plugin.name}」授权`) },
    )
  }

  const handleInstallCommunityViaStand = () => {
    const prompt = plugin.install_prompt || `请先阅读 plugins/AGENTS.md，审计并协助准备安装社区插件：${plugin.repo_url ?? plugin.homepage ?? plugin.name}`
    sendChat.mutate(prompt, {
      onSuccess: () => openLauncher(globalStandId),
      onError: () => openLauncher(globalStandId),
    })
  }

  const facts = [
    plugin.triggers?.length ? { label: "触发器", value: plugin.triggers.map((t) => t.name).join("、") } : null,
    plugin.actions?.length ? { label: "动作", value: plugin.actions.map((a) => a.name).join("、") } : null,
    plugin.artifacts?.length ? { label: "产出", value: plugin.artifacts.map((a) => a.name).join("、") } : null,
    { label: "页面", value: plugin.page ? "有，出现在导航" : "没有，只在 CC 里用" },
    plugin.permissions?.length ? { label: "授权", value: plugin.permissions.map((p) => p.label).join("；") } : null,
    plugin.installed ? { label: "位置", value: `plugins/${plugin.id}/ · 改完即生效` } : null,
  ].filter(Boolean) as { label: string; value: string }[]

  const isCommunityRemote = !plugin.official && !plugin.installed && Boolean(plugin.repo_url)

  return (
    <article
      aria-label={plugin.name}
      className={cn(
        "rounded-xl bg-surface-muted/45 px-4 py-3.5 transition-opacity",
        plugin.installed && !plugin.enabled && "opacity-60",
      )}
    >
      <header className="flex items-start gap-3">
        <span className="grid size-9 shrink-0 place-items-center rounded-lg bg-surface text-text-secondary">
          <Icon className="size-5" aria-hidden />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="text-sm font-semibold text-text-primary">{plugin.name}</h3>
            {plugin.source && <span className="text-xs font-normal text-text-muted">{plugin.source}</span>}
            {typeof plugin.stars === "number" && plugin.stars > 0 && (
              <a
                href={plugin.repo_url ?? plugin.homepage ?? "#"}
                target="_blank"
                rel="noopener noreferrer"
                title="前往贡献者 GitHub 仓库点 Star"
                className="inline-flex items-center gap-1 rounded-full bg-surface px-2 py-0.5 text-[11px] font-medium text-warning hover:underline"
              >
                <Star className="size-3 fill-current" aria-hidden />
                {plugin.stars}
              </a>
            )}
          </div>
          {plugin.summary && <p className="mt-0.5 text-sm text-text-secondary">{plugin.summary}</p>}
          <p className="mt-0.5 flex flex-wrap items-center gap-1.5 text-xs text-text-muted">
            {plugin.author_avatar && (
              <img src={plugin.author_avatar} alt="" className="size-4 rounded-full" loading="lazy" />
            )}
            <span>{plugin.author}</span>
            {(plugin.repo_url || plugin.homepage) && (
              <>
                <span>·</span>
                <a
                  href={plugin.repo_url ?? plugin.homepage}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="hover:text-primary hover:underline"
                >
                  {(plugin.repo_url ?? plugin.homepage ?? "").replace(/^https?:\/\//, "")}
                </a>
              </>
            )}
          </p>
        </div>

        {plugin.installed ? (
          <div className="flex shrink-0 items-center gap-2">
            {plugin.enabled && plugin.status === "active" && plugin.page && (
              <Link
                to={plugin.page as "/plugins/todos" | "/plugins/calendar"}
                className="inline-flex h-8 items-center gap-1 rounded-md bg-surface px-2.5 text-xs text-text-secondary hover:text-primary"
              >
                打开
                <ExternalLink className="size-3" aria-hidden />
              </Link>
            )}
            <label className="flex cursor-pointer items-center gap-1.5 text-xs text-text-muted">
              {plugin.enabled ? "已启用" : "已停用"}
              <Switch
                checked={plugin.enabled}
                disabled={update.isPending}
                onCheckedChange={(enabled) =>
                  update.mutate(
                    { id: plugin.id, enabled },
                    { onSuccess: () => toast.success(enabled ? `已启用「${plugin.name}」` : `已停用「${plugin.name}」`) },
                  )
                }
                aria-label={`启用${plugin.name}`}
              />
            </label>
            <Button type="button" variant="ghost" size="sm" onClick={() => onUninstall(plugin)}>
              卸载
            </Button>
          </div>
        ) : isCommunityRemote ? (
          <Button type="button" size="sm" className="shrink-0" onClick={handleInstallCommunityViaStand}>
            交给 Stand 装
          </Button>
        ) : (
          <Button type="button" size="sm" className="shrink-0" onClick={() => onInstall(plugin)}>
            安装
          </Button>
        )}
      </header>

      {plugin.status === "pending_reapproval" && (
        <div className="mt-3 ml-12 flex flex-wrap items-center justify-between gap-2 rounded-lg bg-warning-soft px-3 py-2 text-xs text-warning">
          <span className="flex items-center gap-1.5">
            <ShieldAlert className="size-4 shrink-0" aria-hidden />
            {plugin.error || "插件清单新增了权限，需要重新确认授权后生效"}
          </span>
          <Button type="button" size="sm" variant="secondary" onClick={handleReapprove}>
            重新确认授权
          </Button>
        </div>
      )}

      {plugin.status === "error" && (
        <div className="mt-3 ml-12 flex items-center gap-1.5 rounded-lg bg-danger-soft px-3 py-2 text-xs text-danger">
          <AlertTriangle className="size-4 shrink-0" aria-hidden />
          <span>清单校验失败：{plugin.error}</span>
        </div>
      )}

      <dl className="mt-3 grid grid-cols-[3rem_minmax(0,1fr)] gap-x-3 gap-y-1 pl-12 text-xs">
        {facts.map(({ label, value }) => (
          <div key={label} className="contents">
            <dt className="text-text-muted">{label}</dt>
            <dd className="text-text-secondary break-words">{value}</dd>
          </div>
        ))}
      </dl>

      {/* 全局安装，再按 Stand 授权 */}
      {plugin.installed && stands.length > 0 && (
        <fieldset className="mt-3 pl-12">
          <div className="mb-1.5 flex items-center justify-between gap-2">
            <legend className="text-xs text-text-muted">哪些 Stand 能用</legend>
            {Boolean(plugin.triggers?.length) && (
              <button
                type="button"
                onClick={() => onManageTriggers(plugin)}
                className="inline-flex cursor-pointer items-center gap-1 text-xs text-text-secondary hover:text-primary"
              >
                <Zap className="size-3" aria-hidden />
                配置触发器 CC{ccCount > 0 ? `（${ccCount}）` : ""} ›
              </button>
            )}
          </div>
          <div className="flex flex-wrap gap-1.5">
            {stands.map((stand) => (
              <button
                key={stand.id}
                type="button"
                aria-pressed={allowed(stand.id)}
                onClick={() => toggleStand(stand.id)}
                className="cursor-pointer rounded-full px-2.5 py-1 text-xs text-text-secondary ring-1 ring-border transition-colors hover:text-text-primary aria-pressed:bg-primary-soft aria-pressed:text-primary aria-pressed:ring-primary/40"
              >
                {stand.name}
              </button>
            ))}
          </div>
        </fieldset>
      )}
    </article>
  )
}

/** 绑定插件触发器到 CC（支持 lead_minutes / title_keywords 等 when_schema 参数） */
function PluginTriggerCCDialog({ plugin, onClose }: { plugin: PluginEntry | null; onClose: () => void }) {
  const stands = useStands().filter((s) => s.global || isNamedStand(s))
  const { rules } = usePluginCcRules()
  const putCC = usePutCC()
  const deleteCC = useDeleteCC()

  const triggers = plugin?.triggers ?? []
  const [triggerId, setTriggerId] = useState("")
  const [standId, setStandId] = useState("")
  const [leadMinutes, setLeadMinutes] = useState("30")
  const [keywords, setKeywords] = useState("")
  const [prompt, setPrompt] = useState("")

  const currentTriggerId = triggerId || triggers[0]?.id || ""
  const currentStandId = standId || stands[0]?.id || "root"
  const currentTrigger = triggers.find((t) => t.id === currentTriggerId)

  const pluginRules = plugin
    ? rules.filter((r) => r.source.kind === "plugin" && r.source.ref.startsWith(`${plugin.id}:`))
    : []

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault()
    if (!plugin || !currentTriggerId || !currentStandId) return
    const pluginParams: Record<string, unknown> = {}
    if (currentTrigger?.when_schema?.lead_minutes) {
      const n = Number(leadMinutes)
      if (!Number.isNaN(n) && n >= 5) pluginParams.lead_minutes = n
    }
    if (currentTrigger?.when_schema?.title_keywords && keywords.trim()) {
      pluginParams.title_keywords = keywords.split(/[,，、\n]/).map((s) => s.trim()).filter(Boolean)
    }
    const rule: CCRule = {
      id: newCCId(),
      stand_id: currentStandId,
      folder: `plugin-${plugin.id}`,
      state: "active",
      source: { kind: "plugin", ref: `${plugin.id}:${currentTriggerId}` },
      when: Object.keys(pluginParams).length ? { plugin_params: pluginParams } : undefined,
      prompt: prompt.trim() || undefined,
    }
    putCC.mutate(rule, {
      onSuccess: () => {
        toast.success("已添加插件触发器 CC")
        setPrompt("")
        setKeywords("")
      },
    })
  }

  return (
    <Dialog open={Boolean(plugin)} onOpenChange={(open) => { if (!open) onClose() }}>
      {plugin && (
        <DialogContent className="max-w-lg">
          <DialogTitle>触发器 CC · {plugin.name}</DialogTitle>
          <DialogDescription>
            配置何时把「{plugin.name}」事件交给指定 Stand 处理（日程改期时触发时间自动随之重算）。
          </DialogDescription>

          {pluginRules.length > 0 && (
            <div className="mt-3 space-y-1.5">
              <div className="text-xs font-medium text-text-secondary">已配置的规则（{pluginRules.length}）</div>
              {pluginRules.map((rule) => {
                const tid = rule.source.ref.split(":")[1] ?? ""
                const tName = triggers.find((t) => t.id === tid)?.name ?? tid
                const stand = stands.find((s) => s.id === rule.stand_id)
                const lead = rule.when?.plugin_params?.lead_minutes
                return (
                  <div key={rule.id} className="flex items-center justify-between gap-2 rounded-lg bg-surface-muted/45 px-3 py-2 text-xs">
                    <div className="min-w-0 flex-1">
                      <div className="font-medium text-text-primary">
                        {tName}{lead ? `（提前 ${String(lead)} 分钟）` : ""} → {stand?.name ?? rule.stand_id}
                      </div>
                      {rule.prompt && <div className="mt-0.5 truncate text-text-muted">{rule.prompt}</div>}
                    </div>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      aria-label="删除触发规则"
                      onClick={() => deleteCC.mutate(rule.id, { onSuccess: () => toast.success("已删除触发规则") })}
                    >
                      <Trash2 className="size-3.5 text-text-muted hover:text-destructive" aria-hidden />
                    </Button>
                  </div>
                )
              })}
            </div>
          )}

          <form onSubmit={handleSubmit} className="mt-3 space-y-3 border-t border-border/60 pt-3 text-sm">
            <label className="block space-y-1">
              <span className="text-xs text-text-muted">触发条件</span>
              <select
                value={currentTriggerId}
                onChange={(e) => setTriggerId(e.target.value)}
                className="h-9 w-full rounded-md border border-border bg-surface px-2.5 text-sm text-text-primary"
              >
                {triggers.map((t) => (
                  <option key={t.id} value={t.id}>{t.name}</option>
                ))}
              </select>
            </label>

            {currentTrigger?.when_schema?.lead_minutes && (
              <label className="block space-y-1">
                <span className="text-xs text-text-muted">提前多少分钟触发（5 ～ 1440）</span>
                <Input type="number" min={5} max={1440} value={leadMinutes} onChange={(e) => setLeadMinutes(e.target.value)} />
              </label>
            )}

            {currentTrigger?.when_schema?.title_keywords && (
              <label className="block space-y-1">
                <span className="text-xs text-text-muted">标题关键词过滤（可选，逗号分隔）</span>
                <Input value={keywords} onChange={(e) => setKeywords(e.target.value)} placeholder="例如：评审，周会" />
              </label>
            )}

            <div className="space-y-1">
              <span className="text-xs text-text-muted">交给哪个 Stand</span>
              <div className="flex flex-wrap gap-1.5">
                {stands.map((s) => (
                  <button
                    key={s.id}
                    type="button"
                    onClick={() => setStandId(s.id)}
                    className={cn(
                      "inline-flex cursor-pointer items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs",
                      currentStandId === s.id ? "border-primary bg-primary-soft text-primary" : "border-border bg-surface text-text-secondary hover:bg-surface-muted",
                    )}
                  >
                    <StandAvatar name={s.name} character={s.character} className="size-4" />
                    <span>{s.name}</span>
                  </button>
                ))}
              </div>
            </div>

            <label className="block space-y-1">
              <span className="text-xs text-text-muted">处理要求（可选）</span>
              <Textarea rows={2} value={prompt} onChange={(e) => setPrompt(e.target.value)} placeholder="例如：整理上次会议遗留问题和评审要点" />
            </label>

            <div className="flex justify-end gap-2">
              <Button type="button" variant="ghost" onClick={onClose}>关闭</Button>
              <Button type="submit" disabled={putCC.isPending}>
                {putCC.isPending ? "保存中..." : "添加规则"}
              </Button>
            </div>
          </form>
        </DialogContent>
      )}
    </Dialog>
  )
}
