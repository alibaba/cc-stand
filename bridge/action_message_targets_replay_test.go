package bridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cc-stand/dingconfig"
)

// The same console instruction and historical messages as L1, with production
// prompts, Codex adapter and CLI/API. DWS is always the fixture executable.
func TestProxyModelReplayHistoricalMessageReaction(t *testing.T) {
	runHistoricalActionModelReplay(t, "reaction", historicalReactionInstruction)
}

func TestProxyModelReplayHistoricalNativeMention(t *testing.T) {
	runHistoricalActionModelReplay(t, "native_mention", nativeMentionInstruction)
}

func runHistoricalActionModelReplay(t *testing.T, scenario, instruction string) {
	t.Helper()
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Proxy model replay")
	}
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skip("codex is unavailable")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build replay CLI: %v\n%s", err, output)
	}
	t.Setenv("CC_STAND_BIN", bin)
	recordDir := recordDirForReplay(t)
	for _, policy := range []string{dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		t.Run(policy, func(t *testing.T) {
			engine, sub, itemID, callsPath := newHistoricalActionFixture(t, policy)
			engine.updateItem(itemID, func(item *InboxItem) { item.Instructions[0].Content = instruction })
			cfg := engine.cfg
			cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": "app_server", "reasoning_effort": "low"},
			}
			cfg.Subscriptions[0].ExecutionPolicy = dingconfig.ExecutionPolicyDisabled
			sub = cfg.Subscriptions[0]
			capture := attachReplayCapabilityCapture(engine)
			server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
			handler := server.Handler()
			httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/internal/proxy/context" {
					turn, err := engine.ResolveProxyTurnContext(sub.ID)
					t.Logf("context authorization: present=%v matches=%v active=%v", r.Header.Get(ProxyTurnCapabilityHeader) != "", r.Header.Get(ProxyTurnCapabilityHeader) == turn.Capability, err == nil)
				}
				handler.ServeHTTP(w, r)
			}))
			defer httpServer.Close()
			// Runtime.ServerAddr is a listen address, not a URL. Passing a URL
			// makes history construct http://http//host:port during this replay.
			addr := strings.TrimPrefix(httpServer.URL, "http://")
			cfg.Runtime.ServerAddr = addr
			configPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
			if err := dingconfig.Save(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CC_STAND_CONFIG", configPath)
			t.Setenv("CC_STAND_ADDR", addr)
			engine.configPath = configPath
			engine.controlAddr.Store(addr)
			proxyDir := ProxyWorkDir(cfg.Runtime.DataDir, sub.ID)
			now := time.Now()
			if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
				t.Fatal(err)
			}
			item := engine.store.ItemSnapshot(itemID)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			runErr := engine.ProcessRound(ctx, sub, itemID)
			result := engine.store.ItemSnapshot(itemID)
			inputVersion := "subscription-message-targets-v1"
			if scenario == "native_mention" {
				inputVersion = "native-mentions-v2"
			}
			record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
				Scenario: "historical_message_" + scenario + "_" + policy, InputVersion: inputVersion,
				SystemPrompt: buildSystemMessage(sub, proxyDir, ""), UserPrompt: buildIncomingUserMessage(sub, item),
				Status: itemStatus(result), ActionPlan: itemActionPlan(result), Events: itemEvents(result),
				RunError: errorString(runErr), DWSActions: replayDWSCommandCounts(t, callsPath),
			}, result, len(engine.store.ListInbox()) == 1)
			capture.drainInto(&record)
			writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record)
			if runErr != nil {
				t.Fatal(runErr)
			}
			wantStatus, wantWrites := StatusSent, 1
			if policy == dingconfig.SendPolicyApproval {
				wantStatus, wantWrites = StatusDraft, 0
			}
			if result == nil || result.Status != wantStatus || result.ActionPlan == nil || len(result.ActionPlan.Actions) != 1 {
				t.Fatalf("unexpected model result: status=%s plan=%#v", itemStatus(result), itemActionPlan(result))
			}
			action := result.ActionPlan.Actions[0]
			command, writeCommand, forbiddenCommand := "react", "chat message add-emoji", "chat message send"
			if scenario == "native_mention" {
				command, writeCommand, forbiddenCommand = "reply", "chat message send", "chat message reply"
				if action.Type != ActionTypeReply || action.Quote || action.Content != "请确认材料" || len(action.MentionSenderMessageIDs) != 1 || action.MentionSenderMessageIDs[0] != "history-followup" || len(action.AdditionalOpenIDs) != 0 {
					t.Fatalf("model chose wrong mention target: %#v", action)
				}
				out, err := engine.prepareReply(context.Background(), sub, result, action)
				if err != nil || !strings.HasPrefix(out.Text, "<@open-history-b> 请确认材料") {
					t.Fatalf("model reply lacks native mention: %#v, %v", out, err)
				}
			} else if action.Type != ActionTypeReact || action.AnchorMessageID != "history-thanks" || action.Emoji != "比心" {
				t.Fatalf("model chose wrong historical reaction: %#v", action)
			}
			var historyUsed, actionUsed bool
			for _, event := range result.Events {
				if event.Type == "tool_use" {
					historyUsed = historyUsed || strings.Contains(event.ToolInput, " history ")
					actionUsed = actionUsed || strings.Contains(event.ToolInput, " "+command+" ")
					if scenario == "native_mention" {
						actionUsed = actionUsed || strings.Contains(event.ToolInput, " act ")
					}
				}
			}
			if !historyUsed || !actionUsed {
				t.Fatalf("model did not use history/%s: history=%v action=%v", command, historyUsed, actionUsed)
			}
			calls, _ := os.ReadFile(callsPath)
			if strings.Count(string(calls), writeCommand) != wantWrites || strings.Contains(string(calls), forbiddenCommand) {
				t.Fatalf("unexpected DWS actions: %s", calls)
			}
			if scenario == "native_mention" && wantWrites > 0 && (!strings.Contains(string(calls), "--text <@open-history-b> 请确认材料") || !strings.Contains(string(calls), "--at-open-dingtalk-ids open-history-b")) {
				t.Fatalf("DWS did not receive native mention pair: %s", calls)
			}
			if len(result.AllMessages()) != 0 {
				t.Fatal("historical action became a round input")
			}
		})
	}
}
