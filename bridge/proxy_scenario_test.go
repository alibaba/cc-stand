package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
	"gopkg.in/yaml.v3"
)

type proxyScenarioFixture struct {
	Scenarios []proxyScenario `yaml:"scenarios"`
}

func TestProxyRoundsShareOneActiveTurnPerSubscription(t *testing.T) {
	release := make(chan struct{})
	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { <-release; return "NO_REPLY" }},
		{respond: func(string) string { return "NO_REPLY" }},
	}}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "conversation-test"}
	engine.cfg.Subscriptions[0] = sub

	first := newRoundItem(sub, []platformapi.Message{{ID: "m-a", Sender: "A", SenderOpenID: "open-a", Content: "第一轮"}}, nil)
	second := newRoundItem(sub, []platformapi.Message{{ID: "m-b", Sender: "B", SenderOpenID: "open-b", Content: "第二轮"}}, nil)
	// Back-to-back synthetic rounds can share a clock tick; make identity
	// explicit here so this test only exercises admission.
	second.ID = first.ID + "-second"
	if err := engine.store.UpsertItem(first); err != nil {
		t.Fatal(err)
	}
	if err := engine.store.UpsertItem(second); err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan error, 1)
	go func() { firstDone <- engine.ProcessRound(context.Background(), sub, first.ID) }()
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "first proxy turn")
	if err := engine.ProcessRound(context.Background(), sub, second.ID); err != nil {
		t.Fatal(err)
	}

	w := engine.workerFor(sub)
	w.mu.Lock()
	if len(w.running) != 1 || !w.running[first.ID] || len(w.waiting) != 1 || w.waiting[0] != second.ID || w.activeProxy != first.ID {
		state := struct {
			Running map[string]bool
			Waiting []string
			Active  string
		}{w.running, append([]string(nil), w.waiting...), w.activeProxy}
		w.mu.Unlock()
		t.Fatalf("worker admitted competing proxy round: %#v", state)
	}
	w.mu.Unlock()
	if got := agent.promptCount(); got != 1 {
		t.Fatalf("prompt count while first turn is active = %d, want 1", got)
	}

	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 2 }, "queued proxy turn")

	agent.mu.Lock()
	prompts := append([]string(nil), agent.prompts...)
	agent.mu.Unlock()
	if !strings.Contains(prompts[0], "第一轮") || !strings.Contains(prompts[1], "第二轮") {
		t.Fatalf("proxy turns ran out of order: %#v", prompts)
	}
}

func TestExecutionResultRoundPreservesFullEpisodeIdentityWithoutRedeliveringMessages(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "NO_REPLY" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "conversation-test"}
	engine.cfg.Subscriptions[0] = sub
	origin := newRoundItem(sub, []platformapi.Message{
		{ID: "m-a", Sender: "A", SenderOpenID: "open-a", Content: "A 的问题"},
		{ID: "m-b", Sender: "B", SenderOpenID: "open-b", Content: "B 的独立执行请求"},
	}, nil)
	origin.TriggeredMessageIDs = []string{"m-a"}
	if err := engine.store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}

	w := engine.workerFor(sub)
	w.mu.Lock()
	w.running["block-launch"] = true
	w.mu.Unlock()
	resultInput := w.resultRoundInput(ExecResultEvent{ExecID: "exec-b", ItemID: origin.ID, Result: "B 的结果"})
	w.dispatchRound(sub, nil, nil, nil, nil, &resultInput, false)

	var result *InboxItem
	for _, candidate := range engine.store.ListInbox() {
		if candidate.ID != origin.ID && len(candidate.ExecResults) == 1 && candidate.ExecResults[0].ExecID == "exec-b" {
			result = candidate
			break
		}
	}
	if result == nil {
		t.Fatal("execution result round was not created")
	}
	if got := result.AllMessages(); len(got) != 2 || got[0].ID != "m-a" || got[1].ID != "m-b" {
		t.Fatalf("result round messages = %#v, want full A/B identity", got)
	}
	if result.DeliveredMsgCount != 2 {
		t.Fatalf("result round delivered message count = %d, want 2", result.DeliveredMsgCount)
	}
	prompt := buildIncomingUserMessage(sub, result)
	turnInput := mustParseProxyTurnInputForTest(t, prompt)
	messages := turnInput.ConversationMessages.Messages
	if len(messages) != 2 || messages[0].MessageID != "m-a" || messages[1].MessageID != "m-b" {
		t.Fatalf("result prompt lost A/B identity: %#v", messages)
	}
	if messages[0].New || messages[1].New {
		t.Fatalf("result prompt redelivered historical A/B as new messages: %#v", messages)
	}
}

