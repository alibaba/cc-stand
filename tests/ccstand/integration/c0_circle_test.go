//go:build integration

package integration

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge"
)

const (
	c0Instruction = "第一段：导出加币种列。第二段：等甲放出样例文件之后，照样例核对修正。"
	c0AskCurrency = "币种列用三位字母代码还是数字代码？"
	c0FromNow     = "以分为单位"
)

// c0CircleWork 是圈-1 到圈-10 里执行体要做的四块活，哪块要等哪句话。
var c0CircleWork = []c0Unit{
	{Line: "币种列", Needs: []string{"导出加币种列"}, Ask: c0AskCurrency},
	{Line: "币种列填三位字母代码", Needs: []string{"三位字母代码"}},
	{Line: "照样例核对修正", Needs: []string{"样例放好了"}},
	{Line: "金额" + c0FromNow, Needs: []string{c0FromNow}, Done: true},
}

// c0Circle 是第二段的那件事：甲和本人在群里说，执行体在临时仓库里做，中间全部经过来源 CC。
type c0Circle struct {
	*c0World
	m, cc         string
	handoff, code string
	repo          string
	proc          *c0Watch
	hands         []string // 本人动了哪几次手
	latency       []int64  // 见 measure
	measured      int
}

func newC0Circle(t *testing.T, tune func(*c0World)) *c0Circle {
	t.Helper()
	c := newC0CircleDown(t, tune)
	c.start()
	return c
}

// newC0CircleDown 搭好一切，还没有启动 server。
func newC0CircleDown(t *testing.T, tune func(*c0World)) *c0Circle {
	t.Helper()
	w := newC0World(t)
	w.everyMessage, w.agentSends = true, true
	if tune != nil {
		tune(w)
	}
	w.writeConfig(filepath.Join(w.dir, "dws"))
	return &c0Circle{c0World: w, repo: w.newRepo("repo")}
}

func (c *c0Circle) hand(what string) { c.hands = append(c.hands, what) }

// handOver 是圈-1：甲提出来，本人写第一份说明并交接，开长期跟进和值守，在仓库里起值守进程。
func (c *c0Circle) handOver(work ...c0Unit) {
	c.t.Helper()
	c.prepare(work...)
	c.attend(c.code)
}

func (c *c0Circle) prepare(work ...c0Unit) {
	c.t.Helper()
	c.work(work...)
	c.say("j1", c0Jia, "导出要跟我们这边对接，先把币种列加上，样例文件我放出来你再照着核对",
		c0Cmd("mission start --stdin", c0JSON(map[string]any{"goal": "把导出格式跟甲对上", "request_id": "export"})).save("m"),
		c0Cmd("reply --stdin", "好，我这就安排。"))
	item := c.settled("j1")
	c.ran("j1", "", "")
	c.m, c.cc = c.saved("m"), item.CCID
	c.release(item, "对外回复")
	c.grant(c.cc, c.repo)
	c.owner(c.m, "follow", map[string]any{"on": true})
	c.instruct(c0Instruction)
	c.owner(c.m, "watch", map[string]any{"change": "on"})
	c.hand("授权目录、写说明并交接、开长期跟进和值守")
}

func (c *c0Circle) instruct(text string) int64 {
	c.t.Helper()
	got := c.owner(c.m, "instruct", map[string]any{"text": text})
	if got.Code != "" {
		c.handoff, c.code = got.HandoffID, got.Code
	}
	return got.Seq
}

// attend 在仓库里起值守；first 是接手码，空着就用交接 ID。
func (c *c0Circle) attend(first string, args ...string) *c0Watch {
	c.t.Helper()
	line := []string{"--handoff", c.handoff}
	if first != "" {
		line = []string{first}
	}
	c.proc = c.watch(c.repo, append(append(line, "--min-interval", "0s"), args...)...)
	c.hand("在终端里起值守")
	return c.proc
}

// attendAgain 等断掉的那个回合读成「结果未知」，再起值守。
func (c *c0Circle) attendAgain(n int) *c0Watch {
	c.t.Helper()
	if run := c.run(c.m, n, "结果未知"); !run.Interim {
		c.t.Fatalf("租约过期之前没有人补记过结束：%+v", run)
	}
	return c.attend("")
}

