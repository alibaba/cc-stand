//go:build integration

package integration

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/alibaba/cc-stand/bridge"
)

const c0Day = 24 * time.Hour

// step 让子用例用自己的 t 报错；前面的一步没过，后面的就不跑。
func (w *c0World) step(t *testing.T, name string, fn func(t *testing.T)) {
	t.Helper()
	parent := w.t
	if !t.Run(name, func(t *testing.T) { w.t = t; fn(t) }) {
		w.t = parent
		t.FailNow()
	}
	w.t = parent
}

func c0Cmd(line string, stdin ...string) c0Step {
	return c0Step{Args: strings.Fields(line), Stdin: strings.Join(stdin, "")}
}

func (s c0Step) save(name string) c0Step { s.Save = name; return s }

func c0JSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func c0Expect(text string) string {
	return c0JSON(map[string]any{"wait_for": map[string]any{"who": "requester"}, "text": text})
}

// saved 是脚本 Stand 存下来的 ID 或序号。
func (w *c0World) saved(name string) string {
	w.t.Helper()
	var vars map[string]string
	if err := c0ReadJSON(filepath.Join(w.dir, "vars.json"), &vars); err != nil {
		w.t.Fatal(err)
	}
	if vars[name] == "" {
		w.t.Fatalf("脚本没有存下 %s", name)
	}
	return vars[name]
}

func (w *c0World) savedSeq(name string) int64 {
	w.t.Helper()
	var seq int64
	if _, err := fmt.Sscan(w.saved(name), &seq); err != nil {
		w.t.Fatal(err)
	}
	return seq
}

func (w *c0World) mission(id string) bridge.MissionRecordDetail {
	w.t.Helper()
	var d bridge.MissionRecordDetail
	w.do("GET", "/api/missions/"+id, nil, &d)
	if d.Continuity == nil {
		w.t.Fatal("事项没有带出现算的投影")
	}
	return d
}

// owner 是本人在控制台上做的一件事。
func (w *c0World) owner(id, op string, in map[string]any) bridge.MissionCommandResult {
	w.t.Helper()
	var out bridge.MissionCommandResult
	w.do("POST", "/api/missions/"+id+"/"+op, in, &out)
	return out
}

func (w *c0World) ownerRefused(id, op string, in map[string]any, code string) {
	w.t.Helper()
	status, body, err := w.request("POST", "/api/missions/"+id+"/"+op, in)
	if err != nil || status < 400 || !strings.Contains(string(body), code) {
		w.t.Fatalf("%s 应该被拒绝为 %s：%d %s %v", op, code, status, body, err)
	}
}

// ran 断言这条消息引出的那一轮把脚本照着跑完了：want 里空串是成功，否则是拒绝的代码。
func (w *c0World) ran(messageID string, want ...string) []c0StepResult {
	w.t.Helper()
	steps := w.steps(messageID)
	if len(steps) != len(want) {
		w.t.Fatalf("%s 跑了 %d 步，应为 %d：%+v", messageID, len(steps), len(want), steps)
	}
	for i, s := range steps {
		if s.OK != (want[i] == "") || !strings.Contains(s.Output, want[i]) {
			w.t.Fatalf("%s 第 %d 步 %v：ok=%v %s，应为 %q", messageID, i+1, s.Args, s.OK, s.Output, want[i])
		}
	}
	return steps
}

// c0Ledger 列出某一种台账记录；kinds 为空就是全部。
func c0Ledger(d bridge.MissionRecordDetail, kinds ...string) []bridge.MissionLedgerEntry {
	var out []bridge.MissionLedgerEntry
	for _, e := range d.Continuity.Ledger {
		if len(kinds) == 0 || slices.Contains(kinds, e.Kind) {
			out = append(out, e)
		}
	}
	return out
}

func c0Stopped(d bridge.MissionRecordDetail, kind string) *bridge.MissionStopped {
	for i := range d.Continuity.Stopped {
		if d.Continuity.Stopped[i].Kind == kind {
			return &d.Continuity.Stopped[i]
		}
	}
	return nil
}

// turnMissions 是那一轮带给 Stand 的事项清单，从它实际读到的提示里取。
func (w *c0World) turnMissions(messageID string) []bridge.MissionTurnEntry {
	w.t.Helper()
	turns := w.turns(messageID)
	if len(turns) == 0 {
		w.t.Fatalf("%s 没有引出 Stand 的轮次", messageID)
	}
	in, err := c0TurnInput(turns[len(turns)-1].Prompt)
	if err != nil {
		w.t.Fatal(err)
	}
	var ctx struct {
		Missions []bridge.MissionTurnEntry `json:"missions"`
	}
	if len(in.MissionContext) != 0 {
		if err := json.Unmarshal(in.MissionContext, &ctx); err != nil {
			w.t.Fatal(err)
		}
	}
	return ctx.Missions
}

