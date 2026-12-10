//go:build !windows

package acpsession

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func TestDescriptorLaunchAndDiscovery(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, delivery := range []ModelDeliveryMode{ModelViaCLI, ModelViaSessionRPC} {
		t.Run(string(delivery), func(t *testing.T) {
			var params SessionLaunchParams
			ag, err := NewDescriptorAgent(Descriptor{
				ID:            "fixture",
				ModelDelivery: delivery,
				ModelConfigID: "model-choice",
				BuildArgs: func(p SessionLaunchParams) []string {
					params = p
					return []string{"acp"}
				},
			}, map[string]any{"bin_path": bin, "system_prompt": "session instructions"})
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			ag.SetWorkDir(dir)
			ag.SetModel("model-A")
			ag.SetMode("bypassPermissions")
			env := []string{"DESCRIPTOR_TEST_ENV=original"}
			ag.SetSessionEnv(env)
			env[0] = "DESCRIPTOR_TEST_ENV=changed"
			for _, discovery := range []bool{true, false} {
				cfg := ag.sessionConfig(discovery)
				cfg.Args(dir, "session-name")
				want := SessionLaunchParams{WorkDir: dir, Name: "session-name", Mode: "default"}
				var rpcModel string
				if !discovery {
					want.Model, want.SystemPrompt, want.Mode = "model-A", "session instructions", "yolo"
					if delivery == ModelViaSessionRPC {
						rpcModel = want.Model
					}
				}
				if params != want || cfg.Command != bin || cfg.WorkDir != dir || cfg.SystemPrompt != want.SystemPrompt ||
					cfg.Mode != want.Mode || cfg.Model != rpcModel || cfg.ModelConfigID != "model-choice" {
					t.Errorf("discovery=%v: args input=%+v, rpc model=%q, mode=%q, prompt=%q", discovery, params, cfg.Model, cfg.Mode, cfg.SystemPrompt)
				}
				if !slices.Contains(cfg.Env, "DESCRIPTOR_TEST_ENV=original") {
					t.Errorf("discovery=%v: session lost its environment snapshot", discovery)
				}
			}
		})
	}
}

func TestDescriptorAgentAndInlineProviderErrorPromotion(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "mock-acp")
	script := `#!/bin/sh
set -eu
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"id":\([^,}]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{}}}}\n' "$req_id"
      ;;
    *'"method":"session/new"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"id":\([^,}]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"desc-ses-1"}}\n' "$req_id"
      ;;
    *'"method":"session/prompt"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"id":\([^,}]*\).*/\1/p')
      case "$line" in
        *'TRIGGER_INLINE_ERR'*)
          printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"desc-ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Sorry, test-model didn'\''t answer after 3 tries.\nProvider said: HTTP 404 model retired"}}}}'
          printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$req_id"
          ;;
        *)
          printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"desc-ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ok-reply"}}}}'
          printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$req_id"
          ;;
      esac
      ;;
  esac
done
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	def := Definition(Descriptor{
		ID:            "mockacp",
		DisplayName:   "Mock ACP",
		DefaultBinary: "mock-acp",
		ModelDelivery: ModelViaCLI,
	})
	ag, err := def.New(map[string]any{"work_dir": dir, "mockacp_bin": bin, "mode": "auto"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := ag.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	if err := sess.Send("TRIGGER_INLINE_ERR", nil, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-sess.Events():
			if ev.Type == agentruntime.EventResult {
				t.Fatalf("expected inline provider failure to emit EventError, got EventResult: %#v", ev)
			}
			if ev.Type == agentruntime.EventError {
				if !strings.Contains(ev.Error.Error(), "HTTP 404") {
					t.Fatalf("unexpected error: %v", ev.Error)
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for inline provider error")
		}
	}
}
