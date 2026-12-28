import {
  Navigate,
  RouterProvider,
  createRootRoute,
  createRoute,
  createRouter,
  lazyRouteComponent,
  redirect,
  type RouterHistory,
} from "@tanstack/react-router"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RootLayout } from "@/routes/root"
import { JoinPage } from "@/a2ui/JoinPage"
import { InboxPage } from "@/routes/inbox"
import { SettingsPage } from "@/routes/settings"
import { StandsPage } from "@/stand/StandsPage"
import { KnowledgePage } from "@/stand/KnowledgePage"
import { ActivityPage } from "@/stand/ActivityPage"
import { PluginsPage } from "@/stand/PluginsPage"
import { TodosPage } from "@/stand/TodosPage"
import { CalendarPage } from "@/stand/CalendarPage"
import { ConversationDefaultsPage } from "@/stand/ConversationDefaultsPage"
import { StandChatPage } from "@/stand/StandChatPage"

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

const workspaceRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/workspace",
  component: lazyRouteComponent(() => import("@/workspace/WorkspacePage"), "WorkspacePage"),
})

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

const joinRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/a2ui/join",
  component: JoinPage,
})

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

// 知识库：不带 path 是「最近」；path 是相对 workspace 根目录的文件夹或文档，"/" 为根目录
const knowledgeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/knowledge",
  validateSearch: (search: Record<string, unknown>): { path?: string } => ({
    path: typeof search.path === "string" && search.path ? search.path : undefined,
  }),
  component: KnowledgePage,
})

// 新对话的默认规则：新私聊、新群聊交给谁、怎么处理
const conversationDefaultsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/conversation-defaults",
  component: ConversationDefaultsPage,
})

// 和某个 Stand 对话的整页；浮标里是同一次对话
const standChatRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/stand-chats/$standId",
  component: StandChatPage,
})

const pluginsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/plugins",
  component: PluginsPage,
})

const todosRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/plugins/todos",
  component: TodosPage,
})

const calendarRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/plugins/calendar",
  component: CalendarPage,
})

const legacyTodosRedirectRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/todos",
  component: () => <Navigate to="/plugins/todos" replace />,
})

const legacyCalendarRedirectRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/calendar",
  component: () => <Navigate to="/plugins/calendar" replace />,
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
  workspaceRoute,
  subscriptionRoute,
  joinRoute,
  settingsRoute,
  standsRoute,
  standDetailRoute,
  standSettingsRoute,
  standKnowledgeRoute,
  standActivityRoute,
  knowledgeRoute,
  pluginsRoute,
  todosRoute,
  calendarRoute,
  legacyTodosRedirectRoute,
  legacyCalendarRedirectRoute,
  conversationDefaultsRoute,
  standChatRoute,
  activityRoute,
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