func TestExecutionResultsFromTwoOriginsCreateIndependentIdentityRounds(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { return "NO_REPLY" }},
		{respond: func(string) string { return "NO_REPLY" }},
	}}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "conversation-test"}
	engine.cfg.Subscriptions[0] = sub
	originA := newRoundItem(sub, []platformapi.Message{{
		ID: "m-a", Sender: "A", SenderOpenID: "open-a", Content: "查 A 的库存",
	}}, nil)
	originB := newRoundItem(sub, []platformapi.Message{{
		ID: "m-b", Sender: "B", SenderOpenID: "open-b", Content: "查 B 的 CI",
	}}, nil)
	originB.ID = originA.ID + "-b"
	if err := engine.store.UpsertItem(originA); err != nil {
		t.Fatal(err)
	}
	if err := engine.store.UpsertItem(originB); err != nil {
		t.Fatal(err)
	}

	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingExecResults = []ExecResultEvent{
		{ExecID: "exec-a", ItemID: originA.ID, Result: "A 库存 3"},
		{ExecID: "exec-b", ItemID: originB.ID, Result: "B 的 CI 通过"},
	}
	w.mu.Unlock()
	w.flush()

	byExecID := map[string]*InboxItem{}
	for _, item := range engine.store.ListInbox() {
		if len(item.ExecResults) == 1 {
			byExecID[item.ExecResults[0].ExecID] = item
		}
	}
	for execID, wantMessageID := range map[string]string{"exec-a": "m-a", "exec-b": "m-b"} {
		result := byExecID[execID]
		if result == nil {
			t.Fatalf("missing independent result round for %s: %#v", execID, engine.store.ListInbox())
		}
		messages := result.AllMessages()
		if len(messages) != 1 || messages[0].ID != wantMessageID {
			t.Fatalf("result %s inherited wrong origin identity: %#v", execID, messages)
		}
	}
}

func TestFlushSeparatesConversationInputFromExecutionResult(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "NO_REPLY" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "conversation-test"}
	engine.cfg.Subscriptions[0] = sub
	origin := newRoundItem(sub, []platformapi.Message{{
		ID: "m-origin", Sender: "A", SenderOpenID: "open-a", Content: "后台检查 CI",
	}}, nil)
	if err := engine.store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}

	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingMsgs = []platformapi.Message{{
		ID: "m-new", Sender: "B", SenderOpenID: "open-b", Content: "另一个群聊问题",
	}}
	w.pendingTriggerIDs = []string{"m-new"}
	w.hasTrigger = true
	w.pendingExecResults = []ExecResultEvent{{
		ExecID: "exec-origin", ItemID: origin.ID, Result: "CI 已通过",
	}}
	w.mu.Unlock()
	w.flush()

	var messageRound, resultRound *InboxItem
	for _, item := range engine.store.ListInbox() {
		if item.ID == origin.ID {
			continue
		}
		if len(item.ExecResults) > 0 {
			resultRound = item
		} else if messages := item.AllMessages(); len(messages) == 1 && messages[0].ID == "m-new" {
			messageRound = item
		}
	}
	if messageRound == nil || resultRound == nil {
		t.Fatalf("flush did not create separate message/result rounds: %#v", engine.store.ListInbox())
	}
	if len(messageRound.ExecResults) != 0 || len(resultRound.ExecResults) != 1 {
		t.Fatalf("message/result causality was mixed: message=%#v result=%#v", messageRound, resultRound)
	}
}

