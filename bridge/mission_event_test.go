package bridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// reporting 是开着值守、Stand 会把每条上报改写成一条回复的起点。
func reporting(t *testing.T) *handoffFixture {
	f := watchedHandoff(t)
	f.act = func(itemID string) {
		if _, err := f.e.InternalReply(context.Background(), itemID, "对方好，"+itemID, false, nil); err != nil {
			t.Error(err)
		}
	}
	return f
}

// eventRound 是台账某一条引出的那一轮。
func (f *handoffFixture) eventRound(seq int64) *InboxItem {
	f.t.Helper()
	_, ledger := f.read(f.id)
	item := f.e.store.ItemSnapshot(ledger.entry(seq).RoundItemID)
	if item == nil {
		f.t.Fatalf("report %d opened no round", seq)
	}
	return item
}

// approve 批准一轮的草稿并等它发出去。byOwner 为假表示批准的人证明不了是本人。
func (f *handoffFixture) approve(item *InboxItem, byOwner bool) {
	f.t.Helper()
	if err := f.e.ApproveExpected(withApprovalSource(context.Background(), byOwner), item.ID, item.ActionPlan.PlanID); err != nil {
		f.t.Fatal(err)
	}
	waitFor(f.t, roundTestTimeout, func() bool { return f.e.store.ItemSnapshot(item.ID).Status == StatusSent }, "delivery")
	f.settled(item.ID)
}

// 圈-3、圈-10：提问、进度、结果各起一轮，归来源 CC，回复 @ 发起人、引用当初那条消息，等批准才发。
// 三轮引用的是同一条消息、前后不到十分钟，不能被当成同一轮拦下来。
func TestMissionEventRounds(t *testing.T) {
	f := reporting(t)
	// 受理那一轮也引用着这条消息回过一句。
	f.act("round-1")
	f.approve(f.e.store.ItemSnapshot("round-1"), true)
	sent := f.sends()

	question := f.asks("币种列用三位字母代码还是数字代码？")
	round := f.eventRound(question)
	if round.Status != StatusDraft || round.CCID != f.cc.ID || round.StandID != f.cc.StandID || round.CCStacked || len(round.TriggeredMessageIDs) != 0 ||
		*round.MissionEvent != (MissionEvent{MissionID: f.id, HandoffID: f.handoff, Seq: question, Kind: missionKindQuestion}) {
		t.Fatalf("event round = %+v", round)
	}
	action := round.ActionPlan.Actions[0]
	if action.AnchorMessageID != "said-1" || round.ActionPlan.MissionID != f.id || round.ActionPlan.MissionVia != missionViaEvent {
		t.Fatalf("the reply should quote the request: %+v", action)
	}
	if f.sends() != sent {
		t.Fatal("sent without approval")
	}
	f.approve(round, true)
	// 同一条上报再交付一次，不多起一轮。
	ev, err := missionEventRow(f.id, f.sub.ID, question)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := f.e.handleMissionEvent(context.Background(), ev)
	if err != nil || outcome.Ref != round.ID || outcome.Value != nil {
		t.Fatalf("replayed event = %+v, %v", outcome, err)
	}

	f.answers(question, f.says("amy", "三位字母代码", platformapi.AgentSentYes))
	run := f.startRun()
	f.want("show", HandoffRequest{RunID: run}, "accepted", "")
	f.report(run, "progress", "第一段做完了")
	f.approve(f.eventRound(f.lastSeq(missionKindProgress)), true)
	f.report(run, "progress", "又动了一行")
	_, ledger := f.read(f.id)
	if last := ledger.last(); last.Kind != missionKindProgress || last.RoundItemID != "" {
		t.Fatalf("a throttled progress stays in the ledger only: %+v", last)
	}
	f.want("done", HandoffRequest{RunID: run, Text: "两段都做完了"}, "accepted", "")
	f.approve(f.eventRound(f.lastSeq(missionKindResult)), true)
	f.endRun(run, runExit)

	_, ledger = f.read(f.id)
	outbound := ledger.outbound()
	if f.sends() != sent+3 || len(outbound) != 4 {
		t.Fatalf("%d sends, outbound %+v", f.sends()-sent, outbound)
	}
	for _, o := range outbound[1:] {
		if o.Via != missionViaEvent || o.Status != string(ActionDeliverySent) || o.Approval != missionByOwner {
			t.Fatalf("outbound = %+v", o)
		}
	}
	calls, _ := os.ReadFile(f.calls)
	if n := strings.Count(string(calls), "open-amy") + strings.Count(string(calls), "said-1"); n == 0 {
		t.Fatalf("the messages neither quote nor mention the requester:\n%s", calls)
	}
	if v := f.view(f.id); v.Status != missionStatusReview || !v.Handoff.Open || len(v.Stopped) != 0 {
		t.Fatalf("told the requester, waiting for them: %s %+v", v.Status, v.Stopped)
	}
}

