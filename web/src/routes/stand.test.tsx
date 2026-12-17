import type { ReactNode } from "react"
import { cleanup, render, screen, waitFor, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, expect, it, vi } from "vitest"
import { api, ApiError } from "@/api/client"
import { errorToast } from "@/lib/error-toast"
import type { CCRule, StandInfo } from "@/api/stands"
import { StandPage } from "./stand"

const { useParams } = vi.hoisted(() => ({ useParams: vi.fn() }))
vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to, params, className }: { children: ReactNode; to: string; params?: Record<string, string>; className?: string }) =>
    <a className={className} href={Object.entries(params ?? {}).reduce((p, [k, v]) => p.replace(`$${k}`, v), to)}>{children}</a>,
  useParams,
  useNavigate: () => vi.fn(),
}))
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))
vi.mock("@/components/stand/markdown-file-editor", () => ({ MarkdownFileEditor: ({ path }: { path: string }) => <div data-testid="md">{path}</div> }))
vi.mock("@/components/stand/activity-list", () => ({ ActivityList: () => <div>动态列表</div> }))

afterEach(() => { cleanup(); vi.restoreAllMocks() })

const stands: StandInfo[] = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "stand-1", name: "评审", path: "评审", parent_id: "root", cc_count: 2, proxy_agent: "codex-work" },
]
const cc: CCRule[] = [
  { id: "cc-b", stand_id: "stand-1", folder: "日报", state: "paused", source: { kind: "conversation", ref: "sub-b" }, prompt: "汇总当天进展" },
  { id: "cc-a", stand_id: "stand-1", folder: "评审请求", takeover: true, state: "active", source: { kind: "conversation", ref: "sub-a" } },
]

function mount(standId: string) {
  useParams.mockReturnValue({ standId })
  const get = vi.spyOn(api, "get").mockImplementation(async (path: string) => {
    if (path === "/api/stands") return { stands }
    if (path.startsWith("/api/cc")) return { cc }
    if (path === "/api/subscriptions") return [{ id: "sub-a", name: "评审群" }, { id: "sub-b", name: "周报群" }]
    throw new Error(`unexpected ${path}`)
  })
  vi.spyOn(api, "getWithMeta").mockResolvedValue({ body: { agents: { "codex-work": {}, "claude-main": {} } }, etag: "e1" } as never)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><StandPage /></QueryClientProvider>)
  return { client, get }
}

it("shows the stand's files, parent and the CCs handed to it", async () => {
  const { client, get } = mount("stand-1")
  expect(await screen.findByRole("heading", { name: "评审" })).toBeInTheDocument()
  expect(screen.getAllByTestId("md").map((el) => el.textContent)).toEqual(["评审/AGENTS.md", "评审/MEMORY.md"])
  expect(screen.getByRole("link", { name: "根" })).toHaveAttribute("href", "/stands/root")
  expect(get).toHaveBeenCalledWith("/api/cc?stand_id=stand-1")

  const section = screen.getByRole("region", { name: "交给它的 CC" })
  const links = await within(section).findAllByRole("link")
  expect(links[0]).toHaveAttribute("href", "/subscriptions/sub-a")
  expect(links[0]).toHaveTextContent("评审群")
  expect(links[0]).toHaveTextContent("接管")
  expect(links[0]).toHaveTextContent("评审请求")
  expect(links[1]).toHaveTextContent("周报群")
  expect(links[1]).toHaveTextContent("叠加")
  expect(links[1]).toHaveTextContent("已暂停")
  expect(links[1]).toHaveTextContent("汇总当天进展")
  expect(screen.getByRole("button", { name: "和 Stand 对话" })).toBeDisabled()
  client.clear()
})

it("uses root-level files for the root stand and reports unknown ids", async () => {
  const first = mount("root")
  expect(await screen.findByRole("heading", { name: "根" })).toBeInTheDocument()
  expect(screen.getAllByTestId("md").map((el) => el.textContent)).toEqual(["AGENTS.md", "MEMORY.md"])
  first.client.clear(); cleanup()

  const second = mount("missing")
  expect(await screen.findByText(/找不到这个 Stand（missing）/)).toBeInTheDocument()
  second.client.clear()
})

it("edits the stand's agents from configured agent names", async () => {
  const { client } = mount("stand-1")
  const user = userEvent.setup()
  const proxy = await screen.findByLabelText("Proxy Agent")
  await within(proxy).findByRole("option", { name: "claude-main" })
  expect(proxy).toHaveValue("codex-work")
  expect(screen.getByLabelText("Execution Agent")).toHaveValue("")
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled()

  const patch = vi.spyOn(api, "patch").mockResolvedValueOnce({}).mockRejectedValueOnce(new ApiError(400, "unknown agent"))
  await user.selectOptions(proxy, "")
  await user.selectOptions(screen.getByLabelText("Execution Agent"), "claude-main")
  await user.click(screen.getByRole("button", { name: "保存" }))
  expect(patch).toHaveBeenCalledWith("/api/stands/stand-1", { proxy_agent: "", execution_agent: "claude-main" })

  await user.click(screen.getByRole("button", { name: "保存" }))
  await waitFor(() => expect(errorToast).toHaveBeenCalledWith("unknown agent"))
  client.clear()
})
