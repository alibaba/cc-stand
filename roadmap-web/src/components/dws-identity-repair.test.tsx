import { cleanup, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"
import type { DWSStatusResponse } from "@/types/api"
import { DwsIdentityRepair, needsIdentityRepair } from "./dws-identity-repair"

const { mutate } = vi.hoisted(() => ({ mutate: vi.fn() }))
vi.mock("@/api/queries", () => ({ useOverrideSelf: () => ({ mutate, isPending: false }) }))
vi.mock("sonner", () => ({ toast: { success: vi.fn() } }))
afterEach(() => { cleanup(); mutate.mockReset() })

const status = {
  installed: true, authenticated: true, version_ok: true, self_ok: true,
  identity_profiles: [
    { profile: "", ready: true, source: "manual", message: "已使用保存的身份" },
    { profile: "corp-second", organization: "测试组织", ready: false, message: "已验证的 @我仍可触发，请补全账号身份。" },
  ],
} as DWSStatusResponse

describe("DWS identity repair", () => {
  it("offers a scoped fallback when only a secondary identity is missing", async () => {
    expect(needsIdentityRepair(status)).toBe(true)
    const user = userEvent.setup()
    const onSaved = vi.fn()
    render(<DwsIdentityRepair status={status} onSaved={onSaved} />)
    expect(screen.getByText(/已验证的 @我仍可触发/)).toBeInTheDocument()
    expect(screen.getByRole("combobox")).toHaveValue("corp-second")
    await user.type(screen.getByLabelText("openDingTalkId"), "PUBLIC_OPEN")
    await user.type(screen.getByLabelText("账号名称（可选）"), "公共账号")
    await user.click(screen.getByRole("button", { name: "直接保存" }))
    expect(mutate).toHaveBeenCalledWith({ profile: "corp-second", openId: "PUBLIC_OPEN", name: "公共账号" }, expect.any(Object))
    mutate.mock.calls[0][1].onSuccess({ openId: "PUBLIC_OPEN" })
    expect(onSaved).toHaveBeenCalledOnce()
  })

  it("keeps a failed save retryable and reports the error inside the form", async () => {
    const user = userEvent.setup()
    mutate.mockImplementation((_input, callbacks) => callbacks.onError(new Error("保存失败")))
    render(<DwsIdentityRepair status={status} />)
    await user.type(screen.getByLabelText("openDingTalkId"), "PUBLIC_OPEN")
    await user.click(screen.getByRole("button", { name: "直接保存" }))
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("保存失败"))
    expect(screen.getByLabelText("openDingTalkId")).toHaveValue("PUBLIC_OPEN")
  })

  it("does not treat a saved identity or an old CLI as needing manual repair", () => {
    expect(needsIdentityRepair({ ...status, identity_profiles: status.identity_profiles?.slice(0, 1) })).toBe(false)
    expect(needsIdentityRepair({ ...status, version_ok: false })).toBe(false)
  })
})
