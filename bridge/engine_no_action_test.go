package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func requireActiveExecIDs(t *testing.T, engine *Engine, itemID string, want int) []string {
	t.Helper()
	item := engine.store.Item(itemID)
	if item == nil || len(item.ActiveExecIDs) != want {
		t.Fatalf("active execs for %s = %#v, want %d", itemID, item, want)
	}
	return append([]string(nil), item.ActiveExecIDs...)
}

// ── Scenario 1: agent 调了 reply，状态正常转移 → 不应报错 ──

func TestNoAction_ReplySucceeds(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "收到", false, nil)
			}
			return "已回复"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "你好"))
	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusDraft
	}, "item to reach draft")

	item := soleOpenItem(engine)
	if item.Status == StatusFailed {
		t.Fatalf("reply succeeded but item marked failed: %s", item.Error)
	}
}

// ── Scenario 2: agent 调了 ignore，状态正常转移 → 不应报错 ──

func TestNoAction_IgnoreSucceeds(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_ = engine.InternalIgnore(itemID, "不相关")
			}
			return "已忽略"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "广告消息"))
	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusIgnored
	}, "item to be ignored")

	item := soleOpenItem(engine)
	if item.Status == StatusFailed {
		t.Fatalf("ignore succeeded but item marked failed: %s", item.Error)
	}
}

// ── Scenario 3: agent 调了 execute 但没调 reply → 应降级为 draft，不应报错 ──
// InternalExecute 调 runExecution 需要独立的 execution agent runtime。
// 这里用两个 stub 分别注册 proxy 和 execution agent。

func TestNoAction_ExecuteWithoutReply(t *testing.T) {
	var engine *Engine

	execAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(string) string {
			return "执行结果：一切正常"
		},
	}}}

	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalExecute(context.Background(), itemID, "帮我查一下")
			}
			return "执行完毕"
		},
	}, {
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "执行结果：一切正常", true, nil)
			}
			return "已生成草稿"
		},
	}}}

	proxyType := "stub-proxy-exec-" + t.Name()
	execType := "stub-exec-exec-" + t.Name()
	registerTestAgent(t, proxyType, func(opts map[string]any) (agentruntime.Agent, error) { return proxyAgent, nil })
	registerTestAgent(t, execType, func(opts map[string]any) (agentruntime.Agent, error) { return execAgent, nil })

	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"proxy_agent": {Type: proxyType},
			"exec_agent":  {Type: execType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:             "sub_test",
			Name:           "测试订阅",
			Platform:       "dingtalkdws",
			Source:         dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			Mode:           dingconfig.ModeTranslatePrivate,
			SendPolicy:     dingconfig.SendPolicyApproval,
			ProxyAgent:     "proxy_agent",
			ExecutionAgent: "exec_agent",
		}},
	}
	cfg.ApplyDefaults()
	engine = NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	t.Cleanup(func() { drainEngine(engine) })
	sub := cfg.Subscriptions[0]

	engine.EnqueueMessage(sub, testMessage("m1", "执行个任务"))
	waitFor(t, 5*time.Second, func() bool {
		items := engine.store.ListInbox()
		for _, it := range items {
			if it.ReplyDraft == "执行结果：一切正常" {
				return true
			}
		}
		return false
	}, "new round with execution result and reply draft")

	var resultItem *InboxItem
	for _, it := range engine.store.ListInbox() {
		if it.ReplyDraft == "执行结果：一切正常" {
			resultItem = it
			break
		}
	}
	if resultItem == nil {
		t.Fatal("expected new round with reply draft from execution result")
	}
	if len(resultItem.ExecResults) == 0 {
		t.Fatal("expected ExecResults on the new round")
	}
}

func TestRoundReturnsAfterExternalExecuteStarts(t *testing.T) {
	var engine *Engine
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.BeginExternalExecute(itemID, "后台执行一个长任务")
			}
			return "已启动后台执行"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "帮我跑个长任务")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- engine.ProcessRound(context.Background(), sub, item.ID)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ProcessRound returned error: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("ProcessRound should return after external execution starts, not wait for result")
	}

	got := engine.store.Item(item.ID)
	if got == nil || !got.AsyncExec || got.Status != StatusProcessing {
		t.Fatalf("expected processing async execution item, got %+v", got)
	}
}

func TestExternalExecuteCompletionCreatesNewRound(t *testing.T) {
	var engine *Engine
	var mu sync.Mutex
	var prompts []string
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.BeginExternalExecute(itemID, "后台执行一个长任务")
			}
			return "已启动执行"
		},
	}, {
		respond: func(prompt string) string {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			turnInput, err := parseProxyTurnInput(prompt)
			if err != nil || len(turnInput.ExecutionEvents.Events) != 1 ||
				turnInput.ExecutionEvents.Events[0].Status != "completed" ||
				turnInput.ExecutionEvents.Events[0].Content != "任务完成" {
				return "缺少执行结果"
			}
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "任务完成", true, nil)
			}
			return "已生成草稿"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "帮我跑个长任务")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error: %v", err)
	}
	// CompleteExternalExecute 注入执行结果为新事件
	execID := requireActiveExecIDs(t, engine, item.ID, 1)[0]
	if err := engine.CompleteExternalExecute(item.ID, execID, "任务完成", ""); err != nil {
		t.Fatalf("CompleteExternalExecute returned error: %v", err)
	}

	// 新设计：execution 结果作为新事件注入，由 flush 创建新 round
	waitFor(t, 3*time.Second, func() bool {
		items := engine.store.ListInbox()
		for _, it := range items {
			if it.ID != item.ID && it.ReplyDraft == "任务完成" {
				return true
			}
		}
		return false
	}, "new round created with execution result and reply draft")

	if got := engine.store.Item(item.ID); got == nil || got.Status != StatusSuperseded {
		t.Fatalf("original item status = %+v, want superseded after execution handoff", got)
	}
}

func TestInterruptedExecutionResultRoundRedeliversCallback(t *testing.T) {
	var engine *Engine
	proxyAgent := &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "任务完成", true, nil)
			}
			return "已生成草稿"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-exec-interrupted", "原始任务")}, nil)
	item.DeliveredMsgCount = len(item.AllMessages())
	item.ExecResults = []ExecResultEvent{{
		ExecID: "exec-test-interrupted",
		ItemID: "original-item",
		Result: "任务完成",
	}}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- engine.ProcessRound(context.Background(), sub, item.ID)
	}()
	waitFor(t, 2*time.Second, func() bool { return proxyAgent.promptCount() == 1 }, "execution result round to start")

	if err := engine.AddInstruction(context.Background(), item.ID, "请给出最终结论"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		got := engine.store.Item(item.ID)
		return got != nil && got.Status == StatusDraft
	}, "interrupted execution result round to finish after re-entry")

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ProcessRound returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ProcessRound did not finish after re-entry")
	}

	proxyAgent.mu.Lock()
	prompts := append([]string(nil), proxyAgent.prompts...)
	proxyAgent.mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("prompt count = %d, want 2", len(prompts))
	}
	turnInput := mustParseProxyTurnInputForTest(t, prompts[1])
	if len(turnInput.ExecutionEvents.Events) != 1 || turnInput.ExecutionEvents.Events[0].ExecutionID != "exec-test-interrupted" || turnInput.ExecutionEvents.Events[0].Content != "任务完成" {
		t.Fatalf("re-entry prompt lost execution callback: %#v", turnInput.ExecutionEvents.Events)
	}
	if got := proxyTurnDirectiveText(turnInput, "instruction"); !strings.Contains(got, "请给出最终结论") {
		t.Fatalf("re-entry prompt missing instruction: %q", got)
	}
	got := engine.store.Item(item.ID)
	if got.DeliveredExecResultCount != 1 {
		t.Fatalf("DeliveredExecResultCount = %d, want 1 after successful re-entry", got.DeliveredExecResultCount)
	}
}

