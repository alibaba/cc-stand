import React from "react"
import ReactDOM from "react-dom/client"
import { createBrowserHistory } from "@tanstack/react-router"
import { App, createAppRouter } from "@/app"
import { concepts } from "./concepts"
import { demoPlayer } from "./controller"
import { applyTheme, type Theme } from "@/lib/theme"
import { useNavLayout, useProcessView } from "@/stand/stands"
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

// 演示自己的参数（player、step、theme）在查询串里，控制台的路由在 # 后面。自带的 hash history 会把查询串
// 拼到路由后面，知识库的 ?path=、对话的 ?side= 在前进后退时会被拼坏，这里只读 # 后面的部分。
function createDemoHistory() {
  return createBrowserHistory({
    parseLocation: () => {
      const href = location.hash.slice(1) || "/"
      const search = href.indexOf("?")
      // 播放器直接改 hash 换页，那一条历史记录没有路由的 state。
      const key = Math.random().toString(36).slice(2)
      return {
        href,
        pathname: search < 0 ? href : href.slice(0, search),
        search: search < 0 ? "" : href.slice(search),
        hash: "",
        state: history.state ?? { __TSR_index: 0, key, __TSR_key: key },
      }
    },
    createHref: (href) => `${location.pathname}${location.search}#${href}`,
  })
}

function PlayerChrome() {
  const [en, setEn] = React.useState(params.get("lang") === "en")
  React.useLayoutEffect(() => {
    if (window.parent === window) return
    const receive = (event: MessageEvent) => {
      if (event.source !== window.parent || event.origin !== location.origin) return
      if (event.data?.type === "demo-language") setEn(event.data.en)
      if (event.data?.type !== "cc-stand-demo-theme") return
      const { theme } = event.data
      if (theme === "light" || theme === "dark") setDemoTheme(theme)
    }
    window.addEventListener("message", receive)
    return () => window.removeEventListener("message", receive)
  }, [])
  return <>
    {stateCase ? <DemoStateDriver /> : <DemoCoachmark en={en} />}
    {(!stateCase || !statePreview) && <DemoDirector embedded={!!playerScript} en={en} />}
  </>
}

const params = new URLSearchParams(location.search)
const stateCaseIndex = demoDesignCases.findIndex((entry) => entry.id === params.get("case"))
const stateCase = demoDesignCases[stateCaseIndex]
const playerScript = stateCase ? designPlaylistScript : demoScripts.find((script) => script.id === params.get("player"))
const statePreview = params.has("preview")
const isHelpPage = /\/help\/demo\/?$|\/help\.html$/.test(location.pathname)
const container = document.getElementById("root")!
const root = ReactDOM.createRoot(container)

if (container.dataset.guide || (!playerScript && (isHelpPage || params.has("doc") || params.has("design")))) {
  applyTheme(useAppStore.getState().theme)
  const script = demoScripts.find((entry) => entry.id === params.get("doc")) ?? demoScripts[0]
  root.render(<React.StrictMode><DemoDocument script={script} guideId={container.dataset.guide} /></React.StrictMode>)
} else {
  const theme = params.get("theme")
  useAppStore.setState({ setTheme: setDemoTheme })
  setDemoTheme(theme === "dark" || theme === "light" || theme === "system" ? theme : useAppStore.getState().theme)

  if (playerScript && !stateCase && params.get("nav") === "wide") {
    useNavLayout.persist?.setOptions({ name: "cc-stand-demo-nav" })
    useProcessView.persist?.setOptions({ name: "cc-stand-demo-process" })
    const desktop = matchMedia("(min-width: 800px)")
    const layout = () => useNavLayout.setState({ rail: desktop.matches, wide: desktop.matches })
    layout()
    desktop.addEventListener("change", layout)
  }

  // 外观里的「处理过程」存在本机，会改变气泡的样子：演示每次都从收起开始，只有对应的界面预览展开它。
  useProcessView.setState({ expanded: false })

  // 静态界面预览没有播放栏，也要在控制台首次查询前装入对应数据。
  const step = stateCase ? stateCaseIndex : Number(params.get("step"))
  const scene = concepts.find(entry => entry.script === playerScript)
  if (scene && !params.has("step") && !params.has("autoplay")) {
    demoPlayer.selectScript(scene.script, scene.intro, true)
  } else {
    demoPlayer.selectScript(playerScript ?? demoScripts[0], Number.isInteger(step) ? step : 0)
  }
  if (!statePreview && params.has("autoplay")) demoPlayer.play()

  const router = createAppRouter(createDemoHistory())
  router.subscribe("onResolved", ({ toLocation }) => {
    const { script, stepIndex } = demoPlayer.getSnapshot()
    if (toLocation.pathname === location.hash.slice(1).split("?")[0] && script.steps[stepIndex].route.split("?")[0] !== toLocation.pathname) demoPlayer.explore()
  })

  root.render(
    <React.StrictMode>
      <App router={router} />
      <PlayerChrome />
    </React.StrictMode>,
  )
}
