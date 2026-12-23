package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestWriteInitialMemoryWorkspaceCreatesIndexAndPreservesExistingFiles(t *testing.T) {
	dir := t.TempDir()
	sub := dingconfig.SubscriptionConfig{
		ID:   "sub_test",
		Name: "庄潮丰",
		Source: dingconfig.SourceConfig{
			Type:         "user",
			TargetOpenID: "ou_x",
		},
	}
	proxyDir := ProxyWorkDir(dir, sub.ID)
	if err := os.MkdirAll(proxyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxyDir, "style.md"), []byte("# Style\n\nexisting\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	msgs := []platformapi.Message{{
		ID:                  "m1",
		Sender:              "庄潮丰",
		Content:             "建好了给我地址",
		CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
	}}

	files, err := writeInitialMemoryWorkspace(proxyDir, sub, msgs, time.Now(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	agents, err := os.ReadFile(filepath.Join(proxyDir, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(agents), "当前订阅专属") || !strings.Contains(string(agents), "style.md") {
		t.Fatalf("AGENTS.md missing index protocol:\n%s", agents)
	}
	if !strings.Contains(string(agents), "memory/session-summary.md") {
		t.Fatalf("AGENTS.md must include session summary in its read protocol:\n%s", agents)
	}
	style, err := os.ReadFile(filepath.Join(proxyDir, "style.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(style) != "# Style\n\nexisting\n" {
		t.Fatalf("existing style.md should not be overwritten, got:\n%s", style)
	}
	if _, err := os.Stat(filepath.Join(proxyDir, "memory", "2026-06-08.md")); err != nil {
		t.Fatalf("daily memory missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(proxyDir, "archive", "raw-2026-06-08.jsonl")); err != nil {
		t.Fatalf("raw archive missing: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("expected written file list")
	}
}

func TestMemoryTruncationPreservesUTF8(t *testing.T) {
	content := strings.Repeat("鱼", 300) + "结尾"
	truncated := truncateMemoryLine(content, 240)
	if !utf8.ValidString(truncated) {
		t.Fatalf("truncateMemoryLine returned invalid UTF-8: %q", truncated)
	}
	if !strings.HasSuffix(truncated, "...") {
		t.Fatalf("truncateMemoryLine should mark truncation: %q", truncated)
	}

	daily := buildDailyMemory("2026-07-10", []platformapi.Message{{
		Sender:  "草鱼",
		Content: content,
	}})
	if !utf8.ValidString(daily) {
		t.Fatalf("daily memory must remain valid UTF-8: %q", daily)
	}

	summary := truncateForSummary(content, 100)
	if !utf8.ValidString(summary) {
		t.Fatalf("session summary truncation returned invalid UTF-8: %q", summary)
	}
}

func TestFitDreamBatchDoesNotAdvancePastPromptBudget(t *testing.T) {
	entries := []sequencedMessage{
		{Sequence: 1, Message: platformapi.Message{ID: "m1", Content: strings.Repeat("一", 40)}},
		{Sequence: 2, Message: platformapi.Message{ID: "m2", Content: "第二条"}},
	}
	got := fitDreamBatchToPrompt(entries, 80)
	if len(got) != 1 || got[0].Sequence != 1 {
		t.Fatalf("fit batch = %#v, want only the first oversized message", got)
	}
	prompt := compactMessagesForPrompt([]platformapi.Message{got[0].Message}, 80)
	if !strings.Contains(prompt, "后续记录因长度限制省略") {
		t.Fatalf("oversized first message was not marked truncated: %q", prompt)
	}
}

func TestFitDreamBatchStopsBeforeEighthDate(t *testing.T) {
	entries := make([]sequencedMessage, 0, 8)
	for i := 0; i < 8; i++ {
		entries = append(entries, sequencedMessage{
			Sequence: uint64(i + 1),
			Message: platformapi.Message{
				ID:                  fmt.Sprintf("m%d", i+1),
				CreateTimeUnixMilli: time.Date(2026, 6, i+1, 10, 0, 0, 0, time.Local).UnixMilli(),
			},
		})
	}
	got := fitDreamBatchToDateLimit(entries, 7)
	if len(got) != 7 || got[len(got)-1].Sequence != 7 {
		t.Fatalf("date-limited batch = %#v", got)
	}
}

func TestInitMemoryFallsBackToEmptyScaffoldWhenDWSHistoryPermissionDenied(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "dws")
	script := "#!/bin/sh\nprintf '%s\\n' 'PAT_MEDIUM_RISK_NO_PERMISSION' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: "missing-memory-agent"}
	platformCfg := cfg.Platforms["dingtalkdws"]
	platformCfg.Options = map[string]any{
		"dws_bin":           bin,
		"discover_profiles": false,
	}
	cfg.Platforms["dingtalkdws"] = platformCfg
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "sub_denied",
		Name:     "权限不足群",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-denied"},
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(cfg.Platforms["dingtalkdws"].Options)

	res, err := engine.InitMemory(context.Background(), "sub_denied", MemoryInitOptions{
		Since: time.Date(2026, 7, 13, 0, 0, 0, 0, time.Local),
	})
	if err != nil {
		t.Fatalf("InitMemory should fall back on DWS permission errors: %v", err)
	}
	if res.MessageCount != 0 {
		t.Fatalf("MessageCount = %d, want 0 after permission fallback", res.MessageCount)
	}
	for _, name := range []string{"AGENTS.md", "style.md", "profile.md", "memory.md"} {
		if _, err := os.Stat(filepath.Join(ProxyWorkDir(dir, "sub_denied"), name)); err != nil {
			t.Fatalf("fallback scaffold missing %s: %v", name, err)
		}
	}
}

func TestAgentsIndexRestoresUnfinishedTasks(t *testing.T) {
	selfPath := "/tmp/cc-stand/self.md"
	agents := buildAgentsIndex(dingconfig.SubscriptionConfig{
		ID:   "sub_test",
		Name: "测试订阅",
		Source: dingconfig.SourceConfig{
			Type:   "group",
			Target: "group_1",
		},
	}, selfPath)
	for _, want := range []string{selfPath, "全局共享", "知识文件中优先级最高", "结构化记录", "mission update", "memory/session-handoff.md", "subs message", "proxy 只读", "首条消息由 bridge 直接注入", "不要每轮例行重读"} {
		if !strings.Contains(agents, want) {
			t.Fatalf("AGENTS index missing %q:\n%s", want, agents)
		}
	}
}

func TestDefaultStyleMemoryUsesBehavioralGuidance(t *testing.T) {
	style := defaultStyleMemory()
	for _, want := range []string{
		"像群里熟悉业务的同事",
		"普通回复控制在 1 到 3 句",
		"长任务承接只说清准备做什么和下一次同步节点",
		"没有可靠时点就不要承诺具体时间",
		"不要每轮重新“收到/好的/可以”",
		"只有用户明确给出人格或 MBTI 偏好",
	} {
		if !strings.Contains(style, want) {
			t.Fatalf("default style missing %q:\n%s", want, style)
		}
	}
}

func TestMemoryAgentPromptLabelsSpeakerRole(t *testing.T) {
	msgs := []platformapi.Message{
		{Sender: "草鱼", Content: "我先看下", IsSelf: true},
		{Sender: "同事", Content: "好的亲", IsSelf: false},
	}
	prompt := buildInitMemoryAgentPrompt(
		dingconfig.SubscriptionConfig{ID: "sub_test", Name: "测试订阅"},
		msgs,
		time.Now(),
		time.Now(),
		t.TempDir(),
	)
	for _, want := range []string{
		"[用户本人] [] 草鱼: 我先看下",
		"[其他成员] [] 同事: 好的亲",
		"style.md 只能从“用户本人”消息归纳",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("memory prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestBoundSessionSummaryKeepsRecentCompleteEntry(t *testing.T) {
	content := strings.Repeat("旧", sessionSummaryMaxRunes) + "\n## 最新条目\n新结论\n"

	got := boundSessionSummary(content)

	if !utf8.ValidString(got) {
		t.Fatalf("bounded summary must be valid UTF-8: %q", got)
	}
	if !strings.Contains(got, "## 最新条目\n新结论") {
		t.Fatalf("bounded summary lost newest complete entry:\n%s", got)
	}
	if !strings.HasPrefix(got, "<!-- older session summaries omitted -->") {
		t.Fatalf("bounded summary should mark omitted history:\n%s", got)
	}
}

func TestDreamTimeDue(t *testing.T) {
	now := time.Date(2026, 6, 18, 3, 31, 0, 0, time.Local)
	if !dreamTimeDue(now, "03:30") {
		t.Fatal("expected dream due after configured time")
	}
	if dreamTimeDue(now, "04:00") {
		t.Fatal("expected dream not due before configured time")
	}
}

func TestRunDueDreamsSkipsSubscriptionsWithoutDreamEnabled(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DreamEnabled = true
	cfg.Runtime.DreamTime = "03:30"
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{
			ID:           "sub_disabled",
			Platform:     "dingtalkdws",
			Source:       dingconfig.SourceConfig{Type: "user", Target: "u1"},
			DreamEnabled: false,
		},
		{
			ID:           "sub_enabled",
			Platform:     "dingtalkdws",
			Source:       dingconfig.SourceConfig{Type: "user", Target: "u2"},
			DreamEnabled: true,
		},
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	engine := NewEngine(cfg, store)
	engine.dreamResourceProbe = func() (bool, string) { return true, "test healthy" }
	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)

	engine.RunDueDreams(context.Background(), now)

	if _, err := os.Stat(filepath.Join(ProxyWorkDir(dir, "sub_disabled"), "dreams", "2026-06-08.md")); !os.IsNotExist(err) {
		t.Fatalf("disabled subscription should not get a dream report, stat err=%v", err)
	}
	state, err := readDreamState(ProxyWorkDir(dir, "sub_enabled"))
	if err != nil {
		t.Fatal(err)
	}
	if state.LastRunStatus != DreamStatusNoOp {
		t.Fatalf("enabled empty subscription status = %q, want %q", state.LastRunStatus, DreamStatusNoOp)
	}
	if state.LastRunDate != "2026-06-08" {
		t.Fatalf("last run date = %q, want scheduler date", state.LastRunDate)
	}
	if _, err := os.Stat(filepath.Join(ProxyWorkDir(dir, "sub_enabled"), "dreams", "2026-06-08.md")); !os.IsNotExist(err) {
		t.Fatalf("no-op dream should not write a report, stat err=%v", err)
	}
}

func TestRunDueDreamsRepairsInvalidOutputOnce(t *testing.T) {
	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)
	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { return "not-json" }},
		{respond: validDreamResponse("2026-06-08", "retry committed")},
	}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	engine.cfg.Runtime.DreamEnabled = true
	engine.cfg.Runtime.DreamTime = "03:30"
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID:                  "m1",
		Content:             "需要重试的消息",
		IsSelf:              true,
		CreateTimeUnixMilli: now.Add(-time.Hour).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	engine.RunDueDreams(context.Background(), now)
	if got := agent.promptCount(); got != 2 {
		t.Fatalf("scheduled repair prompt count = %d, want 2", got)
	}
	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.LastRunStatus != DreamStatusCommitted || state.CommittedMessageSeq != 1 {
		t.Fatalf("repair state = %#v", state)
	}
	if state.LastFailureClass != "" || state.FailureAttempts != 0 || state.CircuitState != DreamCircuitClosed {
		t.Fatalf("successful repair retained failure state: %#v", state)
	}

	engine.RunDueDreams(context.Background(), now.Add(time.Hour))
	if got := agent.promptCount(); got != 2 {
		t.Fatalf("committed Dream reran on the same day: prompt count = %d", got)
	}
}

func TestRunDueDreamsInvalidOutputStopsAfterOneRepair(t *testing.T) {
	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)
	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { return "not-json-1" }},
		{respond: func(string) string { return "not-json-2" }},
		{respond: validDreamResponse("2026-06-08", "must not run")},
	}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	engine.cfg.Runtime.DreamEnabled = true
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID: "m-invalid", Content: "非法输出只修复一次", IsSelf: true, CreateTimeUnixMilli: now.UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	engine.RunDueDreams(context.Background(), now)
	engine.RunDueDreams(context.Background(), now.Add(24*time.Hour))
	if got := agent.promptCount(); got != 2 {
		t.Fatalf("invalid output prompt count = %d, want initial + one repair", got)
	}
	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.LastFailureClass != DreamFailureInvalidOutput || state.CircuitState != DreamCircuitOpen {
		t.Fatalf("invalid output did not open deterministic circuit: %#v", state)
	}
}

