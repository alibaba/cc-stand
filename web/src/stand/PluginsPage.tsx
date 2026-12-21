import { useMemo, useState, type FormEvent } from "react"
import { Link, useNavigate } from "@tanstack/react-router"
import {
  AlertTriangle,
  BookOpen,
  Check,
  ChevronDown,
  Copy,
  ExternalLink,
  Pin,
  PinOff,
  Play,
  Search,
  Share2,
  ShieldAlert,
  Star,
  Trash2,
  Zap,
} from "lucide-react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { Input, Textarea } from "@/components/ui/input"
import { formControlClass } from "@/components/ui/styles"
import { Switch } from "@/components/ui/switch"
import { StandAvatar } from "@/components/stand-avatar"
import { newCCId, useDeleteCC, usePutCC, type CCRule } from "@/api/stands"
import { cn } from "@/lib/utils"
import { pageBody, pageTitle } from "./layout"
import { permissionRiskLabel, type PluginEntry } from "./plugins"
import {
  isPluginAwaitingAttention,
  isPluginPendingInstall,
  isPluginPendingReapproval,
  resolvePluginIcon,
  usePluginOverlayStore,
  usePluginPinStore,
} from "./plugin-ui"
import { globalStandId, isNamedStand } from "./stands"
import { useSendStandChat } from "./chat"
import { useStandLauncherControl } from "./StandLauncher"
import {
  useInstallPlugin,
  usePluginCcRules,
  usePluginRecipe,
  usePlugins,
  useStands,
  useUninstallPlugin,
  useUpdatePlugin,
} from "./api"

export { resolvePluginIcon }

type PageTab = "discover" | "installed"
type CapabilityFilter = "all" | "page" | "trigger" | "action"

/**
 * 插件管理与发现页：
 * - 顶部分为「发现」与「已安装」两栏（有待确认安装或扩权待重审时自动切到「已安装」并置顶提醒）；
 * - 「已安装」采用紧凑行列表（含固定到导航开关、弹窗/整页打开、触发器 CC、启停与卸载），点击整行弹居中详情；
 * - 「发现」采用画廊卡片 + 能力筛选（全部/带页面/触发器/动作）+ 来源（社区/官方）+ Star/更新排序；
 * - 底部常驻单行「交给全局 Stand 安装或编写插件」输入栏，不抢主视图重心。
 */
