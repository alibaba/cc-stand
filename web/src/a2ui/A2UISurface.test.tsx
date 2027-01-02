import { TooltipProvider } from "@/components/ui/tooltip"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { A2UISurface } from "./A2UISurface"

afterEach(cleanup)

const path = (name: string) => ({ "@path": "/" + name })
const data = { title: "请选时间", note: "", when: [] }
const components = [
  { id: "root", component: "Column", children: ["title", "note", "when", "submit"] },
  { id: "title", component: "Text", text: path("title") },
  { id: "note", component: "TextField", label: "备注", value: path("note") },
  { id: "when", component: "ChoicePicker", label: "时间", value: path("when"),
    options: [{ label: "明天", value: "tomorrow" }, { label: "后天", value: "later" }] },
  { id: "submit", component: "Button", child: "caption", action: {
    event: { name: "submit", context: { note: path("note"), when: path("when") } },
  } },
  { id: "caption", component: "Text", text: "提交" },
]
function create(overrides = {}) {
  return { version: "1.0", createSurface: { surfaceId: "weekly", catalogId: "cc-stand", dataModel: data, components, ...overrides } }
}

it("动态文本更新不覆盖本地输入，回传解析后的文本与选择", async () => {
  const send = vi.fn().mockResolvedValue({})
  const { rerender } = render(<A2UISurface messages={[create()]} onMessage={send} />)
  const note = await screen.findByLabelText("备注")
  fireEvent.change(note, { target: { value: "上午" } })
  fireEvent.click(screen.getByLabelText("后天"))
  rerender(<A2UISurface messages={[create({ dataModel: { ...data, title: "已更新" } })]} onMessage={send} />)
  expect(await screen.findByText("已更新")).toBeVisible()
  expect(screen.getByLabelText("备注")).toBe(note)
  expect(note).toHaveValue("上午")
  fireEvent.click(screen.getByRole("button", { name: "提交" }))
  await waitFor(() => expect(send).toHaveBeenCalledWith(expect.objectContaining({
    version: "1.0", action: expect.objectContaining({
      name: "submit", surfaceId: "weekly", sourceComponentId: "submit", context: { note: "上午", when: ["later"] },
    }),
  }), undefined))
})

it("明确允许回传模型时才随操作发送，并处理提交失败", async () => {
  const send = vi.fn().mockRejectedValue(new Error("页面已更新"))
  render(<A2UISurface messages={[create({ sendDataModel: true })]} onMessage={send} />, { wrapper: TooltipProvider })
  fireEvent.click(await screen.findByText("提交"))
  expect(await screen.findByRole("alert")).toHaveTextContent("页面已更新")
  expect(send).toHaveBeenCalledWith(expect.anything(), data)
  expect(screen.getByRole("button", { name: "提交" })).toBeEnabled()
})

it("快照更新与在本页输入冲突时让使用者选择", async () => {
  const send = vi.fn()
  const { rerender } = render(<A2UISurface messages={[create()]} onMessage={send} />)
  fireEvent.change(await screen.findByLabelText("备注"), { target: { value: "本地" } })
  rerender(<A2UISurface messages={[create({ dataModel: { ...data, note: "远端" } })]} onMessage={send} />)
  fireEvent.click(await screen.findByText("使用最新值"))
  expect(screen.getByLabelText("备注")).toHaveValue("远端")
})

it("清单外的组件只显示说明，后来给出可用快照时能恢复", async () => {
  const send = vi.fn()
  const blocked = create({ components: [{ id: "root", component: "Image", url: "https://example.org" }] })
  const { rerender } = render(<A2UISurface messages={[blocked]} summary="暂时不能显示" onMessage={send} />)
  expect(screen.getByText("暂时不能显示")).toBeVisible()
  expect(screen.queryByRole("img")).toBeNull()
  rerender(<A2UISurface messages={[create()]} onMessage={send} />)
  expect(await screen.findByText("请选时间")).toBeVisible()
})

it("渲染器函数只响应一次，重复快照不会再次调用", async () => {
  const send = vi.fn().mockResolvedValue({})
  const rpc = { version: "1.0", callRendererFunction: { functionCallId: "one", callFunction: {
    catalogId: "cc-stand", "@call": "viewportWidth", args: {},
  } } }
  const { rerender } = render(<A2UISurface messages={[create(), rpc]} onMessage={send} />)
  await waitFor(() => expect(send).toHaveBeenCalledWith(expect.objectContaining({
    rendererFunctionResponse: { functionCallId: "one", value: window.innerWidth },
  }), undefined))
  rerender(<A2UISurface messages={[create(), rpc]} onMessage={send} />)
  expect(send).toHaveBeenCalledTimes(1)
})

it("使用 Stand 函数的绑定按调用 ID 解析返回值", async () => {
  const send = vi.fn().mockResolvedValue({})
  const start = create({ components: [{ id: "root", component: "Text", text: {
    "@call": "askStand", args: { question: "有哪些空闲时间" },
  } }] })
  const { rerender } = render(<A2UISurface messages={[start]} onMessage={send} />)
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1))
  const { callAgentFunction } = send.mock.calls[0][0]
  expect(callAgentFunction).toMatchObject({
    surfaceId: "weekly",
    callFunction: { "@call": "askStand", catalogId: "cc-stand", args: { question: "有哪些空闲时间" } },
  })
  rerender(<A2UISurface messages={[start, { version: "1.0", agentFunctionResponse: {
    functionCallId: callAgentFunction.functionCallId, value: "周五 10 点",
  } }]} onMessage={send} />)
  expect(await screen.findByText("周五 10 点")).toBeVisible()
})

it("页面重开后忽略其他页面发起的函数响应，不重放动作", async () => {
  const send = vi.fn()
  render(<A2UISurface messages={[create(), { version: "1.0", agentFunctionResponse: {
    functionCallId: "old", value: "过去的结果",
  } }]} onMessage={send} />)
  expect(await screen.findByText("请选时间")).toBeVisible()
  expect(send).not.toHaveBeenCalled()
})

it("官方 v1 清单的增量更新和删除", async () => {
  const send = vi.fn()
  const start = create({ catalogId: "https://a2ui.org/specification/v1_0/catalogs/basic/catalog.json",
    components: [{ id: "root", component: "Text", text: "新的操作" }] })
  const { rerender } = render(<A2UISurface messages={[start]} onMessage={send} />)
  expect(await screen.findByText("新的操作")).toBeVisible()
  const updates = [
    { version: "1.0", updateComponents: { surfaceId: "weekly", components: [{ id: "root", component: "Text", text: path("value") }] } },
    { version: "1.0", updateDataModel: { surfaceId: "weekly", path: "/value", value: "可操作了" } },
  ]
  rerender(<A2UISurface messages={[start, ...updates]} onMessage={send} />)
  expect(await screen.findByText("可操作了")).toBeVisible()
  rerender(<A2UISurface messages={[start, ...updates, { version: "1.0", deleteSurface: { surfaceId: "weekly" } }]}
    summary="已结束" onMessage={send} />)
  expect(await screen.findByText("已结束")).toBeVisible()
})
