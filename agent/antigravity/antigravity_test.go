//go:build !windows

package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/oneshotcli"
)

func TestAntigravityTerminalErrors(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, line, log, stderr, want string
		exitErr                       error
		cancelled                     bool
	}{
		{name: "print timed out with partial output", line: "partial", log: "Print mode: timed out after 3 polls", want: "antigravity: print mode timed out"},
		{name: "last provider error despite clean exit", log: "agent executor error: transient\nagent executor error: quota", want: "antigravity: quota"},
		{name: "failed process with diagnostics", exitErr: errors.New("exit 1"), log: "agent executor error: quota", stderr: "try later", want: "antigravity: quota: try later"},
		{name: "structured provider failure", line: `{"result":{"status":"FAILED","error":"model unavailable","response":"partial"}}`, want: "antigravity: model unavailable"},
		{name: "structured failure without detail", line: `{"result":{"status":"FAILED"}}`, want: "antigravity: agy status FAILED"},
		{name: "interrupted", line: "partial", cancelled: true, want: "antigravity turn cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := prepareAntigravityTurn(t.Context(), bin, oneshotcli.TurnInput{SessionID: "previous", IsResume: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(plan.Cleanup)
			i := slices.Index(plan.Args, "--log-file")
			if i < 0 || i+1 >= len(plan.Args) {
				t.Fatal("no log file passed to CLI")
			}
			if err := os.WriteFile(plan.Args[i+1], []byte(tc.log), 0o600); err != nil {
				t.Fatal(err)
			}
			plan.OnLine(tc.line, func(agentruntime.Event) {})
			out := plan.Finalize(tc.exitErr, tc.cancelled, tc.stderr, nil)
			if out.Err == nil || out.Err.Error() != tc.want || out.Content != "" || out.SessionID != "previous" {
				t.Fatalf("outcome = %+v, want error %q and previous session", out, tc.want)
			}
		})
	}
}

func TestAntigravityLegacyPlainTextAndLogConversationResume(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	argsLog := filepath.Join(dir, "args.log")
	script := `#!/bin/sh
set -eu
if [ "${1:-}" = "--help" ]; then
  printf 'Usage of agy:\n  -p  Run prompt\n  --conversation  Resume\n'
  exit 0
fi
printf '%s\n' "$*" >>"` + argsLog + `"
logfile=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --log-file)
      logfile="$2"
      shift 2
      ;;
    --output-format)
      echo "unexpected --output-format on 1.0.x" >&2
      exit 2
      ;;
    *)
      shift
      ;;
  esac
done
if [ -n "$logfile" ]; then
  printf 'I1130 12:00:00.000000 123 printmode.go:130] Print mode: conversation=b8b263a4-4b2f-4339-acc9-78b248e2b606, sending message\n' >"$logfile"
fi
printf 'agy plain reply\n'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ag, err := New(map[string]any{
		"work_dir":        dir,
		"antigravity_bin": bin,
		"mode":            "yolo",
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
		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev := <-sess.Events():
				if ev.Type == agentruntime.EventError {
					t.Fatalf("unexpected error: %v", ev.Error)
				}
				if ev.Type == agentruntime.EventResult {
					return ev
				}
			case <-deadline:
				t.Fatal("timed out waiting for agy result")
			}
		}
	}

	if err := sess.Send("hello agy", nil, nil); err != nil {
		t.Fatal(err)
	}
	r1 := waitRes()
	wantID := "b8b263a4-4b2f-4339-acc9-78b248e2b606"
	if r1.Content != "agy plain reply" || r1.SessionID != wantID {
		t.Fatalf("unexpected r1: %#v", r1)
	}

	if err := sess.Send("follow up", nil, nil); err != nil {
		t.Fatal(err)
	}
	_ = waitRes()

	logged, _ := os.ReadFile(argsLog)
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "--conversation "+wantID) {
		t.Fatalf("expected --conversation on turn 2, got:\n%s", string(logged))
	}
}

func TestAntigravityStreamJSONMode(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "agy-new")
	script := `#!/bin/sh
set -eu
if [ "${1:-}" = "--help" ]; then
  printf 'Usage of agy:\n  --output-format  stream-json\n'
  exit 0
fi
tool='{"event":"step_update","conversation_id":"11111111-2222-3333-4444-555555555555","step_update":{"step_index":0,"state":"DONE","step_type":"tool","tool_info":{"name":"lookup","parameters":{"key":"sample"},"output":"found"},"usage":{"input_tokens":3,"cache_write_tokens":4}}}'
printf '%s\n' "$tool" "$tool"
printf '%s\n' '{"event":"step_update","step_update":{"conversation_id":"11111111-2222-3333-4444-555555555555","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"streamed reply","usage":{"input_tokens":15,"output_tokens":5}}}'
printf '%s\n' '{"event":"result","result":{"conversation_id":"11111111-2222-3333-4444-555555555555","status":"SUCCESS","response":"streamed reply","usage":{"input_tokens":18,"output_tokens":5,"cache_write_tokens":4}}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ag, err := New(map[string]any{"work_dir": dir, "agy_bin": bin, "mode": "yolo"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := ag.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if err := sess.Send("hi", nil, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	var toolEvents []agentruntime.Event
	for {
		select {
		case ev := <-sess.Events():
			if ev.Type == agentruntime.EventToolUse || ev.Type == agentruntime.EventToolResult {
				toolEvents = append(toolEvents, ev)
			}
			if ev.Type == agentruntime.EventError {
				t.Fatalf("unexpected error: %v", ev.Error)
			}
			if ev.Type == agentruntime.EventResult {
				if ev.Content != "streamed reply" || ev.InputTokens != 18 || ev.OutputTokens != 5 || ev.CacheCreationInputTokens != 4 {
					t.Fatalf("unexpected stream-json result: %#v", ev)
				}
				if len(toolEvents) != 2 {
					t.Fatalf("repeated DONE update produced %d tool events, want 2", len(toolEvents))
				}
				call, result := toolEvents[0], toolEvents[1]
				if call.Type != agentruntime.EventToolUse || call.ToolName != "lookup" || call.ToolInput != `{"key":"sample"}` ||
					result.Type != agentruntime.EventToolResult || result.ToolResult != "found" ||
					call.ToolCallID == "" || call.ToolCallID != result.ToolCallID || call.SessionID != ev.SessionID || result.SessionID != ev.SessionID {
					t.Fatalf("tool events did not identify the same call and session: %#v", toolEvents)
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out")
		}
	}
}
