import type { ReactNode } from "react"
import { Link, useRouterState } from "@tanstack/react-router"
import { Activity, CalendarDays, ListTodo } from "lucide-react"
import { roadmapSidebarRow } from "./layout"

const nav = {
  todos: { name: "待办", overview: "/todos", detail: "/todos/list", label: "全部待办", icon: ListTodo },
  calendar: { name: "日历", overview: "/calendar", detail: "/calendar/month", label: "月历", icon: CalendarDays },
} as const

export function RoadmapCapabilityLayout({ kind, children }: { kind: keyof typeof nav; children: ReactNode }) {
  const { name, overview, detail, label, icon: Icon } = nav[kind]
  const pathname = useRouterState({ select: ({ location }) => location.pathname })
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-background sm:flex-row">
      <nav aria-label={`${name}导航`} className="flex shrink-0 gap-1 bg-surface-muted/35 px-2 pb-2 pt-3 sm:w-app-sidebar sm:flex-col">
        <Link to={overview} activeOptions={{ exact: true }} aria-current={pathname === overview ? "page" : undefined} className={roadmapSidebarRow}>
          <Activity className="size-4 shrink-0 text-text-muted" aria-hidden />动态
        </Link>
        <Link to={detail} activeOptions={{ exact: true }} aria-current={pathname === detail ? "page" : undefined} className={roadmapSidebarRow}>
          <Icon className="size-4 shrink-0 text-text-muted" aria-hidden />{label}
        </Link>
      </nav>
      <section aria-label={name} className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        {children}
      </section>
    </div>
  )
}
