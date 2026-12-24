package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/handoffwatch"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 值守默认值的实验（c0-prototype-plan.md「值守默认值的实验」）。只把每组参数下看到的现象打出来，
// 不替本人定数字，所以除了「一天走得完」没有断言。它不是门禁，默认跳过；
// 看结果：CC_STAND_C0_BUDGET_EXPERIMENT=1 go test ./bridge -run TestBudgetExperiment -v

func budgetExperiment(t *testing.T) {
	t.Helper()
	if os.Getenv("CC_STAND_C0_BUDGET_EXPERIMENT") == "" {
		t.Skip("只出数据，不是门禁；要看就设 CC_STAND_C0_BUDGET_EXPERIMENT=1")
	}
}

// budgetDay 是合成的一天，从早上八点到晚上十点，几圈均匀排开。
type budgetDay struct {
	*handoffFixture
	hands  []string // 本人动了哪几次手
	policy string
	proven bool // 批准的人证明得了是本人
}

func newBudgetDay(t *testing.T, policy string, daily, streak int) *budgetDay {
	d := &budgetDay{handoffFixture: newHandoffFixture(t), policy: policy, proven: true}
	d.act = func(itemID string) {
		if _, err := d.e.InternalReply(context.Background(), itemID, "跟你说一下，"+itemID, false, nil); err != nil {
			t.Error(err)
		}
	}
	d.cc.Boundary = &CCBoundary{SendPolicy: policy}
	d.putCC()
	tomorrow := time.Now().AddDate(0, 0, 1)
	d.setClock(time.Until(time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 8, 0, 0, 0, time.Local)))
	d.instruct("先做第一段，之后每一段等甲答复了再做。")
	if daily > 0 {
		d.watch("on")
		d.owner("watch", MissionRecordRequest{ID: d.id, Change: "limits", DailyLimit: daily, StreakLimit: streak})
		d.attach("watcher-1")
	} else {
		d.claim()
	}
	return d
}

func (d *budgetDay) hand(what string) { d.hands = append(d.hands, what) }

func (d *budgetDay) pass(gap time.Duration) {
	d.setClock(d.offset + gap)
	if d.lease != "" {
		d.call("renew", HandoffRequest{})
	}
}

// run 是一个回合：读、存检查点、报一条，结束。没开值守的，先要本人去贴一次「继续」。
func (d *budgetDay) run(kind, text string) (seq int64) {
	d.t.Helper()
	id := ""
	if d.lease != "" {
		id = d.startRun()
	} else {
		d.hand("贴「继续」")
	}
	d.want("show", HandoffRequest{RunID: id}, "accepted", "")
	d.report(id, "checkpoint", "存在这里")
	if kind == missionKindQuestion {
		d.want("ask", HandoffRequest{RunID: id, Text: text}, "accepted", "")
	} else {
		d.report(id, kind, text)
	}
	if id != "" {
		d.endRun(id, runExit)
	}
	seq = d.lastSeq(kind)
	d.out(d.eventRound(seq))
	return seq
}

// out 让一条对外消息出去：要批准的由本人批准，自动发的等它自己发完。
func (d *budgetDay) out(item *InboxItem) {
	d.t.Helper()
	if d.policy == dingconfig.SendPolicyApproval {
		d.approve(item, d.proven)
		d.hand("批准对外消息")
		return
	}
	waitFor(d.t, roundTestTimeout, func() bool { return d.e.store.ItemSnapshot(item.ID).Status == StatusSent }, "the message to go out by itself")
	d.settled(item.ID)
}

func agentSentUnless(person bool) platformapi.AgentSentState {
	if person {
		return platformapi.AgentSentNo
	}
	return platformapi.AgentSentYes
}

