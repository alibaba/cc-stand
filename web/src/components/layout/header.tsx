import { useEffect, useRef, useState } from "react"
import { Link, useNavigate, useRouterState } from "@tanstack/react-router"
import {
  AlertTriangle,
  BookOpen,
  Inbox,
  LayoutGrid,
  LibraryBig,
  Monitor,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Pin,
  PinOff,
  Plus,
  Sun,
} from "lucide-react"
import { toast } from "sonner"
import { useNavLayout, useStandView } from "@/stand/stands"
import { usePlugins, useStands } from "@/stand/api"
import type { PluginEntry } from "@/stand/plugins"
import {
  isPluginAwaitingAttention,
  isPluginPendingReapproval,
  resolvePluginIcon,
  usePluginOverlayStore,
  usePluginPinStore,
} from "@/stand/plugin-ui"
import { cn } from "@/lib/utils"
import type { Theme } from "@/lib/theme"
import { useAppStore } from "@/stores/app-store"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { ThemeToggle } from "@/components/layout/theme-toggle"
import { CcStandMark } from "@/components/cc-stand-mark"

const NAV = [
  { to: "/", label: "对话", icon: Inbox, match: (p: string) => p === "/" || p === "/conversation-defaults" || p.startsWith("/subscriptions") || p.startsWith("/stand-chats/") },
  { to: "/knowledge", label: "知识库", icon: LibraryBig, match: (p: string) => p === "/knowledge" || p.startsWith("/knowledge/") },
]
type NavItem = typeof NAV[number]

/**
 * 导航分组：
 * - core：核心（对话、知识库）
 * - pinnedPlugins：用户固定在导航栏的已启用页面插件（待办/日历默认固定，第三方默认收进插件菜单防溢出）
 * - activePagePlugins：全部已启用带页面的插件（供插件快捷菜单列出与切换固定）
 * - unpinnedPagePlugins：未固定到导航栏的已启用页面插件
 * - pendingPlugins：待用户确认安装或权限变更待重审的插件
 */
function useNavGroups() {
  const allPlugins = usePlugins()
  const pinOverrides = usePluginPinStore((s) => s.overrides)
  const isPinned = usePluginPinStore((s) => s.isPinned)

  const activePagePlugins = allPlugins.filter(
    ({ installed, enabled, page, status }) => installed && enabled && page && (!status || status === "active"),
  )
  const pinnedEntries = activePagePlugins.filter((p) => (p.id in pinOverrides ? pinOverrides[p.id] : isPinned(p)))
  const unpinnedEntries = activePagePlugins.filter((p) => !(p.id in pinOverrides ? pinOverrides[p.id] : isPinned(p)))
  const pendingPlugins = allPlugins.filter(isPluginAwaitingAttention)

  const pinnedPlugins: NavItem[] = pinnedEntries.map((p) => ({
    to: p.page as string,
    label: p.name,
    icon: resolvePluginIcon(p),
    match: (path: string) => path === p.page || path.startsWith(`${p.page}/`),
  }))

  return {
    core: NAV,
    pinnedPlugins,
    activePagePlugins,
    unpinnedPagePlugins: unpinnedEntries,
    pendingPlugins,
  }
}

