package bridge

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 由真实定时轮次中的替身 Agent 提交群回复。保留原草稿，在新轮次提交修订或补充。
func TestTimerCCGroupDeliveryAndFollowup(t *testing.T) {
	for _, name := range []string{"approval", "auto", "always", "script/approval", "script/auto", "script/always"} {
		t.Run(name, func(t *testing.T) {
			policy, script := strings.CutPrefix(name, "script/")
			f := newStandChatFixture(t, false)
			group := ccTestSubscription("g1", "测试群", "group")
			group.SetAllowExtendedSend(true)
			if _, _, err := f.engine.UpdateConfig(func(cfg *dingconfig.Config) error {
				cfg.Subscriptions = []dingconfig.SubscriptionConfig{group}
				cfg.ApplyDefaults()
				return nil
			}, func(*dingconfig.Config) error { return nil }); err != nil {
				t.Fatal(err)
			}
			rule := timerAPIRule(f.stand.ID)
			rule.Prompt = "把日报发送到本群"
			rule.When.Schedule.CronExpr = "* * * * *"
			rule.Boundary = &CCBoundary{SendPolicy: policy}
			if script {
				if _, err := exec.LookPath("sh"); err != nil {
					t.Skip("needs sh")
				}
				rule.Source.Kind, rule.State = CCSourceScript, CCStatePaused
				rule.When = CCWhen{Schedule: &dingconfig.CCSchedule{IntervalSeconds: 60},
					Script: &dingconfig.CCScript{Language: "sh", Code: `echo '{"status":"succeeded"}'`}}
				rule.Boundary.AllowedActions = []string{"reply"}
			}
			stored, err := f.engine.PutTimerCC(rule, "", time.Now())
			if err != nil {
				t.Fatal(err)
			}

			want, instruction, next := StatusSent, "再补一条到群里", "补充说明"
			if policy == dingconfig.SendPolicyApproval {
				want, instruction, next = StatusDraft, "改短一点，再给我审批", "已完成"
			}
			type result struct {
				id  string
				err error
			}
			replies := make(chan result, 2)
			reply := func(text string) stubBehavior {
				return stubBehavior{respond: func(prompt string) string {
					id := extractTestItemID(prompt, f.engine)
					_, err := f.engine.InternalTurnReply(t.Context(), id, text, false, false, nil, false, "", false)
					replies <- result{id, err}
					return "已处理"
				}}
			}
			waitReply := func() *InboxItem {
				t.Helper()
				waitFor(t, roundTestTimeout, func() bool { return len(replies) > 0 }, "定时轮次提交群回复")
				r := <-replies
				if r.err != nil {
					t.Fatal(r.err)
				}
				return f.waitItem(t, r.id, want)
			}
			const original = "今日工作全部完成"
			f.agent.behaviors = []stubBehavior{reply(original), reply(next)}
			due := time.Now().Add(-time.Minute).Truncate(time.Minute)
			var roundID string
			if script {
				scriptAction(t, f, stored, "enable")
				if err := f.engine.timerCCEntries(time.Now())[0].Run(t.Context(), time.Now()); err != nil {
					t.Fatal(err)
				}
				run := scriptReload(t, f, stored.ID).ScriptRun
				roundID = f.store.ItemForEvent(run.EventID).ID
			} else {
				roundID = fireTimer(t, f.engine, rule, due).Outcome
			}
			first := waitReply()
			if first.ID != roundID || first.ActionPlan == nil || first.ReplyDraft != original {
				t.Fatal("定时首轮未提交预期群回复")
			}
			if !script && policy == dingconfig.SendPolicyAlways {
				changeReportTimer(t, f.engine, stored, "prompt")
			}
			if err := f.engine.AddInstruction(t.Context(), first.ID, instruction); err != nil {
				t.Fatal(err)
			}
			second := waitReply()
			if f.agent.promptCount() != 2 || !strings.Contains(f.agent.prompts[1], instruction) || !strings.Contains(f.agent.prompts[1], "追问不等于批准") {
				t.Fatal("追问未按本人的新指令和原有审批边界交给 Agent")
			}
			requireTimerSessionContinued(t, f.agent)
			if strings.Contains(f.agent.prompts[1], rule.Prompt) || strings.Contains(f.agent.prompts[1], "改为每日报销统计") {
				t.Fatal("另开轮次追问，不应重复提交旧任务或带入新要求")
			}
			if second.ID == first.ID || second.CCID != rule.ID || second.ActionPlan == nil || second.ReplyDraft != next {
				t.Fatal("追问没有在原定时 CC 的新轮次提交群回复")
			}

			sends := 2
			if want == StatusDraft {
				if f.dwsSends(t) != 0 {
					t.Fatal("未经批准已发送")
				}
				if err := f.engine.ApproveExpected(t.Context(), second.ID, second.ActionPlan.PlanID); err != nil {
					t.Fatal(err)
				}
				sends = 1
			}
			old := f.store.ItemSnapshot(first.ID)
			if old.Status != want || old.ReplyDraft != original || old.ActionPlan == nil || old.ActionPlan.PlanID != first.ActionPlan.PlanID {
				t.Fatal("追问修改了原计划")
			}
			calls := mustReadFile(t, f.dwsCalls)
			if f.dwsSends(t) != sends || strings.Count(calls, "chat message send --group "+group.Source.Target) != sends ||
				strings.Count(calls, original) != sends-1 || strings.Count(calls, next) != 1 {
				t.Fatalf("群回复的收件人、内容或发送次数错误，预期发送 %d 次", sends)
			}
		})
	}
}