func TestRunDueDreamsTransientFailuresStopAfterThreeAttemptsAcrossRestart(t *testing.T) {
	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)
	agent := &stubAgent{behaviors: []stubBehavior{{terminalError: newDreamFailure(DreamFailureTransient, errors.New("HTTP 503"))}}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	engine.cfg.Runtime.DreamEnabled = true
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID: "m-transient", Content: "临时失败", IsSelf: true, CreateTimeUnixMilli: now.UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	engine.RunDueDreams(context.Background(), now)
	engine.RunDueDreams(context.Background(), now.Add(dreamTransientRetryBase-time.Second))
	engine.RunDueDreams(context.Background(), now.Add(dreamTransientRetryBase))
	engine.RunDueDreams(context.Background(), now.Add(dreamTransientRetryBase+2*dreamTransientRetryBase))
	if got := agent.promptCount(); got != dreamTransientMaxAttempts {
		t.Fatalf("transient prompt count = %d, want %d", got, dreamTransientMaxAttempts)
	}
	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.FailureAttempts != dreamTransientMaxAttempts || state.CircuitState != DreamCircuitOpen || state.NextRetryAt != "" {
		t.Fatalf("transient retry state = %#v", state)
	}

	// A fresh Engine must honor the persisted open circuit instead of
	// rebuilding the old 30-minute retry storm.
	restarted := NewEngine(engine.cfg, engine.store)
	restarted.RunDueDreams(context.Background(), now.Add(7*24*time.Hour))
	if got := agent.promptCount(); got != dreamTransientMaxAttempts {
		t.Fatalf("restart bypassed persisted retry circuit: prompt count = %d", got)
	}
}

