//go:build integration

package integration

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge"
)

const (
	c0CrashReply1 = "好，我先把现在的字段列给你。"
	c0CrashReply2 = "收到，按下划线来。"
)

// round 让一条消息引出的那一轮走到头。崩溃之后只做本人在控制台上也能做的三件事：重跑失败的轮次、
// 批准草稿、核对结果未知的发送；每做一件记一笔。
func (w *c0World) round(id string, from c0Person, text, reply string, steps ...c0Step) {
	w.t.Helper()
	w.finish(id, reply, func() {
		if !slices.ContainsFunc(w.msgs, func(m c0Message) bool { return m.ID == id }) {
			w.put(id, from, text, steps...)
		}
		w.poll()
	}, func() c0Item { return w.settled(id) })
}

// finish 让一轮走到头：begin 引出它（重跑时先看引出过没有），stopped 等它停下来。
func (w *c0World) finish(name, reply string, begin func(), stopped func() c0Item) {
	w.t.Helper()
	first := true
	w.act(func() {
		repair := func(what string) {
			if !first {
				w.repairs = append(w.repairs, name+" "+what)
			}
		}
		defer func() { first = false }()
		begin()
		var item c0Item
		for range 6 {
			item = stopped()
			unknown := len(item.ActionAttempts) != 0 && item.ActionAttempts[0].Status == "unknown"
			switch {
			case item.Status == "sent" || item.Status == "ignored":
				w.closed() // 收尾的提交也可能是安排好的崩溃点，要落在这一段里
				return
			case item.Status == "draft" && item.ActionPlan != nil:
				repair("批准")
				if w.crashAfterSend == name && w.crashes == 0 {
					w.save("kill-after-send", name)
				}
				w.approve(item)
			case unknown:
				repair("核对")
				w.do("POST", "/api/inbox/"+item.ID+"/action-plan/reconcile", map[string]any{"executed": w.sentTimes(reply) > 0}, nil)
			case item.Status == "failed" && item.ActionPlan == nil:
				repair("重跑")
				w.do("POST", "/api/inbox/"+item.ID+"/reprocess", map[string]any{}, nil)
				time.Sleep(100 * time.Millisecond)
			default:
				w.t.Fatalf("%s 停在没有出路的状态：%+v", name, item)
			}
		}
		w.t.Fatalf("%s 的轮次走不到头：%+v", name, item)
	})
}

func (w *c0World) sentTimes(text string) int {
	n := 0
	for _, args := range w.sends() {
		if strings.Contains(strings.Join(args, "\n"), text) {
			n++
		}
	}
	return n
}

// c0Console 是本人在控制台上对一件事的操作。崩溃之后先看做成了没有，没做成才再做一次。
type c0Console struct {
	*c0World
	m string
}

func (o c0Console) ensure(done func(bridge.MissionRecordDetail) bool, op string, in map[string]any) {
	o.t.Helper()
	o.act(func() {
		if !done(o.mission(o.m)) {
			o.owner(o.m, op, in)
		}
		if !done(o.mission(o.m)) {
			o.t.Fatalf("%s 没有生效", op)
		}
	})
}

// pending 是最近一条停下来等本人定的记录。
func (o c0Console) pending(purpose string) int64 {
	o.t.Helper()
	var seq int64
	o.act(func() {
		for _, e := range c0Ledger(o.mission(o.m), "pending") {
			if e.Purpose == purpose {
				seq = e.Seq
			}
		}
	})
	if seq == 0 {
		o.t.Fatalf("没有待本人定的 %s", purpose)
	}
	return seq
}

func c0Has(kind string, match ...func(bridge.MissionLedgerEntry) bool) func(bridge.MissionRecordDetail) bool {
	return func(d bridge.MissionRecordDetail) bool {
		return slices.ContainsFunc(c0Ledger(d, kind), func(e bridge.MissionLedgerEntry) bool { return len(match) == 0 || match[0](e) })
	}
}

