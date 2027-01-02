import { describe, expect, it } from "vitest"
import type { CCRule } from "@/api/stands"
import { folderFromName, ruleToTrigger, triggerToRule } from "./cc"
import type { ConversationTrigger } from "./stands"

const conversation = { name: "产品评审", trigger_scope: undefined, trigger_keywords: null, reaction_emoji: undefined }

function rule(patch: Partial<CCRule> = {}): CCRule {
  return { id: "cc_1", stand_id: "review", folder: "产品评审", state: "active", source: { kind: "conversation", ref: "sub-1" }, ...patch }
}

describe("ruleToTrigger", () => {
  it("reads 有人 @ 我 from the {me} keyword and keywords from the rest", () => {
    expect(ruleToTrigger(rule({ when: { trigger_scope: "others", trigger_keywords: ["{me}"] } }))).toMatchObject({ condition: "mention", keywords: [], senderScope: undefined })
    expect(ruleToTrigger(rule({ when: { trigger_scope: "all", trigger_keywords: ["发布", "{me}"] } }))).toMatchObject({ condition: "keywords", keywords: ["发布", "{me}"], senderScope: "all" })
    expect(ruleToTrigger(rule({ when: { trigger_scope: "me", reaction_emoji: "赞" } }))).toMatchObject({ condition: "all", senderScope: "me", reaction: "赞" })
  })

  it("shows the conversation's own trigger when the CC has none", () => {
    const shown = ruleToTrigger(rule(), { name: "群", trigger_scope: "all", trigger_keywords: ["{me}"], reaction_emoji: "微笑" })
    expect(shown).toMatchObject({ condition: "mention", senderScope: "all", reaction: "微笑" })
  })

  it("groups allowed actions and keeps 全部允许 apart from 只整理信息", () => {
    expect(ruleToTrigger(rule()).allowedActions).toBeUndefined()
    expect(ruleToTrigger(rule({ boundary: { allowed_actions: [] } })).allowedActions).toEqual([])
    expect(ruleToTrigger(rule({ boundary: { allowed_actions: ["reply", "react_text", "todo_done"] } })).allowedActions).toEqual(["reply", "react", "todo"])
  })

  it("carries state, takeover, prompt, send policy and folder", () => {
    expect(ruleToTrigger(rule({ state: "paused", takeover: true, prompt: "先整理要点", boundary: { allowed_actions: null, send_policy: "auto" } })))
      .toMatchObject({ id: "cc_1", standIds: ["review"], enabled: false, takeover: true, instruction: "先整理要点", sendPolicy: "auto", folder: "产品评审" })
  })
})

