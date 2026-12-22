import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import scaffoldSource from "../../../bridge/plugins_scaffold.go?raw"
import type { PluginEntry } from "./plugins"
import { PluginSandboxPage } from "./PluginSandboxPage"

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to, ...rest }: { children: React.ReactNode; to: string }) => (
    <a href={to} {...rest}>{children}</a>
  ),
  useParams: () => ({ pluginId: "people-graph" }),
}))

const activeHtmlPlugin: PluginEntry = {
  id: "people-graph",
  name: "人际图谱",
  version: "0.2.0",
  runtime_kind: "cli",
  page: "/plugins/app/people-graph",
  page_kind: "html",
  installed: true,
  enabled: true,
  status: "active",
  data_dir: "plugin-data/people-graph",
  granted_permissions: ["graph.read"],
  actions: [
    { id: "list_contacts", name: "查询联系人", side_effect: "read", requires_permission: "graph.read" },
    { id: "stand_only", name: "只给 Stand", side_effect: "read", visibility: ["model"] },
  ],
}

function renderSandbox(plugins: PluginEntry[]) {
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.startsWith("/api/plugins")) return { plugins }
    throw new Error(`Unexpected GET ${path}`)
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <PluginSandboxPage />
    </QueryClientProvider>,
  )
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe("PluginSandboxPage", () => {
  it("mounts a sandboxed iframe without allow-same-origin and bridges declared actions via postMessage", async () => {
    const postSpy = vi.spyOn(api, "post").mockResolvedValue({ ok: true, result: { total: 3 } })
    renderSandbox([activeHtmlPlugin])

    const iframe = await screen.findByTitle("人际图谱") as HTMLIFrameElement
    expect(iframe.getAttribute("src")).toMatch(/^\/api\/plugin-pages\/people-graph\?v=/)
    expect(iframe.getAttribute("sandbox")).toBe("allow-scripts")
    expect(iframe.getAttribute("sandbox")).not.toContain("allow-same-origin")

    const fakeChildPost = vi.fn()
    const fakeChildWindow = { postMessage: fakeChildPost } as unknown as Window
    Object.defineProperty(iframe, "contentWindow", { value: fakeChildWindow, configurable: true })

    // 1. 合法 iframe 发 ready 收到 host-init
    window.dispatchEvent(new MessageEvent("message", {
      source: fakeChildWindow,
      origin: "null",
      data: { type: "cc-stand:plugin-ready" },
    }))
    expect(fakeChildPost).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "cc-stand:host-init",
        plugin: expect.objectContaining({ id: "people-graph", data_dir: "plugin-data/people-graph" }),
      }),
      "*",
    )

    // 2. 合法 iframe 调清单已声明动作：由宿主代调后端并回传结果
    window.dispatchEvent(new MessageEvent("message", {
      source: fakeChildWindow,
      origin: "null",
      data: { type: "cc-stand:plugin-call", request_id: "req-1", action: "list_contacts", params: { q: "张" } },
    }))
    await waitFor(() => expect(postSpy).toHaveBeenCalledWith("/api/plugins/people-graph/actions/list_contacts", { params: { q: "张" } }))
    await waitFor(() => expect(fakeChildPost).toHaveBeenCalledWith(
      { type: "cc-stand:plugin-result", request_id: "req-1", ok: true, data: { ok: true, result: { total: 3 } } },
      "*",
    ))

    // 3. 合法 iframe 调未声明的动作，或只给 Stand 用的动作：直接拒绝，不打后端
    postSpy.mockClear()
    for (const action of ["undeclared_drop_all", "stand_only"]) {
      window.dispatchEvent(new MessageEvent("message", {
        source: fakeChildWindow,
        origin: "null",
        data: { type: "cc-stand:plugin-call", request_id: `req-${action}`, action, params: {} },
      }))
      expect(fakeChildPost).toHaveBeenCalledWith(
        expect.objectContaining({ type: "cc-stand:plugin-result", request_id: `req-${action}`, ok: false }),
        "*",
      )
    }
    expect(postSpy).not.toHaveBeenCalled()

    // 4. 伪造来源窗口（非当前 iframe contentWindow）：静默忽略
    const spoofedWindow = { postMessage: vi.fn() } as unknown as Window
    window.dispatchEvent(new MessageEvent("message", {
      source: spoofedWindow,
      origin: "null",
      data: { type: "cc-stand:plugin-call", request_id: "req-3", action: "list_contacts", params: {} },
    }))
    expect(postSpy).not.toHaveBeenCalled()
  })

  // 直接跑 `cc-stand plugin init --with-page` 生成的页面脚本，保证模板和宿主的消息字段一致。
  it("runs the scaffolded example page against the host bridge", async () => {
    vi.spyOn(api, "post").mockResolvedValue({ ok: true, result: { pong: 1 } })
    document.documentElement.style.setProperty("--color-background", "#010203")
    document.documentElement.style.setProperty("--color-text-primary", "#040506")
    document.documentElement.style.setProperty("--color-text-secondary", "#070809")
    renderSandbox([{ ...activeHtmlPlugin, actions: [{ id: "ping", name: "检查状态", side_effect: "read" }] }])
    const iframe = await screen.findByTitle("人际图谱") as HTMLIFrameElement

    const page = new DOMParser().parseFromString(scaffoldSource.slice(scaffoldSource.indexOf("<!doctype html>")), "text/html")
    let receive: (event: { data: unknown }) => void = () => {}
    const child = { postMessage: (data: unknown) => receive({ data }) } as unknown as Window
    Object.defineProperty(iframe, "contentWindow", { value: child, configurable: true })
    const childWindow = {
      addEventListener: (_type: string, listener: typeof receive) => { receive = listener },
      parent: {
        postMessage: (data: unknown) => window.dispatchEvent(new MessageEvent("message", { source: child, origin: "null", data })),
      },
    }
    new Function("window", "document", page.querySelector("script")!.textContent!)(childWindow, page)

    const style = page.documentElement.style
    expect(style.getPropertyValue("--bg")).toBe("#010203")
    expect(style.getPropertyValue("--text")).toBe("#040506")
    expect(style.getPropertyValue("--muted")).toBe("#070809")

    page.getElementById("ping-btn")!.click()
    await waitFor(() => expect(page.getElementById("out")!.textContent).toContain('"pong": 1'))
    document.documentElement.removeAttribute("style")
  })

  it("asks the owner before running an external_write action the page requested", async () => {
    const postSpy = vi.spyOn(api, "post").mockResolvedValue({ ok: true })
    renderSandbox([{ ...activeHtmlPlugin, actions: [{ id: "push", name: "推送到 CRM", side_effect: "external_write" }] }])
    const iframe = await screen.findByTitle("人际图谱") as HTMLIFrameElement
    const childPost = vi.fn()
    const child = { postMessage: childPost } as unknown as Window
    Object.defineProperty(iframe, "contentWindow", { value: child, configurable: true })
    const call = (request_id: string) => window.dispatchEvent(new MessageEvent("message", {
      source: child, origin: "null",
      data: { type: "cc-stand:plugin-call", request_id, action: "push", params: { name: "张三" } },
    }))

    call("r1")
    const dialog = await screen.findByRole("dialog")
    expect(dialog).toHaveTextContent("推送到 CRM")
    expect(dialog).toHaveTextContent("张三")
    expect(postSpy).not.toHaveBeenCalled()
    // 等确认时再来的请求直接拒绝，不排队弹窗
    call("r2")
    expect(childPost).toHaveBeenCalledWith(expect.objectContaining({ request_id: "r2", ok: false }), "*")

    fireEvent.click(screen.getByRole("button", { name: "取消" }))
    await waitFor(() => expect(childPost).toHaveBeenCalledWith(expect.objectContaining({ request_id: "r1", ok: false }), "*"))
    expect(postSpy).not.toHaveBeenCalled()

    call("r3")
    fireEvent.click(await screen.findByRole("button", { name: "确认执行" }))
    await waitFor(() => expect(postSpy).toHaveBeenCalledWith("/api/plugins/people-graph/actions/push", { params: { name: "张三" } }))
    await waitFor(() => expect(childPost).toHaveBeenCalledWith(expect.objectContaining({ request_id: "r3", ok: true }), "*"))
  })

  it("shows a fallback gate when the plugin is disabled or pending reapproval", async () => {
    renderSandbox([{ ...activeHtmlPlugin, enabled: false, status: "pending_reapproval", error: "插件的文件和上次确认时不同，重新确认后才会继续运行" }])
    expect(await screen.findByText(/文件和上次确认时不同.*到插件页确认/)).toBeInTheDocument()
    expect(screen.queryByTitle("人际图谱")).not.toBeInTheDocument()
  })
})
