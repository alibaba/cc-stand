import { createDemoState } from "./data"
import type { DemoScript, DemoState } from "./types"

let state = createDemoState()

export function getDemoState() {
  return state
}

export function applyDemoScript(script: DemoScript, stepIndex: number): DemoState {
  state = createDemoState()
  script.setup?.(state)
  const last = Math.max(0, Math.min(stepIndex, script.steps.length - 1))
  for (let index = 0; index <= last; index += 1) script.steps[index].apply(state)
  state.config.subscriptions = state.subscriptions
  Object.keys(state.messages).forEach((subscriptionId) => {
    state.messages[subscriptionId].pending = state.inbox.filter((entry) =>
      entry.subscription_id === subscriptionId && ["queued", "processing", "draft"].includes(entry.status),
    )
  })
  return state
}