// 没有告诉发起人的结果要提示出来；等批准时不提示，「不用汇报」之后也不提示。
func TestMissionResultUntold(t *testing.T) {
	f := reporting(t)
	run := f.startRun()
	f.want("show", HandoffRequest{RunID: run}, "accepted", "")
	f.want("done", HandoffRequest{RunID: run, Text: "做完了"}, "accepted", "")
	untold := func(want bool, why string) {
		t.Helper()
		v := f.view(f.id)
		if got := len(v.Stopped) == 1 && v.Stopped[0].Kind == missionMarkUntold; got != want || v.Status != missionStatusReview {
			t.Fatalf("%s: %s %+v", why, v.Status, v.Stopped)
		}
	}
	untold(false, "the draft is waiting")
	result := f.lastSeq(missionKindResult)
	f.e.updateItem(f.eventRound(result).ID, func(i *InboxItem) { i.Status = StatusIgnored })
	untold(true, "the draft was dropped")
	f.refused("settle", MissionRecordRequest{ID: f.id, Seq: result, Change: "adopt"}, true, "pending_not_found")
	f.owner("settle", MissionRecordRequest{ID: f.id, Seq: result, Change: "dismiss"})
	untold(false, "no need to tell")
}

// 权-12：多听得来的回答没经过本人，之后的回复都等批准，来源 CC 设成自动或者一律发送也一样，
// 直到本人经手过一次。
func TestMissionEventApprovalFollowsTheAnswer(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		t.Run(policy, func(t *testing.T) {
			f := reporting(t)
			f.cc.Boundary = &CCBoundary{SendPolicy: policy}
			f.putCC()
			waitSent := func(n int) {
				t.Helper()
				waitFor(t, roundTestTimeout, func() bool { return f.sends() == n }, fmt.Sprintf("message %d to go out by itself", n))
			}
			question := f.asks("第一个问题")
			waitSent(1) // 对照：台账里还没有未经本人的内容，按 CC 的设置自己发

			m := f.says("amy", "三位字母代码", platformapi.AgentSentYes)
			f.round([]string{f.id}, m)
			f.stand("answer", MissionRecordRequest{ID: f.id, Question: question, MessageID: m.ID})
			run := f.startRun()
			f.want("show", HandoffRequest{RunID: run}, "accepted", "")
			f.report(run, "progress", "第一段做完了")
			held := f.eventRound(f.lastSeq(missionKindProgress))
			if held.Status != StatusDraft || held.ActionPlanApproved || f.sends() != 1 {
				t.Fatalf("after an unseen answer the reply must wait: %s, %d sends", held.Status, f.sends())
			}
			f.approve(held, false)
			f.setClock(f.offset + 2*handoffProgressInterval)
			f.want("renew", HandoffRequest{RunID: run}, "timeout", "")
			f.report(run, "progress", "又做了一段")
			again := f.eventRound(f.lastSeq(missionKindProgress))
			if again.Status != StatusDraft || f.sends() != 2 {
				t.Fatalf("an approval that cannot be shown to be the owner's does not lift it: %s, %d sends", again.Status, f.sends())
			}
			f.approve(again, true)
			f.setClock(f.offset + 2*handoffProgressInterval)
			f.want("renew", HandoffRequest{RunID: run}, "timeout", "")
			f.want("done", HandoffRequest{RunID: run, Text: "做完了"}, "accepted", "")
			waitSent(4)
		})
	}
}

