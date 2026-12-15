import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, describe, expect, it } from "vitest"
import { TooltipProvider } from "@/components/ui/tooltip"
import { SubscriptionName } from "@/components/subscription-name"

afterEach(cleanup)

function renderWithTooltip(node: React.ReactNode) {
  return render(<TooltipProvider>{node}</TooltipProvider>)
}

// Radix Tooltip only opens on pointer movement, not on the more limited event
// set userEvent.hover() dispatches in jsdom, so we drive it with fireEvent
// directly (mirrors how a real mouse hover sequence arrives).
async function hover(target: Element) {
  fireEvent.pointerMove(target)
  fireEvent.pointerEnter(target)
  fireEvent.mouseMove(target)
  fireEvent.mouseEnter(target)
  await waitFor(() => expect(screen.getByRole("tooltip")).toBeInTheDocument())
}

describe("SubscriptionName", () => {
  it("wraps a short name (<=20 chars) in a tooltip so CSS truncation in narrow containers still has a fallback", async () => {
    const shortName = "短群名"
    renderWithTooltip(<SubscriptionName name={shortName} />)

    await hover(screen.getByText(shortName))

    expect(screen.getByRole("tooltip")).toHaveTextContent(shortName)
  })

  it("wraps a long name (>20 chars) in a tooltip", async () => {
    const longName = "这是一个非常非常非常长的群聊名称用于测试Tooltip"
    renderWithTooltip(<SubscriptionName name={longName} />)

    await hover(screen.getByText(longName))

    expect(screen.getByRole("tooltip")).toHaveTextContent(longName)
  })
})
