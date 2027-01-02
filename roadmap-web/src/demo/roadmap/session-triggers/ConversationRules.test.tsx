import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { useAppStore } from "@/stores/app-store"
import { demoPlayer } from "../../controller"
import { getDemoState } from "../../store"
import { roadmapScripts } from "../index"
import { resetScriptState, roadmapDb, saveTakeover, seedDb } from "./backend"
import { allHandsId, paymentGroupIds } from "./scenarios"
import { setScriptUi, useRoadmapDebug } from "./stands"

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
  useAppStore.getState().setSubscriptionQuery("")
  delete (Element.prototype as Partial<Element>).scrollIntoView
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

async function openAt(step: number, hash?: string, script = "quiet-groups") {
  const { App } = await import("@/app")
  act(() => demoPlayer.selectScript(roadmapScripts, script, step))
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
  expect(bar.getByText("已选 1 个")).toBeInTheDocument()
  // 从来没处理过消息的，本来就没有进程
  await user.click(bar.getByRole("button", { name: "结束后台进程" }))
  await waitFor(() => expect(bar.getByRole("status")).toHaveTextContent("1 个本来就没有后台进程"))

  await user.click(bar.getByRole("button", { name: "全选" }))
  expect(screen.getAllByRole("checkbox", { checked: true })).toHaveLength(screen.getAllByRole("checkbox").length)
  // 换了选中的对话，上一次的结果不再显示
  expect(bar.getByRole("status")).toHaveTextContent("只结束进程，上下文留着")
  await user.type(screen.getByRole("textbox", { name: "搜索对话" }), "大群")
  await waitFor(() => expect(bar.getByText("已选 1 个")).toBeInTheDocument())
  // 四种修改和结束后台进程；没有执行目标和代码目录
  expect(bar.getAllByRole("button").map(button => button.textContent)).toEqual(["按条件选", "全选", "完成", "先不处理", "开始处理", "暂停", "启用", "结束后台进程"])
  await user.click(bar.getByRole("button", { name: "完成" }))
  expect(screen.queryByRole("checkbox")).not.toBeInTheDocument()
})

it("does not reopen what the step opened once you have dealt with it, even after the page comes back", async () => {
  const user = await openAt(0)
  const editor = await region("新建规则")
  const atLeast = editor.getByRole("spinbutton", { name: "人数至少" })
  await user.clear(atLeast)
  await user.type(atLeast, "300")
  await user.click(editor.getByRole("button", { name: "预览" }))
  await waitFor(() => expect(editor.getByRole("button", { name: "保存" })).toBeEnabled())
  await user.click(editor.getByRole("button", { name: "保存" }))
  await screen.findByRole("article", { name: "大群只整理" })
  act(() => { window.location.hash = `#/subscriptions/${allHandsId}` })
  await waitFor(() => expect(screen.queryByRole("article", { name: "大群只整理" })).not.toBeInTheDocument())
  act(() => { window.location.hash = "#/conversation-defaults" })
  await screen.findByRole("article", { name: "大群只整理" })
  expect(screen.queryByRole("region", { name: "编辑规则" })).not.toBeInTheDocument()
  expect(rules()[0].when.any[0].member_count_gte).toBe(300)
})

const newGroups = (step: number, hash?: string) => openAt(step, hash, "new-groups")
const names = (list: HTMLElement) => within(list).getAllByRole("listitem").map(item => item.textContent)