// 权-11：连续来回的计数只由真人清零。批准的人证明不了是本人，就不算。
func TestWatchStreakClearsOnlyForPeople(t *testing.T) {
	f := reporting(t)
	f.answers(f.asks("第一个问题"), f.says("amy", "答一句", platformapi.AgentSentYes))
	question, theirs := f.asks("第二个问题"), f.says("amy", "再答一句", platformapi.AgentSentYes)
	f.round(nil, theirs, f.says("bob", "我也看看", platformapi.AgentSentNo)) // 别人本人说话不算
	f.stand("answer", MissionRecordRequest{ID: f.id, Question: question, MessageID: theirs.ID})
	streak := func(want int, why string) {
		t.Helper()
		if got := f.view(f.id).Watch.Streak; got != want {
			t.Fatalf("%s: streak %d, want %d", why, got, want)
		}
	}
	streak(2, "two answers sent by an agent")
	run := f.startRun()
	f.want("show", HandoffRequest{RunID: run}, "accepted", "")
	f.report(run, "progress", "做了一段")
	f.approve(f.eventRound(f.lastSeq(missionKindProgress)), false)
	streak(2, "approved by a management agent")
	f.want("done", HandoffRequest{RunID: run, Text: "做完了"}, "accepted", "")
	f.approve(f.eventRound(f.lastSeq(missionKindResult)), true)
	streak(0, "approved by the owner")
}

// 等批准的时候问题已经有了回答，再批准也不发出去。
func TestMissionEventAnsweredBeforeApproval(t *testing.T) {
	f := reporting(t)
	question := f.asks("三位字母还是数字？")
	round := f.eventRound(question)
	f.owner("satisfy", MissionRecordRequest{ID: f.id, Question: question, Text: "三位字母"})
	_ = f.e.ApproveExpected(context.Background(), round.ID, round.ActionPlan.PlanID)
	f.settled(round.ID)
	got := f.e.store.ItemSnapshot(round.ID)
	if got.Status != StatusDraft || got.ActionPlanApproved || !strings.Contains(got.Error, "这个问题已经有回答了") || f.sends() != 0 {
		t.Fatalf("answered question = %s %v %q, %d sends", got.Status, got.ActionPlanApproved, got.Error, f.sends())
	}
	if last := f.lastSeq(missionKindBlocked); last == 0 {
		t.Fatal("the refusal belongs in the ledger")
	}
}

