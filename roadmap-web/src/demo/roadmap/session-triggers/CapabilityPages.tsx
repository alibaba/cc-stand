import { pageTabClass } from "@/components/ui/styles"
import { useEffect } from "react"
import { create } from "zustand"
import { Link, useNavigate, useParams, useRouterState } from "@tanstack/react-router"
import { Activity, MessageSquare } from "lucide-react"
import { StandAvatar } from "@/components/stand-avatar"
import { roadmapPage, roadmapSidebarRow, roadmapTitle } from "./layout"
import { reviewArtifacts } from "./background"
import { StandKnowledge } from "./StandKnowledge"
import { StandActivityTab } from "./StandRunHistory"
import { StandStatusOverview } from "./StandStatusOverview"
import { StandSettings } from "./StandSettings"
import { StandWorkOverview } from "./StandWorkOverview"
import { RoadmapCapabilityLayout } from "./RoadmapCapabilityLayout"
import { GlobalBadge } from "./CcStand"
import { NewStandDialog } from "./NewStandDialog"
import { PlaceholderStandBanner } from "./PlaceholderStandBanner"
import { isNamedStand, reviewThreadTitle, useRoadmapView } from "./stands"
import { useStands } from "./api"

const useReviewTodos = create<{
  completed: boolean[]
  setCompleted: (index: number, checked: boolean) => void
}>((set) => ({
  completed: [true, true, false],
  setCompleted: (index, checked) => set(({ completed }) => ({
    completed: completed.map((value, position) => position === index ? checked : value),
  })),
}))

export function RoadmapTodosPage() {
  const overview = useRouterState({ select: ({ location }) => location.pathname === "/todos" })
  const { completed, setCompleted } = useReviewTodos()
  const tasks = ["备齐登录页设计稿", "备齐走查记录", reviewArtifacts.todo]
  const pendingCount = completed.filter((value) => !value).length

  return (
    <RoadmapCapabilityLayout kind="todos">
      <div className={roadmapPage}>
        <h1 className={`mb-6 ${roadmapTitle}`}>{overview ? "待办动态" : "全部待办"}</h1>
        {overview && (
          <dl className="mb-6 flex gap-8 text-sm">
            <div className="flex items-baseline gap-2"><dt className="text-text-muted">待完成</dt><dd className="text-xl font-semibold tabular-nums">{pendingCount}</dd></div>
            <div className="flex items-baseline gap-2"><dt className="text-text-muted">已完成</dt><dd className="text-xl font-semibold tabular-nums">{tasks.length - pendingCount}</dd></div>
          </dl>
        )}
        {overview && pendingCount === 0 ? <p className="text-sm text-text-muted">没有未完成的待办。</p> : (
          <>
            <h2 className="mb-2 text-sm font-medium text-text-muted">{reviewThreadTitle}</h2>
            <ul className="space-y-1">
              {tasks.map((task, index) => (!overview || !completed[index]) && (
                <li key={task}>
                  <label className="flex cursor-pointer items-center gap-3 rounded-md px-2 py-2 text-sm hover:bg-surface-muted">
                    <input type="checkbox" checked={completed[index]} className="size-4 accent-primary"
                      onChange={(event) => setCompleted(index, event.target.checked)} />
                    <span className={completed[index] ? "text-text-muted line-through" : undefined}>{task}</span>
                  </label>
                </li>
              ))}
            </ul>
          </>
        )}
      </div>
    </RoadmapCapabilityLayout>
  )
}

const standPages = {
  overview: { to: "/stands/$standId", label: "概览" },
  activity: { to: "/stands/$standId/activity", label: "动态" },
  knowledge: { to: "/stands/$standId/knowledge", label: "知识与技能" },
  settings: { to: "/stands/$standId/settings", label: "配置" },
} as const

export function RoadmapStandsPage() {
  const pathname = useRouterState({ select: ({ location }) => location.pathname })
  const page = pathname.endsWith("/settings") ? standPages.settings
    : pathname.endsWith("/knowledge") ? standPages.knowledge
      : pathname.endsWith("/activity") ? standPages.activity
        : standPages.overview
  const selectedId = useParams({ strict: false, select: (params) => params.standId })
  const showOverview = pathname === "/stands"
  const navigate = useNavigate()
  const stands = useStands()
  const rememberStand = useRoadmapView((state) => state.rememberStand)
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
          className={`group mb-2 ${roadmapSidebarRow}`}>
          <Activity className="size-4 shrink-0 text-text-muted group-data-[status=active]:text-primary" aria-hidden />
          动态
        </Link>
        {globalStand && (
          <Link to={page.to} params={{ standId: globalStand.id }}
            aria-current={!showOverview && selected.id === globalStand.id ? "page" : undefined}
            className={`mb-3 ${roadmapSidebarRow}`}>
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
                className={roadmapSidebarRow}>
                <StandAvatar name={stand.name} character={stand.character} className="size-9" />
                <span className="min-w-0 truncate">{stand.name}</span>
              </Link>
            </li>
          ))}
        </ul>

      </nav>
      {showOverview ? <StandStatusOverview /> : (
        <article aria-label={selected.name} className="min-h-0 min-w-0 flex-1 overflow-y-auto">
          <div className={roadmapPage}>
            {/* 是哪个 Stand：头像、名字、一句职责 */}
            <div className="mb-5 flex items-center gap-3">
              <StandAvatar name={selected.name} character={selected.character} placeholder={selected.placeholder} className="size-12" />
              <div className="min-w-0 flex-1">
                <h1 className="flex items-center gap-2 truncate text-lg font-semibold">{selected.name}{selected.global && <GlobalBadge />}</h1>
                {selected.description && <p className="truncate text-sm text-text-muted">{selected.description}</p>}
              </div>
              <Link to="/stand-chats/$standId" params={{ standId: selected.id }}
                className="inline-flex shrink-0 items-center gap-1.5 rounded-md px-2 py-1.5 text-sm text-text-muted hover:bg-surface-muted hover:text-text-primary">
                <MessageSquare className="size-4" aria-hidden />
                与 Stand 对话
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
            {selected.placeholder && <PlaceholderStandBanner key={selected.id} stand={selected} />}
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