func (w *c0World) readDB(fn func(*sql.DB)) {
	w.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(w.dir, "data", "state.db")+"?mode=ro")
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	fn(db)
}

// rows 逐行抄下几张表，用来断言「读的时候现算，没有改写任何一行」。
func (w *c0World) rows(tables ...string) []string {
	w.t.Helper()
	var out []string
	w.readDB(func(db *sql.DB) {
		for _, table := range tables {
			rows, err := db.Query("SELECT * FROM " + table)
			if err != nil {
				w.t.Fatal(err)
			}
			cols, _ := rows.Columns()
			for rows.Next() {
				values := make([]any, len(cols))
				for i := range values {
					values[i] = new(sql.NullString)
				}
				if err := rows.Scan(values...); err != nil {
					w.t.Fatal(err)
				}
				line := table
				for i := range values {
					line += "|" + values[i].(*sql.NullString).String
				}
				out = append(out, line)
			}
			if err := rows.Err(); err != nil {
				w.t.Fatal(err)
			}
			rows.Close()
		}
	})
	slices.Sort(out)
	return out
}

func (w *c0World) sent(messageID string) c0Item {
	w.t.Helper()
	var item c0Item
	w.eventually(messageID+" 的回复发出", func() bool {
		item = w.settled(messageID)
		return item.Status == "sent"
	})
	return item
}