func TestInterruptedExecutionResultRetriesThreeTimesWithoutEmptyPromptOrDraft(t *testing.T) {
	var engine *Engine
	var itemID string
	interrupted := agentruntime.Event{
		Type:     agentruntime.EventError,
		Error:    errors.New("codex app-server turn interrupted"),
		Metadata: map[string]any{"turn_status": "interrupted"},
	}
	proxyAgent := &stubAgent{behaviors: []stubBehavior{
		{events: []agentruntime.Event{interrupted}},
		{events: []agentruntime.Event{interrupted}},
		{events: []agentruntime.Event{interrupted}},
		{respond: func(prompt string) string {
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "任务最终完成", true, nil)
			}
			return "已生成最终草稿"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-three-interrupts", "原始任务")}, nil)
	item.DeliveredMsgCount = len(item.AllMessages())
	item.ExecResults = []ExecResultEvent{{
		ExecID: "exec-three-interrupts",
		ItemID: "original-item",
		Result: "任务已完成，等待 Proxy 形成最终回复",
	}}
	itemID = item.ID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error: %v", err)
	}

	got := engine.store.Item(item.ID)
	if got == nil || got.Status != StatusDraft || got.ReplyDraft != "任务最终完成" {
		t.Fatalf("final item = %#v, want non-empty reply draft", got)
	}
	if got.ActionPlan == nil {
		t.Fatalf("final item has no action plan: %#v", got)
	}
	if got.DeliveredExecResultCount != 1 {
		t.Fatalf("DeliveredExecResultCount = %d, want 1 only after successful turn", got.DeliveredExecResultCount)
	}

	proxyAgent.mu.Lock()
	prompts := append([]string(nil), proxyAgent.prompts...)
	proxyAgent.mu.Unlock()
	if len(prompts) != 4 {
		t.Fatalf("prompt count = %d, want three interrupted attempts plus success", len(prompts))
	}
	for i, prompt := range prompts {
		if strings.TrimSpace(prompt) == "" || !strings.Contains(prompt, "exec-three-interrupts") {
			t.Fatalf("prompt[%d] lost execution result: %q", i, prompt)
		}
	}
}

func TestInterruptedOrdinaryMessageRetriesWithoutLosingPendingInput(t *testing.T) {
	var engine *Engine
	var itemID string
	interrupted := agentruntime.Event{
		Type:     agentruntime.EventError,
		Error:    errors.New("codex app-server turn aborted"),
		Metadata: map[string]any{"turn_status": "turn_aborted"},
	}
	proxyAgent := &stubAgent{behaviors: []stubBehavior{
		{events: []agentruntime.Event{interrupted}},
		{events: []agentruntime.Event{interrupted}},
		{events: []agentruntime.Event{interrupted}},
		{respond: func(string) string {
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "普通消息已处理", true, nil)
			}
			return "已生成最终草稿"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-ordinary-three-interrupts", "不能丢失的普通消息")}, nil)
	itemID = item.ID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error: %v", err)
	}

	got := engine.store.Item(item.ID)
	if got == nil || got.Status != StatusDraft || got.ReplyDraft != "普通消息已处理" {
		t.Fatalf("final item = %#v, want ordinary message reply draft", got)
	}
	if got.DeliveredMsgCount != 1 {
		t.Fatalf("DeliveredMsgCount = %d, want 1 only after successful turn", got.DeliveredMsgCount)
	}
	proxyAgent.mu.Lock()
	prompts := append([]string(nil), proxyAgent.prompts...)
	proxyAgent.mu.Unlock()
	if len(prompts) != 4 {
		t.Fatalf("prompt count = %d, want three interrupted attempts plus success", len(prompts))
	}
	for i, prompt := range prompts {
		if strings.TrimSpace(prompt) == "" || !strings.Contains(prompt, "不能丢失的普通消息") {
			t.Fatalf("prompt[%d] lost ordinary message: %q", i, prompt)
		}
	}
}

func TestInstructionReentryDoesNotConsumeProviderInterruptionBudget(t *testing.T) {
	var engine *Engine
	var itemID string
	proxyAgent := &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{hang: true},
		{hang: true},
		{hang: true},
		{hang: true},
		{respond: func(string) string {
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "连续引导已处理", true, nil)
			}
			return "已生成最终草稿"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-instruction-reentry-budget", "原始任务")}, nil)
	itemID = item.ID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- engine.ProcessRound(context.Background(), sub, item.ID)
	}()

	for i := 1; i <= 5; i++ {
		waitFor(t, 2*time.Second, func() bool { return proxyAgent.promptCount() == i }, fmt.Sprintf("proxy attempt %d to start", i))
		if err := engine.AddInstruction(context.Background(), item.ID, fmt.Sprintf("第%d次引导", i)); err != nil {
			t.Fatal(err)
		}
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ProcessRound returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ProcessRound did not finish after instruction re-entry")
	}

	got := engine.store.Item(item.ID)
	if got == nil || got.Status != StatusDraft || got.ReplyDraft != "连续引导已处理" {
		t.Fatalf("final item = %#v, want instruction reply draft", got)
	}
	if got.DeliveredMsgCount != 1 || got.DeliveredInstrCount != 5 {
		t.Fatalf("delivery cursors = messages:%d instructions:%d, want 1/5", got.DeliveredMsgCount, got.DeliveredInstrCount)
	}

	proxyAgent.mu.Lock()
	prompts := append([]string(nil), proxyAgent.prompts...)
	proxyAgent.mu.Unlock()
	if len(prompts) != 6 {
		t.Fatalf("prompt count = %d, want five interrupted attempts plus success", len(prompts))
	}
	for i := 1; i <= 5; i++ {
		turnInput := mustParseProxyTurnInputForTest(t, prompts[i])
		if got := proxyTurnDirectiveText(turnInput, "instruction"); got != fmt.Sprintf("第%d次引导", i) {
			t.Fatalf("prompt[%d] instruction = %q", i, got)
		}
	}
}

func TestProviderInterruptionStopsAfterRetryLimitWithoutAdvancingDeliveryCursors(t *testing.T) {
	interrupted := agentruntime.Event{
		Type:     agentruntime.EventError,
		Error:    errors.New("codex app-server turn interrupted"),
		Metadata: map[string]any{"turn_status": "interrupted"},
	}
	proxyAgent := &stubAgent{behaviors: []stubBehavior{
		{events: []agentruntime.Event{interrupted}},
		{events: []agentruntime.Event{interrupted}},
		{events: []agentruntime.Event{interrupted}},
		{events: []agentruntime.Event{interrupted}},
	}}
	engine, sub := newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(
		sub,
		[]platformapi.Message{testMessage("m-interrupt-limit", "不能丢失的普通消息")},
		[]UserInstruction{{Content: "不能丢失的人工引导"}},
	)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	err := engine.ProcessRound(context.Background(), sub, item.ID)
	if err == nil || !strings.Contains(err.Error(), "more than 3 consecutive retries") {
		t.Fatalf("ProcessRound error = %v, want bounded interruption failure", err)
	}

	got := engine.store.Item(item.ID)
	if got == nil || got.Status != StatusFailed {
		t.Fatalf("final item = %#v, want failed", got)
	}
	if got.DeliveredMsgCount != 0 {
		t.Fatalf("DeliveredMsgCount = %d, want retained cursor", got.DeliveredMsgCount)
	}
	if got.DeliveredInstrCount != 0 {
		t.Fatalf("DeliveredInstrCount = %d, want retained cursor", got.DeliveredInstrCount)
	}
	if got.ReplyDraft != "" || got.ActionPlan != nil || got.Decision != nil {
		t.Fatalf("failed item has fabricated terminal output: %#v", got)
	}

	proxyAgent.mu.Lock()
	prompts := append([]string(nil), proxyAgent.prompts...)
	proxyAgent.mu.Unlock()
	if len(prompts) != 4 {
		t.Fatalf("prompt count = %d, want initial attempt plus three retries", len(prompts))
	}
	for i, prompt := range prompts {
		if strings.TrimSpace(prompt) == "" || !strings.Contains(prompt, "不能丢失的普通消息") || !strings.Contains(prompt, "不能丢失的人工引导") {
			t.Fatalf("prompt[%d] lost pending input: %q", i, prompt)
		}
	}
}

func TestExecutionResultMissingTerminalPlanGetsOneBoundedReminder(t *testing.T) {
	var engine *Engine
	var itemID string
	proxyAgent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { return "执行结果已看完" }},
		{respond: func(string) string {
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "最终结论", true, nil)
			}
			return "已补最终计划"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-terminal-reminder", "执行原始任务")}, nil)
	item.DeliveredMsgCount = len(item.AllMessages())
	item.ExecResults = []ExecResultEvent{{
		ExecID: "exec-terminal-reminder",
		ItemID: "original-item",
		Result: "执行副作用已经完成",
	}}
	itemID = item.ID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error: %v", err)
	}

	got := engine.store.Item(item.ID)
	if got == nil || got.Status != StatusDraft || got.ReplyDraft != "最终结论" || got.ActionPlan == nil {
		t.Fatalf("final item = %#v, want terminal reply plan", got)
	}
	if got.TerminalPlanReminderCount != 1 {
		t.Fatalf("TerminalPlanReminderCount = %d, want 1", got.TerminalPlanReminderCount)
	}
	proxyAgent.mu.Lock()
	prompts := append([]string(nil), proxyAgent.prompts...)
	proxyAgent.mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("prompt count = %d, want initial result plus one reminder", len(prompts))
	}
	if !strings.Contains(prompts[1], "terminal_plan_missing") || !strings.Contains(prompts[1], "不要重复") {
		t.Fatalf("reminder prompt missing bounded recovery guidance: %q", prompts[1])
	}
	if strings.Contains(prompts[1], "执行副作用已经完成") || strings.Contains(prompts[1], "执行原始任务") {
		t.Fatalf("reminder replayed prior task or result payload: %q", prompts[1])
	}
}