// crashScenario 把剧本三里会落库的操作各走一遍，不拨时钟。
func (w *c0World) crashScenario() (missionID string) {
	w.act(func() {
		if w.cmd == nil {
			w.start()
		}
	})
	w.round("c1", c0Jia, "@本人 订单导出文件的字段约定想跟你对一下", c0CrashReply1,
		c0Cmd("mission start --stdin", c0JSON(map[string]any{"goal": "对齐导出文件的字段约定", "request_id": "export"})).save("m"),
		c0Cmd("mission note ${m} --message c1 --stdin", "甲想先对字段"),
		c0Cmd("mission update ${m} --stdin", c0JSON(map[string]any{"progress": "列了现有字段", "brief": map[string]any{"next": "等样例文件"}})),
		c0Cmd("mission expect ${m} --stdin", c0Expect("样例文件")).save("q1"),
		c0Cmd("reply --stdin", c0CrashReply1))
	m := w.saved("m")
	o := c0Console{w, m}

	o.ensure(c0Has("follow_changed"), "follow", map[string]any{"on": true})
	w.round("c2", c0Jia, "样例文件放到共享目录了，字段名用下划线", c0CrashReply2,
		c0Cmd("handoff answer --mission ${m} --question ${q1} --message c2"),
		c0Cmd("mission note ${m} --message c2 --stdin", "样例到了，字段名用下划线"),
		c0Cmd("reply --stdin", c0CrashReply2))
	w.round("c3", c0Jia, "那就先这样，排期定了我再说", "",
		c0Cmd("mission expect ${m} --stdin", c0Expect("排期")).save("q2"),
		c0Cmd("mission archive ${m} --reason done"),
		c0Cmd("ignore 不用回"))
	o.ensure(c0Has("dismissed"), "settle", map[string]any{"change": "dismiss", "seq": o.pending("archive")})
	o.ensure(c0Has("members_changed"), "members", map[string]any{"change": "add", "person": map[string]any{"user_id": c0Yi.UserID, "name": c0Yi.Name}})
	w.round("c4", c0Yi, "排期我知道，在第三周", "",
		c0Cmd("handoff answer --mission ${m} --question ${q2} --message c4 --unsure"),
		c0Cmd("ignore 等本人定"))
	candidate := o.pending("answer")
	o.ensure(c0Has("answer", func(e bridge.MissionLedgerEntry) bool { return e.Adopted == candidate }), "settle", map[string]any{"change": "adopt", "seq": candidate})
	o.ensure(c0Has("state_changed", func(e bridge.MissionLedgerEntry) bool { return e.State == "archived" }), "archive", map[string]any{"reason": "done"})
	o.ensure(c0Has("state_changed", func(e bridge.MissionLedgerEntry) bool { return e.State == "reopened" }), "reopen", map[string]any{})
	w.act(func() { w.poll(); w.poll() })
	return m
}

// outcome 是第一段走完之后要对的账：books 加上发送次数和整段的清点。
func (w *c0World) outcome(m string) (lines, corrected []string) {
	w.t.Helper()
	lines, corrected = w.books(m)
	for _, text := range []string{c0CrashReply1, c0CrashReply2} {
		lines = append(lines, fmt.Sprintf("发送 %q × %d", text, w.sentTimes(text)))
	}
	w.triggeredOnce()
	w.finalCount(2)
	return lines, corrected
}