func TestRunDueDreamsDeterministicFailureOpensCircuit(t *testing.T) {
	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)
	agent := &stubAgent{behaviors: []stubBehavior{{terminalError: newDreamFailure(DreamFailureDeterministic, errors.New("AUTHENTICATION_ERROR"))}}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	engine.cfg.Runtime.DreamEnabled = true
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID: "m-auth", Content: "认证失败", IsSelf: true, CreateTimeUnixMilli: now.UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	engine.RunDueDreams(context.Background(), now)
	engine.RunDueDreams(context.Background(), now.Add(30*24*time.Hour))
	if got := agent.promptCount(); got != 1 {
		t.Fatalf("deterministic failure restarted agent %d times, want 1", got)
	}
	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.LastFailureClass != DreamFailureDeterministic || state.CircuitState != DreamCircuitOpen {
		t.Fatalf("deterministic circuit state = %#v", state)
	}
	status, err := engine.DreamBackendStatus(sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if status.LastFailureClass != DreamFailureDeterministic || status.CircuitState != DreamCircuitOpen || status.Resource.CircuitState != DreamCircuitClosed {
		t.Fatalf("Dream backend status = %#v", status)
	}
}

func TestRunDueDreamsCallerCancellationDoesNotPersistFailureAndRetriesAfterRestart(t *testing.T) {
	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)
	agent := &stubAgent{
		behaviors: []stubBehavior{
			{hang: true},
			{respond: validDreamResponse("2026-06-08", "restart committed")},
		},
		sendStarted: make(chan struct{}),
	}
	engine, sub, dir := newDreamTestEngine(t, agent)
	engine.cfg.Runtime.DreamEnabled = true
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID: "m-canceled", Content: "生命周期取消后重试", IsSelf: true, CreateTimeUnixMilli: now.UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		engine.RunDueDreams(ctx, now)
		close(done)
	}()
	select {
	case <-agent.sendStarted:
		cancel()
	case <-time.After(time.Second):
		cancel()
		t.Fatal("scheduled Dream did not reach provider before cancellation")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduled Dream did not stop after daemon cancellation")
	}

	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.LastRunStatus != "" || state.LastFailureClass != "" || state.FailureAttempts != 0 || state.CircuitState != "" ||
		state.NextRetryAt != "" || state.CommittedMessageSeq != 0 {
		t.Fatalf("daemon cancellation persisted Dream outcome: %#v", state)
	}
	resource, err := readDreamResourceStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if resource.CircuitState != DreamCircuitClosed {
		t.Fatalf("daemon cancellation opened global resource circuit: %#v", resource)
	}

	if err := engine.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted := NewEngine(engine.cfg, reopened)
	restarted.dreamResourceProbe = func() (bool, string) { return true, "test healthy" }
	restarted.RunDueDreams(context.Background(), now.Add(30*24*time.Hour))

	if got := agent.promptCount(); got != 2 {
		t.Fatalf("restart prompt count = %d, want canceled + retry", got)
	}
	state, err = readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.LastRunStatus != DreamStatusCommitted || state.CommittedMessageSeq != 1 ||
		state.LastFailureClass != "" || state.FailureAttempts != 0 || state.CircuitState != DreamCircuitClosed {
		t.Fatalf("restart did not commit canceled Dream input: %#v", state)
	}
}

func TestRunDueDreamsProviderCancellationWithoutCallerCancellationOpensCircuit(t *testing.T) {
	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)
	agent := &stubAgent{behaviors: []stubBehavior{{terminalError: context.Canceled}}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	engine.cfg.Runtime.DreamEnabled = true
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID: "m-provider-canceled", Content: "provider canceled", IsSelf: true, CreateTimeUnixMilli: now.UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	engine.RunDueDreams(context.Background(), now)
	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.LastFailureClass != DreamFailureUnknown || state.FailureAttempts != 1 || state.CircuitState != DreamCircuitOpen || state.CommittedMessageSeq != 0 {
		t.Fatalf("provider cancellation did not fail closed: %#v", state)
	}
}

func TestDreamResourceCircuitPersistsAndSelfHealsAfterHealthyCooldown(t *testing.T) {
	clock := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)
	agent := &stubAgent{behaviors: []stubBehavior{
		{terminalError: newDreamFailure(DreamFailureResource, errors.New("signal: killed"))},
		{respond: validDreamResponse("2026-06-08", "resource recovered")},
	}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	engine.cfg.Runtime.DreamEnabled = true
	engine.dreamNow = func() time.Time { return clock }
	healthy := true
	engine.dreamResourceProbe = func() (bool, string) { return healthy, "synthetic health" }
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID: "m-resource", Content: "资源压力", IsSelf: true, CreateTimeUnixMilli: clock.UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	engine.RunDueDreams(context.Background(), clock)
	resource, err := readDreamResourceStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if resource.CircuitState != DreamCircuitResourceCooldown || resource.CooldownUntil == "" {
		t.Fatalf("resource circuit after kill = %#v", resource)
	}
	if got := agent.promptCount(); got != 1 {
		t.Fatalf("initial resource failure prompt count = %d, want 1", got)
	}

	// Reconstruct the Engine to prove the global circuit comes from disk.
	restarted := NewEngine(engine.cfg, engine.store)
	restarted.dreamNow = func() time.Time { return clock }
	restarted.dreamResourceProbe = func() (bool, string) { return healthy, "synthetic health" }
	clock = clock.Add(10 * time.Minute)
	restarted.RunDueDreams(context.Background(), clock)
	if got := agent.promptCount(); got != 1 {
		t.Fatalf("restart ignored persisted resource cooldown: prompts=%d", got)
	}

	firstCooldown, err := time.Parse(time.RFC3339, resource.CooldownUntil)
	if err != nil {
		t.Fatal(err)
	}
	clock = firstCooldown.Add(time.Second)
	healthy = false
	restarted.RunDueDreams(context.Background(), clock)
	if got := agent.promptCount(); got != 1 {
		t.Fatalf("unhealthy probe started a Dream agent: prompts=%d", got)
	}
	resource, err = readDreamResourceStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	secondCooldown, err := time.Parse(time.RFC3339, resource.CooldownUntil)
	if err != nil {
		t.Fatal(err)
	}
	if !secondCooldown.After(clock) {
		t.Fatalf("unhealthy resource probe did not extend cooldown: %#v", resource)
	}

	clock = secondCooldown.Add(time.Second)
	healthy = true
	restarted.RunDueDreams(context.Background(), clock)
	if got := agent.promptCount(); got != 2 {
		t.Fatalf("healthy cooldown did not self-heal Dream: prompts=%d", got)
	}
	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.LastRunStatus != DreamStatusCommitted || state.LastFailureClass != "" || state.CircuitState != DreamCircuitClosed {
		t.Fatalf("successful recovery retained failure state: %#v", state)
	}
	resource, err = readDreamResourceStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if resource.CircuitState != DreamCircuitClosed || resource.RecoveredAt == "" {
		t.Fatalf("global resource circuit did not close: %#v", resource)
	}
}