func TestExecutionResultFlushDoesNotWakeUntriggeredBackgroundMessage(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "NO_REPLY" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	origin := newRoundItem(sub, []platformapi.Message{{ID: "m-origin", Content: "原任务"}}, nil)
	if err := engine.store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}

	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingMsgs = []platformapi.Message{{ID: "m-background", Content: "未命中触发词"}}
	w.pendingExecResults = []ExecResultEvent{{ExecID: "exec-origin", ItemID: origin.ID, Result: "完成"}}
	w.mu.Unlock()
	w.flush()

	w.mu.Lock()
	background := append([]platformapi.Message(nil), w.pendingMsgs...)
	w.mu.Unlock()
	if len(background) != 1 || background[0].ID != "m-background" {
		t.Fatalf("execution result consumed untriggered background input: %#v", background)
	}
	for _, item := range engine.store.ListInbox() {
		if item.ID != origin.ID && len(item.ExecResults) > 0 && len(item.AllMessages()) > 1 {
			t.Fatalf("execution result round included background input: %#v", item)
		}
	}
}

type proxyScenario struct {
	Name       string                `yaml:"name"`
	SourceType string                `yaml:"source_type"`
	SendPolicy string                `yaml:"send_policy"`
	Events     []proxyScenarioEvent  `yaml:"events"`
	Expect     proxyScenarioExpected `yaml:"expect"`
}

type proxyScenarioEvent struct {
	Phase        string `yaml:"phase"`
	MessageID    string `yaml:"message_id"`
	Sender       string `yaml:"sender"`
	SenderOpenID string `yaml:"sender_open_id"`
	Content      string `yaml:"content"`
	IsSelf       bool   `yaml:"is_self"`
}

type proxyScenarioExpected struct {
	MessageCount          int                       `yaml:"message_count"`
	FinalRevision         int64                     `yaml:"final_revision"`
	Status                InboxStatus               `yaml:"status"`
	HistoryCount          int                       `yaml:"history_count"`
	PromptCount           int                       `yaml:"prompt_count"`
	SteerCount            int                       `yaml:"steer_count"`
	InitialPromptContains []string                  `yaml:"initial_prompt_contains"`
	SteerPromptContains   []string                  `yaml:"steer_prompt_contains"`
	SteerPromptExcludes   []string                  `yaml:"steer_prompt_excludes"`
	Command               string                    `yaml:"command"`
	Decision              string                    `yaml:"decision"`
	DWSActions            map[string]int            `yaml:"dws_actions"`
	Plan                  proxyScenarioPlanExpected `yaml:"plan"`
}

type proxyScenarioPlanExpected struct {
	Actions []proxyScenarioActionExpected `yaml:"actions"`
}

type proxyScenarioActionExpected struct {
	Type                    ActionType `yaml:"type"`
	AnchorMessageID         string     `yaml:"anchor_message_id"`
	Quote                   bool       `yaml:"quote"`
	MentionSenderMessageIDs []string   `yaml:"mention_sender_message_ids"`
	ContentContains         []string   `yaml:"content_contains"`
	ContentExcludes         []string   `yaml:"content_excludes"`
}

func loadProxyScenarios(t *testing.T) []proxyScenario {
	t.Helper()
	path := filepath.Join("testdata", "proxy_scenarios", "episode_context.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture proxyScenarioFixture
	if err := yaml.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Scenarios) == 0 {
		t.Fatal("proxy scenario fixture is empty")
	}
	return fixture.Scenarios
}

func TestProxyEpisodeScenarios(t *testing.T) {
	for _, scenario := range loadProxyScenarios(t) {
		scenario := scenario
		t.Run(scenario.Name, func(t *testing.T) {
			runProxyEpisodeScenario(t, scenario)
		})
	}
}

