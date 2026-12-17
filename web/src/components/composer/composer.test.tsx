import { act, cleanup, fireEvent, render, screen } from "@testing-library/react"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { ApiError } from "@/api/client"
import type { Subscription } from "@/types/api"
import { errorToast } from "@/lib/error-toast"
import { UnifiedComposer } from "./composer"

const { turn, direct } = vi.hoisted(() => ({
  turn: { mutate: vi.fn(), isPending: false }, direct: { mutate: vi.fn(), isPending: false },
}))
vi.mock("@/api/queries", () => ({ useStartAgentTurn: () => turn, useDirectSend: () => direct }))
vi.mock("./queued-messages", () => ({ QueuedMessages: () => null }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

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
afterEach(() => { cleanup(); vi.useRealTimers() })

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
