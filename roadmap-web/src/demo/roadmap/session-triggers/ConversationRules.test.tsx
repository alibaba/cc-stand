import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { demoPlayer } from "../../controller"
import { getDemoState } from "../../store"
import { roadmapScripts } from "../index"
import { resetScriptState, roadmapDb, seedDb } from "./backend"
import { allHandsId } from "./scenarios"
import { setScriptUi } from "./stands"

// 对话规则的界面：在剧本「管住不该替你说话的群」的数据上自己动手操作。网址要在模块载入前就是路线图模式
vi.hoisted(() => window.history.replaceState(null, "", "/help/demo?player=quiet-groups&tab=roadmap"))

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
  // 新版浏览器的 scrollIntoView 返回 Promise；jsdom 没有这个方法
  Element.prototype.scrollIntoView = (() => Promise.resolve()) as unknown as Element["scrollIntoView"]
  roadmapDb.setState(seedDb())
})
afterEach(() => {
  cleanup()
  resetScriptState()
  setScriptUi({})
  delete (Element.prototype as Partial<Element>).scrollIntoView
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

async function openAt(step: number, hash?: string) {
  const { App } = await import("@/app")
  act(() => demoPlayer.selectScript(roadmapScripts, "quiet-groups", step))
  if (hash) act(() => { window.location.hash = hash })
  render(<App />)
  return userEvent.setup()
}
const region = async (name: string) => within(await screen.findByRole("region", { name }))
const rules = () => roadmapDb.getState().conversationRules
const draft = () => getDemoState().inbox.find(item => item.subscription_id === allHandsId)!

it("saves only what was previewed, and an exception takes a conversation out of the rule", async () => {
  const user = await openAt(0)
  const editor = await region("新建规则")
  const save = editor.getByRole("button", { name: "保存" })
  await user.click(editor.getByRole("button", { name: "预览" }))
  await waitFor(() => expect(save).toBeEnabled())

  // 改了条件要重新看；只改名字不用
  const atLeast = editor.getByRole("spinbutton", { name: "人数至少" })
  await user.clear(atLeast)
  await user.type(atLeast, "300")
  expect(save).toBeDisabled()
  expect(editor.queryByRole("region", { name: "预览" })).not.toBeInTheDocument()
  await user.click(editor.getByRole("button", { name: "预览" }))
  expect(await editor.findByRole("heading", { name: "现在会管住 1 个对话" })).toBeInTheDocument()
  await user.type(editor.getByRole("textbox", { name: "名称" }), "，不外发")
  await waitFor(() => expect(save).toBeEnabled())

  // 人数未知的那个确实不想管：设为例外
  await user.click(editor.getByRole("button", { name: "设为例外：供应商沟通群" }))
  expect(await editor.findByRole("heading", { name: "判不了的都是例外" })).toBeInTheDocument()
  expect(within(editor.getByRole("group", { name: "例外" })).getByRole("button", { name: "取消例外：供应商沟通群" })).toBeInTheDocument()
  await waitFor(() => expect(save).toBeEnabled())
  await user.click(save)

  const card = within(await screen.findByRole("article", { name: "大群只整理，不外发" }))
  expect(rules()).toEqual([expect.objectContaining({
    name: "大群只整理，不外发", when: { any: [{ kinds: ["group"], member_count_gte: 300 }] }, effects: { no_outbound: true }, except_conversation_ids: ["sub-suppliers"],
  })])
  expect(await card.findByText("管住 1 个对话")).toBeInTheDocument()
  expect(card.getByText("群聊，300 人以上 · 不外发")).toBeInTheDocument()
  await waitFor(() => expect(screen.getByRole("button", { name: /^全员通知群/ })).toHaveTextContent("不外发"))
  expect(screen.getByRole("button", { name: /^供应商沟通群/ })).not.toHaveTextContent("不外发")

  // 删掉之后不留痕迹
  await user.click(card.getByRole("button", { name: /^编辑规则/ }))
  await user.click((await region("编辑规则")).getByRole("button", { name: "删除" }))
  await waitFor(() => expect(rules()).toEqual([]))
  await waitFor(() => expect(screen.getByRole("button", { name: /^全员通知群/ })).not.toHaveTextContent("不外发"))
})

it("edits groups of conditions and says what is wrong before saving", async () => {
  const user = await openAt(0)
  const editor = await region("新建规则")
  await user.click(editor.getByRole("button", { name: "再加一组条件" }))
  const second = within(editor.getByRole("group", { name: "第 2 组条件" }))
  await user.click(second.getByRole("radio", { name: "私聊" }))
  // 人数只对群有意义
  expect(second.queryByRole("spinbutton")).not.toBeInTheDocument()
  await user.type(second.getByRole("textbox", { name: "名字含" }), "通知，提醒")
  expect(editor.getByText(/会连 Stand 主动联系还没建立对话的人也拦下/)).toBeInTheDocument()

  // 去掉第 1 组，剩下的那组内容不串
  await user.click(within(editor.getByRole("group", { name: "第 1 组条件" })).getByRole("button", { name: "去掉这组条件" }))
  const left = within(editor.getByRole("group", { name: "第 1 组条件" }))
  expect(left.getByRole("textbox", { name: "名字含" })).toHaveValue("通知，提醒")
  expect(left.getByRole("radio", { name: "私聊" })).toBeChecked()

  await user.click(editor.getByRole("checkbox", { name: /^不外发/ }))
  await user.click(editor.getByRole("button", { name: "预览" }))
  expect(await editor.findByRole("alert")).toHaveTextContent("要选建不建立，或者加一项约束")
  expect(editor.getByRole("button", { name: "保存" })).toBeDisabled()
  await user.click(editor.getByRole("checkbox", { name: /^不常驻/ }))
  await user.click(editor.getByRole("button", { name: "预览" }))
  expect(await editor.findByRole("heading", { name: "现在会管住 0 个对话" })).toBeInTheDocument()

  // 规则里没有执行目标和代码目录可填
  const labels = [...document.querySelectorAll("section[aria-label='新建规则'] label, section[aria-label='新建规则'] legend")].map(item => item.textContent).join("\n")
  expect(labels).not.toMatch(/目录|执行/)
})

it("refuses the blocked draft from 动态 too, and turning the rule off lets you approve it but sends nothing by itself", async () => {
  const user = await openAt(2, "#/")
  const pending = await region("待你处理")
  const card = within(pending.getByText("全员通知群", { exact: false }).closest("li")!)
  expect(await card.findByText(/^对话规则「大群只整理」不让这个对话外发/)).toBeInTheDocument()
  expect(card.getByRole("button", { name: "发送" })).toBeDisabled()
  expect(card.getByRole("button", { name: "忽略" })).toBeEnabled()

  await user.click(screen.getByRole("link", { name: "默认规则和对话规则" }))
  await user.click(await screen.findByRole("switch", { name: "启用规则「大群只整理」" }))
  await waitFor(() => expect(screen.getByRole("article", { name: "大群只整理" })).toHaveTextContent("已停用"))
  await waitFor(() => expect(screen.getByRole("button", { name: /^全员通知群/ })).not.toHaveTextContent("不外发"))
  expect(draft().status).toBe("draft")

  await user.click(screen.getByRole("button", { name: /^全员通知群/ }))
  const bubble = within(await screen.findByRole("article", { name: "Agent 处理气泡" }))
  await waitFor(() => expect(bubble.getByRole("button", { name: "发送" })).toBeEnabled())
  expect(screen.queryByRole("note", { name: "对话规则" })).not.toBeInTheDocument()
  await user.click(bubble.getByRole("button", { name: "发送" }))
  await waitFor(() => expect(draft().status).toBe("sent"))
})

it("ignores a blocked draft from its bubble", async () => {
  const user = await openAt(2)
  const bubble = within(await screen.findByRole("article", { name: "Agent 处理气泡" }))
  await user.click(await bubble.findByRole("button", { name: "忽略" }))
  await waitFor(() => expect(draft().status).toBe("ignored"))
  expect(draft().sent_at).toBeUndefined()
})

it("selects conversations in the list without opening them, and only counts the ones you can see", async () => {
  const user = await openAt(2)
  await screen.findByRole("button", { name: /^全员通知群/ })
  const hash = window.location.hash
  await user.click(screen.getByRole("button", { name: "多选对话" }))
  const bar = await region("批量操作")
  expect(bar.getByRole("button", { name: "结束后台进程" })).toBeDisabled()
  await user.click(screen.getByRole("checkbox", { name: /^设计走查小组/ }))
  expect(window.location.hash).toBe(hash)
  expect(bar.getByText("已选 1 个对话")).toBeInTheDocument()
  // 从来没处理过消息的，本来就没有进程
  await user.click(bar.getByRole("button", { name: "结束后台进程" }))
  await waitFor(() => expect(bar.getByRole("status")).toHaveTextContent("1 个本来就没有后台进程"))

  await user.click(bar.getByRole("button", { name: "全选" }))
  expect(screen.getAllByRole("checkbox", { checked: true })).toHaveLength(screen.getAllByRole("checkbox").length)
  // 换了选中的对话，上一次的结果不再显示
  expect(bar.getByRole("status")).toHaveTextContent("只结束进程，上下文留着")
  await user.type(screen.getByRole("textbox", { name: "搜索对话" }), "大群")
  await waitFor(() => expect(bar.getByText("已选 1 个对话")).toBeInTheDocument())
  // 操作条里只有结束后台进程，没有执行目标和代码目录
  expect(bar.getAllByRole("button").map(button => button.textContent)).toEqual(["全选", "完成", "结束后台进程"])
  await user.click(bar.getByRole("button", { name: "完成" }))
  expect(screen.queryByRole("checkbox")).not.toBeInTheDocument()
})
