import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, expect, it, vi } from "vitest"
import { api, ApiError } from "@/api/client"
import { TooltipProvider } from "@/components/ui/tooltip"
import { copyToClipboard } from "@/lib/clipboard"
import { ShareSurface } from "./ShareSurface"

vi.mock("@/lib/clipboard", () => ({ copyToClipboard: vi.fn(async () => ({ ok: true, method: "clipboard" })) }))
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.mocked(copyToClipboard).mockClear() })

const preview = {
  version: 2, instance_id: "schedule", summary: "聚餐排期",
  messages: [{ version: "1.0", createSurface: { surfaceId: "plan", catalogId: "cc-stand",
    dataModel: { when: "周六上午" },
    components: [{ id: "root", component: "TextField", label: "聚餐时间", value: { "@path": "/when" } }] } }],
}
const info = { enabled: true, version: 2, public_paths: ["/when"], preview }
const url = "https://forms.example.org/cc-stand/a2ui/#" + "x".repeat(32)
const shared = { ...info, url, guest_id: "test" }
const path = "/api/ui/share?instance_id=schedule"

async function openShare() {
  render(<QueryClientProvider client={new QueryClient()}><TooltipProvider>
    <ShareSurface instanceID="schedule" />
  </TooltipProvider></QueryClientProvider>)
  fireEvent.click(screen.getByRole("button", { name: "分享" }))
  const dialog = screen.getByRole("dialog", { name: "分享卡片" })
  const note = await screen.findByRole("textbox", { name: "邀请语" })
  expect(note).toHaveValue("聚餐排期")
  expect(screen.getAllByRole("textbox")).toHaveLength(1)
  expect(dialog).not.toHaveTextContent(/预览|聚餐时间|周六上午|createSurface|components|公开字段|\/when|邀请正文|https:\/\//)
  expect(screen.queryByRole("button", { name: "预览" })).toBeNull()
  expect(screen.queryByRole("link")).toBeNull()
  return { note, copy: screen.getByRole("button", { name: "复制邀请" }) }
}

async function expectCopiedAndClosed(expected: string) {
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull())
  expect(vi.mocked(copyToClipboard).mock.calls.at(-1)?.[0]).toBe(expected)
}

it("首次复制时只提交版本和公开路径，保留邀请语换行并另起一行附链接，重开恢复卡名", async () => {
  vi.spyOn(api, "get").mockResolvedValueOnce(info).mockResolvedValue(shared)
  const create = vi.spyOn(api, "post").mockResolvedValue(shared)
  const { note, copy } = await openShare()
  const message = "周末一起聚餐吧！\n请选方便的时间。"
  fireEvent.change(note, { target: { value: message } })
  expect(create).not.toHaveBeenCalled()
  expect(copyToClipboard).not.toHaveBeenCalled()
  fireEvent.click(copy)
  await expectCopiedAndClosed(message + "\n" + url)
  expect(create).toHaveBeenCalledTimes(1)
  expect(create).toHaveBeenCalledWith(path, { version: 2, public_paths: ["/when"] })
  expect(copyToClipboard).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByRole("button", { name: "分享" }))
  expect(await screen.findByRole("textbox", { name: "邀请语" })).toHaveValue("聚餐排期")
})

it.each([
  ["聚餐排期", "聚餐排期\n" + url],
  ["", url],
])("已有邀请使用邀请语「%s」直接复制并关窗，不重复签发", async (value, expected) => {
  vi.spyOn(api, "get").mockResolvedValue(shared)
  const create = vi.spyOn(api, "post")
  const { note, copy } = await openShare()
  if (!value) fireEvent.change(note, { target: { value } })
  expect(copyToClipboard).not.toHaveBeenCalled()
  fireEvent.click(copy)
  await expectCopiedAndClosed(expected)
  expect(create).not.toHaveBeenCalled()
})

it("首次签发后剪贴板失败保留邀请语，重试复用原邀请", async () => {
  vi.spyOn(api, "get").mockResolvedValue(info)
  const create = vi.spyOn(api, "post").mockResolvedValue(shared)
  vi.mocked(copyToClipboard).mockResolvedValueOnce({ ok: false, method: "failed" })
  const { note, copy } = await openShare()
  fireEvent.change(note, { target: { value: "请周五前填写" } })
  fireEvent.click(copy)
  expect(await screen.findByText(/未能自动复制/)).toBeVisible()
  expect(screen.getByRole("textbox", { name: "邀请语" })).toHaveValue("请周五前填写")
  fireEvent.click(screen.getByRole("button", { name: "复制邀请" }))
  await expectCopiedAndClosed("请周五前填写\n" + url)
  expect(create).toHaveBeenCalledTimes(1)
  expect(copyToClipboard).toHaveBeenCalledTimes(2)
})

it.each([
  { edited: false, expected: "更新后的排期" },
  { edited: true, expected: "请选时间" },
])("版本冲突不自动复制，刷新后邀请语为「$expected」", async ({ edited, expected }) => {
  vi.spyOn(api, "get").mockResolvedValueOnce(info).mockResolvedValue({
    ...info, version: 3, preview: { ...preview, version: 3, summary: "更新后的排期" },
  })
  const message = "题面或公开字段已变化，请重新确认"
  const create = vi.spyOn(api, "post").mockRejectedValue(new ApiError(409, message))
  const { note, copy } = await openShare()
  if (edited) fireEvent.change(note, { target: { value: expected } })
  fireEvent.click(copy)
  expect(await screen.findByText(message)).toBeVisible()
  await waitFor(() => expect(screen.getByRole("button", { name: "复制邀请" })).toBeEnabled())
  expect(screen.getByRole("textbox", { name: "邀请语" })).toHaveValue(expected)
  expect(create).toHaveBeenCalledTimes(1)
  expect(copyToClipboard).not.toHaveBeenCalled()
})

it("撤销只删除邀请，保留卡片和重新分享的入口", async () => {
  vi.spyOn(api, "get").mockResolvedValueOnce(shared).mockResolvedValue(info)
  const revoke = vi.spyOn(api, "delete").mockResolvedValue({})
  await openShare()
  fireEvent.click(screen.getByRole("button", { name: "撤销邀请" }))
  expect(await screen.findByText(/邀请已撤销/)).toBeVisible()
  expect(revoke).toHaveBeenCalledTimes(1)
  expect(revoke).toHaveBeenCalledWith(path)
  await waitFor(() => expect(screen.queryByRole("button", { name: "撤销邀请" })).toBeNull())
  expect(screen.getByRole("button", { name: "复制邀请" })).toBeEnabled()
  expect(copyToClipboard).not.toHaveBeenCalled()
})
