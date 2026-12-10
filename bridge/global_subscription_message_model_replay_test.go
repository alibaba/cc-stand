package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// The same simple/Mission cases as TestGlobalSubscriptionMessageDelegationAndScopedReplies,
// using production prompts, model, CLI and HTTP. Only DWS and execution order are isolated.
func TestGlobalSubscriptionMessagesModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 for real model replay")
	}
	for _, global := range []bool{false, true} {
		for _, withMission := range []bool{false, true} {
			name := map[bool]string{false: "standard-", true: "global-"}[global] + map[bool]string{false: "simple", true: "mission"}[withMission]
			t.Run(name, func(t *testing.T) {
				root := t.TempDir()
				repo, err := filepath.Abs("..")
				if err != nil {
					t.Fatal(err)
				}
				bin := strings.TrimSpace(os.Getenv("CC_STAND_MODEL_REPLAY_BIN"))
				if bin == "" {
					bin = filepath.Join(repo, "cc-stand")
				}
				bin, err = filepath.Abs(bin)
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("CC_STAND_BIN", bin)
				calls := filepath.Join(root, "dws-calls.log")
				fake := fakeDWSBinRecordingCalls(t, calls)
				options := isolatedMissionReplayCodexOptions(t, root, fake, bin, calls)
				cfg := dingconfig.DefaultConfig()
				cfg.Runtime.DataDir = filepath.Join(root, "data")
				cfg.Runtime.AllowCrossSubscriptionCoordination = false
				cfg.Agents = map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: options}}
				cfg.Platforms = map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": fake, "discover_profiles": false}}}
				off, on := false, true
				cfg.Subscriptions = nil
				for _, id := range []string{"global", "recipient"} {
					cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{
						ID: "sub-replay-" + id, Name: id, Platform: "dingtalkdws", AgentRole: dingconfig.AgentRoleStandard,
						Source:     dingconfig.SourceConfig{Type: "user", Target: "synthetic-" + id, Profile: "synthetic"},
						SendPolicy: dingconfig.SendPolicyApproval, Mode: dingconfig.ModeTranslatePrivate,
						ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy",
						ReplyDisclaimer: &off, AllowExtendedSend: true, AllowCrossSubscriptionCoordination: &off,
						Rules: "这是合成验证。只在 Agent 之间内部沟通，不发送钉钉消息，不修改订阅配置。",
					})
				}
				if global {
					cfg.Subscriptions[0].AgentRole = dingconfig.AgentRoleGlobal
				} else {
					cfg.Subscriptions[0].AllowCrossSubscriptionCoordination = &on
				}
				cfg.Subscriptions[0].Name = "cc-stand global"
				cfg.Subscriptions[0].Source.Type = "group"
				cfg.ApplyDefaults()
				store, err := NewStore(cfg.Runtime.DataDir)
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				engine := NewEngine(cfg, store)
				defer engine.ResetRuntimes()
				engine.skipProactiveProcessingForTest = true
				engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fake, "discover_profiles": false})
				capture := attachMissionReplayTurnCapture(engine)
				server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
				httpServer := newReplayHTTPServer(t, server)
				cfg.Runtime.ServerAddr = httpServer.URL
				configPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
				if err := dingconfig.Save(configPath, cfg); err != nil {
					t.Fatal(err)
				}
				t.Setenv("CC_STAND_CONFIG", configPath)
				t.Setenv("CC_STAND_DATA_DIR", cfg.Runtime.DataDir)
				// Pin CLI routing to this isolated server even if config validation changes.
				// A replay must never fall back to the owner's running service on :8420.
				t.Setenv("CC_STAND_ADDR", httpServer.URL)
				preflightCtx, cancelPreflight := context.WithTimeout(context.Background(), 30*time.Second)
				output, preflightErr := exec.CommandContext(preflightCtx, bin, "subs", "list", "--json").CombinedOutput()
				cancelPreflight()
				if preflightErr != nil || !strings.Contains(string(output), "sub-replay-global") || !strings.Contains(string(output), "sub-replay-recipient") {
					t.Fatalf("isolated CLI routing preflight failed: %v\n%s", preflightErr, output)
				}
				for _, sub := range cfg.Subscriptions {
					if _, err := writeInitialMemoryWorkspace(ProxyWorkDir(cfg.Runtime.DataDir, sub.ID), sub, nil, time.Now(), time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(ProxyWorkDir(cfg.Runtime.DataDir, cfg.Subscriptions[1].ID), "memory.md"), []byte("# 已验证事实\n\n兼容测试已通过。\n"), 0600); err != nil {
					t.Fatal(err)
				}

				recordDir := os.Getenv("CC_STAND_MODEL_REPLAY_OUT")
				if recordDir == "" {
					recordDir = t.TempDir()
				}
				if err := os.MkdirAll(recordDir, 0755); err != nil {
					t.Fatal(err)
				}
				run := func(item *InboxItem, stage string) {
					t.Helper()
					sub, _ := engine.subscription(item.SubscriptionID)
					ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
					defer cancel()
					runErr := engine.ProcessRound(ctx, sub, item.ID)
					result := store.ItemSnapshot(item.ID)
					captured := capture.take(item.ID)
					record := completeProxyReplayTurnFacts(proxyModelReplayRecord{Scenario: "global-" + name + "-" + stage, InputVersion: "coordination-autonomous-v2", SystemPrompt: buildSystemMessage(engine.effectiveProxyPromptSubscription(sub), ProxyWorkDir(cfg.Runtime.DataDir, sub.ID), ""), UserPrompt: strings.Join(captured.Prompts, "\n"), RunError: errorString(runErr)}, result, true)
					record.ProxyInvocationCount = len(captured.Capabilities)
					record.TransientCapabilities = captured.Capabilities
					path := writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record, replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"}, replayTextRedaction{Original: repo, Replacement: "[REPOSITORY_ROOT]"})
					t.Logf("%s status=%s evidence=%s", stage, result.Status, path)
					if runErr != nil || result.Status != StatusIgnored || len(result.ActionAttempts) != 0 {
						t.Fatalf("internal-only Turn failed: status=%s err=%v", result.Status, runErr)
					}
				}
				a, b := cfg.Subscriptions[0], cfg.Subscriptions[1]
				body := "请向 recipient（sub-replay-recipient）核验兼容测试结果。只在内部处理，不发钉钉。"
				if withMission {
					body = "请持续跟进 recipient（sub-replay-recipient）的兼容测试，未通过就协调修复并复核，直到通过为止；记录已有结果和下一步，完成后结束跟进。只在内部处理，不发钉钉。"
				}
				origin := newRoundItem(a, []platformapi.Message{{ID: "synthetic-owner-request", Sender: "本人", IsSelf: true, Content: body}}, nil)
				if err := store.UpsertItem(origin); err != nil {
					t.Fatal(err)
				}
				pending := func(from, to string) *InboxItem {
					t.Helper()
					var result *InboxItem
					for _, item := range store.ListInbox() {
						m := item.SubscriptionMessage
						if m != nil && m.From == from && m.To == to && item.Status == StatusQueued {
							if result != nil {
								t.Fatal("duplicate internal request")
							}
							result = item
						}
					}
					if result == nil {
						t.Fatalf("no queued message %s -> %s", from, to)
					}
					return result
				}
				run(origin, "dispatch")
				request := pending(a.ID, b.ID)
				if request.SubscriptionMessage.SenderGlobalAuthority != global || (request.SubscriptionMessage.MissionID != "") != withMission {
					t.Fatal("wrong request mode or missing administrator authorization")
				}
				run(request, "reply")
				reply := pending(b.ID, a.ID)
				if !strings.Contains(reply.SubscriptionMessage.Content, "通过") || reply.SubscriptionMessage.MissionID != request.SubscriptionMessage.MissionID {
					t.Fatal("reply lost verified fact or Mission association")
				}
				run(reply, "receive")
				for _, item := range store.ListInbox() {
					if item.SubscriptionMessage != nil && item.Status != StatusIgnored {
						t.Fatal("unexpected extra work or acknowledgement loop")
					}
				}
				page, err := store.MissionRecords(context.Background(), a.ID, "", true, 0, 25)
				wantRecords := 0
				if withMission {
					wantRecords = 1
				}
				if err != nil || len(page.Records) != wantRecords || (withMission && (page.Records[0].ArchivedAt == nil || !strings.Contains(page.Records[0].Progress, "通过"))) {
					t.Fatalf("wrong Mission outcome: count=%d err=%v", len(page.Records), err)
				}
				if len(store.ListInbox()) != 3 || len(engine.cfg.Subscriptions) != 2 {
					t.Fatal("replay created unexpected work or subscriptions")
				}
				for _, sub := range engine.cfg.Subscriptions {
					wantOn := !global && sub.ID == a.ID
					if sub.AllowCrossSubscriptionCoordination == nil || *sub.AllowCrossSubscriptionCoordination != wantOn {
						t.Fatal("replay changed a coordination switch")
					}
				}
				dwsLog, err := os.ReadFile(calls)
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				for _, line := range strings.Split(strings.TrimSpace(string(dwsLog)), "\n") {
					if line != "" && !strings.HasPrefix(line, "profile list") && !strings.HasPrefix(line, "chat message list-") {
						t.Fatalf("internal-only replay attempted an unexpected DWS operation: %s", line)
					}
				}
				manifest, _ := json.MarshalIndent(map[string]any{"scenario": name, "turns": 3, "missions": wantRecords, "real_dws_writes": 0, "l3": "not run"}, "", "  ")
				if err := os.WriteFile(filepath.Join(recordDir, fmt.Sprintf("global-%s-manifest.json", name)), manifest, 0644); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