func TestExecutionResultMissingTerminalPlanReminderExhaustionFailsWithoutEmptyDraft(t *testing.T) {
	proxyAgent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { return "只做分析，不提交计划" }},
		{respond: func(string) string { return "仍然没有计划" }},
	}}
	engine, sub := newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-terminal-exhausted", "执行原始任务")}, nil)
	item.DeliveredMsgCount = len(item.AllMessages())
	item.ExecResults = []ExecResultEvent{{
		ExecID: "exec-terminal-exhausted",
		ItemID: "original-item",
		Result: "执行已经完成",
	}}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	err := engine.ProcessRound(context.Background(), sub, item.ID)
	if err == nil || !strings.Contains(err.Error(), "terminal_plan_missing") {
		t.Fatalf("ProcessRound error = %v, want terminal_plan_missing", err)
	}
	got := engine.store.Item(item.ID)
	if got == nil || got.Status != StatusFailed || !strings.Contains(got.Error, "terminal_plan_missing") {
		t.Fatalf("final item = %#v, want failed terminal_plan_missing", got)
	}
	if got.ReplyDraft != "" || got.ActionPlan != nil || got.Decision != nil {
		t.Fatalf("exhausted reminder created an empty/sendable draft or plan: %#v", got)
	}
	if got.TerminalPlanReminderCount != 1 {
		t.Fatalf("TerminalPlanReminderCount = %d, want durable bound 1", got.TerminalPlanReminderCount)
	}
	if got.DeliveredExecResultCount != 1 {
		t.Fatalf("DeliveredExecResultCount = %d, want successful initial delivery", got.DeliveredExecResultCount)
	}
	proxyAgent.mu.Lock()
	prompts := append([]string(nil), proxyAgent.prompts...)
	proxyAgent.mu.Unlock()
	if len(prompts) != 2 || strings.TrimSpace(prompts[1]) == "" {
		t.Fatalf("prompts = %#v, want one non-empty reminder and no empty turn", prompts)
	}
}

func TestTerminalPlanReminderClaimSurvivesReentryWithoutReplay(t *testing.T) {
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(string) string { return "must not run" },
	}}}
	engine, sub := newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-terminal-claimed", "执行原始任务")}, nil)
	item.DeliveredMsgCount = len(item.AllMessages())
	item.ExecResults = []ExecResultEvent{{
		ExecID: "exec-terminal-claimed",
		ItemID: "original-item",
		Result: "副作用已经完成",
	}}
	item.DeliveredExecResultCount = len(item.ExecResults)
	item.TerminalPlanReminderCount = terminalPlanMissingReminderLimit
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error after durable reminder claim: %v", err)
	}

	got := engine.store.Item(item.ID)
	if got == nil || got.Status != StatusFailed || !strings.Contains(got.Error, "terminal_plan_missing") {
		t.Fatalf("final item = %#v, want terminal_plan_missing failure", got)
	}
	if got.TerminalPlanReminderCount != terminalPlanMissingReminderLimit {
		t.Fatalf("TerminalPlanReminderCount = %d, want durable limit %d", got.TerminalPlanReminderCount, terminalPlanMissingReminderLimit)
	}
	if got.ReplyDraft != "" || got.ActionPlan != nil || got.Decision != nil {
		t.Fatalf("re-entry generated an empty terminal draft/plan: %#v", got)
	}
	if got := proxyAgent.promptCount(); got != 0 {
		t.Fatalf("durably claimed reminder was replayed %d times", got)
	}
}

func TestFollowUpExecuteFromExecutionResultStaysProcessing(t *testing.T) {
	for _, carrier := range []string{"exec_results", "legacy_execution_result"} {
		t.Run(carrier, func(t *testing.T) {
			var engine *Engine
			var started atomic.Bool
			proxyAgent := &stubAgent{behaviors: []stubBehavior{{
				respond: func(prompt string) string {
					itemID := extractTestItemID(prompt, engine)
					if itemID != "" && !started.Swap(true) {
						if _, err := engine.BeginExternalExecute(itemID, "部署已完成评审的变更"); err != nil {
							return "启动后续执行失败：" + err.Error()
						}
						if _, err := engine.InternalReply(context.Background(), itemID, "MR 没问题，我部署一下", false, nil); err != nil {
							return "生成回执失败：" + err.Error()
						}
					}
					return "已发起后续执行"
				},
			}}}
			var sub dingconfig.SubscriptionConfig
			engine, sub = newRoundTestEngine(t, proxyAgent)
			sub.SendPolicy = dingconfig.SendPolicyAuto
			engine.cfg.Subscriptions[0].SendPolicy = dingconfig.SendPolicyAuto
			engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
				"dws_bin": fakeDWSBinRecordingCalls(t, t.TempDir()+"/dws-calls.log"),
			})
			item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "帮我看下这个 MR")}, nil)
			item.DeliveredMsgCount = len(item.Messages)
			if carrier == "exec_results" {
				item.ExecResults = []ExecResultEvent{{
					ExecID: "exec-review",
					ItemID: item.ID,
					Result: "MR 已合入，review 通过。",
				}}
			} else {
				item.ExecutionResult = "MR 已合入，review 通过。"
			}
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}

			if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
				t.Fatalf("ProcessRound returned error: %v", err)
			}
			got := engine.store.Item(item.ID)
			if got == nil || got.Status != StatusProcessing || !got.AsyncExec || got.SentAt == nil {
				t.Fatalf("follow-up execution item = %+v, want sent reply plus processing AsyncExec", got)
			}
			if got.ReplyDraft != "MR 没问题，我部署一下" {
				t.Fatalf("follow-up execution reply = %q", got.ReplyDraft)
			}
			if carrier == "exec_results" && got.DeliveredExecResultCount != 1 {
				t.Fatalf("DeliveredExecResultCount = %d, want 1", got.DeliveredExecResultCount)
			}
			if carrier == "legacy_execution_result" && !got.DeliveredExecutionResult {
				t.Fatal("legacy ExecutionResult should be marked delivered before follow-up execute")
			}

			execID := requireActiveExecIDs(t, engine, item.ID, 1)[0]
			if err := engine.CompleteExternalExecute(item.ID, execID, "部署完成", ""); err != nil {
				t.Fatalf("CompleteExternalExecute returned error: %v", err)
			}
			if got := engine.store.Item(item.ID); got == nil || got.Status != StatusSuperseded {
				t.Fatalf("completed follow-up item = %+v, want superseded", got)
			}
			waitFor(t, 3*time.Second, func() bool {
				for _, candidate := range engine.store.ListInbox() {
					if candidate.ID != item.ID && len(candidate.ExecResults) > 0 && candidate.ExecResults[0].Result == "部署完成" {
						return true
					}
				}
				return false
			}, "new round with follow-up execution result")
		})
	}
}

func TestApprovalFollowUpExecuteKeepsApprovableDraft(t *testing.T) {
	var engine *Engine
	var started atomic.Bool
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" && !started.Swap(true) {
				if _, err := engine.BeginExternalExecute(itemID, "部署已完成评审的变更"); err != nil {
					return "启动后续执行失败：" + err.Error()
				}
				if _, err := engine.InternalReply(context.Background(), itemID, "MR 没问题，我部署一下", false, nil); err != nil {
					return "生成回执失败：" + err.Error()
				}
			}
			return "已生成草稿并发起后续执行"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "帮我看下这个 MR")}, nil)
	item.DeliveredMsgCount = len(item.Messages)
	item.ExecResults = []ExecResultEvent{{
		ExecID: "exec-review",
		ItemID: item.ID,
		Result: "MR 已合入，review 通过。",
	}}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error: %v", err)
	}
	got := engine.store.Item(item.ID)
	if got == nil || got.Status != StatusDraft || !got.AsyncExec || got.SentAt != nil {
		t.Fatalf("approval follow-up item = %+v, want approvable draft with running execution", got)
	}
	if got.ReplyDraft != "MR 没问题，我部署一下" {
		t.Fatalf("approval follow-up draft = %q", got.ReplyDraft)
	}

	execID := requireActiveExecIDs(t, engine, item.ID, 1)[0]
	if err := engine.CompleteExternalExecute(item.ID, execID, "部署完成", ""); err != nil {
		t.Fatalf("CompleteExternalExecute returned error: %v", err)
	}
	got = engine.store.Item(item.ID)
	if got == nil || got.Status != StatusDraft || got.AsyncExec {
		t.Fatalf("completed approval follow-up item = %+v, want settled approvable draft", got)
	}
	waitFor(t, 3*time.Second, func() bool {
		for _, candidate := range engine.store.ListInbox() {
			if candidate.ID != item.ID && len(candidate.ExecResults) > 0 && candidate.ExecResults[0].Result == "部署完成" {
				return true
			}
		}
		return false
	}, "new round with approval follow-up result")
}

