package acpsession

import (
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestClientEmptyToolFailureRetainsFailureStatus(t *testing.T) {
	sink := newEventSink(2)
	client := newClient(t.Context(), t.TempDir(), "default", nil, sink)
	client.beginTurn()
	if err := client.SessionUpdate(t.Context(), acp.SessionNotification{
		SessionId: "session-1",
		Update: acp.UpdateToolCall(
			"call-1",
			acp.WithUpdateStatus(acp.ToolCallStatusFailed),
		),
	}); err != nil {
		t.Fatalf("SessionUpdate: %v", err)
	}

	// A provider may report completion without first sending tool_call. The
	// shared transport publishes its missing start followed by the real result.
	for _, want := range []agentruntime.EventType{agentruntime.EventToolUse, agentruntime.EventToolResult} {
		select {
		case got := <-sink.ch:
			if got.Type != want || got.ToolCallID != "call-1" {
				t.Fatalf("event = %#v, want %s for call-1", got, want)
			}
			if want == agentruntime.EventToolResult {
				if got.ToolStatus != string(acp.ToolCallStatusFailed) || got.ToolSuccess == nil || *got.ToolSuccess {
					t.Fatalf("empty failure lost its status: %#v", got)
				}
				if agentruntime.IsNoiseEvent(got) {
					t.Fatal("empty failed tool result must remain visible")
				}
			}
		default:
			t.Fatalf("missing %s event", want)
		}
	}
}