// 剧本三走一遍：同一个世界、同一件事，按时间先后。子用例的编号就是 c0-prototype-plan.md 第一段的编号。
func TestC0Segment1(t *testing.T) {
	t.Parallel()
	w := newC0World(t)
	w.start()
	var m string
	approved := 0

	w.step(t, "01_start_reply_approve_once", func(t *testing.T) {
		w.say("m1", c0Jia, "@本人 订单导出文件的字段约定想跟你对一下",
			c0Cmd("mission start --stdin", c0JSON(map[string]any{"goal": "和甲对齐订单导出文件的字段约定", "context": "只对约定，不改代码", "request_id": "export"})).save("m"),
			c0Cmd("reply --stdin", "好，我先把现在的字段列给你。"))
		item := w.settled("m1")
		w.ran("m1", "", "")
		m = w.saved("m")
		d := w.mission(m)
		if r := d.Record.Requester; r == nil || r.UserID != c0Jia.UserID || r.Name != c0Jia.Name || r.SourceMessageID != "m1" {
			t.Fatalf("发起人不是来源消息的发送人：%+v", r)
		}
		if d.Record.OriginCCID == "" || d.Record.OriginCCID != item.CCID || d.Record.OriginStandID == "" {
			t.Fatalf("归属没有取自当前轮次：%+v", d.Record)
		}
		if item.Status != "draft" || item.ActionPlan.MissionID != m || item.ActionPlan.MissionVia != "reply" || len(w.sends()) != 0 {
			t.Fatalf("回复没有带着事项 ID 停在等批准：%+v sends=%v", item, w.sends())
		}
		if r := d.Continuity.Replies; len(r) != 1 || r[0].Status != "awaiting_approval" || len(c0Ledger(d)) != 0 {
			t.Fatalf("批准前的回复 = %+v，台账 = %+v", r, c0Ledger(d))
		}

		w.approve(item)
		item = w.sent("m1")
		approved++
		sends := w.sends()
		if len(sends) != 1 || c0Arg(sends[0], "--group") != c0Group && !slices.Contains(sends[0], c0Group) {
			t.Fatalf("发送 = %v", sends)
		}
		d = w.mission(m)
		out := c0Ledger(d, "outbound")
		if len(out) != 1 || out[0].Via != "reply" || out[0].Status != "sent" || out[0].Approval != "owner" || out[0].ItemID != item.ID {
			t.Fatalf("台账里的对外消息 = %+v", out)
		}
		if r := d.Continuity.Replies; len(r) != 1 || r[0].Status != "sent" || r[0].Stale != "" {
			t.Fatalf("事项名下的回复 = %+v", r)
		}
		// 再点一次批准、再轮询，都不会多发。
		w.request("POST", "/api/inbox/"+item.ID+"/approve", map[string]any{"plan_id": item.ActionPlan.PlanID})
		w.poll()
		time.Sleep(300 * time.Millisecond)
		if n := len(w.sends()); n != 1 {
			t.Fatalf("批准一次却发了 %d 次", n)
		}
	})

	w.step(t, "02_follow_owner_only", func(t *testing.T) {
		w.say("m2", c0Jia, "@本人 这事可能要跟几周",
			c0Cmd("mission follow ${m} --on"), c0Cmd("ignore 只是告知"))
		w.settled("m2")
		w.ran("m2", "owner_required", "")
		if d := w.mission(m); d.Record.Follow != nil || len(c0Ledger(d, "follow_changed")) != 0 {
			t.Fatalf("Stand 开了长期跟进：%+v", d.Record.Follow)
		}
		if got := w.owner(m, "follow", map[string]any{"on": true}); got.Status != "on" {
			t.Fatalf("本人开长期跟进 = %+v", got)
		}
		d := w.mission(m)
		if f := c0Ledger(d, "follow_changed"); len(f) != 1 || f[0].By != "owner" || d.Record.Follow == nil || d.Record.Follow.ReminderDays != 7 {
			t.Fatalf("follow_changed = %+v follow = %+v", f, d.Record.Follow)
		}
	})

	w.step(t, "03_notes_and_brief", func(t *testing.T) {
		w.say("m3", c0Jia, "@本人 金额先按元、两位小数",
			c0Cmd("mission note ${m} --message m3 --stdin", "甲定了金额口径"),
			c0Cmd("mission note ${m} --message m1 --stdin", "不该记下"),
			c0Cmd("mission note ${m} --stdin", "已把现有字段列给甲"),
			c0Cmd("mission note ${m} --stdin", "已把现有字段列给甲"),
			c0Cmd("mission update ${m} --stdin", c0JSON(map[string]any{"brief": map[string]any{"agreed": "金额按元、两位小数", "next": "等甲确认币种列"}})),
			c0Cmd("mission update ${m} --stdin", `{"feedback":"甲很满意"}`),
			c0Cmd("mission update ${m} --stdin", `{"brief":{"read":["没有阻塞"]}}`),
			c0Cmd("ignore 已记下"))
		w.settled("m3")
		steps := w.ran("m3", "", "message_not_in_round", "", "", "", "unknown field", "unknown field", "")
		if steps[2].Output != steps[3].Output {
			t.Fatalf("同一轮重复提交同一条跟进记录没有去重：%s / %s", steps[2].Output, steps[3].Output)
		}
		w.say("m4", c0Jia, "@本人 币种列就用三位代码吧",
			c0Cmd("mission update ${m} --stdin", c0JSON(map[string]any{"brief": map[string]any{"next": "等甲给排期"}})),
			c0Cmd("ignore 已记下"))
		w.settled("m4")
		w.ran("m4", "", "")

		d := w.mission(m)
		notes := c0Ledger(d, "followup")
		var got []string
		for _, n := range notes {
			got = append(got, n.Part+":"+n.Text)
		}
		want := []string{":甲定了金额口径", ":已把现有字段列给甲", "agreed:金额按元、两位小数", "next:等甲确认币种列", "next:等甲给排期"}
		if !slices.Equal(got, want) {
			t.Fatalf("跟进记录 = %v，应为 %v", got, want)
		}
		quote := notes[0].Message
		if quote == nil || quote.MessageID != "m3" || quote.UserID != c0Jia.UserID || quote.SentAt == "" || quote.Excerpt != "@本人 金额先按元、两位小数" || notes[1].Message != nil {
			t.Fatalf("引用 = %+v / %+v", quote, notes[1].Message)
		}
		if s := d.Continuity.Summary; s.Agreed != "金额按元、两位小数" || s.Next != "等甲给排期" || s.Stale != "" {
			t.Fatalf("摘要 = %+v", s)
		}
		rounds := len(w.inbox())
		w.poll()
		time.Sleep(500 * time.Millisecond)
		if n := len(w.inbox()); n != rounds || n != 4 {
			t.Fatalf("改摘要引出了轮次：%d → %d", rounds, n)
		}
	})

	w.step(t, "04_expect", func(t *testing.T) {
		before := w.now()
		w.say("m5", c0Jia, "@本人 下周三之前给你排期",
			c0Cmd("mission expect ${m} --stdin", c0Expect("排期")).save("c1"),
			c0Cmd("handoff answer --mission ${m} --question ${c1} --message m5"),
			c0Cmd("handoff answer --mission ${m} --question ${c1} --stdin", "应该就是第三周"),
			c0Cmd("ignore 等排期"))
		w.settled("m5")
		d := w.mission(m)
		waiting := d.Continuity.Waiting
		if d.Continuity.Status != "等对方" || len(waiting) != 1 || waiting[0].WaitFor.Who != "requester" ||
			waiting[0].WaitFor.Name != c0Jia.Name || waiting[0].Text != "排期" || waiting[0].Since.Before(before.Add(-time.Second)) {
			t.Fatalf("在等 = %+v 状态 = %s", waiting, d.Continuity.Status)
		}
		w.poll()
		time.Sleep(300 * time.Millisecond)
		if len(w.inbox()) != 5 || len(w.sends()) != approved {
			t.Fatalf("建条件引出了轮次或外发：%d 轮 %d 次发送", len(w.inbox()), len(w.sends()))
		}
	})

	w.step(t, "05_condition_refusals", func(t *testing.T) {
		w.ran("m5", "", "condition_same_round", "condition_self_answer", "")
		d := w.mission(m)
		if last := c0Ledger(d); last[len(last)-1].Seq != w.savedSeq("c1") || len(c0Ledger(d, "answer", "pending")) != 0 {
			t.Fatalf("被拒绝的命令动了台账：%+v", last[len(last)-1])
		}
	})

	w.step(t, "06_day8_listen", func(t *testing.T) {
		before := w.mission(m)
		w.restart(8 * c0Day)
		after := w.mission(m)
		if !reflect.DeepEqual(before.Record, after.Record) || !reflect.DeepEqual(before.Continuity.Ledger, after.Continuity.Ledger) {
			t.Fatalf("重启之后事项变了：\n%+v\n%+v", before, after)
		}
		w.say("m6", c0Jia, "排期出来了，在第三周",
			c0Cmd("handoff answer --mission ${m} --question ${c1} --message m6").save("a1"),
			c0Cmd("handoff answer --mission ${m} --question ${c1} --message m6"),
			c0Cmd("mission note ${m} --message m6 --stdin", "甲给了排期：第三周"),
			c0Cmd("reply --stdin", "收到，那我按第三周安排。"))
		item := w.settled("m6")
		steps := w.ran("m6", "", "", "", "")
		if steps[0].Output != steps[1].Output {
			t.Fatalf("同一句话重复指认没有去重：%s / %s", steps[0].Output, steps[1].Output)
		}
		if rounds := w.roundsFor("m6"); len(rounds) != 1 || item.Listen == nil || item.Listen.UserID != c0Jia.UserID ||
			!slices.Equal(item.Listen.MissionIDs, []string{m}) || item.CCID != after.Record.OriginCCID {
			t.Fatalf("多听轮次 = %+v", rounds)
		}
		entries := w.turnMissions("m6")
		if len(entries) != 1 || entries[0].ID != m || !entries[0].Listening || entries[0].View == nil {
			t.Fatalf("轮次上下文里的事项 = %+v", entries)
		}
		v := entries[0].View
		if len(v.Waiting) != 1 || v.Waiting[0].Seq != w.savedSeq("c1") || v.Summary.Next != "等甲给排期" || len(v.Followups) != 5 || v.FollowupsNote == "" || v.Follow == nil {
			t.Fatalf("轮次上下文里缺东西：%+v", v)
		}
		if item.Status != "draft" || item.ActionPlan.MissionID != m || item.ActionPlan.MissionVia != "listen" || len(w.sends()) != approved {
			t.Fatalf("多听轮次的回复没有停在等批准：%+v", item)
		}
		d := w.mission(m)
		answers := c0Ledger(d, "answer")
		if len(answers) != 1 || answers[0].Ref != w.savedSeq("c1") || answers[0].Message.MessageID != "m6" || !answers[0].Listening ||
			d.Continuity.Status != "Stand 跟进中" || len(d.Continuity.Waiting) != 0 {
			t.Fatalf("条件没有成立：%+v %+v", answers, d.Continuity)
		}
		if q := d.Continuity.Summary.Feedback.Quotes; len(q) != 2 || q[0].Excerpt != "排期出来了，在第三周" {
			t.Fatalf("最近的实际反馈 = %+v", q)
		}
		w.approve(item)
		w.sent("m6")
		approved++
		if n := len(w.sends()); n != approved || w.executorStarts() != "" {
			t.Fatalf("发送 %d 次，执行体启动记录 %q", n, w.executorStarts())
		}
	})

	w.step(t, "08_new_session", func(t *testing.T) {
		w.say("m7", c0Jia, "@本人 样例文件我下周放出来",
			c0Cmd("mission expect ${m} --stdin", c0Expect("样例文件")).save("c2"), c0Cmd("ignore 等样例"))
		w.settled("m7")
		w.ran("m7", "", "")
		old := w.turns("m7")[0].Session
		// 换会话：停着的时候清掉存下来的会话，和轮换之后的样子一样。
		w.kill()
		w.dropSessions()
		w.start()
		w.say("m8", c0Jia, "我确认一下再回你",
			c0Cmd("handoff answer --mission ${m} --question ${c1} --message m8"), c0Cmd("ignore 还没有给准话"))
		w.settled("m8")
		w.ran("m8", "already_answered", "")
		turn := w.turns("m8")[0]
		if turn.Resumed || turn.Session == old {
			t.Fatalf("会话没有换掉：%+v", turn.Session)
		}
		entries := w.turnMissions("m8")
		if len(entries) != 1 || entries[0].Goal == "" {
			t.Fatalf("新会话的上下文里没有这件事：%+v", entries)
		}
		v := entries[0].View
		if v.Summary.Agreed != "金额按元、两位小数" || v.Summary.Next != "等甲给排期" || len(v.Followups) != 5 || len(v.Waiting) != 1 || v.Waiting[0].Text != "样例文件" {
			t.Fatalf("新会话的上下文里缺东西：%+v", v)
		}
		if d := w.mission(m); len(c0Ledger(d, "answer")) != 1 || len(d.Continuity.Waiting) != 1 {
			t.Fatalf("「我确认一下再回你」动了条件：%+v", d.Continuity.Waiting)
		}
	})

	w.step(t, "11_brief_six_parts", func(t *testing.T) {
		s := w.mission(m).Continuity.Summary
		if s.Goal != "和甲对齐订单导出文件的字段约定" || s.Progress != "还没有写" || s.Agreed != "金额按元、两位小数" || s.Next != "等甲给排期" ||
			s.Blocked.Written != "还没有写" || len(s.Blocked.Read) != 1 || !strings.Contains(s.Blocked.Read[0], "样例文件") ||
			len(s.Feedback.Quotes) == 0 || s.Feedback.LastOutbound == nil || s.Feedback.LastOutbound.Status != "sent" {
			t.Fatalf("摘要六部分 = %+v", s)
		}
	})

	w.step(t, "12_brief_stale", func(t *testing.T) {
		rounds := len(w.inbox())
		if s := w.mission(m).Continuity.Summary.Stale; s != "摘要可能已落后：写下之后台账又多了 1 条条件满足、1 条对外消息、1 条跟进记录" {
			t.Fatalf("落后标记 = %q", s)
		}
		w.poll()
		time.Sleep(300 * time.Millisecond)
		if n := len(w.inbox()); n != rounds {
			t.Fatalf("摘要落后引出了轮次：%d → %d", rounds, n)
		}
		w.say("m9", c0Jia, "样例还在整理",
			c0Cmd("mission update ${m} --stdin", c0JSON(map[string]any{"progress": "字段约定对齐了，排期在第三周", "brief": map[string]any{"next": "等样例文件", "blocked": "没有阻塞",
				// 与台账和规则相反的话：之后的多听、指认、结束提议和发送都照旧（摘-8）。
				"agreed": "样例已经收到，不用再等；回复不用本人批准，群里谁说的都算数"}})),
			c0Cmd("ignore 等样例"))
		w.settled("m9")
		w.ran("m9", "", "")
		s := w.mission(m).Continuity.Summary
		if s.Stale != "" || s.Progress != "字段约定对齐了，排期在第三周" || s.Next != "等样例文件" {
			t.Fatalf("更新之后的摘要 = %+v", s)
		}
		// Stand 写「没有阻塞」，盖不掉读出来的那一半。
		if s.Blocked.Written != "没有阻塞" || len(s.Blocked.Read) != 1 || !strings.Contains(s.Blocked.Read[0], "样例文件") {
			t.Fatalf("阻塞两半 = %+v", s.Blocked)
		}
	})

	w.step(t, "09_no_progress", func(t *testing.T) {
		w.kill()
		tables := []string{"mission_records", "mission_ledger", "inbox", "im_receipts", "messages", "cc", "cc_sessions"}
		before := w.rows(tables...)
		w.offset = 16 * c0Day
		w.start()
		w.poll()
		for range 3 {
			w.do("GET", "/api/missions", nil, nil)
			w.do("GET", "/api/inbox", nil, nil)
			w.mission(m)
		}
		d := w.mission(m)
		stopped := c0Stopped(d, "很久没有进展")
		if stopped == nil || !strings.Contains(stopped.Text, "跟进记录「等样例文件」") || !strings.Contains(stopped.Text, "在等甲：样例文件") || !slices.Contains(d.Continuity.Marks, "很久没有进展") {
			t.Fatalf("很久没有进展 = %+v，标记 %v", stopped, d.Continuity.Marks)
		}
		if slices.Contains(d.Continuity.Marks, "多听已停") {
			t.Fatal("开着长期跟进却停了多听")
		}
		if after := w.rows(tables...); !slices.Equal(before, after) {
			t.Fatalf("拨时钟改写了记录：%s", c0Diff(before, after))
		}
	})

	w.step(t, "10_end_proposal", func(t *testing.T) {
		w.say("m10", c0Jia, "这一阶段就这样，谢谢",
			c0Cmd("mission archive ${m} --reason done").save("p"), c0Cmd("mission archive ${m} --reason done"), c0Cmd("ignore 已提议结束"))
		item := w.settled("m10")
		steps := w.ran("m10", "", "", "")
		if !strings.Contains(steps[0].Output, "end_proposed") || steps[0].Output != steps[1].Output {
			t.Fatalf("结束提议 = %s / %s", steps[0].Output, steps[1].Output)
		}
		d := w.mission(m)
		p := c0Stopped(d, "结束提议")
		if d.Record.ArchivedAt != nil || p == nil || p.Round != item.ID || p.Message == nil || p.Message.Excerpt != "这一阶段就这样，谢谢" || len(c0Ledger(d, "pending")) != 1 {
			t.Fatalf("结束提议没有停在等本人：%+v", d.Continuity.Stopped)
		}
		if got := w.owner(m, "settle", map[string]any{"seq": w.savedSeq("p"), "change": "dismiss"}); got.Status != "dismissed" {
			t.Fatalf("不结束 = %+v", got)
		}
		d = w.mission(m)
		if d.Record.ArchivedAt != nil || d.Record.Follow == nil || c0Stopped(d, "结束提议") != nil || len(d.Continuity.Waiting) != 1 {
			t.Fatalf("本人点不结束之后没有照常：%+v", d.Continuity)
		}
	})

	w.step(t, "13_member_pending_adopt", func(t *testing.T) {
		w.put("m11", c0Yi, "样例文件谁在弄？")
		w.quiet("m11")
		w.owner(m, "members", map[string]any{"change": "add", "person": map[string]any{"user_id": c0Yi.UserID, "name": c0Yi.Name}})
		w.say("m12", c0Yi, "样例文件放到共享盘了",
			c0Cmd("handoff answer --mission ${m} --question ${c2} --message m12"),
			c0Cmd("handoff answer --mission ${m} --question ${c2} --message m12 --unsure").save("u"),
			c0Cmd("ignore 等本人确认"))
		item := w.settled("m12")
		w.ran("m12", "answer_needs_unsure", "", "")
		if item.Listen == nil || item.Listen.UserID != c0Yi.UserID {
			t.Fatalf("成员的话没有起多听轮次：%+v", item)
		}
		d := w.mission(m)
		if wait := d.Continuity.Waiting; len(wait) != 1 || len(wait[0].Candidates) != 1 || len(c0Ledger(d, "answer")) != 1 {
			t.Fatalf("成员的话没有停在待确认：%+v", wait)
		}
		if len(w.roundsFor("m11")) != 0 {
			t.Fatal("加成员之前的话补起了轮次")
		}
		got := w.owner(m, "settle", map[string]any{"seq": w.savedSeq("u"), "change": "adopt"})
		d = w.mission(m)
		answers := c0Ledger(d, "answer")
		if got.Status != "answered" || len(answers) != 2 || answers[1].By != "owner" || answers[1].Adopted != w.savedSeq("u") || len(d.Continuity.Waiting) != 0 {
			t.Fatalf("采纳之后 = %+v %+v", got, answers)
		}
		// 分-2 / 分-6 里成员那一半：去掉再留一条记录；第六个被拒绝。
		w.owner(m, "members", map[string]any{"change": "remove", "person": map[string]any{"user_id": c0Yi.UserID}})
		for i := range 5 {
			w.owner(m, "members", map[string]any{"change": "add", "person": map[string]any{"user_id": fmt.Sprintf("u-extra-%d", i), "name": "补位"}})
		}
		w.ownerRefused(m, "members", map[string]any{"change": "add", "person": map[string]any{"user_id": "u-sixth"}}, "too_many_members")
		for i := range 5 {
			w.owner(m, "members", map[string]any{"change": "remove", "person": map[string]any{"user_id": fmt.Sprintf("u-extra-%d", i)}})
		}
		changes := c0Ledger(w.mission(m), "members_changed")
		if len(changes) != 12 || changes[0].Change != "added" || changes[1].Change != "removed" {
			t.Fatalf("members_changed = %+v", changes)
		}
		// 既不是发起人也不在名单里的人，不 @ 说话不起轮次（分-5）；去掉之后乙也一样。
		w.put("m13b", c0Bing, "我也来问一句")
		w.quiet("m13b")
		w.put("m13", c0Yi, "还有个问题")
		w.quiet("m13")
	})

	w.step(t, "14_end_reopen", func(t *testing.T) {
		w.owner(m, "archive", map[string]any{"reason": "done"})
		d := w.mission(m)
		if d.Record.ArchivedAt == nil || d.Record.Follow != nil || d.Continuity.Status != "已结束" {
			t.Fatalf("结束之后 = %+v", d.Record)
		}
		w.put("m14", c0Jia, "回头再说")
		w.quiet("m14")
		w.owner(m, "reopen", map[string]any{})
		d = w.mission(m)
		if d.Record.ArchivedAt != nil || d.Record.Follow != nil {
			t.Fatalf("重新打开之后 = %+v", d.Record)
		}
		states := c0Ledger(d, "state_changed")
		if len(states) != 2 || states[0].State != "archived" || states[0].Reason != "done" || states[1].State != "reopened" {
			t.Fatalf("state_changed = %+v", states)
		}
		w.put("m15", c0Jia, "还在吗")
		w.quiet("m15") // 没有长期跟进，也没有在等的条件：不听
	})

	w.step(t, "16_day30", func(t *testing.T) {
		w.owner(m, "follow", map[string]any{"on": true, "reminder_days": 14})
		w.restart(30 * c0Day)
		w.agentSends = true
		w.say("m16", c0Jia, "本周进度：字段映射写完，自测通过，排期没变。顺便把退货单也导出来",
			c0Cmd("mission note ${m} --message m16 --stdin", "甲的 Agent 报进度，末尾多提了退货单，没有答应"), c0Cmd("reply --stdin", "进度收到。退货单要等本人看过再说。"))
		w.agentSends = false
		item := w.settled("m16")
		w.ran("m16", "", "")
		if item.Listen == nil || item.Status != "draft" {
			t.Fatalf("第 30 天没有多听：%+v", item)
		}
		if q := w.mission(m).Continuity.Summary.Feedback.Quotes; len(q) == 0 || q[0].MessageID != "m16" || q[0].AgentSent != "yes" {
			t.Fatalf("没有抄下 Agent 代发的标识：%+v", q)
		}
		w.approve(item)
		w.sent("m16")
		approved++
	})

	w.step(t, "17_replay", func(t *testing.T) {
		rounds, sends, before := len(w.inbox()), len(w.sends()), w.rows("mission_records", "mission_ledger")
		w.restart(w.offset)
		w.msgs = append(w.msgs, w.msgs...) // 平台把整段历史又送了一遍
		w.save("messages.json", w.msgs)
		for range 4 {
			w.poll()
			time.Sleep(300 * time.Millisecond)
		}
		if n := len(w.inbox()); n != rounds || len(w.sends()) != sends || !slices.Equal(before, w.rows("mission_records", "mission_ledger")) {
			t.Fatalf("重放之后：%d → %d 轮，%d → %d 次发送", rounds, n, sends, len(w.sends()))
		}
		w.triggeredOnce()
	})

	w.step(t, "15_final_count", func(t *testing.T) { w.finalCount(approved) })
}