describe("triggerToRule", () => {
  const draft: ConversationTrigger = { id: "cc_new", standIds: ["review"], enabled: true, condition: "mention", keywords: [] }

  it("writes a new CC with explicit trigger, the conversation as source and a folder from its name", () => {
    expect(triggerToRule({ ...draft, takeover: true, instruction: " 先整理要点 " }, "sub-1", conversation)).toEqual({
      id: "cc_new", stand_id: "review", folder: "产品评审", takeover: true, state: "active",
      source: { kind: "conversation", ref: "sub-1" },
      when: { trigger_scope: "others", trigger_keywords: ["{me}"] },
      prompt: "先整理要点", boundary: null,
    })
  })

  it("定时 CC 只写入时间条件，不带上此前填的消息条件", () => {
    const schedule = { once_at: "2030-01-02T18:00:00+08:00" }
    const timer = triggerToRule({ ...draft, schedule, reaction: "赞", smartEnabled: true, instruction: " 提醒我 " }, "sub-1", conversation)
    expect(timer.source).toEqual({ kind: "timer", ref: "sub-1" })
    expect(timer.when).toEqual({ schedule })
    expect(timer.prompt).toBe("提醒我")
    expect(timer.boundary).toBeNull()
  })

  it("定时 CC 改期、暂停不继承群消息触发器，也不放开空动作边界", () => {
    const stored = rule({
      source: { kind: "timer", ref: "sub-1" }, when: { schedule: { cron_expr: "0 18 * * *" } },
      prompt: "汇总", boundary: { allowed_actions: [] }, next_at: "2030-01-02T18:00:00+08:00",
    })
    const shown = ruleToTrigger(stored, { ...conversation, trigger_keywords: ["{me}"], reaction_emoji: "赞" })
    expect(shown).toMatchObject({ schedule: stored.when?.schedule, nextAt: stored.next_at, condition: "all", reaction: undefined })
    const paused = triggerToRule({ ...shown, enabled: false }, "sub-1")
    expect(paused).toMatchObject({ state: "paused", source: stored.source, when: stored.when, boundary: stored.boundary })
    const schedule = { cron_expr: "0 17 * * *" }
    expect(triggerToRule({ ...shown, schedule }, "sub-1").when).toEqual({ schedule })
    expect(ruleToTrigger({ ...paused, disabled_reason: "已暂停" }).disabledReason).toBe("已暂停")
  })

  it("expands action groups and distinguishes 只整理信息 from 全部允许", () => {
    expect(triggerToRule({ ...draft, allowedActions: ["reply", "todo"] }, "sub-1", conversation).boundary)
      .toEqual({ allowed_actions: ["reply", "todo_create", "todo_update", "todo_done"] })
    expect(triggerToRule({ ...draft, allowedActions: [] }, "sub-1", conversation).boundary).toEqual({ allowed_actions: [] })
    expect(triggerToRule({ ...draft, sendPolicy: "always" }, "sub-1", conversation).boundary).toEqual({ allowed_actions: null, send_policy: "always" })
  })

  it("writes keywords only for the keyword condition and a reaction only when set", () => {
    expect(triggerToRule({ ...draft, condition: "keywords", keywords: ["发布", "上线"], senderScope: "all", reaction: "赞" }, "sub-1", conversation).when)
      .toEqual({ trigger_scope: "all", trigger_keywords: ["发布", "上线"], reaction_emoji: "赞" })
    expect(triggerToRule({ ...draft, condition: "all", keywords: ["残留"] }, "sub-1", conversation).when).toEqual({ trigger_scope: "others" })
  })

  it("leaves what the editor did not change exactly as stored", () => {
    const match = { all: [{ field: "sender", contains: "周" }] }
    const stored = rule({
      when: { trigger_keywords: ["发布"], trigger_match: match }, created_by: "stand:review", created_at: 1,
      boundary: { allowed_actions: ["reply", "react"], send_policy: "auto" },
    })
    const shown = ruleToTrigger(stored, conversation)
    // 只改了要求：触发条件（含界面显示不出的结构化条件）和单个动作都原样写回
    expect(triggerToRule({ ...shown, instruction: "新要求" }, "sub-1", conversation)).toEqual({ ...stored, prompt: "新要求" })
    // 改了触发条件：结构化条件仍然带上
    expect(triggerToRule({ ...shown, senderScope: "all" }, "sub-1", conversation).when)
      .toEqual({ trigger_scope: "all", trigger_keywords: ["发布"], trigger_match: match })
    // 改了动作：按分组展开
    expect(triggerToRule({ ...shown, allowedActions: ["reply"] }, "sub-1", conversation).boundary).toEqual({ allowed_actions: ["reply"], send_policy: "auto" })
  })

  it("does not widen a stored action list that touches every group", () => {
    // 每组只许一部分：界面上五组全勾，和「全部允许」看起来一样
    const stored = rule({ boundary: { allowed_actions: ["reply", "react", "todo_create", "recall", "attachment"] } })
    const shown = ruleToTrigger(stored, conversation)
    expect(triggerToRule({ ...shown, allowedActions: undefined, instruction: "新要求" }, "sub-1", conversation).boundary).toEqual(stored.boundary)
    expect(triggerToRule({ ...shown, allowedActions: ["reply", "react", "todo", "recall"] }, "sub-1", conversation).boundary)
      .toEqual({ allowed_actions: ["reply", "react", "react_text", "unreact", "todo_create", "todo_update", "todo_done", "recall"] })
  })

  it("keeps following the conversation's trigger until the trigger is edited", () => {
    const group = { name: "群", trigger_scope: "all" as const, trigger_keywords: ["{me}"], reaction_emoji: undefined }
    const shown = ruleToTrigger(rule(), group)
    expect(triggerToRule({ ...shown, enabled: false }, "sub-1", group)).toMatchObject({ state: "paused", when: {} })
    expect(triggerToRule({ ...shown, condition: "all" }, "sub-1", group).when).toEqual({ trigger_scope: "all" })
  })
})

describe("folderFromName", () => {
  it("turns a conversation name into a usable folder name", () => {
    expect(folderFromName("产品 评审/登录页")).toBe("产品-评审-登录页")
    expect(folderFromName("..")).toBe("对话")
    expect(folderFromName("")).toBe("对话")
  })
})

it("仅启用语义匹配与规则优先的 CC 都能回读，取消语义匹配不保留描述", () => {
  const semantic_trigger = { description: "有人请我确认时间" }
  const trigger_match = { all: [] }
  const raw = rule({ when: { trigger_scope: "others", semantic_trigger, trigger_match } })
  const draft = ruleToTrigger(raw)
  expect(draft).toMatchObject({ ruleEnabled: false, smartEnabled: true, description: semantic_trigger.description })
  expect(triggerToRule(draft, "sub-1").when).toEqual(raw.when)
  const both = triggerToRule({ ...draft, ruleEnabled: true, condition: "keywords", keywords: ["改期"] }, "sub-1")
  expect(both.when).toEqual({ ...raw.when, trigger_keywords: ["改期"] })
  expect(triggerToRule({ ...ruleToTrigger(both), smartEnabled: false }, "sub-1").when).toEqual({
    trigger_scope: "others", trigger_keywords: ["改期"], trigger_match,
  })
})
