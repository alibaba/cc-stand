import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

const { updateConfigMutate } = vi.hoisted(() => ({ updateConfigMutate: vi.fn() }))

vi.mock("@/api/queries", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/api/queries")>()
  return {
    ...actual,
    useUpdateConfig: () => ({ mutate: updateConfigMutate, isPending: false }),
  }
})
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

import { queryKeys } from "@/api/queries"
import {
  recordConfigConflict,
  resetConfigVersion,
  resolveConfigConflict,
} from "@/api/config-occ"
import { ConfigConflictBanner } from "@/components/config-conflict-banner"
import type { Config } from "@/types/api"

function makeConfig(tag: string): Config {
  return {
    runtime: { tag },
    agents: {},
    platforms: {},
    subscriptions: [],
    notifications: {
      enabled: false,
      reply_sent: false,
      draft_ready: false,
      execution_done: false,
      failed: false,
      agent_notify: false,
    },
  }
}

function seedConflict() {
  recordConfigConflict({
    message: "配置已被其他页面修改",
    latest: makeConfig("server"),
    latestEtag: '"v9"',
    pending: makeConfig("draft"),
  })
}

function renderBanner() {
  const client = new QueryClient()
  const rendered = render(
    <QueryClientProvider client={client}>
      <ConfigConflictBanner />
    </QueryClientProvider>,
  )
  return { client, ...rendered }
}

describe("ConfigConflictBanner", () => {
  beforeEach(() => {
    resetConfigVersion()
    resolveConfigConflict()
    updateConfigMutate.mockReset()
  })
  afterEach(cleanup)

  it("renders nothing when there is no unresolved conflict", () => {
    const { container } = renderBanner()
    expect(container).toBeEmptyDOMElement()
  })

  it("keeps the draft and offers explicit resolution actions on conflict", () => {
    seedConflict()
    renderBanner()

    expect(screen.getByRole("alert")).toHaveTextContent("配置保存冲突")
    expect(screen.getByRole("alert")).toHaveTextContent("本地草稿已保留")
    expect(screen.getByRole("button", { name: "查看最新配置" })).toBeEnabled()
    expect(screen.getByRole("button", { name: "采用最新配置" })).toBeEnabled()
    expect(screen.getByRole("button", { name: "保留草稿并重新保存" })).toBeEnabled()
  })

  it("adopting the latest config writes it into the cache and clears the banner", async () => {
    const user = userEvent.setup()
    seedConflict()
    const { client } = renderBanner()

    await user.click(screen.getByRole("button", { name: "采用最新配置" }))

    expect(client.getQueryData(queryKeys.config)).toEqual(makeConfig("server"))
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
  })

  it("reapplying the draft resubmits the pending config and clears the banner", async () => {
    const user = userEvent.setup()
    seedConflict()
    renderBanner()

    await user.click(screen.getByRole("button", { name: "保留草稿并重新保存" }))

    expect(updateConfigMutate).toHaveBeenCalledWith(makeConfig("draft"), expect.any(Object))
    expect(screen.queryByRole("alert")).not.toBeInTheDocument()
  })

  it("shows the latest server config in a dialog before adopting", async () => {
    const user = userEvent.setup()
    seedConflict()
    renderBanner()

    await user.click(screen.getByRole("button", { name: "查看最新配置" }))

    const dialog = screen.getByRole("dialog")
    expect(dialog).toHaveTextContent("服务端最新配置")
    expect(dialog).toHaveTextContent('"server"')

    await user.click(within(dialog).getByText("关闭"))
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument()
    // 仅查看不裁决：横幅保持显示，草稿仍在
    expect(screen.getByRole("alert")).toBeInTheDocument()
  })
})
