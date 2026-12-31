import { act, cleanup, fireEvent, render, screen } from "@testing-library/react"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { ApiError } from "@/api/client"
import type { InboxItem, Subscription } from "@/types/api"
import { errorToast } from "@/lib/error-toast"
import { UnifiedComposer } from "./composer"

const { turn, direct } = vi.hoisted(() => ({
  turn: { mutate: vi.fn(), isPending: false }, direct: { mutate: vi.fn(), isPending: false },
}))
vi.mock("@/api/queries", () => ({ useStartAgentTurn: () => turn, useDirectSend: () => direct }))
vi.mock("./queued-messages", () => ({ QueuedMessages: () => null }))
vi.mock("@/stand/chat", () => ({ useSendStandChat: () => turn }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))
vi.mock("sonner", () => ({ toast: { success: vi.fn() } }))

const sub = { id: "test", name: "测试订阅" } as Subscription
const image = () => new File(["synthetic-image"], "截图.png", { type: "image/png" })
const view = (subscription = sub) => <UnifiedComposer subscription={subscription} activeItem={null} />
const input = () => screen.getByRole("textbox", { name: "交给 Stand 或直发" })
function paste(file = image()) {
  fireEvent.paste(input(), { clipboardData: { items: [{ kind: "file", getAsFile: () => file }] } })
  return file
}

beforeEach(() => {
  vi.clearAllMocks()
  turn.isPending = false
  direct.isPending = false
  URL.createObjectURL = vi.fn(() => "blob:synthetic-image")
  URL.revokeObjectURL = vi.fn()
})
afterEach(() => { cleanup(); vi.useRealTimers(); vi.unstubAllGlobals() })

const invitation = "https://forms.example.org:8443/cc-stand/a2ui/#" + "A".repeat(32)

it.each(["Stand", "钉钉"])("%s 输入框仅在点击后原地打开邀请，保留草稿和发送快捷键", async channel => {
  const fetch = vi.fn().mockResolvedValue(Response.json({}, { status: 410 }))
  vi.stubGlobal("fetch", fetch)
  const before = location.href
  render(channel === "Stand" ? <UnifiedComposer stand={{ id: "room", name: "测试" }} activeItem={null} /> : view())
  const field = screen.getByRole("textbox")
  const text = channel === "Stand" ? invitation : "周末排期\n请用能访问分享地址的电脑打开，分享人需保持在线。\n" + invitation.replace("AAA", "BBB")
  fireEvent.change(field, { target: { value: text } })
  expect(screen.getByText("来自 forms.example.org:8443")).toBeVisible()
  expect(fetch).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole("button", { name: "打开邀请" }))
  expect(screen.getByRole("dialog", { name: "收到的邀请" })).toBeVisible()
  expect(await screen.findByText(/邀请已失效/)).toBeVisible()
  expect(fetch).toHaveBeenCalledWith("https://forms.example.org:8443/cc-stand/a2ui/surface", expect.anything())
  fireEvent.click(screen.getByRole("button", { name: "更多" }))
  fireEvent.keyDown(screen.getByRole("menuitem", { name: "复制邀请链接" }), { key: "Escape" })
  expect(screen.queryByRole("menu")).toBeNull()
  expect(screen.getByRole("dialog")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "关闭" }))
  expect(location.href).toBe(before)
  expect(field).toHaveValue(text)
  expect(turn.mutate).not.toHaveBeenCalled()
  expect(direct.mutate).not.toHaveBeenCalled()
  fireEvent.keyDown(field, { key: "Enter" })
  expect(turn.mutate).toHaveBeenCalledWith(text, expect.anything())
})

