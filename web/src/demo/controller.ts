import { DemoPlayer } from "./player"
import { demoScripts, routineReplyScript } from "./scripts"
import { applyDemoScript } from "./store"
import { emitDemoSnapshot } from "./transport"

import { demoEvent } from "./data"

export { demoScripts }

// 这些引导目标在对话侧栏的「设置」页里。
export const settingsTargets = new Set(["scope", "keywords", "rules", "role", "sendPolicy"])
export const settingsPanel = '[role="tabpanel"][aria-label="设置"]'

// 「设置」页的入口在会话菜单里：先点开菜单，再点菜单项。每次调用只点一下，界面更新后再调，到位时返回 true。
export function showConversationSettings(show: boolean) {
  const menu = document.querySelector<HTMLButtonElement>('main button[aria-label="会话菜单"]')
  const menuOpen = menu?.getAttribute("aria-expanded") === "true"
  if (!!document.querySelector(settingsPanel) === show) {
    if (menuOpen) menu!.click()
    return !menuOpen
  }
  const next = show
    ? document.querySelector<HTMLButtonElement>('main button[aria-label="展开对话设置"]') ?? menu
    : document.querySelector<HTMLButtonElement>('button[aria-label="返回对话"]')
  next?.click()
  return false
}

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
  setTimeout(emitDemoSnapshot, 40)
})
