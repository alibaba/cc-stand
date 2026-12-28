import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import { StandLauncher } from "./StandLauncher"

vi.mock("./api", () => ({ useStands: () => [{ id: "root", name: "全局 Stand", global: true }, { id: "review", name: "评审" }] }))
vi.mock("@tanstack/react-router", async importOriginal => ({
  ...await importOriginal<typeof import("@tanstack/react-router")>(),
  Link: ({ children }: { children: React.ReactNode }) => <a>{children}</a>,
}))

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  localStorage.clear()
})

it("浮窗切换 Stand 保留原会话，只有卡片没有消息也能显式新开", async () => {
  localStorage.setItem("cc-stand-launcher", JSON.stringify({ open: true, side: "right", bottom: 16 }))
  const card = { instance_id: "plan", chat_session: "original", summary: "评审范围", item_id: "", version: 1,
    messages: [{ version: "1.0", createSurface: { surfaceId: "plan", catalogId: "cc-stand",
      components: [{ id: "root", component: "Text", text: "仅检查改动" }] } }] }
  let session = "original"
  vi.spyOn(api, "get").mockImplementation(async path => path.endsWith("/chat")
    ? { session_id: session, items: [] }
    : { surfaces: path.endsWith("stand_id=review") && session === "original" ? [card] : [] })
  const post = vi.spyOn(api, "post").mockImplementation(async () => {
    session = "new"
    return { session_id: session }
  })
  render(<QueryClientProvider client={new QueryClient()}><StandLauncher /></QueryClientProvider>)
  fireEvent.click(screen.getByRole("button", { name: /切换 Stand/ }))
  fireEvent.click(screen.getByRole("menuitemradio", { name: "评审" }))
  await screen.findByText("仅检查改动")
  expect(post).not.toHaveBeenCalled()
  const reset = screen.getByRole("button", { name: "新对话" })
  expect(reset).toHaveAttribute("title", expect.stringMatching(/卡片.*答卷/))
  fireEvent.click(reset)
  await waitFor(() => expect(post).toHaveBeenCalledWith("/api/stands/review/chat/new"))
  await waitFor(() => expect(screen.queryByText("仅检查改动")).toBeNull())
})