// release 是本人批准一条等批准的回复，等它发出去。
func (c *c0Circle) release(item c0Item, what string) {
	c.t.Helper()
	if item.Status != "draft" || item.ActionPlan == nil || item.ActionPlanApproved {
		c.t.Fatalf("应该停在等批准的草稿：%+v", item)
	}
	sends := len(c.sends())
	c.approve(item)
	c.hand("批准" + what)
	c.eventually("批准的回复发出", func() bool {
		return slices.ContainsFunc(c.inbox(), func(i c0Item) bool { return i.ID == item.ID && i.Status == "sent" })
	})
	if n := len(c.sends()); n != sends+1 {
		c.t.Fatalf("批准一次发了 %d 次", n-sends)
	}
}

// told 走完一条上报引出的轮次：Stand 改写，本人批准，发出去，记在这件事名下。
func (c *c0Circle) told(kind, text, reply string) c0Item {
	c.t.Helper()
	var seq int64
	c.eventually("台账里有"+text, func() bool {
		for _, e := range c0Ledger(c.mission(c.m), kind) {
			if e.Text == text {
				seq = e.Seq
			}
		}
		return seq != 0
	})
	item := c.eventRound(c.m, seq)
	steps := c.steps(c0EventKey(text))
	if len(steps) != 1 || !steps[0].OK {
		c.t.Fatalf("这条上报引出的轮次没有照脚本走：%+v", steps)
	}
	c.release(item, "对外回复")
	d := c.mission(c.m)
	if n := len(slices.DeleteFunc(c0Ledger(d, "outbound"), func(e bridge.MissionLedgerEntry) bool {
		return e.ItemID != item.ID || e.Via != "mission_event" || e.Approval != "owner" || e.Status != "sent"
	})); n != 1 || c.sentTimes(reply) != 1 {
		c.t.Fatalf("回复没有记在这件事名下：%+v", c0Ledger(d, "outbound"))
	}
	return item
}

func (c *c0Circle) onReport(text, reply string) {
	c.t.Helper()
	c.script(c0EventKey(text), c0Cmd("reply --stdin", reply))
}

func (c *c0Circle) view() *bridge.MissionView { c.t.Helper(); return c.mission(c.m).Continuity }

// recorded 断言每个回合都有开始、读取、结束三条记录，来历都是值守。
func (c *c0Circle) recorded() {
	c.t.Helper()
	d := c.mission(c.m)
	pids := map[int]bool{}
	for _, e := range c.execs("start") {
		if pids[e.PID] {
			c.t.Fatalf("两个回合用了同一个进程 %d", e.PID)
		}
		pids[e.PID] = true
	}
	for _, run := range d.Continuity.Handoff.Runs {
		var kinds []string
		for _, e := range d.Continuity.Ledger {
			if e.RunID == run.ID && strings.HasPrefix(e.Kind, "run_") {
				kinds = append(kinds, e.Kind)
			}
		}
		if run.Origin != "watch" || !slices.Equal(kinds, []string{"run_started", "run_fetched", "run_ended"}) {
			c.t.Fatalf("回合 %s（%s）的记录不全：%v", run.ID, run.Origin, kinds)
		}
	}
	if len(pids) != len(d.Continuity.Handoff.Runs) {
		c.t.Fatalf("%d 个回合，起过 %d 个进程", len(d.Continuity.Handoff.Runs), len(pids))
	}
}

// jump 重启 server 并把时钟往后拨。拨之前先把已有回合的时延记下来，拨完就换算不回去了。
func (c *c0Circle) jump(d time.Duration) {
	c.t.Helper()
	c.measure()
	c.restart(c.offset + d)
}

// measure 记下新回合从 bridge 写「开始」到假执行体读完交接包用了多少毫秒，含起进程。
func (c *c0Circle) measure() {
	c.t.Helper()
	read := map[string]int64{}
	for _, e := range c.execs("read") {
		if read[e.Run] == 0 {
			read[e.Run] = e.AtMS
		}
	}
	started := c0Ledger(c.mission(c.m), "run_started")
	for _, e := range started[min(c.measured, len(started)):] {
		if at := read[e.RunID]; at != 0 {
			c.latency = append(c.latency, at-e.CreatedAt.Add(-c.offset).UnixMilli())
		}
	}
	c.measured = len(started)
}

func (c *c0Circle) built(want ...string) {
	c.t.Helper()
	if got := c.lines(c.repo, "export.txt"); !slices.Equal(got, want) {
		c.t.Fatalf("仓库里做出来的是 %v，应为 %v", got, want)
	}
}
