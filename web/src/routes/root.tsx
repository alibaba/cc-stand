import * as React from "react"
import { Outlet } from "@tanstack/react-router"
import { useQueryClient } from "@tanstack/react-query"
import { WifiOff } from "lucide-react"
import { Toaster } from "sonner"
import { startEventStream } from "@/api/events"
import { useAppStore } from "@/stores/app-store"
import { applyResolvedTheme, applyTheme, resolveTheme } from "@/lib/theme"
import { Header } from "@/components/layout/header"
import { TooltipProvider } from "@/components/ui/tooltip"
import { CopyableError } from "@/components/ui/copyable-error"

export function RootLayout() {
  const queryClient = useQueryClient()
  const sseConnected = useAppStore((s) => s.sseConnected)
  const theme = useAppStore((s) => s.theme)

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
      <div className="flex h-dvh min-h-0 flex-col overflow-hidden">
        <Header />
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
      <Toaster position="bottom-right" richColors closeButton />
    </TooltipProvider>
  )
}
