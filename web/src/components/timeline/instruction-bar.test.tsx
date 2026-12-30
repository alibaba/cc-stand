import type { ReactNode } from "react"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { ApiError, api } from "@/api/client"
import type { CCRule } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"
import { InstructionBar } from "./message-bubble"

vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.mocked(errorToast).mockClear() })

const content = "监控还没回复的话先等，不用重复催问。\n收到实际反馈后再更新进展，保留已经确认的补贴和排期。"
const takeover: CCRule = {
  id: "cc_1", stand_id: "stand_own", folder: "产品群", takeover: true, state: "active",
  source: { kind: "conversation", ref: "a/b" }, when: { trigger_scope: "others", trigger_keywords: ["{me}"] },
  prompt: "先说结论。\n\n", boundary: { allowed_actions: ["reply"], send_policy: "auto" },
}

function mount() {
  const client = new QueryClient()
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
  render(<InstructionBar content={content} sender="你" at="2026-09-08T10:36:00+08:00" subscriptionId="a/b" />, { wrapper })
}

it("keeps the full input visible and appends it to the conversation's takeover CC only on request", async () => {
  const get = vi.spyOn(api, "get").mockResolvedValue({ cc: [takeover] })
  const put = vi.spyOn(api, "put").mockResolvedValue(takeover)
  mount()
  const body = screen.getByText(content, { normalizer: (text) => text })
  expect(body).toBeVisible()
  expect(body.parentElement).not.toContainElement(screen.getByText("你"))
  expect(screen.getByText("交给 Stand")).toBeVisible()
  expect(get).not.toHaveBeenCalled()
  expect(put).not.toHaveBeenCalled()

  fireEvent.click(screen.getByRole("button", { name: "存为要求" }))
  // 只动要求，触发条件和边界原样带回
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/cc/cc_1", { ...takeover, prompt: `先说结论。\n${content}` }))
  expect(get).toHaveBeenCalledWith("/api/cc?source_kind=conversation&source_ref=a%2Fb&takeover=true")
  expect(put).toHaveBeenCalledTimes(1)
  expect(await screen.findByText("已保存")).toBeVisible()
  expect(body).toBeVisible()
})

it("starts the requirement when the takeover CC has none", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ cc: [{ ...takeover, prompt: undefined }] })
  const put = vi.spyOn(api, "put").mockResolvedValue(takeover)
  mount()
  fireEvent.click(screen.getByRole("button", { name: "存为要求" }))
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/cc/cc_1", { ...takeover, prompt: content }))
})

it("reports a failed save and lets the user try again", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ cc: [takeover] })
  const put = vi.spyOn(api, "put").mockRejectedValue(new ApiError(400, "stand 不存在"))
  mount()
  fireEvent.click(screen.getByRole("button", { name: "存为要求" }))
  await waitFor(() => expect(errorToast).toHaveBeenCalledWith("保存失败：stand 不存在"))
  expect(screen.queryByText("已保存")).not.toBeInTheDocument()
  expect(screen.getByRole("button", { name: "存为要求" })).toBeEnabled()
  expect(put).toHaveBeenCalledTimes(1)
})
