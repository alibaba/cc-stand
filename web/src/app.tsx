import {
  Navigate,
  RouterProvider,
  createRootRoute,
  createRoute,
  createRouter,
  redirect,
  type RouterHistory,
} from "@tanstack/react-router"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RootLayout } from "@/routes/root"
import { InboxPage } from "@/routes/inbox"
import { RuntimePage } from "@/routes/runtime"
import { UsagePage } from "@/routes/usage"
import { SettingsPage } from "@/routes/settings"
import { StandsPage } from "@/stand/StandsPage"
import { KnowledgePage } from "@/stand/KnowledgePage"
import { ActivityPage } from "@/stand/ActivityPage"
import { PluginsPage } from "@/stand/PluginsPage"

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

// 首页是全部对话的动态
const indexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/",
  component: ActivityPage,
})

const subscriptionRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/subscriptions/$subscriptionId",
  validateSearch: (search: Record<string, unknown>): { mission?: string; rule?: string; side?: "cc" | "activity" } => ({
    mission: typeof search.mission === "string" && search.mission ? search.mission : undefined,
    rule: typeof search.rule === "string" && search.rule ? search.rule : undefined,
    // 链接里指定打开对话侧栏的哪一页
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

const standsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands",
  component: StandsPage,
})

const standDetailRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId",
  component: StandsPage,
})

const standSettingsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId/settings",
  component: StandsPage,
})

const standKnowledgeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId/knowledge",
  // 打开哪一份：AGENTS.md、MEMORY.md、USER.md 或记忆、技能里的文件；不填为工作指南
  validateSearch: (search: Record<string, unknown>): { file?: string } => ({
    file: typeof search.file === "string" ? search.file : undefined,
  }),
  component: StandsPage,
})

const standActivityRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stands/$standId/activity",
  component: StandsPage,
})

// 知识库：不带参数是「最近」；path 是相对 workspace 根目录的文件夹或文档，"/" 为根目录；
// conversation（加 file）是某个对话的记忆
const knowledgeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/knowledge",
  validateSearch: (search: Record<string, unknown>): { path?: string; conversation?: string; file?: string } => ({
    path: typeof search.path === "string" && search.path ? search.path : undefined,
    conversation: typeof search.conversation === "string" && search.conversation ? search.conversation : undefined,
    file: typeof search.file === "string" && search.file ? search.file : undefined,
  }),
  component: KnowledgePage,
})

const pluginsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/plugins",
  component: PluginsPage,
})

// 全局动态并进了首页
const activityRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/activity",
  beforeLoad: () => {
    throw redirect({ to: "/", replace: true })
  },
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
  subscriptionRoute,
  runtimeIndexRoute,
  runtimeSessionRoute,
  settingsRoute,
  standsRoute,
  standDetailRoute,
  standSettingsRoute,
  standKnowledgeRoute,
  standActivityRoute,
  knowledgeRoute,
  pluginsRoute,
  activityRoute,
  usageRoute,
])

export function createAppRouter(history?: RouterHistory) {
  return createRouter({ routeTree, history })
}

type AppRouter = ReturnType<typeof createAppRouter>

declare module "@tanstack/react-router" {
  interface Register {
    router: AppRouter
  }
}

export function App({ router }: { router: AppRouter }) {
  return (
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}
