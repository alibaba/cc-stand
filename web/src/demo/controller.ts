import { DemoPlayer } from "./player"
import { demoScripts, routineReplyScript } from "./scripts"
import { applyDemoScript } from "./store"
import { emitDemoSnapshot } from "./transport"
import { useAppStore } from "@/stores/app-store"

import { demoEvent } from "./data"

export { demoScripts }

export const inspectorTargets = new Set(["scope", "keywords", "rules", "role", "sendPolicy"])

let progressTimer: ReturnType<typeof setTimeout>

export const demoPlayer = new DemoPlayer(demoScripts, (script, stepIndex) => {
  clearTimeout(progressTimer)
  const state = applyDemoScript(script, stepIndex)
  const round = state.inbox.find((entry) => entry.status === "processing")
  if (script === routineReplyScript && round) {
    progressTimer = setTimeout(() => {
      round.events = [
        ...(round.events ?? []).map((event) => ({ ...event, done: true })),
        demoEvent("text", "已确认今天 16:00 评审，正在起草回复…", { role: "proxy", done: false }),
      ]
      emitDemoSnapshot()
    }, 1100)
  }
  window.location.hash = `#${script.steps[stepIndex].route}`
  const focus = script.steps[stepIndex].focus
  if (focus) {
    useAppStore.setState({ inspectorOpen: inspectorTargets.has(focus) })
  } else if (innerWidth < 1400 && script.steps[stepIndex].route.startsWith("/subscriptions/")) {
    useAppStore.setState({ inspectorOpen: false })
  }
  setTimeout(emitDemoSnapshot, 40)
})
