import type { AgentConfig, Subscription } from "@/types/api"
import type { UsageMetric, UsageRecord, UsageResponse } from "@/types/usage"

const dateKey = new Intl.DateTimeFormat("en-CA", { timeZone: "Asia/Shanghai", year: "numeric", month: "2-digit", day: "2-digit" })
const metric = (value: number, reported: number): UsageMetric => ({ value, reported, missing: 0 })

export function demoUsage(now: Date, params: URLSearchParams, agents: Record<string, AgentConfig>, subscriptions: Subscription[]): UsageResponse {
  const days = Number(params.get("days")) || 1
  const retention = 90
  const names = Object.keys(agents).filter(name => agents[name].type === "codex")
  const today = new Date(`${dateKey.format(now)}T12:00:00+08:00`)
  const type = params.get("agent_type") || "codex"
  const profile = params.get("agent_name")
  const subscription = params.get("subscription_id")
  const records: UsageRecord[] = []
  for (let offset = 0; offset < retention; offset++) {
    if (!names.length || !subscriptions.length || type !== "codex" || offset % 7 === 3 || offset % 11 === 7) continue
    const name = names[offset % names.length]
    const sub = subscriptions[offset % subscriptions.length]
    if ((profile !== null && profile !== name) || (subscription && subscription !== sub.id)) continue
    const date = new Date(today)
    date.setUTCDate(date.getUTCDate() - offset)
    const input = 2400 + ((offset * 13 + 7) % 29) * 960
    const output = 320 + ((offset * 7 + 5) % 13) * 160
    records.push({
      agent_type: "codex", agent_name: name, source: "codex_app_server", session_id: `demo-${name}-${sub.id}`,
      turn_id: `demo-turn-${dateKey.format(date)}`, item_id: `demo-usage-${dateKey.format(date)}`, subscription_id: sub.id,
      subscription: sub.name, role: offset % 3 === 0 ? "execution" : "proxy", model: agents[name].model || "gpt-5-codex",
      status: "completed", at: date.toISOString(), updated_at: date.toISOString(), partial: false,
      tokens: { input_tokens: input, output_tokens: output, cache_read_tokens: Math.floor(input * 0.62), cache_write_tokens: 0, reasoning_tokens: Math.floor(output * 0.2) },
    })
  }
  const byDay = new Map(records.map(record => [dateKey.format(new Date(record.at)), record]))
  const activity = Array.from({ length: retention }, (_, offset) => {
    const date = new Date(today)
    date.setUTCDate(date.getUTCDate() - offset)
    const key = dateKey.format(date)
    const record = byDay.get(key)
    return { date: key, total: record ? record.tokens.input_tokens! + record.tokens.output_tokens! : 0, turns: record ? 1 : 0 }
  })
  const start = new Date(today)
  const startOffset = params.has("start_day") ? Number(params.get("start_day")) : 1 - days
  const endOffset = params.has("end_day") ? Number(params.get("end_day")) : 0
  start.setUTCDate(start.getUTCDate() + startOffset)
  const end = new Date(today)
  end.setUTCDate(end.getUTCDate() + endOffset)
  const endKey = dateKey.format(end)
  const startKey = dateKey.format(start)
  const from = new Date(`${startKey}T00:00:00+08:00`)
  const selected = records.filter(record => {
    const key = dateKey.format(new Date(record.at))
    return key >= startKey && key <= endKey
  })
  const sum = (key: keyof UsageRecord["tokens"]) => selected.reduce((total, record) => total + (record.tokens[key] ?? 0), 0)
  const input = sum("input_tokens"), output = sum("output_tokens"), cached = sum("cache_read_tokens"), count = selected.length
  const recent = params.get("view") === "detail" ? selected.filter(record => record.item_id === params.get("item_id")) : selected.slice(0, 10)
  return {
    retention_days: retention, activity, days, timezone: "Asia/Shanghai", from: from.toISOString(), to: now.toISOString(),
    agent_types: [...new Set(["codex", ...Object.values(agents).map(agent => agent.type)])].map(type => ({ type, supported: type === "codex", reason: type === "codex" ? "" : "暂不支持用量统计", instances: Object.entries(agents).filter(([, agent]) => agent.type === type).map(([name]) => ({ name, historical: false })) })),
    totals: { turns: count, sessions: new Set(selected.map(record => record.session_id)).size, partial: 0, running: 0,
      input: metric(input, count), output: metric(output, count), total: metric(input + output, count), cache_read: metric(cached, count), cache_write: metric(0, count), reasoning: metric(sum("reasoning_tokens"), count), non_cached_input: metric(input - cached, count), cache_read_percent: input ? cached / input * 100 : null },
    subscriptions: subscriptions.map(({ id, name }) => ({ id, name })),
    recent: recent.map(record => ({ item_id: record.item_id, subscription_id: record.subscription_id, subscription: record.subscription, at: record.at, count: 1, records: [record], truncated: false })),
  }
}
