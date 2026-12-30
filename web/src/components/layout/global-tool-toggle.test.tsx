import * as React from "react"
import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"

const { useVersionStatus } = vi.hoisted(() => ({ useVersionStatus: vi.fn() }))
vi.mock("@/api/queries", () => ({ useVersionStatus }))
vi.mock("@/routes/settings", () => ({
  SettingsPage: ({ initialSection }: { initialSection?: string }) => <p>设置页：{initialSection ?? "默认"}</p>,
}))

import { GlobalTools, type GlobalToolSelection } from "./global-tool-toggle"

function Harness({ onChange }: { onChange?: (active: GlobalToolSelection | null) => void }) {
  const [active, setActive] = React.useState<GlobalToolSelection | null>(null)
  return <GlobalTools active={active} onChange={(next) => { onChange?.(next); setActive(next) }} />
}

const tools = () => within(screen.getByRole("navigation", { name: "全局工具" }))

describe("GlobalTools", () => {
  afterEach(cleanup)

  it("only offers 全局设置, without 用量", async () => {
    useVersionStatus.mockReturnValue({ data: { has_update: false } })
    const user = userEvent.setup()
    render(<Harness />)

    expect(tools().getAllByRole("button").map((button) => button.getAttribute("aria-label"))).toEqual(["打开全局设置"])
    expect(screen.queryByRole("button", { name: /用量/ })).not.toBeInTheDocument()

    await user.click(tools().getByRole("button", { name: "打开全局设置" }))
    const dialog = screen.getByRole("dialog", { name: "全局设置" })
    expect(within(dialog).getByText("设置页：默认")).toBeInTheDocument()
    expect(tools().getByRole("button", { name: "关闭全局设置" })).toHaveAttribute("aria-expanded", "true")

    await user.click(tools().getByRole("button", { name: "关闭全局设置" }))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
  })

  it("turns the settings button into the update entry and opens 关于 when a new version is available", async () => {
    useVersionStatus.mockReturnValue({ data: { has_update: true, latest_version: "v2.3.1" } })
    const onChange = vi.fn()
    const user = userEvent.setup()
    render(<Harness onChange={onChange} />)

    const button = tools().getByRole("button", { name: "打开全局设置" })
    expect(button).toHaveAttribute("title", "更新到 v2.3.1")
    await user.click(button)

    expect(onChange).toHaveBeenCalledExactlyOnceWith({ id: "settings", section: "about", trigger: button })
    expect(within(screen.getByRole("dialog", { name: "全局设置" })).getByText("设置页：about")).toBeInTheDocument()
  })
})
