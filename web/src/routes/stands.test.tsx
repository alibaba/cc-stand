import type { ReactNode } from "react"
import { cleanup, render, screen, within } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { StandInfo } from "@/api/stands"
import { StandsPage } from "./stands"

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, params, className, style }: { children: ReactNode; params?: { standId: string }; className?: string; style?: React.CSSProperties }) =>
    <a className={className} style={style} href={`/stands/${params?.standId}`}>{children}</a>,
  useNavigate: () => vi.fn(),
}))

afterEach(() => { cleanup(); vi.restoreAllMocks() })

const stands: StandInfo[] = [
  { id: "stand-2", name: "前端", path: "评审/前端", parent_id: "stand-1", cc_count: 0 },
  { id: "root", name: "root", path: "", parent_id: "", cc_count: 1 },
  { id: "stand-1", name: "评审", path: "评审", parent_id: "root", cc_count: 3, proxy_agent: "codex-work" },
]

it("lists stands as a tree, root shown as 根, with CC counts and agents", async () => {
  vi.spyOn(api, "get").mockResolvedValue({ stands })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><StandsPage /></QueryClientProvider>)

  const links = await screen.findAllByRole("link")
  expect(links.map((a) => a.getAttribute("href"))).toEqual(["/stands/root", "/stands/stand-1", "/stands/stand-2"])
  expect(within(links[0]).getByText("根", { selector: "div" })).toBeInTheDocument()
  expect(links[0]).toHaveTextContent("1 条 CC")
  expect(links[1]).toHaveTextContent("3 条 CC")
  expect(within(links[1]).getByText("Proxy codex-work")).toBeInTheDocument()
  expect(links[2].style.paddingLeft).toBe("60px")

  await userEvent.setup().click(screen.getByRole("button", { name: "新建 Stand" }))
  expect(await screen.findByRole("dialog")).toBeInTheDocument()
  client.clear()
})