it("writes how a new conversation is set up, keeps the template while you change your mind, and warns what it cannot promise", async () => {
  const user = await newGroups(0)
  const editor = await region("新建规则")
  const template = () => within(editor.getByRole("group", { name: "建出来的样子" }))
  // 先不处理：不问谁发的
  expect(template().getByRole("radio", { name: "有人 @ 我时" })).toBeChecked()
  expect(template().queryByRole("radiogroup", { name: "谁发的" })).not.toBeInTheDocument()
  expect(template().getByText(/委托执行一律先关着/)).toBeInTheDocument()

  // 换成不建立再换回来，写好的还在
  await user.click(editor.getByRole("radio", { name: "不建立" }))
  expect(editor.queryByRole("group", { name: "建出来的样子" })).not.toBeInTheDocument()
  await user.click(editor.getByRole("radio", { name: "建立并处理" }))
  await waitFor(() => expect(template().getByRole("radio", { name: "研发 Stand" })).toBeChecked())
  expect(within(template().getByRole("radiogroup", { name: "谁发的" })).getByRole("radio", { name: "他人" })).toBeChecked()

  // 按关键词触发要写关键词，后端说哪里不对
  await user.click(template().getByRole("radio", { name: "包含关键词时" }))
  await user.click(editor.getByRole("button", { name: "预览" }))
  expect(await editor.findByRole("alert")).toHaveTextContent("按关键词触发的，要写关键词")
  await user.type(template().getByRole("textbox", { name: "关键词" }), "对账，排期")
  await user.type(template().getByRole("textbox", { name: "要求" }), "先看账单")

  // 直接发出要提醒；一个动作都不允许时，说明它管不长久，可以顺手加上不外发
  expect(template().queryByText(/不等你看/)).not.toBeInTheDocument()
  await user.click(template().getByRole("radio", { name: "一概放行" }))
  expect(template().getByText(/新对话一建好就可能直接发出回复/)).toBeInTheDocument()
  for (const action of ["回复", "@ 成员", "主动发消息", "贴表情", "创建待办"]) await user.click(template().getByRole("checkbox", { name: action }))
  await user.click(template().getByRole("button", { name: "同时加上不外发" }))
  expect(editor.getByRole("checkbox", { name: /^不外发/ })).toBeChecked()
  expect(template().queryByRole("button", { name: "同时加上不外发" })).not.toBeInTheDocument()

  // 又管新对话又有约束：预览两样都写
  await user.click(editor.getByRole("button", { name: "预览" }))
  expect(await editor.findByRole("heading", { name: "以后符合条件的新对话：建立并处理" })).toBeInTheDocument()
  expect(editor.getByRole("heading", { name: /^现在会管住 \d+ 个对话$/ })).toBeInTheDocument()
  await user.click(editor.getByRole("button", { name: "保存" }))
  await waitFor(() => expect(rules()).toHaveLength(1))
  expect(rules()[0]).toMatchObject({
    admission: { action: "create", template: { standId: "script-dev", condition: "keywords", keywords: ["对账", "排期"], instruction: "先看账单", allowedActions: [], sendPolicy: "always" } },
    effects: { no_outbound: true },
  })
  expect(JSON.stringify(rules())).not.toContain("none")

  // 规则里没有执行目标和代码目录可填
  await user.click(await screen.findByRole("button", { name: /^编辑规则/ }))
  const form = await screen.findByRole("region", { name: "编辑规则" })
  expect([...form.querySelectorAll("label, legend, input, textarea")].map(item => `${item.textContent}${item.getAttribute("aria-label") ?? ""}${item.getAttribute("placeholder") ?? ""}`).join("\n")).not.toMatch(/目录|执行目标/)
})

it("says when a rule cannot take effect because the default rule is off", async () => {
  const user = await newGroups(0)
  getDemoState().config.runtime.default_subscriptions!.group_mentions.enabled = false
  const editor = await region("新建规则")
  await user.click(editor.getByRole("button", { name: "预览" }))
  expect(await editor.findByText("默认规则关着，这条规则现在不会生效。")).toBeInTheDocument()
  await user.click(editor.getByRole("button", { name: "保存" }))
  const card = within(await screen.findByRole("article", { name: "支付群先不处理" }))
  expect(await card.findByText("默认规则关着，这条规则现在不会生效。")).toBeInTheDocument()

  // 不限类型的规则：只有群那一半不生效
  await user.click(card.getByRole("button", { name: /^编辑规则/ }))
  const again = await region("编辑规则")
  await user.click(again.getByRole("radio", { name: "不限" }))
  expect(again.getByText(/没选时：私聊收到新消息就触发，群聊有人 @ 我时触发/)).toBeInTheDocument()
  await user.click(again.getByRole("button", { name: "预览" }))
  expect(await again.findByText("新群聊的默认规则关着，这条规则现在对新群聊不会生效。")).toBeInTheDocument()
})

it("puts rules in order, because the first one that fits decides whether a new conversation is created", async () => {
  const user = await newGroups(3)
  const order = () => rules().map(({ name }) => name)
  expect(order()).toEqual(["支付群先不处理", "大群不建立"])
  expect(await screen.findByRole("button", { name: "上移规则「支付群先不处理」" })).toBeDisabled()
  expect(screen.getByRole("button", { name: "下移规则「大群不建立」" })).toBeDisabled()
  await user.click(screen.getByRole("button", { name: "上移规则「大群不建立」" }))
  await waitFor(() => expect(order()).toEqual(["大群不建立", "支付群先不处理"]))
  await waitFor(() => expect(screen.getAllByRole("article").map(card => card.getAttribute("aria-label"))).toEqual(["大群不建立", "支付群先不处理"]))
  expect(screen.getByText("其余的新对话：按上面的默认规则。")).toBeInTheDocument()
})