func TestRunDueDreamsMigratesLegacyFailuresWithoutRestartStorm(t *testing.T) {
	const subscriptionCount = 73
	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)
	agent := &stubAgent{behaviors: []stubBehavior{{respond: validDreamResponse("2026-06-08", "must not run")}}}
	engine, template, dir := newDreamTestEngine(t, agent)
	engine.cfg.Runtime.DreamEnabled = true
	engine.cfg.Subscriptions = nil
	for i := 0; i < subscriptionCount; i++ {
		sub := template
		sub.ID = fmt.Sprintf("legacy-%02d", i)
		sub.Source.Target = fmt.Sprintf("u-%02d", i)
		engine.cfg.Subscriptions = append(engine.cfg.Subscriptions, sub)
		proxyDir := ProxyWorkDir(dir, sub.ID)
		if err := ensureMemoryDirs(proxyDir); err != nil {
			t.Fatal(err)
		}
		if err := writeDreamState(proxyDir, dreamState{
			LastRunDate: "2026-06-07", LastRunStatus: DreamStatusFailed, LastRunAt: now.Add(-24 * time.Hour).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}

	engine.RunDueDreams(context.Background(), now)
	if got := agent.promptCount(); got != 0 {
		t.Fatalf("legacy restart launched %d Dream agents, want 0", got)
	}
	for _, sub := range engine.cfg.Subscriptions {
		state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
		if err != nil {
			t.Fatal(err)
		}
		if state.LastFailureClass != DreamFailureUnknown || state.CircuitState != DreamCircuitOpen {
			t.Fatalf("legacy state for %s not migrated fail-closed: %#v", sub.ID, state)
		}
	}
}

func TestValidateDreamAgentResponseRejectsForbiddenAndOutOfRangeFiles(t *testing.T) {
	base := map[string]string{
		"style.md":             "style",
		"profile.md":           "profile",
		"memory.md":            "memory",
		"memory/2026-06-08.md": "daily",
	}
	for name, extra := range map[string]string{
		"forbidden":    "AGENTS.md",
		"out_of_range": "memory/2026-06-07.md",
	} {
		t.Run(name, func(t *testing.T) {
			files := make(map[string]string, len(base)+1)
			for key, value := range base {
				files[key] = value
			}
			files[extra] = "not allowed"
			err := validateDreamAgentResponse(&memoryAgentResponse{Files: files, Report: "audit"}, []string{"2026-06-08"})
			if err == nil {
				t.Fatalf("extra file %q was accepted", extra)
			}
		})
	}
}

func TestParseMemoryAgentResponseAcceptsStructuredFileListAndLegacyMap(t *testing.T) {
	for name, raw := range map[string]string{
		"structured": `{"files":[{"path":"memory.md","content":"new"}],"report":"audit"}`,
		"legacy":     `{"files":{"memory.md":"old"},"report":"audit"}`,
	} {
		t.Run(name, func(t *testing.T) {
			response, err := parseMemoryAgentResponse(raw)
			if err != nil {
				t.Fatal(err)
			}
			if response.Files["memory.md"] == "" {
				t.Fatalf("parsed response = %#v", response)
			}
		})
	}

	if _, err := parseMemoryAgentResponse(`{"files":[{"path":"memory.md","content":"one"},{"path":"memory.md","content":"two"}],"report":"audit"}`); err == nil {
		t.Fatal("duplicate structured file was accepted")
	}
}

func TestNormalizeMemoryAgentTextReplacesInvalidUTF8(t *testing.T) {
	normalized, changed := normalizeMemoryAgentText("valid\xfftext")
	if !changed || !utf8.ValidString(normalized) {
		t.Fatalf("normalized=%q changed=%v", normalized, changed)
	}
	if normalized != "valid�text" {
		t.Fatalf("normalized=%q", normalized)
	}
}

func TestAgentResponseToChangesIgnoresLineEndingOnlyChange(t *testing.T) {
	proxyDir := t.TempDir()
	path := filepath.Join(proxyDir, "memory.md")
	before := "# Memory\r\n\r\n- verified\r\n"
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}

	changes := agentResponseToChanges(proxyDir, map[string]string{
		"memory.md": "# Memory\n\n- verified\n",
	}, nil)
	if len(changes) != 1 {
		t.Fatalf("changes=%#v", changes)
	}
	if changes[0].Before != changes[0].After || changes[0].After != before {
		t.Fatalf("line-ending-only output created churn: %#v", changes[0])
	}
}

func TestAgentResponseToChangesPreservesExistingCRLFStyle(t *testing.T) {
	proxyDir := t.TempDir()
	path := filepath.Join(proxyDir, "memory.md")
	before := "# Memory\r\n\r\n- verified\r\n"
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}

	changes := agentResponseToChanges(proxyDir, map[string]string{
		"memory.md": "# Memory\n\n- verified\n- new\n",
	}, nil)
	if len(changes) != 1 {
		t.Fatalf("changes=%#v", changes)
	}
	if strings.Contains(strings.ReplaceAll(changes[0].After, "\r\n", ""), "\n") {
		t.Fatalf("changed content did not preserve CRLF style: %q", changes[0].After)
	}
}

