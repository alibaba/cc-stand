import { useState } from "react"
import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it } from "vitest"
import { SendPolicyFilter } from "@/components/send-policy-filter"
import type { SendPolicyFilter as Policy } from "@/lib/labels"

afterEach(cleanup)

function Filter({ compact = false, disabled = false }: { compact?: boolean; disabled?: boolean }) {
  const [value, setValue] = useState<Policy>("all")
  return <SendPolicyFilter value={value} onChange={setValue} compact={compact} disabled={disabled} counts={{ all: 3, approval: 2, auto: 1 }} />
}

describe("SendPolicyFilter", () => {
  it("supports native keyboard navigation between policies", async () => {
    const user = userEvent.setup()
    render(<Filter />)
    await user.tab()
    expect(screen.getByRole("radio", { name: /全部策略/ })).toHaveFocus()
    await user.keyboard("{ArrowRight}")
    expect(screen.getByRole("radio", { name: /请求批准/ })).toBeChecked()
    await user.keyboard("{ArrowRight}")
    expect(screen.getByRole("radio", { name: /替我审批/ })).toBeChecked()
    expect(screen.getByRole("radio", { name: /请求批准/ })).not.toBeChecked()
  })

  it("provides the same choices in the compact subscription control", async () => {
    const user = userEvent.setup()
    render(<Filter compact />)
    const select = screen.getByRole("combobox", { name: "发送策略筛选" })
    await user.selectOptions(select, "always")
    expect(select).toHaveValue("always")
    expect(screen.getAllByRole("option")).toHaveLength(4)
  })

  it("does not change filters while disabled", async () => {
    const user = userEvent.setup()
    render(<Filter disabled />)
    await user.click(screen.getByRole("radio", { name: /请求批准/ }))
    expect(screen.getByRole("radio", { name: /全部策略/ })).toBeChecked()
  })
})
