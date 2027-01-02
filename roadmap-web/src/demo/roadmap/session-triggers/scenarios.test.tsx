import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { getDemoState } from "../../store"
import { roadmapScripts } from "../index"
import { resetScriptState, roadmapDb, scriptBigGroupRuleId, scriptDevStandId, scriptPaymentRuleId, scriptQuietRuleId, scriptStandId, seedDb } from "./backend"
import { allHandsId, operationsId, paymentGroupIds } from "./scenarios"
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

it("plays 新建一个 Stand to the end: the words say where the duty goes, no CC at first, then the group's 周报 CC", async () => {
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

it("plays 新来的群照规矩办 to the end: hold new groups, leave big ones out, then filter, preview and start", async () => {
  const user = userEvent.setup()
  // 宽屏：CC 面板停在对话右侧，和对话一起看得见
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: query.includes("min-width"), media: query, addEventListener() {}, removeEventListener() {} }))
  const { script, step } = await playScript("new-groups")
  expect(script.steps.map(({ title }) => title)).toEqual(["建一条规则", "新群来了", "再建一条", "没有建立的", "选出支付群", "看预览", "开始处理"])
  const [reconciliation, gateway, integration] = paymentGroupIds
  const listed = (name: string) => screen.queryByRole("button", { name: new RegExp(`^${name}`) })
  const rounds = (id: string) => getDemoState().inbox.filter(item => item.subscription_id === id)
  const ruleIds = () => roadmapDb.getState().conversationRules.map(({ id }) => id)

  // 建一条规则：群名含「支付」，建立但先不处理，交给研发 Stand
  step(0)
  const editor = await region("新建规则")
  expect(editor.getByRole("textbox", { name: "名字含" })).toHaveValue("支付")
  expect(editor.getByRole("radio", { name: "建立但先不处理" })).toBeChecked()
  await waitFor(() => expect(editor.getByRole("radio", { name: "研发 Stand" })).toBeChecked())
  expect(editor.getByRole("button", { name: "保存" })).toBeDisabled()
  expect(ruleIds()).toEqual([])

  // 新群来了：建好了，没有唤醒，委托执行关着
  step(1)
  const panel = within(await screen.findByRole("complementary", { name: "对话侧栏" }))
  expect(await panel.findByText("本对话交给它")).toBeInTheDocument()
  expect(panel.getByRole("button", { name: "配置研发 Stand" })).toBeInTheDocument()
  expect(panel.getByText(/^先不处理：消息照常同步，本对话的 Stand 不会被唤醒，另外加的 CC 照常/)).toBeInTheDocument()
  expect(panel.getByRole("switch", { name: "委托执行" })).not.toBeChecked()
  expect(panel.getByText("按规则「支付群先不处理」建立，默认关闭")).toBeInTheDocument()
  const timeline = within(screen.getByRole("list", { name: "对话时间线" }))
  expect(await timeline.findByText("@林岚 对账接口下周联调，排期帮忙确认一下？")).toBeInTheDocument()
  expect(timeline.queryByRole("article", { name: "Agent 处理气泡" })).not.toBeInTheDocument()
  expect(rounds(reconciliation)).toEqual([])

  // 再建一条：200 人以上不建立；已有的不受影响，人数未知的新群也先不建立
  step(2)
  const second = await region("新建规则")
  expect(second.getByRole("radio", { name: "不建立" })).toBeChecked()
  const preview = await region("预览")
  expect(preview.getByRole("heading", { name: "以后符合条件的新对话：不建立" })).toBeInTheDocument()
  expect(preview.getByText(/^已有的 \d+ 个对话不受影响/)).toBeInTheDocument()
  expect(preview.getByText(/人数查不到的新对话先不建立/)).toBeInTheDocument()
  expect(preview.queryByText(/现在会管住/)).not.toBeInTheDocument()
  expect(ruleIds()).toEqual([scriptPaymentRuleId])

  // 没有建立的：规则挡下的和人数未知的分开写，对话列表里没有
  step(3)
  const skipped = await region("未自动建立的对话")
  await waitFor(() => expect(rowsOf(skipped.getByRole("group", { name: "规则写明不建立的 1 个" }))).toEqual([expect.stringMatching(/^全员通知群群聊 · 312 人 · 规则「大群不建立」不建立/)]))
  expect(rowsOf(skipped.getByRole("group", { name: "判不了的 1 个，先不建立，下次看到再判" }))).toEqual([expect.stringMatching(/^供应商沟通群群聊 · 停在规则「大群不建立」：人数未知/)])
  expect(listed("全员通知群")).not.toBeInTheDocument()
  expect(listed("供应商沟通群")).not.toBeInTheDocument()
  expect(ruleIds()).toEqual([scriptPaymentRuleId, scriptBigGroupRuleId])
  const cards = screen.getAllByRole("article").map(card => card.textContent)
  expect(cards).toEqual([expect.stringMatching(/^支付群先不处理群聊，名字含「支付」 · 新对话建立但先不处理最近按它建立：支付对账群/), expect.stringMatching(/^大群不建立群聊，200 人以上 · 新对话不建立只管以后的新对话/)])

  // 选出支付群：人数未知的不选中，单独列出
  step(4)
  await screen.findByRole("heading", { name: "符合的 2 个" })
  const picker = within(screen.getByRole("dialog", { name: "按条件选对话" }))
  const names = (group: HTMLElement) => within(group).getAllByRole("listitem").map(item => item.textContent)
  expect(names(picker.getByRole("region", { name: "符合条件的对话" }))).toEqual(["支付网关群", "支付对账群", "支付联调群人数未知"])
  expect(names(picker.getByRole("group", { name: "判不了的对话" }))).toEqual(["支付联调群人数未知"])
  await user.click(picker.getByRole("button", { name: "选中这 2 个" }))
  const checked = () => screen.getAllByRole("checkbox", { checked: true }).map(item => item.textContent).sort()
  expect(checked()).toEqual([expect.stringMatching(/^支付对账群/), expect.stringMatching(/^支付网关群/)])

  // 看预览：逐个写明从什么变成什么；应用之后逐个写结果
  step(5)
  const plan = await screen.findByRole("list", { name: "预览" })
  const dialog = within(screen.getByRole("dialog", { name: "开始处理" }))
  expect(names(plan)).toEqual(["支付网关群先不处理 → 有人 @ 我时委托执行仍然关着", "支付对账群先不处理 → 有人 @ 我时委托执行仍然关着"])
  await user.click(dialog.getByRole("button", { name: "开始处理 2 个对话" }))
  expect(names(await dialog.findByRole("list", { name: "结果" }))).toEqual(["支付网关群已改", "支付对账群已改"])
  const scopes = () => paymentGroupIds.map(id => roadmapDb.getState().defaultDelegations[id].senderScope)
  expect(scopes()).toEqual(["others", "others", "none"])
  expect([reconciliation, gateway, integration].flatMap(rounds)).toEqual([])

  // 开始处理：新来的 @ 才处理，之前那条不回头；没选中的还是先不处理，委托执行仍然关着
  step(6)
  const bubble = within(await screen.findByRole("article", { name: "Agent 处理气泡" }))
  expect(await bubble.findByText("对账接口的排期我今天和研发核一下，下班前回复你。")).toBeInTheDocument()
  expect(bubble.getByText("研发 Stand")).toBeInTheDocument()
  expect(bubble.getByRole("button", { name: "发送" })).toBeEnabled()
  expect(rounds(reconciliation).map(({ message }) => message.content)).toEqual(["@林岚 对账接口的排期定了吗？"])
  expect(scopes()).toEqual(["others", "others", "none"])
  for (const id of [reconciliation, gateway]) expect(getDemoState().subscriptions.find(item => item.id === id)?.execution_policy).toBe("disabled")

  expect(script.steps.map(words).join("\n")).not.toMatch(/会话|订阅|session|执行目标|代码目录/i)

  // 换剧本：规则和研发 Stand 都撤掉
  act(() => roadmapScripts.find(({ id }) => id === "delegate")!.apply(0))
  expect(ruleIds()).toEqual([])
  expect(roadmapDb.getState().stands.map(({ id }) => id)).not.toContain(scriptDevStandId)
})