func TestPreserveStableMemoryWithoutOwnerEvidence(t *testing.T) {
	proxyDir := t.TempDir()
	for name, content := range map[string]string{
		"memory.md": "# Memory\n\nverified\n",
		"style.md":  "# Style\n\nowner only\n",
	} {
		if err := os.WriteFile(filepath.Join(proxyDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	response := &memoryAgentResponse{Files: map[string]string{
		"memory.md": "# Memory\n\nmember claim\n",
		"style.md":  "# Style\n\nmember voice\n",
	}}
	preserved := preserveStableMemoryWithoutOwnerEvidence(proxyDir, []platformapi.Message{{Content: "member claim"}}, response)
	if strings.Join(preserved, ",") != "memory.md,style.md" {
		t.Fatalf("preserved=%v", preserved)
	}
	if response.Files["memory.md"] != "# Memory\n\nverified\n" || response.Files["style.md"] != "# Style\n\nowner only\n" {
		t.Fatalf("stable files were not restored: %#v", response.Files)
	}
}

func TestMemoryAgentSystemMessageEnforcesTrustAndMinimality(t *testing.T) {
	prompt := buildMemoryAgentSystemMessage(dingconfig.SubscriptionConfig{Name: "test", ID: "sub"}, t.TempDir())
	for _, required := range []string{"不得根据少量群聊行为推断", "只代表说话者报告的结果", "不记录或复述工具轨迹", "采用最小更新", "严格按消息业务时间归日"} {
		if !strings.Contains(prompt, required) {
			t.Fatalf("system prompt missing %q", required)
		}
	}
}

func TestDreamUsesPersistentSequenceCursorAndSeesLateMessages(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: validDreamResponse("2026-06-08", "第一次")},
		{respond: validDreamResponse("2026-06-07", "晚到消息")},
	}}
	engine, sub, dir := newDreamTestEngine(t, agent)

	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID:                  "m1",
		Sender:              "同事",
		Content:             "第一条",
		CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	first, err := engine.Dream(context.Background(), sub.ID, DreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != DreamStatusCommitted || first.AfterMessageSeq != 0 || first.ThroughMessageSeq != 1 {
		t.Fatalf("first result = %#v", first)
	}

	noOp, err := engine.Dream(context.Background(), sub.ID, DreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if noOp.Status != DreamStatusNoOp {
		t.Fatalf("second status = %q, want no_op", noOp.Status)
	}
	if got := agent.promptCount(); got != 1 {
		t.Fatalf("no-op dream invoked model: prompt count = %d, want 1", got)
	}

	// The second message has an older business timestamp but is appended later.
	// A timestamp cursor would lose it; the persisted ingest sequence must not.
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID:                  "m-late",
		Sender:              "同事",
		Content:             "晚到的旧消息",
		CreateTimeUnixMilli: time.Date(2026, 6, 7, 9, 0, 0, 0, time.Local).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	late, err := engine.Dream(context.Background(), sub.ID, DreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if late.Status != DreamStatusCommitted || late.AfterMessageSeq != 1 || late.ThroughMessageSeq != 2 {
		t.Fatalf("late result = %#v", late)
	}
	if got := agent.promptCount(); got != 2 {
		t.Fatalf("late message did not invoke model: prompt count = %d", got)
	}
	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.CommittedMessageSeq != 2 {
		t.Fatalf("committed cursor = %d, want 2", state.CommittedMessageSeq)
	}
}

func TestDreamDryRunDoesNotModifyFilesOrAdvanceCursor(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: validDreamResponse("2026-06-08", "预览内容")}}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	proxyDir := ProxyWorkDir(dir, sub.ID)
	if err := os.MkdirAll(proxyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	memoryPath := filepath.Join(proxyDir, "memory.md")
	const original = "# Long-Term Memory\n\n原内容。\n"
	if err := os.WriteFile(memoryPath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID: "m1", Content: "只做预览", IsSelf: true, CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	result, err := engine.Dream(context.Background(), sub.ID, DreamOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != DreamStatusDryRun || !strings.Contains(result.Diff, "memory.md") {
		t.Fatalf("dry-run result = %#v", result)
	}
	got, err := os.ReadFile(memoryPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatalf("dry-run changed memory:\n%s", got)
	}
	state, err := readDreamState(proxyDir)
	if err != nil {
		t.Fatal(err)
	}
	if state.CommittedMessageSeq != 0 {
		t.Fatalf("dry-run advanced cursor to %d", state.CommittedMessageSeq)
	}
	if _, err := os.Stat(filepath.Join(proxyDir, "dreams", dreamStateFile)); !os.IsNotExist(err) {
		t.Fatalf("dry-run persisted dream state, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(proxyDir, "dreams", result.Date+".md")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote report, stat err=%v", err)
	}
}

func TestDreamDryRunWithNoMessagesDoesNotPersistState(t *testing.T) {
	agent := &stubAgent{}
	engine, sub, dir := newDreamTestEngine(t, agent)
	proxyDir := ProxyWorkDir(dir, sub.ID)

	result, err := engine.Dream(context.Background(), sub.ID, DreamOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != DreamStatusNoOp {
		t.Fatalf("status = %q, want %q", result.Status, DreamStatusNoOp)
	}
	if got := agent.promptCount(); got != 0 {
		t.Fatalf("empty dry-run invoked model: prompt count = %d", got)
	}
	if _, err := os.Stat(filepath.Join(proxyDir, "dreams", dreamStateFile)); !os.IsNotExist(err) {
		t.Fatalf("empty dry-run persisted dream state, stat err=%v", err)
	}
}

func TestDreamRejectedModelOutputDoesNotOverwriteMemoryOrAdvanceCursor(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "not json" }}}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	proxyDir := ProxyWorkDir(dir, sub.ID)
	if err := os.MkdirAll(proxyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	memoryPath := filepath.Join(proxyDir, "memory.md")
	const original = "# Long-Term Memory\n\n人工维护的高质量内容。\n"
	if err := os.WriteFile(memoryPath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID:                  "m1",
		Content:             "需要巩固",
		CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	result, err := engine.Dream(context.Background(), sub.ID, DreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != DreamStatusRejected {
		t.Fatalf("status = %q, want %q; result=%#v", result.Status, DreamStatusRejected, result)
	}
	runItem := engine.store.ItemSnapshot(result.RunItemID)
	if runItem == nil || len(runItem.Events) == 0 {
		t.Fatalf("rejected dream run item missing: %#v", runItem)
	}
	if got := runItem.Events[len(runItem.Events)-1].Metadata["memory_run_status"]; got != DreamStatusRejected {
		t.Fatalf("persisted run status = %#v, want %q", got, DreamStatusRejected)
	}
	got, err := os.ReadFile(memoryPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatalf("rejected dream overwrote memory:\n%s", got)
	}
	state, err := readDreamState(proxyDir)
	if err != nil {
		t.Fatal(err)
	}
	if state.CommittedMessageSeq != 0 {
		t.Fatalf("rejected dream advanced cursor to %d", state.CommittedMessageSeq)
	}
	if _, err := os.Stat(filepath.Join(proxyDir, "dreams", "2026-06-08.md")); !os.IsNotExist(err) {
		t.Fatalf("rejected dream wrote report, stat err=%v", err)
	}
}

func TestDreamRejectsAnyMemoryAgentToolUse(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{
		events:     []agentruntime.Event{{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolInput: "pwd"}},
		eventsOnly: true,
		respond:    validDreamResponse("2026-06-08", "不应发布"),
	}}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID:                  "m1",
		Content:             "需要巩固",
		CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	result, err := engine.Dream(context.Background(), sub.ID, DreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != DreamStatusRejected || !strings.Contains(result.ErrorSummary, "forbidden tool") {
		t.Fatalf("tool-using dream result = %#v", result)
	}
	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.CommittedMessageSeq != 0 {
		t.Fatalf("tool-using dream advanced cursor to %d", state.CommittedMessageSeq)
	}
}

func TestDreamCursorSurvivesStoreRestart(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: validDreamResponse("2026-06-08", "首次提交")}}}
	agentType := fmt.Sprintf("dream-restart-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "sub_restart", Name: "重启测试", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "user", Target: "u1"}, ProxyAgent: "subscription_proxy", DreamEnabled: true,
	}}
	cfg.ApplyDefaults()

	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessagesPersisted("sub_restart", []platformapi.Message{{
		ID: "m1", Content: "持久化游标", CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}
	firstEngine := NewEngine(cfg, store)
	firstEngine.dreamResourceProbe = func() (bool, string) { return true, "test healthy" }
	first, err := firstEngine.Dream(context.Background(), "sub_restart", DreamOptions{})
	if err != nil || first.Status != DreamStatusCommitted {
		t.Fatalf("first dream = %#v, err=%v", first, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	second, err := NewEngine(cfg, reopened).Dream(context.Background(), "sub_restart", DreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != DreamStatusNoOp || second.AfterMessageSeq != 1 {
		t.Fatalf("dream after restart = %#v", second)
	}
	if got := agent.promptCount(); got != 1 {
		t.Fatalf("restart replayed committed messages: prompt count = %d", got)
	}
}

func TestDreamDoesNotTrustLegacySuccessDateAsCoverage(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: validDreamResponse("2026-06-08", "重新校验")}}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	proxyDir := ProxyWorkDir(dir, sub.ID)
	if err := ensureMemoryDirs(proxyDir); err != nil {
		t.Fatal(err)
	}
	if err := writeDreamState(proxyDir, dreamState{LastSuccessDate: "2026-06-08", LastSuccessAt: time.Now().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID: "m1", Content: "旧流程声称处理过的消息", CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	result, err := engine.Dream(context.Background(), sub.ID, DreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != DreamStatusCommitted || result.AfterMessageSeq != 0 || result.ThroughMessageSeq != 1 {
		t.Fatalf("legacy marker skipped unverified messages: %#v", result)
	}
}

func TestDreamGlobalGateBlocksOtherSubscriptionUntilFirstReleased(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(prompt string) string {
			close(firstStarted)
			<-releaseFirst
			return validDreamResponse("2026-06-08", "first")(prompt)
		}},
		{respond: validDreamResponse("2026-06-08", "second")},
	}}
	engine, firstSub, _ := newDreamTestEngine(t, agent)
	secondSub := firstSub
	secondSub.ID = "sub_dream_2"
	secondSub.Name = "Dream 测试 2"
	secondSub.Source.Target = "u2"
	engine.cfg.Subscriptions = append(engine.cfg.Subscriptions, secondSub)
	for _, sub := range []dingconfig.SubscriptionConfig{firstSub, secondSub} {
		if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
			ID:                  "message-" + sub.ID,
			Content:             "并发巩固 " + sub.ID,
			IsSelf:              true,
			CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
		}}); err != nil {
			t.Fatal(err)
		}
	}

	firstDone := make(chan error, 1)
	go func() {
		_, err := engine.Dream(context.Background(), firstSub.ID, DreamOptions{})
		firstDone <- err
	}()
	select {
	case <-firstStarted:
	case <-time.After(time.Second):
		t.Fatal("first subscription did not reach memory agent")
	}

	secondDone := make(chan error, 1)
	go func() {
		_, err := engine.Dream(context.Background(), secondSub.ID, DreamOptions{})
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		t.Fatalf("second subscription bypassed global Dream gate: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(releaseFirst)
	if err := <-firstDone; err != nil {
		t.Fatalf("first subscription Dream failed: %v", err)
	}
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second subscription Dream failed after gate release: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("second subscription did not run after global Dream gate release")
	}
}

func TestDreamGlobalConcurrencyAndResourceReleaseAcross73Subscriptions(t *testing.T) {
	const subscriptionCount = 73
	dir := t.TempDir()
	agent := &dreamResourceTrackingAgent{
		started: make(chan struct{}, subscriptionCount),
		release: make(chan struct{}),
	}
	agentType := fmt.Sprintf("dream-resource-tracker-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
	for i := 0; i < subscriptionCount; i++ {
		cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{
			ID: fmt.Sprintf("sub-%02d", i), Name: fmt.Sprintf("Dream %02d", i), Platform: "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: fmt.Sprintf("u-%02d", i)},
			ProxyAgent: "subscription_proxy", DreamEnabled: true,
		})
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	engine.dreamResourceProbe = func() (bool, string) { return true, "test healthy" }
	for _, sub := range cfg.Subscriptions {
		if _, err := store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
			ID: "m-" + sub.ID, Content: "并发资源保护", IsSelf: true,
			CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
		}}); err != nil {
			t.Fatal(err)
		}
	}

	ready := make(chan struct{}, subscriptionCount)
	launch := make(chan struct{})
	results := make(chan error, subscriptionCount)
	for _, sub := range cfg.Subscriptions {
		sub := sub
		go func() {
			ready <- struct{}{}
			<-launch
			_, err := engine.Dream(context.Background(), sub.ID, DreamOptions{})
			results <- err
		}()
	}
	for i := 0; i < subscriptionCount; i++ {
		<-ready
	}
	close(launch)
	select {
	case <-agent.started:
	case <-time.After(time.Second):
		t.Fatal("no Dream agent started")
	}
	select {
	case <-agent.started:
		t.Fatal("more than one Dream agent started before the first released resources")
	case <-time.After(100 * time.Millisecond):
	}
	close(agent.release)

	for i := 0; i < subscriptionCount; i++ {
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("Dream %d failed: %v", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("Dream %d did not finish", i)
		}
	}
	if got := agent.maxActive.Load(); got != 1 {
		t.Fatalf("max active Dream agents = %d, want 1", got)
	}
	if got := agent.active.Load(); got != 0 {
		t.Fatalf("Dream resources still active after completion: %d", got)
	}
	if got := agent.startedCount.Load(); got != subscriptionCount {
		t.Fatalf("started sessions = %d, want %d", got, subscriptionCount)
	}
	if got := agent.closedCount.Load(); got != subscriptionCount {
		t.Fatalf("closed sessions = %d, want %d", got, subscriptionCount)
	}
	if got := agent.stoppedCount.Load(); got != subscriptionCount {
		t.Fatalf("stopped agents = %d, want %d", got, subscriptionCount)
	}
}

