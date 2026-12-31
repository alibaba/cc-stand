import { TooltipProvider } from "@/components/ui/tooltip"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { api, ApiError } from "@/api/client"
import { StandChatLog, useStandChatLog } from "@/stand/StandChatLog"
import { SurfaceContent } from "./A2UISurface"
import type { SurfaceSnapshot } from "./form"


afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  localStorage.clear()
})

const path = (key: string) => ({ "@path": "/" + key })
const components = [
  { id: "root", component: "Column", children: ["title", "note", "when", "meal", "save", "submit"] },
  { id: "title", component: "Text", text: "本周团建 · 报名确认" },
  { id: "note", component: "TextField", label: path("question"), value: path("info/note") },
  { id: "when", component: "ChoicePicker", label: "时间", value: path("when"), variant: "multipleSelection",
    options: [{ value: "fri", label: path("friday") }, { value: "sat", label: "周六" }] },
  { id: "meal", component: "CheckBox", label: "需要订餐", value: path("meal") },
  { id: "save", component: "Button", child: "preview", action: { event: { name: "preview" } } },
  { id: "preview", component: "Text", text: "预览" },
  { id: "submit", component: "Button", child: "caption", action: { event: { name: "submit" } } },
  { id: "caption", component: "Text", text: "确认报名" },
]
const data = { question: "备注", info: { note: "" }, when: [], meal: false, friday: "周五", internal: "仅供展示" }
function messages(overrides = {}, items: unknown[] = components) {
  return [{ version: "1.0", createSurface: { surfaceId: "schedule", catalogId: "cc-stand",
    sendDataModel: true, dataModel: { ...data, ...overrides }, components: items } }]
}
const form = { instance_id: "signup", summary: "活动报名", version: 2, submit_actions: ["submit"], messages: messages() }
const submission = {
  version: 2, summary: form.summary, action: "submit", submitted_at: "2026-01-02T03:04:05Z",
  messages: messages({ info: { note: "上午" }, when: ["fri", "sat"] }),
}

function FormLog({ compact }: { compact?: boolean }) {
  const stand = { id: "schedule", name: "日程", path: "", parentId: "", description: "", ccCount: 0 }
  const log = useStandChatLog(stand.id, [])
  return <TooltipProvider><StandChatLog stand={stand} compact={compact} {...log} /></TooltipProvider>
}

function storage() {
  return Array.from({ length: localStorage.length }, (_, index) => {
    const key = localStorage.key(index)!
    return key + " " + localStorage.getItem(key)
  }).join(" ")
}

it("本人对话和浮窗同步输入，提交中锁定，失败后重开续填，收到回执才清除草稿", async () => {
  let snapshot: SurfaceSnapshot = form
  let offline = false
  vi.spyOn(api, "get").mockImplementation(async path => {
    if (offline) throw new TypeError("offline")
    return path.startsWith("/api/ui/surfaces?") ? { surfaces: [snapshot] } : { enabled: true }
  })
  let reject!: (err: Error) => void
  const post = vi.spyOn(api, "post").mockImplementationOnce(() => new Promise((_, fail) => { reject = fail }))
    .mockImplementationOnce(async () => {
      snapshot = { ...form, submission }
      return { accepted: true }
    })
  const log = <FormLog />
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(<QueryClientProvider client={client}>
    {log}<FormLog compact />
  </QueryClientProvider>)
  const fields = await screen.findAllByLabelText("备注")
  fireEvent.change(fields[0], { target: { value: "上午" } })
  fireEvent.click(screen.getAllByLabelText("周五")[1])
  fireEvent.click(screen.getAllByLabelText("周六")[0])
  expect(fields[1]).toHaveValue("上午")
  expect(storage()).not.toContain("仅供展示")
  fireEvent.click(screen.getAllByText("确认报名")[0])
  await waitFor(() => expect(post).toHaveBeenCalledTimes(1))
  expect(fields[1]).toBeDisabled()
  expect(screen.getAllByText("正在提交…")).toHaveLength(2)
  offline = true
  await act(async () => reject(new TypeError("offline")))
  expect(await screen.findAllByText(/连接中断/)).toHaveLength(2)
  expect(fields[0]).toHaveValue("上午")
  offline = false
  fireEvent.click((await screen.findAllByText("重试"))[0])
  await waitFor(() => expect(fields[0]).toBeEnabled())
  view.unmount()
  render(<QueryClientProvider client={new QueryClient()}>{log}</QueryClientProvider>)
  expect(await screen.findByText("已恢复本地草稿")).toBeVisible()
  expect(screen.getByLabelText("备注")).toHaveValue("上午")
  expect(screen.getByLabelText("周五")).toBeChecked()
  fireEvent.click(screen.getByText("确认报名"))
  expect(await screen.findByText("已提交")).toBeVisible()
  expect(post).toHaveBeenLastCalledWith("/api/ui/action", expect.objectContaining({
    version: 2, instance_id: "signup", data_model: { ...data, info: { note: "上午" }, when: ["fri", "sat"] },
  }))
  expect(screen.queryByRole("textbox")).toBeNull()
  expect(screen.getByText("周五、周六")).toBeVisible()
  expect(storage()).not.toContain("上午")
})