it("不为残缺、嵌入其他网址或多条邀请显示入口，仍可直发原文", () => {
  vi.useFakeTimers()
  render(view())
  for (const value of ["普通消息", invitation.slice(0, -1), invitation + "a", "https://example.org/?url=" + invitation,
    invitation + "\n" + invitation, invitation + "，" + invitation.replace("forms", "other")]) {
    fireEvent.change(input(), { target: { value } })
    expect(screen.queryByText("打开邀请")).toBeNull()
  }
  const value = "请查收：" + invitation + "。"
  fireEvent.change(input(), { target: { value } })
  expect(screen.getByText("打开邀请")).toBeVisible()
  fireEvent.keyDown(input(), { key: "Enter", ctrlKey: true })
  act(() => { vi.advanceTimersByTime(1500) })
  expect(direct.mutate).toHaveBeenCalledWith(value, expect.anything())
})

it("pastes, previews, removes and submits an image without text only to Agent", () => {
  render(view())
  expect(screen.getByRole("button", { name: "交给 Stand" })).toBeDisabled()
  const file = paste()
  expect(screen.getByRole("img", { name: file.name })).toBeVisible()
  expect(screen.getByRole("button", { name: "交给 Stand" })).toBeEnabled()
  expect(screen.getByText(/直发会发送为文件附件/)).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "删除图片 1" }))
  expect(screen.queryByRole("img")).not.toBeInTheDocument()
  expect(URL.revokeObjectURL).toHaveBeenCalled()
  paste(file)
  fireEvent.keyDown(input(), { key: "Enter" })
  expect(turn.mutate).toHaveBeenCalledWith({ content: "", images: [file] }, expect.any(Object))
  expect(direct.mutate).not.toHaveBeenCalled()
})

it("selects files and preserves images and text after submission failure", () => {
  render(view())
  const file = image()
  fireEvent.change(screen.getByLabelText("选择图片"), { target: { files: [file] } })
  fireEvent.change(input(), { target: { value: "分析这个截图" } })
  fireEvent.click(screen.getByRole("button", { name: "交给 Stand" }))
  const callbacks = turn.mutate.mock.calls[0][1]
  act(() => callbacks.onError(new Error("synthetic failure")))
  expect(input()).toHaveValue("分析这个截图")
  expect(screen.getByRole("img", { name: file.name })).toBeVisible()
  act(() => callbacks.onSuccess())
  expect(input()).toHaveValue("")
  expect(screen.queryByRole("img")).not.toBeInTheDocument()
})

it("retains the undo window for direct images and does not upload until it expires", () => {
  vi.useFakeTimers()
  render(view())
  const file = paste()
  fireEvent.keyDown(input(), { key: "Enter", metaKey: true })
  expect(screen.getByRole("status")).toHaveTextContent("1 张图片（文件附件）")
  expect(direct.mutate).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole("button", { name: "撤销" }))
  act(() => vi.advanceTimersByTime(2000))
  expect(direct.mutate).not.toHaveBeenCalled()
  expect(screen.getByRole("img", { name: file.name })).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: "直发对方" }))
  act(() => vi.advanceTimersByTime(1500))
  expect(direct.mutate).toHaveBeenCalledWith({ content: "", images: [file] }, expect.any(Object))
  const callbacks = direct.mutate.mock.calls[0][1]
  act(() => { callbacks.onError(new ApiError(409, "核对原记录", { accepted: true })); callbacks.onSettled() })
  expect(screen.queryByRole("img")).not.toBeInTheDocument()
  expect(screen.getByRole("button", { name: "直发对方" })).toBeDisabled()
})

it("clears preview URLs and cancels unsent direct images when switching subscription", () => {
  vi.useFakeTimers()
  const mounted = render(view())
  paste()
  fireEvent.click(screen.getByRole("button", { name: "直发对方" }))
  mounted.rerender(view({ ...sub, id: "other" }))
  act(() => vi.advanceTimersByTime(2000))
  expect(direct.mutate).not.toHaveBeenCalled()
  expect(screen.queryByRole("img")).not.toBeInTheDocument()
  expect(URL.revokeObjectURL).toHaveBeenCalled()
})

