import { cleanup, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { TooltipProvider } from "@/components/ui/tooltip"
import { CopyableError, ErrorCopyButton } from "@/components/ui/copyable-error"

const { copyToClipboard } = vi.hoisted(() => ({ copyToClipboard: vi.fn() }))

vi.mock("@/lib/clipboard", () => ({ copyToClipboard }))

beforeEach(() => {
  copyToClipboard.mockReset()
  copyToClipboard.mockResolvedValue({ method: "clipboard", ok: true })
})

afterEach(cleanup)

function renderWithTooltip(node: React.ReactNode) {
  return render(<TooltipProvider>{node}</TooltipProvider>)
}

describe("ErrorCopyButton", () => {
  it("supports keyboard activation and exposes the unified accessible name", async () => {
    const user = userEvent.setup()
    renderWithTooltip(<ErrorCopyButton copyText={"完整错误\nstack line"} />)

    await user.tab()
    expect(screen.getByRole("button", { name: "复制完整错误" })).toHaveFocus()
    await user.keyboard("{Enter}")

    await waitFor(() =>
      expect(copyToClipboard).toHaveBeenCalledWith("完整错误\nstack line", { showToast: false }),
    )
    expect(await screen.findByText("已复制")).toBeInTheDocument()
  })

  it("shows consistent failure feedback", async () => {
    const user = userEvent.setup()
    copyToClipboard.mockResolvedValue({ method: "failed", ok: false })
    renderWithTooltip(<ErrorCopyButton copyText="无法复制的错误" />)

    await user.click(screen.getByRole("button", { name: "复制完整错误" }))

    expect(await screen.findByText("复制失败，请手动复制")).toBeInTheDocument()
  })
})

describe("CopyableError", () => {
  it("copies the full raw error instead of the truncated display", async () => {
    const user = userEvent.setup()
    renderWithTooltip(
      <CopyableError copyText={"第一行\n第二行\n完整堆栈"}>
        第一行…
      </CopyableError>,
    )

    await user.click(screen.getByRole("button", { name: "复制完整错误" }))

    await waitFor(() =>
      expect(copyToClipboard).toHaveBeenCalledWith("第一行\n第二行\n完整堆栈", { showToast: false }),
    )
  })

  it("constrains long unbroken errors inside the error region", () => {
    const longError = `https://example.test/${"a".repeat(500)}`
    const { container } = renderWithTooltip(
      <CopyableError copyText={longError}>{longError}</CopyableError>,
    )

    const content = container.querySelector('[data-copyable-error-content=""]')
    expect(content).toHaveClass(
      "min-w-0",
      "max-w-full",
      "[overflow-wrap:anywhere]!",
      "[&_*]:min-w-0",
      "[&_*]:[overflow-wrap:anywhere]!",
    )
  })
})
