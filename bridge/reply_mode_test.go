package bridge

import (
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestFormatIntermediateEvent(t *testing.T) {
	tests := []struct {
		name      string
		evt       agentruntime.Event
		wantPfx   string
		wantEmpty bool
	}{
		{
			name:    "thinking",
			evt:     agentruntime.Event{Type: agentruntime.EventThinking, Content: "让我分析一下这个问题"},
			wantPfx: "💭 让我分析",
		},
		{
			name:      "empty thinking",
			evt:       agentruntime.Event{Type: agentruntime.EventThinking, Content: "  "},
			wantEmpty: true,
		},
		{
			name:    "tool_use",
			evt:     agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolInput: "git status"},
			wantPfx: "🔧 Bash\ngit status",
		},
		{
			name:    "tool_use no input",
			evt:     agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: "Read"},
			wantPfx: "🔧 Read",
		},
		{
			name:    "tool_result success",
			evt:     agentruntime.Event{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolResult: "On branch main"},
			wantPfx: "📎 Bash ✅",
		},
		{
			name:    "tool_result error",
			evt:     agentruntime.Event{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolStatus: "error", ToolResult: "exit code 1"},
			wantPfx: "📎 Bash ❌",
		},
		{
			name:      "text not forwarded",
			evt:       agentruntime.Event{Type: agentruntime.EventText, Content: "hello"},
			wantEmpty: true,
		},
		{
			name:      "result not forwarded",
			evt:       agentruntime.Event{Type: agentruntime.EventResult, Content: "done"},
			wantEmpty: true,
		},
		{
			name:      "permission not forwarded",
			evt:       agentruntime.Event{Type: agentruntime.EventPermissionRequest},
			wantEmpty: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatIntermediateEvent(tt.evt)
			if tt.wantEmpty {
				if got != "" {
					t.Errorf("expected empty, got %q", got)
				}
				return
			}
			if !strings.HasPrefix(got, tt.wantPfx) {
				t.Errorf("got %q, want prefix %q", got, tt.wantPfx)
			}
		})
	}
}

func TestFormatIntermediateEventTruncates(t *testing.T) {
	long := strings.Repeat("啊", maxIntermediateLen+100)
	evt := agentruntime.Event{Type: agentruntime.EventThinking, Content: long}
	got := formatIntermediateEvent(evt)
	runes := []rune(got)
	// "💭 " = 2 runes + maxIntermediateLen + "…"
	limit := 2 + maxIntermediateLen + 1
	if len(runes) > limit {
		t.Errorf("len(runes) = %d, want <= %d", len(runes), limit)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("expected truncation suffix …, got %q", got[len(got)-4:])
	}
}
