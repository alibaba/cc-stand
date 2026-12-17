import { cleanup, render, screen, within, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { afterEach, expect, it, vi } from "vitest"
import { api } from "@/api/client"
import type { UsageMetric, UsageResponse } from "@/types/usage"
import { UsagePage } from "./usage"

afterEach(() => { cleanup(); vi.restoreAllMocks() })
const metric = (value: number | null): UsageMetric => ({ value, reported: value == null ? 0 : 1, missing: value == null ? 1 : 0 })
function fixture(): UsageResponse {
  return {
    retention_days: 90, agent_types: [{ type: "codex", supported: true, reason: "仅 App Server；Desktop IPC 暂不支持", instances: [{ name: "work", historical: false }, { name: "personal", historical: false }, { name: "", historical: true }] }, { type: "claudecode", supported: false, reason: "暂不支持用量统计", instances: [] }, { type: "deepseek", supported: false, reason: "暂不支持用量统计", instances: [] }, { type: "pi", supported: false, reason: "未接入本地用量账本", instances: [] }],
    days: 1, timezone: "Asia/Shanghai", from: "2026-10-29T00:00:00+08:00", to: "2026-10-29T12:00:00+08:00",
    totals: { turns: 1, sessions: 1, partial: 0, running: 0, input: metric(1000), output: metric(100), cache_read: metric(800), cache_write: metric(null), reasoning: metric(0), total: metric(1100), non_cached_input: metric(200), cache_read_percent: 80 },
    subscriptions: [{ id: "synthetic-sub", name: "测试订阅" }],
    recent: [{ item_id: "synthetic-round", subscription_id: "synthetic-sub", subscription: "测试订阅", at: "2026-10-29T12:00:00+08:00", truncated: false, records: [{ agent_type: "codex", agent_name: "work", source: "codex_app_server", session_id: "synthetic-session", turn_id: "synthetic-turn", item_id: "synthetic-round", subscription_id: "synthetic-sub", subscription: "测试订阅", role: "proxy", model: "test-model", status: "completed", at: "2026-10-29T12:00:00+08:00", updated_at: "2026-10-29T12:00:01+08:00", partial: false, tokens: { input_tokens: 1000, output_tokens: 100, cache_read_tokens: 800, cache_write_tokens: null, reasoning_tokens: 0 } }] }],
  }
}
function mount() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><UsagePage /></QueryClientProvider>)
  return client
}
it("separates unknown from zero, queries ranges/subscriptions and expands recent records", async () => {
  const get = vi.spyOn(api, "get").mockResolvedValue(fixture())
  const client = mount(); const user = userEvent.setup()
  expect(await screen.findByText("1,100")).toBeInTheDocument()
  const cacheCard = screen.getByText("缓存写入").parentElement!
  expect(within(cacheCard).getByText("未提供")).toBeInTheDocument()
  expect(within(screen.getByText("推理").parentElement!).getByText("0")).toBeInTheDocument()
  await user.click(screen.getByRole("button", { name: "7 天" }))
  await waitFor(() => expect(get).toHaveBeenCalledWith("/api/usage?days=7&agent_type=codex&view=summary"))
  await user.click(screen.getByRole("button", { name: "30 天" }))
  await user.click(screen.getByRole("button", { name: "用量对话" })); await user.click(await screen.findByRole("button", { name: "测试订阅" }))
  await waitFor(() => expect(get).toHaveBeenCalledWith("/api/usage?days=30&subscription_id=synthetic-sub&agent_type=codex&view=summary"))
  await user.click(screen.getByRole("tab", { name: "单次记录" }))
  expect(screen.queryByText("已知消耗 Token")).not.toBeInTheDocument()
  const summary = await screen.findByText(/测试订阅 · 1 个模型轮次/)
  const details = summary.closest("details")!
  expect(details.open).toBe(false)
  await user.click(summary); expect(details.open).toBe(true)
  expect(await within(details).findByText(/test-model/)).toBeVisible()
  await user.click(summary); expect(details.open).toBe(false)
  client.clear()
})
it("shows an error instead of fabricated zero totals", async () => {
  vi.spyOn(api, "get").mockRejectedValue(new Error("离线"))
  const client = mount()
  expect((await screen.findAllByRole("alert"))[0]).toHaveTextContent("离线")
  expect(screen.queryByText("已知消耗 Token")).not.toBeInTheDocument()
  client.clear()
})

