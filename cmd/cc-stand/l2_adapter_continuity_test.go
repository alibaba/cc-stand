package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/cliresolve"
)

// TestL2AdapterContinuityProbe runs a strictly no-tool, zero-DWS-write 2-turn
// continuity probe against real locally installed CLIs when
// CC_STAND_L2_ADAPTERS is set (comma-separated agent names, e.g. "hermes,kimi,qoder").
func TestL2AdapterContinuityProbe(t *testing.T) {
	raw := strings.TrimSpace(os.Getenv("CC_STAND_L2_ADAPTERS"))
	if raw == "" {
		t.Skip("set CC_STAND_L2_ADAPTERS=<agent1,agent2> to run live L2 adapter probe")
	}
	defer cliresolve.EnableHostFallbackForProbe()()

	for _, name := range strings.Split(raw, ",") {
		agentType := strings.TrimSpace(name)
		if agentType == "" {
			continue
		}
		t.Run(agentType, func(t *testing.T) {
			workDir := t.TempDir()
			opts := map[string]any{
				"work_dir": workDir,
				"mode":     "bypassPermissions",
			}
			if binOverride := strings.TrimSpace(os.Getenv("CC_STAND_L2_BIN_" + strings.ToUpper(agentType))); binOverride != "" {
				opts["bin_path"] = binOverride
				opts[agentType+"_bin"] = binOverride
			}
			ag, err := agentruntime.CreateAgent(agentType, opts)
			if err != nil {
				t.Fatalf("CreateAgent(%s): %v", agentType, err)
			}
			defer ag.Stop()

			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()

			sess1, err := ag.StartSession(ctx, "")
			if err != nil {
				t.Fatalf("StartSession(fresh): %v", err)
			}
			if err := sess1.Send("Remember the token L2-NONCE-731 and reply with the exact token ACK-731 only. Do not run any tools or touch any files.", nil, nil); err != nil {
				_ = sess1.Close()
				t.Fatalf("Send(turn 1): %v", err)
			}
			res1, err := waitProbeTurn(ctx, sess1.Events())
			_ = sess1.Close()
			if err != nil {
				t.Logf("%s turn 1 returned error (e.g. unauthenticated CLI): %v", agentType, err)
				return
			}
			sid := strings.TrimSpace(res1.SessionID)
			t.Logf("%s turn 1 ok: session_id=%q reply=%q in_tok=%d out_tok=%d",
				agentType, sid, strings.TrimSpace(res1.Content), res1.InputTokens, res1.OutputTokens)
			if sid == "" {
				t.Fatalf("%s returned empty session_id on turn 1", agentType)
			}

			sess2, err := ag.StartSession(ctx, sid)
			if err != nil {
				t.Fatalf("StartSession(resume %s): %v", sid, err)
			}
			defer sess2.Close()
			if err := sess2.Send("What L2-NONCE token did I ask you to remember in the previous message? Reply with that exact token only. Do not run any tools.", nil, nil); err != nil {
				t.Fatalf("Send(turn 2): %v", err)
			}
			res2, err := waitProbeTurn(ctx, sess2.Events())
			if err != nil {
				t.Fatalf("%s turn 2 resume error: %v", agentType, err)
			}
			t.Logf("%s turn 2 ok: session_id=%q reply=%q", agentType, res2.SessionID, strings.TrimSpace(res2.Content))
			if !strings.Contains(res2.Content, "731") {
				t.Fatalf("%s turn 2 reply %q did not recall L2-NONCE-731 (resume continuity broken)", agentType, res2.Content)
			}
		})
	}
}

func waitProbeTurn(ctx context.Context, events <-chan agentruntime.Event) (agentruntime.Event, error) {
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return agentruntime.Event{}, context.Canceled
			}
			if ev.Type == agentruntime.EventError {
				return ev, ev.Error
			}
			if ev.Type == agentruntime.EventResult {
				return ev, nil
			}
		case <-ctx.Done():
			return agentruntime.Event{}, ctx.Err()
		}
	}
}