// rounds 走 n 圈，每圈执行体问一次、甲答一次。personEvery 是甲本人每几圈手打一次，0 是整天都由 Agent 代发。
// 返回每次被拦下时是第几圈、因为什么、待确认里留下的是什么。
func (d *budgetDay) rounds(n, personEvery int) (blocked []string) {
	d.t.Helper()
	gap := 14 * time.Hour / time.Duration(n)
	for i := 1; i <= n; i++ {
		question := d.run(missionKindQuestion, fmt.Sprintf("第 %02d 个问题？", i))
		answer := d.answers(question, d.says("amy", fmt.Sprintf("答复 %02d", i), agentSentUnless(personEvery > 0 && i%personEvery == 0)))
		if answer.Status == "pending" {
			var left []string
			for _, w := range d.view(d.id).Waiting {
				for _, c := range w.Candidates {
					left = append(left, c.Message.Excerpt)
				}
			}
			blocked = append(blocked, fmt.Sprintf("第 %d 圈 %s，待确认里 %q", i, answer.Reason, left))
			d.watch("resume")
			d.owner("settle", MissionRecordRequest{ID: d.id, Seq: answer.Seq, Change: "adopt"})
			d.hand("恢复值守")
			d.hand("采纳回答")
		}
		d.pass(gap)
	}
	return blocked
}

func (d *budgetDay) times(what string) (n int) {
	for _, h := range d.hands {
		if h == what {
			n++
		}
	}
	return n
}

func TestBudgetExperimentDailyLimit(t *testing.T) {
	budgetExperiment(t)
	for _, policy := range []string{dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto} {
		for _, n := range []int{5, 15, 30} {
			for _, daily := range []int{6, 12, 24} {
				t.Run(fmt.Sprintf("%s/%d圈/每天%d", policy, n, daily), func(t *testing.T) {
					t.Parallel()
					d := newBudgetDay(t, policy, daily, watchDefaultStreak)
					blocked := d.rounds(n, 0)
					t.Logf("%s：拦下 %d 次，本人动手 %d 次（恢复 %d、采纳 %d、批准 %d）\n%s", t.Name(), len(blocked), len(d.hands),
						d.times("恢复值守"), d.times("采纳回答"), d.times("批准对外消息"), strings.Join(blocked, "\n"))
				})
			}
		}
	}
}

func TestBudgetExperimentNobodyThere(t *testing.T) {
	budgetExperiment(t)
	for _, tc := range []struct {
		name, policy string
		proven       bool
	}{
		{"自动发送", dingconfig.SendPolicyAuto, true},
		{"本人只批准对外消息", dingconfig.SendPolicyApproval, true},
		{"批准的人证明不了是本人", dingconfig.SendPolicyApproval, false},
	} {
		for _, every := range []int{2, 4, 0} {
			for _, streak := range []int{2, 3, 5} {
				t.Run(fmt.Sprintf("%s/%s/连续%d", tc.name, map[int]string{2: "甲本人每2圈一次", 4: "甲本人每4圈一次", 0: "甲本人整天不在"}[every], streak), func(t *testing.T) {
					t.Parallel()
					d := newBudgetDay(t, tc.policy, 100, streak)
					d.proven = tc.proven
					blocked := d.rounds(15, every)
					t.Logf("%s：拦下 %d 次，本人动手 %d 次\n%s", t.Name(), len(blocked), len(d.hands), strings.Join(blocked, "\n"))
				})
			}
		}
	}
}