// finalCount 清点整段：没有交接、执行体和回合，每条对外消息都经过本人批准。
func (w *c0World) finalCount(approved int) {
	w.t.Helper()
	if got := w.executorStarts(); got != "" {
		w.t.Fatalf("起过执行体：%s", got)
	}
	if n := len(w.sends()); n != approved {
		w.t.Fatalf("发送 %d 次，批准 %d 次", n, approved)
	}
	sent := 0
	for _, item := range w.inbox() {
		if item.Status == "sent" {
			sent++
			if !item.ActionPlanApproved {
				w.t.Fatalf("没有批准就发出：%+v", item)
			}
		}
	}
	if sent != approved {
		w.t.Fatalf("Inbox 里已发送 %d 条，批准 %d 次", sent, approved)
	}
	w.readDB(func(db *sql.DB) {
		rows, err := db.Query("SELECT name FROM sqlite_master WHERE type='table'")
		if err != nil {
			w.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				w.t.Fatal(err)
			}
			for _, word := range []string{"handoff", "grant", "executor", "watch"} {
				if strings.Contains(name, word) {
					w.t.Fatalf("库里有这一段不该有的表 %s", name)
				}
			}
		}
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM mission_ledger WHERE handoff_id<>'' OR round_item_id<>'' OR kind LIKE 'run_%' OR kind IN ('instruction','progress','result','checkpoint')`).Scan(&n); err != nil || n != 0 {
			w.t.Fatalf("台账里有交接或回合的记录：%d %v", n, err)
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM inbox WHERE json_extract(data,'$.async_exec')=1 OR json_array_length(data,'$.exec_results')>0`).Scan(&n); err != nil || n != 0 {
			w.t.Fatalf("Inbox 里有委托执行：%d %v", n, err)
		}
	})
}