/** 等页面不再变化：换页、读数据、打开对话框都结束 */
async function settled() {
  let last = ""
  while (last !== document.body.innerHTML) {
    last = document.body.innerHTML
    await act(() => new Promise(resolve => setTimeout(resolve, 150)))
  }
}

it.each(["quiet-groups", "new-groups"])("never says 会话 or 订阅 on any page of %s, and offers no execution target or directory", async (id) => {
  const user = userEvent.setup()
  const { script, step } = await playScript(id)
  const spoken = () => [document.body.textContent, ...[...document.querySelectorAll("[aria-label], [title], [placeholder]")]
    .flatMap(item => ["aria-label", "title", "placeholder"].map(name => item.getAttribute(name)))].join("\n")
  const forbidden = /会话|订阅|session|执行目标|代码目录/i
  for (const [index, { route }] of script.steps.entries()) {
    step(index)
    await waitFor(() => expect(window.location.hash).toBe(`#${route}`))
    await settled()
    expect(spoken()).not.toMatch(forbidden)
    // 没有对话框挡着时，顺便看筛选条件
    if (screen.queryByRole("dialog")) continue
    const filters = screen.getByRole("button", { name: "筛选对话" })
    if (filters.getAttribute("aria-expanded") === "false") await user.click(filters)
    expect(within(screen.getByRole("group", { name: "筛选条件" })).getByText("对话类型")).toBeInTheDocument()
    expect(spoken()).not.toMatch(forbidden)
  }
}, 20_000)
