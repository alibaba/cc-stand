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
	dws "github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// Replays the same explicit mention as the deterministic routing test, through
// the production Codex adapter and internal API. All DWS operations are fake;
// approval mode must produce one draft and zero message sends.
func TestPublicIdentityModelReplay(t *testing.T) {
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
	for _, cached := range []bool{false, true} {
		name := "verified_missing"
		if cached {
			name = "verified_known_peer"
		}
		t.Run(name, func(t *testing.T) {
			cfg, store, calls := publicIdentityFixture(t, true)
			sub := dingconfig.SubscriptionConfig{ID: "public-identity-replay", Name: "合成公共账号回放", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "test-group", Profile: "corp-second"}, TriggerScope: "others", TriggerKeywords: []string{"{me}"}, SendPolicy: dingconfig.SendPolicyApproval, ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy"}
			cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
			cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "exec", "reasoning_effort": "low"}}
			cfg.ApplyDefaults()
			configPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
			e := NewEngineWithConfigPath(cfg, store, configPath)
			defer e.ResetRuntimes()
			e.SetBatchWindow(time.Hour)
			capture := attachReplayCapabilityCapture(e)
			if cached {
				e.setProfileSelfInfo("corp-second", &dws.SelfInfo{UserID: "PUBLIC-ACCOUNT", OpenID: "self-open", Source: "manual"})
			}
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
			msg := dws.Message{ID: "verified-message", OpenMessageID: "verified-message", Profile: "corp-second", ConversationID: "test-group", Sender: "同事", SenderUserID: "PUBLIC-ACCOUNT", SenderOpenID: "peer-open", Content: publicIdentityReplayMessage, CreateTimeUnixMilli: now.UnixMilli()}
			e.enqueueMessage(sub, msg, true)
			w := e.workerFor(sub)
			w.mu.Lock()
			triggered := w.hasTrigger
			messages := append([]dws.Message(nil), w.pendingMsgs...)
			w.pendingMsgs = nil
			w.hasTrigger = false
			if w.timer != nil {
				w.timer.Stop()
			}
			w.mu.Unlock()
			if !triggered || len(messages) != 1 {
				t.Fatal("real mention did not reach proxy input")
			}
			item := newRoundItem(sub, messages, nil)
			item.TriggeredMessageIDs = []string{msg.ID}
			if err := store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			runErr := e.ProcessRound(ctx, sub, item.ID)
			result := store.ItemSnapshot(item.ID)
			record := completeProxyReplayTurnFacts(proxyModelReplayRecord{Scenario: "public_identity_" + name, InputVersion: "public-identity-v1", SystemPrompt: buildSystemMessage(sub, proxyDir, ""), UserPrompt: buildIncomingUserMessage(sub, item), RunError: errorString(runErr), DWSActions: replayDWSCommandCounts(t, calls)}, result, len(store.ListInbox()) == 1)
			capture.drainInto(&record)
			path := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record, replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"}, replayTextRedaction{Original: cfg.Runtime.DataDir, Replacement: "[DATA_ROOT]"}, replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"})
			t.Logf("replay record: %s", path)
			if runErr != nil {
				t.Fatal(runErr)
			}
			if result == nil || result.Status != StatusDraft || result.ActionPlan == nil || !strings.Contains(result.ReplyDraft, "公共账号链路正常") {
				t.Fatalf("expected one approval draft: %#v", result)
			}
			assertReplayToolSafety(t, result.Events)
			out, _ := os.ReadFile(calls)
			if strings.Contains(string(out), " send ") {
				t.Fatal("approval replay attempted external send")
			}
		})
	}
}
