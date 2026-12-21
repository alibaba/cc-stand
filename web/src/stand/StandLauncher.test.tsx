import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { PluginEntry } from "./plugins"
import { StandLauncher } from "./StandLauncher"
import { usePluginOverlayStore } from "./plugin-ui"

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to, ...rest }: { children: React.ReactNode; to: string }) => (
    <a href={to} {...rest}>{children}</a>
  ),
}))

const pendingLocalPlugin: PluginEntry = {
  id: "ding-approvals",
  name: "钉钉审批同步",
  version: "1.0.0",
  summary: "读取个人审批列表",
  official: false,
  builtin: false,
  runtime_kind: "cli",
  page: "/plugins/app/ding-approvals",
  page_kind: "html",
  installed: false,
  enabled: false,
  status: "available",
  manifest_path: "plugins/ding-approvals/plugin.yaml",
  permissions: [{ id: "approvals.read", label: "读取个人钉钉审批列表", risk: "read" }],
}

function mountLauncher(plugins: PluginEntry[]) {
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path === "/api/stands") return { stands: [{ id: "root", name: "root", path: "", parent_id: "", cc_count: 0 }] }
    if (path === "/api/subscriptions") return []
    if (path.startsWith("/api/plugins")) return { plugins }
    if (path.startsWith("/api/stand-chats/")) return { items: [] }
    throw new Error(`Unexpected GET ${path}`)
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <StandLauncher />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  localStorage.removeItem("cc-stand-launcher")
  usePluginOverlayStore.setState({ modalPluginId: null, confirmPluginId: null })
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe("StandLauncher pending plugin reminder", () => {
  it("shows a badge on the closed FAB and an inline 查看权限 strip inside the chat drawer", async () => {
    mountLauncher([pendingLocalPlugin])

    const fab = await screen.findByRole("button", { name: "全局 Stand" })
    await waitFor(() => expect(fab).toHaveTextContent("1"))

    fireEvent.click(fab)
    expect(await screen.findByText(/「钉钉审批同步」已就绪，待确认安装/)).toBeInTheDocument()

    fireEvent.click(screen.getByRole("button", { name: "查看权限" }))
    expect(usePluginOverlayStore.getState().confirmPluginId).toBe("ding-approvals")
  })
})
