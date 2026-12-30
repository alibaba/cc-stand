import * as React from "react"
import { Outlet } from "@tanstack/react-router"
import { useQueryClient } from "@tanstack/react-query"
import { WifiOff } from "lucide-react"
import { Toaster } from "sonner"
import { startEventStream } from "@/api/events"
import { useAppStore } from "@/stores/app-store"
import { applyResolvedTheme, applyTheme, resolveTheme } from "@/lib/theme"
import { GlobalTools, type GlobalToolSelection } from "@/components/layout/global-tool-toggle"
import { Header, NavRail } from "@/components/layout/header"
import { StandLauncher } from "@/stand/StandLauncher"
import { StarPromptCard } from "@/components/star-prompt-card"
import { useNavLayout } from "@/stand/stands"
import { TooltipProvider } from "@/components/ui/tooltip"
import { CopyableError } from "@/components/ui/copyable-error"

export function RootLayout() {
  const queryClient = useQueryClient()
  const sseConnected = useAppStore((s) => s.sseConnected)
  const theme = useAppStore((s) => s.theme)
  const [globalTool, setGlobalTool] = React.useState<GlobalToolSelection | null>(null)
  // 页面里的提示（如跨组织未授权）要求打开全局设置的某一类
  const settingsRequest = useAppStore((s) => s.settingsRequest)
  React.useEffect(() => {
    if (!settingsRequest) return
    setGlobalTool({ id: "settings", section: settingsRequest, trigger: document.activeElement instanceof HTMLElement ? document.activeElement : document.body })
    useAppStore.getState().requestSettings(null)
  }, [settingsRequest])
  // 主导航可以放在左侧一列，设置里切换
  const rail = useNavLayout((state) => state.rail)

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
        {rail ? <NavRail /> : <Header />}
        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
        {sseConnected === false && (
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
        <GlobalTools active={globalTool} onChange={setGlobalTool} />
        <StarPromptCard />
        <StandLauncher />
      </div>
      <Toaster position="bottom-right" richColors closeButton />
    </TooltipProvider>
  )
}
