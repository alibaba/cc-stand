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
	first := true
	w.act(func() {
		if !slices.ContainsFunc(w.msgs, func(m c0Message) bool { return m.ID == id }) {
			if w.crashAfterSend == id {
				w.save("kill-after-send", id)
			}
			w.put(id, from, text, steps...)
		}
		repair := func(what string) {
			if !first {
				w.repairs = append(w.repairs, id+" "+what)
			}
		}
		defer func() { first = false }()
		w.poll()
		for range 6 {
			item := w.settled(id)
			unknown := len(item.ActionAttempts) != 0 && item.ActionAttempts[0].Status == "unknown"
			switch {
			case item.Status == "sent" || item.Status == "ignored":
				w.closed() // 收尾的提交也可能是安排好的崩溃点，要落在这一段里
				return
			case item.Status == "draft" && item.ActionPlan != nil:
				repair("批准")
				w.approve(item)
			case unknown:
				repair("核对")
				w.do("POST", "/api/inbox/"+item.ID+"/action-plan/reconcile", map[string]any{"executed": w.sentTimes(reply) > 0}, nil)
			case item.Status == "failed" && item.ActionPlan == nil:
				repair("重跑")
				w.do("POST", "/api/inbox/"+item.ID+"/reprocess", map[string]any{}, nil)
				time.Sleep(100 * time.Millisecond)
			default:
				w.t.Fatalf("%s 停在没有出路的状态：%+v", id, item)
			}
		}
		w.t.Fatalf("%s 的轮次走不到头：%+v", id, w.roundsFor(id))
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
	ensure := func(done func(bridge.MissionRecordDetail) bool, op string, in map[string]any) {
		w.t.Helper()
		w.act(func() {
			if !done(w.mission(m)) {
				w.owner(m, op, in)
			}
			if !done(w.mission(m)) {
				w.t.Fatalf("%s 没有生效", op)
			}
		})
	}
	has := func(kind string, match func(bridge.MissionLedgerEntry) bool) func(bridge.MissionRecordDetail) bool {
		return func(d bridge.MissionRecordDetail) bool { return slices.ContainsFunc(c0Ledger(d, kind), match) }
	}
	once := func(bridge.MissionLedgerEntry) bool { return true }

	ensure(has("follow_changed", once), "follow", map[string]any{"on": true})
	w.round("c2", c0Jia, "样例文件放到共享目录了，字段名用下划线", c0CrashReply2,
		c0Cmd("handoff answer --mission ${m} --question ${q1} --message c2"),
		c0Cmd("mission note ${m} --message c2 --stdin", "样例到了，字段名用下划线"),
		c0Cmd("reply --stdin", c0CrashReply2))
	w.round("c3", c0Jia, "那就先这样，排期定了我再说", "",
		c0Cmd("mission expect ${m} --stdin", c0Expect("排期")).save("q2"),
		c0Cmd("mission archive ${m} --reason done"),
		c0Cmd("ignore 不用回"))
	pending := func(purpose string) int64 {
		var seq int64
		w.act(func() {
			for _, e := range c0Ledger(w.mission(m), "pending") {
				if e.Purpose == purpose {
					seq = e.Seq
				}
			}
		})
		if seq == 0 {
			w.t.Fatalf("没有待本人定的 %s", purpose)
		}
		return seq
	}
	ensure(has("dismissed", once), "settle", map[string]any{"change": "dismiss", "seq": pending("archive")})
	ensure(has("members_changed", once), "members", map[string]any{"change": "add", "person": map[string]any{"user_id": c0Yi.UserID, "name": c0Yi.Name}})
	w.round("c4", c0Yi, "排期我知道，在第三周", "",
		c0Cmd("handoff answer --mission ${m} --question ${q2} --message c4 --unsure"),
		c0Cmd("ignore 等本人定"))
	candidate := pending("answer")
	ensure(has("answer", func(e bridge.MissionLedgerEntry) bool { return e.Adopted == candidate }), "settle", map[string]any{"change": "adopt", "seq": candidate})
	ensure(has("state_changed", func(e bridge.MissionLedgerEntry) bool { return e.State == "archived" }), "archive", map[string]any{"reason": "done"})
	ensure(has("state_changed", func(e bridge.MissionLedgerEntry) bool { return e.State == "reopened" }), "reopen", map[string]any{})
	w.act(func() { w.poll(); w.poll() })
	return m
}

// outcome 是走完之后要对的账，写成一行一条；轮次和事项的 ID、时间换成稳定的说法，对序号的引用换成
// 它指的那条记录。外发结果从「未知」核对成「已发送」会多一条台账记录，单独返回。
func (w *c0World) outcome(m string) (lines, corrected []string) {
	w.t.Helper()
	names := map[string]string{"": "-"}
	for _, item := range w.inbox() {
		if len(item.TriggeredMessageIDs) != 1 {
			w.t.Fatalf("轮次的触发消息不是一条：%+v", item)
		}
		name := "轮次(" + item.TriggeredMessageIDs[0] + ")"
		names[item.ID] = name
		line := fmt.Sprintf("%s %s 批准=%v", name, item.Status, item.ActionPlanApproved)
		if item.Listen != nil {
			line += fmt.Sprintf(" 多听=%s 听的就是这件事=%v", item.Listen.UserID, slices.Equal(item.Listen.MissionIDs, []string{m}))
		}
		if item.ActionPlan != nil {
			line += fmt.Sprintf(" 回复关联=%v/%s", item.ActionPlan.MissionID == m, item.ActionPlan.MissionVia)
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)

	d := w.mission(m)
	r, ledger := d.Record, d.Continuity.Ledger
	describe := map[int64]string{0: "-"}
	latest := map[string]int64{}
	for i, e := range ledger {
		if e.Seq != int64(i+1) {
			w.t.Fatalf("台账序号不连续：第 %d 条是 %d", i+1, e.Seq)
		}
		describe[e.Seq] = e.Kind + "/" + e.Purpose + e.Text + e.Status
		if e.Kind == "outbound" {
			latest[e.ItemID] = e.Seq
		}
	}
	for _, e := range ledger {
		line := fmt.Sprintf("台账 %s by=%s/%s 多听=%v text=%q part=%s state=%s reason=%s change=%s purpose=%s status=%s via=%s 对=%s 采纳=%s item=%s",
			e.Kind, e.By, names[e.ByRound], e.Listening, e.Text, e.Part, e.State, e.Reason, e.Change, e.Purpose, e.Status, e.Via, describe[e.Ref], describe[e.Adopted], names[e.ItemID])
		if e.Message != nil {
			line += " 引用=" + e.Message.MessageID
		}
		if e.Kind == "outbound" && latest[e.ItemID] != e.Seq {
			corrected = append(corrected, line)
			continue
		}
		lines = append(lines, line)
	}
	if r.Requester == nil || r.Brief == nil {
		w.t.Fatalf("事项缺了发起人或摘要：%+v", r)
	}
	lines = append(lines, fmt.Sprintf("事项 归属=%v 发起人=%s/%s 目标=%q 进展=%q 下一步=%q 摘要出自=%s 长期跟进=%v 成员=%v 已结束=%v 状态=%s 在等=%d 停住了=%d",
		r.OriginCCID != "" && r.OriginStandID != "", r.Requester.UserID, r.Requester.SourceMessageID, r.Goal, r.Progress, r.Brief.Next, names[r.Brief.RoundItemID],
		r.Follow != nil, r.Members, r.ArchivedAt != nil, d.Continuity.Status, len(d.Continuity.Waiting), len(d.Continuity.Stopped)))
	for _, reply := range d.Continuity.Replies {
		lines = append(lines, fmt.Sprintf("事项名下的回复 %s %s 过期=%q", names[reply.ItemID], reply.Status, reply.Stale))
	}
	for _, text := range []string{c0CrashReply1, c0CrashReply2} {
		lines = append(lines, fmt.Sprintf("发送 %q × %d", text, w.sentTimes(text)))
	}
	w.triggeredOnce()
	w.finalCount(2)
	return lines, corrected
}

// ledgerRows 是台账此刻的每一行；库还没建好就是空的。
func (w *c0World) ledgerRows() []string {
	if !slices.ContainsFunc(w.rows("sqlite_master"), func(row string) bool { return strings.Contains(row, "|mission_ledger|") }) {
		return nil
	}
	return w.rows("mission_ledger")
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
