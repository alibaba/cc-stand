import { useMemo, useState, type FormEvent } from "react"
import { useNavigate } from "@tanstack/react-router"
import {
  AlertTriangle,
  BookOpen,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Download,
  ExternalLink,
  FolderInput,
  Pin,
  PinOff,
  Search,
  Share2,
  ShieldAlert,
  ShieldCheck,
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
import { AgentMarkdown } from "@/components/ui/agent-markdown"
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
  useImportPlugin,
  useInstallPlugin,
  usePluginCcRules,
  usePluginGallerySource,
  usePluginRecipe,
  usePlugins,
  useStands,
  useUninstallPlugin,
  useUpdatePlugin,
  useUpdatePluginGallerySource,
} from "./api"

export { resolvePluginIcon }

type PageTab = "discover" | "installed"
type SourceFilter = "all" | "official" | "community" | "local" | "uninstalled"

/** 判断输入是否为可直接导入的 GitHub 仓库或本机文件夹路径（零 Token 静态校验导入） */
export function isDirectPluginSource(raw: string): boolean {
  const s = raw.trim()
  if (!s || /\s/.test(s)) return false
  if (/^github:[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+/i.test(s)) return true
  if (/^https?:\/\/github\.com\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+/i.test(s)) return true
  if (s.startsWith("/") || s.startsWith("~/") || s.startsWith("~\\") || /^[A-Za-z]:[\\/]/.test(s)) return true
  return false
}

function formatPluginDate(iso?: string): string {
  if (!iso) return "本地"
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso.slice(0, 10)
  return `${d.getFullYear()}年${d.getMonth() + 1}月${d.getDate()}日`
}

function pluginTrustKind(plugin: PluginEntry): "official" | "local" | "community" {
  if (plugin.official) return "official"
  if (!plugin.repo_url && plugin.manifest_path) return "local"
  return "community"
}

/**
 * 插件管理与发现页（吸收 Magpie 紧凑信息卡、统一发现视图、骨架屏直出 Markdown 文档与索引源配置，
 * 结合 cc-stand 的 Stand 编写插件与本人授权边界）：
 * - 顶层只有「发现」与「已安装」两栏（无二级来源套娃 Tab）；
 * - 统一输入条支持 github:owner/repo 与本机文件夹快速静态导入（0 Token 进权限确认窗），也支持自然语言交给 Stand 编写；
 * - 「发现」采用紧凑 3 行信息卡 + 右上角来源/排序轻筛选 + 存在多个业务分类时自动分块；
 * - 点击卡片或已安装行弹出居中详情窗：右上角主按钮 + 4 格元数据 + 源码/RECIPE 外链 + 骨架屏直出 Markdown。
 */
export function PluginsPage() {
  const [pageTab, setPageTab] = useState<PageTab | null>(null)
  const [sortBy, setSortBy] = useState<"stars" | "updated">("stars")
  const [sourceFilter, setSourceFilter] = useState<SourceFilter>("all")
  const [categoryFilter, setCategoryFilter] = useState<string>("all")
  const [search, setSearch] = useState("")
  const [inspectingId, setInspectingId] = useState<string | null>(null)
  const [shareOpen, setShareOpen] = useState(false)
  const [sourceModalOpen, setSourceModalOpen] = useState(false)
  const [confirming, setConfirming] = useState<PluginEntry | null>(null)
  const [uninstalling, setUninstalling] = useState<PluginEntry | null>(null)
  const [purgeData, setPurgeData] = useState(false)
  const [triggerPlugin, setTriggerPlugin] = useState<PluginEntry | null>(null)

  const plugins = usePlugins(sortBy)
  const { rules: pluginCCRules } = usePluginCcRules()
  const gallerySource = usePluginGallerySource()
  const installPlugin = useInstallPlugin()
  const uninstallPlugin = useUninstallPlugin()
  const importPlugin = useImportPlugin()
  const openPluginModal = usePluginOverlayStore((s) => s.openPluginModal)
  const navigate = useNavigate()

  const installed = useMemo(() => plugins.filter((p) => p.installed), [plugins])
  const pendingLocal = useMemo(() => plugins.filter(isPluginPendingInstall), [plugins])
  const pendingReapproval = useMemo(() => plugins.filter(isPluginPendingReapproval), [plugins])
  const pendingTotal = pendingLocal.length + pendingReapproval.length

  // 有待确认安装/重审项时默认切到「已安装」第一时间呈现；平时进入默认落在「发现」
  const activePageTab: PageTab = pageTab ?? (pendingTotal > 0 ? "installed" : "discover")

  // 来源过滤后的全部插件（官方 + 本地 + 社区统一在「发现」里展示，不再拆空壳二级 Tab）
  const sourceFiltered = useMemo(() => {
    return plugins.filter((p) => {
      if (sourceFilter === "official") return Boolean(p.official)
      if (sourceFilter === "community") return pluginTrustKind(p) === "community"
      if (sourceFilter === "local") return pluginTrustKind(p) === "local"
      if (sourceFilter === "uninstalled") return !p.installed
      return true
    })
  }, [plugins, sourceFilter])

  // 动态按业务 category 聚合（只有存在 >= 2 个分类时才显示分类条与分块视图）
  const categories = useMemo(() => {
    const counts = new Map<string, number>()
    for (const p of sourceFiltered) {
      const cat = p.category?.trim() || (p.official ? "办公协同" : "社区扩展")
      counts.set(cat, (counts.get(cat) ?? 0) + 1)
    }
    return Array.from(counts.entries()).map(([name, count]) => ({ name, count }))
  }, [sourceFiltered])

  const activeCategory =
    categoryFilter === "all" || categories.some((c) => c.name === categoryFilter) ? categoryFilter : "all"

  const discoverItems = useMemo(() => {
    const q = search.trim().toLowerCase()
    return sourceFiltered.filter((p) => {
      if (activeCategory !== "all") {
        const cat = p.category?.trim() || (p.official ? "办公协同" : "社区扩展")
        if (cat !== activeCategory) return false
      }
      if (!q) return true
      return [p.id, p.name, p.summary, p.author, p.source, p.category, ...(p.tags ?? [])]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q))
    })
  }, [sourceFiltered, activeCategory, search])

  // 当选择「全部」且未搜索、且存在多个分类时，按分类分块展示（对标 Magpie 分区视图）
  const groupedDiscover = useMemo(() => {
    if (activeCategory !== "all" || search.trim() || categories.length < 2) {
      return null
    }
    const groups = new Map<string, PluginEntry[]>()
    for (const p of discoverItems) {
      const cat = p.category?.trim() || (p.official ? "办公协同" : "社区扩展")
      const list = groups.get(cat) ?? []
      list.push(p)
      groups.set(cat, list)
    }
    return Array.from(groups.entries()).map(([name, items]) => ({ name, items }))
  }, [activeCategory, search, categories.length, discoverItems])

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

  /** 对社区远程插件点击「安装」：先走零 Token 静态导入，校验通过立刻弹出权限确认窗 */
  const handleQuickImportAndConfirm = (plugin: PluginEntry) => {
    const targetURL = plugin.repo_url || plugin.homepage
    if (!targetURL) {
      setInspectingId(plugin.id)
      return
    }
    importPlugin.mutate(targetURL, {
      onSuccess: (res) => {
        if (res?.plugin) {
          setConfirming(res.plugin)
        }
      },
    })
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

  const sourceInfo = gallerySource.data
  const sourceLabel =
    sourceInfo?.source === "custom"
      ? "自定义"
      : sourceInfo?.source === "env"
        ? "环境变量"
        : sourceInfo?.source === "disabled"
          ? "已关闭"
          : "默认"

  return (
    <section aria-labelledby="plugins-title" className="min-h-0 min-w-0 flex-1 overflow-y-auto bg-background">
      <div className={cn("space-y-5 pb-12", pageBody)}>
        <header className="space-y-4">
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
                发现 <span className="ml-0.5 tabular-nums opacity-70">{plugins.length}</span>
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

          <ImportOrAskStandBar onImported={(entry) => setConfirming(entry)} />
        </header>

        {activePageTab === "installed" ? (
          <div className="space-y-6">
            {pendingLocal.length > 0 && (
              <section aria-labelledby="plugins-pending-install" className="space-y-2.5">
                <div className="flex items-center justify-between gap-2">
                  <h2 id="plugins-pending-install" className="text-sm font-semibold text-text-primary">
                    待确认安装 · {pendingLocal.length}
                  </h2>
                  <span className="text-xs text-text-muted">已由导入或全局 Stand 就绪，核对权限后生效</span>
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
                  <p className="mt-1 text-xs text-text-muted">可以从「发现」浏览安装，或在上方直接导入仓库、本地目录或让 Stand 编写。</p>
                  <Button type="button" size="sm" variant="secondary" className="mt-3" onClick={() => setPageTab("discover")}>
                    前往发现
                  </Button>
                </div>
              )}
            </section>
          </div>
        ) : (
          <section aria-labelledby="plugins-gallery" className="space-y-5">
            <h2 id="plugins-gallery" className="sr-only">发现插件</h2>
            <div className="flex flex-wrap items-center justify-between gap-2.5">
              <div className="flex flex-wrap items-center gap-1.5">
                {categories.length >= 2 && (
                  <div role="tablist" aria-label="插件分类" className="flex flex-wrap items-center gap-1 text-xs">
                    <button
                      type="button"
                      role="tab"
                      aria-selected={activeCategory === "all"}
                      onClick={() => setCategoryFilter("all")}
                      className={cn(
                        "cursor-pointer rounded-md px-2.5 py-1 transition-colors",
                        activeCategory === "all"
                          ? "bg-primary-soft font-medium text-primary"
                          : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
                      )}
                    >
                      全部 <span className="ml-0.5 tabular-nums opacity-70">{sourceFiltered.length}</span>
                    </button>
                    {categories.map((cat) => (
                      <button
                        key={cat.name}
                        type="button"
                        role="tab"
                        aria-selected={activeCategory === cat.name}
                        onClick={() => setCategoryFilter(cat.name)}
                        className={cn(
                          "cursor-pointer rounded-md px-2.5 py-1 transition-colors",
                          activeCategory === cat.name
                            ? "bg-primary-soft font-medium text-primary"
                            : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
                        )}
                      >
                        {cat.name} <span className="ml-0.5 tabular-nums opacity-70">{cat.count}</span>
                      </button>
                    ))}
                  </div>
                )}
              </div>

              <div className="flex flex-wrap items-center gap-2">
                <div className="relative w-44 sm:w-52">
                  <Search className="pointer-events-none absolute left-2.5 top-2 size-3.5 text-text-muted" aria-hidden />
                  <Input
                    value={search}
                    onChange={(e) => setSearch(e.target.value)}
                    placeholder="搜索插件名称或作者"
                    aria-label="搜索插件"
                    className="h-8 pl-7 text-xs"
                  />
                </div>
                <div className="relative">
                  <select
                    aria-label="插件来源"
                    value={sourceFilter}
                    onChange={(e) => setSourceFilter(e.target.value as SourceFilter)}
                    className={cn(formControlClass, "h-8 cursor-pointer appearance-none pl-2.5 pr-7 text-xs text-text-secondary")}
                  >
                    <option value="all">来源 全部</option>
                    <option value="official">cc-stand 官方</option>
                    <option value="community">社区插件</option>
                    <option value="local">本地插件</option>
                    <option value="uninstalled">只看未安装</option>
                  </select>
                  <ChevronDown
                    className="pointer-events-none absolute right-2 top-1/2 size-3.5 -translate-y-1/2 text-text-muted"
                    aria-hidden
                  />
                </div>
                <div className="relative">
                  <select
                    aria-label="排序方式"
                    value={sortBy}
                    onChange={(e) => setSortBy(e.target.value as "stars" | "updated")}
                    className={cn(formControlClass, "h-8 cursor-pointer appearance-none pl-2.5 pr-7 text-xs text-text-secondary")}
                  >
                    <option value="stars">按 Star 排序</option>
                    <option value="updated">按最近更新</option>
                  </select>
                  <ChevronDown
                    className="pointer-events-none absolute right-2 top-1/2 size-3.5 -translate-y-1/2 text-text-muted"
                    aria-hidden
                  />
                </div>
              </div>
            </div>

            {groupedDiscover ? (
              <div className="space-y-6">
                {groupedDiscover.map((group) => (
                  <div key={group.name} className="space-y-2.5">
                    <div className="flex items-center justify-between">
                      <div className="flex items-center gap-2">
                        <h3 className="text-xs font-semibold text-text-primary">{group.name}</h3>
                        <span className="text-xs tabular-nums text-text-muted">{group.items.length}</span>
                      </div>
                      <button
                        type="button"
                        onClick={() => setCategoryFilter(group.name)}
                        className="inline-flex cursor-pointer items-center gap-0.5 text-xs text-text-muted hover:text-primary"
                      >
                        查看全部
                        <ChevronRight className="size-3.5" aria-hidden />
                      </button>
                    </div>
                    <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
                      {group.items.map((plugin) => (
                        <DiscoverPluginCard
                          key={plugin.id}
                          plugin={plugin}
                          importing={importPlugin.isPending && importPlugin.variables === (plugin.repo_url || plugin.homepage)}
                          onSelect={() => setInspectingId(plugin.id)}
                          onOpen={() => handleOpenPlugin(plugin)}
                          onInstall={() => {
                            if (plugin.official || plugin.manifest_path) {
                              setConfirming(plugin)
                            } else {
                              handleQuickImportAndConfirm(plugin)
                            }
                          }}
                        />
                      ))}
                    </div>
                  </div>
                ))}
              </div>
            ) : discoverItems.length > 0 ? (
              <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
                {discoverItems.map((plugin) => (
                  <DiscoverPluginCard
                    key={plugin.id}
                    plugin={plugin}
                    importing={importPlugin.isPending && importPlugin.variables === (plugin.repo_url || plugin.homepage)}
                    onSelect={() => setInspectingId(plugin.id)}
                    onOpen={() => handleOpenPlugin(plugin)}
                    onInstall={() => {
                      if (plugin.official || plugin.manifest_path) {
                        setConfirming(plugin)
                      } else {
                        handleQuickImportAndConfirm(plugin)
                      }
                    }}
                  />
                ))}
              </div>
            ) : (
              <div className="rounded-xl border border-dashed border-border/70 bg-surface-muted/25 px-5 py-8 text-center text-sm text-text-muted">
                {search.trim() ? `没有匹配「${search.trim()}」的插件。` : "当前筛选条件下暂无插件。"}
              </div>
            )}

            {/* 页底安全说明、索引源配置与发布引导（对标 Magpie 页底信息条） */}
            <footer className="space-y-3 border-t border-border/60 pt-4 text-xs text-text-muted">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-1.5">
                  <ShieldCheck className="size-3.5 shrink-0 text-primary" aria-hidden />
                  <span>插件是第三方代码：权限与外发动作均受 cc-stand 授权与发送策略约束，请只安装信任来源。</span>
                </div>
                <button
                  type="button"
                  onClick={() => setShareOpen((v) => !v)}
                  className="inline-flex cursor-pointer items-center gap-1 rounded-md border border-border/70 bg-surface px-2.5 py-1 text-xs text-text-secondary transition-colors hover:border-primary/40 hover:text-primary"
                >
                  <Share2 className="size-3" aria-hidden />
                  {shareOpen ? "收起编写引导" : "编写与发布插件"}
                </button>
              </div>

              {shareOpen && <SharePluginGuide />}

              <div className="flex flex-wrap items-center justify-between gap-2 text-[11px]">
                <div className="flex min-w-0 items-center gap-2">
                  <span className="shrink-0">索引源</span>
                  <code className="truncate rounded bg-surface-muted/70 px-1.5 py-0.5 font-mono text-text-secondary">
                    {sourceInfo?.url || "已关闭远程索引"}
                  </code>
                  <span className="shrink-0 text-text-muted">（{sourceLabel}）</span>
                </div>
                <button
                  type="button"
                  onClick={() => setSourceModalOpen(true)}
                  className="shrink-0 cursor-pointer text-text-secondary hover:text-primary hover:underline"
                >
                  修改
                </button>
              </div>
            </footer>
          </section>
        )}
      </div>

      {/* 安装前权限确认（三档风险：只读 / 本地写入 / 对外写入）：顶栏与底栏固定，仅中间滚动 */}
      <Dialog open={Boolean(confirming)} onOpenChange={(open) => { if (!open) setConfirming(null) }}>
        {confirming && (
          <DialogContent className="flex max-h-[85vh] max-w-lg flex-col gap-0 overflow-hidden p-0">
            <div className="shrink-0 border-b border-border/60 px-5 py-4 pr-11">
              <DialogTitle>安装「{confirming.name}」</DialogTitle>
              <DialogDescription className="mt-0.5">
                {[confirming.author, confirming.source, confirming.version ? `v${confirming.version}` : ""].filter(Boolean).join(" · ")}
              </DialogDescription>
            </div>
            <div className="min-h-0 flex-1 space-y-3 overflow-y-auto overscroll-contain px-5 py-4 text-sm">
              {!confirming.official && (
                <div className="flex items-start gap-2 rounded-lg border border-warning/35 bg-warning-soft/70 px-3 py-2 text-xs leading-relaxed text-warning">
                  <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
                  <div>
                    <span className="font-medium">非官方插件：</span>
                    来自社区或本机目录，未经官方审阅。确认授权后将按以下权限运行，数据隔离在{" "}
                    <code className="font-mono">plugin-data/{confirming.id}/</code>。
                  </div>
                </div>
              )}
              <div className="rounded-lg bg-surface-muted/55 p-3">
                <div className="mb-1.5 text-xs font-medium text-text-secondary">需要授权</div>
                {(confirming.permissions ?? []).length > 0 ? (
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
                ) : (
                  <p className="text-xs text-text-muted">未声明额外敏感权限。</p>
                )}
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
                <dt className="text-text-muted">目录</dt>
                <dd><code>plugins/{confirming.id}/</code></dd>
              </dl>
            </div>
            <div className="flex shrink-0 justify-end gap-2 border-t border-border/60 bg-surface-muted/25 px-5 py-3">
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

      <PluginDetailDialog
        plugin={inspecting}
        importing={Boolean(inspecting && importPlugin.isPending && importPlugin.variables === (inspecting.repo_url || inspecting.homepage))}
        onClose={() => setInspectingId(null)}
        onOpenPage={(p) => {
          setInspectingId(null)
          handleOpenPlugin(p)
        }}
        onRequestInstall={(p) => {
          setInspectingId(null)
          if (p.official || p.manifest_path) {
            setConfirming(p)
          } else {
            handleQuickImportAndConfirm(p)
          }
        }}
      />

      <PluginSourceDialog
        open={sourceModalOpen}
        current={sourceInfo}
        onClose={() => setSourceModalOpen(false)}
      />

      <PluginTriggerCCDialog plugin={triggerPlugin} onClose={() => setTriggerPlugin(null)} />
    </section>
  )
}

/** 统一导入与 Stand 编写栏：识别 github:owner/repo 或本机文件夹走零 Token 静态导入，自然语言需求交给全局 Stand */
function ImportOrAskStandBar({ onImported }: { onImported: (plugin: PluginEntry) => void }) {
  const sendChat = useSendStandChat(globalStandId)
  const importPlugin = useImportPlugin()
  const openLauncher = useStandLauncherControl((state) => state.openForStand)
  const [text, setText] = useState("")

  const trimmed = text.trim()
  const isDirectSource = isDirectPluginSource(trimmed)

  const submitToStand = (message: string) => {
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

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault()
    if (!trimmed) return
    if (isDirectSource) {
      importPlugin.mutate(trimmed, {
        onSuccess: (res) => {
          setText("")
          if (res?.plugin) {
            onImported(res.plugin)
          }
        },
      })
      return
    }
    submitToStand(trimmed)
  }

  return (
    <form
      onSubmit={handleSubmit}
      className="flex items-center gap-2 rounded-xl border border-border/70 bg-surface p-1.5 shadow-xs transition-shadow focus-within:border-primary/50 focus-within:ring-2 focus-within:ring-primary/20"
    >
      <Input
        value={text}
        onChange={(e) => setText(e.target.value)}
        aria-label="安装或创建插件，支持 GitHub 仓库、本机文件夹或交给全局 Stand"
        placeholder="github:owner/repo、本机文件夹路径，或描述需求让 Stand 帮你写（如「把钉钉审批同步进来」）"
        className="h-8 flex-1 border-0 bg-transparent px-2 text-xs shadow-none focus-visible:ring-0"
      />
      {isDirectSource && (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="h-8 shrink-0 px-2.5 text-xs text-text-secondary"
          disabled={sendChat.isPending || importPlugin.isPending}
          onClick={() => submitToStand(trimmed)}
        >
          让 Stand 审计
        </Button>
      )}
      <Button
        type="submit"
        size="sm"
        className="h-8 shrink-0 gap-1.5 px-3 text-xs"
        disabled={sendChat.isPending || importPlugin.isPending || !trimmed}
      >
        {isDirectSource ? (
          <>
            <FolderInput className="size-3.5" aria-hidden />
            {importPlugin.isPending ? "导入校验中..." : "导入校验"}
          </>
        ) : (
          sendChat.isPending ? "发送中..." : "交给 Stand"
        )}
      </Button>
    </form>
  )
}

/** 紧凑 3 行信息卡（对标 Magpie 卡片排版）：图标 + 名称 + 信任标 + 右上角胶囊操作 / 2 行简介 / 底部元数据 */
function DiscoverPluginCard({
  plugin,
  importing,
  onSelect,
  onOpen,
  onInstall,
}: {
  plugin: PluginEntry
  importing: boolean
  onSelect: () => void
  onOpen: () => void
  onInstall: () => void
}) {
  const Icon = resolvePluginIcon(plugin)
  const trust = pluginTrustKind(plugin)
  const awaiting = isPluginAwaitingAttention(plugin)
  const isActive = plugin.installed && plugin.enabled && (!plugin.status || plugin.status === "active")
  const categoryLabel = plugin.category || (plugin.page ? "独立页面" : "扩展能力")

  return (
    <div
      role="button"
      tabIndex={0}
      aria-label={`查看插件 ${plugin.name}`}
      onClick={onSelect}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault()
          onSelect()
        }
      }}
      className="group flex cursor-pointer flex-col justify-between gap-2.5 rounded-xl border border-border/70 bg-surface p-3.5 text-left transition-colors hover:border-primary/45 focus-visible:outline-2 focus-visible:outline-primary"
    >
      {/* 第一行：图标 + 名称 + 信任标 + 右上角直接操作按钮 */}
      <div className="flex items-start gap-2.5">
        {plugin.author_avatar ? (
          <img
            src={plugin.author_avatar}
            alt={plugin.author ?? plugin.name}
            loading="lazy"
            className="size-9 shrink-0 rounded-lg object-cover ring-1 ring-border/60"
          />
        ) : (
          <span
            className={cn(
              "grid size-9 shrink-0 place-items-center rounded-lg",
              plugin.installed ? "bg-primary-soft/80 text-primary" : "bg-surface-muted text-text-secondary",
            )}
          >
            <Icon className="size-4" aria-hidden />
          </span>
        )}
        <div className="min-w-0 flex-1">
          <div className="truncate text-sm font-semibold text-text-primary group-hover:text-primary">
            {plugin.name}
          </div>
          <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11px]">
            {trust === "official" ? (
              <span className="inline-flex items-center gap-1 font-medium text-primary">
                <ShieldCheck className="size-3 shrink-0" aria-hidden />
                cc-stand 官方
              </span>
            ) : trust === "local" ? (
              <span className="text-text-muted">本地插件</span>
            ) : (
              <>
                <span className="truncate text-text-muted">{plugin.author || plugin.source || plugin.id}</span>
                <span className="inline-flex items-center gap-1 rounded bg-warning-soft/75 px-1.5 py-0.2 text-[10px] text-warning">
                  未审核
                </span>
              </>
            )}
          </div>
        </div>

        <div className="shrink-0" onClick={(e) => e.stopPropagation()}>
          {isActive && plugin.page ? (
            <Button
              type="button"
              variant="secondary"
              size="sm"
              className="h-7 rounded-full px-2.5 text-xs"
              onClick={onOpen}
            >
              打开
            </Button>
          ) : awaiting ? (
            <Button
              type="button"
              size="sm"
              className="h-7 rounded-full px-2.5 text-xs"
              onClick={onInstall}
            >
              {isPluginPendingReapproval(plugin) ? "重审" : "安装"}
            </Button>
          ) : plugin.installed ? (
            <span className="inline-flex h-7 items-center rounded-full bg-surface-muted px-2.5 text-[11px] text-text-muted">
              已安装
            </span>
          ) : (
            <Button
              type="button"
              variant="secondary"
              size="sm"
              disabled={importing}
              className="h-7 rounded-full border border-border/70 bg-surface px-2.5 text-xs hover:border-primary/40 hover:bg-surface-muted"
              onClick={onInstall}
            >
              <Download className="mr-1 size-3" aria-hidden />
              {importing ? "导入中" : "安装"}
            </Button>
          )}
        </div>
      </div>

      {/* 第二行：2 行精简描述 */}
      <p className="line-clamp-2 min-h-[2.25rem] text-xs leading-relaxed text-text-secondary">
        {plugin.summary || "扩展 Stand 的触发器、动作或独立工作台视图。"}
      </p>

      {/* 第三行：底部紧凑元数据 */}
      <div className="flex items-center gap-2.5 text-[11px] text-text-muted">
        <span className="truncate">{categoryLabel}</span>
        {!plugin.official && typeof plugin.stars === "number" && (
          <span className="inline-flex shrink-0 items-center gap-0.5 tabular-nums">
            <Star className="size-3 fill-current text-warning" aria-hidden />
            {plugin.stars}
          </span>
        )}
        {plugin.version && <span className="shrink-0 tabular-nums">v{plugin.version}</span>}
        {plugin.installed && (
          <span className="ml-auto shrink-0 rounded bg-surface-muted px-1.5 py-0.2 text-[10px] text-text-secondary">
            已安装
          </span>
        )}
      </div>
    </div>
  )
}