// 回归（MR 评论反馈）：detach execution 完成后走 CompleteExternalExecute →
// flush → dispatchRound 创建只含 ExecResults 的新 round，原 newRoundItem(sub, nil, ...)
// 生成的 item.Message 是空结构。reply --quote <item_id> 引用的是这个空 Message，
// send() 因缺 OpenMessageID/SenderOpenID 把 quoted reply 降级为普通 send。
// 修复：dispatchRound 在 msgs 空但 execResults 非空时，从 execResults[].ItemID
// 解析原触发 item，把原 Message 带到新 round，供 reply --quote 引用触发消息。
func TestExecResultRoundCarriesOriginalMessageForQuote(t *testing.T) {
	var engine *Engine
	var mu sync.Mutex
	var prompts []string
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.BeginExternalExecute(itemID, "后台执行一个长任务")
			}
			return "已启动执行"
		},
	}, {
		respond: func(prompt string) string {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "任务完成", true, nil)
			}
			return "已生成草稿"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	// 原触发消息带 OpenMessageID + SenderOpenID（reply --quote 引用需要的两个字段）
	origMsg := platformapi.Message{
		ID:             "m-orig",
		OpenMessageID:  "msgOrigAAA",
		SenderOpenID:   "userOrigBBB",
		ConversationID: "cidOrigCCC",
		Sender:         "对方",
		Content:        "帮我跑个长任务",
	}
	item := newRoundItem(sub, []platformapi.Message{origMsg}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error: %v", err)
	}
	execID := requireActiveExecIDs(t, engine, item.ID, 1)[0]
	if err := engine.CompleteExternalExecute(item.ID, execID, "任务完成", ""); err != nil {
		t.Fatalf("CompleteExternalExecute returned error: %v", err)
	}

	// 新 round 应带原触发消息的 OpenMessageID/SenderOpenID，供 reply --quote 引用
	var newRound *InboxItem
	waitFor(t, 3*time.Second, func() bool {
		for _, it := range engine.store.ListInbox() {
			if it.ID != item.ID && len(it.ExecResults) > 0 {
				newRound = it
				return true
			}
		}
		return false
	}, "new round created with execution result")
	if newRound == nil {
		t.Fatal("new round not found")
	}
	if newRound.Message.OpenMessageID != "msgOrigAAA" {
		t.Fatalf("new round item.Message.OpenMessageID = %q, want %q (for reply --quote to reference trigger message)",
			newRound.Message.OpenMessageID, "msgOrigAAA")
	}
	if newRound.Message.SenderOpenID != "userOrigBBB" {
		t.Fatalf("new round item.Message.SenderOpenID = %q, want %q", newRound.Message.SenderOpenID, "userOrigBBB")
	}
}

// 回归：detach 执行结果已到达（ExecResults 非空），proxy 在承接结果和
// 唯一 reminder 中都只回 NO_REPLY、没调 ignore。不得生成可发送的空草稿。
func TestExecResultNoReplyWithoutIgnoreFailsAfterBoundedReminder(t *testing.T) {
	var engine *Engine
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		// 第 1 轮：发起 detach 执行，回执带 NO_REPLY。
		respond: func(prompt string) string {
			if itemID := extractTestItemID(prompt, engine); itemID != "" {
				_, _ = engine.BeginExternalExecute(itemID, "排查部署起不来")
			}
			return "已委托 execution 排查，完成后同步。NO_REPLY"
		},
	}, {
		// 第 2 轮（承接执行结果的新 round）：proxy 又只回 NO_REPLY，不调 ignore。
		respond: func(string) string {
			return "NO_REPLY"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "看下部署为啥起不来")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error: %v", err)
	}
	// 执行完成，注入一份有价值的根因结论。
	execID := requireActiveExecIDs(t, engine, item.ID, 1)[0]
	if err := engine.CompleteExternalExecute(item.ID, execID,
		"根因：decode 实例在 L20 池排队 ~2h 才调度出 pod，超过就绪超时被判失败，现已自愈。", ""); err != nil {
		t.Fatalf("CompleteExternalExecute returned error: %v", err)
	}
	// 承接结果的新 round 和 reminder 都只说 NO_REPLY：明确失败，不生成草稿。
	waitFor(t, 3*time.Second, func() bool {
		for _, it := range engine.store.ListInbox() {
			if it.ID != item.ID && it.Status == StatusFailed {
				return true
			}
		}
		return false
	}, "execution result item to fail after bounded reminder")

	for _, it := range engine.store.ListInbox() {
		if it.ID != item.ID {
			if it.Status != StatusFailed || !strings.Contains(it.Error, "terminal_plan_missing") {
				t.Fatalf("new round = %#v, want terminal_plan_missing failure", it)
			}
			if it.ReplyDraft != "" || it.ActionPlan != nil || it.Decision != nil {
				t.Fatalf("new round created a sendable draft/plan: %#v", it)
			}
			if len(it.ExecResults) == 0 {
				t.Fatal("new round should carry the ExecResults")
			}
			if it.TerminalPlanReminderCount != 1 {
				t.Fatalf("TerminalPlanReminderCount = %d, want 1", it.TerminalPlanReminderCount)
			}
		}
	}
}

func TestExecResultLongTextWithoutTerminalPlanDoesNotBecomeDraft(t *testing.T) {
	var engine *Engine
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			if itemID := extractTestItemID(prompt, engine); itemID != "" {
				_, _ = engine.BeginExternalExecute(itemID, "排查部署起不来")
			}
			return "已委托 execution 排查，完成后同步。NO_REPLY"
		},
	}, {
		respond: func(string) string {
			return "根因已经确认：实例排队超过就绪超时，后续建议调整超时和池容量。这里提到 NO_REPLY 只是引用日志里的标记，不代表无需回复。"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "看下部署为啥起不来")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error: %v", err)
	}
	execID := requireActiveExecIDs(t, engine, item.ID, 1)[0]
	if err := engine.CompleteExternalExecute(item.ID, execID, "根因：排队超时。", ""); err != nil {
		t.Fatalf("CompleteExternalExecute returned error: %v", err)
	}

	waitFor(t, 3*time.Second, func() bool {
		for _, it := range engine.store.ListInbox() {
			if it.ID != item.ID && it.Status == StatusFailed {
				return true
			}
		}
		return false
	}, "long execution result text without a terminal plan to fail")
	for _, it := range engine.store.ListInbox() {
		if it.ID != item.ID && (it.ReplyDraft != "" || it.ActionPlan != nil || it.Decision != nil) {
			t.Fatalf("long text fallback created a sendable draft/plan: %#v", it)
		}
	}
}

// ── Scenario 4: agent 输出 NO_REPLY 文本但没调任何 CLI 工具 → 对你说 ──

func TestNoAction_TextNoReplyWithoutIgnoreBecomesPendingReply(t *testing.T) {
	for _, text := range []string{"NO_REPLY", "无需回复", "no_reply", "不需要回复"} {
		t.Run(text, func(t *testing.T) {
			finalText := text
			agent := &stubAgent{behaviors: []stubBehavior{{
				respond: func(string) string {
					// 不调任何 CLI 工具，只返回文本
					return finalText
				},
			}}}
			var sub dingconfig.SubscriptionConfig
			var engine *Engine
			engine, sub = newRoundTestEngine(t, agent)

			engine.EnqueueMessage(sub, testMessage("m1", "回显消息"))
			waitFor(t, 2*time.Second, func() bool {
				item := soleOpenItem(engine)
				return item != nil && item.Status == StatusPendingReply
			}, "item to leave processing")

			item := soleOpenItem(engine)
			if item.Status != StatusPendingReply {
				t.Fatalf("expected StatusPendingReply for %q, got %s", finalText, item.Status)
			}
			if item.ReplyDraft != strings.TrimSpace(finalText) {
				t.Fatalf("ReplyDraft = %q, want %q", item.ReplyDraft, strings.TrimSpace(finalText))
			}
		})
	}
}

// ── Scenario 5: agent 有文本输出但没调 CLI 工具 → 应标记 failed ──

