import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import { queryKeys } from "@/api/queries"
import { ConversationArchive } from "./ConversationArchive"

afterEach(() => { cleanup(); vi.restoreAllMocks() })

function renderArchive(blockers: string[] = []) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(queryKeys.subscriptionMessages("a"), {
    messages: [], pending: [], archive: { count: 42, payload_bytes: 256 * 1024 * 1024, warning: true },
  })
  const preview = { subscription_id: "a", preview_token: "synthetic", restart_available: true, blockers, warnings: [] }
  const request = vi.spyOn(api, "get").mockResolvedValue(preview)
  const post = vi.spyOn(api, "post").mockResolvedValue({
    id: "job-synthetic", categories: ["messages"], requires_restart: true, status: "queued",
  })
  render(<QueryClientProvider client={client}><ConversationArchive id="a" /></QueryClientProvider>)
  expect(request).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole("button", { name: /本地消息 42 条/ }))
  return { client, request, post }
}

it("uses the existing cleanup preview, requires consent and shows the queued state until restart", async () => {
  const { client, request, post } = renderArchive()
  const consent = await screen.findByRole("checkbox")
  expect(request).toHaveBeenCalledWith("/api/subscriptions/a/cleanup")
  expect(screen.getByText(/系统不会自动删除旧消息/)).toBeVisible()
  const confirm = screen.getByRole("button", { name: "清理并重启" })
  expect(confirm).toBeDisabled()
  expect(post).not.toHaveBeenCalled()
  fireEvent.click(consent)
  fireEvent.click(confirm)
  await waitFor(() => expect(post).toHaveBeenCalledTimes(1))
  expect(post).toHaveBeenCalledWith("/api/subscriptions/a/cleanup", {
    categories: ["messages"], preview_token: "synthetic", confirmed: true, allow_restart: true,
    request_id: expect.any(String),
  })
  expect(await screen.findByText(/等待本地服务重启/)).toBeVisible()
  expect(client.getQueryData(queryKeys.subscriptionCleanupVersion("a"))).toBeUndefined()
  client.clear()
})

it("refuses to purge while the server has outstanding deliveries", async () => {
  const { post, client } = renderArchive(["有未完成的收件箱事件"])
  expect(await screen.findByText("有未完成的收件箱事件")).toBeVisible()
  expect(screen.getByRole("checkbox")).toBeDisabled()
  expect(screen.getByRole("button", { name: "清理并重启" })).toBeDisabled()
  expect(post).not.toHaveBeenCalled()
  client.clear()
})
