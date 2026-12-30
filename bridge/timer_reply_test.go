package bridge

import (
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func startTimerReport(t *testing.T, f *standChatFixture) (CCRule, string) {
	t.Helper()
	rule := storeTimerForScheduler(t, f, "report", dingconfig.CCSchedule{CronExpr: "* * * * *"})
	f.engine.reloadCCs()
	return rule, fireTimer(t, f.engine, rule, time.Now().Add(-time.Minute).Truncate(time.Minute)).Outcome
}

// 通过正式入口改规则和配置，验证重载后的追问和执行回传。
func changeReportTimer(t *testing.T, e *Engine, rule CCRule, change string) {
	t.Helper()
	version := ccVersion(rule)
	switch change {
	case "unchanged":
		return
	case "prompt":
		rule.Prompt = "改为每日报销统计"
	case "time":
		rule.When.Schedule = &dingconfig.CCSchedule{OnceAt: time.Now().Add(time.Hour).Format(time.RFC3339)}
	case "paused":
		rule.State = CCStatePaused
	case "conversation", "schedule_off":
		_, _, err := e.UpdateConfig(func(c *dingconfig.Config) error {
			if change == "conversation" {
				off := false
				c.Subscriptions[0].Enabled = &off
			} else {
				c.Runtime.SetScheduleEnabled(false)
			}
			return nil
		}, func(*dingconfig.Config) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		return
	default:
		t.Fatal(change)
	}
	if _, err := e.PutTimerCC(rule, version, time.Now()); err != nil {
		t.Fatal(err)
	}
}

var reportTimerChanges = []string{"unchanged", "prompt", "time", "paused", "conversation", "schedule_off"}

func requireTimerSessionContinued(t *testing.T, agent *stubAgent) {
	t.Helper()
	// 允许沿用活跃会话或通过原 ID 恢复，不能再次从空 ID 冷启动。
	for i, id := range agent.startedSessionIDs() {
		if i > 0 && id != "stub-session" {
			t.Fatalf("定时追问丢失原会话，启动时传入的 ID 为 %q", id)
		}
	}
}

func TestTimerReportFollowup(t *testing.T) {
	for _, change := range reportTimerChanges {
		t.Run(change, func(t *testing.T) {
			f := newStandChatFixture(t, true)
			f.agent.behaviors = []stubBehavior{
				{respond: func(string) string { return "原日报" }},
				{respond: func(prompt string) string {
					if !strings.Contains(prompt, "请展开说明") {
						t.Error("未收到追问")
					}
					return "补充说明"
				}},
			}
			rule, id := startTimerReport(t, f)
			f.waitItem(t, id, StatusPendingReply)
			changeReportTimer(t, f.engine, rule, change)
			if err := f.engine.AddInstruction(t.Context(), id, "请展开说明"); err != nil {
				t.Fatal(err)
			}
			waitFor(t, roundTestTimeout, func() bool {
				it := f.store.ItemSnapshot(id)
				return it != nil && it.Status != StatusProcessing && it.Status != StatusQueued &&
					(it.Status != StatusPendingReply || it.DeliveredInstrCount > 0)
			}, "定时日报追问完成")
			drainEngine(f.engine)
			it := f.store.ItemSnapshot(id)
			if change == "prompt" {
				system, _ := f.captured.last()["system_prompt"].(string)
				if strings.Contains(system, rule.Prompt) || strings.Contains(system, "改为每日报销统计") {
					t.Fatal("定时任务要求不应写入常驻提示词")
				}
				requireTimerSessionContinued(t, f.agent)
			}
			if it.Status != StatusPendingReply || it.ReplyDraft != "补充说明" || it.TerminalPlanReminderCount != 0 ||
				f.agent.promptCount() != 2 || f.self.promptCount() != 0 || f.dwsSends(t) != 0 {
				t.Fatalf("追问结果不符: status=%s body=%q error=%q", it.Status, it.ReplyDraft, it.Error)
			}
			input, err := parseProxyTurnInput(f.agent.prompts[1])
			if err != nil {
				t.Fatal(err)
			}
			msgs := input.ConversationMessages.Messages
			if len(msgs) != 1 || msgs[0].Role != "timer_task" || msgs[0].New || msgs[0].Content != rule.Prompt {
				t.Fatal("追问应仅将该期原任务作为已交付的上下文")
			}
		})
	}
}

func TestTimerReportFollowupAfterTargetLost(t *testing.T) {
	for _, change := range []string{"deleted", "reassigned"} {
		t.Run(change, func(t *testing.T) {
			f := newStandChatFixture(t, true)
			f.agent.behaviors = answering("原日报")
			rule, id := startTimerReport(t, f)
			original := f.waitItem(t, id, StatusPendingReply)
			if change == "deleted" {
				if err := f.store.DeleteCC(rule.ID); err != nil {
					t.Fatal(err)
				}
				f.engine.reloadCCs()
			} else {
				version := ccVersion(rule)
				rule.StandID = mustTakeoverCC(t, f.store, rule.Source.Ref).StandID
				if _, err := f.engine.PutTimerCC(rule, version, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.engine.AddInstruction(t.Context(), id, "请展开说明"); err != nil {
				t.Fatal(err)
			}
			// 请求前就是 pending_reply，要等拒绝原因落库，不能只等状态。
			waitFor(t, roundTestTimeout, func() bool {
				it := f.store.ItemSnapshot(id)
				return it != nil && (it.Error != "" || it.DeliveredInstrCount > 0)
			}, "等待追问被拒绝")
			drainEngine(f.engine)
			it := f.store.ItemSnapshot(id)
			if it.Status != StatusPendingReply || it.ReplyDraft != original.ReplyDraft || it.Error == "" || it.DeliveredInstrCount != 0 ||
				f.agent.promptCount() != 1 || f.self.promptCount() != 0 || f.dwsSends(t) != 0 {
				t.Fatalf("拒绝追问后原汇报被改动或转交: status=%s body=%q error=%q", it.Status, it.ReplyDraft, it.Error)
			}
		})
	}
}

func TestTimerReportFollowupWhileNextRunActive(t *testing.T) {
	for _, change := range []string{"unchanged", "reassigned"} {
		t.Run(change, func(t *testing.T) {
			f := newStandChatFixture(t, true)
			ready, release := make(chan struct{}), make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			defer finish()
			started := sync.OnceFunc(func() { close(ready) })
			next := stubBehavior{respond: func(string) string { started(); <-release; return "新日报" }}
			f.agent.behaviors = []stubBehavior{
				{respond: func(string) string { return "原日报" }},
				next,
				{respond: func(string) string { return "补充说明" }},
			}
			f.self.behaviors = []stubBehavior{next}
			rule, id := startTimerReport(t, f)
			original := f.waitItem(t, id, StatusPendingReply)
			if change == "reassigned" {
				version := ccVersion(rule)
				rule.StandID = mustTakeoverCC(t, f.store, rule.Source.Ref).StandID
				if _, err := f.engine.PutTimerCC(rule, version, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			nextID := fireTimer(t, f.engine, rule, original.TimerDueAt.Add(time.Minute)).Outcome
			select {
			case <-ready:
			case <-time.After(roundTestTimeout):
				t.Fatal("下一次定时任务未进入代理轮次")
			}
			if err := f.engine.AddInstruction(t.Context(), id, "追问原日报"); err != nil {
				t.Fatal(err)
			}
			if len(f.store.ItemSnapshot(nextID).Instructions) != 0 {
				t.Fatal("旧日报追问串入另一轮定时任务")
			}
			finish()
			waitFor(t, roundTestTimeout, func() bool {
				it := f.store.ItemSnapshot(id)
				return it != nil && it.Status != StatusProcessing && (it.Error != "" || it.DeliveredInstrCount > 0)
			}, "等待原日报的追问处理完成")
			drainEngine(f.engine)
			prev, curr := f.store.ItemSnapshot(id), f.store.ItemSnapshot(nextID)
			if curr.Status != StatusPendingReply || curr.ReplyDraft != "新日报" || prev.Status != StatusPendingReply {
				t.Fatalf("两次定时汇报应独立: prev=%s curr=%s", prev.Status, curr.Status)
			}
			if change == "reassigned" {
				if prev.ReplyDraft != "原日报" || prev.Error == "" || f.self.promptCount() != 1 {
					t.Fatal("改派后追问不应转交")
				}
			} else if prev.ReplyDraft != "补充说明" || prev.Error != "" {
				t.Fatal("后续轮次完成后应回答原日报的追问")
			}
		})
	}
}

// 即使两次到期共用通道，追问前一期的草稿或已发消息也不能注入后一期。
func TestTimerCommittedFollowupWhileNextRunActive(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto} {
		t.Run(policy, func(t *testing.T) {
			f := newTimerApprovalFixture(t, policy)
			if _, err := f.submit(t); err != nil {
				t.Fatal(err)
			}
			next := fireTimer(t, f.engine, f.rule, f.item.TimerDueAt.Add(time.Minute)).Outcome
			sub, _ := f.engine.subscriptionForItem(f.item)
			w := f.engine.workerForItem(sub, f.item.ID)
			w.setActiveProxy(next, 1, 1, 0, 0)
			defer w.clearActiveProxy(next)
			w.mu.Lock()
			target, newRound := f.engine.routeInstructionLocked(w, f.item.ID)
			w.mu.Unlock()
			if !newRound || target != "" {
				t.Fatalf("follow-up misrouted: target=%q new=%t", target, newRound)
			}
		})
	}
}

func TestTimerReportExecution(t *testing.T) {
	for _, change := range append(reportTimerChanges, "script") {
		t.Run(change, func(t *testing.T) {
			var f *standChatFixture
			var rule CCRule
			if change == "script" {
				if _, err := exec.LookPath("sh"); err != nil {
					t.Skip("needs sh")
				}
				f, rule = scriptFixture(t, `echo '{"status":"succeeded"}'`)
			} else {
				f = newStandChatFixture(t, true)
			}
			ready, release := make(chan struct{}), make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			defer finish()
			f.agent.behaviors = []stubBehavior{
				{respond: func(string) string { close(ready); <-release; return "" }},
				{respond: func(string) string { return "进度汇报" }},
				{respond: func(string) string { return "最终日报" }},
			}
			var id string
			if change == "script" {
				scriptAction(t, f, rule, "enable")
				if err := f.engine.timerCCEntries(time.Now())[0].Run(t.Context(), time.Now()); err != nil {
					t.Fatal(err)
				}
				rule = scriptReload(t, f, rule.ID)
				id = f.store.ItemForEvent(rule.ScriptRun.EventID).ID
			} else {
				rule, id = startTimerReport(t, f)
			}
			select {
			case <-ready:
			case <-time.After(roundTestTimeout):
				t.Fatal("未进入定时轮次")
			}
			// 在真实 proxy 轮次内登记执行，用合成的进度、结果回调，不启动外部进程。
			start, err := f.engine.BeginExternalExecute(id, "核实待办")
			if err != nil {
				t.Fatal(err)
			}
			finish()
			sub, ok := f.engine.subscriptionForItem(f.store.ItemSnapshot(id))
			if !ok {
				t.Fatal("未找到定时轮次")
			}
			worker := f.engine.workerFor(sub)
			waitFor(t, roundTestTimeout, func() bool { return !worker.isRunning(id) }, "定时轮次等待执行")
			if change != "script" {
				changeReportTimer(t, f.engine, rule, change)
			}
			check := func(roundID, want string) {
				t.Helper()
				waitFor(t, roundTestTimeout, func() bool {
					it := f.store.ItemSnapshot(roundID)
					return it != nil && it.Status != StatusProcessing && it.Status != StatusQueued && !worker.isRunning(roundID)
				}, "等待执行回传")
				it := f.store.ItemSnapshot(roundID)
				if change == "script" && (it.EventID != 0 || !it.timerTaskCurrent(rule) || !rule.allowsRoundActions(it)) {
					t.Fatal("脚本 CC 的执行回传未保留原命中")
				}
				if !it.isTimer() || it.CCID != rule.ID || it.OriginItemID != id || it.Status != StatusPendingReply ||
					it.ReplyDraft != want || it.TerminalPlanReminderCount != 0 {
					t.Fatalf("执行回传不符: want=%s status=%s body=%q reminders=%d error=%q", want, it.Status, it.ReplyDraft, it.TerminalPlanReminderCount, it.Error)
				}
			}
			progress, err := f.engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
				ItemID: id, ExecID: start.ExecID, SessionID: start.SessionID, Kind: ExecutionProgressMilestone, Summary: "核实过半",
			})
			if err != nil || progress.Status != "accepted" {
				t.Fatalf("进度上报: %+v %v", progress, err)
			}
			check(progress.RoundID, "进度汇报")
			if err := f.engine.CompleteExternalExecute(id, start.ExecID, "已核实", ""); err != nil {
				t.Fatal(err)
			}
			check(executionResultRoundID(rule.Source.Ref, start.ExecID), "最终日报")
			if f.agent.promptCount() != 3 || f.self.promptCount() != 0 || f.dwsSends(t) != 0 {
				t.Fatal("预期仅由原 Stand 处理三轮，不外发")
			}
		})
	}
}
