import {
  Navigate,
  RouterProvider,
  createRootRoute,
  createRoute,
  createRouter,
  type RouterHistory,
} from "@tanstack/react-router"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { RootLayout } from "@/routes/root"
import { InboxPage } from "@/routes/inbox"
import { RuntimePage } from "@/routes/runtime"
import { UsagePage } from "@/routes/usage"
import { SettingsPage } from "@/routes/settings"
import { DashboardPage } from "@/components/dashboard/dashboard-page"
import { StandsPage } from "@/routes/stands"
import { StandPage } from "@/routes/stand"
import { KnowledgePage } from "@/routes/knowledge"
import { ActivityPage } from "@/routes/activity"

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

const indexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/",
  component: DashboardPage,
})

const subscriptionRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/subscriptions/$subscriptionId",
  validateSearch: (search: Record<string, unknown>): { mission?: string } => ({
    mission: typeof search.mission === "string" && search.mission ? search.mission : undefined,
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

const standsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/stands", component: StandsPage })
const standRoute = createRoute({ getParentRoute: () => rootRoute, path: "/stands/$standId", component: StandPage })
const knowledgeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/knowledge",
  validateSearch: (search: Record<string, unknown>): { path?: string } => ({
    path: typeof search.path === "string" && search.path ? search.path : undefined,
  }),
  component: KnowledgePage,
})
const activityRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/activity",
  validateSearch: (search: Record<string, unknown>): { subscription?: string; stand?: string } => ({
    subscription: typeof search.subscription === "string" && search.subscription ? search.subscription : undefined,
    stand: typeof search.stand === "string" && search.stand ? search.stand : undefined,
  }),
  component: ActivityPage,
})

const settingsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/settings",
  component: SettingsPage,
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
  usageRoute,
  standsRoute,
  standRoute,
  knowledgeRoute,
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
