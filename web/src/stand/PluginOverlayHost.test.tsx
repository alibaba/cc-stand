import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { PluginEntry } from "./plugins"
import { PluginOverlayHost } from "./PluginOverlayHost"
import { usePluginOverlayStore, usePluginPinStore } from "./plugin-ui"

const navigateMock = vi.fn()

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to, ...rest }: { children: React.ReactNode; to: string }) => (
    <a href={to} {...rest}>{children}</a>
  ),
  useNavigate: () => navigateMock,
}))

const htmlPlugin: PluginEntry = {
  id: "ding-approvals",
  name: "钉钉审批同步",
  version: "1.0.0",
  summary: "读取当前账号的个人审批列表",
  official: false,
  builtin: false,
  runtime_kind: "cli",
  page: "/plugins/app/ding-approvals",
  page_kind: "html",
  installed: true,
  enabled: true,
  status: "active",
  manifest_path: "plugins/ding-approvals/plugin.yaml",
  data_dir: "plugin-data/ding-approvals",
  permissions: [{ id: "approvals.read", label: "读取个人钉钉审批列表", risk: "read" }],
  granted_permissions: ["approvals.read"],
  actions: [{ id: "sync", name: "同步个人审批列表", side_effect: "read", requires_permission: "approvals.read" }],
}

function mountOverlay(plugins: PluginEntry[]) {
  vi.spyOn(api, "get").mockImplementation(async (path) => {
    if (path.startsWith("/api/plugins")) return { plugins }
    throw new Error(`Unexpected GET ${path}`)
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <PluginOverlayHost />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  navigateMock.mockReset()
  usePluginOverlayStore.setState({ modalPluginId: null, confirmPluginId: null })
  usePluginPinStore.setState({ overrides: {} })
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe("PluginOverlayHost", () => {
  it("opens an unpinned HTML plugin in a centered sandbox modal without extra badge jargon and supports pinning", async () => {
    usePluginOverlayStore.setState({ modalPluginId: "ding-approvals" })
    mountOverlay([htmlPlugin])

    const iframe = await screen.findByTitle("钉钉审批同步")
    expect(iframe.getAttribute("sandbox")).toBe("allow-scripts")
    expect(iframe.getAttribute("sandbox")).not.toContain("allow-same-origin")
    expect(screen.queryByText("扩展页面")).not.toBeInTheDocument()
    expect(screen.queryByText("沙箱隔离")).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole("button", { name: "固定导航" }))
    expect(usePluginPinStore.getState().isPinned(htmlPlugin)).toBe(true)

    fireEvent.click(screen.getByRole("button", { name: "整页打开" }))
    expect(navigateMock).toHaveBeenCalledWith({ to: "/plugins/app/ding-approvals" })
    expect(usePluginOverlayStore.getState().modalPluginId).toBeNull()
  })

  it("shows unofficial amber risk notice and installs a locally ready plugin in place", async () => {
    const pendingLocal: PluginEntry = {
      ...htmlPlugin,
      installed: false,
      enabled: false,
      status: "available",
      granted_permissions: [],
      run_commands: ["node ./sync.mjs"],
      request_urls: ["https://api.example.com/hook"],
    }
    const postSpy = vi.spyOn(api, "post").mockResolvedValue(htmlPlugin)
    usePluginOverlayStore.setState({ confirmPluginId: "ding-approvals" })
    mountOverlay([pendingLocal])

    expect(await screen.findByText(/非官方插件/)).toBeInTheDocument()
    expect(screen.getByText(/在这台电脑上运行程序/)).toBeInTheDocument()
    expect(screen.getByText("node ./sync.mjs")).toBeInTheDocument()
    expect(screen.getByText("https://api.example.com/hook")).toBeInTheDocument()
    expect(screen.getByText("读取个人钉钉审批列表")).toBeInTheDocument()

    fireEvent.click(screen.getByRole("button", { name: "同意并安装" }))
    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith("/api/plugins/ding-approvals/install", {
        granted_permissions: ["approvals.read"],
      }),
    )
    await waitFor(() => expect(usePluginOverlayStore.getState().confirmPluginId).toBeNull())
  })

  it("highlights newly added permissions on pending_reapproval and calls PUT to restore", async () => {
    const reapprovalPlugin: PluginEntry = {
      ...htmlPlugin,
      enabled: false,
      status: "pending_reapproval",
      permissions: [
        { id: "approvals.read", label: "读取个人钉钉审批列表", risk: "read" },
        { id: "approvals.write", label: "发起或处理钉钉审批", risk: "external_write" },
      ],
      granted_permissions: ["approvals.read"],
      error: "插件的文件和上次确认时不同，重新确认后才会继续运行",
    }
    const putSpy = vi.spyOn(api, "put").mockResolvedValue({ ...reapprovalPlugin, enabled: true, status: "active" })
    usePluginOverlayStore.setState({ confirmPluginId: "ding-approvals" })
    mountOverlay([reapprovalPlugin])

    expect(await screen.findByText("新增")).toBeInTheDocument()
    expect(screen.getByText("发起或处理钉钉审批")).toBeInTheDocument()
    expect(screen.getByText(/文件和上次确认时不同/)).toBeInTheDocument()

    fireEvent.click(screen.getByRole("button", { name: "同意并恢复" }))
    await waitFor(() =>
      expect(putSpy).toHaveBeenCalledWith("/api/plugins/ding-approvals", {
        granted_permissions: ["approvals.read", "approvals.write"],
      }),
    )
  })
})
