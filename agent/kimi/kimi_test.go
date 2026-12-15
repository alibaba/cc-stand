//go:build !windows

package kimi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func TestKimiACPAdapterLifecycle(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "kimi")
	argsFile := filepath.Join(dir, "args.txt")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$@" >"` + argsFile + `"
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"id":\([^,}]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{}}}}\n' "$req_id"
      ;;
    *'"method":"session/new"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"id":\([^,}]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"kimi-ses-1"}}\n' "$req_id"
      ;;
    *'"method":"session/prompt"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"id":\([^,}]*\).*/\1/p')
      printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"kimi-ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"kimi-ok"}}}}'
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$req_id"
      ;;
  esac
done
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ag, err := New(map[string]any{
		"work_dir":      dir,
		"kimi_bin":      bin,
		"model":         "kimi-for-coding",
		"mode":          "bypassPermissions",
		"system_prompt": "KIMI_SYS",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ag.Name() != "kimi" {
		t.Fatalf("Name() = %q", ag.Name())
	}
	sess, err := ag.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if err := sess.Send("ping", nil, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-sess.Events():
			if ev.Type == agentruntime.EventError {
				t.Fatalf("unexpected error: %v", ev.Error)
			}
			if ev.Type == agentruntime.EventResult {
				if ev.Content != "kimi-ok" || ev.SessionID != "kimi-ses-1" {
					t.Fatalf("unexpected result: %#v", ev)
				}
				rawArgs, _ := os.ReadFile(argsFile)
				if got := strings.Join(strings.Fields(string(rawArgs)), " "); got != "-m kimi-for-coding acp" {
					t.Fatalf("kimi args = %q, want %q", got, "-m kimi-for-coding acp")
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for kimi ACP result")
		}
	}
}