it("creates a conversation the rules left out when you ask for it, and mentions the rest once in 动态", async () => {
  const user = await newGroups(3, "#/")
  await user.click(await screen.findByRole("link", { name: "有 2 个新对话没有自动建立 ›" }))
  const list = await region("未自动建立的对话")
  await user.click(await list.findByRole("button", { name: "建立对话：全员通知群" }))
  await waitFor(() => expect(list.queryByRole("group", { name: /^规则写明不建立的/ })).not.toBeInTheDocument())
  expect(list.getByRole("group", { name: /^判不了的 1 个/ })).toBeInTheDocument()
  const row = await screen.findByRole("button", { name: /^全员通知群/ })
  const created = getDemoState().subscriptions.find(({ name }) => name === "全员通知群")!
  // 手动建立的照默认规则，委托执行不变，不算按规则建立
  expect(created.execution_policy).toBe("auto")
  await user.click(row)
  await user.click(await screen.findByRole("button", { name: /^CC，/ }))
  const panel = within(await screen.findByRole("dialog", { name: "对话侧栏" }))
  expect(await panel.findByRole("switch", { name: "委托执行" })).toBeChecked()
  expect(panel.queryByText(/按规则「/)).not.toBeInTheDocument()
})

it("leaves the batch preview closed after you cancel it, and the selection empty after you finish", async () => {
  const user = await newGroups(5)
  await user.click(within(await screen.findByRole("dialog", { name: "开始处理" })).getByRole("button", { name: "取消" }))
  await user.click(screen.getByRole("button", { name: "完成" }))
  await user.click(screen.getByRole("button", { name: "多选对话" }))
  expect(screen.queryByRole("checkbox", { checked: true })).not.toBeInTheDocument()
  await user.click(screen.getByRole("checkbox", { name: /^支付对账群/ }))
  expect(screen.getByText("已选 1 个")).toBeInTheDocument()
  expect(screen.queryByRole("dialog", { name: "开始处理" })).not.toBeInTheDocument()

  // 换一页再回来：侧栏重新挂载，剧本的多选不再打开
  act(() => { window.location.hash = "#/conversation-defaults" })
  await screen.findByRole("heading", { name: "对话规则" })
  expect(screen.queryByRole("checkbox", { name: /^支付对账群/ })).not.toBeInTheDocument()
})

it("lets you open delegated execution on one conversation only", async () => {
  const user = await newGroups(1)
  const policy = () => getDemoState().subscriptions.find(({ id }) => id === paymentGroupIds[0])!.execution_policy
  const others = () => getDemoState().subscriptions.filter(({ id }) => id !== paymentGroupIds[0]).map(({ id, execution_policy }) => [id, execution_policy])
  const before = others()
  const toggle = await screen.findByRole("switch", { name: "委托执行" })
  expect(toggle).not.toBeChecked()
  await user.click(toggle)
  await waitFor(() => expect(policy()).toBe("auto"))
  expect(await screen.findByText("按规则「支付群先不处理」建立，你已打开")).toBeInTheDocument()
  expect(others()).toEqual(before)
  // 只开了这一项：还是先不处理
  expect(roadmapDb.getState().defaultDelegations[paymentGroupIds[0]].senderScope).toBe("none")
  await user.click(screen.getByRole("switch", { name: "委托执行" }))
  await waitFor(() => expect(policy()).toBe("disabled"))
})

