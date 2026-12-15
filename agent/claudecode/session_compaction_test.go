package claudecode

import (
	"context"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// TestHandleResultCompactionSubtypeIsNotTerminal is a regression test for
// cc-connect upstream issue #481 (ported to cc-stand): Claude Code's
// mid-turn context compaction emits a `type:"result"` event with
// `subtype:"compact"` (newer CLI) or `subtype:"compaction"` (older CLI).
// The session must emit EventResult with Done=false so bridge.runAgentTurn
// (which is patched to honour Done) does not return the turn prematurely.
func TestHandleResultCompactionSubtypeIsNotTerminal(t *testing.T) {
	cases := []string{"compact", "compaction"}
	for _, subtype := range cases {
		t.Run(subtype, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			cs := &claudeSession{
				events: make(chan agentruntime.Event, 4),
				ctx:    ctx,
			}
			cs.sessionID.Store("test-session")
			cs.alive.Store(true)

			cs.handleResult(map[string]any{
				"type":       "result",
				"subtype":    subtype,
				"session_id": "test-session",
			})

			select {
			case evt := <-cs.events:
				if evt.Type != agentruntime.EventResult {
					t.Fatalf("event type = %q, want %q", evt.Type, agentruntime.EventResult)
				}
				if evt.Done {
					t.Errorf("compaction result Done = true, want false (turn must continue)")
				}
			case <-time.After(time.Second):
				t.Fatal("timeout waiting for EventResult")
			}
		})
	}
}

// TestHandleResultNonCompactionSubtypeIsTerminal guards the negative side:
// a regular `type:"result"` event without a compaction subtype must still be
// treated as turn completion (Done=true) — the compaction branch must not
// swallow the real end-of-turn signal.
func TestHandleResultNonCompactionSubtypeIsTerminal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cs := &claudeSession{
		events: make(chan agentruntime.Event, 4),
		ctx:    ctx,
	}
	cs.sessionID.Store("test-session")
	cs.alive.Store(true)

	cs.handleResult(map[string]any{
		"type":       "result",
		"subtype":    "success",
		"result":     "final answer",
		"session_id": "test-session",
	})

	select {
	case evt := <-cs.events:
		if evt.Type != agentruntime.EventResult {
			t.Fatalf("event type = %q, want %q", evt.Type, agentruntime.EventResult)
		}
		if !evt.Done {
			t.Errorf("regular result Done = false, want true (turn must complete)")
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for EventResult")
	}
}

// TestIsCompactionResult covers both accepted subtype spellings and the
// negative cases (missing / empty / unrelated subtype).
func TestIsCompactionResult(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
		want bool
	}{
		{"nil_subtype", map[string]any{"type": "result"}, false},
		{"empty_subtype", map[string]any{"type": "result", "subtype": ""}, false},
		{"success_subtype", map[string]any{"type": "result", "subtype": "success"}, false},
		{"compact_subtype", map[string]any{"type": "result", "subtype": "compact"}, true},
		{"compaction_subtype", map[string]any{"type": "result", "subtype": "compaction"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCompactionResult(tc.raw); got != tc.want {
				t.Errorf("isCompactionResult(%v) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}