/** 顶栏/侧栏共用的「更多插件与待确认」快捷菜单：解决 N 个插件撑爆顶栏，并把待安装审批递到手边 */
function PluginQuickMenu({
  activePagePlugins,
  pendingPlugins,
  placement,
  wideRail = false,
}: {
  activePagePlugins: PluginEntry[]
  pendingPlugins: PluginEntry[]
  placement: "header" | "rail"
  wideRail?: boolean
}) {
  const [open, setOpen] = useState(false)
  const rootRef = useRef<HTMLDivElement | null>(null)
  const navigate = useNavigate()
  const pinOverrides = usePluginPinStore((s) => s.overrides)
  const isPinned = usePluginPinStore((s) => s.isPinned)
  const togglePin = usePluginPinStore((s) => s.togglePin)
  const openPluginModal = usePluginOverlayStore((s) => s.openPluginModal)
  const openPermissionModal = usePluginOverlayStore((s) => s.openPermissionModal)

  useEffect(() => {
    if (!open) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false)
    }
    const onPointerDown = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) {
        setOpen(false)
      }
    }
    window.addEventListener("keydown", onKeyDown)
    window.addEventListener("mousedown", onPointerDown)
    return () => {
      window.removeEventListener("keydown", onKeyDown)
      window.removeEventListener("mousedown", onPointerDown)
    }
  }, [open])

  const pendingCount = pendingPlugins.length
  const label = pendingCount > 0 ? `插件（${pendingCount} 项待确认）` : "插件菜单"

  function handleOpenPlugin(plugin: PluginEntry) {
    setOpen(false)
    const pinned = plugin.id in pinOverrides ? pinOverrides[plugin.id] : isPinned(plugin)
    // 未固定到顶栏的第三方 HTML 插件默认居中大弹窗打开，不打断当前对话上下文
    if (plugin.page_kind === "html" && !pinned) {
      openPluginModal(plugin.id)
      return
    }
    if (plugin.page) {
      void navigate({ to: plugin.page })
    }
  }

  return (
    <div ref={rootRef} className="relative">
      <button
        type="button"
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        title={label}
        onClick={() => setOpen((v) => !v)}
        className={cn(
          "relative flex items-center justify-center rounded-md transition-colors duration-150",
          placement === "header"
            ? "size-8 text-text-secondary hover:bg-surface-muted hover:text-text-primary"
            : wideRail
              ? "h-10 w-full justify-start gap-2.5 rounded-lg px-3 text-sm text-text-secondary hover:bg-surface-muted hover:text-text-primary"
              : "size-10 rounded-lg text-text-secondary hover:bg-surface-muted hover:text-text-primary",
          open && "bg-primary-soft text-primary",
        )}
      >
        <LayoutGrid className={placement === "header" ? "size-4" : "size-5 shrink-0"} aria-hidden />
        {placement === "rail" && wideRail && <span className="truncate">更多插件</span>}
        {pendingCount > 0 && (
          <span
            aria-hidden
            className={cn(
              "inline-flex min-w-4 items-center justify-center rounded-full bg-warning px-1 text-[10px] font-semibold leading-4 text-white shadow-xs",
              placement === "rail" && wideRail ? "ml-auto" : "absolute -right-0.5 -top-0.5 h-4",
            )}
          >
            {pendingCount > 9 ? "9+" : pendingCount}
          </span>
        )}
      </button>

      {open && (
        <div
          role="menu"
          aria-label="插件快捷菜单"
          className={cn(
            "absolute z-50 w-72 rounded-xl border border-border/80 bg-surface p-2 shadow-xl",
            placement === "header" ? "left-0 top-full mt-1.5" : "left-full top-0 ml-2",
          )}
        >
          {pendingCount > 0 && (
            <div className="mb-2 space-y-1">
              <div className="flex items-center gap-1.5 px-2 py-1 text-[11px] font-medium text-warning">
                <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
                待你确认 · {pendingCount}
              </div>
              {pendingPlugins.map((plugin) => {
                const Icon = resolvePluginIcon(plugin)
                const isReapproval = isPluginPendingReapproval(plugin)
                return (
                  <div
                    key={plugin.id}
                    className="flex items-center gap-2 rounded-lg bg-warning-soft/55 px-2 py-1.5"
                  >
                    <Icon className="size-4 shrink-0 text-warning" aria-hidden />
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-xs font-medium text-text-primary">{plugin.name}</div>
                      <div className="truncate text-[11px] text-text-secondary">
                        {isReapproval ? "新增权限待确认" : "已就绪，待确认安装"}
                      </div>
                    </div>
                    <button
                      type="button"
                      onClick={() => {
                        setOpen(false)
                        openPermissionModal(plugin.id)
                      }}
                      className="shrink-0 rounded-md bg-primary px-2 py-1 text-[11px] font-medium text-primary-foreground hover:opacity-90"
                    >
                      查看权限
                    </button>
                  </div>
                )
              })}
            </div>
          )}

          {activePagePlugins.length > 0 && (
            <div className="space-y-0.5">
              <div className="px-2 py-1 text-[11px] font-medium text-text-muted">插件页面</div>
              {activePagePlugins.map((plugin) => {
                const Icon = resolvePluginIcon(plugin)
                const pinned = plugin.id in pinOverrides ? pinOverrides[plugin.id] : isPinned(plugin)
                return (
                  <div
                    key={plugin.id}
                    className="group flex items-center gap-1 rounded-lg px-1 py-0.5 hover:bg-surface-muted/80"
                  >
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => handleOpenPlugin(plugin)}
                      className="flex min-w-0 flex-1 items-center gap-2 rounded-md px-1.5 py-1.5 text-left text-xs text-text-primary"
                    >
                      <Icon className="size-4 shrink-0 text-text-secondary group-hover:text-primary" aria-hidden />
                      <span className="truncate font-medium">{plugin.name}</span>
                      {!pinned && plugin.page_kind === "html" && (
                        <span className="ml-auto shrink-0 text-[10px] text-text-muted">弹窗</span>
                      )}
                    </button>
                    <button
                      type="button"
                      aria-label={pinned ? `从导航栏取消固定${plugin.name}` : `固定${plugin.name}到导航栏`}
                      title={pinned ? "取消固定到导航栏" : "固定到导航栏"}
                      onClick={() => {
                        const next = togglePin(plugin)
                        toast.success(next ? `已将「${plugin.name}」固定到导航栏` : `已从导航栏移出「${plugin.name}」`)
                      }}
                      className={cn(
                        "grid size-7 shrink-0 place-items-center rounded-md transition-colors",
                        pinned
                          ? "text-primary hover:bg-surface"
                          : "text-text-muted opacity-70 hover:bg-surface hover:text-text-primary hover:opacity-100",
                      )}
                    >
                      {pinned ? <PinOff className="size-3.5" aria-hidden /> : <Pin className="size-3.5" aria-hidden />}
                    </button>
                  </div>
                )
              })}
            </div>
          )}

          <div className="mt-1.5 border-t border-border/70 pt-1.5">
            <Link
              to="/plugins"
              role="menuitem"
              onClick={() => setOpen(false)}
              className="flex items-center justify-between rounded-lg px-2 py-1.5 text-xs text-text-secondary transition-colors hover:bg-surface-muted hover:text-primary"
            >
              <span>管理与发现插件</span>
              <Plus className="size-3.5" aria-hidden />
            </Link>
          </div>
        </div>
      )}
    </div>
  )
}