// books 把轮次、台账、交接、回合和事项写成一行一条。ID 和时间换成稳定的说法，对序号的引用换成它指的
// 那条记录。外发结果从「未知」核对成「已发送」会多一条台账记录，单独返回。
func (w *c0World) books(m string) (lines, corrected []string) {
	w.t.Helper()
	d := w.mission(m)
	r, v := d.Record, d.Continuity
	describe := map[int64]string{0: "-"}
	latest := map[string]int64{}
	names := map[string]string{"": "-"}
	nth := map[string]int{}
	name := func(id, kind string) {
		nth[kind]++
		names[id] = fmt.Sprintf("%s%d", kind, nth[kind])
	}
	for i, e := range v.Ledger {
		if e.Seq != int64(i+1) {
			w.t.Fatalf("台账序号不连续：第 %d 条是 %d", i+1, e.Seq)
		}
		describe[e.Seq] = e.Kind + "/" + e.Purpose + e.Text + e.Status
		switch e.Kind {
		case "outbound":
			latest[e.ItemID] = e.Seq
		case "handoff_submitted":
			name(e.HandoffID, "交接")
		case "run_started":
			name(e.RunID, "回合")
		}
	}
	for _, item := range w.inbox() {
		switch {
		case item.MissionEvent != nil && item.MissionEvent.MissionID == m:
			names[item.ID] = "轮次(上报 " + describe[item.MissionEvent.Seq] + ")"
		case item.MissionEvent == nil && len(item.TriggeredMessageIDs) == 1:
			names[item.ID] = "轮次(" + item.TriggeredMessageIDs[0] + ")"
		default:
			w.t.Fatalf("说不清这一轮是什么引出来的：%+v", item)
		}
		line := fmt.Sprintf("%s %s 批准=%v", names[item.ID], item.Status, item.ActionPlanApproved)
		if item.Listen != nil {
			line += fmt.Sprintf(" 多听=%s 听的就是这件事=%v", item.Listen.UserID, slices.Equal(item.Listen.MissionIDs, []string{m}))
		}
		if item.ActionPlan != nil {
			line += fmt.Sprintf(" 回复关联=%v/%s", item.ActionPlan.MissionID == m, item.ActionPlan.MissionVia)
		}
		lines = append(lines, line)
	}

	for _, e := range v.Ledger {
		line := fmt.Sprintf("台账 %s by=%s/%s 多听=%v text=%q part=%s state=%s reason=%s change=%s purpose=%s status=%s via=%s 对=%s 采纳=%s item=%s",
			e.Kind, e.By, names[e.ByRound], e.Listening, e.Text, e.Part, e.State, e.Reason, e.Change, e.Purpose, e.Status, e.Via, describe[e.Ref], describe[e.Adopted], names[e.ItemID])
		if e.Message != nil {
			line += " 引用=" + e.Message.MessageID
		}
		if e.HandoffID != "" {
			line += fmt.Sprintf(" %s %s 来历=%s 补=%s 动作=%s", names[e.HandoffID], names[e.RunID], e.Origin, names[e.Recovers], e.Effect)
			if e.ExitCode != nil {
				line += fmt.Sprintf(" 退出码=%d", *e.ExitCode)
			}
		}
		if e.EffectiveBy != "" || e.Exchange != "" {
			line += " 生效=" + e.EffectiveBy + " 来回=" + e.Exchange
		}
		if e.Watch != nil {
			line += fmt.Sprintf(" 值守=%s/%s/%d/%d", e.Watch.State, e.Watch.PauseReason, e.Watch.DailyLimit, e.Watch.StreakLimit)
		}
		if e.Kind == "outbound" && latest[e.ItemID] != e.Seq {
			corrected = append(corrected, line)
			continue
		}
		lines = append(lines, line)
	}
	slices.Sort(lines) // 执行体和 Stand 同时在写，谁先谁后不算数
	if r.Requester == nil {
		w.t.Fatalf("事项缺了发起人：%+v", r)
	}
	brief := ""
	if r.Brief != nil {
		brief = fmt.Sprintf("%q 出自 %s", r.Brief.Next, names[r.Brief.RoundItemID])
	}
	lines = append(lines, fmt.Sprintf("事项 归属=%v 发起人=%s/%s 目标=%q 进展=%q 下一步=%s 长期跟进=%v 成员=%v 已结束=%v 状态=%s 在等=%d 停住了=%d",
		r.OriginCCID != "" && r.OriginStandID != "", r.Requester.UserID, r.Requester.SourceMessageID, r.Goal, r.Progress, brief,
		r.Follow != nil, r.Members, r.ArchivedAt != nil, v.Status, len(v.Waiting), len(v.Stopped)))
	if h := v.Handoff; h != nil {
		lines = append(lines, fmt.Sprintf("最近一次交接 %s 开着=%v 原因=%s 没读的=%d", names[h.ID], h.Open, h.EndReason, len(h.Unread)))
		for _, run := range h.Runs {
			lines = append(lines, fmt.Sprintf("%s %s %s/%s 还会变=%v", names[run.ID], run.Origin, run.State, run.Outcome, run.Interim))
		}
	}
	for _, reply := range v.Replies {
		lines = append(lines, fmt.Sprintf("事项名下的回复 %s %s 过期=%q", names[reply.ItemID], reply.Status, reply.Stale))
	}
	return lines, corrected
}