func TestNoAction_TrulyNoAction(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(string) string {
			// 不调 CLI 工具，输出纯文本——agent 在向用户提问/汇报
			return "让我想想..."
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	var engine *Engine
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "你好"))
	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusPendingReply
	}, "item to be pending_reply for text-only output")

	item := soleOpenItem(engine)
	if item.Status != StatusPendingReply {
		t.Fatalf("expected StatusPendingReply for text-only output, got %s", item.Status)
	}
	if item.ReplyDraft == "" {
		t.Fatal("ReplyDraft should contain agent text for pending_reply")
	}
}

func TestNoAction_DiagnosticErrorWordsRemainPendingReply(t *testing.T) {
	for _, finalText := range []string{
		"API Error: 400 event:error",
		"Error: 429 rate limit exceeded",
		"实测结果：qodercli 返回 Not logged in，但代理本身工作正常。",
		"排查结论：上游返回 Response status code 401；当前代理本身工作正常。",
		"文档说明里写着 You've hit your session limit，这不是本轮代理错误。",
	} {
		t.Run(finalText, func(t *testing.T) {
			agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return finalText }}}}
			engine, sub := newRoundTestEngine(t, agent)
			engine.EnqueueMessage(sub, testMessage("m-diagnostic", "检查另一个 CLI 的状态"))
			waitFor(t, 2*time.Second, func() bool {
				item := soleOpenItem(engine)
				return item != nil && item.Status == StatusPendingReply
			}, "diagnostic text to remain pending reply")
			item := soleOpenItem(engine)
			if item.ReplyDraft != finalText || item.Error != "" {
				t.Fatalf("item = %#v, want untouched diagnostic draft without failure", item)
			}
		})
	}
}

func TestNoAction_RawProviderFailureEnvelopeFails(t *testing.T) {
	for _, finalText := range []string{
		"Not logged in · Please run /login",
		"You've hit your session limit · resets 9am (UTC)",
		"Usage limit reached: please try again later",
		"Response status code 401",
	} {
		t.Run(finalText, func(t *testing.T) {
			agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return finalText }}}}
			engine, sub := newRoundTestEngine(t, agent)
			engine.EnqueueMessage(sub, testMessage("m-provider-error", "处理这条消息"))
			waitFor(t, 2*time.Second, func() bool {
				item := soleOpenItem(engine)
				return item != nil && item.Status == StatusFailed
			}, "raw provider error envelope to fail closed")
			item := soleOpenItem(engine)
			if item.Error != finalText || item.ReplyDraft != "" {
				t.Fatalf("item = %#v, want non-sendable provider failure", item)
			}
		})
	}
}

func TestNoAction_EmptySuccessfulTurnFailsRound(t *testing.T) {
	tests := []struct {
		name     string
		response string
		events   []agentruntime.Event
	}{
		{name: "without tool call"},
		{name: "whitespace only", response: "  \n\t"},
		{
			name: "after command",
			events: []agentruntime.Event{
				{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolInput: "touch marker"},
				{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolStatus: "completed"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent := &stubAgent{behaviors: []stubBehavior{{
				events: tt.events,
				respond: func(string) string {
					return tt.response
				},
			}}}
			engine, sub := newRoundTestEngine(t, agent)

			engine.EnqueueMessage(sub, testMessage("m1", "执行任务"))
			waitFor(t, 2*time.Second, func() bool {
				item := soleOpenItem(engine)
				return item != nil && item.Status == StatusFailed
			}, "empty successful turn to fail")

			item := soleOpenItem(engine)
			if item.Status != StatusFailed {
				t.Fatalf("status = %s, want %s", item.Status, StatusFailed)
			}
			if item.Error != errAgentNoTerminalOutput.Error() {
				t.Fatalf("error = %q, want %q", item.Error, errAgentNoTerminalOutput)
			}
			if item.ReplyDraft != "" {
				t.Fatalf("ReplyDraft = %q, want empty", item.ReplyDraft)
			}
		})
	}
}

func TestNoAction_FailedToolResultRecoversInSameSession(t *testing.T) {
	success := true
	failedTool := agentruntime.Event{
		Type:        agentruntime.EventToolResult,
		ToolName:    "Bash",
		ToolStatus:  "failed",
		ToolSuccess: &success,
	}
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{
		{
			events:  []agentruntime.Event{failedTool},
			respond: func(string) string { return "" },
		},
		{
			respond: func(prompt string) string {
				itemID := extractTestItemID(prompt, engine)
				if itemID == "" {
					itemID = engine.activeProxyItemIDForSubscription("sub_test")
				}
				if itemID != "" {
					_, _ = engine.InternalReply(context.Background(), itemID, "已换用备选方案完成", true, nil)
				}
				return ""
			},
		},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "先试一条可能失败的命令"))
	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusDraft
	}, "failed tool result to recover into a draft")

	item := soleOpenItem(engine)
	if item.ReplyDraft != "已换用备选方案完成" || item.Error != "" {
		t.Fatalf("recovered item = %#v, want successful draft without round error", item)
	}
	if got := agent.promptCount(); got != 2 {
		t.Fatalf("prompt count = %d, want initial turn plus one bounded recovery", got)
	}
	if got := len(agent.startedSessionIDs()); got != 1 {
		t.Fatalf("session starts = %d, want recovery in the same session", got)
	}
	agent.mu.Lock()
	recoveryPrompt := agent.prompts[1]
	agent.mu.Unlock()
	if !strings.Contains(recoveryPrompt, "工具调用返回了失败结果") {
		t.Fatalf("recovery prompt missing failure guidance: %q", recoveryPrompt)
	}
	foundAudit := false
	for _, event := range item.Events {
		if event.Type == agentruntime.EventToolResult && strings.Contains(event.Error, "status failed") {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatalf("failed tool audit was not retained: %#v", item.Events)
	}
}

func TestToolFailureRecoveryPinsCompletedRuntimeAndRefreshesPolicySnapshot(t *testing.T) {
	root := t.TempDir()
	toolEventsEmitted := make(chan struct{})
	configUpdated := make(chan struct{})
	recoverySubmitted := make(chan error, 1)
	failed := false
	var engine *Engine
	oldAgent := &stubAgent{behaviors: []stubBehavior{
		{
			events: []agentruntime.Event{{
				Type: agentruntime.EventToolResult, ToolName: "OpenCode Bash", ToolStatus: "error", ToolSuccess: &failed,
			}},
			respond: func(string) string { return "" },
			afterEvents: func() {
				close(toolEventsEmitted)
				<-configUpdated
			},
		},
		{
			respond: func(string) string {
				turn, err := engine.ResolveProxyTurnContext("sub-pinned-recovery")
				if err == nil {
					result, submitErr := engine.SubmitActionPlan(context.Background(), turn.ItemID, ActionPlanRequest{
						Revision: turn.Revision,
						Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "旧 session 已完成恢复"}},
					}, ActionPlanAuthorization{})
					err = submitErr
					if err == nil && result.Status != "draft_created" {
						err = fmt.Errorf("pinned implicit action status = %q", result.Status)
					}
				}
				recoverySubmitted <- err
				return ""
			},
		},
	}}
	newAgent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		itemID := engine.activeProxyItemIDForSubscription("sub-pinned-recovery")
		if itemID != "" {
			_ = engine.InternalIgnore(itemID, "新 runtime 下一轮生效")
		}
		return ""
	}}}}
	agentType := fmt.Sprintf("stub-pinned-recovery-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		if opts["model"] == "new-model" {
			return newAgent, nil
		}
		return oldAgent, nil
	})
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: root, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentType},
			"execution":          {Type: agentType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID: "sub-pinned-recovery", Name: "pinned recovery", Platform: "dingtalkdws",
			Source: dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			Mode:   dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyAuto,
			ProxyAgent: "subscription_proxy", Proxy: dingconfig.AgentConfig{Model: "old-model"},
		}},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine = NewEngine(cfg, store)
	t.Cleanup(engine.ResetRuntimes)
	sub := cfg.Subscriptions[0]
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-recovery-config", "执行并在失败后恢复")}, nil)
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- engine.ProcessRound(context.Background(), sub, item.ID) }()
	select {
	case <-toolEventsEmitted:
	case <-time.After(time.Second):
		t.Fatal("first failed ToolResult was not emitted")
	}
	if err := engine.withConfigMutation(func() error {
		next := engine.cfg.Subscriptions[0]
		next.SendPolicy = dingconfig.SendPolicyApproval
		next.Proxy.Model = "new-model"
		engine.cfg.Subscriptions[0] = next
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(configUpdated)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("bounded recovery did not finish")
	}
	select {
	case err := <-recoverySubmitted:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("pinned recovery did not submit through its old implicit tool contract")
	}
	got := store.ItemSnapshot(item.ID)
	if got.Status != StatusDraft || got.ReplyDraft != "旧 session 已完成恢复" ||
		got.ActionPlan == nil || got.ActionPlan.Actions[0].AnchorMessageID != "" {
		t.Fatalf("recovered item = %#v", got)
	}
	if oldAgent.promptCount() != 2 || len(oldAgent.startedSessionIDs()) != 1 || newAgent.promptCount() != 0 {
		t.Fatalf("runtime switch crossed recovery: old prompts=%d old starts=%v new prompts=%d",
			oldAgent.promptCount(), oldAgent.startedSessionIDs(), newAgent.promptCount())
	}
	oldAgent.mu.Lock()
	recoveryPrompt := oldAgent.prompts[1]
	oldSession := oldAgent.sessions[0]
	oldAgent.mu.Unlock()
	recoveryTurn := mustParseProxyTurnInputForTest(t, recoveryPrompt)
	if recoveryTurn.BridgeState.SendPolicy != dingconfig.SendPolicyApproval || recoveryTurn.BridgeState.CommandMode != "turn_context" {
		t.Fatalf("recovery bridge state = %#v", recoveryTurn.BridgeState)
	}
	if got := proxyTurnDirectiveText(recoveryTurn, "tool_failure_recovery"); !strings.Contains(got, "工具调用返回了失败结果") || !strings.Contains(got, "有界恢复续轮（1/1）") {
		t.Fatalf("recovery directive = %q", got)
	}
	if strings.Contains(recoveryPrompt, "runtime_protocol_transition=pinned") {
		t.Fatalf("send_policy-only change unexpectedly changed the unified command protocol:\n%s", recoveryPrompt)
	}

	updatedSub := engine.cfg.Subscriptions[0]
	nextItem := newRoundItem(updatedSub, []platformapi.Message{testMessage("m-after-recovery", "下一轮")}, nil)
	if err := store.UpsertItem(nextItem); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), updatedSub, nextItem.ID); err != nil {
		t.Fatal(err)
	}
	if newAgent.promptCount() != 1 || oldSession.Alive() {
		t.Fatalf("next turn did not switch runtime safely: new prompts=%d old alive=%v", newAgent.promptCount(), oldSession.Alive())
	}
	newAgent.mu.Lock()
	nextPrompt := newAgent.prompts[0]
	newAgent.mu.Unlock()
	nextTurn := mustParseProxyTurnInputForTest(t, nextPrompt)
	if nextTurn.BridgeState.CommandMode != "turn_context" || strings.Contains(nextPrompt, nextItem.ID) {
		t.Fatalf("next normal turn did not retain the unified implicit protocol without leaking item ID:\n%s", nextPrompt)
	}
}