func TestNonTriggerMessageWaitsForNextTriggerBeforeSteeringProxy(t *testing.T) {
	agent := &stubAgent{
		steerable: true,
		behaviors: []stubBehavior{
			{hang: true},
			{respond: func(string) string { return "NO_REPLY" }},
		},
	}
	engine, sub := newRoundTestEngine(t, agent)
	engine.SetBatchWindow(20 * time.Millisecond)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "conversation-test"}
	sub.TriggerScope = "all"
	sub.TriggerKeywords = []string{"@agent"}
	engine.cfg.Subscriptions[0] = sub

	engine.EnqueueMessage(sub, platformapi.Message{
		ID: "m-a", OpenMessageID: "m-a", ConversationID: sub.Source.Target,
		Sender: "A", SenderOpenID: "open-a", Content: "@agent 查一下库存",
	})
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "initial proxy turn")
	item := soleOpenItem(engine)
	if item == nil {
		t.Fatal("initial trigger did not create a round")
	}

	engine.EnqueueMessage(sub, platformapi.Message{
		ID: "m-b", OpenMessageID: "m-b", ConversationID: sub.Source.Target,
		Sender: "B", SenderOpenID: "open-b", Content: "顺便看看 CI",
	})
	time.Sleep(5 * engine.batchWindow)
	if got := agent.steerCount(); got != 0 {
		t.Fatalf("non-trigger message steered proxy %d times, want 0", got)
	}
	if got := len(engine.store.ItemSnapshot(item.ID).AllMessages()); got != 1 {
		t.Fatalf("active round messages = %d, want 1 before next trigger", got)
	}

	engine.EnqueueMessage(sub, platformapi.Message{
		ID: "m-c", OpenMessageID: "m-c", ConversationID: sub.Source.Target,
		Sender: "C", SenderOpenID: "open-c", Content: "@agent 继续处理",
	})
	waitFor(t, 2*time.Second, func() bool {
		current := engine.store.ItemSnapshot(item.ID)
		return agent.steerCount() == 1 && current != nil && len(current.AllMessages()) == 3
	}, "triggered steer with retained context")
	steers := agent.steerPrompts()
	if len(steers) != 1 || !strings.Contains(steers[0], "顺便看看 CI") || !strings.Contains(steers[0], "@agent 继续处理") {
		t.Fatalf("steer prompt did not retain pending context: %#v", steers)
	}
}