export function PluginsPage() {
  const [pageTab, setPageTab] = useState<PageTab | null>(null)
  const [sortBy, setSortBy] = useState<"stars" | "updated">("stars")
  const [search, setSearch] = useState("")
  const [galleryTab, setGalleryTab] = useState<"community" | "official" | null>(null)
  const [capability, setCapability] = useState<CapabilityFilter>("all")
  const [inspectingId, setInspectingId] = useState<string | null>(null)
  const [shareOpen, setShareOpen] = useState(false)
  const [confirming, setConfirming] = useState<PluginEntry | null>(null)
  const [uninstalling, setUninstalling] = useState<PluginEntry | null>(null)
  const [purgeData, setPurgeData] = useState(false)
  const [triggerPlugin, setTriggerPlugin] = useState<PluginEntry | null>(null)

  const plugins = usePlugins(sortBy)
  const { rules: pluginCCRules } = usePluginCcRules()
  const installPlugin = useInstallPlugin()
  const uninstallPlugin = useUninstallPlugin()
  const openPluginModal = usePluginOverlayStore((s) => s.openPluginModal)
  const navigate = useNavigate()

  const installed = useMemo(() => plugins.filter((p) => p.installed), [plugins])
  const pendingLocal = useMemo(() => plugins.filter(isPluginPendingInstall), [plugins])
  const pendingReapproval = useMemo(() => plugins.filter(isPluginPendingReapproval), [plugins])
  const pendingTotal = pendingLocal.length + pendingReapproval.length
  const officialAll = useMemo(() => plugins.filter((p) => p.official), [plugins])
  const communityAll = useMemo(() => plugins.filter((p) => !p.official), [plugins])

  // 有待确认安装/重审项时默认切到「已安装」第一时间呈现；平时点击顶栏「+」进入默认落在「发现」
  const activePageTab: PageTab = pageTab ?? (pendingTotal > 0 ? "installed" : "discover")

  // 发现页默认优先社区画廊；线上社区索引为空时切到官方示例，避免首屏空白
  const activeGalleryTab: "community" | "official" =
    galleryTab ?? (communityAll.length > 0 ? "community" : "official")

  const galleryItems = useMemo(() => {
    const base = activeGalleryTab === "community" ? communityAll : officialAll
    const byCap = base.filter((p) => {
      if (capability === "page") return Boolean(p.page)
      if (capability === "trigger") return Boolean(p.triggers?.length)
      if (capability === "action") return Boolean(p.actions?.length)
      return true
    })
    const q = search.trim().toLowerCase()
    if (!q) return byCap
    return byCap.filter((p) =>
      [p.id, p.name, p.summary, p.author, p.source, ...(p.tags ?? [])]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q)),
    )
  }, [activeGalleryTab, communityAll, officialAll, capability, search])

  const ccCountByPlugin = useMemo(() => {
    const counts: Record<string, number> = {}
    for (const rule of pluginCCRules) {
      if (rule.source.kind !== "plugin") continue
      const pid = rule.source.ref.split(":")[0]
      if (pid) counts[pid] = (counts[pid] ?? 0) + 1
    }
    return counts
  }, [pluginCCRules])

  const inspecting = inspectingId ? plugins.find((p) => p.id === inspectingId) ?? null : null

  const handleOpenPlugin = (plugin: PluginEntry) => {
    const pinned = usePluginPinStore.getState().isPinned(plugin)
    if (plugin.page_kind === "html" && !pinned) {
      openPluginModal(plugin.id)
      return
    }
    if (plugin.page) {
      void navigate({ to: plugin.page })
    }
  }

  const handleConfirmInstall = () => {
    if (!confirming) return
    const target = confirming
    const perms = (target.permissions ?? []).map(({ id }) => id)
    installPlugin.mutate(
      { id: target.id, grantedPermissions: perms, sourceUrl: target.repo_url ?? target.homepage },
      {
        onSuccess: (installedEntry) => {
          setConfirming(null)
          const pageKind = installedEntry?.page_kind ?? target.page_kind
          const page = installedEntry?.page ?? target.page
          if (pageKind === "html") {
            toast.success(`已安装「${target.name}」`, {
              action: {
                label: "立即打开",
                onClick: () => openPluginModal(target.id),
              },
            })
          } else if (page) {
            toast.success(`已安装「${target.name}」`, {
              action: {
                label: "立即打开",
                onClick: () => void navigate({ to: page }),
              },
            })
          } else {
            toast.success(`已安装「${target.name}」`)
          }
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
    <section aria-labelledby="plugins-title" className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background">
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className={cn("space-y-6 pb-8", pageBody)}>
          <header className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-3">
              <h1 id="plugins-title" className={pageTitle}>插件</h1>
              <div role="tablist" aria-label="插件视图" className="inline-flex rounded-lg bg-surface-muted/70 p-0.5 text-xs">
                <button
                  type="button"
                  role="tab"
                  aria-selected={activePageTab === "discover"}
                  onClick={() => setPageTab("discover")}
                  className={cn(
                    "cursor-pointer rounded-md px-3 py-1.5 transition-colors",
                    activePageTab === "discover"
                      ? "bg-surface font-medium text-text-primary shadow-xs"
                      : "text-text-muted hover:text-text-primary",
                  )}
                >
                  发现
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={activePageTab === "installed"}
                  onClick={() => setPageTab("installed")}
                  className={cn(
                    "inline-flex cursor-pointer items-center gap-1.5 rounded-md px-3 py-1.5 transition-colors",
                    activePageTab === "installed"
                      ? "bg-surface font-medium text-text-primary shadow-xs"
                      : "text-text-muted hover:text-text-primary",
                  )}
                >
                  <span>已安装</span>
                  <span className="tabular-nums opacity-70">{installed.length}</span>
                  {pendingTotal > 0 && (
                    <span className="rounded-full bg-warning px-1.5 py-0.2 text-[10px] font-semibold text-white">
                      {pendingTotal} 待确认
                    </span>
                  )}
                </button>
              </div>
            </div>
            <p className="text-xs text-text-muted">
              常用插件可固定到导航栏，其余随时从插件菜单弹窗打开
            </p>
          </header>

          {activePageTab === "installed" ? (
            <div className="space-y-6">
              {pendingLocal.length > 0 && (
                <section aria-labelledby="plugins-pending-install" className="space-y-2.5">
                  <div className="flex items-center justify-between gap-2">
                    <h2 id="plugins-pending-install" className="text-sm font-semibold text-text-primary">
                      待确认安装 · {pendingLocal.length}
                    </h2>
                    <span className="text-xs text-text-muted">已由全局 Stand 或本地就绪，核对权限后生效</span>
                  </div>
                  <div className="divide-y divide-warning/20 overflow-hidden rounded-xl border border-warning/35 bg-warning-soft/35">
                    {pendingLocal.map((plugin) => {
                      const Icon = resolvePluginIcon(plugin)
                      return (
                        <div key={plugin.id} className="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
                          <button
                            type="button"
                            onClick={() => setInspectingId(plugin.id)}
                            className="flex min-w-0 flex-1 items-start gap-3 text-left"
                          >
                            <span className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface text-warning">
                              <Icon className="size-4" aria-hidden />
                            </span>
                            <div className="min-w-0 flex-1 space-y-0.5">
                              <div className="flex flex-wrap items-center gap-2">
                                <span className="text-sm font-medium text-text-primary">{plugin.name}</span>
                                <span className="rounded bg-surface px-1.5 py-0.5 font-mono text-[11px] text-text-muted">
                                  {plugin.id}
                                </span>
                                {plugin.status === "error" ? (
                                  <span className="rounded bg-destructive/10 px-1.5 py-0.5 text-[11px] text-destructive">
                                    清单异常
                                  </span>
                                ) : (
                                  <span className="rounded bg-surface px-1.5 py-0.5 text-[11px] text-primary">
                                    本地已校验
                                  </span>
                                )}
                              </div>
                              {plugin.summary && <p className="truncate text-xs text-text-secondary">{plugin.summary}</p>}
                              {plugin.error && <p className="text-xs text-destructive">{plugin.error}</p>}
                            </div>
                          </button>
                          <div className="flex shrink-0 items-center gap-2">
                            <Button type="button" size="sm" variant="ghost" onClick={() => setInspectingId(plugin.id)}>
                              查看详情
                            </Button>
                            <Button
                              type="button"
                              size="sm"
                              disabled={plugin.status === "error"}
                              onClick={() => setConfirming(plugin)}
                            >
                              同意并安装
                            </Button>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                </section>
              )}

              <section aria-labelledby="plugins-installed" className="space-y-2.5">
                <h2 id="plugins-installed" className="text-sm font-semibold text-text-primary">已安装</h2>
                {installed.length > 0 ? (
                  <div className="divide-y divide-border/60 overflow-hidden rounded-xl border border-border/70 bg-surface">
                    {installed.map((plugin) => (
                      <InstalledPluginRow
                        key={plugin.id}
                        plugin={plugin}
                        ccCount={ccCountByPlugin[plugin.id] ?? 0}
                        onInspect={() => setInspectingId(plugin.id)}
                        onOpen={() => handleOpenPlugin(plugin)}
                        onUninstall={() => { setPurgeData(false); setUninstalling(plugin) }}
                        onManageTriggers={() => setTriggerPlugin(plugin)}
                      />
                    ))}
                  </div>
                ) : (
                  <div className="rounded-xl border border-dashed border-border/70 bg-surface-muted/25 px-5 py-8 text-center">
                    <p className="text-sm text-text-secondary">还没有安装插件</p>
                    <p className="mt-1 text-xs text-text-muted">可以从「发现」浏览安装，或在下方直接让全局 Stand 帮你写一个。</p>
                    <Button type="button" size="sm" variant="secondary" className="mt-3" onClick={() => setPageTab("discover")}>
                      前往发现
                    </Button>
                  </div>
                )}
              </section>
            </div>
          ) : (
            <section aria-labelledby="plugins-gallery" className="space-y-4">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="flex flex-wrap items-center gap-2">
                  <h2 id="plugins-gallery" className="sr-only">插件库</h2>
                  <div role="tablist" aria-label="插件来源" className="inline-flex rounded-lg bg-surface-muted/60 p-0.5 text-xs">
                    <button
                      type="button"
                      role="tab"
                      aria-selected={activeGalleryTab === "community"}
                      onClick={() => setGalleryTab("community")}
                      className={cn(
                        "cursor-pointer rounded-md px-2.5 py-1 transition-colors",
                        activeGalleryTab === "community"
                          ? "bg-surface font-medium text-text-primary shadow-xs"
                          : "text-text-muted hover:text-text-primary",
                      )}
                    >
                      社区 <span className="ml-0.5 tabular-nums opacity-70">{communityAll.length}</span>
                    </button>
                    <button
                      type="button"
                      role="tab"
                      aria-selected={activeGalleryTab === "official"}
                      onClick={() => setGalleryTab("official")}
                      className={cn(
                        "cursor-pointer rounded-md px-2.5 py-1 transition-colors",
                        activeGalleryTab === "official"
                          ? "bg-surface font-medium text-text-primary shadow-xs"
                          : "text-text-muted hover:text-text-primary",
                      )}
                    >
                      官方示例 <span className="ml-0.5 tabular-nums opacity-70">{officialAll.length}</span>
                    </button>
                  </div>

                  <div role="group" aria-label="按能力筛选" className="flex flex-wrap items-center gap-1 text-xs">
                    {(
                      [
                        { id: "all", label: "全部" },
                        { id: "page", label: "带页面" },
                        { id: "trigger", label: "触发器" },
                        { id: "action", label: "动作" },
                      ] as const
                    ).map((opt) => (
                      <button
                        key={opt.id}
                        type="button"
                        aria-pressed={capability === opt.id}
                        onClick={() => setCapability(opt.id)}
                        className={cn(
                          "cursor-pointer rounded-full px-2.5 py-1 transition-colors",
                          capability === opt.id
                            ? "bg-primary-soft font-medium text-primary"
                            : "text-text-muted hover:bg-surface-muted hover:text-text-primary",
                        )}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                </div>

                <div className="flex items-center gap-2">
                  <div className="relative w-44 sm:w-52">
                    <Search className="pointer-events-none absolute left-2.5 top-2 size-3.5 text-text-muted" aria-hidden />
                    <Input
                      value={search}
                      onChange={(e) => setSearch(e.target.value)}
                      placeholder={activeGalleryTab === "community" ? "搜索社区插件" : "搜索官方示例"}
                      aria-label="搜索插件"
                      className="h-8 pl-7 text-xs"
                    />
                  </div>
                  <div className="relative">
                    <select
                      aria-label="排序方式"
                      value={sortBy}
                      onChange={(e) => setSortBy(e.target.value as "stars" | "updated")}
                      className={cn(formControlClass, "h-8 cursor-pointer appearance-none pl-2.5 pr-8 text-xs text-text-secondary")}
                    >
                      <option value="stars">按 Star 排序</option>
                      <option value="updated">按最近更新</option>
                    </select>
                    <ChevronDown
                      className="pointer-events-none absolute right-2.5 top-1/2 size-3.5 -translate-y-1/2 text-text-muted"
                      aria-hidden
                    />
                  </div>
                </div>
              </div>

              {galleryItems.length > 0 ? (
                <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
                  {galleryItems.map((plugin) => (
                    <GalleryCard key={plugin.id} plugin={plugin} onSelect={(p) => setInspectingId(p.id)} />
                  ))}
                </div>
              ) : search.trim() || capability !== "all" ? (
                <p className="rounded-xl border border-dashed border-border/60 py-8 text-center text-sm text-text-muted">
                  当前筛选条件下没有匹配的插件。
                </p>
              ) : (
                <div className="rounded-xl border border-dashed border-border/70 bg-surface-muted/25 px-5 py-6 text-sm text-text-secondary">
                  <p className="font-medium text-text-primary">社区画廊正在等待收录插件</p>
                  <p className="mt-1 text-xs leading-relaxed text-text-muted">
                    公开 GitHub 仓库打上 <code className="rounded bg-surface px-1 py-0.5">cc-stand-plugin</code> Topic，附带{" "}
                    <code className="rounded bg-surface px-1 py-0.5">plugin.yaml</code>、<code className="rounded bg-surface px-1 py-0.5">RECIPE.md</code>{" "}
                    与可选 <code className="rounded bg-surface px-1 py-0.5">preview.png</code> 后会自动收录，按仓库 Star 排序展示作者头像与主页链接。
                  </p>
                  <div className="mt-3 flex flex-wrap gap-2">
                    <Button type="button" size="sm" variant="secondary" onClick={() => setGalleryTab("official")}>
                      查看官方示例
                    </Button>
                    <Button type="button" size="sm" variant="ghost" onClick={() => setShareOpen(true)}>
                      <Share2 className="mr-1.5 size-3.5" aria-hidden />
                      如何发布你的插件
                    </Button>
                  </div>
                </div>
              )}

              <SharePluginStrip open={shareOpen} onToggle={() => setShareOpen((v) => !v)} />
            </section>
          )}
        </div>
      </div>

      {/* 底部常驻单行入口（对标 Magpie 底部安装条）：不打断主视图，随时让全局 Stand 装或写插件 */}
      <div className="shrink-0 border-t border-border/70 bg-surface/95 px-4 py-2.5 backdrop-blur-xs">
        <div className="mx-auto max-w-5xl">
          <AskStand />
        </div>
      </div>

      {/* 安装前权限确认（三档风险：只读 / 本地写入 / 对外写入） */}
      <Dialog open={Boolean(confirming)} onOpenChange={(open) => { if (!open) setConfirming(null) }}>
        {confirming && (
          <DialogContent className="max-w-lg">
            <DialogTitle>安装「{confirming.name}」</DialogTitle>
            <DialogDescription>
              {[confirming.author, confirming.source, confirming.version ? `v${confirming.version}` : ""].filter(Boolean).join(" · ")}
            </DialogDescription>
            {!confirming.official && (
              <div className="mt-2 flex items-start gap-2 rounded-lg border border-warning/35 bg-warning-soft/70 px-3 py-2 text-xs leading-relaxed text-warning">
                <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
                <div>
                  <span className="font-medium">非官方插件：</span>
                  来自社区或本机目录，未经官方审阅。确认授权后将按以下权限运行，数据隔离在{" "}
                  <code className="font-mono">plugin-data/{confirming.id}/</code>。
                </div>
              </div>
            )}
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
                    <dd>
                      {confirming.official ? "安装后默认固定在导航栏" : "安装后可从顶栏插件菜单弹窗打开，也可固定到导航栏"}
                    </dd>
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

      <GalleryDetailDialog
        plugin={inspecting}
        onClose={() => setInspectingId(null)}
        onOpenPage={(p) => {
          setInspectingId(null)
          handleOpenPlugin(p)
        }}
        onRequestInstall={(p) => {
          setInspectingId(null)
          setConfirming(p)
        }}
      />

      <PluginTriggerCCDialog plugin={triggerPlugin} onClose={() => setTriggerPlugin(null)} />
    </section>
  )
}

/** 底部常驻单行入口：让全局 Stand 读 plugins/AGENTS.md 和目标仓库 RECIPE.md 协助审计或编写 */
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
        toast.info("已交给全局 Stand，准备好后会提示你确认权限并安装")
        openLauncher(globalStandId)
      },
      onError: () => openLauncher(globalStandId),
    })
  }

  return (
    <form onSubmit={handleSubmit} className="flex items-center gap-2">
      <span className="hidden shrink-0 text-xs text-text-muted sm:inline">想装或自建插件？</span>
      <Input
        value={text}
        onChange={(e) => setText(e.target.value)}
        aria-label="安装或创建插件，交给全局 Stand 处理"
        placeholder="贴 GitHub 仓库链接，或描述需求让 Stand 帮你写（如「把钉钉审批同步进来」）"
        className="h-9 flex-1 text-xs"
      />
      <Button type="submit" size="sm" className="h-9 shrink-0" disabled={sendChat.isPending || !text.trim()}>
        {sendChat.isPending ? "发送中..." : "交给 Stand"}
      </Button>
    </form>
  )
}

/** 紧凑行项（对标 Magpie「已安装 / 内置」列表行）：点击左侧查看详情与 Stand 权限范围，右侧快捷操作 */
function InstalledPluginRow({
  plugin,
  ccCount,
  onInspect,
  onOpen,
  onUninstall,
  onManageTriggers,
}: {
  plugin: PluginEntry
  ccCount: number
  onInspect: () => void
  onOpen: () => void
  onUninstall: () => void
  onManageTriggers: () => void
}) {
  const update = useUpdatePlugin()
  const pinOverrides = usePluginPinStore((s) => s.overrides)
  const isPinned = usePluginPinStore((s) => s.isPinned)
  const togglePin = usePluginPinStore((s) => s.togglePin)
  const Icon = resolvePluginIcon(plugin)
  const pinned = plugin.id in pinOverrides ? pinOverrides[plugin.id] : isPinned(plugin)
  const isActive = plugin.enabled && (!plugin.status || plugin.status === "active")
  const needsReapproval = plugin.status === "pending_reapproval"

  const handleReapprove = () => {
    const perms = (plugin.permissions ?? []).map(({ id }) => id)
    update.mutate(
      { id: plugin.id, grantedPermissions: perms },
      { onSuccess: () => toast.success(`已重新确认「${plugin.name}」授权`) },
    )
  }

  return (
    <article
      aria-label={plugin.name}
      className={cn(
        "flex flex-wrap items-center justify-between gap-3 px-4 py-3 transition-opacity",
        !plugin.enabled && "opacity-65",
      )}
    >
      <button
        type="button"
        onClick={onInspect}
        className="flex min-w-0 flex-1 items-start gap-3 text-left hover:opacity-95"
      >
        <span className="grid size-9 shrink-0 place-items-center rounded-lg bg-surface-muted text-text-secondary">
          <Icon className="size-4" aria-hidden />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-sm font-medium text-text-primary">{plugin.name}</span>
            {plugin.version && <span className="text-[11px] text-text-muted">v{plugin.version}</span>}
            {plugin.official ? (
              <span className="rounded bg-surface-muted px-1.5 py-0.5 text-[10px] text-text-muted">官方</span>
            ) : (
              <span className="rounded bg-surface-muted px-1.5 py-0.5 font-mono text-[10px] text-text-muted">{plugin.id}</span>
            )}
            {isActive && plugin.page && pinned && (
              <span className="rounded bg-primary-soft/75 px-1.5 py-0.5 text-[10px] text-primary">已固定导航</span>
            )}
            {needsReapproval && (
              <span className="rounded bg-warning-soft px-1.5 py-0.5 text-[10px] font-medium text-warning">
                新增权限待确认
              </span>
            )}
            {plugin.status === "error" && (
              <span className="rounded bg-destructive/10 px-1.5 py-0.5 text-[10px] text-destructive">异常</span>
            )}
          </div>
          {plugin.summary && (
            <p className="mt-0.5 truncate text-xs text-text-secondary">{plugin.summary}</p>
          )}
          {plugin.error && (
            <p className="mt-0.5 text-xs text-destructive">{plugin.error}</p>
          )}
        </div>
      </button>

      <div className="flex shrink-0 flex-wrap items-center gap-1.5">
        {needsReapproval && (
          <Button type="button" size="sm" disabled={update.isPending} onClick={handleReapprove}>
            <ShieldAlert className="mr-1 size-3.5" aria-hidden />
            重新确认授权
          </Button>
        )}
        {isActive && plugin.page && (
          <>
            <Button type="button" variant="secondary" size="sm" className="h-7 px-2.5 text-xs" onClick={onOpen}>
              打开
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="size-7 text-text-muted hover:text-primary"
              aria-label={pinned ? `取消固定${plugin.name}` : `固定${plugin.name}到导航栏`}
              title={pinned ? "从导航栏移出（仍可从插件菜单弹窗打开）" : "固定到导航栏"}
              onClick={() => {
                const next = togglePin(plugin)
                toast.success(next ? `已将「${plugin.name}」固定到导航栏` : `已从导航栏移出「${plugin.name}」`)
              }}
            >
              {pinned ? <PinOff className="size-3.5 text-primary" aria-hidden /> : <Pin className="size-3.5" aria-hidden />}
            </Button>
          </>
        )}
        {Boolean(plugin.triggers?.length) && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 px-2 text-xs text-text-secondary"
            onClick={onManageTriggers}
          >
            <Zap className="mr-1 size-3.5 text-primary" aria-hidden />
            触发器{ccCount > 0 ? ` (${ccCount})` : ""}
          </Button>
        )}
        <Switch
          checked={plugin.enabled}
          disabled={update.isPending}
          onCheckedChange={(checked) =>
            update.mutate(
              { id: plugin.id, enabled: checked },
              { onSuccess: () => toast.success(checked ? `已启用「${plugin.name}」` : `已停用「${plugin.name}」`) },
            )
          }
          aria-label={`启用${plugin.name}`}
        />
        <Button type="button" variant="ghost" size="sm" className="h-7 px-2 text-xs text-text-muted hover:text-destructive" onClick={onUninstall}>
          卸载
        </Button>
      </div>
    </article>
  )
}

/** 绑定插件触发器到 CC（支持 lead_minutes / delay_minutes / grace_minutes / title_keywords 等 when_schema 参数） */
function PluginTriggerCCDialog({ plugin, onClose }: { plugin: PluginEntry | null; onClose: () => void }) {
  const stands = useStands().filter((s) => s.global || isNamedStand(s))
  const { rules } = usePluginCcRules()
  const putCC = usePutCC()
  const deleteCC = useDeleteCC()

  const triggers = plugin?.triggers ?? []
  const [triggerId, setTriggerId] = useState("")
  const [standId, setStandId] = useState("")
  const [leadMinutes, setLeadMinutes] = useState("30")
  const [delayMinutes, setDelayMinutes] = useState("5")
  const [graceMinutes, setGraceMinutes] = useState("0")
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
    if (currentTrigger?.when_schema?.delay_minutes) {
      const n = Number(delayMinutes)
      if (!Number.isNaN(n) && n >= 0) pluginParams.delay_minutes = n
    }
    if (currentTrigger?.when_schema?.grace_minutes) {
      const n = Number(graceMinutes)
      if (!Number.isNaN(n) && n >= 0) pluginParams.grace_minutes = n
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
                const delay = rule.when?.plugin_params?.delay_minutes
                const grace = rule.when?.plugin_params?.grace_minutes
                const paramHint =
                  lead !== undefined
                    ? `（提前 ${String(lead)} 分钟）`
                    : delay !== undefined
                      ? `（结束后 ${String(delay)} 分钟）`
                      : grace !== undefined && Number(grace) > 0
                        ? `（逾期 ${String(grace)} 分钟）`
                        : ""
                return (
                  <div key={rule.id} className="flex items-center justify-between gap-2 rounded-lg bg-surface-muted/45 px-3 py-2 text-xs">
                    <div className="min-w-0 flex-1">
                      <div className="font-medium text-text-primary">
                        {tName}{paramHint} → {stand?.name ?? rule.stand_id}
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
              <div className="relative">
                <select
                  value={currentTriggerId}
                  onChange={(e) => setTriggerId(e.target.value)}
                  className={cn(formControlClass, "h-9 w-full cursor-pointer appearance-none pl-2.5 pr-8 text-sm text-text-primary")}
                >
                  {triggers.map((t) => (
                    <option key={t.id} value={t.id}>{t.name}</option>
                  ))}
                </select>
                <ChevronDown className="pointer-events-none absolute right-2.5 top-1/2 size-4 -translate-y-1/2 text-text-muted" aria-hidden />
              </div>
            </label>

            {currentTrigger?.when_schema?.lead_minutes && (
              <label className="block space-y-1">
                <span className="text-xs text-text-muted">提前多少分钟触发（5 ～ 1440）</span>
                <Input type="number" min={5} max={1440} value={leadMinutes} onChange={(e) => setLeadMinutes(e.target.value)} />
              </label>
            )}

            {currentTrigger?.when_schema?.delay_minutes && (
              <label className="block space-y-1">
                <span className="text-xs text-text-muted">日程结束后延迟多少分钟触发（0 ～ 240）</span>
                <Input type="number" min={0} max={240} value={delayMinutes} onChange={(e) => setDelayMinutes(e.target.value)} />
              </label>
            )}

            {currentTrigger?.when_schema?.grace_minutes && (
              <label className="block space-y-1">
                <span className="text-xs text-text-muted">逾期超过多少分钟后提醒（0 ～ 1440）</span>
                <Input type="number" min={0} max={1440} value={graceMinutes} onChange={(e) => setGraceMinutes(e.target.value)} />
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

/** 对标 herdr.dev/gallery/ 的插件画廊卡片：预览图/摘要 + 作者头像 + 标题 + 作者名 + ★ Star */
function GalleryCard({
  plugin,
  onSelect,
}: {
  plugin: PluginEntry
  onSelect: (plugin: PluginEntry) => void
}) {
  const Icon = resolvePluginIcon(plugin)
  const awaiting = isPluginAwaitingAttention(plugin)

  return (
    <button
      type="button"
      onClick={() => onSelect(plugin)}
      aria-label={`查看插件 ${plugin.name}`}
      className="group flex cursor-pointer flex-col overflow-hidden rounded-xl border border-border/60 bg-surface text-left transition-colors hover:border-primary/45 focus-visible:outline-2 focus-visible:outline-primary"
    >
      <div className="relative aspect-[16/10] w-full overflow-hidden border-b border-border/40 bg-surface-muted/45">
        {plugin.preview_url ? (
          <img
            src={plugin.preview_url}
            alt={`${plugin.name} 预览`}
            loading="lazy"
            className="size-full object-cover transition-transform duration-200 group-hover:scale-[1.02]"
          />
        ) : (
          <GalleryFallbackPreview plugin={plugin} />
        )}
        <div className="pointer-events-none absolute right-2 top-2 flex items-center gap-1">
          {plugin.installed && !awaiting && (
            <span className="rounded-full bg-surface/95 px-2 py-0.5 text-[10px] font-medium text-primary ring-1 ring-primary/25 backdrop-blur-xs">
              已安装
            </span>
          )}
          {awaiting && (
            <span className="rounded-full bg-warning px-2 py-0.5 text-[10px] font-medium text-white shadow-xs">
              {isPluginPendingReapproval(plugin) ? "待重审" : "待安装"}
            </span>
          )}
          {plugin.official && !plugin.installed && (
            <span className="rounded-full bg-surface/95 px-2 py-0.5 text-[10px] font-medium text-text-secondary ring-1 ring-border/70 backdrop-blur-xs">
              官方
            </span>
          )}
        </div>
      </div>

      <div className="flex items-center gap-2.5 px-3 py-2.5">
        {plugin.author_avatar ? (
          <img
            src={plugin.author_avatar}
            alt={plugin.author ?? plugin.name}
            className="size-7 shrink-0 rounded-full object-cover ring-1 ring-border/60"
          />
        ) : (
          <span
            className={cn(
              "grid size-7 shrink-0 place-items-center rounded-lg",
              plugin.installed ? "bg-primary-soft/80 text-primary" : "bg-surface-muted text-text-secondary",
            )}
          >
            <Icon className="size-4" aria-hidden />
          </span>
        )}
        <div className="min-w-0 flex-1">
          <div className="truncate text-sm font-medium text-text-primary">{plugin.name}</div>
          <div className="truncate text-xs text-text-muted">{plugin.author || plugin.source || plugin.id}</div>
        </div>
        {!plugin.official && typeof plugin.stars === "number" && (
          <span className="inline-flex shrink-0 items-center gap-1 text-xs tabular-nums text-text-muted">
            <Star className="size-3.5 fill-current text-warning" aria-hidden />
            {plugin.stars}
          </span>
        )}
      </div>
    </button>
  )
}

function GalleryFallbackPreview({ plugin }: { plugin: PluginEntry }) {
  if (plugin.id === "todos") {
    return (
      <div className="flex size-full flex-col justify-center gap-2 p-3.5 text-left">
        <div className="pr-14 text-[11px] font-medium text-text-secondary">待办 · 钉钉实时同步</div>
        <div className="space-y-1.5">
          {[
            { done: false, text: "确认 4.0 插件设计评审结论" },
            { done: true, text: "补齐官方插件 RECIPE.md" },
            { done: false, text: "跟进到期提醒触发器 CC" },
          ].map((row) => (
            <div key={row.text} className="flex items-center gap-2 rounded-md bg-surface/85 px-2.5 py-1.5 text-[11px] ring-1 ring-border/40">
              <span
                className={cn(
                  "grid size-3.5 shrink-0 place-items-center rounded-full border",
                  row.done ? "border-primary bg-primary text-primary-foreground" : "border-border",
                )}
              >
                {row.done && <Check className="size-2.5" aria-hidden />}
              </span>
              <span className={cn("truncate", row.done ? "text-text-muted line-through" : "text-text-secondary")}>{row.text}</span>
            </div>
          ))}
        </div>
      </div>
    )
  }

  if (plugin.id === "calendar") {
    return (
      <div className="flex size-full flex-col justify-center gap-2 p-3.5 text-left">
        <div className="pr-14 text-[11px] font-medium text-text-secondary">日历 · 会前动态触发</div>
        <div className="grid grid-cols-7 gap-1 rounded-md bg-surface/85 p-2 ring-1 ring-border/40">
          {Array.from({ length: 14 }, (_, i) => {
            const active = i === 9
            const hasEvent = i === 3 || i === 6 || i === 9 || i === 12
            return (
              <div
                key={i}
                className={cn(
                  "flex flex-col items-center justify-center rounded py-1 text-[10px] tabular-nums",
                  active ? "bg-primary text-primary-foreground font-medium" : "text-text-muted",
                )}
              >
                <span>{i + 9}</span>
                <span className={cn("mt-0.5 size-1 rounded-full", hasEvent ? (active ? "bg-primary-foreground" : "bg-primary") : "opacity-0")} />
              </div>
            )
          })}
        </div>
      </div>
    )
  }

  const Icon = resolvePluginIcon(plugin)
  const previewTitle =
    plugin.category ||
    (plugin.page_kind === "html"
      ? `${plugin.name} · 独立页面`
      : plugin.triggers?.length
        ? `${plugin.name} · 自动触发`
        : plugin.name)
  const capabilityRows: { kind: "trigger" | "action"; label: string }[] = [
    ...(plugin.triggers ?? []).slice(0, 1).map((t) => ({ kind: "trigger" as const, label: t.name })),
    ...(plugin.actions ?? []).slice(0, 2).map((a) => ({ kind: "action" as const, label: a.name })),
  ].slice(0, 2)

  return (
    <div className="flex size-full flex-col justify-between gap-2 p-3.5 text-left">
      <div className="space-y-1">
        <div className="flex items-center gap-1.5 pr-16 text-[11px] font-medium text-text-secondary">
          <Icon className="size-3.5 shrink-0 text-primary" aria-hidden />
          <span className="truncate">{previewTitle}</span>
        </div>
        <p className="line-clamp-2 text-[11px] leading-relaxed text-text-muted">
          {plugin.summary || "社区贡献的 cc-stand 插件"}
        </p>
      </div>

      {capabilityRows.length > 0 ? (
        <div className="space-y-1">
          {capabilityRows.map((row) => (
            <div
              key={`${row.kind}-${row.label}`}
              className="flex items-center gap-1.5 rounded-md bg-surface/85 px-2.5 py-1 text-[11px] text-text-secondary ring-1 ring-border/40"
            >
              {row.kind === "trigger" ? (
                <Zap className="size-3 shrink-0 text-primary" aria-hidden />
              ) : (
                <Play className="size-3 shrink-0 text-text-muted" aria-hidden />
              )}
              <span className="truncate">{row.label}</span>
            </div>
          ))}
        </div>
      ) : Boolean(plugin.tags?.length) ? (
        <div className="flex flex-wrap gap-1">
          {plugin.tags?.slice(0, 3).map((tag) => (
            <span key={tag} className="rounded bg-surface/85 px-1.5 py-0.5 text-[10px] text-text-muted ring-1 ring-border/40">
              {tag}
            </span>
          ))}
        </div>
      ) : null}
    </div>
  )
}

/** 居中详情弹窗（已安装行项与发现卡片共用）：能力/权限、Stand 范围、非官方风险提示、RECIPE 与安装/打开 */
function GalleryDetailDialog({
  plugin,
  onClose,
  onOpenPage,
  onRequestInstall,
}: {
  plugin: PluginEntry | null
  onClose: () => void
  onOpenPage: (plugin: PluginEntry) => void
  onRequestInstall: (plugin: PluginEntry) => void
}) {
  const [showRecipe, setShowRecipe] = useState(false)
  const [copied, setCopied] = useState(false)
  const sendChat = useSendStandChat(globalStandId)
  const openLauncher = useStandLauncherControl((state) => state.openForStand)
  const update = useUpdatePlugin()
  const stands = useStands().filter((stand) => stand.global || isNamedStand(stand))

  const isLocalReady = Boolean(plugin && (plugin.official || plugin.installed || plugin.manifest_path))
  const canFetchLocalRecipe = isLocalReady
  const recipeQuery = usePluginRecipe(plugin?.id ?? null, Boolean(plugin && showRecipe && canFetchLocalRecipe))

  const promptText =
    plugin?.install_prompt ||
    (plugin?.repo_url || plugin?.homepage
      ? `请先阅读 plugins/AGENTS.md，审计并协助准备安装这个插件：${plugin.repo_url ?? plugin.homepage}`
      : `请先阅读 plugins/AGENTS.md，查看「${plugin?.name ?? ""}」的能力与权限清单`)

  const handleCopyPrompt = async () => {
    try {
      await navigator.clipboard.writeText(promptText)
      setCopied(true)
      toast.success("已复制提示词")
      setTimeout(() => setCopied(false), 1800)
    } catch {
      toast.error("复制失败，请手动选中复制")
    }
  }

  const handleSendToStand = () => {
    sendChat.mutate(promptText, {
      onSuccess: () => {
        toast.info("已交给全局 Stand，准备好后会提示你确认权限并安装")
        onClose()
        openLauncher(globalStandId)
      },
      onError: () => {
        onClose()
        openLauncher(globalStandId)
      },
    })
  }

  const toggleStand = (standId: string) => {
    if (!plugin) return
    const current = plugin.stand_ids == null ? stands.map(({ id }) => id) : plugin.stand_ids
    const next = current.includes(standId) ? current.filter((id) => id !== standId) : [...current, standId]
    if (next.length === stands.length) {
      update.mutate({ id: plugin.id, resetStandIds: true })
    } else {
      update.mutate({ id: plugin.id, standIds: next })
    }
  }

  const repoHref = plugin?.repo_url || plugin?.homepage

  return (
    <Dialog
      open={Boolean(plugin)}
      onOpenChange={(open) => {
        if (!open) {
          setShowRecipe(false)
          setCopied(false)
          onClose()
        }
      }}
    >
      {plugin && (
        <DialogContent className="max-h-[85vh] max-w-xl overflow-y-auto">
          <div className="text-[11px] text-text-muted">
            {plugin.official ? "官方示例" : "社区插件"} / {plugin.author || plugin.id}
          </div>
          <div className="mt-1 flex items-start justify-between gap-3">
            <div>
              <DialogTitle>{plugin.name}</DialogTitle>
              <DialogDescription className="mt-0.5">
                {[plugin.author, plugin.source, plugin.version ? `v${plugin.version}` : ""].filter(Boolean).join(" · ")}
              </DialogDescription>
            </div>
            {!plugin.official && repoHref && (
              <a
                href={repoHref}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex shrink-0 items-center gap-1 rounded-full border border-border bg-surface px-2.5 py-1 text-xs tabular-nums text-text-secondary hover:border-primary/40 hover:text-primary"
                title="前往 GitHub 为作者点 Star"
              >
                <Star className="size-3.5 fill-current text-warning" aria-hidden />
                <span>{plugin.stars ?? 0}</span>
              </a>
            )}
          </div>

          {!plugin.official && (
            <div className="mt-3 flex items-start gap-2 rounded-lg border border-warning/35 bg-warning-soft/70 px-3 py-2 text-xs leading-relaxed text-warning">
              <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
              <div>
                <span className="font-medium">非官方插件：</span>
                由社区作者或本机创建，未经官方审阅。安装前建议由全局 Stand 通读源码与权限，再由你确认授权。
              </div>
            </div>
          )}

          <div className="mt-3 shrink-0 overflow-hidden rounded-lg border border-border/50 bg-surface-muted/40">
            <div className="aspect-[16/9] min-h-40 w-full">
              {plugin.preview_url ? (
                <img src={plugin.preview_url} alt={`${plugin.name} 预览`} className="size-full object-cover" />
              ) : (
                <GalleryFallbackPreview plugin={plugin} />
              )}
            </div>
          </div>

          {plugin.summary && <p className="mt-3 text-sm text-text-secondary">{plugin.summary}</p>}

          <dl className="mt-3 grid grid-cols-[4rem_minmax(0,1fr)] gap-x-3 gap-y-1.5 rounded-lg bg-surface-muted/40 p-3 text-xs">
            <dt className="text-text-muted">触发器</dt>
            <dd className="text-text-secondary">{plugin.triggers?.map((t) => t.name).join("、") || "无"}</dd>
            <dt className="text-text-muted">动作</dt>
            <dd className="text-text-secondary">{plugin.actions?.map((a) => a.name).join("、") || "无"}</dd>
            <dt className="text-text-muted">页面</dt>
            <dd className="text-text-secondary">
              {plugin.page ? "支持弹窗与独立页打开，可按需固定到导航栏" : "无独立页面，在 CC 中使用"}
            </dd>
            {plugin.installed && (
              <>
                <dt className="text-text-muted">目录</dt>
                <dd className="font-mono text-text-secondary">plugins/{plugin.id}/ · plugin-data/{plugin.id}/</dd>
              </>
            )}
            <dt className="text-text-muted">权限</dt>
            <dd className="space-y-1 text-text-secondary">
              {(plugin.permissions ?? []).length > 0 ? (
                plugin.permissions?.map((perm) => {
                  const badge = permissionRiskLabel(perm.risk)
                  return (
                    <div key={perm.id} className="flex items-center justify-between gap-2">
                      <span>{perm.label}</span>
                      <span
                        className={cn(
                          "shrink-0 rounded px-1.5 py-0.5 text-[10px]",
                          badge.tone === "warn" ? "bg-warning-soft text-warning" : "bg-surface text-text-muted",
                        )}
                      >
                        {badge.text}
                      </span>
                    </div>
                  )
                })
              ) : (
                <span>未声明额外权限（安装前由全局 Stand 通读仓库确认）</span>
              )}
            </dd>
          </dl>

          {plugin.installed && stands.length > 0 && (
            <div className="mt-3 space-y-1.5 rounded-lg border border-border/60 bg-surface p-3 text-xs">
              <div className="font-medium text-text-primary">哪些 Stand 可以使用</div>
              <div className="flex flex-wrap gap-x-3 gap-y-1.5">
                {stands.map((stand) => {
                  const checked = plugin.stand_ids == null || plugin.stand_ids.includes(stand.id)
                  return (
                    <label key={stand.id} className="inline-flex cursor-pointer items-center gap-1.5 text-text-secondary">
                      <input
                        type="checkbox"
                        className="size-3.5 accent-primary"
                        checked={checked}
                        disabled={update.isPending}
                        onChange={() => toggleStand(stand.id)}
                      />
                      <span>{stand.name}</span>
                    </label>
                  )
                })}
              </div>
            </div>
          )}

          {/* 社区插件：对标 Herdr 的「告诉你的 Agent」一键复制 + 直接交给全局 Stand */}
          {!plugin.official && !plugin.installed && (
            <div className="mt-3 space-y-2 rounded-lg border border-border/60 bg-surface p-3">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium text-text-primary">交给全局 Stand 审计并准备安装</span>
                <button
                  type="button"
                  onClick={() => void handleCopyPrompt()}
                  className="inline-flex cursor-pointer items-center gap-1 rounded px-2 py-0.5 text-[11px] text-text-muted hover:bg-surface-muted hover:text-text-primary"
                >
                  {copied ? <Check className="size-3 text-primary" aria-hidden /> : <Copy className="size-3" aria-hidden />}
                  {copied ? "已复制" : "复制提示词"}
                </button>
              </div>
              <p className="rounded bg-surface-muted/60 px-2.5 py-2 font-mono text-[11px] leading-relaxed text-text-secondary break-all">
                {promptText}
              </p>
            </div>
          )}

          {showRecipe && (
            <div className="mt-3 rounded-lg border border-border/60 bg-surface-muted/35 p-3">
              <div className="mb-1.5 flex items-center justify-between text-xs font-medium text-text-secondary">
                <span>RECIPE.md</span>
                {plugin.recipe_url && (
                  <a
                    href={plugin.recipe_url}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="inline-flex items-center gap-1 text-[11px] text-primary hover:underline"
                  >
                    在 GitHub 查看 <ExternalLink className="size-3" aria-hidden />
                  </a>
                )}
              </div>
              {canFetchLocalRecipe ? (
                recipeQuery.isLoading ? (
                  <p className="text-xs text-text-muted">正在读取 RECIPE.md...</p>
                ) : recipeQuery.data?.recipe ? (
                  <pre className="max-h-56 overflow-y-auto whitespace-pre-wrap font-sans text-xs leading-relaxed text-text-secondary">
                    {recipeQuery.data.recipe}
                  </pre>
                ) : (
                  <p className="text-xs text-text-muted">未找到本地 RECIPE.md。</p>
                )
              ) : (
                <p className="text-xs text-text-muted">社区插件的 RECIPE.md 托管在作者 GitHub 仓库，点击上方链接查看。</p>
              )}
            </div>
          )}

          <div className="mt-4 flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5">
              {canFetchLocalRecipe ? (
                <Button type="button" size="sm" variant="ghost" onClick={() => setShowRecipe((v) => !v)}>
                  <BookOpen className="mr-1.5 size-3.5" aria-hidden />
                  {showRecipe ? "收起 RECIPE" : "查看 RECIPE"}
                </Button>
              ) : plugin.recipe_url ? (
                <a
                  href={plugin.recipe_url}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex h-8 items-center gap-1 rounded-md px-2.5 text-xs text-text-secondary hover:bg-surface-muted hover:text-text-primary"
                >
                  <BookOpen className="size-3.5" aria-hidden />
                  查看 RECIPE
                </a>
              ) : null}
              {repoHref && (
                <a
                  href={repoHref}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex h-8 items-center gap-1 rounded-md px-2.5 text-xs text-text-secondary hover:bg-surface-muted hover:text-text-primary"
                >
                  查看 GitHub
                  <ExternalLink className="size-3" aria-hidden />
                </a>
              )}
            </div>

            <div className="flex items-center gap-2">
              <Button type="button" size="sm" variant="ghost" onClick={onClose}>关闭</Button>
              {plugin.installed ? (
                plugin.page ? (
                  plugin.page_kind === "html" ? (
                    <Button type="button" size="sm" onClick={() => onOpenPage(plugin)}>
                      打开{plugin.name}
                    </Button>
                  ) : (
                    <Link
                      to={plugin.page as "/plugins/todos" | "/plugins/calendar"}
                      onClick={onClose}
                      className="inline-flex h-8 items-center gap-1 rounded-md bg-primary px-3 text-xs font-medium text-primary-foreground hover:opacity-90"
                    >
                      打开{plugin.name}
                    </Link>
                  )
                ) : null
              ) : isLocalReady ? (
                <Button
                  type="button"
                  size="sm"
                  disabled={plugin.status === "error"}
                  onClick={() => onRequestInstall(plugin)}
                >
                  同意并安装
                </Button>
              ) : (
                <Button type="button" size="sm" disabled={sendChat.isPending} onClick={handleSendToStand}>
                  {sendChat.isPending ? "发送中..." : "交给全局 Stand"}
                </Button>
              )}
            </div>
          </div>
        </DialogContent>
      )}
    </Dialog>
  )
}

const SHARE_PLUGIN_PROMPT =
  "请先阅读 plugins/AGENTS.md，帮我把当前插件整理成可公开发布到 GitHub 的目录：补齐 plugin.yaml（cc-stand.plugin/v1）和 RECIPE.md（写清用途、触发器/动作、权限边界与验收步骤），并运行 cc-stand plugin check 确认零错误。"

/** 对标 Herdr Gallery 底部的「Share yours — Three steps, no sign up」 */
function SharePluginStrip({ open, onToggle }: { open: boolean; onToggle: () => void }) {
  const [copied, setCopied] = useState(false)
  const sendChat = useSendStandChat(globalStandId)
  const openLauncher = useStandLauncherControl((state) => state.openForStand)

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(SHARE_PLUGIN_PROMPT)
      setCopied(true)
      toast.success("已复制生成提示词")
      setTimeout(() => setCopied(false), 1800)
    } catch {
      toast.error("复制失败")
    }
  }

  return (
    <div className="rounded-xl border border-border/60 bg-surface-muted/25 px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 text-xs">
          <Share2 className="size-3.5 text-text-muted" aria-hidden />
          <span className="font-medium text-text-primary">发布你的插件</span>
          <span className="text-text-muted">3 步，免注册，保留你的 GitHub Star 与作者署名</span>
        </div>
        <button
          type="button"
          onClick={onToggle}
          className="cursor-pointer text-xs text-primary hover:underline"
        >
          {open ? "收起" : "展开步骤"}
        </button>
      </div>

      {open && (
        <ol className="mt-3 grid gap-2.5 border-t border-border/50 pt-3 text-xs sm:grid-cols-3">
          <li className="space-y-1.5 rounded-lg bg-surface p-3 ring-1 ring-border/40">
            <div className="font-medium text-text-primary">1. 生成说明与清单</div>
            <p className="leading-relaxed text-text-muted">
              让全局 Stand 自动写出 <code>plugin.yaml</code> 与 <code>RECIPE.md</code> 并跑过静态校验。
            </p>
            <div className="flex flex-wrap gap-1.5 pt-1">
              <Button type="button" size="sm" variant="secondary" className="h-7 px-2 text-[11px]" onClick={() => void handleCopy()}>
                {copied ? <Check className="mr-1 size-3 text-primary" aria-hidden /> : <Copy className="mr-1 size-3" aria-hidden />}
                {copied ? "已复制" : "复制提示词"}
              </Button>
              <Button
                type="button"
                size="sm"
                variant="default"
                className="h-7 px-2.5 text-[11px]"
                disabled={sendChat.isPending}
                onClick={() =>
                  sendChat.mutate(SHARE_PLUGIN_PROMPT, {
                    onSuccess: () => openLauncher(globalStandId),
                    onError: () => openLauncher(globalStandId),
                  })
                }
              >
                交给 Stand
              </Button>
            </div>
          </li>

          <li className="space-y-1.5 rounded-lg bg-surface p-3 ring-1 ring-border/40">
            <div className="font-medium text-text-primary">2. 推送 GitHub 并加 Topic</div>
            <p className="leading-relaxed text-text-muted">
              将目录（含可选 <code>preview.png</code>）推到公开 GitHub 仓库，并在仓库 About 添加 Topic{" "}
              <code>cc-stand-plugin</code>。单仓库可放多个插件子目录。
            </p>
          </li>

          <li className="space-y-1.5 rounded-lg bg-surface p-3 ring-1 ring-border/40">
            <div className="font-medium text-text-primary">3. 自动收录与 Star 排序</div>
            <p className="leading-relaxed text-text-muted">
              定时索引会自动发现并上架到社区画廊与官网 Gallery，按仓库 <code>★ Star</code> 与最近更新排序，点击直达你的仓库。
            </p>
          </li>
        </ol>
      )}
    </div>
  )
}
