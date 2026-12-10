package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestClaudeSessionUsesOnlyExplicitSystemPrompt(t *testing.T) {
	argsPath := filepath.Join(t.TempDir(), "claude-args.json")
	t.Setenv("CC_STAND_CLAUDE_ARGS_HELPER", "1")
	t.Setenv("CC_STAND_CLAUDE_ARGS_PATH", argsPath)

	const bridgePrompt = "cc-stand bridge-owned system prompt"
	session, err := newClaudeSession(
		context.Background(),
		t.TempDir(),
		os.Args[0],
		[]string{"-test.run=^TestClaudePromptArgsHelperProcess$", "--"},
		"",
		"",
		"",
		"",
		"default",
		bridgePrompt,
		false,
		nil,
		nil,
		nil,
		false,
		agentruntime.SpawnOptions{},
		0,
		false,
	)
	if err != nil {
		t.Fatalf("newClaudeSession: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	select {
	case event := <-session.Events():
		if event.SessionID != "prompt-contract-session" {
			t.Fatalf("session init event = %#v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for fake Claude init event")
	}

	data, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatalf("read captured Claude args: %v", err)
	}
	var args []string
	if err := json.Unmarshal(data, &args); err != nil {
		t.Fatalf("decode captured Claude args: %v", err)
	}

	var prompts []string
	for i, arg := range args {
		switch arg {
		case "--system-prompt":
			if i+1 >= len(args) {
				t.Fatalf("--system-prompt has no value: %v", args)
			}
			prompts = append(prompts, args[i+1])
		case "--append-system-prompt":
			t.Fatalf("Claude argv contains an implicit appended system prompt: %v", args)
		}
	}
	if len(prompts) != 1 || prompts[0] != bridgePrompt {
		t.Fatalf("Claude system prompts = %#v, want exactly %#v", prompts, []string{bridgePrompt})
	}
	joined := strings.Join(args, "\n")
	for _, legacy := range []string{"cc-connect send", "cc-connect cron", "cc-connect relay"} {
		if strings.Contains(joined, legacy) {
			t.Fatalf("Claude argv contains legacy instruction %q", legacy)
		}
	}
}

func TestClaudePromptArgsHelperProcess(t *testing.T) {
	if os.Getenv("CC_STAND_CLAUDE_ARGS_HELPER") != "1" {
		return
	}
	args := os.Args
	for i, arg := range args {
		if arg == "--" {
			args = args[i+1:]
			break
		}
	}
	data, err := json.Marshal(args)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := os.WriteFile(os.Getenv("CC_STAND_CLAUDE_ARGS_PATH"), data, 0o600); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if _, err := fmt.Fprintln(os.Stdout, `{"type":"system","subtype":"init","session_id":"prompt-contract-session"}`); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}