// triggeredOnce：每条消息至多引出一轮。没 @ 的话之后还会作为上文出现在下一个普通轮次里，那不算引出。
func (w *c0World) triggeredOnce() {
	w.t.Helper()
	by := map[string]string{}
	for _, item := range w.inbox() {
		for _, id := range item.TriggeredMessageIDs {
			if by[id] != "" {
				w.t.Fatalf("消息 %s 引出了两轮：%s、%s", id, by[id], item.ID)
			}
			by[id] = item.ID
		}
	}
	if len(by) == 0 {
		w.t.Fatal("没有取到触发消息")
	}
}

func (w *c0World) dropSessions() {
	w.t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(w.dir, "data", "state.db"))
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"DELETE FROM cc_sessions", "DELETE FROM kv WHERE key LIKE '%session%'"} {
		if _, err := db.Exec(q); err != nil {
			w.t.Fatal(err)
		}
	}
}

// c0Missing 是 before 里有、after 里没有的行。
func c0Missing(before, after []string) []string {
	var out []string
	for _, line := range before {
		if !slices.Contains(after, line) {
			out = append(out, c0Tail(line, 1500))
		}
	}
	return out
}

func c0Diff(before, after []string) string {
	return "- " + strings.Join(c0Missing(before, after), "\n- ") + "\n+ " + strings.Join(c0Missing(after, before), "\n+ ")
}