it("只在显式表单中保存输入，非结束动作不锁定，换版本保留旧题供核对，清除后回到新默认值", async () => {
  const send = vi.fn().mockResolvedValue({})
  const show = (snapshot: SurfaceSnapshot) => <SurfaceContent snapshot={snapshot} onMessage={send} />
  const view = render(show({ ...form, submit_actions: undefined }))
  fireEvent.change(await screen.findByLabelText("备注"), { target: { value: "普通交互" } })
  expect(localStorage.length).toBe(0)
  view.rerender(show(form))
  fireEvent.change(await screen.findByLabelText("备注"), { target: { value: "旧答案" } })
  fireEvent.click(screen.getByText("预览"))
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1))
  expect(screen.getByLabelText("备注")).toBeEnabled()
  const next = { ...form, version: 3, messages: messages({ question: "城市", info: { note: "杭州" } }) }
  view.rerender(show(next))
  expect(await screen.findByLabelText("城市")).toHaveValue("杭州")
  fireEvent.click(screen.getByText("查看旧版草稿"))
  expect(screen.getByText("旧答案")).toBeVisible()
  fireEvent.click(screen.getByText("清除草稿"))
  expect(screen.getByText("已清除本地草稿")).toBeVisible()
  expect(localStorage.length).toBe(0)
  fireEvent.change(screen.getByLabelText("城市"), { target: { value: "上海" } })
  fireEvent.click(screen.getByText("清除草稿"))
  expect(screen.getByLabelText("城市")).toHaveValue("杭州")
  expect(localStorage.length).toBe(0)
})

it("回执使用提交时的题目和选项，独立展示最新摘要与结果，不执行历史或最新界面的调用", () => {
  const send = vi.fn()
  const rpc = { version: "1.0", callRendererFunction: { functionCallId: "past",
    callFunction: { catalogId: "cc-stand", "@call": "viewportWidth", args: {} } } }
  const result = messages({}, [
    { id: "root", component: "Column", children: ["result", "fn"] },
    { id: "result", component: "Text", text: "请到三楼签到" },
    { id: "fn", component: "Text", text: { "@call": "askStand", args: { question: "不应执行" } } },
  ])
  const snapshot = { ...form, version: 4, summary: "已安排场地", messages: [...result, rpc],
    submission: { ...submission, messages: [...submission.messages, rpc] } }
  render(<SurfaceContent snapshot={snapshot} onMessage={send} />)
  const record = within(screen.getByRole("region", { name: "我的提交" }))
  for (const value of ["本周团建 · 报名确认", "备注", "上午", "时间", "周五、周六", "需要订餐", "否"]) expect(record.getByText(value)).toBeVisible()
  expect(screen.getByText("确认报名")).toBeVisible()
  expect(screen.getByRole("time")).toHaveAttribute("dateTime", submission.submitted_at)
  expect(screen.queryByRole("button")).toBeNull()
  const latest = screen.getByRole("region", { name: "最新进展" })
  expect(latest).toHaveTextContent("已安排场地")
  expect(latest).toHaveTextContent("请到三楼签到")
  expect(latest).not.toHaveTextContent("上午")
  expect(send).not.toHaveBeenCalled()
})

