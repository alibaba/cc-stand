import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, it, vi } from "vitest"
import { InstructionBar, MyBubble, TheirBubble } from "./message-bubble"

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it("copies only the message body and omits image-only messages", async () => {
  const user = userEvent.setup()
  const marker = "[图片消息](mediaId=synthetic)"
  render(<QueryClientProvider client={new QueryClient()}>
    <TheirBubble message={{
      id: "m1", open_message_id: "m1", sender: "联系人",
      content: "第一行\n第二行" + marker, quoted_message: { content: "原消息" },
    }} annotation={<span>无需回复</span>} />
    <MyBubble content={"  收到\n"} sender="你" viaAgent />
    <InstructionBar sender="你" content="检查进度" />
    <MyBubble content={marker} attachments={[{ kind: "image", local_path: "test.png" }]} />
  </QueryClientProvider>)

  const buttons = screen.getAllByRole("button", { name: "复制消息" })
  expect(buttons).toHaveLength(3)
  for (const [index, body] of ["第一行\n第二行", "  收到\n", "检查进度"].entries()) {
    await user.click(buttons[index])
    expect(await navigator.clipboard.readText()).toBe(body)
  }
})

const url = "http://192.168.5.3:8431/cc-stand/a2ui/#1234567890abcdef1234567890abcdef"

it("收到的邀请在进入可见区域后直接展示共享界面，保留复制和在本机单独打开入口", async () => {
  userEvent.setup()
  let observe!: (entries: { isIntersecting: boolean }[]) => void
  vi.stubGlobal("IntersectionObserver", class {
    constructor(listener: typeof observe) { observe = listener }
    observe() {}
    disconnect() {}
  })
  const fetch = vi.fn(async () => Response.json({
    version: 1, summary: "日程",
    messages: [{ version: "1.0", createSurface: { surfaceId: "plan", catalogId: "cc-stand",
      components: [{ id: "root", component: "Text", text: "周五例会" }] } }],
  }))
  vi.stubGlobal("fetch", fetch)
  render(<TheirBubble message={{ id: "m", open_message_id: "m", content: "请加入 " + url + "。" }} />)
  expect(screen.getByText("外部共享")).toBeVisible()
  expect(screen.getByText("192.168.5.3:8431")).toBeVisible()
  const more = screen.getByRole("button", { name: "更多" })
  expect(more).toHaveAttribute("aria-expanded", "false")
  fireEvent.keyDown(more, { key: "ArrowDown" })
  const copy = screen.getByRole("menuitem", { name: "复制邀请链接" })
  expect(copy).toHaveFocus()
  fireEvent.keyDown(copy, { key: "ArrowDown" })
  const link = screen.getByRole("menuitem", { name: "单独打开" })
  expect(link).toHaveFocus()
  expect(link).toHaveAttribute("href", "/a2ui/join#" + encodeURIComponent(url))
  expect(link).toHaveAttribute("rel", "noreferrer")
  fireEvent.keyDown(link, { key: "Escape" })
  expect(more).toHaveFocus()
  expect(screen.queryByRole("menu")).toBeNull()
  fireEvent.click(more)
  fireEvent.click(screen.getByRole("menuitem", { name: "复制邀请链接" }))
  expect(await navigator.clipboard.readText()).toBe(url)
  expect(fetch).not.toHaveBeenCalled()
  act(() => observe([{ isIntersecting: true }]))
  expect(await screen.findByText("周五例会")).toBeVisible()
  expect(fetch).toHaveBeenCalledTimes(1)
  fireEvent.click(more)
  fireEvent.click(screen.getByText("退出共享"))
  expect(screen.queryByText("周五例会")).toBeNull()
  fireEvent.click(screen.getByText("重新加入"))
  expect(await screen.findByText("周五例会")).toBeVisible()
})

it("自己发送、代发和自己的回显都不占用访客席位", () => {
  const fetch = vi.fn()
  vi.stubGlobal("fetch", fetch)
  render(<>
    <MyBubble content={url} />
    <MyBubble content={url} viaAgent />
    <TheirBubble message={{ id: "m", open_message_id: "m", is_self: true, content: url }} />
  </>)
  expect(screen.getAllByRole("link")).toHaveLength(3)
  expect(screen.queryByText("外部共享")).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
})

it("保留普通消息和不完整邀请的原文", () => {
  const content = "https://example.com/cc-stand/a2ui/#invalid"
  render(<MyBubble content={content} />)
  expect(screen.getByText(content)).toBeInTheDocument()
  expect(screen.queryByRole("link")).toBeNull()
})

it("多条邀请按原文顺序独立展示，不跟随引用和多余的片段参数", async () => {
  const first = "https://first.example.org/cc-stand/a2ui/#" + "f".repeat(32)
  const second = "https://second.example.org/cc-stand/a2ui/#" + "s".repeat(32)
  const fetch = vi.fn(async (url: string) => {
    if (url.includes("first")) throw new TypeError("offline")
    return Response.json({ version: 1, summary: "第二场", messages: [{ version: "1.0", createSurface: {
      surfaceId: "plan", catalogId: "cc-stand", components: [{ id: "root", component: "Text", text: "正常内容" }],
    } }] })
  })
  vi.stubGlobal("fetch", fetch)
  const { container } = render(<TheirBubble message={{ id: "m", open_message_id: "m", quoted_message: { content: url },
    content: "前文 " + first + " 中间 " + second + " 后文 " + url + "?x=1" }} />)
  expect(await screen.findByText("正常内容")).toBeVisible()
  expect(container.textContent).toMatch(/前文.*first.example.org.*中间.*second.example.org.*后文/)
  expect(fetch).toHaveBeenCalledTimes(2)
})
