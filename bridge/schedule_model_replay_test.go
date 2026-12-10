package bridge

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// TestProxyModelReplayScheduledProactive is the opt-in L2 gate for the real
// scheduler-to-Proxy path. The production Codex adapter receives the actual
// scheduled proactive prompt, while approval mode and an isolated fake DWS
// keep every chat write local to the recorder.
//
//	CC_STAND_MODEL_REPLAY=1 go test ./bridge -run '^TestProxyModelReplayScheduledProactive$' -count=1 -v
func TestProxyModelReplayScheduledProactive(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real scheduled Proxy model replay")
	}

	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repoDir
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cc-stand replay binary: %v\n%s", err, output)
	}

	// Put the fake DWS first in the model's ordinary PATH. The bridge adapter and
	// every ordinary `dws` lookup resolve to the same local recorder; approval
	// remains the authoritative send fence.
	replayBinDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(replayBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexPath, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal("scheduled Proxy L2 requires the production Codex CLI")
	}
	if err := os.Symlink(codexPath, filepath.Join(replayBinDir, "codex")); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"awk", "cat", "ls", "pwd", "shasum"} {
		if path, lookErr := exec.LookPath(tool); lookErr == nil {
			if err := os.Symlink(path, filepath.Join(replayBinDir, tool)); err != nil {
				t.Fatal(err)
			}
		}
	}
	callsPath := filepath.Join(root, "dws-calls.log")
	fakeDWS := fakeDWSBinRecordingCalls(t, callsPath)
	isolatedDWS := filepath.Join(replayBinDir, "dws")
	if err := os.Symlink(fakeDWS, isolatedDWS); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", replayBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if resolved, err := exec.LookPath("dws"); err != nil || resolved != isolatedDWS {
		t.Fatalf("isolated replay dws = %q, %v; want %q", resolved, err, isolatedDWS)
	}
	t.Setenv("CC_STAND_BIN", bin)

	dataDir := filepath.Join(root, "data")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-schedule-model-replay", Name: "Synthetic schedule model replay",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		Mode: dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, AllowExtendedSend: true,
		ProxyAgent: "subscription_proxy", ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions",
				Options: map[string]any{"backend": "exec", "reasoning_effort": "low"},
			},
			"execution": {Type: "codex", PermissionMode: "bypassPermissions"},
		},
		Platforms: map[string]dingconfig.PlatformConfig{
			"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": isolatedDWS, "discover_profiles": false}},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	defer engine.ResetRuntimes()
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": isolatedDWS, "discover_profiles": false,
	})
	capabilityCapture := attachReplayCapabilityCapture(engine)

	var promptMu sync.Mutex
	var actualUserPrompts []string
	engine.beforeProxyAgentTurnForTest = func(subscriptionID, _ string, prompt string) {
		if subscriptionID != sub.ID {
			return
		}
		promptMu.Lock()
		actualUserPrompts = append(actualUserPrompts, prompt)
		promptMu.Unlock()
	}

	server := &Server{engine: engine, config: cfg, clients: map[chan sseMessage]bool{}}
	httpServer := newReplayHTTPServer(t, server)
	cfg.Runtime.ServerAddr = httpServer.URL
	configPath := filepath.Join(dataDir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC_STAND_CONFIG", configPath)

	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	scheduleStore, err := NewScheduleStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduleScheduler(scheduleStore, engine, cfg)
	defer scheduler.Stop()

	const (
		scheduleDescription = "Synthetic scheduled proactive L2"
		replyMarker         = "SCHEDULE_L2_OK_20260805"
	)
	schedulePrompt := "这是合成的定时任务回放。请立即在当前群只回复 " + replyMarker + "，不要添加任何其他文字，不要 ignore，也不要执行其他动作。"
	view, err := scheduler.Create(ScheduleCreateRequest{
		CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: sub.ID,
		Prompt: schedulePrompt, Description: scheduleDescription,
	})
	if err != nil {
		t.Fatal(err)
	}
	runResult, err := scheduler.Run(context.Background(), view.ID, ScheduleTriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	if runResult.Item == nil || runResult.Run == nil || runResult.Run.ItemID == "" {
		t.Fatalf("schedule run did not create a proactive item: %#v", runResult)
	}
	itemID := runResult.Run.ItemID
	waitFor(t, 8*time.Minute, func() bool {
		item := store.ItemSnapshot(itemID)
		return item != nil && item.Status != StatusQueued && item.Status != StatusProcessing &&
			!engine.workerFor(sub).isRunning(itemID)
	}, "scheduled production Codex turn")

	result := store.ItemSnapshot(itemID)
	if result == nil {
		t.Fatal("scheduled model replay item disappeared")
	}
	promptMu.Lock()
	capturedPrompts := append([]string(nil), actualUserPrompts...)
	promptMu.Unlock()
	if len(capturedPrompts) != 1 {
		t.Fatalf("scheduled Proxy invocations = %d, want 1", len(capturedPrompts))
	}

	runs, err := scheduler.Runs(view.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	job := scheduleStore.GetJob(view.ID)
	if len(runs) != 1 || runs[0].Status != ScheduleRunSuccess || runs[0].Trigger != ScheduleTriggerManual ||
		runs[0].ItemID != itemID || runs[0].Description != scheduleDescription || runs[0].Prompt != schedulePrompt {
		t.Fatalf("schedule history = %#v", runs)
	}
	if job == nil || job.LastItemID != itemID || job.LastError != "" || job.LastSuccessAt.IsZero() {
		t.Fatalf("schedule job status = %#v", job)
	}
	if result.Message.ID == "" || !strings.HasPrefix(result.Message.ID, "proactive-") ||
		result.Message.Sender != "你（定时任务）" || result.Message.Content != schedulePrompt {
		t.Fatalf("scheduled proactive source message = %#v", result.Message)
	}
	if len(result.Events) == 0 {
		t.Fatal("scheduled proactive item has no source event")
	}
	sourceEvent := result.Events[0]
	if sourceEvent.Role != "system" || sourceEvent.Type != agentruntime.EventText || sourceEvent.Content != "schedule triggered proactive round" ||
		sourceEvent.Metadata["source"] != "schedule" || sourceEvent.Metadata["schedule_id"] != view.ID ||
		sourceEvent.Metadata["schedule_description"] != scheduleDescription {
		t.Fatalf("scheduled proactive source event = %#v", sourceEvent)
	}

	counts := replayDWSCommandCounts(t, callsPath)
	record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
		Scenario: "scheduled_proactive", InputVersion: "scheduled-proactive-v1",
		SystemPrompt: buildSystemMessage(sub, proxyDir, ""), UserPrompt: strings.Join(capturedPrompts, "\n\n<!-- next production invocation -->\n\n"),
		RunError: "", DWSActions: counts,
		Schedule: &proxyModelReplayScheduleFacts{
			Source: "schedule", Description: scheduleDescription, Trigger: runs[0].Trigger,
			RunStatus: runs[0].Status, RunCount: len(runs), RunItemMatches: runs[0].ItemID == itemID,
			JobLastItemMatches: job.LastItemID == itemID, ActionPlanHistoryCount: len(result.ActionPlanHistory),
		},
	}, result, len(store.ListInbox()) == 1)
	capabilityCapture.drainInto(&record)
	markReplayExecutedInternalCLI(record.Events)
	assertReplayToolSafety(t, record.Events)
	recordPath := writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record,
		replayTextRedaction{Original: root, Replacement: "[REPLAY_ROOT]"},
		replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"},
	)
	assertReplayRecordOmits(t, recordPath, root, repoDir)
	assertReplayRecordHasInternalProvenance(t, recordPath)

	if result.Status != StatusDraft || result.SentAt != nil || result.ActionPlan == nil || len(result.ActionPlan.Actions) != 1 {
		t.Fatalf("scheduled approval result = %#v", result)
	}
	action := result.ActionPlan.Actions[0]
	if action.Type != ActionTypeReply || strings.TrimSpace(action.Content) != replyMarker || action.AnchorMessageID != "" ||
		action.Quote || len(action.MentionSenderMessageIDs) != 0 {
		t.Fatalf("scheduled reply action = %#v", action)
	}
	if len(result.ActionAttempts) != 1 || result.ActionAttempts[0].Status != ActionDeliveryPending {
		t.Fatalf("scheduled reply attempts = %#v", result.ActionAttempts)
	}
	if len(result.ActionPlanHistory) != 0 {
		t.Fatalf("scheduled action plan history = %#v, want fresh plan", result.ActionPlanHistory)
	}
	assertReplayTurnCommands(t, record.Events, "reply")
	assertReplayDWSCounts(t, counts, map[string]int{})
}
