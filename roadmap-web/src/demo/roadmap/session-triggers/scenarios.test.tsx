import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { getDemoState } from "../../store"
import { roadmapScripts } from "../index"
import { resetScriptState, roadmapDb, scriptQuietRuleId, scriptStandId, seedDb } from "./backend"
import { allHandsId, operationsId } from "./scenarios"
import { setScriptUi } from "./stands"

// 剧本从头播到尾：按播放器的走法放每一步，看文字和页面。网址要在应用模块载入前就是演示模式
vi.hoisted(() => window.history.replaceState(null, "", "/help/demo?player=tune&tab=roadmap"))

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
  vi.stubGlobal("IntersectionObserver", class {
    observe() {}
    disconnect() {}
  })
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} }))
  vi.spyOn(window, "scrollTo").mockImplementation(() => {})
  roadmapDb.setState(seedDb())
})
afterEach(() => {
  cleanup()
  resetScriptState()
  setScriptUi({})
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

async function playScript(id: string) {
  const [{ App }, { demoPlayer }] = await Promise.all([import("@/app"), import("../../controller")])
  const script = roadmapScripts.find(item => item.id === id)!
  window.history.replaceState(null, "", `/help/demo?player=${id}&tab=roadmap`)
  act(() => demoPlayer.selectScript(roadmapScripts, id, 0))
  render(<App />)
  return { script, step: (index: number) => {
    act(() => demoPlayer.goTo(index))
    return script.steps[index]
  } }
}

const region = async (name: string | RegExp) => within(await screen.findByRole("region", { name }))
const words = (step: { title: string; caption: string; plot: string; operation: string }) => [step.title, step.caption, step.plot, step.operation].join("\n")

it("plays 认识和调教一个 Stand to the end, each step landing on the page it talks about", async () => {
  const { script, step } = await playScript("tune")
  expect(script.steps.map(({ title }) => title)).toEqual(["Stand 一览", "评审 Stand 的概览", "动态", "知识与技能", "配置"])

  step(0)
  const list = await region("Stand 活动列表")
  expect(list.getByRole("link", { name: /全局 Stand/ })).toBeInTheDocument()
  expect(list.getByRole("link", { name: /评审 Stand/ })).toHaveTextContent(/运行 \d/)

  step(1)
  await screen.findByRole("article", { name: "评审 Stand" })
  const following = await region(/CC 给它的事/)
  await waitFor(() => expect(following.getAllByRole("link").map(link => link.textContent)).toEqual([
    expect.stringContaining("日历"), expect.stringContaining("有人 @ 我时"),
  ]))

  step(2)
  await waitFor(() => expect(screen.getByRole("link", { name: "动态", current: "page" })).toBeInTheDocument())
  expect(await screen.findByText(/产品共创群/, { selector: "summary *" })).toBeInTheDocument()

  // 固定文件按正式产品说：工作指南、长期记忆、关于你；职责在工作指南第一行。原型这一页还是旧的分法，这里只核对两边都有的
  const knowledge = step(3)
  expect(knowledge.caption).toContain("工作指南（AGENTS.md，第一行是职责）、长期记忆（MEMORY.md）、关于你（USER.md，所有 Stand 共用）")
  const files = within(await screen.findByRole("navigation", { name: "Stand 知识目录" }))
  for (const name of ["工作指南 AGENTS.md", "关于你 USER.md"]) expect(files.getByRole("button", { name })).toBeInTheDocument()

  const settings = step(4)
  const form = within(await screen.findByRole("form", { name: "Stand 设置" }))
  for (const name of ["Proxy Agent", "Execution Agent"]) expect(form.getByLabelText(name)).toBeInTheDocument()
  // 正式产品还不能按 Stand 设署名，剧本不提
  expect(words(settings)).not.toContain("署名")

  expect(script.steps.map(words).join("\n")).not.toMatch(/SOUL|身份/)
})

it("plays 新建一个 Stand to the end: the duty goes into 工作指南, no CC at first, then the group's 周报 CC", async () => {
  const { script, step } = await playScript("new-stand")
  expect(script.steps.map(({ title }) => title)).toEqual(["Stand 列表", "新建", "创建好了", "CC 给它"])

  step(0)
  const stands = within(await screen.findByRole("navigation", { name: "Stand 列表" }))
  expect(stands.getByRole("button", { name: "新建 Stand" })).toBeInTheDocument()
  expect(stands.queryByRole("link", { name: "周报 Stand" })).not.toBeInTheDocument()

  const create = step(1)
  const dialog = within(await screen.findByRole("dialog", { name: "新建 Stand" }))
  expect(dialog.getByRole("textbox", { name: "名称" })).toHaveValue("周报 Stand")
  expect(dialog.getByRole("textbox", { name: "职责" })).toHaveValue("汇总群里的周报，整理成一页。")
  expect(create.plot).toBe("职责写进工作指南（AGENTS.md）第一行，名称是它的标题。")

  const created = step(2)
  const page = within(await screen.findByRole("article", { name: "周报 Stand" }))
  expect(page.getByText("汇总群里的周报，整理成一页。")).toBeInTheDocument()
  const empty = "还没有 CC 给它，它暂时不会处理消息。"
  expect(created.caption).toContain(empty)
  expect(page.getByText(new RegExp(`^${empty}`))).toBeInTheDocument()

  step(3)
  await waitFor(() => expect(window.location.hash).toBe("#/subscriptions/sub-product?side=cc&rule=weekly"))
  expect(roadmapDb.getState().conversationTriggers["sub-product"][0]).toMatchObject({ standIds: [scriptStandId], keywords: ["周报"], enabled: true })
  expect(await screen.findByRole("textbox", { name: "关键词" })).toHaveValue("周报")
  await waitFor(() => expect(screen.getByRole("radio", { name: "周报 Stand" })).toBeChecked())

  expect(script.steps.map(words).join("\n")).not.toMatch(/SOUL|身份/)
})

const quietReason = "对话规则「大群只整理」不让这个对话外发"
const rowsOf = (group: HTMLElement) => within(group).getAllByRole("listitem").map(item => item.textContent)

it("plays 管住不该替你说话的群 to the end: rule, preview, organise only, then stop the processes", async () => {
  const user = userEvent.setup()
  const { script, step } = await playScript("quiet-groups")
  expect(script.steps.map(({ title }) => title)).toEqual(["建一条规则", "看会管住哪些群", "大群里只整理", "结束后台进程"])

  // 建一条规则：200 人以上的群，不外发；还没看预览，不能保存
  step(0)
  const editor = await region("新建规则")
  expect(editor.getByRole("textbox", { name: "名称" })).toHaveValue("大群只整理")
  expect(editor.getByRole("radio", { name: "群聊" })).toBeChecked()
  expect(editor.getByRole("spinbutton", { name: "人数至少" })).toHaveValue(200)
  expect(editor.getByRole("checkbox", { name: /^不外发/ })).toBeChecked()
  expect(editor.getByRole("checkbox", { name: /^不常驻/ })).not.toBeChecked()
  expect(editor.getByRole("button", { name: "保存" })).toBeDisabled()
  expect(roadmapDb.getState().conversationRules).toEqual([])

  // 预览：命中的和人数未知的分开；还没保存，对话上没有标记
  step(1)
  const preview = await region("预览")
  expect(preview.getByRole("heading", { name: "现在会管住 2 个对话" })).toBeInTheDocument()
  expect(rowsOf(preview.getByRole("group", { name: "命中的对话" }))).toEqual([
    expect.stringMatching(/^全员通知群群聊，200 人以上/), expect.stringMatching(/^产品运营大群群聊，200 人以上/),
  ])
  expect(preview.getByRole("heading", { name: "判不了的 1 个，先按不外发处理" })).toBeInTheDocument()
  expect(rowsOf(preview.getByRole("group", { name: "判不了的对话" }))).toEqual([expect.stringMatching(/^供应商沟通群人数未知/)])
  expect(screen.getByRole("button", { name: "保存" })).toBeEnabled()
  expect(screen.queryByText("不外发", { selector: "button[data-subscription-id] *" })).not.toBeInTheDocument()

  // 大群里只整理：旧草稿发不出去，写明是哪条规则；新消息照常处理，没有草稿
  step(2)
  const timeline = within(await screen.findByRole("list", { name: "对话时间线" }))
  const draft = within(await timeline.findByRole("article", { name: "Agent 处理气泡" }))
  expect(await draft.findByText(new RegExp(`^${quietReason}`))).toBeInTheDocument()
  expect(draft.getByRole("button", { name: "发送" })).toBeDisabled()
  expect(draft.getByRole("button", { name: "忽略" })).toBeEnabled()
  expect(draft.queryByTitle("点击修改")).not.toBeInTheDocument()
  expect(timeline.getByText("@林岚 评审纪要也发一份？")).toBeInTheDocument()
  await user.click(timeline.getByRole("button", { name: "无需回复" }))
  expect(timeline.getByText(`${quietReason}，已整理这条消息的要点。`)).toBeInTheDocument()
  expect(screen.getByRole("note", { name: "对话规则" })).toHaveTextContent("对话规则「大群只整理」：不外发，Stand 照常整理，你自己写的照发。")
  const row = (name: string) => screen.getByRole("button", { name: new RegExp(`^${name}`) })
  expect(row("全员通知群")).toHaveTextContent("不外发")
  expect(row("供应商沟通群")).toHaveTextContent("不外发人数未知")
  for (const name of ["设计走查小组", "产品共创群"]) expect(row(name)).not.toHaveTextContent("不外发")
  // 自己写一条：光标到输入框，直发出去；那份草稿还在
  await user.click(draft.getByRole("button", { name: "自己写一条" }))
  const composer = screen.getByRole("textbox", { name: "交给 Stand 或直发" })
  expect(composer).toHaveFocus()
  await user.type(composer, "结论会后统一发。")
  await user.click(screen.getByRole("button", { name: "直发对方" }))
  await waitFor(() => expect(getDemoState().messages[allHandsId].messages.at(-1)).toMatchObject({ content: "结论会后统一发。", is_self: true }), { timeout: 3000 })
  expect(getDemoState().inbox.filter(item => item.subscription_id === allHandsId).map(({ status }) => status)).toEqual(["draft", "ignored"])

  // 多选两个大群，结束后台进程：正在处理的不打断，上下文标识不变
  step(3)
  const bar = await region("批量操作")
  const checked = () => screen.getAllByRole("checkbox", { checked: true }).map(item => item.textContent).sort()
  await waitFor(() => expect(checked()).toEqual([expect.stringMatching(/^产品运营大群/), expect.stringMatching(/^全员通知群/)]))
  const sessions = () => getDemoState().subscriptions.filter(({ id }) => [allHandsId, operationsId].includes(id)).map(({ session_id }) => session_id)
  const before = sessions()
  await user.click(bar.getByRole("button", { name: "结束后台进程" }))
  await waitFor(() => expect(bar.getByRole("status")).toHaveTextContent("已结束 1 个后台进程；1 个正在处理，没有打断，稍后再试。上下文都留着。"))
  expect(sessions()).toEqual(before)
  expect(getDemoState().inbox.find(item => item.subscription_id === operationsId)?.status).toBe("processing")

  expect(script.steps.map(words).join("\n")).not.toMatch(/会话|订阅|session|执行目标|代码目录/i)
})

it("takes its own rule away when another script starts, and leaves the rules you made", async () => {
  const mine = { id: "mine", name: "周报群不常驻", enabled: true, when: { any: [{ title_contains: ["周报"] }] }, effects: { one_shot: true } }
  roadmapDb.setState({ conversationRules: [mine] })
  const { step } = await playScript("quiet-groups")
  const ids = () => roadmapDb.getState().conversationRules.map(({ id }) => id)
  step(2)
  expect(ids()).toEqual([scriptQuietRuleId, "mine"])
  // 往回退：规则还没保存
  step(1)
  expect(ids()).toEqual(["mine"])
  step(3)
  act(() => roadmapScripts.find(({ id }) => id === "delegate")!.apply(3))
  expect(ids()).toEqual(["mine"])
  expect(getDemoState().inbox.filter(({ status }) => status === "draft").length).toBeGreaterThan(0)
})
