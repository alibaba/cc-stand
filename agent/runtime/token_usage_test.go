package agentruntime

import "testing"

type usageSnapshotSession struct {
	AgentSession
	usage *TokenUsageSnapshot
}

func (s *usageSnapshotSession) LastTokenUsage() *TokenUsageSnapshot { return s.usage }
func TestUsageFinalSnapshotDoesNotReusePreviousTurn(t *testing.T) {
	previous := &TokenUsageSnapshot{TurnID: "old", Status: "completed"}
	s := &usageSnapshotSession{usage: previous}
	if got := FinalTokenUsage(s, nil, previous); got != nil {
		t.Fatal("failed Send reattributed previous turn")
	}
	current := &TokenUsageSnapshot{TurnID: "new", Status: "running"}
	s.usage = current
	got := FinalTokenUsage(s, nil, previous)
	if got == nil || got.TurnID != "new" || got.Status != "interrupted" || !got.Partial {
		t.Fatal("missing final snapshot")
	}
	if current.Status != "running" || current.Partial {
		t.Fatal("mutated adapter snapshot")
	}
	s.usage = nil
	if FinalTokenUsage(s, nil, previous) != nil {
		t.Fatal("cleared turn resurrected")
	}
	if FinalTokenUsage(nil, current).TurnID != "new" {
		t.Fatal("legacy event fallback lost")
	}
}
