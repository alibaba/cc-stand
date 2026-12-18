import "@/demo/roadmap/boot"
import React from "react"
import ReactDOM from "react-dom/client"
import { App } from "@/app"
import { applyTheme, getStoredTheme } from "@/lib/theme"
import { DemoDirector } from "@/demo/DemoDirector"
import { isDemoMode } from "@/demo/transport"
import { RoadmapPlayback } from "@/demo/roadmap/session-triggers/Playback"
import { roadmapScripts } from "@/demo/roadmap"
import { isRoadmapMode } from "@/demo/roadmap/mode"
import "@/styles/globals.css"

// 这里只放路线图。场景、设计和使用文档由正式产品的演示提供（web/ 构建出的 help.html），
// 其余网址原样转过去；开发时由 vite 把它们交给本仓库的 web/
const productDemo = import.meta.env.VITE_PRODUCT_DEMO_URL || "https://alibaba.github.io/cc-stand/help.html"

if (isDemoMode && !isRoadmapMode()) {
  location.replace(`${productDemo}${location.search}${location.hash}`)
} else {
  // 首屏前同步应用主题，避免暗色闪烁
  applyTheme(getStoredTheme())
  const params = new URLSearchParams(location.search)
  // 旧网址 player=session-triggers 打开第一个路线图剧本
  const roadmapScript = isDemoMode ? roadmapScripts.find(({ id }) => id === params.get("player")) ?? roadmapScripts[0] : undefined
  const requestedStep = Number(params.get("step"))
  const playerStep = roadmapScript
    ? Math.max(0, Math.min(Number.isInteger(requestedStep) ? requestedStep : 0, roadmapScript.steps.length - 1))
    : undefined
  if (roadmapScript) roadmapScript.apply(playerStep ?? 0)

  ReactDOM.createRoot(document.getElementById("root")!).render(
    <React.StrictMode>
      <App />
      {roadmapScript && (
        <>
          <RoadmapPlayback />
          <DemoDirector embeddedScript={roadmapScript} embeddedStep={playerStep} />
        </>
      )}
    </React.StrictMode>,
  )
}
