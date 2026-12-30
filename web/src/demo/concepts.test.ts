import { describe, expect, it, vi } from "vitest"
import { concepts } from "./concepts"
import { DemoPlayer } from "./player"
import { demoScripts } from "./scripts"
import { applyDemoScript } from "./store"

describe("六幕功能预览", () => {
  it("每幕都能从首页跳到独立文档，存量剧本仍可用", () => {
    expect(concepts.map(scene => scene.script.name)).toEqual([
      "第三类气泡", "CC", "Stand", "外脑", "Proactive & Always-On", "插件生态",
    ])
    expect(new Set(demoScripts.map(script => script.id)).size).toBe(demoScripts.length)
    expect(demoScripts).toContainEqual(expect.objectContaining({ id: "registration" }))
    for (const { script } of concepts) expect(demoScripts).toContain(script)
  })

  it.each(concepts)("从 $script.name 的功能预览开始播放，暂停后继续，结束可重播", ({ script, intro, hint, hintEn, stepsEn }) => {
    vi.useFakeTimers()
    const player = new DemoPlayer(demoScripts, applyDemoScript)
    try {
      player.selectScript(script, intro, true)
      expect(script.steps[intro].focus).toBeTruthy()
      expect(hint && hintEn).toBeTruthy()
      expect(stepsEn).toHaveLength(script.steps.length)
      expect([hint, ...script.steps.map(step => step.caption)].join("")).not.toContain("你")
      vi.runAllTimers()
      expect(player.getSnapshot()).toMatchObject({ intro: true, stepIndex: intro, playing: false })
      player.play()
      expect(player.getSnapshot()).toMatchObject({ intro: false, stepIndex: 0, playing: true })
      vi.advanceTimersToNextTimer()
      player.pause()
      player.play()
      expect(player.getSnapshot().stepIndex).toBe(1)
      vi.runAllTimers()
      expect(player.getSnapshot()).toMatchObject({ playing: false, stepIndex: script.steps.length - 1 })
      player.play()
      expect(player.getSnapshot().stepIndex).toBe(0)
    } finally {
      player.pause()
      vi.useRealTimers()
    }
  })

  it("外脑按原文更正记忆，保留知识库中的原始答复", () => {
    const { script, intro } = concepts.find(scene => scene.script.id === "keep-judgment")!
    const source = new URL(script.steps[intro].route, "https://demo.local")
    expect(source.pathname).toBe("/knowledge")
    const path = source.searchParams.get("path")!
    const start = applyDemoScript(script, intro)
    expect(start.files[path].content).toContain("可以参展。画册的事我再确认一下。")
    const memory = Object.keys(start.files).find(file => file.startsWith("小岚/memory/"))!
    expect(start.files[memory].content).toContain("展览和画册都已同意")
    const end = applyDemoScript(script, script.steps.length - 1)
    expect(end.files[path].content).toBe(start.files[path].content)
    expect(end.files[memory].content).toContain("只同意参展")
    expect(end.files["小岚/AGENTS.md"].content).toContain("每增加一种用途")
  })

  it("乱序切换后，草稿、主动汇报和插件事件仍能独立还原", () => {
    const preview = (index: number) => applyDemoScript(concepts[index].script, concepts[index].intro)
    expect(preview(5).todoDemo?.tasks[0]).toMatchObject({ done: false, title: "提交 80 字展签简介" })
    expect(preview(0).inbox.at(-1)).toMatchObject({ status: "draft", instructions: [{ content: "帮我拟个回复" }, { content: "只答应参展，画册等我确认" }] })
    expect(preview(4).inbox.at(-1)?.reply_draft).toContain("17:00")
    expect(preview(5).inbox.at(-1)?.reply_draft).toContain("还没勾选完成")
  })
})
