package codex

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// Metering is deliberately independent of context-window occupancy and quotas.
// Pointers preserve missing optional fields (notably cacheWriteInputTokens).
type meterCounts struct {
	Input      *int64 `json:"inputTokens"`
	Output     *int64 `json:"outputTokens"`
	CacheRead  *int64 `json:"cachedInputTokens"`
	CacheWrite *int64 `json:"cacheWriteInputTokens"`
	Reasoning  *int64 `json:"reasoningOutputTokens"`
}

func (c meterCounts) runtimeCounts() *agentruntime.TokenCounts {
	return &agentruntime.TokenCounts{Input: c.Input, Output: c.Output, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite, Reasoning: c.Reasoning}
}
func (s *appServerSession) startTokenMeter(threadID, turnID string) {
	if threadID == "" || threadID != s.CurrentSessionID() || turnID == "" {
		return
	}
	model := s.GetModel()
	s.stateMu.Lock()
	if s.meterSnapshot != nil && s.meterSnapshot.TurnID == turnID {
		s.stateMu.Unlock()
		return
	}
	u := &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: threadID, TurnID: turnID, Model: model, Status: "running", ObservedAt: time.Now()}
	s.meterSnapshot = u
	s.stateMu.Unlock()
}
func (s *appServerSession) observeTokenUsage(raw json.RawMessage) {
	var n struct {
		ThreadID   string `json:"threadId"`
		TurnID     string `json:"turnId"`
		TokenUsage struct {
			Total meterCounts `json:"total"`
			Last  meterCounts `json:"last"`
		} `json:"tokenUsage"`
	}
	if json.Unmarshal(raw, &n) != nil || n.ThreadID == "" || n.ThreadID != s.CurrentSessionID() || n.TurnID == "" {
		return
	}
	model := s.GetModel()
	s.stateMu.Lock()
	if n.TurnID != s.currentTurn {
		s.stateMu.Unlock()
		return
	}
	u := &agentruntime.TokenUsageSnapshot{Source: "codex_app_server", SessionID: n.ThreadID, TurnID: n.TurnID, Model: model, Status: "running", ObservedAt: time.Now(), Total: n.TokenUsage.Total.runtimeCounts(), Last: n.TokenUsage.Last.runtimeCounts()}
	total, last := meterFields(u.Total), meterFields(u.Last)
	for i := range total {
		if (*total[i] != nil && **total[i] < 0) || (*last[i] != nil && **last[i] < 0) || (*total[i] != nil && *last[i] != nil && **last[i] > **total[i]) {
			*total[i], *last[i] = nil, nil
			u.Partial = true
		}
	}
	hadObservation := false
	if previous := s.meterSnapshot; previous != nil && previous.TurnID == n.TurnID {
		u.Baseline, u.ObservedAt = previous.Baseline, previous.ObservedAt
		u.Partial = u.Partial || previous.Partial
		if previous.Model != "" && u.Model != "" && previous.Model != u.Model {
			u.Model = "mixed"
		}
		if previous.Total != nil {
			hadObservation = true
			before, after := meterFields(previous.Total), meterFields(u.Total)
			oldLast, newLast := meterFields(previous.Last), meterFields(u.Last)
			for i := range before {
				if *before[i] == nil && *after[i] != nil {
					u.Partial = true
				}
				if *before[i] != nil && (*after[i] == nil || **after[i] < **before[i]) {
					u.Partial = true
					*after[i], *newLast[i] = *before[i], *oldLast[i]
				} else if *newLast[i] == nil && *oldLast[i] != nil {
					u.Partial = true
					*newLast[i] = *oldLast[i]
				}
			}
		}
	}
	if u.Baseline == nil {
		u.Baseline = &agentruntime.TokenCounts{}
	} else {
		baseline := *u.Baseline
		u.Baseline = &baseline
	}
	{
		base, total, last := meterFields(u.Baseline), meterFields(u.Total), meterFields(u.Last)
		for i := range base {
			if *base[i] == nil && *total[i] != nil && *last[i] != nil && **last[i] >= 0 && **total[i] >= **last[i] {
				// A field first becoming calculable after an earlier observation
				// leaves a gap, including total-present/last-missing observations.
				// The turn-start placeholder alone is not an observation.
				u.Partial = u.Partial || hadObservation
				v := **total[i] - **last[i]
				*base[i] = &v
			}
		}
	}
	// Coalescing must not replace a usable snapshot with inconsistent subset
	// counters: the bridge would reject it and lose the earlier observation.
	for _, pair := range [][2]int{{2, 0}, {4, 1}} {
		totals, bases := meterFields(u.Total), meterFields(u.Baseline)
		child, parent := pair[0], pair[1]
		if *totals[child] != nil && *bases[child] != nil && *totals[parent] != nil && *bases[parent] != nil &&
			**totals[child]-**bases[child] > **totals[parent]-**bases[parent] {
			if previous := s.meterSnapshot; previous != nil {
				kept := *previous
				u = &kept
			} else {
				u.Total, u.Last, u.Baseline = nil, nil, nil
			}
			u.Partial = true
			break
		}
	}
	s.meterSnapshot = u // snapshots are immutable once published
	s.stateMu.Unlock()
}

// LastTokenUsage retains the final snapshot until the next Send. All published
// snapshots are immutable; memory stays constant regardless of notification count.
func (s *appServerSession) LastTokenUsage() *agentruntime.TokenUsageSnapshot {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.meterSnapshot
}

func meterFields(c *agentruntime.TokenCounts) []**int64 {
	return []**int64{&c.Input, &c.Output, &c.CacheRead, &c.CacheWrite, &c.Reasoning}
}

// Caller holds stateMu; terminal events carry the last observation even on error.
func (s *appServerSession) finishTokenMeterLocked(status string) *agentruntime.TokenUsageSnapshot {
	if s.meterSnapshot == nil || s.meterSnapshot.TurnID != s.currentTurn {
		return nil
	}
	u := *s.meterSnapshot
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case "", "success", "succeeded":
		status = "completed"
	case "turn_aborted", "aborted", "cancelled", "turn_cancelled", "canceled", "turn_canceled":
		status = "interrupted"
	case "completed", "failed", "interrupted":
	default:
		status = "failed"
	}
	u.Status = status
	s.meterSnapshot = &u
	return &u
}