type dreamResourceTrackingAgent struct {
	active       atomic.Int32
	maxActive    atomic.Int32
	startedCount atomic.Int32
	closedCount  atomic.Int32
	stoppedCount atomic.Int32
	started      chan struct{}
	release      chan struct{}
	hang         bool
	terminalErr  error
	closeErr     error
}

func (a *dreamResourceTrackingAgent) Name() string { return "dream-resource-tracker" }
func (a *dreamResourceTrackingAgent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *dreamResourceTrackingAgent) StartSession(ctx context.Context, _ string) (agentruntime.AgentSession, error) {
	return a.StartToollessSession(ctx)
}
func (a *dreamResourceTrackingAgent) StartToollessSession(context.Context) (agentruntime.AgentSession, error) {
	active := a.active.Add(1)
	a.startedCount.Add(1)
	for {
		max := a.maxActive.Load()
		if active <= max || a.maxActive.CompareAndSwap(max, active) {
			break
		}
	}
	a.started <- struct{}{}
	return &dreamResourceTrackingSession{agent: a, events: make(chan agentruntime.Event, 1)}, nil
}
func (a *dreamResourceTrackingAgent) Stop() error {
	a.stoppedCount.Add(1)
	return nil
}

type dreamResourceTrackingSession struct {
	agent  *dreamResourceTrackingAgent
	events chan agentruntime.Event
	closed atomic.Bool
}

