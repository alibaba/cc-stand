//go:build !windows

package qwen

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/oneshotcli"
)

func TestQwenFailureOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, line, stderr, want string
		exitErr                  error
		cancelled                bool
	}{
		{name: "object error", line: `{"type":"result","is_error":true,"error":{"message":"model unavailable"}}`, stderr: "try later", want: "qwen: model unavailable: try later"},
		{name: "string error", line: `{"type":"error","error":"quota exceeded"}`, stderr: "quota exceeded", want: "qwen: quota exceeded"},
		{name: "error in result", line: `{"type":"result","subtype":"failed","result":"invalid model"}`, want: "qwen: invalid model"},
		{name: "unspecified error", line: `{"type":"result","subtype":"error"}`, want: "qwen: qwen execution failed"},
		{name: "process failure", line: "not JSON", exitErr: errors.New("exit 2"), stderr: "invalid argument", want: "qwen: exit 2: invalid argument"},
		{name: "interrupted after output", line: `{"type":"result","result":"partial"}`, cancelled: true, want: "qwen turn cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := prepareQwenTurn(t.Context(), "", oneshotcli.TurnInput{IsResume: true, SessionID: "previous"})
			if err != nil {
				t.Fatal(err)
			}
			plan.OnLine(tc.line, func(ev agentruntime.Event) { t.Fatalf("unexpected event: %#v", ev) })
			out := plan.Finalize(tc.exitErr, tc.cancelled, tc.stderr, nil)
			if out.Err == nil || out.Err.Error() != tc.want || out.Content != "" || out.SessionID != "previous" {
				t.Fatalf("outcome = %+v, want error %q and previous session", out, tc.want)
			}
		})
	}
}

func TestQwenStreamJSONAndResume(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "qwen")
	argsLog := filepath.Join(dir, "args.log")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >>"` + argsLog + `"
cat >/dev/null
printf '%s\n' '{"type":"system","session_id":"qwen-s-9"}'
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"lookup-1","name":"lookup","input":{"key":"sample"}}]}}'
printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"lookup-1","content":"found"}]}}'
printf '%s\n' '{"type":"assistant","session_id":"qwen-s-9","message":{"content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"qwen answer"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","session_id":"qwen-s-9","result":"qwen answer","usage":{"input_tokens":30,"output_tokens":10,"cache_read_input_tokens":5}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ag, err := New(map[string]any{
		"work_dir": dir,
		"qwen_bin": bin,
		"model":    "qwen3-coder-plus",
		"mode":     "yolo",
	})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := ag.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	waitRes := func() agentruntime.Event {
		t.Helper()
		deadline := time.After(5 * time.Second)
		var tools []agentruntime.Event
		for {
			select {
			case ev := <-sess.Events():
				if ev.Type == agentruntime.EventToolUse || ev.Type == agentruntime.EventToolResult {
					tools = append(tools, ev)
				}
				if ev.Type == agentruntime.EventError {
					t.Fatalf("unexpected error: %v", ev.Error)
				}
				if ev.Type == agentruntime.EventResult {
					if len(tools) != 2 || tools[0].Type != agentruntime.EventToolUse || tools[0].ToolName != "lookup" ||
						tools[0].ToolInput != `{"key":"sample"}` || tools[0].ToolCallID != "lookup-1" ||
						tools[1].Type != agentruntime.EventToolResult || tools[1].ToolCallID != "lookup-1" || tools[1].ToolResult != "found" {
						t.Fatalf("unexpected tool exchange: %#v", tools)
					}
					return ev
				}
			case <-deadline:
				t.Fatal("timed out waiting for qwen result")
			}
		}
	}

	if err := sess.Send("q1", nil, nil); err != nil {
		t.Fatal(err)
	}
	r1 := waitRes()
	if r1.Content != "qwen answer" || r1.SessionID != "qwen-s-9" || r1.InputTokens != 30 {
		t.Fatalf("unexpected r1: %#v", r1)
	}

	if err := sess.Send("q2", nil, nil); err != nil {
		t.Fatal(err)
	}
	r2 := waitRes()
	if r2.Content != "qwen answer" || r2.SessionID != r1.SessionID ||
		r2.InputTokens != 0 || r2.OutputTokens != 0 || r2.CacheReadInputTokens != 0 {
		t.Fatalf("resumed result must preserve session without charging cumulative usage twice: %#v", r2)
	}

	logged, _ := os.ReadFile(argsLog)
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "--resume qwen-s-9") || !strings.Contains(lines[0], "--yolo") {
		t.Fatalf("unexpected qwen args:\n%s", string(logged))
	}
}