/** 紧凑行项（已安装列表）：点击左侧查看详情与 Stand 权限范围，右侧快捷操作 */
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
              <span className="inline-flex items-center gap-0.5 rounded bg-primary-soft/60 px-1.5 py-0.5 text-[10px] font-medium text-primary">
                <ShieldCheck className="size-2.5" aria-hidden />
                官方
              </span>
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

/** 居中详情弹窗（对标 Magpie 详情窗）：右上角主按钮 + 4 格元数据条 + 源码外链 + 骨架屏直出 Markdown RECIPE */
function PluginDetailDialog({
  plugin,
  importing,
  onClose,
  onOpenPage,
  onRequestInstall,
}: {
  plugin: PluginEntry | null
  importing: boolean
  onClose: () => void
  onOpenPage: (plugin: PluginEntry) => void
  onRequestInstall: (plugin: PluginEntry) => void
}) {
  const sendChat = useSendStandChat(globalStandId)
  const openLauncher = useStandLauncherControl((state) => state.openForStand)
  const update = useUpdatePlugin()
  const stands = useStands().filter((stand) => stand.global || isNamedStand(stand))

  // 打开弹窗即异步加载 RECIPE.md / README.md（支持本地、官方及远程社区仓库）
  const recipeQuery = usePluginRecipe(plugin?.id ?? null, Boolean(plugin))

  const promptText =
    plugin?.install_prompt ||
    (plugin?.repo_url || plugin?.homepage
      ? `请先阅读 plugins/AGENTS.md，审计并协助准备安装这个插件：${plugin.repo_url ?? plugin.homepage}`
      : `请先阅读 plugins/AGENTS.md，查看「${plugin?.name ?? ""}」的能力与权限清单`)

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
  const trust = plugin ? pluginTrustKind(plugin) : "official"
  const Icon = plugin ? resolvePluginIcon(plugin) : ShieldCheck

  return (
    <Dialog open={Boolean(plugin)} onOpenChange={(open) => { if (!open) onClose() }}>
      {plugin && (
        <DialogContent showClose={false} className="flex max-h-[85vh] max-w-xl flex-col gap-0 overflow-hidden p-0">
          {/* 弹窗顶部：固定不滚动，图标 + 标题 + 来源 + 右上角主操作按钮 */}
          <div className="flex shrink-0 items-start justify-between gap-3 border-b border-border/60 px-5 py-4">
            <div className="flex min-w-0 items-start gap-3">
              {plugin.author_avatar ? (
                <img
                  src={plugin.author_avatar}
                  alt={plugin.author ?? plugin.name}
                  className="size-10 shrink-0 rounded-xl object-cover ring-1 ring-border/60"
                />
              ) : (
                <span className="grid size-10 shrink-0 place-items-center rounded-xl bg-surface-muted text-primary">
                  <Icon className="size-5" aria-hidden />
                </span>
              )}
              <div className="min-w-0">
                <DialogTitle className="truncate text-base font-semibold text-text-primary">
                  {plugin.name}
                </DialogTitle>
                <DialogDescription className="mt-0.5 flex flex-wrap items-center gap-1.5 text-xs">
                  {trust === "official" ? (
                    <span className="inline-flex items-center gap-1 font-medium text-primary">
                      <ShieldCheck className="size-3" aria-hidden />
                      cc-stand 官方
                    </span>
                  ) : trust === "local" ? (
                    <span>本地插件</span>
                  ) : (
                    <span>{plugin.author || "社区作者"}</span>
                  )}
                  <span>·</span>
                  <span className="truncate font-mono text-[11px]">{plugin.source || plugin.id}</span>
                </DialogDescription>
              </div>
            </div>

            <div className="flex shrink-0 items-center gap-2">
              {plugin.installed ? (
                plugin.page ? (
                  <Button type="button" size="sm" className="rounded-full px-3.5" onClick={() => onOpenPage(plugin)}>
                    打开{plugin.name}
                  </Button>
                ) : (
                  <span className="rounded-full bg-surface-muted px-3 py-1 text-xs text-text-muted">已安装</span>
                )
              ) : plugin.official || plugin.manifest_path ? (
                <Button
                  type="button"
                  size="sm"
                  className="rounded-full px-3.5"
                  disabled={plugin.status === "error"}
                  onClick={() => onRequestInstall(plugin)}
                >
                  同意并安装
                </Button>
              ) : (
                <Button
                  type="button"
                  size="sm"
                  className="rounded-full px-3.5"
                  disabled={importing}
                  onClick={() => onRequestInstall(plugin)}
                >
                  <Download className="mr-1 size-3.5" aria-hidden />
                  {importing ? "导入校验中..." : "安装"}
                </Button>
              )}
            </div>
          </div>

          {/* 弹窗可滚动主体 */}
          <div className="min-h-0 flex-1 space-y-4 overflow-y-auto overscroll-contain px-5 py-4">
            {plugin.summary && (
              <p className="text-sm leading-relaxed text-text-primary">{plugin.summary}</p>
            )}

            {/* 4 格元数据条（对标 Magpie 详情窗） */}
            <div className="grid grid-cols-2 divide-border/60 overflow-hidden rounded-lg border border-border/70 bg-surface-muted/25 text-xs sm:grid-cols-4 sm:divide-x">
              <div className="px-3 py-2">
                <div className="text-[11px] text-text-muted">版本</div>
                <div className="mt-0.5 truncate font-medium text-text-primary">
                  {plugin.version ? `v${plugin.version}` : "1.0.0"}
                </div>
              </div>
              <div className="border-l border-border/60 px-3 py-2 sm:border-l-0">
                <div className="text-[11px] text-text-muted">来源</div>
                <div className="mt-0.5 truncate font-medium text-text-primary">
                  {trust === "official" ? "官方内置" : trust === "local" ? "本机目录" : "GitHub 社区"}
                </div>
              </div>
              <div className="border-t border-border/60 px-3 py-2 sm:border-t-0">
                <div className="text-[11px] text-text-muted">更新于</div>
                <div className="mt-0.5 truncate font-medium text-text-primary">
                  {formatPluginDate(plugin.updated_at)}
                </div>
              </div>
              <div className="border-l border-t border-border/60 px-3 py-2 sm:border-l-0 sm:border-t-0">
                <div className="text-[11px] text-text-muted">权限</div>
                <div className="mt-0.5 truncate font-medium text-text-primary">
                  {(plugin.permissions ?? []).length > 0 ? `${plugin.permissions?.length} 项声明` : "无额外权限"}
                </div>
              </div>
            </div>

            {/* 外链与快捷动作胶囊：源码 ↗、RECIPE ↗、★ Star、让 Stand 审计 */}
            <div className="flex flex-wrap items-center gap-1.5 text-xs">
              {repoHref && (
                <a
                  href={repoHref}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex h-7 items-center gap-1 rounded-md border border-border/70 bg-surface-muted/40 px-2.5 text-text-secondary transition-colors hover:border-primary/40 hover:text-primary"
                >
                  <span>源码</span>
                  <ExternalLink className="size-3" aria-hidden />
                </a>
              )}
              {plugin.recipe_url && (
                <a
                  href={plugin.recipe_url}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex h-7 items-center gap-1 rounded-md border border-border/70 bg-surface-muted/40 px-2.5 text-text-secondary transition-colors hover:border-primary/40 hover:text-primary"
                >
                  <BookOpen className="size-3" aria-hidden />
                  <span>RECIPE</span>
                  <ExternalLink className="size-3" aria-hidden />
                </a>
              )}
              {!plugin.official && typeof plugin.stars === "number" && repoHref && (
                <a
                  href={repoHref}
                  target="_blank"
                  rel="noopener noreferrer"
                  title="前往 GitHub 仓库点 Star"
                  className="inline-flex h-7 items-center gap-1 rounded-md border border-border/70 bg-surface-muted/40 px-2.5 tabular-nums text-text-secondary transition-colors hover:border-primary/40 hover:text-primary"
                >
                  <Star className="size-3 fill-current text-warning" aria-hidden />
                  <span>{plugin.stars}</span>
                </a>
              )}
              {!plugin.official && !plugin.installed && (
                <button
                  type="button"
                  disabled={sendChat.isPending}
                  onClick={handleSendToStand}
                  className="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md border border-border/70 bg-surface px-2.5 text-text-secondary transition-colors hover:border-primary/40 hover:text-primary"
                >
                  {sendChat.isPending ? "发送中..." : "交给全局 Stand 审计"}
                </button>
              )}
            </div>

            {!plugin.official && (
              <div className="flex items-start gap-2 rounded-lg border border-warning/35 bg-warning-soft/65 px-3 py-2 text-xs leading-relaxed text-warning">
                <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
                <div>
                  <span className="font-medium">非官方插件：</span>
                  未经官方审阅。导入时仅做静态校验不执行脚本，你可以直接核对权限安装，或先交给全局 Stand 通读源码。
                </div>
              </div>
            )}

            {/* 权限与能力清单（紧凑呈现） */}
            {(Boolean(plugin.permissions?.length) || Boolean(plugin.triggers?.length) || Boolean(plugin.actions?.length)) && (
              <div className="space-y-2 rounded-lg bg-surface-muted/35 p-3 text-xs">
                {Boolean(plugin.permissions?.length) && (
                  <div className="space-y-1">
                    <div className="font-medium text-text-secondary">权限声明</div>
                    {plugin.permissions?.map((perm) => {
                      const badge = permissionRiskLabel(perm.risk)
                      return (
                        <div key={perm.id} className="flex items-center justify-between gap-2 text-text-secondary">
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
                    })}
                  </div>
                )}
                {(Boolean(plugin.triggers?.length) || Boolean(plugin.actions?.length)) && (
                  <div className="flex flex-wrap gap-x-4 gap-y-1 border-t border-border/50 pt-2 text-text-muted">
                    {Boolean(plugin.triggers?.length) && (
                      <span>触发器：{plugin.triggers?.map((t) => t.name).join("、")}</span>
                    )}
                    {Boolean(plugin.actions?.length) && (
                      <span>动作：{plugin.actions?.map((a) => a.name).join("、")}</span>
                    )}
                  </div>
                )}
              </div>
            )}

            {plugin.installed && stands.length > 0 && (
              <div className="space-y-1.5 rounded-lg border border-border/60 bg-surface p-3 text-xs">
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

            {plugin.preview_url && (
              <div className="overflow-hidden rounded-lg border border-border/60 bg-surface-muted/30">
                <img src={plugin.preview_url} alt={`${plugin.name} 预览`} className="max-h-60 w-full object-cover" />
              </div>
            )}

            {/* 正文区：骨架屏加载态 → 直出 Markdown 渲染的 RECIPE.md / README.md */}
            <div className="border-t border-border/60 pt-3">
              {recipeQuery.isLoading ? (
                <div aria-label="正在加载插件说明" className="space-y-2.5 py-2">
                  <div className="h-3 w-[92%] animate-pulse rounded-full bg-primary/15" />
                  <div className="h-3 w-[82%] animate-pulse rounded-full bg-primary/10" />
                  <div className="h-3 w-[64%] animate-pulse rounded-full bg-primary/10" />
                  <div className="h-3 w-[74%] animate-pulse rounded-full bg-primary/10" />
                </div>
              ) : recipeQuery.data?.recipe ? (
                <AgentMarkdown content={recipeQuery.data.recipe} className="text-xs leading-relaxed" />
              ) : (
                <p className="text-xs text-text-muted">
                  暂无内联说明文档{repoHref ? "，可点击上方「源码」在 GitHub 仓库中查看。" : "。"}
                </p>
              )}
            </div>
          </div>

          {/* 弹窗固定底栏：安全边界说明 + 关闭 */}
          <div className="flex shrink-0 items-center justify-between gap-3 border-t border-border/60 bg-surface-muted/30 px-5 py-3 text-xs text-text-muted">
            <span className="truncate">插件是第三方代码：权限与外发动作受 cc-stand 授权与发送策略约束。</span>
            <Button type="button" size="sm" variant="ghost" className="h-7 shrink-0 px-2.5 text-xs" onClick={onClose}>
              关闭
            </Button>
          </div>
        </DialogContent>
      )}
    </Dialog>
  )
}

/** 修改社区插件索引源弹窗（对标 Magpie 底部修改源交互，适配 GitHub Pages / 内网自建索引） */
function PluginSourceDialog({
  open,
  current,
  onClose,
}: {
  open: boolean
  current?: { url: string; default_url: string; source: string }
  onClose: () => void
}) {
  const [draft, setDraft] = useState("")
  const updateSource = useUpdatePluginGallerySource()

  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen) onClose()
  }

  const handleSave = (event: FormEvent) => {
    event.preventDefault()
    updateSource.mutate(draft.trim(), {
      onSuccess: () => {
        toast.success("已更新插件索引源")
        onClose()
      },
    })
  }

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent
        className="max-w-lg"
        onOpenAutoFocus={() => setDraft(current?.url ?? "")}
      >
        <DialogTitle>修改插件索引源</DialogTitle>
        <DialogDescription>
          填入静态 <code className="font-mono">index.json</code> 地址（如团队内网自建索引）；留空恢复默认 GitHub Pages 索引，填入 <code className="font-mono">off</code> 可关闭远程拉取。
        </DialogDescription>
        <form onSubmit={handleSave} className="mt-3 space-y-3">
          <Input
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            aria-label="插件索引源 URL"
            placeholder={current?.default_url || "https://alibaba.github.io/cc-stand/plugin-gallery/index.json"}
            className="font-mono text-xs"
          />
          <div className="flex items-center justify-between gap-2 pt-1">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={updateSource.isPending}
              onClick={() => {
                updateSource.mutate("", {
                  onSuccess: () => {
                    toast.success("已恢复默认索引源")
                    onClose()
                  },
                })
              }}
            >
              恢复默认
            </Button>
            <div className="flex gap-2">
              <Button type="button" variant="ghost" size="sm" onClick={onClose}>取消</Button>
              <Button type="submit" size="sm" disabled={updateSource.isPending}>
                {updateSource.isPending ? "保存中..." : "保存"}
              </Button>
            </div>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}

const SHARE_PLUGIN_PROMPT =
  "请先阅读 plugins/AGENTS.md，帮我把当前插件整理成可公开发布到 GitHub 的目录：补齐 plugin.yaml（cc-stand.plugin/v1）和 RECIPE.md（写清用途、触发器/动作、权限边界与验收步骤），并运行 cc-stand plugin check 确认零错误。"

function SharePluginGuide() {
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
    <ol className="grid gap-2.5 sm:grid-cols-3">
      <li className="space-y-1.5 rounded-lg border border-border/60 bg-surface p-3">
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

      <li className="space-y-1.5 rounded-lg border border-border/60 bg-surface p-3">
        <div className="font-medium text-text-primary">2. 推送 GitHub 并加 Topic</div>
        <p className="leading-relaxed text-text-muted">
          将目录（含可选 <code>preview.png</code>）推到公开 GitHub 仓库，并在仓库 About 添加 Topic{" "}
          <code>cc-stand-plugin</code>。单仓库可放多个插件子目录。
        </p>
      </li>

      <li className="space-y-1.5 rounded-lg border border-border/60 bg-surface p-3">
        <div className="font-medium text-text-primary">3. 自动收录与 Star 排序</div>
        <p className="leading-relaxed text-text-muted">
          定时索引会自动发现并收录到「发现」列表，按仓库 Star 数与最近更新排序，保留作者署名并直达你的 GitHub 仓库。
        </p>
      </li>
    </ol>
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
