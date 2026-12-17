import { DemoPlayer } from "./player"
import { demoScripts } from "./scripts"
import { applyDemoScript } from "./store"
import { emitDemoSnapshot } from "./transport"
import { useAppStore } from "@/stores/app-store"

import { demoEvent } from "./data"
import { designPlaylistId } from "./design"

export { demoScripts }

let progressTimer: ReturnType<typeof setTimeout>

export const demoPlayer = new DemoPlayer(demoScripts, (script, stepIndex) => {
  clearTimeout(progressTimer)
  if (script.track === "roadmap") {
    script.apply(stepIndex)
    const url = new URL(location.href)
    url.searchParams.set("step", String(stepIndex))
    history.replaceState(history.state, "", url)
    const route = script.steps[stepIndex]?.route
    if (route) window.location.hash = `#${route}`
    else if (!location.hash) window.location.hash = `#${script.route}`
    setTimeout(emitDemoSnapshot, 40)
    return
  }
  const state = applyDemoScript(script, stepIndex)
  const round = state.inbox.find((entry) => entry.status === "processing")
  if (script.id !== designPlaylistId && round) {
    progressTimer = setTimeout(() => {
      round.events = [
        ...(round.events ?? []).map((event) => ({ ...event, done: true })),
        demoEvent("text", "已确认今天 16:00 评审，正在起草回复…", { role: "proxy", done: false }),
      ]
      emitDemoSnapshot()
    }, 1100)
  }
  window.location.hash = `#${script.steps[stepIndex].route}`
  if (innerWidth < 1400 && script.steps[stepIndex].route.startsWith("/subscriptions/")) {
    useAppStore.setState({ inspectorOpen: false })
  }
  setTimeout(emitDemoSnapshot, 40)
})
