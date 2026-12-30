import { describe, expect, it } from "vitest"
import type { CCDefault } from "@/api/stands"
import { defaultToTrigger, triggerToDefault } from "./cc"

// 新对话的默认规则（CCDefault）和界面草稿互转。默认规则没有 id、目录、来源，只有：建不建、交给谁、触发器、要求、边界。

const match = { all: [{ field: "sender", contains: "周" }] }

function stored(patch: Partial<CCDefault> = {}): CCDefault {
  return { enabled: true, stand_id: "", ...patch }
}

describe("defaultToTrigger", () => {
  it("reads an empty stand_id as the new conversation's own Stand and a set one as that Stand", () => {
    expect(defaultToTrigger(stored()).standIds).toEqual([])
    expect(defaultToTrigger(stored({ stand_id: "review" })).standIds).toEqual(["review"])
  })

  it("carries whether such conversations are created at all", () => {
    expect(defaultToTrigger(stored({ enabled: true })).enabled).toBe(true)
    expect(defaultToTrigger(stored({ enabled: false })).enabled).toBe(false)
  })

  it("reads the trigger the same way a CC does", () => {
    // 什么都没写：收到新消息时、他人、不贴表情
    expect(defaultToTrigger(stored())).toMatchObject({ condition: "all", keywords: [], senderScope: undefined, reaction: undefined })
    expect(defaultToTrigger(stored({ when: {} }))).toMatchObject({ condition: "all", keywords: [], senderScope: undefined })
    expect(defaultToTrigger(stored({ when: { trigger_scope: "others", trigger_keywords: ["{me}"] } }))).toMatchObject({ condition: "mention", keywords: [], senderScope: undefined })
    expect(defaultToTrigger(stored({ when: { trigger_scope: "all", trigger_keywords: ["发布", "上线"], reaction_emoji: "赞" } })))
      .toMatchObject({ condition: "keywords", keywords: ["发布", "上线"], senderScope: "all", reaction: "赞" })
    expect(defaultToTrigger(stored({ when: { trigger_scope: "me" } }))).toMatchObject({ condition: "all", senderScope: "me" })
  })

  it("reads trigger_scope none as 暂不触发, which the page shows as 先不交给 Stand", () => {
    expect(defaultToTrigger(stored({ when: { trigger_scope: "none" } })).senderScope).toBe("none")
    // 之前选过的 Stand 还带着
    expect(defaultToTrigger(stored({ stand_id: "review", when: { trigger_scope: "none" } }))).toMatchObject({ standIds: ["review"], senderScope: "none" })
  })

  it("reads the instruction and the boundary, keeping 全部允许 apart from 只整理信息", () => {
    expect(defaultToTrigger(stored())).toMatchObject({ instruction: undefined, allowedActions: undefined, sendPolicy: undefined })
    expect(defaultToTrigger(stored({ prompt: "", boundary: null }))).toMatchObject({ instruction: undefined, allowedActions: undefined, sendPolicy: undefined })
    expect(defaultToTrigger(stored({ prompt: "先结论后理由", boundary: { allowed_actions: [], send_policy: "auto" } })))
      .toMatchObject({ instruction: "先结论后理由", allowedActions: [], sendPolicy: "auto" })
    expect(defaultToTrigger(stored({ boundary: { allowed_actions: ["reply", "react_text", "todo_done"] } })).allowedActions).toEqual(["reply", "react", "todo"])
    expect(defaultToTrigger(stored({ boundary: { allowed_actions: null, send_policy: "" } }))).toMatchObject({ allowedActions: undefined, sendPolicy: undefined })
  })

  it("is only a draft: no id, no takeover flag, no folder, no stored record", () => {
    expect(Object.keys(defaultToTrigger(stored({ stand_id: "review", prompt: "x", when: { trigger_scope: "all" }, boundary: { send_policy: "auto" } }))).sort())
      .toEqual(["allowedActions", "condition", "enabled", "instruction", "keywords", "reaction", "sendPolicy", "senderScope", "standIds"])
  })
})