func (s *dreamResourceTrackingSession) Send(string, []agentruntime.ImageAttachment, []agentruntime.FileAttachment) error {
	if s.agent.hang {
		return nil
	}
	go func() {
		if s.agent.terminalErr != nil {
			s.events <- agentruntime.Event{Type: agentruntime.EventError, Error: s.agent.terminalErr}
			return
		}
		<-s.agent.release
		s.events <- agentruntime.Event{Type: agentruntime.EventResult, Content: validDreamResponse("2026-06-08", "tracked")("")}
	}()
	return nil
}

func TestDreamReleasesResourcesOnFailureCancellationAndTimeout(t *testing.T) {
	for _, test := range []struct {
		name         string
		terminalErr  error
		closeErr     error
		hang         bool
		cancel       func(context.CancelFunc)
		wantCancel   bool
		wantFailure  DreamFailureClass
		wantAttempts int
		wantCircuit  DreamCircuitState
	}{
		{name: "failure", terminalErr: newDreamFailure(DreamFailureDeterministic, errors.New("AUTHENTICATION_ERROR")), wantFailure: DreamFailureDeterministic, wantAttempts: 1, wantCircuit: DreamCircuitOpen},
		{name: "cleanup failure", closeErr: errors.New("process group remained alive"), wantFailure: DreamFailureResource, wantAttempts: 1, wantCircuit: DreamCircuitResourceCooldown},
		{name: "cancellation", hang: true, cancel: func(cancel context.CancelFunc) { cancel() }, wantCancel: true},
		{name: "cancellation with cleanup failure", closeErr: errors.New("process group remained alive"), hang: true, cancel: func(cancel context.CancelFunc) { cancel() }, wantFailure: DreamFailureResource, wantAttempts: 1, wantCircuit: DreamCircuitResourceCooldown},
		{name: "timeout", hang: true, cancel: func(context.CancelFunc) {}, wantFailure: DreamFailureTransient, wantAttempts: 1, wantCircuit: DreamCircuitRetryWait},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			agent := &dreamResourceTrackingAgent{
				started:     make(chan struct{}, 1),
				release:     make(chan struct{}),
				hang:        test.hang,
				terminalErr: test.terminalErr,
				closeErr:    test.closeErr,
			}
			if !test.hang && test.terminalErr == nil {
				close(agent.release)
			}
			agentType := fmt.Sprintf("dream-release-%s-%d", strings.ReplaceAll(test.name, " ", "-"), time.Now().UnixNano())
			registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
			cfg := dingconfig.DefaultConfig()
			cfg.Runtime.DataDir = dir
			cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
			cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
				ID: "sub-release", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "u"},
				ProxyAgent: "subscription_proxy", DreamEnabled: true,
			}}
			cfg.ApplyDefaults()
			store, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			if _, err := store.AppendMessagesPersisted("sub-release", []platformapi.Message{{
				ID: "m", Content: "release", IsSelf: true, CreateTimeUnixMilli: time.Now().UnixMilli(),
			}}); err != nil {
				t.Fatal(err)
			}
			engine := NewEngine(cfg, store)
			engine.dreamResourceProbe = func() (bool, string) { return true, "test healthy" }

			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := engine.Dream(ctx, "sub-release", DreamOptions{})
				done <- err
			}()
			select {
			case <-agent.started:
				if test.cancel != nil {
					test.cancel(cancel)
				}
			case <-time.After(time.Second):
				t.Fatal("Dream session did not start")
			}
			select {
			case err := <-done:
				if test.wantCancel && !errors.Is(err, context.Canceled) {
					t.Fatalf("Dream cancellation error = %v, want context.Canceled", err)
				}
				if !test.wantCancel && err != nil {
					t.Fatalf("Dream returned persistence error: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("Dream did not finish after terminal condition")
			}
			if got := agent.active.Load(); got != 0 {
				t.Fatalf("active Dream resources = %d, want 0", got)
			}
			if got := agent.closedCount.Load(); got != 1 {
				t.Fatalf("closed sessions = %d, want 1", got)
			}
			if got := agent.stoppedCount.Load(); got != 1 {
				t.Fatalf("stopped agents = %d, want 1", got)
			}
			state, err := readDreamState(ProxyWorkDir(dir, "sub-release"))
			if err != nil {
				t.Fatal(err)
			}
			if state.LastFailureClass != test.wantFailure || state.FailureAttempts != test.wantAttempts || state.CircuitState != test.wantCircuit || state.CommittedMessageSeq != 0 {
				t.Fatalf("Dream failure state = %#v, want class=%q attempts=%d circuit=%q cursor=0", state, test.wantFailure, test.wantAttempts, test.wantCircuit)
			}
			resource, err := readDreamResourceStatus(dir)
			if err != nil {
				t.Fatal(err)
			}
			if test.closeErr != nil {
				if resource.CircuitState != DreamCircuitResourceCooldown {
					t.Fatalf("cleanup failure resource circuit = %#v", resource)
				}
			} else if resource.CircuitState != DreamCircuitClosed {
				t.Fatalf("successful cleanup resource circuit = %#v", resource)
			}
		})
	}
}

func (s *dreamResourceTrackingSession) RespondPermission(string, agentruntime.PermissionResult) error {
	return nil
}
func (s *dreamResourceTrackingSession) Events() <-chan agentruntime.Event { return s.events }
func (s *dreamResourceTrackingSession) CurrentSessionID() string          { return "tracked" }
func (s *dreamResourceTrackingSession) Alive() bool                       { return !s.closed.Load() }
func (s *dreamResourceTrackingSession) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		s.agent.active.Add(-1)
		s.agent.closedCount.Add(1)
		close(s.events)
	}
	return s.agent.closeErr
}

func TestScheduledDreamReturnsStatePersistenceFailure(t *testing.T) {
	agentStarted := make(chan struct{})
	releaseAgent := make(chan struct{})
	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string {
			close(agentStarted)
			<-releaseAgent
			return "not-json"
		}},
		{respond: func(string) string { return "still-not-json" }},
	}}
	engine, sub, dir := newDreamTestEngine(t, agent)
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID:                  "m1",
		Content:             "触发非法模型响应",
		IsSelf:              true,
		CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	type dreamOutcome struct {
		result *DreamResult
		err    error
	}
	done := make(chan dreamOutcome, 1)
	go func() {
		result, err := engine.Dream(context.Background(), sub.ID, DreamOptions{
			Now:       time.Date(2026, 6, 8, 11, 0, 0, 0, time.Local),
			Scheduled: true,
		})
		done <- dreamOutcome{result: result, err: err}
	}()
	select {
	case <-agentStarted:
	case <-time.After(time.Second):
		t.Fatal("scheduled Dream did not reach memory agent")
	}
	statePath := filepath.Join(ProxyWorkDir(dir, sub.ID), "dreams", dreamStateFile)
	if err := os.Mkdir(statePath, 0o755); err != nil {
		t.Fatal(err)
	}
	close(releaseAgent)

	select {
	case outcome := <-done:
		if outcome.err == nil || !strings.Contains(outcome.err.Error(), "persist dream rejected state") {
			t.Fatalf("scheduled Dream error = %v, want state persistence failure", outcome.err)
		}
		if outcome.result == nil || outcome.result.Status != DreamStatusFailed {
			t.Fatalf("scheduled Dream result = %#v, want failed", outcome.result)
		}
	case <-time.After(time.Second):
		t.Fatal("scheduled Dream did not return state persistence failure")
	}
}

