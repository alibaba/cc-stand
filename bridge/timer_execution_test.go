package bridge

import (
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestTimerExecutionAfterIgnore(t *testing.T) {
	f := newTimerApprovalFixture(t, dingconfig.SendPolicyApproval)
	id := f.item.ID
	first, err := f.engine.BeginExternalExecute(id, "核实发布状态")
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.engine.BeginExternalExecute(id, "核实测试状态")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.engine.Ignore(id); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.CompleteExternalExecute(id, first.ExecID, "已发布", ""); err != nil {
		t.Fatal(err)
	}
	if ids := requireActiveExecIDs(t, f.engine, id, 1); ids[0] != second.ExecID {
		t.Fatal("提前释放了另一项执行")
	}
	if next := fireTimer(t, f.engine, f.rule, f.item.TimerDueAt.Add(time.Minute)); next.Outcome != "skipped:busy" {
		t.Fatal("仍有执行在途时不得重入")
	}
	if err := f.engine.CompleteExternalExecute(id, second.ExecID, "已测试", ""); err != nil {
		t.Fatal(err)
	}
	item := f.store.ItemSnapshot(id)
	if item.Status != StatusIgnored || item.AsyncExec || len(item.ActiveExecIDs) != 0 || len(f.store.ListInbox()) != 1 {
		t.Fatal("被忽略的轮次应仅清理执行标记，不再生成结果轮次")
	}
	if next := fireTimer(t, f.engine, f.rule, f.item.TimerDueAt.Add(2*time.Minute)); !f.store.ItemSnapshot(next.Outcome).matchesTimer(f.rule) {
		t.Fatalf("后续任务被阻塞: %s", next.Outcome)
	}
}

func TestTimerInternalExecutionAfterIgnore(t *testing.T) {
	f := newTimerApprovalFixture(t, dingconfig.SendPolicyApproval)
	f.self.behaviors = []stubBehavior{{respond: func(string) string {
		if err := f.engine.Ignore(f.item.ID); err != nil {
			t.Error(err)
		}
		return "已完成"
	}}}
	if _, err := f.engine.InternalExecute(t.Context(), f.item.ID, "核实发布状态"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, roundTestTimeout, func() bool {
		item := f.store.ItemSnapshot(f.item.ID)
		return item.Status == StatusIgnored && !item.AsyncExec
	}, "忽略后清理兼容执行标记")
	if next := fireTimer(t, f.engine, f.rule, f.item.TimerDueAt.Add(time.Minute)); !f.store.ItemSnapshot(next.Outcome).matchesTimer(f.rule) {
		t.Fatalf("后续任务被阻塞: %s", next.Outcome)
	}
}

func TestTimerDraftExecutionRestart(t *testing.T) {
	f := newTimerApprovalFixture(t, dingconfig.SendPolicyApproval)
	start, err := f.engine.BeginExternalExecute(f.item.ID, "核实发布状态")
	if err != nil {
		t.Fatal(err)
	}
	planID := f.requireDraft(t)
	requireActiveExecIDs(t, f.engine, f.item.ID, 1)
	f.restart(t, true)
	f.engine.skipProactiveProcessingForTest = true
	if f.requirePendingDraft(t) != planID || f.store.ItemSnapshot(f.item.ID).AsyncExec || !f.engine.ExternalExecuteFinished(f.item.ID, start.ExecID) {
		t.Fatal("重启应保留审批草稿并结束旧进程中的执行")
	}
	if next := fireTimer(t, f.engine, f.rule, f.item.TimerDueAt.Add(time.Minute)); !f.store.ItemSnapshot(next.Outcome).matchesTimer(f.rule) {
		t.Fatalf("审批草稿阻塞下一期: %s", next.Outcome)
	}
}

func TestTimerFollowupExecutionRestart(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("旧日报")
	rule, id := startTimerReport(t, f)
	f.waitItem(t, id, StatusPendingReply)
	started := make(chan *ExternalExecuteStart, 1)
	f.agent.behaviors = []stubBehavior{
		{respond: func(string) string {
			start, err := f.engine.BeginExternalExecute(id, "核实发布状态")
			if err != nil {
				t.Error(err)
			}
			started <- start
			return ""
		}},
		{respond: func(string) string { return "执行中断" }},
	}
	if err := f.engine.AddInstruction(t.Context(), id, "继续核实"); err != nil {
		t.Fatal(err)
	}
	var start *ExternalExecuteStart
	select {
	case start = <-started:
		if start == nil {
			t.Fatal("追问未发起执行")
		}
	case <-time.After(roundTestTimeout):
		t.Fatal("追问超时")
	}
	drainEngine(f.engine)
	if item := f.store.ItemSnapshot(id); item.Status != StatusProcessing || !item.AsyncExec || item.ReplyDraft != "旧日报" {
		t.Fatalf("追问等待执行时，旧汇报不应转为草稿: %s", item.Status)
	}
	f.restart(t, true)
	item := f.store.ItemSnapshot(id)
	if item.Status != StatusFailed || item.AsyncExec || len(item.ActiveExecIDs) != 0 || item.ReplyDraft != "旧日报" {
		t.Fatalf("重启后应记录执行中断并保留旧私报: %s", item.Status)
	}
	f.engine.activateRecoveredExecutionResultRounds()
	f.waitItem(t, executionResultRoundID(rule.Source.Ref, start.ExecID), StatusPendingReply)
	f.engine.skipProactiveProcessingForTest = true
	if next := fireTimer(t, f.engine, rule, item.TimerDueAt.Add(time.Minute)); !f.store.ItemSnapshot(next.Outcome).matchesTimer(rule) || f.dwsSends(t) != 0 {
		t.Fatalf("执行中断汇报后应允许下一期开轮: %s", next.Outcome)
	}
}
