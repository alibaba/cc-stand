//go:build !windows

package qoder

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestQoderACPArgsUseOnlyACPTransport(t *testing.T) {
	args := qoderACPArgs(qoderACPConfig{
		workDir: "/tmp/work", model: "ultimate", mode: "default",
		systemPrompt: "system contract", name: "task name",
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{"--acp", "--cwd /tmp/work", "--model ultimate", "--append-system-prompt system contract", "--name task name"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("ACP args %q missing %q", joined, want)
		}
	}
	for _, forbidden := range []string{"--input-format", "--output-format", "stream-json", "--print"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("ACP args retained legacy transport flag %q: %q", forbidden, joined)
		}
	}
}

func TestQoderACPSessionNewPromptAndResume(t *testing.T) {
	workDir := t.TempDir()
	argsPath, messagesPath := installFakeQoderACP(t, `
case "$line" in
  *'"method":"initialize"'*)
    printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"list":{},"resume":{},"close":{}},"promptCapabilities":{"image":true}}}}'
    ;;
  *'"method":"session/new"'*)
    printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"qoder-new-session"}}'
    ;;
  *'"method":"session/resume"'*)
    printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{}}'
    ;;
  *'"method":"session/prompt"'*)
    sid='qoder-new-session'
    case "$line" in *'qoder-existing-session'*) sid='qoder-existing-session';; esac
    printf '%s\n' "{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"$sid\",\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"hello from ACP\"}}}}"
    printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn","usage":{"inputTokens":3,"outputTokens":4,"totalTokens":7}}}'
    ;;
  *'"method":"session/close"'*)
    printf '%s\n' '{"jsonrpc":"2.0","id":4,"result":{}}'
    ;;
esac`)

	newSession, err := newQoderSession(context.Background(), workDir, "ultimate", "default", "", "system contract", []string{"QODER_TEST_ENV=1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := newSession.SetSessionName("ACP task"); err != nil {
		t.Fatal(err)
	}
	if err := newSession.Send("hello", nil, nil); err != nil {
		t.Fatal(err)
	}
	result := waitQoderResult(t, newSession.Events())
	if result.Content != "hello from ACP" || result.SessionID != "qoder-new-session" || result.InputTokens != 3 || result.OutputTokens != 4 {
		t.Fatalf("new ACP result = %#v", result)
	}
	if got := newSession.CurrentSessionID(); got != "qoder-new-session" {
		t.Fatalf("new session id = %q", got)
	}
	if err := newSession.Close(); err != nil {
		t.Fatal(err)
	}

	argsData, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	args := string(argsData)
	if !strings.Contains(args, "--acp") || !strings.Contains(args, "--append-system-prompt") || !strings.Contains(args, "--name") {
		t.Fatalf("qoder ACP argv = %q", args)
	}
	messages, err := os.ReadFile(messagesPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(messages), `"method":"session/new"`) || !strings.Contains(string(messages), `"method":"session/prompt"`) || !strings.Contains(string(messages), `"method":"session/close"`) {
		t.Fatalf("new ACP messages = %s", messages)
	}

	_, resumeMessagesPath := installFakeQoderACP(t, `
case "$line" in
  *'"method":"initialize"'*)
    printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"resume":{}},"promptCapabilities":{}}}}'
    ;;
  *'"method":"session/resume"'*) printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{}}' ;;
  *'"method":"session/prompt"'*)
    printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"qoder-existing-session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"resumed"}}}}'
    printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}'
    ;;
esac`)
	resumed, err := newQoderSession(context.Background(), workDir, "", "default", "qoder-existing-session", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.Send("continue", nil, nil); err != nil {
		t.Fatal(err)
	}
	if result := waitQoderResult(t, resumed.Events()); result.Content != "resumed" || result.SessionID != "qoder-existing-session" {
		t.Fatalf("resumed ACP result = %#v", result)
	}
	_ = resumed.Close()
	resumeMessages, err := os.ReadFile(resumeMessagesPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resumeMessages), `"method":"session/resume"`) || !strings.Contains(string(resumeMessages), "qoder-existing-session") {
		t.Fatalf("resume ACP messages = %s", resumeMessages)
	}
}

func TestListQoderACPSessionsPaginatesAndPreservesCWD(t *testing.T) {
	workDir := t.TempDir()
	otherWorkDir := t.TempDir()
	cwdJSON, _ := json.Marshal(workDir)
	otherCWDJSON, _ := json.Marshal(otherWorkDir)
	argsPath, messagesPath := installFakeQoderACP(t, `
case "$line" in
  *'"method":"initialize"'*)
    printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"list":{},"resume":{}},"promptCapabilities":{}}}}'
    ;;
  *'"method":"session/list"'*'"cursor":"next"'*)
    printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{"sessions":[{"sessionId":"qoder-2","cwd":`+string(cwdJSON)+`,"title":"Second","updatedAt":"2026-08-31T01:02:03Z"}]}}'
    ;;
  *'"method":"session/list"'*)
    printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"sessions":[{"sessionId":"qoder-1","cwd":`+string(cwdJSON)+`,"title":"First","updatedAt":"2026-08-31T01:01:03Z"},{"sessionId":"other","cwd":`+string(otherCWDJSON)+`,"title":"Other"}],"nextCursor":"next"}}'
    ;;
esac`)

	sessions, err := listQoderACPSessions(context.Background(), qoderACPConfig{
		workDir: workDir, model: "ultimate", mode: "yolo",
		systemPrompt: "execution system prompt", name: "execution task",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Fatalf("Qoder ACP sessions = %#v", sessions)
	}
	canonicalWorkDir, err := canonicalQoderWorkDir(workDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range sessions {
		if session.CWD != canonicalWorkDir || session.Status != agentruntime.AgentSessionStatusUnknown || !session.Resumable || session.Source != "acp" {
			t.Fatalf("Qoder ACP session mapping = %#v", session)
		}
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	joinedArgs := strings.Join(strings.Fields(string(args)), " ")
	if !strings.Contains(joinedArgs, "--acp") || !strings.Contains(joinedArgs, "--cwd ") {
		t.Fatalf("Qoder ACP discovery args = %q", joinedArgs)
	}
	if strings.Contains(joinedArgs, canonicalWorkDir) {
		t.Fatalf("Qoder ACP discovery initialized in target cwd: %q", joinedArgs)
	}
	messages, err := os.ReadFile(messagesPath)
	if err != nil {
		t.Fatal(err)
	}
	canonicalWorkDirJSON, err := json.Marshal(canonicalWorkDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(messages), "\n") {
		if strings.Contains(line, `"method":"session/list"`) && !strings.Contains(line, `"cwd":`+string(canonicalWorkDirJSON)) {
			t.Fatalf("Qoder ACP discovery did not scope provider list to canonical cwd: %s", line)
		}
	}
	for _, forbidden := range []string{"--model", "--append-system-prompt", "--name", "--dangerously-skip-permissions"} {
		if strings.Contains(joinedArgs, forbidden) {
			t.Fatalf("Qoder ACP discovery retained execution-only flag %q: %q", forbidden, joinedArgs)
		}
	}
}

func installFakeQoderACP(t *testing.T, handler string) (string, string) {
	t.Helper()
	binDir := t.TempDir()
	argsPath := filepath.Join(binDir, "args.txt")
	messagesPath := filepath.Join(binDir, "messages.txt")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$QODER_ARGS_FILE"
if [ -n "${QODER_PWD_FILE:-}" ]; then
  pwd > "$QODER_PWD_FILE"
fi
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$QODER_MESSAGES_FILE"
` + handler + `
done
`
	path := filepath.Join(binDir, "qodercli")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QODER_ARGS_FILE", argsPath)
	t.Setenv("QODER_MESSAGES_FILE", messagesPath)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsPath, messagesPath
}

func waitQoderResult(t *testing.T, events <-chan agentruntime.Event) agentruntime.Event {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("Qoder events closed before result")
			}
			if event.Type == agentruntime.EventError {
				t.Fatalf("Qoder ACP error: %v", event.Error)
			}
			if event.Type == agentruntime.EventResult {
				return event
			}
		case <-timer.C:
			t.Fatal("timeout waiting for Qoder ACP result")
		}
	}
}
