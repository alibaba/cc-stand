import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import { copyToClipboard } from "@/lib/clipboard"
import { ShareSurface } from "./ShareSurface"

vi.mock("@/lib/clipboard", () => ({ copyToClipboard: vi.fn(async () => ({ ok: true })) }))
afterEach(() => { cleanup(); vi.restoreAllMocks() })
const preview = {
  version: 2, instance_id: "schedule", summary: "聚餐排期",
  messages: [{ version: "1.0", createSurface: { surfaceId: "plan", catalogId: "cc-stand",
    components: [{ id: "root", component: "Text", text: "周六上午" }] } }],
}
const info = { enabled: true, version: 2, public_paths: ["/when"], preview }
const url = "https://forms.example.org/cc-stand/a2ui/#" + "x".repeat(32)
const path = "/api/ui/share?instance_id=schedule"

it("预览公开题面和绑定后才签发邀请，复制正文只含本卡，撤销不删除原实例", async () => {
  vi.spyOn(api, "get").mockResolvedValue(info)
  const create = vi.spyOn(api, "post").mockResolvedValue({ ...info, url, guest_id: "test" })
  const revoke = vi.spyOn(api, "delete").mockResolvedValue({})
  render(<QueryClientProvider client={new QueryClient()}><ShareSurface instanceID="schedule" /></QueryClientProvider>)
  fireEvent.click(screen.getByRole("button", { name: "分享" }))
  expect(await screen.findByText("周六上午")).toBeVisible()
  expect(screen.getByText("/when")).toBeVisible()
  expect(create).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole("button", { name: "确认分享" }))
  await waitFor(() => expect(create).toHaveBeenCalledWith(path, { version: 2, public_paths: ["/when"] }))
  fireEvent.click(await screen.findByRole("button", { name: "复制邀请" }))
  expect(copyToClipboard).toHaveBeenCalledWith(expect.stringContaining("聚餐排期"))
  expect(vi.mocked(copyToClipboard).mock.calls.at(-1)?.[0].split("\n").at(-1)).toBe(url)
  fireEvent.click(screen.getByRole("button", { name: "撤销邀请" }))
  await waitFor(() => expect(revoke).toHaveBeenCalledWith(path))
})
