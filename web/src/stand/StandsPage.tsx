import { pageTabClass } from "@/components/ui/styles"
import { SidebarWidthHandle } from "@/components/sidebar/resize-handle"
import { useEffect } from "react"
import { Link, useNavigate, useParams, useRouterState } from "@tanstack/react-router"
import { Activity, MessageSquare } from "lucide-react"
import { StandAvatar } from "@/components/stand-avatar"
import { pageBody, sidebarRow } from "./layout"
import { StandKnowledge } from "./StandKnowledge"
import { StandActivityTab } from "./StandRunHistory"
import { StandStatusOverview } from "./StandStatusOverview"
import { StandSettings } from "./StandSettings"
import { StandWorkOverview } from "./StandWorkOverview"
import { GlobalBadge } from "./CcStand"
import { NewStandDialog } from "./NewStandDialog"
import { PlaceholderStandBanner } from "./PlaceholderStandBanner"
import { isNamedStand, useStandView } from "./stands"
import { useStands } from "./api"

const standPages = {
  overview: { to: "/stands/$standId", label: "概览" },
  activity: { to: "/stands/$standId/activity", label: "动态" },
  knowledge: { to: "/stands/$standId/knowledge", label: "知识与技能" },
  settings: { to: "/stands/$standId/settings", label: "配置" },
} as const

export function StandsPage() {
  const pathname = useRouterState({ select: ({ location }) => location.pathname })
  const page = pathname.endsWith("/settings") ? standPages.settings
    : pathname.endsWith("/knowledge") ? standPages.knowledge
      : pathname.endsWith("/activity") ? standPages.activity
        : standPages.overview
  const selectedId = useParams({ strict: false, select: (params) => params.standId })
  const showOverview = pathname === "/stands"
  const navigate = useNavigate()
  const stands = useStands()
  const rememberStand = useStandView((state) => state.rememberStand)
  const selected = stands.find(({ id }) => id === selectedId) ?? stands[0]
  const globalStand = stands.find(({ global }) => global)

  useEffect(() => {
    if (selectedId && selected?.id === selectedId) rememberStand(selectedId)
  }, [rememberStand, selected?.id, selectedId])

  // Stand 列表还在加载
  if (!selected) return <section className="flex-1 bg-background" aria-busy="true" />

  return (
    <section className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background sm:flex-row">
      <nav aria-label="Stand 列表" className="shrink-0 bg-surface-muted/35 px-2 pb-2 pt-3 sm:w-app-sidebar sm:overflow-y-auto sm:pb-24">
        <Link to="/stands" activeOptions={{ exact: true }} aria-current={showOverview ? "page" : undefined}
          className={`group mb-2 ${sidebarRow}`}>
          <Activity className="size-4 shrink-0 text-text-muted group-data-[status=active]:text-primary" aria-hidden />
          动态
        </Link>
        {globalStand && (
          <Link to={page.to} params={{ standId: globalStand.id }}
            aria-current={!showOverview && selected.id === globalStand.id ? "page" : undefined}
            className={`mb-3 ${sidebarRow}`}>
            <StandAvatar name={globalStand.name} character={globalStand.character} className="size-9" />
            <span className="min-w-0 truncate">{globalStand.name}</span>
            <GlobalBadge />
          </Link>
        )}
        <div className="flex items-center justify-between px-2.5 pb-2">
          <h1 className="text-xs font-medium text-text-muted">Stand</h1>
          <NewStandDialog onCreated={(id) => void navigate({ to: "/stands/$standId", params: { standId: id } })} />
        </div>
        <ul className="flex flex-wrap gap-1 sm:block sm:space-y-0.5">
          {stands.filter(isNamedStand).map((stand) => (
            <li key={stand.id}>
              <Link to={page.to} params={{ standId: stand.id }}
                aria-current={!showOverview && selected.id === stand.id ? "page" : undefined}
                className={sidebarRow}>
                <StandAvatar name={stand.name} character={stand.character} className="size-9" />
                <span className="min-w-0 truncate">{stand.name}</span>
              </Link>
            </li>
          ))}
        </ul>

      </nav>
      {/* 左侧栏宽度拖动条，和对话页共用一个宽度 */}
      <div className="relative hidden w-0 shrink-0 sm:block"><SidebarWidthHandle /></div>
      {showOverview ? <StandStatusOverview /> : (
        <article aria-label={selected.name} className="min-h-0 min-w-0 flex-1 overflow-y-auto">
          <div className={pageBody}>
            {/* 是哪个 Stand：头像、名字、一句职责 */}
            <div className="mb-5 flex items-center gap-3">
              {/* 头像和对话页那边的头像来回切：对话页点头像到这里，这里点头像回对话 */}
              <Link to="/stand-chats/$standId" params={{ standId: selected.id }} title="回到对话" aria-label={`回到与${selected.name}的对话`}
                className="shrink-0 rounded-md transition-opacity hover:opacity-75 focus-visible:outline-2 focus-visible:outline-primary">
                <StandAvatar name={selected.name} character={selected.character} placeholder={selected.placeholder} className="size-12" />
              </Link>
              <div className="min-w-0 flex-1">
                <h1 className="flex items-center gap-2 truncate text-lg font-semibold">{selected.name}{selected.global && <GlobalBadge />}</h1>
                {selected.description && <p className="truncate text-sm text-text-muted">{selected.description}</p>}
              </div>
              <Link to="/stand-chats/$standId" params={{ standId: selected.id }}
                className="inline-flex shrink-0 items-center gap-1.5 rounded-md px-2 py-1.5 text-sm text-text-muted hover:bg-surface-muted hover:text-text-primary">
                <MessageSquare className="size-4" aria-hidden />
                去对话
              </Link>
            </div>
            <header className="mb-7 flex flex-wrap items-center gap-x-4 gap-y-2">
              <nav aria-label="Stand 页面" className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
                {Object.values(standPages).map(({ to, label }) => (
                  <Link key={to} to={to} params={{ standId: selected.id }} activeOptions={{ exact: true }}
                    aria-current={page.to === to ? "page" : undefined}
                    data-active={page.to === to} className={pageTabClass}>
                    {label}
                  </Link>
                ))}
              </nav>
            </header>
            {selected.placeholder && <PlaceholderStandBanner key={`banner-${selected.id}`} stand={selected} />}
            {page === standPages.settings && <StandSettings key={selected.id} stand={selected} />}
            {page === standPages.knowledge && <StandKnowledge key={selected.id} stand={selected} />}
            {page === standPages.activity && <StandActivityTab key={selected.id} standId={selected.id} />}
            {page === standPages.overview && (
              <StandWorkOverview key={selected.id} standId={selected.id} />
            )}
          </div>
        </article>
      )}
    </section>
  )
}
