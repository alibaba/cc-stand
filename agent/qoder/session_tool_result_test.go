package qoder

import (
	"context"
	"os"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestQoderSession_RealToolResult(t *testing.T) {
	if os.Getenv("QODER_INTEGRATION") == "" {
		t.Skip("set QODER_INTEGRATION=1 to run")
	}

	agent, err := New(map[string]any{"work_dir": t.TempDir(), "mode": "yolo", "model": "efficient"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sess, err := agent.StartSession(context.Background(), "")
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()

	if err := sess.Send("Use the Bash tool to run exactly: sh -c 'exit 75'. It prints nothing. Then report the exit code.", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	timeout := time.After(3 * time.Minute)
	for {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatal("events channel closed before a tool result arrived")
			}
			if ev.Type == agentruntime.EventToolResult {
				if ev.ToolStatus != string(acp.ToolCallStatusFailed) {
					t.Errorf("ToolStatus = %q, want failed", ev.ToolStatus)
				}
				if ev.ToolSuccess == nil || *ev.ToolSuccess {
					t.Errorf("ToolSuccess = %v, want false", ev.ToolSuccess)
				}
				if agentruntime.IsNoiseEvent(ev) {
					t.Error("real tool result was classified as noise")
				}
				return
			}
			if ev.Type == agentruntime.EventResult {
				t.Fatal("turn ended without emitting a tool result event")
			}
		case <-timeout:
			t.Fatal("timeout waiting for a tool result event")
		}
	}
}