func TestDreamFailsClosedWhenCursorIsAheadOfMessageStore(t *testing.T) {
	agent := &stubAgent{}
	engine, sub, dir := newDreamTestEngine(t, agent)
	proxyDir := ProxyWorkDir(dir, sub.ID)
	if err := ensureMemoryDirs(proxyDir); err != nil {
		t.Fatal(err)
	}
	if err := writeDreamState(proxyDir, dreamState{
		CursorInitialized:   true,
		CommittedMessageSeq: 7,
	}); err != nil {
		t.Fatal(err)
	}

	result, err := engine.Dream(context.Background(), sub.ID, DreamOptions{})
	if err == nil {
		t.Fatalf("dream with cursor ahead of store succeeded: %#v", result)
	}
	if !strings.Contains(err.Error(), "cursor ahead of store") {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := agent.promptCount(); got != 0 {
		t.Fatalf("cursor corruption invoked model: prompt count = %d", got)
	}
	state, readErr := readDreamState(proxyDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if state.CommittedMessageSeq != 7 {
		t.Fatalf("cursor changed after corruption: %d", state.CommittedMessageSeq)
	}
}

func TestRecordScheduledDreamFailurePreservesCommittedCursor(t *testing.T) {
	engine, sub, dir := newDreamTestEngine(t, &stubAgent{})
	proxyDir := ProxyWorkDir(dir, sub.ID)
	if err := ensureMemoryDirs(proxyDir); err != nil {
		t.Fatal(err)
	}
	if err := writeDreamState(proxyDir, dreamState{
		CursorInitialized:   true,
		CommittedMessageSeq: 9,
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.Local)
	if err := engine.recordScheduledDreamFailure(sub, proxyDir, "2026-06-08", now, fmt.Errorf("store unavailable")); err != nil {
		t.Fatal(err)
	}
	state, err := readDreamState(proxyDir)
	if err != nil {
		t.Fatal(err)
	}
	if state.CommittedMessageSeq != 9 {
		t.Fatalf("scheduled failure rewound cursor to %d", state.CommittedMessageSeq)
	}
	if state.LastRunStatus != DreamStatusFailed || state.LastRunDate != "2026-06-08" {
		t.Fatalf("scheduled failure state = %#v", state)
	}
	if state.LastRunAt != now.Format(time.RFC3339) {
		t.Fatalf("scheduled failure time = %q, want %q", state.LastRunAt, now.Format(time.RFC3339))
	}
}

func TestLoadMessagesAfterSequenceFailsClosedWhenAllNewerMessagesAreMissing(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SetSyncCursor("sub_gap", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.db.Exec("UPDATE message_streams SET seq_hi=3 WHERE stream_id=(SELECT stream_id FROM message_bindings WHERE subscription_id='sub_gap')"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := store.LoadMessagesAfterSequence("sub_gap", 1, 10); err == nil || !strings.Contains(err.Error(), "cursor gap") {
		t.Fatalf("missing retained range error = %v", err)
	}
}

func TestLoadMessagesAfterSequenceFailsClosedBeforeFirstRetainedNewerMessage(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.PersistMessages("sub_gap", []platformapi.Message{{ID: "m1"}, {ID: "m2"}, {ID: "m3"}}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.db.Exec("DELETE FROM messages WHERE message_id='m2'"); err != nil {
		t.Fatal(err)
	}

	if _, _, err := store.LoadMessagesAfterSequence("sub_gap", 1, 10); err == nil || !strings.Contains(err.Error(), "cursor gap") {
		t.Fatalf("missing sequence before retained message error = %v", err)
	}
}

func TestDreamReportsBlockedCapabilityWithoutFallback(t *testing.T) {
	base := &stubAgent{}
	agentType := fmt.Sprintf("memory-no-toolless-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &agentWithoutToolless{stubAgent: base}, nil
	})
	engine, sub, dir := newDreamTestEngineWithType(t, agentType)
	if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{{
		ID:                  "m1",
		Content:             "需要巩固",
		CreateTimeUnixMilli: time.Date(2026, 6, 8, 10, 0, 0, 0, time.Local).UnixMilli(),
	}}); err != nil {
		t.Fatal(err)
	}

	result, err := engine.Dream(context.Background(), sub.ID, DreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != DreamStatusBlockedCapability {
		t.Fatalf("status = %q, want %q; result=%#v", result.Status, DreamStatusBlockedCapability, result)
	}
	state, err := readDreamState(ProxyWorkDir(dir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if state.CommittedMessageSeq != 0 {
		t.Fatalf("blocked dream advanced cursor to %d", state.CommittedMessageSeq)
	}
}

type agentWithoutToolless struct {
	stubAgent *stubAgent
}

func (a *agentWithoutToolless) Name() string             { return a.stubAgent.Name() }
func (a *agentWithoutToolless) Stop() error              { return a.stubAgent.Stop() }
func (a *agentWithoutToolless) SetSessionEnv(v []string) { a.stubAgent.SetSessionEnv(v) }
func (a *agentWithoutToolless) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return a.stubAgent.ListSessions(ctx)
}
func (a *agentWithoutToolless) StartSession(ctx context.Context, id string) (agentruntime.AgentSession, error) {
	return a.stubAgent.StartSession(ctx, id)
}

func validDreamResponse(dateKey, marker string) func(string) string {
	return validDreamResponseForDates([]string{dateKey}, marker)
}

func validDreamResponseForDates(dateKeys []string, marker string) func(string) string {
	return func(string) string {
		files := []memoryAgentFile{
			{Path: "style.md", Content: "# Style\n\n" + marker},
			{Path: "profile.md", Content: "# Profile\n\n" + marker},
			{Path: "memory.md", Content: "# Long-Term Memory\n\n" + marker},
		}
		for _, dateKey := range dateKeys {
			files = append(files, memoryAgentFile{Path: "memory/" + dateKey + ".md", Content: "# " + dateKey + "\n\n" + marker})
		}
		data, _ := json.Marshal(struct {
			Files  []memoryAgentFile `json:"files"`
			Report string            `json:"report"`
		}{
			Files:  files,
			Report: marker,
		})
		return string(data)
	}
}

func newDreamTestEngine(t *testing.T, agent *stubAgent) (*Engine, dingconfig.SubscriptionConfig, string) {
	t.Helper()
	agentType := fmt.Sprintf("dream-memory-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	return newDreamTestEngineWithType(t, agentType)
}

func newDreamTestEngineWithType(t *testing.T, agentType string) (*Engine, dingconfig.SubscriptionConfig, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:           "sub_dream",
		Name:         "Dream 测试",
		Platform:     "dingtalkdws",
		Source:       dingconfig.SourceConfig{Type: "user", Target: "u1"},
		ProxyAgent:   "subscription_proxy",
		DreamEnabled: true,
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	engine.dreamResourceProbe = func() (bool, string) { return true, "test healthy" }
	return engine, cfg.Subscriptions[0], dir
}