func runProxyEpisodeScenario(t *testing.T, scenario proxyScenario) {
	t.Helper()
	active := false
	for _, event := range scenario.Events {
		switch event.Phase {
		case "before_start":
		case "after_start":
			active = true
		default:
			t.Fatalf("scenario %q has unknown phase %q", scenario.Name, event.Phase)
		}
		if strings.TrimSpace(event.MessageID) == "" || strings.TrimSpace(event.SenderOpenID) == "" {
			t.Fatalf("scenario %q message identity is incomplete", scenario.Name)
		}
	}

	behaviors := []stubBehavior{{respond: func(string) string { return "NO_REPLY" }}}
	if active {
		behaviors = []stubBehavior{{hang: true}, {respond: func(string) string { return "NO_REPLY" }}}
	}
	agent := &stubAgent{steerable: active, behaviors: behaviors}
	engine, sub := newRoundTestEngine(t, agent)
	// Multiple before_start inputs describe one batch. Do not let the real
	// timer fire between two SQLite commits on a slow or race-enabled runner.
	batchBeforeStart := !active && len(scenario.Events) > 1
	if batchBeforeStart {
		engine.SetBatchWindow(time.Hour)
	}
	sub.Source = dingconfig.SourceConfig{Type: proxyScenarioSourceType(scenario), Target: "conversation-test"}
	sub.SendPolicy = proxyScenarioSendPolicy(scenario)
	sub.TriggerScope = "all"
	if sub.Source.Type == "group" {
		sub.TriggerKeywords = []string{"@agent"}
	} else {
		skipOwnerReply := false
		sub.SkipIfOwnerReplied = &skipOwnerReply
	}
	engine.cfg.Subscriptions[0] = sub
	for _, event := range scenario.Events {
		if event.IsSelf {
			engine.SetSelfInfo(&platformapi.SelfInfo{OpenID: event.SenderOpenID, Nick: event.Sender})
			break
		}
	}
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath), "discover_profiles": false,
	})

	for _, event := range scenario.Events {
		if event.Phase == "after_start" {
			waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "initial proxy turn")
		}
		engine.EnqueueMessage(sub, platformapi.Message{
			ID:             event.MessageID,
			OpenMessageID:  event.MessageID,
			ConversationID: sub.Source.Target,
			Sender:         event.Sender,
			SenderOpenID:   event.SenderOpenID,
			Content:        event.Content,
		})
	}
	if batchBeforeStart {
		flushProfileIngress(t, engine, sub)
	}

	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && len(item.AllMessages()) == scenario.Expect.MessageCount &&
			agent.promptCount() == scenario.Expect.PromptCount && agent.steerCount() == scenario.Expect.SteerCount
	}, "scenario expectations")

	item := soleOpenItem(engine)
	if item == nil {
		t.Fatal("scenario did not create a round")
	}
	if got := len(item.AllMessages()); got != scenario.Expect.MessageCount {
		t.Fatalf("message count = %d, want %d", got, scenario.Expect.MessageCount)
	}
	if got := item.CurrentRevision(); got != scenario.Expect.FinalRevision {
		t.Fatalf("revision = %d, want %d", got, scenario.Expect.FinalRevision)
	}
	if got := agent.promptCount(); got != scenario.Expect.PromptCount {
		t.Fatalf("prompt count = %d, want %d", got, scenario.Expect.PromptCount)
	}
	if got := agent.steerCount(); got != scenario.Expect.SteerCount {
		t.Fatalf("steer count = %d, want %d", got, scenario.Expect.SteerCount)
	}
	commit := turnCommitForScenario(item, scenario)
	result, err := engine.CommitTurn(context.Background(), item.ID, commit, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != proxyScenarioCommitStatus(scenario) {
		t.Fatalf("TurnCommit result = %#v, want status %q", result, proxyScenarioCommitStatus(scenario))
	}
	committed := engine.store.ItemSnapshot(item.ID)
	assertScenarioActionPlan(t, scenario, committed)
	if committed.Status != scenario.Expect.Status || len(committed.ActionPlanHistory) != scenario.Expect.HistoryCount {
		t.Fatalf("committed status/history = %s/%d, want %s/%d", committed.Status, len(committed.ActionPlanHistory), scenario.Expect.Status, scenario.Expect.HistoryCount)
	}
	assertReplayDWSCounts(t, replayDWSCommandCounts(t, callsPath), scenario.Expect.DWSActions)

	agent.mu.Lock()
	initialPrompts := append([]string(nil), agent.prompts...)
	agent.mu.Unlock()
	if len(initialPrompts) == 0 {
		t.Fatal("missing initial prompt")
	}
	assertPromptTerms(t, "initial prompt", initialPrompts[0], scenario.Expect.InitialPromptContains, nil)
	if scenario.Expect.SteerCount > 0 {
		steers := agent.steerPrompts()
		if len(steers) == 0 {
			t.Fatal("missing steer prompt")
		}
		assertPromptTerms(t, "steer prompt", steers[0], scenario.Expect.SteerPromptContains, nil)
		turnInput := mustParseProxyTurnInputForTest(t, steers[0])
		var newContents []string
		for _, message := range turnInput.ConversationMessages.Messages {
			if message.New {
				newContents = append(newContents, message.Content)
			}
		}
		assertPromptTerms(t, "steer delta", strings.Join(newContents, "\n"), nil, scenario.Expect.SteerPromptExcludes)
	}
}