it("同名动作按原题的按钮 ID 展示答案，缺少来源时不猜选项", () => {
  const choices = [
    { id: "root", component: "Row", children: ["friday", "saturday"] },
    { id: "friday", component: "Button", child: "fri", action: { event: { name: "choose" } } },
    { id: "fri", component: "Text", text: path("friday") },
    { id: "saturday", component: "Button", child: "sat", action: { event: { name: "choose" } } },
    { id: "sat", component: "Text", text: "周六" },
  ]
  const receipt = (source_component_id?: string) => <SurfaceContent onMessage={vi.fn()} snapshot={{
    ...form, version: 3, submit_actions: ["choose"], messages: messages({ friday: "改期" }, choices),
    submission: { ...submission, action: "choose", source_component_id, messages: messages({}, choices) },
  }} />
  const view = render(receipt("friday"))
  expect(screen.getByText("周五")).toBeVisible()
  expect(screen.queryByText("周六")).toBeNull()
  view.rerender(receipt("saturday"))
  expect(screen.getByText("周六")).toBeVisible()
  view.rerender(receipt())
  expect(screen.getByText("已提交")).toBeVisible()
  expect(screen.queryByText(/周五|周六|改期|choose/)).toBeNull()
})

it("同一表单换版只重置输入，待答函数正常返回且不重放", async () => {
  const send = vi.fn().mockResolvedValue({})
  const start = messages({}, [
    { id: "root", component: "Column", children: ["fn", "note", "submit"] },
    { id: "fn", component: "Text", text: { "@call": "askStand", args: { question: "可选场地" } } },
    ...components.filter(c => ["note", "submit", "caption"].includes(c.id)),
  ])
  const view = render(<SurfaceContent snapshot={{ ...form, messages: start }} onMessage={send} />)
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1))
  const { functionCallId } = send.mock.calls[0][0].callAgentFunction
  view.rerender(<SurfaceContent snapshot={{ ...form, version: 3, messages: [...start,
    { version: "1.0", agentFunctionResponse: { functionCallId, value: "一号厅" } },
  ] }} onMessage={send} />)
  expect(await screen.findByText("一号厅")).toBeVisible()
  expect(send).toHaveBeenCalledTimes(1)
})

it("同名表单重建后不带入原实例的草稿，存储失败时仍可填写和提交", async () => {
  const send = vi.fn().mockResolvedValue({})
  const show = (instance_id: string) =>
    <SurfaceContent snapshot={{ ...form, instance_id }} onMessage={send} />
  const view = render(show("original"))
  fireEvent.change(await screen.findByLabelText("备注"), { target: { value: "本人的回答" } })
  view.rerender(show("another"))
  expect(await screen.findByLabelText("备注")).toHaveValue("")
  view.rerender(show("original"))
  expect(await screen.findByLabelText("备注")).toHaveValue("本人的回答")
  vi.stubGlobal("localStorage", { setItem: () => { throw new Error("quota") } })
  fireEvent.change(screen.getByLabelText("备注"), { target: { value: "再试一次" } })
  expect(screen.getByText(/草稿保存失败/)).toBeVisible()
  fireEvent.click(screen.getByText("确认报名"))
  await waitFor(() => expect(send).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ info: { note: "再试一次" } })))
})

it("重复题按各自路径读回日期和零分，省略标签时显示题干，隐藏输入不回显明文", () => {
  const answers = messages({ rows: [{ title: "第一项", score: 0 }, { title: "第二项", score: 5 }],
    date: "2026-02-01", pass: "密码明文" }, [
    { id: "root", component: "Column", children: ["ratings", "date", "pass", "no"] },
    { id: "ratings", component: "List", children: { componentId: "row", path: "/rows" } },
    { id: "row", component: "Column", children: ["prompt", "score"] },
    { id: "prompt", component: "Text", text: { "@path": "title" } },
    { id: "score", component: "Slider", value: { "@path": "score" }, max: 5 },
    { id: "date", component: "DateTimeInput", label: "日期", value: path("date"), enableDate: true },
    { id: "pass", component: "TextField", variant: "obscured", label: "口令", value: path("pass") },
    { id: "no", component: "Button", child: "caption", action: { event: { name: "decline" } } },
    { id: "caption", component: "Text", text: "暂不参加" },
  ])
  render(<SurfaceContent snapshot={{ ...form, submit_actions: ["decline"], messages: answers,
    submission: { ...submission, action: "decline", messages: answers } }} onMessage={vi.fn()} />)
  expect(screen.getByText("第一项").nextElementSibling).toHaveTextContent("0")
  expect(screen.getByText("第二项").nextElementSibling).toHaveTextContent("5")
  expect(screen.getByText("2026-02-01")).toBeVisible()
  expect(screen.getByText("暂不参加")).toBeVisible()
  expect(screen.queryByText("密码明文")).toBeNull()
  expect(screen.queryByText("最新进展")).toBeNull()
})

