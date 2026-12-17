import type { ReactNode } from "react"
import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { TooltipProvider } from "@/components/ui/tooltip"

const { toastError, copyToClipboard } = vi.hoisted(() => ({
  toastError: vi.fn(),
  copyToClipboard: vi.fn(),
}))

vi.mock("sonner", () => ({
  toast: { error: toastError },
}))

vi.mock("@/lib/clipboard", () => ({ copyToClipboard }))

import { errorToast } from "@/lib/error-toast"

describe("errorToast", () => {
  beforeEach(() => {
    toastError.mockReset()
    copyToClipboard.mockReset()
    copyToClipboard.mockResolvedValue({ method: "clipboard", ok: true })
  })

  afterEach(cleanup)

  it("adds the shared full-error copy action to error toasts", async () => {
    const user = userEvent.setup()
    errorToast("API 失败\n完整 JSON")

    expect(toastError.mock.calls[0][0]).toBe("API 失败\n完整 JSON")
    const content = toastError.mock.calls[0][1].action as ReactNode
    render(<TooltipProvider>{content}</TooltipProvider>)
    await user.click(screen.getByRole("button", { name: "复制完整错误" }))

    expect(copyToClipboard).toHaveBeenCalledWith("API 失败\n完整 JSON", { showToast: false })
  })
})
