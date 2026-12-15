import React from "react"
import ReactDOM from "react-dom/client"
import { createHashHistory } from "@tanstack/react-router"
import { App, createAppRouter } from "@/app"
import { demoPlayer } from "./controller"
import { applyTheme, type Theme } from "@/lib/theme"
import { useAppStore } from "@/stores/app-store"
import { DemoDirector } from "./DemoDirector"
import { DemoCoachmark } from "./DemoCoachmark"
import { DemoDocument } from "./DemoDocument"
import { demoScripts } from "./scripts"
import { DemoStateDriver } from "./DemoStateDriver"
import { demoDesignCases, designPlaylistScript } from "./design"
import "./demo.css"
import "./player.css"

// 只在演示入口替换主题动作。父页和工作台里的切换按钮都不写入用户偏好。
function setDemoTheme(theme: Theme) {
  useAppStore.setState({ theme })
  applyTheme(theme)
}

function PlayerThemeSync() {
  React.useLayoutEffect(() => {
    if (window.parent === window) return
    const receive = (event: MessageEvent) => {
      if (event.source !== window.parent || event.origin !== location.origin) return
      if (event.data?.type !== "cc-stand-demo-theme") return
      const { theme } = event.data
      if (theme === "light" || theme === "dark") setDemoTheme(theme)
    }
    window.addEventListener("message", receive)
    return () => window.removeEventListener("message", receive)
  }, [])
  return null
}

const params = new URLSearchParams(location.search)
const stateCaseIndex = demoDesignCases.findIndex((entry) => entry.id === params.get("case"))
const stateCase = demoDesignCases[stateCaseIndex]
const playerScript = stateCase ? designPlaylistScript : demoScripts.find((script) => script.id === params.get("player"))
const statePreview = params.has("preview")
const isHelpPage = /\/help\/demo\/?$|\/help\.html$/.test(location.pathname)
const root = ReactDOM.createRoot(document.getElementById("root")!)

if (!playerScript && (isHelpPage || params.has("doc") || params.has("design"))) {
  applyTheme(useAppStore.getState().theme)
  const script = demoScripts.find((entry) => entry.id === params.get("doc")) ?? demoScripts[0]
  root.render(<React.StrictMode><DemoDocument script={script} /></React.StrictMode>)
} else {
  const theme = params.get("theme")
  useAppStore.setState({ setTheme: setDemoTheme })
  setDemoTheme(theme === "dark" || theme === "light" || theme === "system" ? theme : useAppStore.getState().theme)

  // 静态界面预览没有播放栏，也要在控制台首次查询前装入对应数据。
  const step = stateCase ? stateCaseIndex : Number(params.get("step"))
  demoPlayer.selectScript(playerScript ?? demoScripts[0], Number.isInteger(step) ? step : 0)
  if (!statePreview && params.has("autoplay")) demoPlayer.play()

  const router = createAppRouter(createHashHistory())
  router.subscribe("onResolved", ({ toLocation }) => {
    const { script, stepIndex } = demoPlayer.getSnapshot()
    if (script.steps[stepIndex].route.split("?")[0] !== toLocation.pathname) demoPlayer.explore()
  })

  root.render(
    <React.StrictMode>
      <PlayerThemeSync />
      <App router={router} />
      {stateCase ? <DemoStateDriver /> : <DemoCoachmark />}
      {(!stateCase || !statePreview) && <DemoDirector embedded={!!playerScript} />}
    </React.StrictMode>,
  )
}
