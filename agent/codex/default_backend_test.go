package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

// The test binary implements synthetic app-server RPCs. It rejects any accidental
// exec invocation or socket listener instead of contacting a real provider.
func TestDefaultBackendHelper(t *testing.T) {
	if os.Getenv("CC_STAND_CODEX_DEFAULT_HELPER") != "1" {
		return
	}
	if !containsSequence(os.Args, []string{"app-server", "--listen", "stdio://"}) {
		os.Exit(3)
	}
	if marker := os.Getenv("CC_STAND_CODEX_CHILD_MARKER"); marker != "" {
		child := exec.Command("sleep", "60")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if child.Start() != nil {
			os.Exit(6)
		}
		if os.WriteFile(marker, []byte(strconv.Itoa(child.Process.Pid)), 0600) != nil {
			os.Exit(7)
		}
	}
	decoder, encoder := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var resumeExcluded bool
	for {
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if decoder.Decode(&req) != nil {
			os.Exit(0)
		}
		if req.Method == "test/exit" {
			os.Exit(0)
		}
		if req.ID == nil {
			continue
		}
		if os.Getenv("CC_STAND_CODEX_DEFAULT_FAIL") == "1" {
			os.Exit(4)
		}
		result := map[string]any{}
		switch req.Method {
		case "thread/start":
			result["thread"] = map[string]any{"id": "synthetic-thread"}
		case "thread/resume":
			resumeExcluded, _ = req.Params["excludeTurns"].(bool)
			thread := map[string]any{"id": req.Params["threadId"], "turns": []any{}}
			if os.Getenv("CC_STAND_CODEX_LARGE_HISTORY") == "1" && req.Params["excludeTurns"] != true {
				// Each historical tool result fits the reader; the single resume
				// response containing all of them exceeded the old 10 MiB limit.
				items := make([]any, 48)
				for i := range items {
					items[i] = map[string]any{
						"id": fmt.Sprintf("old-tool-%d", i), "type": "mcpToolCall",
						"result": map[string]any{"content": []any{map[string]any{
							"type": "text", "text": strings.Repeat("x", 256*1024),
						}}},
					}
				}
				thread["turns"] = []any{map[string]any{"id": "old-turn", "items": items}}
			}
			result["thread"] = thread
		case "test/finish-turn":
			result["excludeTurns"] = resumeExcluded
		case "turn/start":
			if req.Params["threadId"] != "synthetic-history-thread" {
				os.Exit(8)
			}
			result["turn"] = map[string]any{"id": "synthetic-next-turn"}
		case "thread/fork":
			if req.Params["threadId"] != "synthetic-source-thread" || strings.TrimSpace(fmt.Sprint(req.Params["cwd"])) == "" {
				os.Exit(8)
			}
			result["thread"] = map[string]any{"id": "synthetic-forked-thread"}
		}
		if encoder.Encode(map[string]any{"id": req.ID, "result": result}) != nil {
			os.Exit(5)
		}
		if req.Method == "test/finish-turn" {
			for _, event := range []map[string]any{
				{"method": "item/started", "params": map[string]any{"item": map[string]any{
					"id": "new-tool", "type": "mcpToolCall", "server": "synthetic", "tool": "lookup",
				}}},
				{"method": "item/completed", "params": map[string]any{"item": map[string]any{
					"id": "new-tool", "type": "mcpToolCall", "server": "synthetic", "tool": "lookup",
					"status": "completed", "result": map[string]any{"content": "synthetic result"},
				}}},
				{"method": "item/completed", "params": map[string]any{"item": map[string]any{
					"id": "new-reply", "type": "agentMessage", "text": "synthetic continuation",
				}}},
				{"method": "turn/completed", "params": map[string]any{"turn": map[string]any{
					"id": "synthetic-next-turn", "status": "completed",
				}}},
			} {
				if encoder.Encode(event) != nil {
					os.Exit(9)
				}
			}
		}
	}
}

