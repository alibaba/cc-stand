import { TooltipProvider } from "@/components/ui/tooltip"
import { createMemoryHistory } from "@tanstack/react-router"
import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { App, createAppRouter } from "@/app"
import { parseInvite } from "./invite"

vi.mock("@/routes/root", async () => ({ RootLayout: (await import("@tanstack/react-router")).Outlet }))

const token = "A".repeat(32)
const base = "http://192.168.1.7:18943/cc-stand/a2ui/"
const url = base + "#" + token

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function mount(hash = "") {
  vi.stubGlobal("scrollTo", vi.fn())
  const history = createMemoryHistory({ initialEntries: ["/a2ui/join" + hash] })
  const router = createAppRouter(history)
  render(<TooltipProvider><App router={router} /></TooltipProvider>)
  return history
}

function snapshot(version: number, text: string) {
  return Response.json({ version, summary: "日程", messages: [{ version: "1.0", createSurface: {
    surfaceId: "choose", catalogId: "cc-stand",
    components: [
      { id: "root", component: "Button", child: "text", action: { event: { name: "choose" } } },
      { id: "text", component: "Text", text },
    ],
  } }] })
}

it("在本机控制台解码邀请，只用访客凭据直连远端。版本过期须重新选择，撤销后不再操作", async () => {
  const fetch = vi.fn()
    .mockResolvedValueOnce(snapshot(3, "选周五"))
    .mockResolvedValueOnce(Response.json({}, { status: 409 }))
    .mockResolvedValueOnce(snapshot(4, "选周六"))
    .mockResolvedValueOnce(Response.json({ accepted: true }))
    .mockResolvedValue(Response.json({}, { status: 410 }))
  vi.stubGlobal("fetch", fetch)
  mount("#" + encodeURIComponent(url))
  fireEvent.click(await screen.findByRole("button", { name: "选周五" }))
  expect(await screen.findByText("界面已更新，请重新选择")).toBeVisible()
  expect(fetch).toHaveBeenCalledTimes(3)
  fireEvent.click(await screen.findByRole("button", { name: "选周六" }))
  expect(await screen.findByText(/邀请已失效/)).toBeVisible()
  expect(screen.queryByText("选周六")).toBeNull()
  expect(fetch.mock.calls.map(call => call[0])).toEqual([
    base + "surface", base + "action", base + "surface?version=3", base + "action", base + "surface?version=4",
  ])
  for (const [, options] of fetch.mock.calls) {
    expect(options).toMatchObject({ mode: "cors", credentials: "omit", redirect: "error", referrerPolicy: "no-referrer",
      headers: { Authorization: "Bearer " + token } })
  }
  expect(JSON.parse(fetch.mock.calls[3][1].body)).toMatchObject({
    version: 4, message: { action: { name: "choose", sourceComponentId: "root" } },
  })
})

it("错误链接不请求，网络故障后手动重试", async () => {
  const fetch = vi.fn().mockRejectedValueOnce(new TypeError("offline")).mockResolvedValueOnce(snapshot(1, "选择日期"))
  const invite = "https://table.example.org:8443/cc-stand/a2ui/#" + token
  vi.stubGlobal("fetch", fetch)
  const history = mount("#%ZZ")
  expect(await screen.findByRole("alert")).toHaveTextContent("对话输入框")
  expect(screen.queryByRole("textbox")).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
  history.push("/a2ui/join#" + encodeURIComponent(invite))
  fireEvent.click(await screen.findByRole("button", { name: "重试" }))
  expect(await screen.findByText("选择日期")).toBeVisible()
  expect(history.location.href).toBe("/a2ui/join#" + encodeURIComponent(invite))
  expect(fetch).toHaveBeenCalledTimes(2)
})

it("只识别签发的 HTTP(S) 地址，支持 IPv6", () => {
  expect(parseInvite("http://[::1]:9000/cc-stand/a2ui/#" + token)?.host).toBe("[::1]:9000")
  for (const raw of [url + "a", url.replace("http:", "file:"), url.replace("//", "//user@"),
    url.replace("a2ui/", "a2ui/?q=1"), url.replace("/cc-stand/", "/admin/../cc-stand/")]) {
    expect(parseInvite(raw)).toBeUndefined()
  }
})

it("桌面端第二次唤起时按新片段切换卡片", async () => {
  const fetch = vi.fn().mockImplementation(async (_url, init) =>
    snapshot(1, init.headers.Authorization.endsWith("A") ? "第一张" : "第二张"))
  vi.stubGlobal("fetch", fetch)
  const history = mount("#" + encodeURIComponent(url))
  await screen.findByText("第一张")
  history.push("/a2ui/join#" + encodeURIComponent(base + "#" + "B".repeat(32)))
  await screen.findByText("第二张")
  expect(screen.queryByText("第一张")).toBeNull()
})
