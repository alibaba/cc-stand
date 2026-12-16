import * as React from "react"
import { Outlet, useRouterState } from "@tanstack/react-router"
import { useQueryClient } from "@tanstack/react-query"
import { WifiOff } from "lucide-react"
import { Toaster } from "sonner"
import { startEventStream } from "@/api/events"
import { useAppStore } from "@/stores/app-store"
import { applyResolvedTheme, applyTheme, resolveTheme } from "@/lib/theme"
import { RoadmapGlobalTools, type RoadmapToolSelection } from "@/components/layout/global-tool-toggle"
import { Header, NavRail } from "@/components/layout/header"
import { GlobalAssistant } from "@/components/layout/global-assistant"
import { StandLauncher } from "@/demo/roadmap/session-triggers/StandLauncher"
import { useRoadmapNav } from "@/demo/roadmap/session-triggers/stands"
import { TooltipProvider } from "@/components/ui/tooltip"
import { CopyableError } from "@/components/ui/copyable-error"
import { demoPlayer } from "@/demo/controller"
import { isDemoMode } from "@/demo/transport"
import { isRoadmapMode } from "@/demo/roadmap/mode"

function DemoRouteWatcher() {
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  React.useEffect(() => {
    // 离开这一步的页面才算自己在逛；路线图剧本每一步也有自己的页面，按这一步比，不按剧本起点比
    const snapshot = demoPlayer.getSnapshot()
    const route = snapshot.script.steps[snapshot.stepIndex]?.route
    if (route && route.split("?")[0] !== pathname) demoPlayer.explore()
  }, [pathname])
  return null
}

export function RootLayout() {
  const queryClient = useQueryClient()
  const sseConnected = useAppStore((s) => s.sseConnected)
  const theme = useAppStore((s) => s.theme)
  const roadmap = isDemoMode && isRoadmapMode()
  const [globalTool, setGlobalTool] = React.useState<RoadmapToolSelection | null>(null)
  // 试验：主导航放在左侧一列；链接上的 ?nav=rail / ?nav=top 直接切换
  const rail = useRoadmapNav((state) => state.rail) && roadmap
  React.useEffect(() => {
    const nav = new URLSearchParams(window.location.search).get("nav")
    if (nav === "rail" || nav === "top") useRoadmapNav.getState().setRail(nav === "rail")
  }, [])

  React.useEffect(() => startEventStream(queryClient), [queryClient])

  // 应用主题偏好；system 模式下监听 OS 深浅变化实时切换。
  React.useEffect(() => {
    applyTheme(theme)
    if (theme !== "system") return
    const mql = window.matchMedia("(prefers-color-scheme: dark)")
    const onChange = () => applyResolvedTheme(resolveTheme("system"))
    mql.addEventListener("change", onChange)
    return () => mql.removeEventListener("change", onChange)
  }, [theme])

  return (
    <TooltipProvider delayDuration={300}>
      <div className={rail ? "flex h-dvh min-h-0 overflow-hidden" : "flex h-dvh min-h-0 flex-col overflow-hidden"}>
        {isDemoMode && <DemoRouteWatcher />}
        {rail ? <NavRail /> : <Header roadmap={roadmap} />}
        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
        {!sseConnected && (
          <CopyableError
            copyText="事件流连接已断开，正在自动重连；期间状态可能不是最新。"
            className="h-8 shrink-0 border-b border-border bg-warning-soft text-xs text-warning"
            contentClassName="flex h-full items-center justify-center gap-2"
            buttonClassName="top-1 h-6 w-6"
          >
            <WifiOff className="h-3.5 w-3.5" aria-hidden />
            事件流连接已断开，正在自动重连；期间状态可能不是最新。
          </CopyableError>
        )}
        <main className="flex min-h-0 flex-1 overflow-hidden">
          <Outlet />
        </main>
        </div>
        {roadmap && <RoadmapGlobalTools active={globalTool} onChange={setGlobalTool} />}
        {roadmap ? <StandLauncher /> : <GlobalAssistant />}
      </div>
      <Toaster position="bottom-right" richColors closeButton />
    </TooltipProvider>
  )
}