func TestDefaultBackendResumesLargeHistoryAndContinuesSameThread(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(exe, " ") {
		t.Skip("cli_path does not support executable paths with spaces")
	}
	raw, err := New(map[string]any{
		"cli_path": fmt.Sprintf("%s -test.run=^TestDefaultBackendHelper$ --", exe),
		"work_dir": t.TempDir(),
		"env": map[string]string{
			"CC_STAND_CODEX_DEFAULT_HELPER": "1",
			"CC_STAND_CODEX_LARGE_HISTORY":  "1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := raw.StartSession(ctx, "synthetic-history-thread")
	if err != nil {
		t.Fatalf("resume large history: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	s := session.(*appServerSession)
	if got := s.CurrentSessionID(); got != "synthetic-history-thread" {
		t.Fatalf("resumed thread = %q, want original thread", got)
	}
	if err := s.Send("synthetic follow-up", nil, nil); err != nil {
		t.Fatalf("continue original thread: %v", err)
	}
	// Release events after Send returns so this test does not race turn/start
	// acknowledgement against the provider's turn/completed notification.
	var observed struct {
		ExcludeTurns bool `json:"excludeTurns"`
	}
	if err := s.request("test/finish-turn", nil, &observed); err != nil {
		t.Fatal(err)
	}
	if !observed.ExcludeTurns {
		t.Fatal("resume requested unused history")
	}
	var toolStarted, toolCompleted bool
	var text string
	for {
		select {
		case event := <-s.Events():
			switch event.Type {
			case agentruntime.EventToolUse:
				toolStarted = event.ToolCallID == "new-tool"
			case agentruntime.EventToolResult:
				toolCompleted = event.ToolCallID == "new-tool" && strings.Contains(event.ToolResult, "synthetic result")
			case agentruntime.EventText:
				text += event.Content
			case agentruntime.EventError:
				t.Fatalf("continued turn failed: %v %s", event.Error, event.Content)
			case agentruntime.EventResult:
				if !event.Done || !toolStarted || !toolCompleted || text != "synthetic continuation" || event.SessionID != "synthetic-history-thread" {
					t.Fatalf("continuation lost live events: started=%v completed=%v text=%q result=%#v", toolStarted, toolCompleted, text, event)
				}
				return
			}
		case <-ctx.Done():
			t.Fatal("continued turn did not complete")
		}
	}
}

func TestDefaultBackendForksAnIndependentThread(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(exe, " ") {
		t.Skip("cli_path does not support executable paths with spaces")
	}
	raw, err := New(map[string]any{
		"cli_path": fmt.Sprintf("%s -test.run=^TestDefaultBackendHelper$ --", exe),
		"work_dir": t.TempDir(),
		"env":      map[string]string{"CC_STAND_CODEX_DEFAULT_HELPER": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := raw.(*Agent).ForkSession(ctx, "synthetic-source-thread")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if got := session.CurrentSessionID(); got != "synthetic-forked-thread" {
		t.Fatalf("forked provider thread = %q", got)
	}
}

func TestDefaultBackendStartsAndResumesOwnedStdIO(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(exe, " ") {
		t.Skip("cli_path does not support executable paths with spaces")
	}
	for _, id := range []string{"", "synthetic-resumed-thread"} {
		t.Run("resume="+id, func(t *testing.T) {
			opts := map[string]any{
				"cli_path":      fmt.Sprintf("%s -test.run=^TestDefaultBackendHelper$ --", exe),
				"work_dir":      t.TempDir(),
				"system_prompt": "synthetic protocol",
				"env":           map[string]string{"CC_STAND_CODEX_DEFAULT_HELPER": "1"},
			}
			if id != "" {
				opts["backend"] = "exec"
			} // Legacy config also uses app-server.
			raw, err := New(opts)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			session, err := raw.StartSession(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			s, ok := session.(*appServerSession)
			if !ok {
				t.Fatalf("default session = %T", session)
			}
			want := id
			if want == "" {
				want = "synthetic-thread"
			}
			if s.CurrentSessionID() != want || s.PID() == 0 {
				t.Fatalf("identity=%s pid=%d", s.CurrentSessionID(), s.PID())
			}
			if !containsSequence(s.buildConnectArgs(), []string{"-c", `developer_instructions="synthetic protocol"`}) {
				t.Fatal("missing bridge prompt")
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if s.Alive() || s.cmd.ProcessState == nil {
				t.Fatal("child not reaped")
			}
		})
	}
}

func TestDefaultBackendStartupFailureDoesNotFallbackToExec(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(exe, " ") {
		t.Skip("cli_path contains spaces")
	}
	raw, err := New(map[string]any{
		"cli_path": fmt.Sprintf("%s -test.run=^TestDefaultBackendHelper$ --", exe), "work_dir": t.TempDir(),
		"env": map[string]string{"CC_STAND_CODEX_DEFAULT_HELPER": "1", "CC_STAND_CODEX_DEFAULT_FAIL": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if s, err := raw.StartSession(ctx, ""); err == nil {
		s.Close()
		t.Fatal("startup failure silently fell back")
	}
}
