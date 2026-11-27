import { act, cleanup, render, screen } from "@testing-library/react"
import { afterEach, describe, expect, it, vi } from "vitest"
import { DwsRepairProgress } from "@/components/dws-repair-progress"

describe("DwsRepairProgress", () => {
  afterEach(() => {
    vi.useRealTimers()
    cleanup()
  })

  it("shows honest upgrade steps and elapsed time without claiming completion", () => {
    vi.useFakeTimers()
    render(
      <DwsRepairProgress
        status={{
          installed: true,
          bin: "/tmp/dws",
          authenticated: true,
          version_ok: false,
          minimum_version: "1.0.55",
          self_ok: false,
          install_command: "install",
          login_command: "login",
        }}
      />,
    )

    expect(screen.getByText("正在升级并修复 DWS")).toBeInTheDocument()
    expect(screen.getByText("下载新版 DWS 实二进制并检查版本")).toBeInTheDocument()
    expect(screen.getByText("复检登录身份、人员搜索和消息拉取")).toBeInTheDocument()
    expect(screen.getByText(/已用时 0 秒/)).toBeInTheDocument()

    act(() => vi.advanceTimersByTime(3000))
    expect(screen.getByText(/已用时 3 秒/)).toBeInTheDocument()
    expect(screen.queryByText(/已完成/)).not.toBeInTheDocument()
  })
})