// 对话停用期间交上来的，恢复之后补起一轮；过时的进度不补。
func TestMissionEventRecoversWhenTheConversationReturns(t *testing.T) {
	f := reporting(t)
	enable := func(on bool) {
		f.e.pollMu.Lock()
		f.e.cfg.Subscriptions[0].Enabled = boolPtr(on)
		f.e.pollMu.Unlock()
	}
	run := f.startRun()
	f.want("show", HandoffRequest{RunID: run}, "accepted", "")
	enable(false)
	for _, call := range []struct {
		op  string
		req HandoffRequest
	}{
		{"report", HandoffRequest{RunID: run, Kind: "progress", Text: "做到一半"}},
		{"report", HandoffRequest{RunID: run, Kind: "checkpoint", Text: "问之前"}},
		{"ask", HandoffRequest{RunID: run, Text: "三位字母还是数字？"}},
	} {
		if r, err := f.try(call.op, call.req); err != nil || r.Status != "accepted" {
			t.Fatalf("%s while the conversation is off = %+v, %v", call.op, r, err)
		}
	}
	question := f.lastSeq(missionKindQuestion)
	waitFor(t, roundTestTimeout, func() bool {
		f.e.store.mu.Lock()
		defer f.e.store.mu.Unlock()
		n := 0
		_ = f.e.store.db.db.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND outcome LIKE 'dropped%'`, eventKindMissionEvent).Scan(&n)
		return n == 2
	}, "both reports to be handled")
	_, ledger := f.read(f.id)
	if ledger.entry(question).RoundItemID != "" {
		t.Fatal("no round while the conversation is off")
	}
	enable(true)
	f.e.recoverMissionEvents(context.Background())
	waitFor(t, roundTestTimeout, func() bool { _, l := f.read(f.id); return l.entry(question).RoundItemID != "" }, "the question to get its round")
	f.settled(f.eventRound(question).ID)
	f.e.recoverMissionEvents(context.Background())
	rounds := 0
	for _, item := range f.e.store.ListInbox() {
		if item.MissionEvent != nil {
			rounds++
		}
	}
	_, ledger = f.read(f.id)
	if rounds != 1 || ledger.entry(f.lastSeq(missionKindProgress)).RoundItemID != "" {
		t.Fatalf("%d rounds; the stale progress must not come back", rounds)
	}
}

// 事项事件轮次里能做什么：回复、答这条提问、写这件事；不能执行、新建事项、额外 @ 别人、动别的事。
func TestMissionEventRoundIsConfined(t *testing.T) {
	f := watchedHandoff(t)
	other := f.start("另一件事", f.says("amy", "@我 另一件事", platformapi.AgentSentNo))
	question := f.asks("表头用中文吗？")
	round := f.eventRound(question)
	f.e.updateItem(round.ID, func(i *InboxItem) { i.Status = StatusProcessing })
	f.turn = installMissionTestTurn(t, f.e, f.sub.ID, round.ID)
	goal := "再建一件"
	if _, err := f.command("start", MissionRecordRequest{Goal: &goal}, false); !errors.Is(err, errMissionListenRefused) {
		t.Fatalf("start = %v", err)
	}
	if _, err := f.command("note", MissionRecordRequest{ID: other.ID, Text: "顺手记一笔"}, false); err == nil || err.Error() != "mission_not_in_round" {
		t.Fatalf("another mission = %v", err)
	}
	err := validateListenActions(round, ActionPlanRequest{Actions: []ActionRequest{{Type: ActionTypeReply, Content: "好", AdditionalOpenIDs: []string{"open-x"}}}}, ActionPlanAuthorization{})
	if !errors.Is(err, errMissionListenRefused) {
		t.Fatalf("mentioning somebody else = %v", err)
	}
	f.stand("note", MissionRecordRequest{ID: f.id, Text: "问了表头"})
	f.grant(ExecutionGrantRequest{Dir: f.dir, ConfirmHandoff: boolPtr(false)}) // 连「说明要我确认」关着也一样
	if got := f.stand("submit", MissionRecordRequest{ID: f.id, Text: "表头改成中文"}); got.Status != "pending" || got.Reason != "mission_event_round" {
		t.Fatalf("work thought up in an event round = %+v", got)
	}
	server := &Server{engine: f.e, config: f.e.cfg, clients: map[chan sseMessage]bool{}, ownerControlToken: strings.Repeat("o", 32)}
	for path, want := range map[string]int{"/api/internal/execute": 403, "/api/internal/history": 403, "/api/internal/subscription-message": 403, "/api/internal/recall/list": 403, "/api/internal/mission/show": 200} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(fmt.Sprintf(`{"id":%q,"proxy_subscription_id":%q}`, f.id, f.sub.ID)))
		r.RemoteAddr = "127.0.0.1:1"
		r.Header.Set(ProxyTurnCapabilityHeader, f.turn)
		r.Header.Set(ProxySubscriptionHeader, f.sub.ID)
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		if w.Code != want || want == 403 && !strings.Contains(w.Body.String(), "listen_round_command_refused") {
			t.Errorf("%s in an event round = %d %s", path, w.Code, w.Body)
		}
	}

	// 本人已经给过的信息就能答的，Stand 自己答，不去问人；提问那一轮的回复随之作废。
	answered := f.stand("answer", MissionRecordRequest{ID: f.id, Question: question, SelfAnswer: true, Text: "用中文，本人早先说过"})
	if answered.Status != "answered" {
		t.Fatalf("self answer = %+v", answered)
	}
	f.e.updateItem(round.ID, func(i *InboxItem) { i.Status = StatusIgnored })
	if run, _ := f.due(); !run {
		t.Fatal("the answer starts the next run")
	}
}

// 兜底判据里，执行体上报引出的轮次只和同一条上报的轮次算同一轮；没有这个标记的照旧。
func TestDuplicateGateTellsReportsApart(t *testing.T) {
	report := func(mission string, seq int64) *MissionEvent {
		return &MissionEvent{MissionID: mission, Seq: seq, Kind: missionKindQuestion}
	}
	for _, tc := range []struct {
		name         string
		ours, theirs *MissionEvent
		blocked      bool
	}{
		{name: "neither", blocked: true},
		{name: "the round that started it", ours: report("m", 3)},
		{name: "an ordinary round after it", theirs: report("m", 3)},
		{name: "next report", ours: report("m", 5), theirs: report("m", 3)},
		{name: "another mission", ours: report("n", 3), theirs: report("m", 3)},
		{name: "the same report", ours: report("m", 3), theirs: report("m", 3), blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
			action := seedPendingReplyPlan(t, engine, itemID, "action-second", "m-a", false)
			engine.updateItem(itemID, func(i *InboxItem) { i.MissionEvent = tc.ours })
			seedSiblingReply(t, engine, sub, sub.ID+"-sibling", "", "action-first", func(i *InboxItem, _ *ActionAttempt) { i.MissionEvent = tc.theirs })
			if got := runDuplicateGate(t, engine, sub, itemID, action); got != tc.blocked {
				t.Fatalf("blocked = %v, want %v", got, tc.blocked)
			}
		})
	}
}
