import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { SurfaceContent } from "./A2UISurface"

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    disconnect() {}
  })
})
afterEach(() => { cleanup(); vi.unstubAllGlobals(); localStorage.clear() })

const mcp = "https://a2ui.org/specification/v1_0/catalogs/mcp/catalog.json"
const app = {
  id: "widget", component: "McpApp", "@catalogId": mcp, title: "排期预览",
  htmlContent: "<main>HTML 只能出现在沙箱内</main>", data: { paths: { note: "/note" } },
}
function card(widget = {}) {
  return { instance_id: "plan", summary: "申报", version: 1, submit_actions: ["submit"], messages: [
    { version: "1.0", createSurface: {
      surfaceId: "poll", catalogId: "cc-stand", sendDataModel: true, dataModel: { note: "上午" },
      components: [
        { id: "root", component: "Column", children: ["text", "widget", "submit"] },
        { id: "text", component: "TextField", label: "备注", value: { "@path": "/note" } },
        { ...app, ...widget },
        { id: "submit", component: "Button", child: "caption", action: { event: { name: "submit" } } },
        { id: "caption", component: "Text", text: "确定" },
      ],
    } },
  ] }
}

it("本机无网络应用在原生表单内加载沙箱，不把 HTML 插入宿主页", async () => {
  const send = vi.fn()
  const view = render(<SurfaceContent snapshot={card()} onMessage={send} />)
  const frame = await screen.findByTitle("排期预览")
  expect(frame).toHaveAttribute("src", expect.stringContaining("/a2ui-sandbox/sandbox.html"))
  expect(screen.queryByText(/HTML 只能/)).toBeNull()
  expect(screen.getByLabelText("备注")).toHaveValue("上午")
  expect(send).not.toHaveBeenCalled()
  view.unmount()
  expect(frame.isConnected).toBe(false)
})

it("本机外联展示来源，更新数据保持实例，替换脚本时必须再次确认", async () => {
  const origin = "http://127.0.0.1:14321"
  const csp = { connectDomains: [origin], resourceDomains: [origin] }
  const view = render(<SurfaceContent snapshot={card({ csp })} onMessage={vi.fn()} />)
  expect(screen.getByText(origin)).toBeVisible()
  expect(screen.queryByTitle("排期预览")).toBeNull()
  fireEvent.click(screen.getByRole("button", { name: "运行应用" }))
  const frame = await screen.findByTitle("排期预览")
  const next = card({ csp })
  next.messages[0].createSurface.dataModel.note = "晚间"
  view.rerender(<SurfaceContent snapshot={next} onMessage={vi.fn()} />)
  await waitFor(() => expect(screen.getByLabelText("备注")).toHaveValue("晚间"))
  expect(screen.getByTitle("排期预览")).toBe(frame)
  view.rerender(<SurfaceContent snapshot={card({ csp, htmlContent: "<p>新版本</p>" })} onMessage={vi.fn()} />)
  expect(frame.isConnected).toBe(false)
  expect(screen.getByRole("button", { name: "运行应用" })).toBeVisible()
})

it("受邀人先确认再运行，提交完成后仅显示回执，不启动旧应用", async () => {
  const form = card()
  const view = render(<SurfaceContent participant="guest" snapshot={form} onMessage={vi.fn()} />)
  expect(screen.queryByTitle("排期预览")).toBeNull()
  fireEvent.click(screen.getByRole("button", { name: "运行应用" }))
  expect(await screen.findByTitle("排期预览")).toBeInTheDocument()
  const submission = { ...form, action: "submit", submitted_at: "2026-03-01T00:00:00Z" }
  view.rerender(<SurfaceContent participant="guest" snapshot={{ ...form, submission }} onMessage={vi.fn()} />)
  expect(screen.getByText("已提交")).toBeVisible()
  expect(screen.queryByRole("button", { name: "运行应用" })).toBeNull()
  expect(screen.queryByTitle("排期预览")).toBeNull()
})

it.each([
  { csp: { connectDomains: ["https://example.org"] } },
  { permissions: { camera: true } },
  { allowedTools: ["submit"] },
  { allowedFunctions: { askStand: {} } },
  { data: { paths: { note: "/hidden" } } },
  { htmlContent: { "@path": "/note" } },
])("拒绝共享端请求额外能力 %o", widget => {
  render(<SurfaceContent participant="" snapshot={{ ...card(widget), submit_actions: [] }} onMessage={vi.fn()} />)
  expect(screen.getByRole("alert")).toHaveTextContent("已停止加载")
  expect(screen.queryByRole("button")).toBeNull()
  expect(screen.queryByTitle("排期预览")).toBeNull()
})

it("通过沙箱协议双向更新已绑定的表单字段，刷新恢复，原生提交带回改动", async () => {
  const send = vi.fn()
  const form = card()
  const view = render(<SurfaceContent snapshot={form} onMessage={send} />)
  const frame = await screen.findByTitle("排期预览") as HTMLIFrameElement
  const proxy = frame.contentWindow!
  const post = vi.spyOn(proxy, "postMessage").mockImplementation(() => {})
  const notify = (method: string, params: unknown, id?: number) => window.dispatchEvent(new MessageEvent("message", {
    source: proxy, origin: window.location.origin, data: { jsonrpc: "2.0", method, params, ...(id && { id }) },
  }))
  const received = (value: string) => post.mock.calls.some(([envelope]) =>
    envelope.method === "ui/notifications/data-model-update" && envelope.params.key === "note" && envelope.params.value === value)
  notify("ui/initialize", { appInfo: { name: "form", version: "1.0.0" }, appCapabilities: {}, protocolVersion: "2026-01-26" }, 1)
  await waitFor(() => expect(post.mock.calls.some(([envelope]) => envelope.id === 1 && envelope.result)).toBe(true))
  notify("ui/notifications/initialized", {})
  await waitFor(() => expect(received("上午")).toBe(true))
  fireEvent.change(screen.getByLabelText("备注"), { target: { value: "下午" } })
  await waitFor(() => expect(received("下午")).toBe(true))
  notify("ui/notifications/data-model-change", { key: "note", value: "晚间" })
  await waitFor(() => expect(screen.getByLabelText("备注")).toHaveValue("晚间"))
  view.unmount()
  render(<SurfaceContent snapshot={form} onMessage={send} />)
  expect(await screen.findByLabelText("备注")).toHaveValue("晚间")
  fireEvent.click(screen.getByText("确定"))
  await waitFor(() => expect(send).toHaveBeenCalledWith(expect.objectContaining({ action: expect.objectContaining({ name: "submit" }) }), { note: "晚间" }))
})

it("同一实例的另一个窗格在刷新前不能自动运行新脚本", async () => {
  const csp = { connectDomains: ["https://example.org"] }
  const show = (title: string) => <SurfaceContent snapshot={card({ title, csp, htmlContent: "<p>" + title + "</p>" })} onMessage={vi.fn()} />
  const first = render(show("原应用"))
  render(show("原应用"))
  screen.getAllByRole("button", { name: "运行应用" }).forEach(button => fireEvent.click(button))
  expect(await screen.findAllByTitle("原应用")).toHaveLength(2)
  first.rerender(show("更新应用"))
  fireEvent.click(screen.getByRole("button", { name: "运行应用" }))
  await waitFor(() => expect(screen.getAllByTitle("更新应用")).toHaveLength(1))
  expect(screen.getByTitle("原应用")).toBeInTheDocument()
})
