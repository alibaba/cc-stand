import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import { afterEach, describe, expect, it, vi } from "vitest"
import { ReactionScopeControl } from "@/components/reaction-scope-control"

afterEach(cleanup)

describe("ReactionScopeControl", () => {
  it("is hidden for direct subscriptions", () => {
    const { container } = render(
      <ReactionScopeControl sourceType="user" onChange={vi.fn()} />,
    )
    expect(container).toBeEmptyDOMElement()
  })

  it("defaults groups to all triggered messages and saves mentions", () => {
    const onChange = vi.fn()
    render(<ReactionScopeControl sourceType="group" onChange={onChange} />)
    expect(screen.getByRole("radio", { name: "所有触发消息" })).toHaveAttribute(
      "aria-checked",
      "true",
    )
    fireEvent.click(screen.getByRole("radio", { name: "仅 @ 我" }))
    expect(onChange).toHaveBeenCalledWith("mentions")
  })

  it("omits the default value when switching back to triggered", () => {
    const onChange = vi.fn()
    render(
      <ReactionScopeControl
        sourceType="group"
        value="mentions"
        onChange={onChange}
      />,
    )
    fireEvent.click(screen.getByRole("radio", { name: "所有触发消息" }))
    expect(onChange).toHaveBeenCalledWith(undefined)
  })
})