it("rejects unsupported, oversized and excess images while retaining the draft", () => {
  render(view())
  fireEvent.change(input(), { target: { value: "草稿" } })
  paste(new File(["svg"], "vector.svg", { type: "image/svg+xml" }))
  expect(errorToast).toHaveBeenCalledWith(expect.stringContaining("PNG"))
  const large = image()
  Object.defineProperty(large, "size", { value: 10 * 1024 * 1024 + 1 })
  paste(large)
  expect(errorToast).toHaveBeenCalledWith(expect.stringContaining("10 MiB"))
  fireEvent.change(screen.getByLabelText("选择图片"), { target: { files: Array.from({ length: 7 }, image) } })
  expect(errorToast).toHaveBeenCalledWith(expect.stringContaining("6 张"))
  expect(input()).toHaveValue("草稿")
  expect(screen.queryByRole("img")).not.toBeInTheDocument()
  expect(turn.mutate).not.toHaveBeenCalled()
})

it("leaves ordinary text paste to the browser and freezes editing while sending", () => {
  const mounted = render(view())
  expect(fireEvent.paste(input(), { clipboardData: { items: [{ kind: "string" }] } })).toBe(true)
  turn.isPending = true
  mounted.rerender(view())
  expect(input()).toBeDisabled()
  expect(screen.getByRole("button", { name: "添加图片" })).toBeDisabled()
  expect(screen.getByRole("button", { name: "交给 Stand" })).toBeDisabled()
})

const tasks: { id: string; summary: string }[] = []
afterEach(() => { tasks.length = 0 })

vi.mock("@/api/stands", () => ({
  useStands: () => ({ stands: [{ id: "qa", name: "日程" }] }),
  useConversationCC: () => ({ stacked: ["会议安排", "活动邀请"].map((folder, index) => ({
    source: { ref: "test" }, id: "cc" + index, stand_id: "qa", folder, state: index && !tasks[index] ? "paused" : "active", binding_version: "v1", active_task: tasks[index],
  })) }),
}))

it("点名仅绑定这一次交办，按 CC 选择且禁用直发", () => {
  render(view())
  fireEvent.input(input(), { target: { value: "@" }, inputType: "insertText", data: "@" })
  fireEvent.keyDown(input(), { key: "ArrowDown" })
  expect(screen.getByRole("button", { name: /日程.*2 条 CC/ })).toHaveFocus()
  fireEvent.click(screen.getByRole("button", { name: /日程.*2 条 CC/ }))
  expect(screen.getByRole("button", { name: /已暂停/ })).toBeDisabled()
  fireEvent.click(screen.getByRole("button", { name: /会议安排/ }))
  expect(input()).toHaveValue("")
  fireEvent.change(input(), { target: { value: "看一下" } })
  expect(screen.queryByRole("button", { name: "直发对方" })).not.toBeInTheDocument()
  expect(screen.getByRole("button", { name: /交给 .*日程/ })).toBeEnabled()
  fireEvent.keyDown(input(), { key: "Enter", metaKey: true })
  expect(screen.queryByText(/即将直发/)).not.toBeInTheDocument()
  fireEvent.keyDown(input(), { key: "Enter" })
  expect(turn.mutate).toHaveBeenCalledWith({ content: "看一下", target: { cc_id: "cc0", stand_id: "qa", binding_version: "v1" } }, expect.any(Object))
  act(() => turn.mutate.mock.calls[0][1].onSuccess())
  expect(screen.queryByText(/@日程/)).not.toBeInTheDocument()
  fireEvent.change(input(), { target: { value: "@日程 这是普通文本" } })
  fireEvent.keyDown(input(), { key: "Enter" })
  expect(turn.mutate).toHaveBeenLastCalledWith("@日程 这是普通文本", expect.any(Object))
})

