package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// continuityFixture 是一个对话、一条只认「@我」的接管 CC、一台假 dws 和一只可拨的时钟。
type continuityFixture struct {
	t      *testing.T
	e      *Engine
	sub    dingconfig.SubscriptionConfig
	cc     CCRule
	calls  string
	offset time.Duration
	turn   string // 当前轮次的凭证
	rounds int
	act    func(itemID string) // 真跑起来的轮次里 Stand 做什么，默认提交一条回复
}

func newContinuityFixture(t *testing.T) *continuityFixture {
	t.Helper()
	f := &continuityFixture{t: t, calls: filepath.Join(t.TempDir(), "calls")}
	f.act = func(itemID string) {
		_, _ = f.e.InternalReply(context.Background(), itemID, "收到，按这个来。", false, nil)
	}
	f.e, f.sub = newRoundTestEngine(t, &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
		if itemID := extractTestItemID(prompt, f.e); itemID != "" {
			f.act(itemID)
		}
		return "已处理"
	}}}})
	f.e.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, f.calls), "discover_profiles": false})
	f.e.SetSelfInfo(&platformapi.SelfInfo{Name: "我", UserID: "me"})
	f.setClock(0)
	ws, err := tree.New(f.e.runtimeConfigSnapshot().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	stand, err := ws.CreateStand("", "跟进", "")
	if err != nil {
		t.Fatal(err)
	}
	f.cc = CCRule{ID: "cc_origin", StandID: stand.ID, Folder: "跟进", Takeover: true,
		Source: CCSource{Kind: CCSourceConversation, Ref: f.sub.ID},
		When:   CCWhen{TriggerScope: dingconfig.TriggerScopeAll, TriggerKeywords: []string{"@我"}}}
	f.putCC()
	f.e.SetWorkspace(ws)
	return f
}

func (f *continuityFixture) putCC() {
	f.t.Helper()
	if err := normalizeCC(&f.cc); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.e.store.PutCC(f.cc, time.Now()); err != nil {
		f.t.Fatal(err)
	}
	f.e.reloadCCs()
}

func (f *continuityFixture) setClock(offset time.Duration) {
	f.offset = offset
	f.e.store.mu.Lock()
	defer f.e.store.mu.Unlock()
	f.e.store.db.clock = func() time.Time { return time.Now().Add(offset) }
}

func (f *continuityFixture) days(n int) { f.setClock(f.offset + time.Duration(n)*24*time.Hour) }

func (f *continuityFixture) msg(id, user, text string) platformapi.Message {
	return platformapi.Message{Platform: "dingtalkdws", ID: id, OpenMessageID: id, Sender: "用户 " + user, SenderUserID: user,
		Content: text, CreateTimeUnixMilli: time.Now().Add(f.offset).UnixMilli()}
}

// round 摆出一个正在跑的轮次；listening 不为空时它是多听引出的。
func (f *continuityFixture) round(listening []string, messages ...platformapi.Message) *InboxItem {
	f.t.Helper()
	f.rounds++
	item := newRoundItem(f.sub, messages, nil)
	item.ID = fmt.Sprintf("round-%d", f.rounds)
	item.Status = StatusProcessing
	item.CCID, item.StandID = f.cc.ID, f.cc.StandID
	for _, m := range messages {
		item.TriggeredMessageIDs = append(item.TriggeredMessageIDs, m.ID)
	}
	if listening != nil {
		item.Listen = &MissionListen{UserID: messages[0].SenderUserID, MissionIDs: listening, At: f.e.store.missionNow().UnixMilli()}
	}
	if err := f.e.store.UpsertItem(item); err != nil {
		f.t.Fatal(err)
	}
	f.turn = installMissionTestTurn(f.t, f.e, f.sub.ID, item.ID)
	return item
}

func (f *continuityFixture) command(op string, req MissionRecordRequest, owner bool) (any, error) {
	turn := f.turn
	if owner {
		turn = ""
	} else {
		req.ProxySubscriptionID = f.sub.ID
	}
	return f.e.MissionRecordCommand(context.Background(), op, req, turn, owner)
}

func (f *continuityFixture) stand(op string, req MissionRecordRequest) MissionCommandResult {
	f.t.Helper()
	return f.result(op, req, false)
}

func (f *continuityFixture) owner(op string, req MissionRecordRequest) MissionCommandResult {
	f.t.Helper()
	return f.result(op, req, true)
}

func (f *continuityFixture) result(op string, req MissionRecordRequest, owner bool) MissionCommandResult {
	f.t.Helper()
	value, err := f.command(op, req, owner)
	if err != nil {
		f.t.Fatalf("%s: %v", op, err)
	}
	result, _ := value.(MissionCommandResult) // update、archive、reopen 返回的是记录
	return result
}