it("公共版本不变时，未填表单的默认预览不算新进展", () => {
  const preview = [{ id: "root", component: "Text", text: path("preview") }]
  render(<SurfaceContent snapshot={{ ...form, messages: messages({ preview: "等待填写" }, preview),
    submission: { ...submission, messages: messages({ preview: "已选周五" }, preview) } }} onMessage={vi.fn()} />)
  expect(screen.getByText("已选周五")).toBeVisible()
  expect(screen.queryByText("等待填写")).toBeNull()
  expect(screen.queryByText("最新进展")).toBeNull()
})

it("说明试算回传范围，断线后先核对再让本人重试同一次操作，改值后另计", async () => {
  const get = vi.spyOn(api, "get").mockResolvedValue({ surfaces: [form] })
  const post = vi.spyOn(api, "post").mockRejectedValueOnce(new TypeError("lost"))
    .mockRejectedValueOnce(new TypeError("lost")).mockResolvedValue({ accepted: true })
  render(<QueryClientProvider client={new QueryClient()}><FormLog /></QueryClientProvider>)
  const preview = await screen.findByRole("button", { name: "预览" })
  fireEvent.click(preview)
  fireEvent.click(preview)
  await waitFor(() => expect(get).toHaveBeenCalledTimes(2))
  expect(post).toHaveBeenCalledTimes(1)
  await waitFor(() => expect(preview).toBeEnabled())
  fireEvent.click(preview)
  await waitFor(() => expect(get).toHaveBeenCalledTimes(3))
  expect(post.mock.calls[1][1]).toEqual(post.mock.calls[0][1])
  await waitFor(() => expect(preview).toBeEnabled())
  fireEvent.change(screen.getByLabelText("备注"), { target: { value: "重新选择" } })
  fireEvent.click(preview)
  await waitFor(() => expect(post).toHaveBeenCalledTimes(3))
  expect(post.mock.calls[2][1]).not.toMatchObject({ operation_id: (post.mock.calls[0][1] as { operation_id: string }).operation_id })
  expect(screen.getByText(/全部字段/)).toBeVisible()
})

it("提交遇到版本冲突时不重发，展示新默认值和可对照的旧答案", async () => {
  vi.spyOn(api, "get").mockResolvedValueOnce({ surfaces: [form] }).mockResolvedValue({ surfaces: [
    { ...form, version: 3, messages: messages({ info: { note: "新默认值" } }) },
  ] })
  const post = vi.spyOn(api, "post").mockRejectedValue(new ApiError(409, "界面已更新"))
  render(<QueryClientProvider client={new QueryClient()}><FormLog /></QueryClientProvider>)
  fireEvent.change(await screen.findByLabelText("备注"), { target: { value: "旧答案" } })
  fireEvent.click(screen.getByRole("button", { name: "确认报名" }))
  fireEvent.click(await screen.findByText("查看旧版草稿"))
  expect(screen.getByText("旧答案")).toBeVisible()
  expect(screen.getByLabelText("备注")).toHaveValue("新默认值")
  expect(post).toHaveBeenCalledTimes(1)
})

it("外联应用在卡头说明只能本机运行，不提供失效的分享按钮", async () => {
  const origin = "https://app.example.org"
  const app = {
    id: "root", component: "McpApp", "@catalogId": "https://a2ui.org/specification/v1_0/catalogs/mcp/catalog.json",
    htmlContent: "<p>图表</p>", csp: { resourceDomains: [origin] },
  }
  const snapshot = { ...form, submit_actions: [], messages: messages({}, [app]) }
  vi.spyOn(api, "get").mockResolvedValue({ surfaces: [snapshot] })
  render(<QueryClientProvider client={new QueryClient()}><FormLog /></QueryClientProvider>)
  expect(await screen.findByText(origin)).toBeVisible()
  expect(screen.getByText("仅本机")).toBeVisible()
  expect(screen.queryByRole("button", { name: "分享" })).toBeNull()
})