it("picks only among the conversations you can see, and skips one that was changed after the preview", async () => {
  const user = await newGroups(4, `#/subscriptions/${paymentGroupIds[0]}`)
  await screen.findByRole("heading", { name: "符合的 2 个" })
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "取消" }))
  await user.type(screen.getByRole("textbox", { name: "搜索对话" }), "网关")
  await user.click(screen.getByRole("button", { name: "按条件选" }))
  await screen.findByRole("heading", { name: "符合的 1 个" })
  // 条件写错时说明哪里不对，不能选
  const picker = within(screen.getByRole("dialog"))
  await user.type(picker.getByRole("spinbutton", { name: "人数至少" }), "90")
  await user.type(picker.getByRole("spinbutton", { name: "人数至多" }), "50")
  expect(await picker.findByRole("alert")).toHaveTextContent("人数的下限不能大于上限")
  expect(picker.getByRole("button", { name: /^选中这/ })).toBeDisabled()
  await user.click(picker.getByRole("button", { name: "取消" }))

  await user.clear(screen.getByRole("textbox", { name: "搜索对话" }))
  for (const name of [/^支付对账群/, /^支付网关群/]) await user.click(await screen.findByRole("checkbox", { name }))
  await user.click(screen.getByRole("button", { name: "开始处理" }))
  await screen.findByRole("list", { name: "预览" })
  // 预览开着的时候，网关群被单独改过
  act(() => saveTakeover(paymentGroupIds[1], { senderScope: "none", instruction: "先看告警" }))
  const dialog = within(screen.getByRole("dialog", { name: "开始处理" }))
  await user.click(dialog.getByRole("button", { name: "开始处理 2 个对话" }))
  expect(names(await dialog.findByRole("list", { name: "结果" }))).toEqual(["支付网关群预览之后被改过，没有覆盖", "支付对账群已改"])
  expect(roadmapDb.getState().defaultDelegations[paymentGroupIds[1]]).toEqual({ senderScope: "none", instruction: "先看告警" })
  // 重新看一次：已经改好的不用再改
  await user.click(dialog.getByRole("button", { name: "重新看预览" }))
  await waitFor(() => expect(names(dialog.getByRole("list", { name: "预览" }))).toEqual([expect.stringMatching(/^支付网关群先不处理 → /), expect.stringMatching(/^支付对账群有人 @ 我时，不用改/)]))
  expect(dialog.getByRole("button", { name: "开始处理 1 个对话" })).toBeEnabled()
})

it("pauses and holds in bulk as two different things, each with its own preview", async () => {
  const user = await openAt(2)
  await user.click(await screen.findByRole("button", { name: "多选对话" }))
  await user.click(screen.getByRole("checkbox", { name: /^产品共创群/ }))
  await user.click(screen.getByRole("button", { name: "先不处理" }))
  await screen.findByRole("list", { name: "预览" })
  let dialog = within(screen.getByRole("dialog", { name: "先不处理" }))
  expect(dialog.getByText(/只停本对话的 Stand，另外加的 CC 照常/)).toBeInTheDocument()
  expect(names(dialog.getByRole("list", { name: "预览" }))).toEqual(["产品共创群有人 @ 我时 → 先不处理有 1 件进行中的事项"])
  await user.click(dialog.getByRole("button", { name: "取消" }))
  expect(roadmapDb.getState().defaultDelegations["sub-product"]).toBeUndefined()

  await user.click(screen.getByRole("button", { name: "暂停" }))
  await screen.findByRole("list", { name: "预览" })
  dialog = within(screen.getByRole("dialog", { name: "暂停" }))
  await user.click(dialog.getByRole("button", { name: "暂停 1 个对话" }))
  await dialog.findByRole("list", { name: "结果" })
  expect(getDemoState().subscriptions.find(({ id }) => id === "sub-product")?.enabled).toBe(false)
  // 暂停不动「谁发的」
  expect(roadmapDb.getState().defaultDelegations["sub-product"]).toBeUndefined()
  await user.click(dialog.getByRole("button", { name: "完成" }))

  // 列表只看已启用的：暂停之后从列表里消失，结果还在
  await user.click(screen.getByRole("button", { name: /筛选/ }))
  await user.click(screen.getByRole("radio", { name: "已启用" }))
  await user.click(screen.getByRole("checkbox", { name: /^设计走查小组/ }))
  await user.click(screen.getByRole("button", { name: "暂停" }))
  await screen.findByRole("list", { name: "预览" })
  await user.click(screen.getByRole("button", { name: "暂停 1 个对话" }))
  await waitFor(() => expect(screen.queryByRole("checkbox", { name: /^设计走查小组/, hidden: true })).not.toBeInTheDocument())
  expect(names(screen.getByRole("list", { name: "结果" }))).toEqual(["设计走查小组已改"])
})

it("blocks the draft in debug mode as well, and says which rule it is", async () => {
  act(() => useRoadmapDebug.getState().setDebug(true))
  try {
    await openAt(2)
    const plan = await region("回复草稿")
    expect(await plan.findByText(/^对话规则「大群只整理」不让这个对话外发，这份草稿发不出去/)).toBeInTheDocument()
    expect(plan.getByRole("button", { name: "发送" })).toBeDisabled()
    expect(plan.getByRole("button", { name: "无需回复" })).toBeEnabled()
    expect(plan.queryByRole("button", { name: "编辑回复内容" })).not.toBeInTheDocument()
  } finally {
    act(() => useRoadmapDebug.getState().setDebug(false))
  }
})
