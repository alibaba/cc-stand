package bridge

import (
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func timerPromptFixture(t *testing.T) (*Server, dingconfig.SubscriptionConfig, CCRule, *InboxItem) {
	t.Helper()
	s, store, sub, main := consoleTargetFixture(t)
	rule, err := s.engine.PutTimerCC(CCRule{
		ID: "cc_report", StandID: main.StandID, Folder: "report",
		Source:    CCSource{Kind: CCSourceTimer, Ref: sub.ID},
		When:      CCWhen{Schedule: &dingconfig.CCSchedule{CronExpr: "0 18 * * *"}},
		Prompt:    "汇总本群今天的进展",
		CreatedBy: "stand:" + main.StandID,
	}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	item := newRoundItem(sub, []platformapi.Message{{ID: "proactive-timer-7", Content: rule.Prompt}}, nil)
	due := time.Date(2026, 12, 20, 18, 0, 0, 0, time.Local)
	item.Status, item.TimerDueAt = StatusProcessing, &due
	item.CCID, item.CCStacked, item.StandID = rule.ID, true, rule.StandID
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	return s, sub, rule, item
}

func TestTimerHistoryScopeAndRevocation(t *testing.T) {
	s, sub, rule, origin := timerPromptFixture(t)
	e := s.engine
	e.store.AppendMessages(sub.ID, []platformapi.Message{{ID: "prior", Content: "今天已完成联调", CreateTimeUnixMilli: time.Now().Add(-time.Minute).UnixMilli()}})
	worker := e.workerForItem(sub, origin.ID)
	result := worker.newExecutionResultRound(sub, worker.resultRoundInput(ExecResultEvent{ItemID: origin.ID, ExecID: "child", Result: "已整理"}))
	progress := worker.newExecutionProgressRound(sub, ExecutionProgressEvent{ItemID: origin.ID, ExecID: "child", Sequence: 1, Kind: ExecutionProgressInputRequired, Summary: "缺少版本"}, origin)
	req := historyRequest{SubscriptionID: sub.ID, Format: "jsonl", LocalOnly: true}
	for _, item := range []*InboxItem{origin, result, progress} {
		item.Status, item.ActiveExecIDs = StatusProcessing, []string{"exec-" + item.ID}
		if err := e.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
		binding, cap := installContinuationTurn(t, e, item)
		lease := &ExternalExecuteStart{ItemID: item.ID, ExecID: item.ActiveExecIDs[0], SubscriptionID: sub.ID}
		e.registerExternalExecuteLease(lease)
		proxy := map[string]string{ProxySubscriptionHeader: binding, ProxyTurnCapabilityHeader: cap}
		exec := map[string]string{HistoryExecItemHeader: item.ID, HistoryExecIDHeader: lease.ExecID, HistoryExecCapabilityHeader: lease.HistoryCapability}
		for _, headers := range []map[string]string{proxy, exec} {
			page := historyCall(t, s, req, headers, 200)
			if len(page.Records) != 1 || page.Records[0].MessageID != "prior" {
				t.Fatalf("%s missing earlier group message", item.ID)
			}
			other := req
			other.SubscriptionID = "d1"
			historyCall(t, s, other, headers, 403)
			other = req
			other.Also = []string{"d1"}
			historyCall(t, s, other, headers, 403)
		}
		// 轮次仍持有效凭据，暂停后也不能再查询。
		rule.State = CCStatePaused
		mustPutCCRule(t, e.store, rule)
		historyCall(t, s, req, proxy, 403)
		historyCall(t, s, req, exec, 403)
		rule.State = CCStateActive
		mustPutCCRule(t, e.store, rule)
	}
}

func TestTimerInputAndPromptBoundaries(t *testing.T) {
	s, _, rule, item := timerPromptFixture(t)
	sub, ok := s.engine.subscriptionForItem(item)
	if !ok {
		t.Fatal("timer subscription missing")
	}
	item.Messages[0].IsSelf = true
	input, err := parseProxyTurnInput(buildIncomingUserMessage(sub, item))
	if err != nil {
		t.Fatal(err)
	}
	if input.BridgeState.TimerDueAt == nil || !input.BridgeState.TimerDueAt.Equal(*item.TimerDueAt) || len(input.ConversationMessages.Messages) != 1 {
		t.Fatal("missing planned time or timer task")
	}
	task := input.ConversationMessages.Messages[0]
	if task.Role != "timer_task" || task.IsSelf || task.MessageID != "" || task.Content != rule.Prompt {
		t.Fatal("timer task was treated as a chat message or an owner instruction")
	}
	for _, directive := range input.TurnDirectives.Directives {
		if directive.Kind == "proactive_instruction" || directive.Kind == "proactive_command" {
			t.Fatal("timer task became an owner command")
		}
	}

	spec, err := s.engine.agentRuntimeSpec(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	system, _ := spec.options["system_prompt"].(string)
	for _, want := range []string{" history <subscription_id>", "定时 CC", "直接输出正文向本人汇报", "也不要调用 reply、act 或写入类插件"} {
		if !strings.Contains(system, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, forbidden := range []string{" continuation wake ", " continuation send ", "先用 history 查到真实 message_id", "你只能看到交给本轮的输入", "用 ignore 收尾"} {
		if strings.Contains(system, forbidden) {
			t.Errorf("unexpected %q", forbidden)
		}
	}
	prompt := executionTaskPrompt(sub, item, "核查完成项", nil)
	if !strings.Contains(prompt, " history ") || !strings.Contains(prompt, "只能查询所属对话") {
		t.Fatal("execution missing scoped history hint")
	}
	if strings.Contains(executionProgressDirective(item, ExecutionProgressInputRequired), "用一次 act") || !strings.Contains(executionResultDirective(sub, item, false), "向本人汇报") {
		t.Fatal("execution feedback suggested external action")
	}
}
