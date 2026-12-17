import { DemoPlayer } from "./player"
import { demoScripts, routineReplyScript } from "./scripts"
import { applyDemoScript } from "./store"
import { emitDemoSnapshot } from "./transport"

import { demoEvent } from "./data"

export { demoScripts }

// 对话怎么处理只在对话侧栏的「CC」页里配置：顶部是这个对话交给的 Stand，点开它是接管 CC 的编辑器（触发器、要求、边界）。
export const ccPanel = '[role="tabpanel"][aria-label="CC"]'
// 这些引导目标在接管 CC 的编辑器里；handler 是 CC 页顶部「对话交给了谁」那一块。
export const editorTargets = new Set(["condition", "sender", "requirement", "outbound"])
export const ccTargets = new Set([...editorTargets, "handler"])

// 剧本用路由参数（?side=cc&rule=…）直接打开 CC 页和编辑器。参数只在地址变化时生效：读者自己收起了侧栏、
// 或回到了 CC 列表之后又回到同一步，就补点一下。每次调用最多点一下，界面更新后再调，到位时返回 true。
export function showConversationCc(editor: boolean) {
  const panel = document.querySelector(ccPanel)
  if (!panel) {
    document.querySelector<HTMLButtonElement>('main [role="group"][aria-label="CC"] > button[aria-expanded="false"]:first-child')?.click()
    return false
  }
  if (!editor || panel.querySelector("form")) return true
  panel.querySelector<HTMLButtonElement>('button[aria-label^="配置"]')?.click()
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
