import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, expect, it, vi } from "vitest"
import { api, ApiError } from "@/api/client"
import { NewStandDialog } from "./new-stand-dialog"

const navigate = vi.fn()
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigate }))
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock("@/lib/error-toast", () => ({ errorToast: vi.fn() }))

afterEach(() => { cleanup(); vi.restoreAllMocks(); navigate.mockReset() })

const stands = [
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 0 },
  { id: "stand-1", name: "评审", path: "评审", parent_id: "root", cc_count: 0 },
]

function mount(props: Partial<React.ComponentProps<typeof NewStandDialog>> = {}) {
  vi.spyOn(api, "get").mockResolvedValue({ stands })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const onOpenChange = vi.fn()
  render(<QueryClientProvider client={client}><NewStandDialog open onOpenChange={onOpenChange} {...props} /></QueryClientProvider>)
  return { client, onOpenChange }
}

it("submits name, parent and AGENTS.md, then navigates to the new stand", async () => {
  const post = vi.spyOn(api, "post").mockResolvedValue({ id: "stand-9", name: "前端", path: "评审/前端", parent_id: "stand-1" })
  const { client, onOpenChange } = mount()
  const user = userEvent.setup()
  await screen.findByRole("option", { name: "评审 · 评审" })
  await user.type(screen.getByLabelText("名称"), "前端")
  await user.selectOptions(screen.getByLabelText("上级"), "评审")
  await user.type(screen.getByLabelText("AGENTS.md 初稿"), "处理前端评审")
  await user.click(screen.getByRole("button", { name: "创建" }))
  expect(post).toHaveBeenCalledWith("/api/tree/nodes", { parent: "评审", name: "前端", kind: "stand", agents: "处理前端评审" })
  await vi.waitFor(() => expect(navigate).toHaveBeenCalledWith({ to: "/stands/$standId", params: { standId: "stand-9" } }))
  expect(onOpenChange).toHaveBeenCalledWith(false)
  client.clear()
})

it("uses a typed folder path and calls onCreated instead of navigating", async () => {
  const post = vi.spyOn(api, "post").mockResolvedValue({ id: "stand-9", name: "A", path: "资料/A", parent_id: "root" })
  const onCreated = vi.fn()
  const { client } = mount({ defaultParent: "资料", onCreated })
  const user = userEvent.setup()
  await screen.findByRole("option", { name: "评审 · 评审" })
  expect(screen.getByLabelText("上级目录路径")).toHaveValue("资料")
  await user.type(screen.getByLabelText("名称"), "A")
  await user.click(screen.getByRole("button", { name: "创建" }))
  expect(post).toHaveBeenCalledWith("/api/tree/nodes", { parent: "资料", name: "A", kind: "stand" })
  await vi.waitFor(() => expect(onCreated).toHaveBeenCalledWith({ id: "stand-9", name: "A", path: "资料/A" }))
  expect(navigate).not.toHaveBeenCalled()
  client.clear()
})

it("shows a clear message when the name already exists (409)", async () => {
  vi.spyOn(api, "post").mockRejectedValue(new ApiError(409, "exists"))
  const { client, onOpenChange } = mount()
  const user = userEvent.setup()
  await screen.findByRole("option", { name: "根" })
  await user.type(screen.getByLabelText("名称"), "评审")
  await user.click(screen.getByRole("button", { name: "创建" }))
  expect(await screen.findByRole("alert")).toHaveTextContent("根目录下已有叫「评审」的目录或 Stand")
  expect(onOpenChange).not.toHaveBeenCalled()
  client.clear()
})
