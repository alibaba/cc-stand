import { scenarios } from "./scenarios"
import { afterEach, describe, expect, it, vi } from "vitest"
import { demoDesignCases, designPlaylistScript } from "./design"
import { DemoPlayer } from "./player"
import { demoScripts, routineReplyText, routineReplyScript } from "./scripts"
import { applyDemoScript } from "./store"

describe("demo script source", () => {
  it("uses the structured JSON text for the playable script", () => {
    expect(routineReplyScript.id).toBe(routineReplyText.id)
    expect(routineReplyScript.name).toBe(routineReplyText.name)
    expect(routineReplyScript.steps).toHaveLength(routineReplyText.steps.length)
    expect(routineReplyText.steps.map((step) => step.route)).toEqual([
      "/",
      "/subscriptions/sub-zhou?side=cc&rule=cc-sub-zhou",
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

    const configured = applyDemoScript(routineReplyScript, 1)
    expect(configured.inbox).toHaveLength(0)
    // 怎么处理写在对话的接管 CC 上：交给它自己的 Stand，外发请求批准。
    expect(configured.cc.find(rule => rule.id === "cc-sub-zhou")).toMatchObject({
      takeover: true, stand_id: "stand-sub-zhou", source: { ref: "sub-zhou" }, boundary: { send_policy: "approval" },
    })
    expect(configured.stands.find(stand => stand.id === "stand-sub-zhou")).toMatchObject({ conversation_id: "sub-zhou", placeholder: true })
    expect(routineReplyScript.steps[1].focus).toBe("outbound")

    const incoming = applyDemoScript(routineReplyScript, 2)
    expect(incoming.subscriptions.some((entry) => entry.id === "sub-zhou")).toBe(true)
    expect(incoming.inbox[0]).toMatchObject({ status: "queued", stand_id: "stand-sub-zhou", cc_id: "cc-sub-zhou" })
    expect(incoming.inbox[0].events).toEqual([])

    const processing = applyDemoScript(routineReplyScript, 3)
    expect(processing.inbox[0].status).toBe("processing")

    const draft = applyDemoScript(routineReplyScript, 4)
    expect(draft.inbox[0].status).toBe("draft")
    expect(draft.inbox[0].reply_draft).toContain("16:00")

    const sent = applyDemoScript(routineReplyScript, 5)
    expect(sent.inbox[0].status).toBe("sent")
    expect(sent.inbox[0].action_attempts?.every((attempt) => attempt.status === "sent")).toBe(true)

  })
})

describe("guided scenarios", () => {
  it.each(scenarios)("rebuilds every $id scene when seeking backwards", (script) => {
    expect(script.steps.length).toBeGreaterThan(1)
    for (let i = script.steps.length - 1; i >= 0; i--) {
      const state = applyDemoScript(script, i)
      const step = script.steps[i]
      const current = state.inbox.at(-1)!
      const [path, search] = step.route.split("?")
      if (script.id === "registration" && i === 0) {
        expect(state.inbox).toHaveLength(0)
        expect(state.messages["sub-registration"].messages).toHaveLength(3)
        continue
      }
      expect(path).toBe("/subscriptions/" + current.subscription_id)
      // 每个对话恰有一条接管 CC，轮次记着它；路由里要打开的 CC 就是它。
      const takeover = state.cc.filter(rule => rule.takeover && rule.source.ref === current.subscription_id)
      expect(takeover).toHaveLength(1)
      expect(current).toMatchObject({ stand_id: takeover[0].stand_id, cc_id: takeover[0].id })
      expect(new URLSearchParams(search).get("rule") ?? takeover[0].id).toBe(takeover[0].id)
      expect(step.focus).toBeTruthy()
      expect(step.caption).toBeTruthy()
      expect(current.decision?.reasoning).not.toBe(step.caption)
      expect(state.messages[current.subscription_id].messages).toContain(current.message)
      expect(state.inbox.some(item => item.subscription_id === "sub-zhou")).toBe(false)
    }
  })

  it("报名通知只在交办后生成私有草稿，最终只发本人修改后的回复", () => {
    const script = demoScripts.find(entry => entry.id === "registration")!
    const draft = applyDemoScript(script, 1).inbox[0]
    expect(draft).toMatchObject({ status: "draft", send_policy: "approval", reply_draft: "周五下午五点前交报名表和作品简介。" })
    expect(draft.instructions?.[0].content).toBe(script.steps[0].compose)
    const final = applyDemoScript(script, script.steps.length - 1)
    expect(final.inbox[0]).toMatchObject({ status: "sent", reply_draft: "周五下午五点前交报名表和作品简介。简介我来写。" })
    expect(final.messages["sub-registration"].messages.map(m => m.content)).not.toContain(script.steps[0].compose)
  })

  it("keeps private instructions out of the shared conversation", () => {
    const script = demoScripts.find(entry => entry.id === "agent-handoff")!
    expect(script.steps[1].compose).toBeTruthy()
    expect(script.steps.at(-2)?.compose).toBe("谢谢！")
    for (const step of [7, 8]) {
      expect(applyDemoScript(script, step).inbox.at(-1)).toMatchObject({ status: "queued", events: [] })
    }
    const initial = applyDemoScript(script, 3).inbox[0]
    const edited = applyDemoScript(script, 4).inbox[0]
    expect(edited.status).toBe("draft")
    expect(edited.reply_draft).toContain(initial.reply_draft)
    expect(edited.reply_draft).not.toBe(initial.reply_draft)
    const state = applyDemoScript(script, script.steps.length - 1)
    const [summary, response, direct] = state.inbox
    expect(summary.status).toBe("sent")
    expect(summary.reply_draft).toBe(edited.reply_draft)
    expect(summary.instructions?.[0].content).toContain("先给我看")
    expect(JSON.stringify(state.messages[summary.subscription_id].messages)).not.toContain("先给我看")
    expect(response).toMatchObject({ status: "ignored", events: [], decision: { action: "ignore" } })
    expect(response.message.content).toBe("高效！")
    expect(direct).toMatchObject({ direct: true, status: "sent", reply_draft: "谢谢！" })
    expect(direct.action_plan).toBeUndefined()
  })

  it("keeps the original two-action receipt when switching to the manager group", () => {
    const script = demoScripts.find(entry => entry.id === "personal-todo")!
    const state = applyDemoScript(script, script.steps.length - 1)
    const creation = state.inbox[0]
    expect(creation.action_plan?.actions.map(a => a.type)).toEqual(["todo_create", "reply"])
    expect(creation.action_plan?.actions[1].depends_on).toEqual(["todo"])
    const receipt = creation.action_attempts![0].resource_id
    expect(receipt).toBeTruthy()
    expect(state.todoDemo?.tasks).toMatchObject([{ id: receipt, done: true }])
    expect(state.inbox.at(-1)?.action_plan?.actions[0]).toMatchObject({ type: "todo_done", target: { task_id: receipt }, done: true })
    expect(state.inbox.at(-1)?.status).toBe("sent")
    expect(state.inbox[0].action_attempts?.map(action => action.status)).toEqual(["sent", "sent"])
    // 一人群绑定了全局 Stand：只有自己发的消息触发，外发替我决定。
    expect(state.cc.find(rule => rule.takeover && rule.source.ref === "sub-manager")).toMatchObject({
      stand_id: "root", when: { trigger_scope: "me" }, boundary: { send_policy: "auto" },
    })
    expect(state.inbox.at(-1)?.stand_id).toBe("root")
  })
})

describe("DemoPlayer", () => {
  afterEach(() => vi.useRealTimers())

  it("loads the requested preview directly, without rendering the first scene", () => {
    const present = vi.fn(applyDemoScript)
    const player = new DemoPlayer(demoScripts, present)
    const index = demoDesignCases.findIndex(entry => entry.id === "draft-approval")
    player.selectScript(designPlaylistScript, index)
    expect(present).toHaveBeenCalledTimes(1)
    expect(present.mock.results[0].value.inbox[0].status).toBe("draft")
    expect(player.getSnapshot()).toMatchObject({ stepIndex: index, playing: false })
  })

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
    vi.advanceTimersByTime(2600)
    expect(player.getSnapshot()).toMatchObject({ stepIndex: 1, playing: true, speed: 2 })
    player.pause()
    vi.advanceTimersByTime(5000)
    expect(player.getSnapshot().stepIndex).toBe(1)

    player.play()
    vi.advanceTimersByTime(15000)
    expect(player.getSnapshot()).toMatchObject({ stepIndex: 5, playing: false })
    player.reset()
    expect(player.getSnapshot().stepIndex).toBe(0)
    expect(presented).toContain(5)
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