// ledgerRows 是台账此刻的每一行；库还没建好就是空的。不带 round_item_id：上报引出的轮次建好之后
// 才补上这一列，正文不变。
func (w *c0World) ledgerRows() []string {
	if !slices.ContainsFunc(w.rows("sqlite_master"), func(row string) bool { return strings.Contains(row, "|mission_ledger|") }) {
		return nil
	}
	return w.rows("(SELECT mission_id, seq, kind, handoff_id, event_id, body_digest, data, created_at FROM mission_ledger)")
}

// H8：先不崩溃走一遍，记下这个剧本里的每一次提交；再逐个落库点，提交刚完就杀掉进程，重启后走完，
// 和不崩溃的那一遍对账。「已经发出、还没记下结果」不是一次提交，另外各来一次。
func TestC0Segment1Crash(t *testing.T) {
	t.Parallel()
	ref := newC0World(t)
	want, corrected := ref.outcome(ref.crashScenario())
	if ref.crashes != 0 || len(corrected) != 0 {
		t.Fatalf("对照的一遍不该有崩溃和更正：%d %v", ref.crashes, corrected)
	}
	points := ref.commits()
	for _, kind := range []string{"question", "answer", "pending", "dismissed", "followup", "outbound", "state_changed", "follow_changed", "members_changed"} {
		if !slices.ContainsFunc(points, func(p string) bool { return strings.Contains(p, "mission_ledger("+kind+")") }) {
			t.Fatalf("剧本没有走到台账的 %s", kind)
		}
	}
	// 会话扫描游标写几次取决于轮询碰上的时刻，每次都覆盖同一个键，只在第一次崩溃。
	all := len(points)
	points = slices.DeleteFunc(points, func(p string) bool {
		return strings.Contains(p, "ConversationScanCursor") && !strings.HasSuffix(p, " #1")
	})
	commits := len(points)
	points = append(points, "发送之后 c1", "发送之后 c2")

	var mu sync.Mutex
	seen := make([]string, len(points))
	t.Run("points", func(t *testing.T) {
		for i, point := range points {
			t.Run(fmt.Sprintf("%02d", i+1), func(t *testing.T) {
				t.Parallel()
				w := newC0World(t)
				if i < commits {
					w.crashAt(point)
				} else {
					w.crashAfterSend = strings.Fields(point)[1]
				}
				got, corrected := w.outcome(w.crashScenario())
				if w.crashes != 1 {
					t.Fatalf("没有在这里崩溃：%s\n%s", point, strings.Join(w.commits(), "\n"))
				}
				if !slices.Equal(got, want) {
					t.Fatalf("在这里崩溃之后对不上：%s\n补做：%v\n%s", point, w.repairs, c0Diff(want, got))
				}
				mu.Lock()
				defer mu.Unlock()
				seen[i] = fmt.Sprintf("%02d %s\n   补做：%v 更正：%d", i+1, point, w.repairs, len(corrected))
			})
		}
	})
	t.Logf("一遍 %d 次提交，在其中 %d 次之后和 2 次发送之后崩溃：\n%s", all, commits, strings.Join(seen, "\n"))
}