describe("triggerToDefault", () => {
  const draft = { standIds: [] as string[], enabled: true, condition: "all" as const, keywords: [] as string[] }

  it("writes only the five fields of a default rule", () => {
    const written = triggerToDefault({ ...draft, standIds: ["review"], instruction: " 先整理要点 ", sendPolicy: "auto" })
    expect(written).toEqual({ enabled: true, stand_id: "review", when: { trigger_scope: "others" }, prompt: "先整理要点", boundary: { allowed_actions: null, send_policy: "auto" } })
    // 不带 CC 才有的 id、目录、来源、接管标记、状态
    expect(Object.keys(written).sort()).toEqual(["boundary", "enabled", "prompt", "stand_id", "when"])
  })

  it("writes an empty stand_id for the new conversation's own Stand", () => {
    expect(triggerToDefault(draft).stand_id).toBe("")
    expect(triggerToDefault({ ...draft, standIds: ["root"] }).stand_id).toBe("root")
  })

  it("passes enabled through without touching the rest", () => {
    const rule = stored({ stand_id: "review", prompt: "先结论后理由", when: { trigger_scope: "all", trigger_keywords: ["发布"], trigger_match: match }, boundary: { allowed_actions: ["reply"], send_policy: "auto" } })
    expect(triggerToDefault({ ...defaultToTrigger(rule), enabled: false }, rule)).toEqual({ ...rule, enabled: false })
    expect(triggerToDefault({ ...draft, enabled: false })).toMatchObject({ enabled: false, when: { trigger_scope: "others" }, boundary: null })
  })

  it("writes 有人 @ 我 as the {me} keyword, keywords only for the keyword condition, a reaction only when set", () => {
    expect(triggerToDefault({ ...draft, condition: "mention" }).when).toEqual({ trigger_scope: "others", trigger_keywords: ["{me}"] })
    expect(triggerToDefault({ ...draft, condition: "keywords", keywords: ["发布", "上线"], senderScope: "all", reaction: "赞" }).when)
      .toEqual({ trigger_scope: "all", trigger_keywords: ["发布", "上线"], reaction_emoji: "赞" })
    expect(triggerToDefault({ ...draft, condition: "all", keywords: ["残留"] }).when).toEqual({ trigger_scope: "others" })
  })

  it("writes 先不交给 Stand as trigger_scope none", () => {
    expect(triggerToDefault({ ...draft, senderScope: "none" })).toEqual({ enabled: true, stand_id: "", when: { trigger_scope: "none" }, prompt: undefined, boundary: null })
  })

  it("expands action groups and distinguishes 只整理信息 from 全部允许", () => {
    expect(triggerToDefault({ ...draft, allowedActions: ["reply", "todo"] }).boundary).toEqual({ allowed_actions: ["reply", "todo_create", "todo_update", "todo_done"] })
    expect(triggerToDefault({ ...draft, allowedActions: [] }).boundary).toEqual({ allowed_actions: [] })
    expect(triggerToDefault({ ...draft, allowedActions: undefined }).boundary).toBeNull()
    expect(triggerToDefault({ ...draft, sendPolicy: "always" }).boundary).toEqual({ allowed_actions: null, send_policy: "always" })
  })

  it("drops a blank instruction", () => {
    expect(triggerToDefault({ ...draft, instruction: "   " }).prompt).toBeUndefined()
    expect(triggerToDefault({ ...draft, instruction: "" }).prompt).toBeUndefined()
  })

  it("leaves what the editor did not change exactly as stored", () => {
    const rule = stored({
      stand_id: "review", prompt: "先结论后理由",
      // 没写 trigger_scope，带着界面显示不出的结构化条件
      when: { trigger_keywords: ["发布"], trigger_match: match, reaction_emoji: "赞" },
      // 每组只许一部分：界面上五组全勾，和「全部允许」看起来一样
      boundary: { allowed_actions: ["reply", "react", "todo_create", "recall", "attachment"], send_policy: "auto" },
    })
    const shown = defaultToTrigger(rule)
    // 什么都没改
    expect(triggerToDefault(shown, rule)).toEqual(rule)
    // 只改了要求、交给谁
    expect(triggerToDefault({ ...shown, instruction: "新要求" }, rule)).toEqual({ ...rule, prompt: "新要求" })
    expect(triggerToDefault({ ...shown, standIds: [] }, rule)).toEqual({ ...rule, stand_id: "" })
    // 改了触发条件：结构化条件仍然带上，边界不动
    expect(triggerToDefault({ ...shown, senderScope: "all" }, rule)).toEqual({
      ...rule, when: { trigger_scope: "all", trigger_keywords: ["发布"], trigger_match: match, reaction_emoji: "赞" },
    })
    expect(triggerToDefault({ ...shown, condition: "all", keywords: [], reaction: undefined }, rule).when).toEqual({ trigger_scope: "others", trigger_match: match })
    // 改了动作：按分组展开，触发条件不动
    expect(triggerToDefault({ ...shown, allowedActions: ["reply", "react", "todo", "recall"] }, rule)).toEqual({
      ...rule, boundary: { allowed_actions: ["reply", "react", "react_text", "unreact", "todo_create", "todo_update", "todo_done", "recall"], send_policy: "auto" },
    })
    // 只改了外发：没展开的动作清单照旧
    expect(triggerToDefault({ ...shown, sendPolicy: "always" }, rule).boundary).toEqual({ allowed_actions: rule.boundary?.allowed_actions, send_policy: "always" })
  })

  it("treats five checked groups the same as 全部允许 when comparing with the stored list", () => {
    const rule = stored({ boundary: { allowed_actions: ["reply", "react", "todo_create", "recall", "attachment"] } })
    // 编辑器把五组全勾交回来时写成 undefined，也可能原样带着五个组名
    expect(triggerToDefault({ ...defaultToTrigger(rule), allowedActions: undefined }, rule).boundary).toEqual(rule.boundary)
    expect(triggerToDefault({ ...defaultToTrigger(rule), allowedActions: ["attachment", "recall", "todo", "react", "reply"] }, rule).boundary).toEqual(rule.boundary)
  })

  it.each<[string, CCDefault]>([
    ["own Stand, every message", stored({ when: { trigger_scope: "others" }, boundary: null })],
    ["a Stand, @ me, with a reaction", stored({ stand_id: "review", when: { trigger_scope: "others", trigger_keywords: ["{me}"], reaction_emoji: "random" }, boundary: null })],
    ["disabled", stored({ enabled: false, stand_id: "root", prompt: "先结论后理由", when: { trigger_scope: "me", trigger_keywords: ["发布", "上线"] }, boundary: { allowed_actions: [], send_policy: "always" } })],
    ["not handed to a Stand", stored({ when: { trigger_scope: "none", trigger_keywords: ["{me}"], trigger_match: match }, boundary: { allowed_actions: ["reply", "react"], send_policy: "auto" } })],
    ["a structured condition only", stored({ stand_id: "review", when: { trigger_match: match }, boundary: { allowed_actions: ["todo_update"] } })],
  ])("round-trips an untouched stored rule: %s", (_name, rule) => {
    expect(triggerToDefault(defaultToTrigger(rule), rule)).toEqual(rule)
  })

  it("writes an unset trigger back as empty and an unset boundary as null, which mean the same", () => {
    const bare = stored({ stand_id: "review" })
    expect(triggerToDefault(defaultToTrigger(bare), bare)).toEqual({ enabled: true, stand_id: "review", when: {}, prompt: undefined, boundary: null })
    // 只写了外发的边界：动作补成 null（全部允许），意思不变
    const policyOnly = stored({ boundary: { send_policy: "always" } })
    expect(triggerToDefault(defaultToTrigger(policyOnly), policyOnly).boundary).toEqual({ allowed_actions: null, send_policy: "always" })
  })

  it("goes back to 他人 when a rule stored as 暂不触发 is handed to a Stand again", () => {
    const passive = stored({ when: { trigger_scope: "none", trigger_keywords: ["{me}"], trigger_match: match } })
    expect(triggerToDefault({ ...defaultToTrigger(passive), standIds: ["review"], senderScope: undefined }, passive))
      .toEqual({ enabled: true, stand_id: "review", when: { trigger_scope: "others", trigger_keywords: ["{me}"], trigger_match: match }, prompt: undefined, boundary: null })
  })
})