it("separates types and instances, marks unsupported types as 未接入 and displays retention", async () => {
 const get = vi.spyOn(api, "get").mockResolvedValue(fixture())
 const client = mount(); const user = userEvent.setup()
 expect(await screen.findByText(/用量记录保留 90 天/)).toBeInTheDocument()
 expect(screen.getByRole("heading", { name: "用量" })).toBeInTheDocument()
 await user.click(screen.getByRole("combobox", { name: "Agent 类型" }))
 expect(screen.getByRole("option", { name: "Claude Code · 未接入" })).toBeDisabled()
 expect(screen.getByRole("option", { name: "DeepSeek Harness · 未接入" })).toBeDisabled()
 expect(screen.getByRole("option", { name: "Pi · 未接入" })).toBeDisabled()
 await user.keyboard("{Escape}")
 for (const [label, name] of [["work", "work"], ["personal", "personal"], ["未记录 Agent 配置", ""], ["全部 Codex 实例", null]] as const) {
  await user.click(screen.getByRole("button", { name: "Agent 配置" }))
  await user.click(await screen.findByRole("button", { name: label }))
  await waitFor(() => expect(get).toHaveBeenCalledWith(`/api/usage?days=1&agent_type=codex${name === null ? "" : `&agent_name=${name}`}&view=summary`))
 }
 client.clear()
})

it("keeps selectors stable while hiding previous instance totals during a switch", async () => {
 let resolveNext!: (value: UsageResponse) => void
 vi.spyOn(api, "get").mockImplementation(path => path.includes("agent_name=personal") ? new Promise(resolve => { resolveNext = resolve }) : Promise.resolve(fixture()))
 const client = mount(); const user = userEvent.setup()
 expect(await screen.findByText("1,100")).toBeInTheDocument()
 await user.click(screen.getByRole("button", { name: "Agent 配置" }))
 await user.click(await screen.findByRole("button", { name: "personal" }))
 expect(screen.getByRole("button", { name: "Agent 配置" })).toHaveTextContent("personal")
 await user.click(screen.getByRole("combobox", { name: "Agent 类型" }))
 expect(screen.getByRole("option", { name: "Claude Code · 未接入" })).toBeDisabled()
 await user.keyboard("{Escape}")
 expect(screen.getByRole("status")).toHaveTextContent("正在读取")
 expect(screen.queryByText("1,100")).not.toBeInTheDocument()
 resolveNext(fixture())
 expect(await screen.findByText("1,100")).toBeInTheDocument()
 client.clear()
})
it("loads historical options and details only on demand and separates tab requests", async () => {
 const get = vi.spyOn(api, "get").mockImplementation(path => {
  const data = fixture()
  if (path.includes("view=config")) data.agent_types[0].instances = data.agent_types[0].instances.filter(i => !i.historical)
  if (path.includes("view=instances")) data.agent_types[0].instances.push({ name: "removed-instance", historical: true })
  return Promise.resolve(data)
 })
 const client = mount(); const user = userEvent.setup()
 await screen.findByText("1,100")
 expect(get.mock.calls.map(c => c[0]).sort()).toEqual(["/api/usage?days=1&agent_type=codex&view=summary", "/api/usage?view=config"].sort())
 await user.click(screen.getByRole("button", { name: "刷新用量" }))
 expect(get.mock.calls.some(c => /view=(instances|subscriptions|detail)/.test(c[0]))).toBe(false)
 await user.click(screen.getByRole("button", { name: "Agent 配置" }))
 await screen.findByRole("button", { name: /未记录 Agent 配置/ })
 expect(await screen.findByRole("button", { name: /removed-instance/ })).toHaveTextContent("历史记录")
 expect(screen.getByRole("button", { name: "work" })).not.toHaveTextContent("历史记录")
 const loads = () => get.mock.calls.filter(c => c[0].includes("view=instances")).length
 expect(loads()).toBe(1)
 await user.keyboard("{Escape}")
 await user.click(screen.getByRole("button", { name: "Agent 配置" }))
 expect(loads()).toBe(1)
 await user.keyboard("{Escape}")
 await user.click(screen.getByRole("tab", { name: "单次记录" }))
 const row = await screen.findByText(/测试订阅 · 1 个模型轮次/)
 expect(get).toHaveBeenCalledWith("/api/usage?days=1&agent_type=codex&view=recent")
 expect(get.mock.calls.some(c => c[0].includes("view=detail"))).toBe(false)
 await user.click(row)
 expect(await screen.findByText(/test-model/)).toBeVisible()
 expect(get).toHaveBeenCalledWith("/api/usage?days=1&agent_type=codex&view=detail&item_id=synthetic-round")
 client.clear()
})