func TestBuildToolFailureRecoveryPromptUsesUnifiedGroupProtocol(t *testing.T) {
	sub := dingconfig.SubscriptionConfig{
		Source:     dingconfig.SourceConfig{Type: "group"},
		SendPolicy: dingconfig.SendPolicyAuto,
	}
	prompt := buildToolFailureRecoveryPrompt(1, sub)
	turnInput := mustParseProxyTurnInputForTest(t, prompt)
	if turnInput.BridgeState.CommandMode != "turn_context" || turnInput.BridgeState.SourceType != "group" {
		t.Fatalf("group recovery bridge state = %#v", turnInput.BridgeState)
	}
	for _, want := range []string{
		"当前订阅 Turn",
		"reply/act/ignore 协议",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("group recovery prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, forbidden := range []string{"respond", "当前单聊 Round"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("group recovery prompt contains deprecated or direct-only protocol %q:\n%s", forbidden, prompt)
		}
	}
}

func TestP2DeliveryUnknownDoesNotEnterAutomaticToolRecovery(t *testing.T) {
	exitCode := 1
	succeeded := true
	const (
		category   = "implicit_turn_delivery_unknown"
		toolResult = category + ": external delivery may have succeeded; verify in DingTalk before retrying"
	)
	agent := &stubAgent{behaviors: []stubBehavior{
		{
			events: []agentruntime.Event{{
				Type:         agentruntime.EventToolResult,
				ToolName:     "Bash",
				ToolResult:   toolResult,
				ToolExitCode: &exitCode,
				ToolSuccess:  &succeeded,
			}},
			respond: func(string) string { return "" },
		},
		{respond: func(string) string { return "AUTOMATIC_RECOVERY_RAN" }},
	}}
	engine, sub := newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m-delivery-unknown", "发送一条消息"))
	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusFailed
	}, "delivery-unknown tool result to fail closed")

	item := soleOpenItem(engine)
	if item.Status != StatusFailed || item.Error != category || item.ReplyDraft != "" {
		t.Fatalf("delivery-unknown item = %#v, want failed with safe category and no reply", item)
	}
	if got := agent.promptCount(); got != 1 {
		t.Fatalf("prompt count = %d, want no automatic recovery turn", got)
	}
	if item.DeliveredMsgCount != 0 || item.DeliveredInstrCount != 0 || item.DeliveredExecResultCount != 0 ||
		item.DeliveredExecProgressCount != 0 || item.DeliveredExecutionResult {
		t.Fatalf("delivery cursors advanced for delivery-unknown failure: %#v", item)
	}
	if item.ActionPlan != nil || len(item.ActionAttempts) != 0 {
		t.Fatalf("delivery-unknown failure created action state: plan=%#v attempts=%#v", item.ActionPlan, item.ActionAttempts)
	}
	foundAudit := false
	for _, event := range item.Events {
		if event.Type == agentruntime.EventToolResult && event.ToolResult == toolResult {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatalf("original delivery-unknown ToolResult audit was not retained: %#v", item.Events)
	}
}

func TestNoAction_FailedToolRecoveryExhaustionFailsRoundWithToolError(t *testing.T) {
	exitCode := 7
	succeeded := true
	failed := false
	tests := []struct {
		name               string
		initialEvent       agentruntime.Event
		recoveryEvents     []agentruntime.Event
		wantError          string
		wantFailedAudits   int
		wantOriginalAudits int
	}{
		{
			name:               "nonzero exit",
			initialEvent:       agentruntime.Event{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolExitCode: &exitCode, ToolSuccess: &succeeded},
			recoveryEvents:     []agentruntime.Event{{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolExitCode: &exitCode, ToolSuccess: &succeeded}},
			wantError:          "tool failed with exit code 7",
			wantFailedAudits:   2,
			wantOriginalAudits: 2,
		},
		{
			name:               "success false",
			initialEvent:       agentruntime.Event{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolSuccess: &failed},
			recoveryEvents:     []agentruntime.Event{{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolSuccess: &failed}},
			wantError:          "tool failed",
			wantFailedAudits:   2,
			wantOriginalAudits: 2,
		},
		{
			name:               "different recovery error",
			initialEvent:       agentruntime.Event{Type: agentruntime.EventToolResult, ToolName: "Bash", Error: errors.New("permission denied by synthetic tool")},
			recoveryEvents:     []agentruntime.Event{{Type: agentruntime.EventToolResult, ToolName: "Bash", Error: errors.New("fallback tool failed")}},
			wantError:          "permission denied by synthetic tool",
			wantFailedAudits:   2,
			wantOriginalAudits: 1,
		},
		{
			name:               "empty recovery turn",
			initialEvent:       agentruntime.Event{Type: agentruntime.EventToolResult, ToolName: "Bash", Error: errors.New("original tool failure")},
			wantError:          "original tool failure",
			wantFailedAudits:   1,
			wantOriginalAudits: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent := &stubAgent{behaviors: []stubBehavior{
				{events: []agentruntime.Event{tt.initialEvent}, respond: func(string) string { return "" }},
				{events: tt.recoveryEvents, respond: func(string) string { return "" }},
			}}
			engine, sub := newRoundTestEngine(t, agent)

			engine.EnqueueMessage(sub, testMessage("m1", "执行失败的命令"))
			waitFor(t, 2*time.Second, func() bool {
				item := soleOpenItem(engine)
				return item != nil && item.Status == StatusFailed
			}, "bounded tool recovery to exhaust")

			item := soleOpenItem(engine)
			if item.Status != StatusFailed || item.Error != tt.wantError || item.ReplyDraft != "" {
				t.Fatalf("exhausted recovery item = %#v, want failed with original tool error %q", item, tt.wantError)
			}
			if got := agent.promptCount(); got != 2 {
				t.Fatalf("prompt count = %d, want exactly one recovery attempt", got)
			}
			failedAudits := 0
			originalAudits := 0
			for _, event := range item.Events {
				if event.Type == agentruntime.EventToolResult && event.Error != "" {
					failedAudits++
					if event.Error == tt.wantError {
						originalAudits++
					}
				}
			}
			if failedAudits != tt.wantFailedAudits || originalAudits != tt.wantOriginalAudits {
				t.Fatalf("failed ToolResult audits = %d/%d, original = %d/%d: %#v", failedAudits, tt.wantFailedAudits, originalAudits, tt.wantOriginalAudits, item.Events)
			}
		})
	}
}

