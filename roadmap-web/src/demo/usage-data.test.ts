import { expect, it } from "vitest"
import type { AgentConfig, Subscription } from "@/types/api"
import { demoUsage } from "./usage-data"

const agent: AgentConfig = { type: "codex", model: "demo-model", permission_mode: "read-only", work_dir: "", system_prompt: "", options: {} }
const agents = { work: agent, personal: agent }
const subscriptions = [{ id: "one", name: "对话一" }, { id: "two", name: "对话二" }] as Subscription[]
const now = new Date("2026-12-04T15:00:00+08:00")

it("keeps the heatmap, range totals and round detail consistent", () => {
  const data = demoUsage(now, new URLSearchParams("days=30&agent_type=codex"), agents, subscriptions)
  const range = data.activity!.filter(day => day.date >= "2026-11-05")
  expect(data.totals.total.value).toBe(range.reduce((sum, day) => sum + day.total!, 0))
  expect(data.totals.turns).toBe(range.reduce((sum, day) => sum + day.turns, 0))
  expect(data.activity).toHaveLength(90)
  expect(data.activity![0].date).toBe("2026-12-04")
  expect(data.from).toBe("2026-11-04T16:00:00.000Z")
  const round = data.recent[0]
  const detail = demoUsage(now, new URLSearchParams(`days=30&view=detail&item_id=${round.item_id}`), agents, subscriptions)
  expect(detail.recent).toEqual([round])
})

it("applies the same Agent and conversation filters to history and summary", () => {
  const all = demoUsage(now, new URLSearchParams("days=30"), agents, subscriptions)
  const filtered = demoUsage(now, new URLSearchParams("days=30&agent_name=work&subscription_id=one"), agents, subscriptions)
  expect(filtered.totals.total.value).toBeGreaterThan(0)
  expect(filtered.totals.total.value!).toBeLessThan(all.totals.total.value!)
  expect(filtered.recent.every(round => round.subscription_id === "one" && round.records[0].agent_name === "work")).toBe(true)
  const empty = demoUsage(now, new URLSearchParams("days=30&agent_name=unknown"), agents, subscriptions)
  expect(empty.totals.total.value).toBe(0)
  expect(empty.activity!.every(day => day.total === 0)).toBe(true)
})
