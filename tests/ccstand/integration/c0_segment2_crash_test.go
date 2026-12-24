//go:build integration

package integration

import (
	"bytes"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

// c0CrashWork 让三个回合把执行体能写的记录都写一遍：不可重复的动作、检查点、提问、进度、结果。
// 第四个回合只存检查点。
var c0CrashWork = []c0Unit{
	{Line: "币种列", Needs: []string{"导出加币种列"}, Ask: c0AskCurrency, Effect: "加列"},
	{Line: "币种列填三位字母代码", Needs: []string{"三位字母代码"}},
	{Line: "金额" + c0FromNow, Needs: []string{c0FromNow}, Done: true},
	{Line: "照样例核对修正", Needs: []string{"样例放好了"}, Quiet: true},
}

// c0CrashReplies 是这个剧本里要发出去的四条，按先后。
var c0CrashReplies = []struct{ name, text string }{
	{"s1", "好，我这就安排。"},
	{"提问", "想确认一下，币种列要三位字母代码，还是数字代码？"},
	{"进度", "币种列加好了，填的是三位字母代码。"},
	{"结果", "金额也改成以分为单位了，你看看。"},
}

// crashScenario 把第二段里会落库的操作各走一遍：交接、值守、四个回合、三条上报引出的轮次、
// 待确认的说明、超出预算之后恢复、重新交接、手动接手、收回、结束之后才到的结果。不拨时钟。
func (c *c0Circle) crashScenario() {
	c.t.Helper()
	reply := map[string]string{}
	for _, r := range c0CrashReplies {
		reply[r.name] = r.text
	}
	c.work(c0CrashWork...)
	c.onReport(c0AskCurrency, reply["提问"])
	c.onReport(c0CrashWork[1].progress(), reply["进度"])
	c.onReport(c0CrashWork[2].result(), reply["结果"])
	c.act(func() {
		if c.cmd == nil {
			c.start()
		}
	})
	c.round("s1", c0Jia, "导出要跟我们这边对接，先把币种列加上", reply["s1"],
		c0Cmd("mission start --stdin", c0JSON(map[string]any{"goal": "把导出格式跟甲对上", "request_id": "export"})).save("m"),
		c0Cmd("reply --stdin", reply["s1"]))
	c.m = c.saved("m")
	o := c0Console{c.c0World, c.m}

	c.act(func() {
		if c.cc == "" {
			c.cc = c.settled("s1").CCID
		}
		c.grant(c.cc, c.repo) // 整份覆盖，重做一次没有害处
	})
	o.ensure(c0Has("follow_changed"), "follow", map[string]any{"on": true})
	c.act(func() {
		if !c0Has("instruction")(c.mission(c.m)) {
			c.instruct(c0Instruction)
		}
		if c.code == "" { // 说明记下了，接手码没有送回来
			c.newCode()
		}
	})
	o.ensure(c0Has("watch_changed"), "watch", map[string]any{"change": "on"})
	c.act(func() {
		// 只起一次：cc-stand 重启的时候，值守进程要自己等它回来，接手码也不能白用掉。
		if c.proc == nil {
			c.attend(c.code)
		}
		c.eventually("值守已经开始", func() bool {
			if !c.proc.running() {
				c.t.Fatalf("值守进程自己退出了：%s", c.proc.log())
			}
			return strings.Contains(c.proc.log(), "值守已经开始")
		})
	})
	ended := func(n int) { c.t.Helper(); c.act(func() { c.run(c.m, n, "已完成") }) }

	ended(1)
	c.reported("提问", "question", c0AskCurrency, reply["提问"])
	c.round("s2", c0Jia, "三位字母代码", "",
		c0Cmd("handoff answer --mission ${m} --question ${waiting} --message s2"), c0Cmd("ignore 已经转给执行体"))
	ended(2)
	c.reported("进度", "progress", c0CrashWork[1].progress(), reply["进度"])

	c.round("s3", c0Jia, "顺便把金额改成以分为单位", "",
		c0Cmd("handoff submit --mission ${m} --message s3 --stdin", "金额改成以分为单位"), c0Cmd("ignore 等本人确认"))
	submitted := o.pending("instruction")
	adopted := func(seq int64) func(bridge.MissionLedgerEntry) bool {
		return func(e bridge.MissionLedgerEntry) bool { return e.Adopted == seq }
	}
	o.ensure(c0Has("instruction", adopted(submitted)), "settle", map[string]any{"change": "adopt", "seq": submitted})
	ended(3)
	c.reported("结果", "result", c0CrashWork[2].result(), reply["结果"])

	changed := func(change string) func(bridge.MissionLedgerEntry) bool {
		return func(e bridge.MissionLedgerEntry) bool { return e.Change == change }
	}
	o.ensure(c0Has("watch_changed", changed("limits")), "watch", map[string]any{"change": "limits", "daily_limit": 1})
	c.round("s4", c0Jia, "样例文件过会儿放出来", "",
		c0Cmd("mission expect ${m} --stdin", c0Expect("样例文件")).save("sample"), c0Cmd("ignore 等他放出来"))
	c.round("s5", c0Jia, "样例放好了", "",
		c0Cmd("handoff answer --mission ${m} --question ${sample} --message s5"), c0Cmd("ignore 今天的次数用完了，等本人定"))
	held := o.pending("answer")
	o.ensure(c0Has("watch_changed", changed("resumed")), "watch", map[string]any{"change": "resume"})
	o.ensure(c0Has("answer", adopted(held)), "settle", map[string]any{"change": "adopt", "seq": held})
	ended(4)

	o.ensure(func(d bridge.MissionRecordDetail) bool { return len(c0Ledger(d, "handoff_submitted")) == 2 }, "rehandoff", map[string]any{})
	c.act(func() {
		c.eventually("旧的值守进程退出", func() bool { return !c.proc.running() })
		c.newCode()
	})
	if out, err := c.terminal("", "claim", c.code); err != nil || !strings.Contains(out, c0Instruction) {
		c.t.Fatalf("接手没有拿到交接包：%v\n%s", err, out)
	}
	o.ensure(c0Has("handoff_closed", func(e bridge.MissionLedgerEntry) bool { return e.Reason == "released" }), "release", map[string]any{})
	if out, err := c.terminal("收回之后才做完", "done", "--handoff", c.handoff, "--stdin"); err == nil {
		c.t.Fatalf("交接已经收回，交结果不该成功：%s", out)
	}
	o.ensure(c0Has("state_changed", func(e bridge.MissionLedgerEntry) bool { return e.State == "archived" }), "archive", map[string]any{"reason": "done"})
	c.act(func() { c.poll(); c.poll() })
}

func (c *c0Circle) newCode() {
	c.t.Helper()
	got := c.owner(c.m, "code", map[string]any{})
	c.handoff, c.code = got.HandoffID, got.Code
}

// reported 让一条上报引出的轮次走到头。
func (c *c0Circle) reported(name, kind, text, reply string) {
	c.t.Helper()
	var seq int64
	c.finish(name, reply, func() {
		for _, e := range c0Ledger(c.mission(c.m), kind) {
			if e.Text == text {
				seq = e.Seq
			}
		}
		if seq == 0 {
			c.t.Fatalf("台账里没有%s：%s", name, text)
		}
	}, func() c0Item { return c.eventRound(c.m, seq) })
}

// terminal 在仓库里跑一条 handoff 命令。命令自己会等 cc-stand 起来，所以崩溃之后不重跑它，只等它走完。
func (c *c0Circle) terminal(stdin string, args ...string) (string, error) {
	c.t.Helper()
	cmd := exec.Command(ccStandBin, append([]string{"handoff"}, args...)...)
	cmd.Dir, cmd.Env, cmd.Stdin = c.repo, c.terminalEnv(), strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	var err error
	done := make(chan struct{})
	go func() { err = cmd.Wait(); close(done) }()
	c.act(func() {
		c.eventually("命令 handoff "+args[0]+" 走完", func() bool {
			select {
			case <-done:
				return true
			default:
				return false
			}
		})
	})
	return out.String(), err
}

// crashOutcome 是第二段走完之后要对的账：books 加上仓库、进程和发送次数。
func (c *c0Circle) crashOutcome() (lines, corrected []string) {
	c.t.Helper()
	lines, corrected = c.books(c.m)
	var want []string
	for _, u := range c0CrashWork {
		want = append(want, u.Line)
	}
	c.built(want...)
	watched := 0
	for _, e := range c0Ledger(c.mission(c.m), "run_started") {
		if e.Origin == "watch" {
			watched++
		}
	}
	if n := len(c.execs("start")); n != watched || watched != len(c0CrashWork) {
		c.t.Fatalf("值守记了 %d 个回合，起过 %d 个进程，应为 %d", watched, n, len(c0CrashWork))
	}
	if got := c.executorStarts(); got != "" {
		c.t.Fatalf("起过委托执行：%s", got)
	}
	for _, r := range c0CrashReplies {
		lines = append(lines, fmt.Sprintf("发送 %s × %d", r.name, c.sentTimes(r.text)))
	}
	if n := len(c.sends()); n != len(c0CrashReplies) {
		c.t.Fatalf("发送 %d 次，应为 %d", n, len(c0CrashReplies))
	}
	for _, item := range c.inbox() {
		if item.Status == "sent" && !item.ActionPlanApproved {
			c.t.Fatalf("没有批准就发出：%+v", item)
		}
	}
	c.triggeredOnce()
	return lines, corrected
}

func newC0CrashCircle(t *testing.T) *c0Circle {
	return newC0CircleDown(t, func(w *c0World) { w.leaseSeconds = 3 })
}

// H8，第二段：和第一段一样，先不崩溃走一遍，再逐个落库点崩溃，走完对账。值守进程和执行体在崩溃时都活着，
// 要自己等 cc-stand 回来。第一轮消息的摄取和回复在第一段逐点验过，这里从本人授权目录开始。
func TestC0Segment2Crash(t *testing.T) {
	t.Parallel()
	ref := newC0CrashCircle(t)
	ref.crashScenario()
	want, corrected := ref.crashOutcome()
	if ref.crashes != 0 || len(corrected) != 0 {
		t.Fatalf("对照的一遍不该有崩溃和更正：%d %v", ref.crashes, corrected)
	}
	points := ref.commits()
	for _, kind := range []string{
		"instruction", "handoff_submitted", "handoff_claimed", "handoff_closed", "watch_changed",
		"run_started", "run_fetched", "run_ended", "effect_intent", "effect_done", "checkpoint", "progress", "result", "late_result",
		"question", "answer", "pending", "outbound", "follow_changed", "state_changed",
	} {
		if !slices.ContainsFunc(points, func(p string) bool { return strings.Contains(p, "mission_ledger("+kind+")") }) {
			t.Fatalf("剧本没有走到台账的 %s", kind)
		}
	}
	all := len(points)
	first := slices.IndexFunc(points, func(p string) bool { return strings.Contains(p, "execution_grants") })
	if first < 0 {
		t.Fatal("剧本没有走到执行授权")
	}
	// 会话扫描游标和续租各写几次取决于碰上的时刻，每次都覆盖同一处，换一遍不一定有同样多次，只在前一两次崩溃。
	points = slices.DeleteFunc(points[first:], func(p string) bool {
		return strings.Contains(p, "ConversationScanCursor") && !strings.HasSuffix(p, " #1") ||
			strings.Contains(p, "renewLease") && !strings.HasSuffix(p, " #1") && !strings.HasSuffix(p, " #2")
	})
	commits := len(points)
	for _, r := range c0CrashReplies {
		points = append(points, "发送之后 "+r.name)
	}

	var mu sync.Mutex
	seen := make([]string, len(points))
	t.Run("points", func(t *testing.T) {
		for i, point := range points {
			t.Run(fmt.Sprintf("%03d", i+1), func(t *testing.T) {
				t.Parallel()
				c := newC0CrashCircle(t)
				if i < commits {
					c.crashAt(point)
				} else {
					c.crashAfterSend = strings.Fields(point)[1]
				}
				c.crashScenario()
				if c.crashes != 1 {
					t.Fatalf("没有在这里崩溃：%s\n%s", point, strings.Join(c.commits(), "\n"))
				}
				got, corrected := c.crashOutcome()
				if !slices.Equal(got, want) {
					t.Fatalf("在这里崩溃之后对不上：%s\n补做：%v\n%s", point, c.repairs, c0Diff(want, got))
				}
				mu.Lock()
				defer mu.Unlock()
				seen[i] = fmt.Sprintf("%03d %s\n   补做：%v 更正：%d", i+1, point, c.repairs, len(corrected))
			})
		}
	})
	t.Logf("一遍 %d 次提交，在其中 %d 次之后和 %d 次发送之后崩溃：\n%s", all, commits, len(points)-commits, strings.Join(seen, "\n"))
}