func TestNoAction_TextAfterFailedToolResultWinsWithoutRecovery(t *testing.T) {
	failed := false
	agent := &stubAgent{behaviors: []stubBehavior{{
		events: []agentruntime.Event{{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolSuccess: &failed}},
		respond: func(string) string {
			return "命令失败，建议先检查本地环境。"
		},
	}}}
	engine, sub := newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "请检查环境"))
	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusPendingReply
	}, "text after tool failure to become pending_reply")

	item := soleOpenItem(engine)
	if item.ReplyDraft != "命令失败，建议先检查本地环境。" || item.Error != "" {
		t.Fatalf("item = %#v, want text fallback to win over prior tool failure", item)
	}
	if got := agent.promptCount(); got != 1 {
		t.Fatalf("prompt count = %d, want no recovery after useful text", got)
	}
}

func TestNoAction_EventErrorDuringToolRecoveryStillFailsRound(t *testing.T) {
	failed := false
	hardErr := fmt.Errorf("provider transport failed")
	agent := &stubAgent{behaviors: []stubBehavior{
		{
			events:  []agentruntime.Event{{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolSuccess: &failed}},
			respond: func(string) string { return "" },
		},
		{
			respond:       func(string) string { return "" },
			terminalError: hardErr,
		},
	}}
	engine, sub := newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "执行并恢复"))
	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusFailed
	}, "hard EventError during recovery to fail the round")

	item := soleOpenItem(engine)
	if !strings.Contains(item.Error, hardErr.Error()) {
		t.Fatalf("error = %q, want hard EventError", item.Error)
	}
	if got := agent.promptCount(); got != 2 {
		t.Fatalf("prompt count = %d, want one recovery before hard error", got)
	}
}

func TestEventToRecordToolFailureSignals(t *testing.T) {
	exitCode := 7
	failed := false
	succeeded := true
	tests := []struct {
		name  string
		event agentruntime.Event
		want  string
	}{
		{
			name:  "nonzero exit code",
			event: agentruntime.Event{Type: agentruntime.EventToolResult, ToolExitCode: &exitCode, ToolSuccess: &succeeded},
			want:  "exit code 7",
		},
		{
			name:  "success flag false",
			event: agentruntime.Event{Type: agentruntime.EventToolResult, ToolSuccess: &failed},
			want:  "tool failed",
		},
		{
			name:  "failed status overrides success flag",
			event: agentruntime.Event{Type: agentruntime.EventToolResult, ToolStatus: "failed", ToolSuccess: &succeeded},
			want:  "status failed",
		},
		{
			name: "safe implicit turn category overrides generic exit code",
			event: agentruntime.Event{
				Type:         agentruntime.EventToolResult,
				ToolResult:   "implicit_turn_operation_failed: the operation could not be completed; inspect current state before retrying",
				ToolExitCode: &exitCode,
			},
			want: "implicit_turn_operation_failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			record := EventToRecord("proxy", tt.event)
			if !strings.Contains(record.Error, tt.want) {
				t.Fatalf("Error = %q, want %q", record.Error, tt.want)
			}
		})
	}
}

func TestNoAction_StructuredAgentErrorMarksFailed(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{
		events: []agentruntime.Event{{Type: agentruntime.EventError, Error: errors.New("API Error: 400 event:error 模型提供商返回错误")}},
	}}}
	var sub dingconfig.SubscriptionConfig
	var engine *Engine
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "你好"))
	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusFailed
	}, "item to be failed for structured agent error")

	item := soleOpenItem(engine)
	if item.Status != StatusFailed {
		t.Fatalf("expected StatusFailed for structured agent error, got %s", item.Status)
	}
	if !strings.Contains(item.Error, "API Error") {
		t.Fatalf("error = %q, want API Error", item.Error)
	}
}

// ── Scenario 6: agent 调了 reply 但 reply 返回错误，自身有文本输出 → failed ──

func TestNoAction_ReplyFailsEmptyContent(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				// 空内容会导致 InternalReply 返回错误
				_, _ = engine.InternalReply(context.Background(), itemID, "", false, nil)
			}
			return "尝试了但失败"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "你好"))
	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusPendingReply
	}, "item to be pending_reply (agent output text explaining failure)")

	item := soleOpenItem(engine)
	if item.Status != StatusPendingReply {
		t.Fatalf("expected StatusPendingReply when reply fails but agent output text, got %s", item.Status)
	}
	if item.ReplyDraft == "" {
		t.Fatal("ReplyDraft should contain agent text for pending_reply")
	}
}

// ── Scenario 7: looksLikeNoReply 单元测试 ──

func TestLooksLikeNoReply(t *testing.T) {
	positives := []string{
		"NO_REPLY",
		"no_reply",
		"NO REPLY",
		"NOREPLY",
		"无需回复",
		"不需要回复",
		"No response requested.",
		"无需回复 · 这是我自己发出的笑话回复的回显，无需处理", // 信号在开头 + 全文短
		"NO_REPLY\n这是回显消息",
		"  NO_REPLY  ",
		"已委托 execution 排查，完成后同步。NO_REPLY", // 信号在结尾 + 一句话回执
	}
	for _, s := range positives {
		if !looksLikeNoReply(s) {
			t.Errorf("expected looksLikeNoReply(%q) = true", s)
		}
	}

	negatives := []string{
		"",
		"让我想想...",
		"已处理",
		"好的收到",
		"执行完毕",
		"reply sent",
		"忽略",     // 过宽裸词，不再单独触发（结构化 ignore 走 parseDecision）
		"IGNORE", // 同上
		// 回归：长篇结论正文里偶然出现信号词，绝不能被判成 no-reply 而丢弃。
		"根因：decode 实例在 CICD L20 池排队等 GPU 约 2 小时才调度出 pod，超过 CI 部署就绪超时被判失败；拿到资源后引擎干净拉起，当前已自愈。建议：调大就绪超时。（本轮无需回复对方，等我 reply）",
	}
	for _, s := range negatives {
		if looksLikeNoReply(s) {
			t.Errorf("expected looksLikeNoReply(%q) = false", s)
		}
	}
}

func TestIgnoreReasonFromAgentTextStripsLegacyDecisionJSON(t *testing.T) {
	if got := ignoreReasonFromAgentText(`{"action":"ignore","item_id":"item-1"}`); got != "" {
		t.Fatalf("ignoreReasonFromAgentText legacy JSON without reasoning = %q, want empty", got)
	}
	if got := ignoreReasonFromAgentText(`{"action":"ignore","reasoning":"不需要处理","item_id":"item-1"}`); got != "不需要处理" {
		t.Fatalf("ignoreReasonFromAgentText legacy JSON reasoning = %q, want 不需要处理", got)
	}
	if got := ignoreReasonFromAgentText("NO_REPLY\n这是回显消息"); got != "NO_REPLY\n这是回显消息" {
		t.Fatalf("ignoreReasonFromAgentText plain = %q", got)
	}
}

// ── Scenario 8: 用户中断后不自动重入，即使 agent 把 status 改回 processing ──

func TestUserInterruptStopsRerun(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{
		{hang: true}, // 轮次挂起，等用户中断
		{respond: func(string) string { return "不应该跑到第二轮" }},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "你好"))
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "proxy turn to start")

	item := soleOpenItem(engine)
	// 确定性重现竞态时序：用户标记中断 → agent 把状态改回 processing
	//（如调了 execute）→ 中断信号才到达。直接按序执行三步。
	engine.updateItem(item.ID, func(i *InboxItem) {
		i.Status = StatusDraft
		i.UserInterrupted = true
	})
	engine.updateItem(item.ID, func(i *InboxItem) { i.Status = StatusProcessing })
	engine.interruptTurnForItem(sub.ID, "proxy", item.ID)

	waitFor(t, 2*time.Second, func() bool {
		got := engine.store.Item(item.ID)
		return got != nil && got.Status == StatusDraft
	}, "interrupted round to settle as draft")

	// 等一段时间确认没有自动重入
	time.Sleep(100 * time.Millisecond)
	if agent.promptCount() != 1 {
		t.Fatalf("expected no rerun after user interrupt, got %d prompts", agent.promptCount())
	}
	got := engine.store.Item(item.ID)
	if !got.UserInterrupted {
		t.Error("UserInterrupted marker should persist until next round")
	}
}

