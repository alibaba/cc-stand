import {
  Navigate,
  RouterProvider,
  createRootRoute,
  createRoute,
  createRouter,
  createBrowserHistory,
  redirect,
} from "@tanstack/react-router"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RootLayout } from "@/routes/root"
import { InboxPage } from "@/routes/inbox"
import { RuntimePage } from "@/routes/runtime"
import { UsagePage } from "@/routes/usage"
import { SettingsPage } from "@/routes/settings"
import { isDemoMode } from "@/demo/transport"
import { isRoadmapMode } from "@/demo/roadmap/mode"
import { RoadmapStandsPage, RoadmapTodosPage } from "@/demo/roadmap/session-triggers/CapabilityPages"
import { RoadmapCalendarPage } from "@/demo/roadmap/session-triggers/CalendarPage"
import { RoadmapKnowledgePage } from "@/demo/roadmap/session-triggers/KnowledgePage"
import { StandChatPage } from "@/demo/roadmap/session-triggers/StandChatPage"
import { ConversationDefaultsPage } from "@/demo/roadmap/session-triggers/ConversationDefaultsPage"
import { DashboardPage } from "@/components/dashboard/dashboard-page"
import { RoadmapActivityPage } from "@/demo/roadmap/session-triggers/RoadmapActivityPage"
import { PluginsPage } from "@/demo/roadmap/session-triggers/PluginsPage"

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 5_000,
      retry: 1,
      refetchOnWindowFocus: true,
    },
  },
})

const rootRoute = createRootRoute({ component: RootLayout })

// 路线图里「总览」即全部动态；正式产品仍是原来的总览
const indexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/",
  component: () => isDemoMode && isRoadmapMode() ? <RoadmapActivityPage /> : <DashboardPage />,
})

const subscriptionRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/subscriptions/$subscriptionId",
  validateSearch: (search: Record<string, unknown>): { mission?: string; rule?: string; side?: "cc" | "activity" } => ({
    mission: typeof search.mission === "string" && search.mission ? search.mission : undefined,
    rule: typeof search.rule === "string" && search.rule ? search.rule : undefined,
    // 路线图剧本步骤打开的对话侧栏
    side: search.side === "cc" || search.side === "activity" ? search.side : undefined,
  }),
  component: InboxPage,
})

const runtimeIndexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/runtime",
  component: RuntimePage,
})

const runtimeSessionRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/runtime/$sessionKey",
  component: RuntimePage,
})

const usageRoute = createRoute({ getParentRoute: () => rootRoute, path: "/usage", component: UsagePage })

const settingsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/settings",
  component: SettingsPage,
})

function requireRoadmapPreview() {
  if (!isDemoMode || !isRoadmapMode()) throw redirect({ to: "/" })
}

const conversationDefaultsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/conversation-defaults",
  beforeLoad: requireRoadmapPreview,
  component: ConversationDefaultsPage,
})

const standChatRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stand-chats/$standId",
  beforeLoad: requireRoadmapPreview,
  component: StandChatPage,
})

const standsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapStandsPage,
})

const standDetailRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapStandsPage,
})

const standFollowingRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId/following",
  beforeLoad: ({ params }) => {
    requireRoadmapPreview()
    throw redirect({ to: "/stands/$standId", params, replace: true })
  },
})

const standSettingsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId/settings",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapStandsPage,
})

const standKnowledgeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId/knowledge",
  beforeLoad: requireRoadmapPreview,
  // 打开哪一份：SOUL.md、AGENTS.md、USER.md 或记忆、技能里的文件；不填为身份
  validateSearch: (search: Record<string, unknown>): { file?: string } => ({
    file: typeof search.file === "string" ? search.file : undefined,
  }),
  component: RoadmapStandsPage,
})

const standActivityRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId/activity",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapStandsPage,
})

// 运行记录并进了「动态」标签
const standRunsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId/runs",
  beforeLoad: ({ params }) => {
    requireRoadmapPreview()
    throw redirect({ to: "/stands/$standId/activity", params, replace: true })
  },
})

const oldBotsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/bots",
  beforeLoad: () => {
    requireRoadmapPreview()
    throw redirect({ to: "/stands", replace: true })
  },
})

const calendarRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/calendar",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapCalendarPage,
})

const calendarMonthRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/calendar/month",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapCalendarPage,
})

const todosRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/todos",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapTodosPage,
})

const todoListRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/todos/list",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapTodosPage,
})

const knowledgeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/knowledge",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapKnowledgePage,
})

const knowledgeDocumentRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/knowledge/$documentId",
  beforeLoad: requireRoadmapPreview,
  component: RoadmapKnowledgePage,
})

const pluginsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/plugins",
  beforeLoad: requireRoadmapPreview,
  component: PluginsPage,
})

// Old bookmarks return to conversations; records belong to the conversation context.
const missionsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/missions",
  component: () => <Navigate to="/" replace />,
})
const missionRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/missions/$missionId",
  component: () => <Navigate to="/" replace />,
})

const routeTree = rootRoute.addChildren([
  missionsRoute,
  missionRoute,
  indexRoute,
  conversationDefaultsRoute,
  subscriptionRoute,
  runtimeIndexRoute,
  runtimeSessionRoute,
  settingsRoute,
  standsRoute,
  standDetailRoute,
  standFollowingRoute,
  standSettingsRoute,
  standKnowledgeRoute,
  standActivityRoute,
  standRunsRoute,
  standChatRoute,
  oldBotsRoute,
  calendarRoute,
  calendarMonthRoute,
  todosRoute,
  todoListRoute,
  knowledgeRoute,
  knowledgeDocumentRoute,
  pluginsRoute,
  usageRoute,
])

// 演示模式用 hash 路由，只解析 # 后面那一段。TanStack 自带的 createHashHistory 会把外层的
// ?player=…&step=… 拼到路由的搜索参数后面，出现两个问号，?side= / ?rule= / ?mission= 会被解析乱。
function demoHashHistory() {
  return createBrowserHistory({
    parseLocation: () => {
      const href = window.location.hash.slice(1) || "/"
      const searchIndex = href.indexOf("?")
      const key = Math.random().toString(36).slice(2, 8)
      return {
        href,
        pathname: searchIndex > -1 ? href.slice(0, searchIndex) : href,
        search: searchIndex > -1 ? href.slice(searchIndex) : "",
        hash: "",
        state: window.history.state ?? { __TSR_index: 0, key, __TSR_key: key },
      }
    },
    createHref: (href) => `${window.location.pathname}${window.location.search}#${href}`,
  })
}

const router = createRouter({
  routeTree,
  ...(isDemoMode ? { history: demoHashHistory() } : {}),
})

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router
  }
}

export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}