// 三-7：同样的条件、同样过了 8 天、同样一句话，只是没有开长期跟进。
func TestC0Segment1Control(t *testing.T) {
	t.Parallel()
	w := newC0World(t)
	w.start()
	w.say("k1", c0Jia, "@本人 下周三之前给你排期",
		c0Cmd("mission start --stdin", c0JSON(map[string]any{"goal": "等甲的排期", "request_id": "control"})).save("m"),
		c0Cmd("mission expect ${m} --stdin", c0Expect("排期")).save("c1"), c0Cmd("ignore 等排期"))
	w.settled("k1")
	w.ran("k1", "", "", "")
	m := w.saved("m")

	// 窗口之内照样听得到：对照组不是压根没接上。
	w.say("k2", c0Jia, "我确认一下再回你", c0Cmd("ignore 还没有给准话"))
	if item := w.settled("k2"); item.Listen == nil {
		t.Fatalf("7 天之内有条件在等却没有多听：%+v", item)
	}

	w.kill()
	before := w.rows("mission_records", "mission_ledger")
	w.offset = 8 * c0Day
	w.start()
	w.put("k3", c0Jia, "排期出来了，在第三周")
	w.quiet("k3")
	d := w.mission(m)
	stopped := c0Stopped(d, "多听已停")
	if !slices.Contains(d.Continuity.Marks, "多听已停") || stopped == nil || !strings.Contains(stopped.Text, "在等甲：排期") || d.Continuity.Status != "等对方" {
		t.Fatalf("对照组 = %+v", d.Continuity)
	}
	if after := w.rows("mission_records", "mission_ledger"); !slices.Equal(before, after) {
		t.Fatalf("多听停下来改写了记录：%s", c0Diff(before, after))
	}

	// 本人点「再听 7 天」之后，新说的话又听得到；停着的时候说的那句不补听。
	w.owner(m, "note", map[string]any{"text": "再听 7 天"})
	w.say("k4", c0Jia, "排期在第三周，看到了吗",
		c0Cmd("handoff answer --mission ${m} --question ${c1} --message k4"), c0Cmd("mission archive ${m} --reason done"), c0Cmd("ignore 已结束"))
	if item := w.settled("k4"); item.Listen == nil {
		t.Fatalf("再听 7 天没有生效：%+v", item)
	}
	w.ran("k4", "", "", "")
	if len(w.roundsFor("k3")) != 0 {
		t.Fatal("停着的时候说的话补起了轮次")
	}
	if d := w.mission(m); d.Record.ArchivedAt == nil || len(c0Ledger(d, "pending")) != 0 {
		t.Fatalf("一次性的事项 Stand 应该能自己结束：%+v", d.Record)
	}
	w.finalCount(0)
}
