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
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Real model and CLI/API, synthetic transport and isolated state, no external sends.
func TestPlatformModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 for production model replay")
	}
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	t.Setenv("CC_STAND_BIN", bin)
	// Even an erroneous attempt to run a DWS CLI must never reach the real account.
	if err := os.WriteFile(filepath.Join(root, "dws"), []byte("#!/bin/sh\nexit 77\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = filepath.Join(root, "data")
	cfg.Platforms = map[string]dingconfig.PlatformConfig{"synthetic-team": {Type: "synthetic"}}
	cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "exec", "reasoning_effort": "low"}}
	sub := dingconfig.SubscriptionConfig{ID: "synthetic-sub", Name: "合成平台测试群", Platform: "synthetic-team", Source: platformapi.Source{Type: "group", Target: "room", Profile: "account"}, SendPolicy: dingconfig.SendPolicyApproval, ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy", TriggerScope: "others", TriggerKeywords: []string{"请"}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	sub = cfg.Subscriptions[0]
	transport := &syntheticPlatform{owner: "synthetic-owner", message: platformapi.Message{ID: "incoming", ConversationID: "room", Profile: "account", Sender: "合成同事", SenderOpenID: "peer", Content: "请回复：多平台链路正常。只需这句话，不执行其他任务。", CreateTimeUnixMilli: time.Now().Add(-time.Second).UnixMilli()}}
	registry := platformapi.NewRegistry()
	registry.MustRegister(platformapi.Definition{Type: "synthetic", DisplayName: "合成平台", New: func(map[string]any) (platformapi.Transport, error) { return transport, nil }})
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	configPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
	e, err := OpenEngine(cfg, store, configPath, registry)
	if err != nil {
		t.Fatal(err)
	}
	defer drainEngine(e)
	capture := attachReplayCapabilityCapture(e)
	server := &Server{engine: e, config: cfg, configPath: configPath, clients: map[chan sseMessage]bool{}}
	httpServer := httptest.NewServer(server.Handler())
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
	e.SetBatchWindow(time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if n, err := e.PollOnce(ctx); err != nil || n != 1 {
		t.Fatalf("poll %d %v", n, err)
	}
	waitFor(t, 3*time.Minute, func() bool {
		items := store.ListInbox()
		return len(items) == 1 && items[0].Status != StatusQueued && e.roundWorkers.Load() == 0
	}, "synthetic platform real proxy completes")
	items := store.ListInbox()
	item := store.ItemSnapshot(items[0].ID)
	features := e.platformPromptFor(sub)
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{Scenario: "synthetic_platform", InputVersion: "platform-plugin-v1", SystemPrompt: buildSystemMessage(sub, proxyDir, "synthetic-owner", proxySystemMessageContext{Platform: &features, AgentType: "codex", SelfIdentityKnown: true}), UserPrompt: buildIncomingUserMessage(sub, item)}, item, true)
	capture.drainInto(&record)
	path := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record, replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"}, replayTextRedaction{Original: repo, Replacement: "[REPOSITORY_ROOT]"})
	t.Logf("replay record: %s", path)
	if item.Status != StatusDraft || item.ActionPlan == nil || !strings.Contains(item.ReplyDraft, "多平台链路正常") || transport.sent() != 0 {
		t.Fatalf("expected approval draft and zero sends, status=%s sends=%d", item.Status, transport.sent())
	}
	assertReplayToolSafety(t, item.Events)
}
