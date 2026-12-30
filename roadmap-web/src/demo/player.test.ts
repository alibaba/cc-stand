import { afterEach, describe, expect, it, vi } from "vitest"
import { DemoPlayer } from "./player"
import { routineReplyText, routineReplyScript } from "./scripts"
import { applyDemoScript } from "./store"

describe("demo script source", () => {
  it("uses the structured JSON text for the playable script", () => {
    expect(routineReplyScript.id).toBe(routineReplyText.id)
    expect(routineReplyScript.name).toBe(routineReplyText.name)
    expect(routineReplyScript.steps).toHaveLength(routineReplyText.steps.length)
    expect(routineReplyText.steps.map((step) => step.route)).toEqual([
      "/",
      "/subscriptions/sub-zhou",
      "/subscriptions/sub-zhou",
      "/subscriptions/sub-zhou",
      "/subscriptions/sub-zhou",
    ])
    for (const step of routineReplyText.steps) {
      expect(step.title).toBeTruthy()
      expect(step.plot).toBeTruthy()
      expect(step.operation).toBeTruthy()
      expect(step.mutation).toBeTruthy()
    }
  })
})

describe("routine reply script", () => {
  it("uses an existing subscription, prepares a draft and sends after approval", () => {
    expect(applyDemoScript(routineReplyScript, 0).subscriptions.some((entry) => entry.id === "sub-zhou")).toBe(true)

    const incoming = applyDemoScript(routineReplyScript, 1)
    expect(incoming.subscriptions.some((entry) => entry.id === "sub-zhou")).toBe(true)
    expect(incoming.inbox[0].status).toBe("queued")
    expect(incoming.inbox[0].events).toEqual([])

    const processing = applyDemoScript(routineReplyScript, 2)
    expect(processing.inbox[0].status).toBe("processing")

    const draft = applyDemoScript(routineReplyScript, 3)
    expect(draft.inbox[0].status).toBe("draft")
    expect(draft.inbox[0].reply_draft).toContain("16:00")

    const sent = applyDemoScript(routineReplyScript, 4)
    expect(sent.inbox[0].status).toBe("sent")
    expect(sent.inbox[0].action_attempts?.every((attempt) => attempt.status === "sent")).toBe(true)

  })
})

describe("DemoPlayer", () => {
  afterEach(() => vi.useRealTimers())

  it("drives navigation, playback, pause, speed and reset outside the view", () => {
    vi.useFakeTimers()
    const presented: number[] = []
    const player = new DemoPlayer([routineReplyScript], (_script, stepIndex) => { presented.push(stepIndex) })

    player.jump()
    player.next()
    expect(player.getSnapshot().stepIndex).toBe(1)
    player.previous()
    expect(player.getSnapshot().stepIndex).toBe(0)

    player.setSpeed(2)
    player.play()
    vi.advanceTimersByTime(1300)
    expect(player.getSnapshot()).toMatchObject({ stepIndex: 1, playing: true, speed: 2 })
    player.pause()
    vi.advanceTimersByTime(5000)
    expect(player.getSnapshot().stepIndex).toBe(1)

    player.play()
    vi.advanceTimersByTime(15000)
    expect(player.getSnapshot()).toMatchObject({ stepIndex: 4, playing: false })
    player.reset()
    expect(player.getSnapshot().stepIndex).toBe(0)
    expect(presented).toContain(4)
  })

  it("opens a linked step without applying the first step", () => {
    const present = vi.fn()
    const player = new DemoPlayer([routineReplyScript], present)

    player.selectScript([routineReplyScript], routineReplyScript.id, 3)

    expect(present.mock.calls).toEqual([[routineReplyScript, 3]])
    expect(player.getSnapshot().stepIndex).toBe(3)
  })

  it("pauses for free exploration and resumes the script through navigation", () => {
    vi.useFakeTimers()
    const player = new DemoPlayer([routineReplyScript], () => {})
    player.play()
    player.explore()
    expect(player.getSnapshot()).toMatchObject({ playing: false, exploring: true })
    player.next()
    expect(player.getSnapshot()).toMatchObject({ stepIndex: 1, exploring: false })
    player.play()
    expect(player.getSnapshot().exploring).toBe(false)
  })
})