// refused 断言命令被拒、台账一条没多。
func (f *continuityFixture) refused(op string, req MissionRecordRequest, owner bool, reason string) {
	f.t.Helper()
	before := f.rows()
	if _, err := f.command(op, req, owner); err == nil || err.Error() != reason {
		f.t.Fatalf("%s = %v, want %s", op, err, reason)
	}
	if after := f.rows(); after != before {
		f.t.Fatalf("refused %s wrote to the database", op)
	}
}

func (f *continuityFixture) start(goal string, message platformapi.Message) MissionRecord {
	f.t.Helper()
	f.round(nil, message)
	value, err := f.command("start", MissionRecordRequest{Goal: &goal}, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return value.(MissionRecord)
}

func (f *continuityFixture) expect(id, text string) int64 {
	f.t.Helper()
	return f.stand("expect", MissionRecordRequest{ID: id, Text: text, WaitFor: &MissionWaitFor{Who: missionWaitRequester}}).Seq
}

func (f *continuityFixture) follow(id string, on bool) {
	f.t.Helper()
	f.owner("follow", MissionRecordRequest{ID: id, On: &on})
}

func (f *continuityFixture) read(id string) (*MissionRecord, missionLedger) {
	f.t.Helper()
	m, err := f.e.store.missionWithLedger(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return &m.record, m.ledger
}

func (f *continuityFixture) view(id string) *MissionView {
	f.t.Helper()
	m, err := f.e.store.missionWithLedger(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	view, err := f.e.missionView(context.Background(), m, false, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return view
}

func (f *continuityFixture) count(id, kind string) int {
	f.t.Helper()
	_, ledger := f.read(id)
	n := 0
	for i := range ledger {
		if ledger[i].Kind == kind {
			n++
		}
	}
	return n
}

// rows 是事项层的两张表逐行的内容。
func (f *continuityFixture) rows() string {
	f.t.Helper()
	var out strings.Builder
	f.e.store.mu.Lock()
	defer f.e.store.mu.Unlock()
	for _, query := range []string{"SELECT id||data FROM mission_records ORDER BY id", "SELECT mission_id||'/'||seq||kind||data||created_at FROM mission_ledger ORDER BY mission_id,seq"} {
		rows, err := f.e.store.db.db.Query(query)
		if err != nil {
			f.t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				f.t.Fatal(err)
			}
			out.WriteString(line + "\n")
		}
		if err := rows.Err(); err != nil {
			f.t.Fatal(err)
		}
		_ = rows.Close()
	}
	return out.String()
}

func (f *continuityFixture) listeners(user string) []string {
	f.t.Helper()
	groups, err := f.e.store.missionsListeningTo(context.Background(), f.sub.ID, missionEndpointRef(f.sub), f.msg("probe", user, "说一句"))
	if err != nil {
		f.t.Fatal(err)
	}
	var ids []string
	for _, group := range groups {
		ids = append(ids, group.missionIDs...)
	}
	return ids
}

func (f *continuityFixture) sends() int {
	data, _ := os.ReadFile(f.calls)
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "message send") || strings.Contains(line, "message reply") {
			n++
		}
	}
	return n
}

func TestMissionListeningFollowsSwitchConditionAndLastRecord(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	if got := f.listeners("amy"); len(got) != 0 {
		t.Fatalf("a mission with no condition must not listen: %v", got)
	}
	if v := f.view(r.ID); len(v.Stopped) != 0 || v.Status != missionStatusStand {
		t.Fatalf("a mission with no condition has nothing stopped: %+v", v)
	}
	f.expect(r.ID, "给出样例")
	if got := f.listeners("amy"); !slices.Equal(got, []string{r.ID}) {
		t.Fatalf("an unmet condition should listen: %v", got)
	}

	// 没开长期跟进：过了 7 天就不听，只有本人再听才接上；拨时钟本身不写任何东西。
	before := f.rows()
	f.days(6)
	if len(f.listeners("amy")) != 1 {
		t.Fatal("still inside the window")
	}
	f.days(2)
	if v := f.view(r.ID); len(f.listeners("amy")) != 0 || !slices.Contains(v.Marks, missionMarkListenStopped) || len(v.Stopped) != 1 || v.Status != missionStatusWaiting {
		t.Fatalf("listening should have stopped on day 8: %+v", v)
	}
	if f.rows() != before {
		t.Fatal("moving the clock wrote to the database")
	}
	f.owner("note", MissionRecordRequest{ID: r.ID, Text: "再听 7 天"})
	if v := f.view(r.ID); len(f.listeners("amy")) != 1 || slices.Contains(v.Marks, missionMarkListenStopped) {
		t.Fatalf("an owner note should restart listening: %+v", v)
	}

	// 开着长期跟进：没有条件也听，隔多久都听；到了提醒天数只多一行提示。
	f.owner("expect", MissionRecordRequest{ID: r.ID, Drop: 1})
	f.follow(r.ID, true)
	before = f.rows()
	for _, days := range []int{8, 22} {
		f.days(days)
		v := f.view(r.ID)
		if len(f.listeners("amy")) != 1 || !slices.Contains(v.Marks, missionMarkNoProgress) || !slices.Contains(v.Marks, missionMarkFollow) || len(v.Stopped) != 1 {
			t.Fatalf("after %d more days: listening %v, view %+v", days, f.listeners("amy"), v)
		}
	}
	if f.rows() != before {
		t.Fatal("being without progress wrote to the database")
	}
	f.owner("note", MissionRecordRequest{ID: r.ID, Text: "知道了"})
	if v := f.view(r.ID); slices.Contains(v.Marks, missionMarkNoProgress) {
		t.Fatalf("an owner note should restart the count: %v", v.Marks)
	}

	// 关掉：从这一刻起再算 7 天，前提是还有没满足的条件。
	f.round([]string{r.ID}, f.msg("m2", "amy", "样例周五给"))
	f.expect(r.ID, "周五给样例")
	f.days(30)
	f.follow(r.ID, false)
	if len(f.listeners("amy")) != 1 {
		t.Fatal("switching follow off should start the 7-day window, not end listening")
	}
	f.days(8)
	if len(f.listeners("amy")) != 0 {
		t.Fatal("the window after switching off should run out")
	}
}

func TestMissionFollowReminderDays(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	on := true
	for _, days := range []int{-1, 366} {
		f.refused("follow", MissionRecordRequest{ID: r.ID, On: &on, ReminderDays: days}, true, "invalid reminder days")
	}
	f.follow(r.ID, true)
	record, _ := f.read(r.ID)
	since := record.Follow.Since
	if record.Follow.ReminderDays != missionDefaultReminderDays {
		t.Fatalf("default reminder = %d", record.Follow.ReminderDays)
	}
	if got := f.owner("follow", MissionRecordRequest{ID: r.ID, On: &on}); got.Status != "unchanged" {
		t.Fatalf("same setting twice = %+v", got)
	}
	f.days(3)
	f.owner("follow", MissionRecordRequest{ID: r.ID, On: &on, ReminderDays: 14})
	record, _ = f.read(r.ID)
	if record.Follow.ReminderDays != 14 || !record.Follow.Since.Equal(since) {
		t.Fatalf("changing the reminder must keep since: %+v", record.Follow)
	}
	f.days(13)
	if slices.Contains(f.view(r.ID).Marks, missionMarkNoProgress) {
		t.Fatal("reminded before the chosen day")
	}
	f.days(1)
	if !slices.Contains(f.view(r.ID).Marks, missionMarkNoProgress) {
		t.Fatal("not reminded on the chosen day")
	}
}

func TestMissionEndProposal(t *testing.T) {
	f := newContinuityFixture(t)
	oneOff := f.start("一次性的事", f.msg("m0", "amy", "@我 查一下"))
	f.stand("archive", MissionRecordRequest{ID: oneOff.ID, Reason: "done"})
	if record, ledger := f.read(oneOff.ID); record.ArchivedAt == nil || ledger.last().State != missionStateArchived || ledger.last().Reason != "done" || ledger.last().By != missionByStand {
		t.Fatalf("a one-off mission should be ended by the Stand: %+v %+v", record, ledger)
	}
	f.stand("reopen", MissionRecordRequest{ID: oneOff.ID})

	r := f.start("长期的事", f.msg("m1", "amy", "@我 长期跟一下"))
	f.refused("archive", MissionRecordRequest{ID: r.ID, Reason: "whatever"}, false, "invalid archive reason")
	f.follow(r.ID, true)
	first := f.stand("archive", MissionRecordRequest{ID: r.ID, Reason: "done"})
	if first.Status != "accepted" || first.Reason != "end_proposed" {
		t.Fatalf("proposal = %+v", first)
	}
	f.round(nil, f.msg("m2", "amy", "@我 就这样吧"))
	if again := f.stand("archive", MissionRecordRequest{ID: r.ID}); again != first {
		t.Fatalf("a second proposal should return the open one: %+v vs %+v", again, first)
	}
	record, ledger := f.read(r.ID)
	proposal := ledger.endProposal()
	if record.ArchivedAt != nil || record.Follow == nil || f.count(r.ID, missionKindPending) != 1 || proposal.Message == nil || proposal.Message.MessageID != "m1" {
		t.Fatalf("a proposal must not end the mission: %+v %+v", record, ledger)
	}
	// 没有超时：隔多久都还在，也不会自己结束。
	f.days(200)
	if v := f.view(r.ID); !slices.ContainsFunc(v.Stopped, func(s MissionStopped) bool {
		return s.Kind == "结束提议" && s.Seq == first.Seq && s.Round == proposal.ByRound
	}) {
		t.Fatalf("the proposal should be listed with its round: %+v", v.Stopped)
	}
	f.owner("settle", MissionRecordRequest{ID: r.ID, Seq: first.Seq, Change: "dismiss"})
	f.refused("settle", MissionRecordRequest{ID: r.ID, Seq: first.Seq, Change: "adopt"}, true, "pending_settled")
	second := f.stand("archive", MissionRecordRequest{ID: r.ID})
	if second.Seq <= first.Seq {
		t.Fatalf("after a refusal a new proposal is a new record: %+v", second)
	}
	f.owner("settle", MissionRecordRequest{ID: r.ID, Seq: second.Seq, Change: "adopt"})
	if record, ledger := f.read(r.ID); record.ArchivedAt == nil || record.Follow != nil || ledger.last().Ref != second.Seq || ledger.last().By != missionByOwner {
		t.Fatalf("adopting should end the mission and drop follow: %+v %+v", record, ledger.last())
	}
	if len(f.listeners("amy")) != 0 {
		t.Fatal("an ended mission must not listen")
	}

	f.owner("reopen", MissionRecordRequest{ID: r.ID})
	if record, ledger := f.read(r.ID); record.ArchivedAt != nil || record.Follow != nil || ledger.endProposal() != nil {
		t.Fatalf("reopening must not restore follow or an old proposal: %+v", record)
	}
}

func TestMissionEndedMissionRefusesWrites(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	seq := f.expect(r.ID, "给出样例")
	f.owner("archive", MissionRecordRequest{ID: r.ID, Reason: "cancelled"})
	f.round(nil, f.msg("m2", "amy", "@我 样例来了"))
	on := true
	for op, req := range map[string]MissionRecordRequest{
		"note":   {ID: r.ID, Text: "x"},
		"expect": {ID: r.ID, Text: "x", WaitFor: &MissionWaitFor{Who: missionWaitRequester}},
		"answer": {ID: r.ID, Question: seq, MessageID: "m2"},
	} {
		f.refused(op, req, false, "mission_archived")
	}
	f.refused("follow", MissionRecordRequest{ID: r.ID, On: &on}, true, "mission_archived")
}

func TestMissionNoteAppendsAndUpdateKeepsEveryVersion(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	first := f.stand("note", MissionRecordRequest{ID: r.ID, Text: "对方给了口径", MessageID: "m1"})
	if replay := f.stand("note", MissionRecordRequest{ID: r.ID, Text: "对方给了口径", MessageID: "m1"}); replay.Seq != first.Seq {
		t.Fatalf("the same note in the same round should be one record: %+v", replay)
	}
	f.stand("note", MissionRecordRequest{ID: r.ID, Text: "另一条"})
	f.refused("note", MissionRecordRequest{ID: r.ID, Text: "x", MessageID: "history"}, false, "message_not_in_round")
	f.refused("note", MissionRecordRequest{ID: r.ID, Text: "  "}, false, "mission text is required")
	f.refused("note", MissionRecordRequest{ID: r.ID, Text: strings.Repeat("长", missionNoteMaxRunes+1)}, false, "mission note is too long")
	if n := f.count(r.ID, missionKindFollowup); n != 2 {
		t.Fatalf("followups = %d", n)
	}

	write := func(progress, agreed string) {
		f.stand("update", MissionRecordRequest{ID: r.ID, Progress: &progress, Brief: &MissionBriefRequest{Agreed: &agreed}})
	}
	write("第一版", "用下划线")
	write("第二版", "用下划线") // 没变的那部分不再抄
	record, ledger := f.read(r.ID)
	var copies []string
	for i := range ledger {
		if ledger[i].Part != "" {
			copies = append(copies, ledger[i].Part+"="+ledger[i].Text)
		}
	}
	if !slices.Equal(copies, []string{"progress=第一版", "agreed=用下划线", "progress=第二版"}) || record.Progress != "第二版" {
		t.Fatalf("copies = %v, progress = %q", copies, record.Progress)
	}
	if record.Brief.LedgerSeq != ledger.last().Seq || record.Brief.By != missionByStand || record.Brief.Next != "" {
		t.Fatalf("brief = %+v", record.Brief)
	}
	if v := f.view(r.ID); v.Summary.Stale != "" || v.Summary.Next != missionUnwritten || v.Summary.Blocked.Written != missionUnwritten {
		t.Fatalf("the copies an update makes itself must not mark it stale: %+v", v.Summary)
	}
	f.stand("note", MissionRecordRequest{ID: r.ID, Text: "写完摘要以后的事"})
	if v := f.view(r.ID); !strings.Contains(v.Summary.Stale, "1 条跟进记录") {
		t.Fatalf("stale = %q", v.Summary.Stale)
	}
	long := strings.Repeat("长", missionSummaryMaxRunes+1)
	f.refused("update", MissionRecordRequest{ID: r.ID, Brief: &MissionBriefRequest{Next: &long}}, false, "mission brief is too long")
}

// 摘要里读出来的部分没有入口可写：请求里带了就整条拒绝。
func TestMissionUpdateRejectsReadOnlySummaryParts(t *testing.T) {
	for _, body := range []string{
		`{"id":"x","brief":{"feedback":"对方说好了"}}`,
		`{"id":"x","brief":{"ledger_seq":9}}`,
		`{"id":"x","feedback":{"text":"对方说好了"}}`,
		`{"id":"x","brief":{"blocked":{"read":["没有阻塞"]}}}`,
	} {
		var req MissionRecordRequest
		r := httptest.NewRequest(http.MethodPost, "/api/internal/mission/update", strings.NewReader(body))
		if err := decodeMissionInternalJSON(httptest.NewRecorder(), r, &req); err == nil {
			t.Fatalf("accepted %s as %+v", body, req)
		}
	}
}

func TestMissionConditionsLimitDropAndNeverExpire(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	wait := func(who, user string) *MissionWaitFor {
		return &MissionWaitFor{Who: who, MissionPerson: MissionPerson{UserID: user}}
	}
	for reason, req := range map[string]MissionRecordRequest{
		"invalid wait_for":         {ID: r.ID, Text: "x", WaitFor: wait("somebody", "")},
		"member_not_found":         {ID: r.ID, Text: "x", WaitFor: wait(missionWaitMember, "bob")},
		"mission text is required": {ID: r.ID, WaitFor: wait(missionWaitRequester, "")},
	} {
		f.refused("expect", req, false, reason)
	}
	ownerSeq := f.owner("expect", MissionRecordRequest{ID: r.ID, Text: "等排期", WaitFor: wait(missionWaitExternal, "")}).Seq
	first := f.expect(r.ID, "条件一")
	if again := f.expect(r.ID, "条件一"); again != first {
		t.Fatalf("replayed expect = %d, want %d", again, first)
	}
	f.expect(r.ID, "条件二")
	f.expect(r.ID, "条件三")
	f.refused("expect", MissionRecordRequest{ID: r.ID, Text: "条件四", WaitFor: wait(missionWaitRequester, "")}, false, "throttled")
	f.owner("expect", MissionRecordRequest{ID: r.ID, Text: "本人再加一条", WaitFor: wait(missionWaitOwner, "")})

	f.refused("expect", MissionRecordRequest{ID: r.ID, Drop: ownerSeq}, false, "condition_not_own")
	f.refused("expect", MissionRecordRequest{ID: r.ID, Drop: 999}, false, "question_not_found")
	if got := f.stand("expect", MissionRecordRequest{ID: r.ID, Drop: first}); got.Status != "dismissed" {
		t.Fatalf("drop = %+v", got)
	}
	f.expect(r.ID, "条件四") // 撤掉一条就腾出一个名额
	f.owner("expect", MissionRecordRequest{ID: r.ID, Drop: ownerSeq})

	f.days(400)
	if _, ledger := f.read(r.ID); len(ledger.openConditions()) != 4 {
		t.Fatalf("conditions must not expire: %d open", len(ledger.openConditions()))
	}
	if f.view(r.ID).Status != missionStatusWaiting {
		t.Fatal("status should still say it is waiting")
	}
	if n := len(f.e.store.ListInbox()); n != 1 {
		t.Fatalf("creating conditions started rounds: %d", n)
	}
}

func TestMissionAnswerRefusals(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	seq := f.expect(r.ID, "给出样例")
	answer := func(message string) MissionRecordRequest {
		return MissionRecordRequest{ID: r.ID, Question: seq, MessageID: message}
	}
	f.refused("answer", answer("m1"), false, "condition_same_round")
	f.refused("answer", MissionRecordRequest{ID: r.ID, Question: seq, SelfAnswer: true}, false, "condition_self_answer")

	// 换一轮再把当初那句话带进来，照样不能拿来满足它。
	f.round([]string{r.ID}, f.msg("m1", "amy", "@我 帮我定一下命名"), f.msg("m2", "amy", "样例放好了"), f.msg("m3", "bob", "样例放好了"))
	f.refused("answer", answer("m1"), false, "condition_same_round")
	f.refused("answer", answer("elsewhere"), false, "message_not_in_round")
	f.refused("answer", answer("m3"), false, "answer_needs_unsure")
	f.refused("answer", MissionRecordRequest{ID: r.ID, Question: 999, MessageID: "m2"}, false, "question_not_found")

	first := f.stand("answer", answer("m2"))
	if first.Status != "answered" {
		t.Fatalf("answer = %+v", first)
	}
	if replay := f.stand("answer", answer("m2")); replay != first {
		t.Fatalf("replay = %+v, want %+v", replay, first)
	}
	f.round([]string{r.ID}, f.msg("m4", "amy", "再说一遍，放好了"))
	f.refused("answer", answer("m4"), false, "already_answered")
	f.refused("satisfy", MissionRecordRequest{ID: r.ID, Question: seq}, true, "already_answered")
	if n := f.count(r.ID, missionKindAnswer); n != 1 {
		t.Fatalf("answers = %d", n)
	}
}

func TestMissionCandidatesWaitForTheOwner(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	f.owner("members", MissionRecordRequest{ID: r.ID, Change: "add", Person: &MissionPerson{UserID: "bob", Name: "乙"}})
	seq := f.expect(r.ID, "给出样例")
	f.round([]string{r.ID}, f.msg("m2", "bob", "样例好了"), f.msg("m3", "carol", "我也觉得好了"), f.msg("m4", "amy", "应该是吧"))
	answer := func(message string, unsure bool) MissionRecordRequest {
		return MissionRecordRequest{ID: r.ID, Question: seq, MessageID: message, Unsure: unsure}
	}
	f.refused("answer", answer("m2", false), false, "answer_needs_unsure") // 关注成员说的也不能直接算
	bob := f.stand("answer", answer("m2", true))
	carol := f.stand("answer", answer("m3", true))
	if bob.Status != "pending" || carol.Status != "pending" || bob.Reason != "unsure" {
		t.Fatalf("candidates = %+v %+v", bob, carol)
	}
	if v := f.view(r.ID); v.Status != missionStatusWaiting || len(v.Waiting) != 1 || len(v.Waiting[0].Candidates) != 2 {
		t.Fatalf("candidates must not satisfy the condition: %+v", v)
	}
	f.owner("settle", MissionRecordRequest{ID: r.ID, Seq: carol.Seq, Change: "dismiss"})
	if replay := f.stand("answer", answer("m3", true)); replay.Status != "dismissed" || replay.Seq != carol.Seq {
		t.Fatalf("a refused candidate must stay refused: %+v", replay)
	}
	f.owner("settle", MissionRecordRequest{ID: r.ID, Seq: bob.Seq, Change: "adopt"})
	_, ledger := f.read(r.ID)
	got := ledger.condition(seq).answer
	if got == nil || got.Adopted != bob.Seq || got.By != missionByOwner || got.Message.UserID != "bob" {
		t.Fatalf("adopted answer = %+v", got)
	}
	if replay := f.stand("answer", answer("m2", true)); replay.Status != "answered" {
		t.Fatalf("an adopted candidate reads as answered: %+v", replay)
	}
	f.refused("settle", MissionRecordRequest{ID: r.ID, Seq: bob.Seq, Change: "adopt"}, true, "pending_settled")

	f.owner("retract", MissionRecordRequest{ID: r.ID, Question: seq})
	if v := f.view(r.ID); v.Status != missionStatusWaiting {
		t.Fatalf("retracting should reopen the condition: %+v", v)
	}
	f.refused("retract", MissionRecordRequest{ID: r.ID, Question: seq}, true, "not_answered")
	if v := f.owner("satisfy", MissionRecordRequest{ID: r.ID, Question: seq}); v.Status != "answered" {
		t.Fatalf("satisfy = %+v", v)
	}
}

// 同一个人名下有几件事都在等他：他一句话说不清是哪件，直接指认也只记成候选。
func TestMissionAnswerIsPendingWhenSeveralMissionsWait(t *testing.T) {
	f := newContinuityFixture(t)
	a := f.start("第一件", f.msg("m1", "amy", "@我 第一件"))
	seqA := f.expect(a.ID, "给出样例")
	b := f.start("第二件", f.msg("m2", "amy", "@我 第二件"))
	seqB := f.expect(b.ID, "确认排期")
	f.round([]string{a.ID, b.ID}, f.msg("m3", "amy", "好了"))
	got := f.stand("answer", MissionRecordRequest{ID: a.ID, Question: seqA, MessageID: "m3"})
	if got.Status != "pending" || got.Reason != "several_missions_waiting" {
		t.Fatalf("answer = %+v", got)
	}
	f.owner("archive", MissionRecordRequest{ID: a.ID})
	f.round([]string{b.ID}, f.msg("m4", "amy", "排期定了"))
	if got := f.stand("answer", MissionRecordRequest{ID: b.ID, Question: seqB, MessageID: "m4"}); got.Status != "answered" {
		t.Fatalf("only one mission is waiting now: %+v", got)
	}
}

func TestMissionMembersAndRequesterChange(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	seq := f.expect(r.ID, "给出样例")
	add := func(user string) MissionRecordRequest {
		return MissionRecordRequest{ID: r.ID, Change: "add", Person: &MissionPerson{UserID: user, Name: "名字"}}
	}
	f.refused("members", MissionRecordRequest{ID: r.ID, Change: "add", Person: &MissionPerson{Name: "只有名字"}}, true, "user_id_required")
	if len(f.listeners("u0")) != 0 {
		t.Fatal("a non-member must not be heard")
	}
	for i := range missionMaxMembers {
		f.owner("members", add(fmt.Sprintf("u%d", i)))
	}
	if got := f.owner("members", add("u0")); got.Status != "unchanged" {
		t.Fatalf("adding twice = %+v", got)
	}
	f.refused("members", add("u9"), true, "too_many_members")
	if len(f.listeners("u0")) != 1 {
		t.Fatal("a member should be heard")
	}
	f.owner("members", MissionRecordRequest{ID: r.ID, Change: "remove", Person: &MissionPerson{UserID: "u0"}})
	if len(f.listeners("u0")) != 0 {
		t.Fatal("a removed member must not be heard")
	}

	f.owner("requester", MissionRecordRequest{ID: r.ID, Person: &MissionPerson{UserID: "bob", Name: "乙"}})
	if len(f.listeners("amy")) != 0 || len(f.listeners("bob")) != 1 {
		t.Fatal("listening should move to the new requester")
	}
	f.round([]string{r.ID}, f.msg("m2", "amy", "样例好了"), f.msg("m3", "bob", "样例好了"))
	f.refused("answer", MissionRecordRequest{ID: r.ID, Question: seq, MessageID: "m2"}, false, "answer_needs_unsure")
	if got := f.stand("answer", MissionRecordRequest{ID: r.ID, Question: seq, MessageID: "m3"}); got.Status != "answered" {
		t.Fatalf("the new requester's words count: %+v", got)
	}
}

// 只给本人的操作：带轮次身份的请求在接口的检查点上就被拒，绕过接口直接进引擎也一样。
func TestMissionOwnerOperationsRefuseAgentTurns(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	f.owner("follow", MissionRecordRequest{ID: r.ID, On: boolPtr(true)})
	f.stand("archive", MissionRecordRequest{ID: r.ID})
	seq := f.expect(r.ID, "给出样例")
	server := &Server{engine: f.e, config: f.e.cfg, clients: map[chan sseMessage]bool{}}
	requests := map[string]MissionRecordRequest{
		"follow":    {On: boolPtr(false)},
		"members":   {Change: "add", Person: &MissionPerson{UserID: "bob"}},
		"requester": {Person: &MissionPerson{UserID: "bob"}},
		"settle":    {Seq: 2, Change: "adopt"},
		"satisfy":   {Question: seq},
		"retract":   {Question: seq},
		"instruct":  {Text: "接着做"},
		"rehandoff": {},
		"code":      {},
		"release":   {},
		"watch":     {Change: "on"},
	}
	if len(requests) != len(missionOwnerOperations) {
		t.Fatalf("cover every owner operation: %d of %d", len(requests), len(missionOwnerOperations))
	}
	for op, req := range requests {
		req.ID, req.ProxySubscriptionID = r.ID, f.sub.ID
		f.refused(op, req, false, "owner_required")
		body, _ := json.Marshal(req)
		for _, path := range []string{"/api/internal/mission/" + op, "/api/missions/" + r.ID + "/" + op} {
			before := f.rows()
			http1 := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
			http1.Header.Set(ProxyTurnCapabilityHeader, f.turn)
			http1.Header.Set(ProxySubscriptionHeader, f.sub.ID)
			rr := httptest.NewRecorder()
			server.Handler().ServeHTTP(rr, http1)
			if rr.Code != http.StatusForbidden || f.rows() != before {
				t.Fatalf("%s with an agent identity = %d %s", path, rr.Code, rr.Body.String())
			}
		}
	}
	if _, err := f.command("start", MissionRecordRequest{Goal: stringPointer("x"), CCID: f.cc.ID}, false); err == nil || err.Error() != "owner_required" {
		t.Fatalf("a Stand must not choose the origin CC: %v", err)
	}
}

func TestMissionBelongsToItsOriginCC(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	if r.OriginCCID != f.cc.ID || r.OriginStandID != f.cc.StandID || r.Requester.UserID != "amy" || r.Requester.SourceMessageID != "m1" {
		t.Fatalf("origin = %+v", r)
	}
	// 同一个对话里另一条 CC 名下的事，由本人直接建在它那里。
	side := f.cc
	side.ID, side.Takeover, side.Folder = "cc_side", false, "旁听"
	if err := normalizeCC(&side); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.store.PutCC(side, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.e.reloadCCs()
	source := f.msg("m0", "amy", "@我 另一件")
	if _, err := f.e.store.AppendMessagesPersisted(f.sub.ID, []platformapi.Message{source}); err != nil {
		t.Fatal(err)
	}
	value, err := f.command("start", MissionRecordRequest{Goal: stringPointer("旁边那条 CC 的事"), Context: stringPointer("背景只给它看"), CCID: side.ID, SourceMessageID: "m0"}, true)
	if err != nil {
		t.Fatal(err)
	}
	r = value.(MissionRecord)
	if r.OriginCCID != side.ID || r.Requester.UserID != "amy" {
		t.Fatalf("owner-created mission = %+v", r)
	}
	f.owner("note", MissionRecordRequest{ID: r.ID, Text: "只给来源 CC 看"})
	item := f.round(nil, f.msg("m2", "amy", "@我 又一句"))
	for op, req := range map[string]MissionRecordRequest{
		"update":  {ID: r.ID, Progress: stringPointer("x")},
		"note":    {ID: r.ID, Text: "x"},
		"expect":  {ID: r.ID, Text: "x", WaitFor: &MissionWaitFor{Who: missionWaitRequester}},
		"answer":  {ID: r.ID, Question: 1, MessageID: "m2"},
		"archive": {ID: r.ID},
		"reopen":  {ID: r.ID},
	} {
		f.refused(op, req, false, "mission_cc_required")
	}
	value, err = f.command("show", MissionRecordRequest{ID: r.ID}, false)
	if err != nil {
		t.Fatal(err)
	}
	shown := value.(MissionRecordDetail)
	if shown.Continuity != nil || shown.Record.Goal != r.Goal || shown.Record.Requester.UserID != "amy" || shown.Record.Requester.Source.Content != "" {
		t.Fatalf("another CC sees too much: %+v", shown)
	}
	entries, _, err := f.e.missionTurnEntries(context.Background(), f.sub.ID, missionEndpointRef(f.sub), f.e.store.ItemSnapshot(item.ID))
	if err != nil || len(entries) != 2 || entries[0].View == nil || entries[1].Note != missionNotYours || entries[1].View != nil || entries[1].Context != "" {
		t.Fatalf("another CC's turn = %+v, %v", entries, err)
	}
}

func TestMissionRequesterComesFromTheTrigger(t *testing.T) {
	f := newContinuityFixture(t)
	f.round(nil, f.msg("m1", "amy", "@我 第一句"), f.msg("m2", "bob", "@我 第二句"))
	goal := func(text string, message string) MissionRecordRequest {
		return MissionRecordRequest{Goal: &text, SourceMessageID: message}
	}
	value, err := f.command("start", goal("说不清是谁的", ""), false)
	if err != nil {
		t.Fatal(err)
	}
	unnamed := value.(MissionRecord)
	if unnamed.Requester != nil {
		t.Fatalf("with several triggers the requester stays empty: %+v", unnamed.Requester)
	}
	f.follow(unnamed.ID, true)
	if len(f.listeners("amy")) != 0 || len(f.listeners("bob")) != 0 {
		t.Fatal("nobody is heard until the owner names the requester")
	}
	f.refused("expect", MissionRecordRequest{ID: unnamed.ID, Text: "x", WaitFor: &MissionWaitFor{Who: missionWaitRequester}}, false, "requester_missing")
	if _, err := f.command("start", goal("指错了", "history"), false); err == nil || err.Error() != "message_not_in_round" {
		t.Fatalf("a message outside the round cannot be the source: %v", err)
	}
	first, err := f.command("start", goal("第一件", "m2"), false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.command("start", goal("第二件", "m2"), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := second.(MissionRecord); got.Requester.UserID != "bob" || len(got.SameMessageMissions) != 1 || got.SameMessageMissions[0].ID != first.(MissionRecord).ID {
		t.Fatalf("the second mission from one message should name the first: %+v", got)
	}
}

// 已经在用的库没有这几张表，也不升版本号：打开时补上，事项照旧，再打开一次不写库。
func TestMissionLedgerTablesAddedToAnExistingDatabase(t *testing.T) {
	for _, missing := range []string{
		"DROP TABLE mission_ledger; DROP TABLE mission_handoffs; DROP TABLE execution_grants",
		"DROP TABLE mission_handoffs; DROP TABLE execution_grants",
	} {
		f := newContinuityFixture(t)
		m := f.start("导出加币种列", f.msg("m1", "amy", "@我 导出加一列币种"))
		dir := f.e.store.dataDir
		if _, err := f.e.store.db.db.Exec(missing); err != nil {
			t.Fatal(err)
		}
		if err := f.e.store.Close(); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			s, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.missionWithLedger(context.Background(), m.ID)
			if err != nil || got.record.Goal != m.Goal {
				t.Fatalf("mission after reopening = %+v, %v", got.record, err)
			}
			if grant, err := s.ExecutionGrant(context.Background(), f.cc.ID); err != nil || grant != nil {
				t.Fatalf("grant after reopening = %+v, %v", grant, err)
			}
			if v, _, err := s.db.metaGet(metaSchemaVersion); err != nil || v != sqliteSchemaVersion {
				t.Fatalf("version %q, %v", v, err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}
