import * as React from "react"
import { Link, useRouterState } from "@tanstack/react-router"
import { BookOpen, CalendarDays, Inbox, LibraryBig, Link2, ListTodo, Monitor, Moon, PanelLeftClose, PanelLeftOpen, PanelsTopLeft, Plus, Puzzle, Sun } from "lucide-react"
import { useNavLayout, useStandView, useTabMemory } from "@/stand/stands"
import { usePlugins, useStands } from "@/stand/api"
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

const PLUGIN_ICONS: Record<string, typeof Puzzle> = {
  todos: ListTodo,
  calendar: CalendarDays,
  workspace: PanelsTopLeft,
}

/** 记下当前页属于哪个 tab；返回某个 tab 上次停的那一页（没有就是它的首页）。顶栏和左侧一列共用 */
function useTabTargets(items: NavItem[]) {
  const location = useRouterState({ select: (state) => state.location })
  const last = useTabMemory((state) => state.last)
  const remember = useTabMemory((state) => state.remember)
  const current = items.find(({ match }) => match(location.pathname))
  React.useEffect(() => {
    if (current) remember(current.to, location.pathname, location.search as Record<string, unknown>)
  }, [current, location.pathname, location.search, remember])
  return (item: NavItem) => {
    const saved = last[item.to]
    return saved && item.match(saved.pathname) ? { to: saved.pathname, search: saved.search } : { to: item.to, search: {} }
  }
}

/** 导航分两组：核心和插件（装了、启用着、带页面的）；顶栏和左侧一列共用 */
function useNavGroups() {
  const plugins: NavItem[] = usePlugins()
    .filter(({ installed, enabled, page, status }) => installed && enabled && page && (!status || status === "active"))
    .map(({ id, name, page, nav_icon }) => ({
      to: page as string,
      label: name,
      icon: PLUGIN_ICONS[nav_icon ?? id] ?? Puzzle,
      match: (p: string) => p === page || p.startsWith(`${page}/`),
    }))
  return { core: NAV, plugins }
}

export function Header() {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const stands = useStands()
  const lastStandId = useStandView((state) => state.lastStandId)
  const lastStand = stands.find(({ id }) => id === lastStandId)
  // 左上角图标即 Stand 入口，位于 Stand 页面时显示为选中。
  const inStands = pathname === "/stands" || pathname.startsWith("/stands/")
  const { core, plugins } = useNavGroups()
  const target = useTabTargets([...core, ...plugins])
  const tab = (nav: NavItem) => { const { to, label, icon: Icon, match } = nav; return (
    <Link
      key={to}
      {...target(nav)}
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
  ) }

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

        <nav className="flex min-w-0 items-center gap-1 overflow-x-auto whitespace-nowrap [scrollbar-width:none] [&>*]:shrink-0 max-[379px]:gap-0" aria-label="主导航">
          {core.map(tab)}
          {/* 核心之后是分隔线、装了的插件、添加插件 */}
          <span aria-hidden className="mx-1 h-5 w-px bg-border" />
          {plugins.map(tab)}
          <Link to="/plugins" activeOptions={{ exact: true }} aria-label="添加插件" title="添加插件" aria-current={pathname === "/plugins" ? "page" : undefined}
            className={cn("grid size-8 place-items-center rounded-md transition-colors duration-150",
              pathname === "/plugins" ? "bg-primary-soft text-primary" : "text-text-muted hover:bg-surface-muted hover:text-text-primary")}>
            <Plus className="size-4" aria-hidden />
          </Link>
        </nav>

        <div className="ml-auto flex shrink-0 items-center">
          <Tooltip>
            <TooltipTrigger asChild>
              <Link to="/a2ui/join" aria-label="加入共享界面" aria-current={pathname === "/a2ui/join" ? "page" : undefined}
                className="grid size-8 place-items-center rounded-md text-text-secondary hover:bg-surface-muted hover:text-text-primary aria-[current=page]:bg-primary-soft aria-[current=page]:text-primary max-[379px]:size-7">
                <Link2 className="size-4" aria-hidden />
              </Link>
            </TooltipTrigger>
            <TooltipContent>加入共享界面</TooltipContent>
          </Tooltip>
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

function subscribeToViewport(onChange: () => void) {
  window.addEventListener("resize", onChange)
  return () => window.removeEventListener("resize", onChange)
}

/** 主导航的另一种摆法：左侧一列。核心是 Stand、对话、知识库；插件在分隔线下面；底部留给全局工具（设置）。
 * 窄体（默认）只有图标，宽体图标和名字横排。 */
export function NavRail() {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const stands = useStands()
  const lastStandId = useStandView((state) => state.lastStandId)
  const canExpand = React.useSyncExternalStore(subscribeToViewport, () => window.innerWidth >= 512)
  const wide = useNavLayout((state) => state.wide) && canExpand
  const setWide = useNavLayout((state) => state.setWide)
  const lastStand = stands.find(({ id }) => id === lastStandId)
  const inStands = pathname === "/stands" || pathname.startsWith("/stands/")
  // 宽窄两种下图标位置、每项高度都一样，切换时只多出或收起名字，图标不动
  const item = (current: boolean) => cn(
    "flex h-10 shrink-0 items-center rounded-lg transition-colors",
    wide ? "w-full gap-2.5 px-3 text-sm" : "w-10 justify-center",
    current ? "bg-primary-soft font-medium text-primary" : "text-text-secondary hover:bg-surface-muted hover:text-text-primary",
  )
  const { core, plugins } = useNavGroups()
  const target = useTabTargets([...core, ...plugins])
  // 窄体只放图标，名字在悬停提示和读屏里
  const navLink = (nav: NavItem) => { const { to, label, icon: Icon, match } = nav; return (
    <Link key={to} {...target(nav)} aria-current={match(pathname) ? "page" : undefined} aria-label={label} title={wide ? undefined : label} className={item(match(pathname))}>
      <Icon className="size-5 shrink-0" aria-hidden />
      {wide && label}
    </Link>
  ) }
  // 装了、启用着、带页面的插件才在侧栏占图标；末尾「＋」打开插件页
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
      {plugins.map(navLink)}
      <Link to="/plugins" activeOptions={{ exact: true }} aria-current={inPlugins ? "page" : undefined} aria-label="添加插件" title={wide ? undefined : "添加插件"} className={item(inPlugins)}>
        <Plus className="size-5 shrink-0" aria-hidden />
        {wide && "添加插件"}
      </Link>
      <Link to="/a2ui/join" className={cn(item(pathname === "/a2ui/join"), "mt-auto")} aria-current={pathname === "/a2ui/join" ? "page" : undefined}
        aria-label="加入共享界面" title="加入共享界面">
        <Link2 className="size-4 shrink-0" aria-hidden />
        {wide && "加入共享界面"}
      </Link>
      <button type="button" onClick={() => setTheme(nextTheme.value)} aria-label={`主题：${currentTheme.label}，点按切换到${nextTheme.label}`}
        title={`${currentTheme.label}（点按切换到${nextTheme.label}）`} className={bottomButton}>
        <currentTheme.icon className="size-4" aria-hidden />
      </button>
      {canExpand && <button type="button" onClick={() => setWide(!wide)} aria-label={wide ? "收窄导航" : "展开导航"} title={wide ? "收窄" : "展开"}
        className={bottomButton}>
        <Toggle className="size-4" aria-hidden />
      </button>}
    </nav>
  )
}
