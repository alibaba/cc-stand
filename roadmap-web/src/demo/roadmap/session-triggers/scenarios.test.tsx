import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { roadmapScripts } from "../index"
import { resetScriptState, roadmapDb, scriptStandId, seedDb } from "./backend"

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