func turnCommitForScenario(item *InboxItem, scenario proxyScenario) TurnCommit {
	commit := TurnCommit{Revision: item.CurrentRevision(), Outcome: TurnOutcomeComplete}
	if scenario.Expect.Decision == string(TurnOutcomeIgnore) {
		commit.Outcome = TurnOutcomeIgnore
		commit.Reason = "synthetic scenario expects ignore"
		return commit
	}
	for index, expected := range scenario.Expect.Plan.Actions {
		commit.Actions = append(commit.Actions, ActionRequest{
			Ref:                     fmt.Sprintf("scenario-action-%d", index+1),
			Type:                    ActionTypeReply,
			AnchorMessageID:         expected.AnchorMessageID,
			Quote:                   expected.Quote,
			MentionSenderMessageIDs: append([]string(nil), expected.MentionSenderMessageIDs...),
			Content:                 strings.Join(expected.ContentContains, " "),
		})
	}
	return commit
}

func assertScenarioActionPlan(t *testing.T, scenario proxyScenario, item *InboxItem) {
	t.Helper()
	if scenario.Expect.Decision == string(TurnOutcomeIgnore) {
		if item.ActionPlan != nil {
			t.Fatalf("ignore scenario committed an action plan: %#v", item.ActionPlan)
		}
		if item.Decision == nil || item.Decision.Action != "ignore" {
			t.Fatalf("ignore scenario decision = %#v, want ignore", item.Decision)
		}
		return
	}
	expected := scenario.Expect.Plan
	plan := item.ActionPlan
	if plan == nil {
		t.Fatal("missing action plan")
	}
	if len(plan.Actions) != len(expected.Actions) {
		t.Fatalf("actions = %d, want %d; plan=%#v", len(plan.Actions), len(expected.Actions), plan)
	}
	for index, want := range expected.Actions {
		action := plan.Actions[index]
		wantType := want.Type
		if wantType == "" {
			wantType = ActionTypeReply
		}
		if action.Type != wantType {
			t.Fatalf("action[%d] type = %q, want %q; plan=%#v", index, action.Type, wantType, plan)
		}
		if action.AnchorMessageID != want.AnchorMessageID {
			t.Fatalf("action[%d] anchor = %q, want %q; plan=%#v", index, action.AnchorMessageID, want.AnchorMessageID, plan)
		}
		if action.Quote != want.Quote {
			t.Fatalf("action[%d] quote = %v, want %v; plan=%#v", index, action.Quote, want.Quote, plan)
		}
		if !sameStringSet(action.MentionSenderMessageIDs, want.MentionSenderMessageIDs) {
			t.Fatalf("action[%d] mentions = %#v, want %#v", index, action.MentionSenderMessageIDs, want.MentionSenderMessageIDs)
		}
		assertPromptTerms(t, "action content", action.Content, want.ContentContains, want.ContentExcludes)
	}
}

func proxyScenarioSendPolicy(scenario proxyScenario) string {
	if strings.TrimSpace(scenario.SendPolicy) == "" {
		return dingconfig.SendPolicyApproval
	}
	return scenario.SendPolicy
}

func proxyScenarioSourceType(scenario proxyScenario) string {
	if strings.TrimSpace(scenario.SourceType) == "" {
		return "group"
	}
	return scenario.SourceType
}

func proxyScenarioCommitStatus(scenario proxyScenario) string {
	switch scenario.Expect.Status {
	case StatusDraft:
		return "draft_created"
	case StatusSent:
		return "sent"
	case StatusIgnored:
		return "ignored"
	default:
		return ""
	}
}

func sameStringSet(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	copyLeft := append([]string(nil), left...)
	copyRight := append([]string(nil), right...)
	slices.Sort(copyLeft)
	slices.Sort(copyRight)
	return slices.Equal(copyLeft, copyRight)
}

func assertPromptTerms(t *testing.T, label, prompt string, includes, excludes []string) {
	t.Helper()
	for _, term := range includes {
		if !strings.Contains(prompt, term) {
			t.Fatalf("%s missing %q:\n%s", label, term, prompt)
		}
	}
	for _, term := range excludes {
		if strings.Contains(prompt, term) {
			t.Fatalf("%s unexpectedly contains %q:\n%s", label, term, prompt)
		}
	}
}