it.each([
  { receipt: { status: "superseded", steered_to: "second" }, message: "已补充到当前任务" },
  { receipt: { status: "queued" }, message: "已加入队列" },
])("同一个 Stand 有多项任务，点名后按所选任务的回执提示「$message」", ({ receipt, message }) => {
  tasks.push({ id: "first", summary: "确认时间" }, { id: "second", summary: "确认名单" })
  render(view())
  fireEvent.click(screen.getByRole("button", { name: "@Stand" }))
  fireEvent.click(screen.getByRole("button", { name: /日程.*2 条 CC/ }))
  expect(screen.getByText("处理中 · 确认时间")).toBeVisible()
  fireEvent.click(screen.getByRole("button", { name: /确认名单/ }))
  expect(screen.getByRole("button", { name: "移除指定 Stand" })).toHaveTextContent("确认名单")
  expect(input()).toHaveAttribute("placeholder", "补充当前任务…")
  fireEvent.change(input(), { target: { value: "加一位" } })
  fireEvent.keyDown(input(), { key: "Enter" })
  expect(turn.mutate).toHaveBeenCalledWith({
    content: "加一位", target: { cc_id: "cc1", stand_id: "qa", binding_version: "v1", task_id: "second" },
  }, expect.any(Object))
  act(() => turn.mutate.mock.calls[0][1].onSuccess({ ...receipt, console_target_task_id: "second" }))
  expect(toast.success).toHaveBeenCalledWith(message)
})

it("默认 Stand 忙时自动补充，点名空闲的其他 CC 不提示排队", () => {
  render(<UnifiedComposer subscription={sub} activeItem={{ id: "active" } as InboxItem} />)
  fireEvent.change(input(), { target: { value: "补充" } })
  fireEvent.keyDown(input(), { key: "Enter" })
  act(() => turn.mutate.mock.calls[0][1].onSuccess({ status: "superseded", steered_to: "active" }))
  expect(toast.success).toHaveBeenCalledWith("已补充到当前任务")

  fireEvent.click(screen.getByRole("button", { name: "@Stand" }))
  fireEvent.click(screen.getByRole("button", { name: /日程.*2 条 CC/ }))
  fireEvent.click(screen.getByRole("button", { name: /会议安排/ }))
  expect(input()).toHaveAttribute("placeholder", "交给指定的 Stand")
  fireEvent.change(input(), { target: { value: "新任务" } })
  fireEvent.keyDown(input(), { key: "Enter" })
  act(() => turn.mutate.mock.calls[1][1].onSuccess({ status: "queued" }))
  expect(toast.success).toHaveBeenLastCalledWith("已交给 Stand")
})

it("切走对话清空点名，独立 Stand 不提供选人", () => {
  const { rerender } = render(view())
  fireEvent.click(screen.getByRole("button", { name: "@Stand" }))
  fireEvent.click(screen.getByRole("button", { name: /日程.*2 条 CC/ }))
  fireEvent.click(screen.getByRole("button", { name: /会议安排/ }))
  expect(screen.getByText(/@日程/)).toBeVisible()
  rerender(view({ ...sub, id: "different" }))
  expect(screen.queryByText(/@日程/)).not.toBeInTheDocument()
  rerender(<UnifiedComposer subscription={sub} activeItem={null} agentOnly />)
  expect(screen.queryByRole("button", { name: "@Stand" })).not.toBeInTheDocument()
})

it("独立 Stand 与联系人使用相同的输入区尺寸和底部留白", () => {
  const { container, rerender } = render(view())
  const dimensions = () => {
    const box = screen.getByRole("textbox")
    return [container.firstElementChild?.className, box.getAttribute("rows"), box.className]
  }
  const chat = dimensions()
  rerender(<UnifiedComposer stand={{ id: "s1", name: "助手" }} activeItem={null} />)
  expect(dimensions()).toEqual(chat)
})

it("和 Stand 对话时只有发送：没有 @ 和直发，话发给这个 Stand", () => {
  render(<UnifiedComposer stand={{ id: "s1", name: "评审助手" }} activeItem={null} />)
  const box = screen.getByRole("textbox", { name: "发送" })
  expect(box).toHaveAttribute("placeholder", "给评审助手发消息…")
  expect(screen.queryByRole("button", { name: "直发对方" })).not.toBeInTheDocument()
  expect(screen.queryByRole("button", { name: "@Stand" })).not.toBeInTheDocument()
  fireEvent.change(box, { target: { value: "看下这个" } })
  fireEvent.keyDown(box, { key: "Enter" })
  expect(turn.mutate).toHaveBeenCalledWith("看下这个", expect.anything())
})
