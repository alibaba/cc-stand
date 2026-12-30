package bridge

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// Replay the L1 fixtures from polling to a real Codex turn and approval draft.
// Neither enqueueMessage nor newRoundItem is used to bypass ingestion here.
func TestProfileIngressModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 for production model replay")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build replay: %v\n%s", err, out)
	}
	t.Setenv("CC_STAND_BIN", bin)
	var scenarios []profileIngressScenario
	for _, tc := range profileIngressScenarios {
		switch tc.name {
		case "ordinary_direct_unread", "public_group_unread", "missing_identity_verified_mention", "self_read_catchup_failure":
			scenarios = append(scenarios, tc)
		}
		if tc.name == "ordinary_direct_unread" {
			tc.name = "history_first_then_direct_unread"
			scenarios = append(scenarios, tc)
		}
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			e, store, cfg, calls, _ := newProfileIngressFixture(t, tc)
			cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: "codex", Model: firstNonEmpty(strings.TrimSpace(os.Getenv("CC_STAND_MODEL_REPLAY_MODEL")), proxyModelReplayModel), PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "exec", "reasoning_effort": "low"}}
			configPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
			e.configPath = configPath
			sub := cfg.Subscriptions[0]
			capture := attachReplayCapabilityCapture(e)
			s := &Server{engine: e, config: cfg, configPath: configPath, clients: map[chan sseMessage]bool{}}
			httpServer := httptest.NewServer(s.Handler())
			defer httpServer.Close()
			cfg.Runtime.ServerAddr = httpServer.URL
			if err := dingconfig.Save(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CC_STAND_CONFIG", configPath)
			proxyDir := ProxyWorkDir(cfg.Runtime.DataDir, sub.ID)
			now := time.Now()
			if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			historyFirst := tc.name == "history_first_then_direct_unread"
			if historyFirst {
				history, err := e.QueryHistory(ctx, sub.ID, 0, 0, 10)
				if err != nil || history.MessagesReturned != 1 || store.Seen(sub.ID, "incoming-one") || len(eventCounts(t, e)) != 0 || len(store.ListInbox()) != 0 {
					t.Fatalf("history-first step: count=%d err=%v", history.MessagesReturned, err)
				}
			}
			if _, err := e.PollOnce(ctx); err != nil {
				t.Fatal(err)
			}
			flushProfileIngress(t, e, sub)
			inbox := store.ListInbox()
			if len(inbox) != 1 || inbox[0].ConsoleOrigin || !store.MessageInInbox(sub.ID, "incoming-one") {
				t.Fatal("polling did not create exactly one incoming turn")
			}
			item := inbox[0]
			waitFor(t, 3*time.Minute, func() bool { return e.roundWorkers.Load() == 0 }, "production proxy turn completes")
			result := store.ItemSnapshot(item.ID)
			if historyFirst {
				retry, stop := context.WithTimeout(t.Context(), 20*time.Second)
				defer stop()
				if _, err := e.PollOnce(retry); err != nil {
					t.Fatal(err)
				}
				flushProfileIngress(t, e, sub)
				if len(store.LoadMessages(sub.ID, 0, 0, 10)) != 1 || len(store.ListInbox()) != 1 || !store.Seen(sub.ID, "incoming-one") || e.roundWorkers.Load() != 0 {
					t.Fatal("retry duplicated the IM archive or started a second turn")
				}
			}
			record := completeProxyReplayTurnFacts(proxyModelReplayRecord{Scenario: "profile_ingress_" + tc.name, InputVersion: "profile-ingress-v1", SystemPrompt: buildSystemMessage(sub, proxyDir, ""), UserPrompt: buildIncomingUserMessage(sub, item), DWSActions: replayDWSCommandCounts(t, calls)}, result, len(store.ListInbox()) == 1)
			capture.drainInto(&record)
			path := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record, replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"}, replayTextRedaction{Original: cfg.Runtime.DataDir, Replacement: "[DATA_ROOT]"}, replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"})
			t.Logf("replay record: %s", path)
			if result == nil || result.Status != StatusDraft || result.ActionPlan == nil || !strings.Contains(result.ReplyDraft, "公共账号链路正常") {
				t.Fatalf("expected exactly one matching approval draft, got status %s", itemStatus(result))
			}
			assertReplayToolSafety(t, result.Events)
			out, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), " send ") {
				t.Fatal("approval replay attempted external send")
			}
		})
	}
}