export function Header() {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const stands = useStands()
  const lastStandId = useStandView((state) => state.lastStandId)
  const lastStand = stands.find(({ id }) => id === lastStandId)
  // 左上角图标即 Stand 入口，位于 Stand 页面时显示为选中。
  const inStands = pathname === "/stands" || pathname.startsWith("/stands/")
  const { core, pinnedPlugins, activePagePlugins, unpinnedPagePlugins, pendingPlugins } = useNavGroups()
  const showQuickMenu = unpinnedPagePlugins.length > 0 || pendingPlugins.length > 0

  const tab = ({ to, label, icon: Icon, match }: NavItem) => (
    <Link
      key={to}
      to={to}
      aria-label={label}
      aria-current={match(pathname) ? "page" : undefined}
      className={cn(
        "flex h-8 items-center gap-1.5 rounded-md px-2 text-sm transition-colors duration-150 max-[379px]:px-1.5 sm:px-2.5",
        match(pathname)
          ? "bg-primary-soft font-medium text-primary"
          : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
      )}
    >
      <Icon className="size-4" aria-hidden />
      <span className="hidden min-[480px]:inline">{label}</span>
    </Link>
  )

  return (
    <header className="shrink-0 bg-surface">
      <div className="flex h-12 items-center gap-1 px-2 sm:gap-4 sm:px-4">
        <Link
          to={lastStand ? "/stands/$standId" : "/stands"}
          params={lastStand ? { standId: lastStand.id } : undefined}
          aria-label="Stand"
          aria-current={inStands ? "page" : undefined}
          title={lastStand ? `打开${lastStand.name}` : "打开 Stand 动态"}
          className="flex h-9 shrink-0 items-center gap-1 rounded-md bg-surface-muted/70 px-1 text-sm font-semibold text-text-primary transition-colors hover:bg-surface-muted focus-visible:outline-2 focus-visible:outline-primary aria-[current=page]:bg-primary-soft aria-[current=page]:text-primary sm:pr-2.5"
        >
          <span className="grid size-8 place-items-center">
            <CcStandMark className="size-7" />
          </span>
          <span className="hidden sm:inline">Stand</span>
        </Link>

        <nav className="flex items-center gap-1 max-[379px]:gap-0" aria-label="主导航">
          {core.map(tab)}
          {/* 核心之后是分隔线、已固定插件、更多插件快捷菜单（按需）、添加插件 */}
          <span aria-hidden className="mx-1 h-5 w-px bg-border" />
          {pinnedPlugins.map(tab)}
          {showQuickMenu && (
            <PluginQuickMenu
              activePagePlugins={activePagePlugins}
              pendingPlugins={pendingPlugins}
              placement="header"
            />
          )}
          <Link to="/plugins" activeOptions={{ exact: true }} aria-label="添加插件" title="添加插件" aria-current={pathname === "/plugins" ? "page" : undefined}
            className={cn("grid size-8 place-items-center rounded-md transition-colors duration-150",
              pathname === "/plugins" ? "bg-primary-soft text-primary" : "text-text-muted hover:bg-surface-muted hover:text-text-primary")}>
            <Plus className="size-4" aria-hidden />
          </Link>
        </nav>

        <div className="ml-auto flex shrink-0 items-center">
          <Tooltip>
            <TooltipTrigger asChild>
              <a href="/help/demo" target="_blank" rel="noopener" aria-label="使用帮助"
                className="inline-flex size-8 items-center justify-center rounded-md text-text-secondary hover:bg-surface-muted hover:text-text-primary max-[379px]:size-7">
                <BookOpen className="h-4 w-4" aria-hidden />
              </a>
            </TooltipTrigger>
            <TooltipContent>使用帮助</TooltipContent>
          </Tooltip>
          <ThemeToggle />
        </div>
      </div>
    </header>
  )
}

