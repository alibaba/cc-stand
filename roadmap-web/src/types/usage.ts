export interface TokenCounts {
  input_tokens: number | null
  output_tokens: number | null
  cache_read_tokens: number | null
  cache_write_tokens: number | null
  reasoning_tokens: number | null
}
export interface UsageMetric { value: number | null; reported: number; missing: number }
export interface UsageRecord {
  agent_type: string; agent_name: string; source: string; session_id: string; turn_id: string; item_id: string
  subscription_id: string; subscription: string; role: string; model: string
  status: string; at: string; updated_at: string; partial: boolean; tokens: TokenCounts
}
export interface UsageResponse {
  activity?: { date: string; total: number | null; turns: number }[]
  collection?: { pending: number; dropped: number; failed: number; last_success: string }
  retention_days: number
  agent_types: { type: string; supported: boolean; reason: string; instances: { name: string; historical: boolean }[] }[]
  days: number; timezone: string; from: string; to: string
  totals: {
    turns: number; sessions: number; partial: number; running: number
    input: UsageMetric; output: UsageMetric; cache_read: UsageMetric
    cache_write: UsageMetric; reasoning: UsageMetric; total: UsageMetric
    non_cached_input: UsageMetric; cache_read_percent: number | null
  }
  recent: { item_id: string; subscription_id: string; subscription: string; at: string; count?: number; records: UsageRecord[]; truncated: boolean }[]
  subscriptions: { id: string; name: string }[]
}
