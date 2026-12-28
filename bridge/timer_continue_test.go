package bridge

import (
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func (f *timerApprovalFixture) sendTimerProgress(t *testing.T) {
	t.Helper()
	status, err := f.engine.InternalTurnReply(t.Context(), f.item.ID, "正在统计", false, false, nil, false, "", true)
	if err != nil || status != "sent" {
		t.Errorf("发进度失败: %s %v", status, err)
	}
	if item := f.store.ItemSnapshot(f.item.ID); !continuedTurnWaiting(item) {
		t.Error("进度不能在 Agent 仍运行时关闭本轮")
	}
}

func (f *timerApprovalFixture) requireProgressClosed(t *testing.T) {
	t.Helper()
	item := f.store.ItemSnapshot(f.item.ID)
	if item.Status != StatusSent || item.SentAt == nil || f.dwsSends(t) != 1 {
		t.Fatalf("进度收尾状态=%s, 发送次数=%d", item.Status, f.dwsSends(t))
	}
	next := fireTimer(t, f.engine, f.rule, f.item.TimerDueAt.Add(time.Minute))
	if got := f.store.ItemSnapshot(next.Outcome); got == nil || got.ID == item.ID || !got.matchesTimer(f.rule) {
		t.Fatalf("下次到期未开轮: %s", next.Outcome)
	}
}

func TestTimerCCProgressAgentExit(t *testing.T) {
	f := newTimerApprovalFixture(t, dingconfig.SendPolicyAuto)
	f.agent.behaviors = []stubBehavior{{respond: func(string) string {
		f.sendTimerProgress(t)
		return ""
	}}}
	sub, ok := f.engine.subscriptionForItem(f.item)
	if !ok {
		t.Fatal("缺少定时 CC")
	}
	if err := f.engine.ProcessRound(t.Context(), sub, f.item.ID); err != nil {
		t.Fatal(err)
	}
	f.requireProgressClosed(t)
	if f.agent.promptCount() != 1 {
		t.Fatal("定时进度退出后不应再调用 Agent")
	}
	spec, err := f.engine.agentRuntimeSpec(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	system, _ := spec.options["system_prompt"].(string)
	if strings.Contains(system, "发完进度后退出等待") || !strings.Contains(system, "不要等待对方触发下一步") {
		t.Fatal("定时轮次不能指示 Agent 等待下一条消息")
	}
}

func TestTimerCCProgressConsumesLateResult(t *testing.T) {
	f := newTimerApprovalFixture(t, dingconfig.SendPolicyAuto)
	f.agent.behaviors = []stubBehavior{
		{respond: func(string) string {
			f.sendTimerProgress(t)
			f.engine.updateItem(f.item.ID, func(i *InboxItem) { i.ExecutionResult = "统计完成" })
			return ""
		}},
		{respond: func(prompt string) string {
			if !strings.Contains(prompt, "统计完成") {
				t.Error("未投递执行结果")
			}
			return ""
		}},
	}
	sub, _ := f.engine.subscriptionForItem(f.item)
	if err := f.engine.ProcessRound(t.Context(), sub, f.item.ID); err != nil {
		t.Fatal(err)
	}
	if f.agent.promptCount() != 2 || !f.store.ItemSnapshot(f.item.ID).DeliveredExecutionResult {
		t.Fatal("应在收尾前交付新到的执行结果")
	}
	f.requireProgressClosed(t)
}

func TestTimerCCProgressWaitsForExecution(t *testing.T) {
	f := newTimerApprovalFixture(t, dingconfig.SendPolicyAlways)
	f.agent.behaviors = []stubBehavior{{respond: func(string) string {
		f.sendTimerProgress(t)
		f.engine.updateItem(f.item.ID, func(i *InboxItem) {
			i.AsyncExec = true
			i.ActiveExecIDs = []string{"exec-1"}
		})
		return ""
	}}}
	sub, _ := f.engine.subscriptionForItem(f.item)
	if err := f.engine.ProcessRound(t.Context(), sub, f.item.ID); err != nil {
		t.Fatal(err)
	}
	if !continuedTurnWaiting(f.store.ItemSnapshot(f.item.ID)) {
		t.Fatal("执行还在进行时不能提前收尾")
	}
	if next := fireTimer(t, f.engine, f.rule, f.item.TimerDueAt.Add(time.Minute)); next.Outcome != "skipped:busy" {
		t.Fatalf("执行仍在进行，下次到期应跳过: %s", next.Outcome)
	}
}

func TestTimerCCProgressRecovery(t *testing.T) {
	// 进度已经发出，Agent 尚未退出，原输入的游标还未推进就重启。
	f := newTimerApprovalFixture(t, dingconfig.SendPolicyAlways)
	f.sendTimerProgress(t)
	f.restart(t, true)
	f.engine.skipProactiveProcessingForTest = true
	f.engine.RecoverStaleRounds(t.Context())
	f.requireProgressClosed(t)
}