/** 主导航的另一种摆法：左侧一列。核心是 Stand、对话、知识库；固定插件在分隔线下面；其余收在更多插件菜单里；底部留给全局工具（设置）。
 * 窄体（默认）只有图标，宽体图标和名字横排。 */
export function NavRail() {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const stands = useStands()
  const lastStandId = useStandView((state) => state.lastStandId)
  const wide = useNavLayout((state) => state.wide)
  const setWide = useNavLayout((state) => state.setWide)
  const lastStand = stands.find(({ id }) => id === lastStandId)
  const inStands = pathname === "/stands" || pathname.startsWith("/stands/")
  // 宽窄两种下图标位置、每项高度都一样，切换时只多出或收起名字，图标不动
  const item = (current: boolean) => cn(
    "flex h-10 shrink-0 items-center rounded-lg transition-colors",
    wide ? "w-full gap-2.5 px-3 text-sm" : "w-10 justify-center",
    current ? "bg-primary-soft font-medium text-primary" : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
  )
  // 窄体只放图标，名字在悬停提示和读屏里
  const navLink = ({ to, label, icon: Icon, match }: typeof NAV[number]) => (
    <Link key={to} to={to} aria-current={match(pathname) ? "page" : undefined} aria-label={label} title={wide ? undefined : label} className={item(match(pathname))}>
      <Icon className="size-5 shrink-0" aria-hidden />
      {wide && label}
    </Link>
  )
  // 固定到导航的插件直接占图标，其余及待确认项收进插件快捷菜单；末尾「＋」打开插件页
  const { core, pinnedPlugins, activePagePlugins, unpinnedPagePlugins, pendingPlugins } = useNavGroups()
  const showQuickMenu = unpinnedPagePlugins.length > 0 || pendingPlugins.length > 0
  const inPlugins = pathname === "/plugins"
  const Toggle = wide ? PanelLeftClose : PanelLeftOpen
  // 顶栏的主题三选一放不进一列，这里用一个按钮轮换：浅色 → 跟随系统 → 暗色
  const theme = useAppStore((state) => state.theme)
  const setTheme = useAppStore((state) => state.setTheme)
  const themes: { value: Theme; label: string; icon: typeof Sun }[] = [
    { value: "light", label: "浅色主题", icon: Sun },
    { value: "system", label: "跟随系统", icon: Monitor },
    { value: "dark", label: "暗色主题", icon: Moon },
  ]
  const currentTheme = themes.find(({ value }) => value === theme) ?? themes[1]
  const nextTheme = themes[(themes.indexOf(currentTheme) + 1) % themes.length]
  const bottomButton = cn("grid size-9 shrink-0 place-items-center rounded-md text-text-muted hover:bg-surface-muted hover:text-text-primary", wide && "ml-1")

  // 底部留出左下角设置按钮的位置（底边 16px、高 36px），和上面两个按钮一样隔 4px
  return (
    <nav aria-label="主导航" className={cn("flex shrink-0 flex-col gap-1 bg-surface pb-14 pt-2", wide ? "w-44 px-2" : "w-[60px] items-center")}>
      <Link to={lastStand ? "/stands/$standId" : "/stands"} params={lastStand ? { standId: lastStand.id } : undefined}
        aria-current={inStands ? "page" : undefined} aria-label="cc-stand" title={wide ? undefined : "cc-stand"} className={item(inStands)}>
        <CcStandMark className={cn("size-6 shrink-0", wide && "-mx-0.5")} />
        {wide && "Stand"}
      </Link>
      {core.map(navLink)}
      <div aria-hidden className={cn("my-1 h-px shrink-0 bg-border", wide ? "mx-3" : "w-8")} />
      {pinnedPlugins.map(navLink)}
      {showQuickMenu && (
        <PluginQuickMenu
          activePagePlugins={activePagePlugins}
          pendingPlugins={pendingPlugins}
          placement="rail"
          wideRail={wide}
        />
      )}
      <Link to="/plugins" activeOptions={{ exact: true }} aria-current={inPlugins ? "page" : undefined} aria-label="添加插件" title={wide ? undefined : "添加插件"} className={item(inPlugins)}>
        <Plus className="size-5 shrink-0" aria-hidden />
        {wide && "添加插件"}
      </Link>
      {/* 底部两个按钮宽窄两种下都和设置对齐（距左 12px），切换时不跳 */}
      <button type="button" onClick={() => setTheme(nextTheme.value)} aria-label={`主题：${currentTheme.label}，点按切换到${nextTheme.label}`}
        title={`${currentTheme.label}（点按切换到${nextTheme.label}）`} className={cn(bottomButton, "mt-auto")}>
        <currentTheme.icon className="size-4" aria-hidden />
      </button>
      <button type="button" onClick={() => setWide(!wide)} aria-label={wide ? "收窄导航" : "展开导航"} title={wide ? "收窄" : "展开"}
        className={bottomButton}>
        <Toggle className="size-4" aria-hidden />
      </button>
    </nav>
  )
}