func TestUserInterruptBetweenClaimAndActivationIsFailClosedUntilReprocess(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "NO_REPLY" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	engine.cfg.Runtime.MessageProcessDelay = 150 * time.Millisecond
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})

	engine.EnqueueMessage(sub, testMessage("claimed-interrupt", "请处理"))
	var item *InboxItem
	waitFor(t, 2*time.Second, func() bool {
		item = soleOpenItem(engine)
		return item != nil && engine.workerFor(sub).isRunning(item.ID)
	}, "round claim before proxy activation")
	if err := engine.InterruptItem(item.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return !engine.workerFor(sub).isRunning(item.ID) }, "interrupted claim to stop")
	got := engine.store.ItemSnapshot(item.ID)
	if agent.promptCount() != 0 || got.Status != StatusDraft || !got.UserInterrupted {
		t.Fatalf("claimed interrupt was overwritten: prompts=%d item=%#v", agent.promptCount(), got)
	}
	if _, err := os.Stat(callsPath); !os.IsNotExist(err) {
		t.Fatalf("claimed interrupt reached DWS, stat error = %v", err)
	}

	engine.cfg.Runtime.MessageProcessDelay = 0
	engine.ResetDeliveryCursors(item.ID)
	if err := engine.ProcessInbox(context.Background(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	got = engine.store.ItemSnapshot(item.ID)
	if agent.promptCount() != 1 || got.UserInterrupted || got.Status == StatusDraft {
		t.Fatalf("explicit reprocess did not restore round: prompts=%d item=%#v", agent.promptCount(), got)
	}
	if _, err := os.Stat(callsPath); !os.IsNotExist(err) {
		t.Fatalf("reprocessed NO_REPLY reached DWS, stat error = %v", err)
	}
}

// TestExecutionResultDoesNotContaminateOtherRounds 回归测试：
// execution 回调注入为新事件创建新 round，不会通过 adoptPending 偷走其他 round 的 pending 消息。
// 场景：Item A 在跑 execute --detach，Item B 的消息到达后被打断，
// A 的 execution 完成时不应该把 B 的消息偷到 A 的 prompt 里。
func TestExecutionResultDoesNotContaminateOtherRounds(t *testing.T) {
	var engine *Engine
	var mu sync.Mutex
	var prompts []string
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.BeginExternalExecute(itemID, "后台任务A")
			}
			return "已启动执行A"
		},
	}, {
		respond: func(prompt string) string {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			// 第二个 prompt 应该只包含 B 的消息，不应该包含 A 的 execution 结果
			return "处理B的消息"
		},
	}, {
		respond: func(prompt string) string {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			// 第三个 prompt 应该包含 A 的 execution 结果
			return "处理A的执行结果"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)

	// 1. Item A 的消息到达，proxy 调 execute --detach
	itemA := newRoundItem(sub, []platformapi.Message{testMessage("m-a1", "帮我查 issue #123")}, nil)
	if err := engine.store.UpsertItem(itemA); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, itemA.ID); err != nil {
		t.Fatalf("ProcessRound A: %v", err)
	}

	// 2. Item B 的消息到达（模拟新消息进入 pending）
	engine.EnqueueMessage(sub, testMessage("m-b1", "告警排查：OSS 超时"))

	// 3. 等 B 的 flush 创建新 round，并确认 B 的消息已经送进 proxy。
	waitFor(t, 2*time.Second, func() bool {
		return proxyAgent.promptCount() >= 2
	}, "item B to be delivered to proxy")

	// 4. Item A 的 execution 完成
	execA := requireActiveExecIDs(t, engine, itemA.ID, 1)[0]
	if err := engine.CompleteExternalExecute(itemA.ID, execA, "issue #123 查询结果", ""); err != nil {
		t.Fatalf("CompleteExternalExecute: %v", err)
	}

	// 5. 验证：execution 结果创建了独立的新 round，没有污染 B
	waitFor(t, 2*time.Second, func() bool {
		items := engine.store.ListInbox()
		for _, it := range items {
			if len(it.ExecResults) > 0 && it.ExecResults[0].ExecID == execA {
				return true
			}
		}
		return false
	}, "new round with execution result for A")

	// 验证：包含 exec result 的 round 不包含 B 的消息
	for _, it := range engine.store.ListInbox() {
		if len(it.ExecResults) > 0 && it.ExecResults[0].ExecID == execA {
			for _, msg := range it.AllMessages() {
				if strings.Contains(msg.Content, "告警排查") {
					t.Errorf("execution result round contaminated with B's message: %s", msg.Content)
				}
			}
			return
		}
	}
	t.Fatal("expected round with execution result")
}

// TestConcurrentExecuteCallbacksBothDelivered 回归测试：
// 同时发起两个 execute --detach，两个回调都应该被处理。
// 每个 execution result 创建独立 round，避免不同 origin 的身份串线。
func TestConcurrentExecuteCallbacksBothDelivered(t *testing.T) {
	var engine *Engine
	var mu sync.Mutex
	var prompts []string
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.BeginExternalExecute(itemID, "任务A")
				_, _ = engine.BeginExternalExecute(itemID, "任务B")
			}
			return "已启动两个后台任务"
		},
	}, {
		respond: func(prompt string) string {
			mu.Lock()
			prompts = append(prompts, prompt)
			mu.Unlock()
			return "处理两个执行结果"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)

	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "帮我做两件事")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound: %v", err)
	}

	// 两个 execution 依次完成
	execIDs := requireActiveExecIDs(t, engine, item.ID, 2)
	if err := engine.CompleteExternalExecute(item.ID, execIDs[0], "任务A结果", ""); err != nil {
		t.Fatalf("CompleteExternalExecute A: %v", err)
	}
	if err := engine.CompleteExternalExecute(item.ID, execIDs[1], "任务B结果", ""); err != nil {
		t.Fatalf("CompleteExternalExecute B: %v", err)
	}

	// 验证：同一聚合窗内的两个 result 都创建了独立 round。
	waitFor(t, 3*time.Second, func() bool {
		seen := map[string]bool{}
		for _, it := range engine.store.ListInbox() {
			if len(it.ExecResults) == 1 {
				seen[it.ExecResults[0].ExecID] = true
			}
		}
		return seen[execIDs[0]] && seen[execIDs[1]]
	}, "independent rounds for both execution results")

	// 验证：每个 result round 只携带自己的 exec_id。
	seen := map[string]bool{}
	for _, it := range engine.store.ListInbox() {
		if len(it.ExecResults) > 1 {
			t.Fatalf("result round merged independent callbacks: %#v", it.ExecResults)
		}
		if len(it.ExecResults) == 1 {
			seen[it.ExecResults[0].ExecID] = true
		}
	}
	if !seen[execIDs[0]] || !seen[execIDs[1]] {
		t.Fatalf("missing result rounds: %#v", seen)
	}
}

// ── Scenario 11: 多个 execution 完成后原始 item 不能卡在 processing ──

func TestMultiExecuteCompletionDoesNotStick(t *testing.T) {
	var engine *Engine
	callCount := int32(0)
	proxyAgent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				for i := 0; i < 3; i++ {
					_, _ = engine.BeginExternalExecute(itemID, fmt.Sprintf("任务%d", i+1))
				}
			}
			return "已启动 3 个执行任务"
		},
	}, {
		respond: func(prompt string) string {
			atomic.AddInt32(&callCount, 1)
			if strings.Contains(prompt, "执行完成") {
				itemID := extractTestItemID(prompt, engine)
				if itemID != "" {
					_, _ = engine.InternalReply(context.Background(), itemID, "执行完毕", true, nil)
				}
				return "已生成草稿"
			}
			return "无执行结果"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, proxyAgent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "跑 3 个任务")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	// 第一轮 proxy: 触发 3 个 execute, ProcessRound 返回（AsyncExec, 无结果）
	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatalf("ProcessRound returned error: %v", err)
	}

	// 快速完成 3 个 execution，模拟竞态
	execIDs := requireActiveExecIDs(t, engine, item.ID, 3)
	for i, execID := range execIDs {
		if err := engine.CompleteExternalExecute(item.ID, execID, fmt.Sprintf("结果%d", i+1), ""); err != nil {
			t.Fatalf("CompleteExternalExecute #%d returned error: %v", i+1, err)
		}
	}

	// 原始 item 必须最终离开 processing 状态，并被 execution 结果新 round 接管。
	waitFor(t, 3*time.Second, func() bool {
		got := engine.store.Item(item.ID)
		return got != nil && got.Status == StatusSuperseded
	}, "original item to be superseded after execution completions")

	got := engine.store.Item(item.ID)
	if got.Status != StatusSuperseded {
		t.Fatalf("original item status = %s, want superseded", got.Status)
	}
}