// 对照 Epic「剧本二里我每天要动手的次数」：五圈里两圈是新的要求，一圈是回答，一圈是条件满足，一圈只同步进度。
func TestBudgetExperimentOwnerDay(t *testing.T) {
	budgetExperiment(t)
	for _, tc := range []struct {
		name, policy string
		daily        int
	}{
		{"甲_值守关_请求批准", dingconfig.SendPolicyApproval, 0},
		{"乙_值守开_请求批准", dingconfig.SendPolicyApproval, watchDefaultDaily},
		{"丙_值守开_自动发送", dingconfig.SendPolicyAuto, watchDefaultDaily},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newBudgetDay(t, tc.policy, tc.daily, watchDefaultStreak)
			gap := 14 * time.Hour / 5
			question := d.run(missionKindQuestion, "币种列用三位字母代码还是数字代码？")
			d.hands = d.hands[:0]
			if tc.policy == dingconfig.SendPolicyApproval {
				d.hand("批准对外消息") // 提问算在这一天里，第一份说明的那次贴命令不算
			}
			d.round(nil, d.says("amy", "样例文件我晚点放", platformapi.AgentSentYes))
			sample := d.expect(d.id, "样例文件")
			answered := func(ref int64, text string) {
				t.Helper()
				if got := d.answers(ref, d.says("amy", text, platformapi.AgentSentYes)); got.Status != "answered" {
					t.Fatalf("%s = %+v", text, got)
				}
				d.run(missionKindProgress, "做完了："+text)
				d.pass(gap)
			}
			asked := func(text string) {
				t.Helper()
				m := d.says("amy", text, platformapi.AgentSentYes)
				d.round(nil, m)
				got := d.stand("submit", MissionRecordRequest{ID: d.id, Text: text, MessageIDs: []string{m.ID}})
				if got.Status != "pending" {
					t.Fatalf("%s = %+v", text, got)
				}
				d.owner("settle", MissionRecordRequest{ID: d.id, Seq: got.Seq, Change: "adopt"})
				d.hand("确认说明")
				d.run(missionKindProgress, "做完了："+text)
				d.pass(gap)
			}
			answered(question, "三位字母代码")
			asked("金额改成以分为单位")
			sync := d.round(nil, d.says("amy", "我们这边联调排在下周", platformapi.AgentSentYes))
			if _, err := d.e.InternalReply(context.Background(), sync.ID, "收到。", false, nil); err != nil {
				t.Fatal(err)
			}
			d.out(d.e.store.ItemSnapshot(sync.ID))
			d.pass(gap)
			answered(sample, "样例放好了")
			asked("文件名改成带日期的")
			v := d.view(d.id)
			t.Logf("本人动手 %d 次：确认说明 %d、批准 %d、贴「继续」%d；值守 %+v", len(d.hands),
				d.times("确认说明"), d.times("批准对外消息"), d.times("贴「继续」"), v.Watch)
		})
	}
}

// engineBridge 把值守循环直接接到同一个进程里的 Engine 上；run 冒充回合里的执行体。
type engineBridge struct{ e *Engine }

func (b engineBridge) Call(ctx context.Context, op string, req handoffwatch.Request) (*handoffwatch.Response, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var in HandoffRequest
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, err
	}
	out, err := b.e.HandoffCommand(ctx, op, in)
	if err != nil {
		return nil, err
	}
	if data, err = json.Marshal(out); err != nil {
		return nil, err
	}
	var response handoffwatch.Response
	return &response, json.Unmarshal(data, &response)
}

func (f *handoffFixture) runWatcher(timeout, interval time.Duration, script string, run func(handoff, id string)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	w := &handoffwatch.Watcher{Bridge: engineBridge{f.e}, Code: f.code, Dir: f.dir, Command: []string{"/bin/sh", "-c", script},
		RunTimeout: timeout, MinInterval: interval, Grace: 200 * time.Millisecond, Log: f.t.Output(),
		Env: func(handoffID, runID string) []string {
			go run(handoffID, runID)
			return []string{"PATH=/usr/bin:/bin"}
		}}
	go func() {
		defer close(done)
		f.t.Logf("值守停下：%v", w.Run(ctx))
	}()
	return func() { cancel(); <-done }
}

