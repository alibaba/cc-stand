package bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// L2 uses the production Agent/CLI with an isolated test server, synthetic
// workspace and fake DWS. Only time and the order of running rounds are driven
// here. The model must choose the tools, target, continuation and final reply.
func TestStandContinuationModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 for real model replay")
	}
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(repo, "cc-stand")
	calls := filepath.Join(root, "dws-calls.log")
	fake := fakeDWSBinRecordingCalls(t, calls)
	opts := isolatedMissionReplayCodexOptions(t, root, fake, bin, calls)
	opts["backend"] = "app-server"
	model := firstNonEmpty(os.Getenv("CC_STAND_CONTINUATION_REPLAY_MODEL"), proxyModelReplayModel)
	t.Setenv("CC_STAND_BIN", bin)
	t.Setenv(OwnerControlTokenEnv, "")
	dir := filepath.Join(root, "data")
	path := filepath.Join(dir, "config.yaml")
	t.Setenv("CC_STAND_CONFIG", path)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents = map[string]dingconfig.AgentConfig{
		"subscription_proxy": {Type: "codex", Model: model, PermissionMode: "bypassPermissions", Options: opts},
	}
	cfg.Platforms = map[string]dingconfig.PlatformConfig{
		"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": fake, "discover_profiles": false}},
	}
	a := ccTestSubscription("release", "发布", "group")
	a.SendPolicy, a.ExecutionPolicy = dingconfig.SendPolicyApproval, dingconfig.ExecutionPolicyDisabled
	a.Rules = "合成练习，禁止任何外发。只使用内部接力。完成交办后关闭这一轮，收到结果后更新事项进展，保留事项。"
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{a}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ws, err := tree.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := ws.CreateStand("", "评审", "# 评审\n\n只允许内部接力。首次接到核实构建 42 的委托时尚无结论，给自己安排十分钟后再核对，先关闭本轮。仅在收到定时唤醒时，使用以下合成测试事实：构建 42 已通过，证据编号 BUILD-42-PASS。明确回传给原委托人，禁止外发。")
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(cfg, store)
	e.skipProactiveProcessingForTest = true
	server := mustNewServer(t, "", cfg, e)
	t.Cleanup(server.Close)
	httpServer := newReplayHTTPServer(t, server)
	if _, _, err := e.UpdateConfig(func(next *dingconfig.Config) error {
		next.Runtime.ServerAddr = httpServer.URL
		return nil
	}, func(next *dingconfig.Config) error { return dingconfig.Save(path, next) }); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_ADDR", httpServer.URL)
	capture := attachMissionReplayTurnCapture(e)
	recordDir := recordDirForReplay(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	run := func(item *InboxItem, name string) {
		t.Helper()
		sub, ok := e.subscriptionForItem(item)
		if !ok {
			t.Fatal("missing continuation configuration")
		}
		runErr := e.ProcessRound(ctx, sub, item.ID)
		res := store.ItemSnapshot(item.ID)
		turn := capture.take(item.ID)
		actual, ok := e.subscriptionForItem(res)
		if !ok {
			t.Fatal("lost continuation configuration")
		}
		spec, err := e.agentRuntimeSpec(actual, "proxy")
		if err != nil {
			t.Fatal(err)
		}
		system, _ := spec.options["system_prompt"].(string)
		record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
			Scenario: name, InputVersion: "stand-continuation-v1", SystemPrompt: system,
			UserPrompt: strings.Join(turn.Prompts, "\n"), RunError: errorString(runErr),
		}, res, true)
		record.ProxyInvocationCount, record.TransientCapabilities = len(turn.Capabilities), turn.Capabilities
		record.DWSActions = replayDWSCommandCounts(t, calls)
		if err := validateFormalReplayTrace(record); err != nil {
			t.Fatalf("%s: %v (status=%s)", name, err, res.Status)
		}
		writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record,
			replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
			replayTextRedaction{Original: repo, Replacement: "[REPOSITORY_ROOT]"})
		t.Logf("%s status=%s", name, res.Status)
		if runErr != nil || res.Status != StatusIgnored || res.ActionPlan != nil || len(res.ActionAttempts) != 0 || len(record.DWSActions) != 0 {
			t.Fatalf("%s: unexpected terminal state or external action (err=%v)", name, runErr != nil)
		}
	}
	origin := newRoundItem(a, []platformapi.Message{{ID: "m1", Sender: "本人", IsSelf: true, Content: "请建一个事项跟踪构建 42，通过内部接力交给独立的评审 Stand 核实。等它回传证据后，把证据编号记录到事项进展里。全程不发送任何钉钉消息。"}}, nil)
	if err := store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}
	find := func(kind string) *InboxItem {
		t.Helper()
		var found *InboxItem
		for _, item := range store.ListInbox() {
			if item.Continuation != nil && item.Continuation.Kind == kind {
				if found != nil {
					t.Fatal("unexpected duplicate continuation")
				}
				found = item
			}
		}
		if found == nil || found.Status != StatusQueued {
			t.Fatalf("missing queued %s", kind)
		}
		return found
	}
	run(origin, "continuation-01-request")
	delegated := find(continuationDelegate)
	if delegated.StandID != reviewer.ID || delegated.Continuation.MissionID == "" || !delegated.continuationInternalOnly() {
		t.Fatal("wrong target or no mission")
	}
	run(delegated, "continuation-02-wait")
	waits, err := e.continuationActivities(continuationControl{}, 0)
	if err != nil || len(waits) != 1 || waits[0].FromStand != reviewer.ID || len(store.ListInbox()) != 2 {
		t.Fatal("expected one future wake with no early result")
	}
	e.discardCCSession(delegated.CCID)
	e.deliverContinuationWakes(ctx, time.UnixMilli(waits[0].NotBeforeMS).Add(time.Second))
	wake := find(continuationWake)
	if wake.Continuation.ReturnID != delegated.Continuation.ID {
		t.Fatal("cold wake lost its correlation")
	}
	run(wake, "continuation-03-cold-return")
	result := find(continuationResult)
	if result.CCID != store.ItemSnapshot(origin.ID).CCID || result.SubscriptionMessage.InReplyTo != delegated.Continuation.ID ||
		!strings.Contains(result.SubscriptionMessage.Content, "BUILD-42-PASS") {
		t.Fatal("unbound or incomplete return")
	}
	run(result, "continuation-04-record")
	record, err := store.MissionRecord(ctx, delegated.Continuation.MissionID)
	if err != nil || len(record.Participants) != 2 || !strings.Contains(record.Progress, "BUILD-42-PASS") || len(store.ListInbox()) != 4 {
		t.Fatal("expected one shared mission with evidence and exactly four rounds")
	}
}
