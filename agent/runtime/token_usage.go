package agentruntime

import "time"

// TokenCounts are provider-reported counters. Nil means unreported, not zero.
// Cache reads/writes and reasoning overlap input/output; never add them again.
type TokenCounts struct {
	Input      *int64 `json:"input_tokens"`
	Output     *int64 `json:"output_tokens"`
	CacheRead  *int64 `json:"cache_read_tokens"`
	CacheWrite *int64 `json:"cache_write_tokens"`
	Reasoning  *int64 `json:"reasoning_tokens"`
}

// TokenUsageSnapshot describes one provider turn's cumulative observation.
// The bridge owns attribution, durable baselines and aggregation. This is
// separate from account quota (UsageReport) and context occupancy (ContextUsage).
type TokenUsageSnapshot struct {
	ObservedAt time.Time    `json:"observed_at,omitempty"`
	Source     string       `json:"source"`
	SessionID  string       `json:"session_id"`
	TurnID     string       `json:"turn_id"`
	Model      string       `json:"model"`
	Status     string       `json:"status"`
	Total      *TokenCounts `json:"total,omitempty"`
	Last       *TokenCounts `json:"last,omitempty"`
	// Baseline is captured at the first observation and carried on every later
	// snapshot, including the terminal event, so dropped progress events cannot
	// silently turn a whole turn's usage into only its last model request.
	Baseline *TokenCounts `json:"baseline,omitempty"`
	Partial  bool         `json:"partial,omitempty"`
}

// TokenUsageSnapshotter exposes one immutable, locally collected turn snapshot.
// It performs no I/O and remains readable after Close. Consumers must not mutate
// it. A new Send clears the previous turn; this is not a history buffer.
type TokenUsageSnapshotter interface {
	LastTokenUsage() *TokenUsageSnapshot
}

// FinalTokenUsage also covers cancellation/EOF without a final business event.
// Reading it must not generate events, network requests or business side effects.
// Optional before is the immutable snapshot read before Send; unchanged previous
// turn state must not be attributed to a new attempt when Send fails early.
func FinalTokenUsage(session AgentSession, fallback *TokenUsageSnapshot, before ...*TokenUsageSnapshot) *TokenUsageSnapshot {
	if source, ok := session.(TokenUsageSnapshotter); ok {
		if latest := source.LastTokenUsage(); latest != nil && (len(before) == 0 || latest != before[0]) {
			fallback = latest
		}
	}
	if fallback == nil {
		return nil
	}
	out := *fallback
	if out.Status == "running" {
		out.Status = "interrupted"
		out.Partial = true
	}
	return &out
}