func (f *handoffFixture) logRuns() {
	f.t.Helper()
	_, ledger := f.read(f.id)
	at := map[int64]time.Time{}
	for _, e := range ledger {
		at[e.Seq] = e.CreatedAt
	}
	var last time.Time
	for i, run := range ledger.runs(f.handoff) {
		line := fmt.Sprintf("回合 %d", i+1)
		if !last.IsZero() {
			line += fmt.Sprintf("（和上一个的开始隔 %s）", run.started.CreatedAt.Sub(last).Round(100*time.Millisecond))
		}
		last = run.started.CreatedAt
		if run.fetched != nil {
			line += fmt.Sprintf(" 取走 #%d～#%d", run.fetched.FromSeq, run.fetched.ToSeq)
		}
		if run.ended != nil {
			line += fmt.Sprintf(" 结束=%s 空=%v 用时 %dms", run.ended.Status, run.ended.Empty, run.ended.DurationMS)
		}
		f.t.Log(line, "补起：", run.started.Recovers != "")
	}
	v := f.view(f.id)
	f.t.Logf("值守 %s/%s，停住了 %+v", v.Watch.State, v.Watch.PauseReason, v.Stopped)
}

// 回合时限和回合间隔。时限 60 分钟、间隔一分钟都按比例缩到一秒左右。
func TestBudgetExperimentRunLimits(t *testing.T) {
	budgetExperiment(t)
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("要用 /bin/sh")
	}
	start := func(t *testing.T) *handoffFixture {
		t.Parallel()
		f := newHandoffFixture(t)
		f.instruct("先做第一段")
		f.watch("on")
		return f
	}
	// 假执行体在自己的 goroutine 里说话，交接和事件 ID 自己带全，不碰夹具里会变的那几个字段。
	call := func(f *handoffFixture, op, handoff, run, event, text string) bool {
		r, err := f.try(op, HandoffRequest{Handoff: handoff, RunID: run, Event: run + "-" + event, Kind: "checkpoint", Text: text})
		return err == nil && r.Status != "refused"
	}
	ends := func(f *handoffFixture, n int) {
		waitFor(f.t, 20*time.Second, func() bool { return f.count(f.id, missionKindRunEnded) == n }, fmt.Sprintf("%d runs to end", n))
	}
	t.Run("睡过时限", func(t *testing.T) {
		f := start(t)
		stop := f.runWatcher(time.Second, 0, "sleep 30", func(h, id string) { call(f, "show", h, id, "show", "") })
		ends(f, 2)
		time.Sleep(time.Second)
		stop()
		f.logRuns()
	})
	t.Run("一直在存检查点但总时长超过时限", func(t *testing.T) {
		f := start(t)
		stop := f.runWatcher(time.Second, 0, "sleep 30", func(h, id string) {
			call(f, "show", h, id, "show", "")
			for i := 1; i <= 10; i++ {
				time.Sleep(200 * time.Millisecond)
				if !call(f, "report", h, id, fmt.Sprint(i), fmt.Sprintf("做到第 %d 步", i)) {
					return
				}
			}
		})
		ends(f, 1)
		time.Sleep(1500 * time.Millisecond)
		stop()
		f.logRuns()
	})
	for _, tc := range []struct {
		name string
		gap  time.Duration
	}{{"三条说明都在间隔之内到", 100 * time.Millisecond}, {"三条说明各隔得比间隔长", 1500 * time.Millisecond}} {
		t.Run(tc.name, func(t *testing.T) {
			f := start(t)
			stop := f.runWatcher(time.Minute, time.Second, "sleep 0.1", func(h, id string) {
				call(f, "show", h, id, "show", "")
				call(f, "report", h, id, "done", "做完了")
			})
			ends(f, 1)
			for i := range 3 {
				f.instruct(fmt.Sprintf("再加第 %d 样", i+2))
				time.Sleep(tc.gap)
			}
			time.Sleep(2500 * time.Millisecond)
			stop()
			f.logRuns()
		})
	}
	t.Run("空回合补起也等间隔", func(t *testing.T) {
		f := start(t)
		stop := f.runWatcher(time.Minute, time.Second, "sleep 0.1", func(h, id string) { call(f, "show", h, id, "show", "") })
		ends(f, 2)
		time.Sleep(500 * time.Millisecond)
		stop()
		f.logRuns()
	})
}
