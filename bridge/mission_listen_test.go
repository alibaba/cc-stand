package bridge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func (f *continuityFixture) archive(messages ...platformapi.Message) {
	f.t.Helper()
	if _, err := f.e.store.AppendMessagesPersisted(f.sub.ID, messages); err != nil {
		f.t.Fatal(err)
	}
}

func (f *continuityFixture) listenRounds() []InboxItem {
	var rounds []InboxItem
	for _, item := range f.e.store.ListInbox() {
		if item.Listen != nil {
			rounds = append(rounds, *f.e.store.ItemSnapshot(item.ID))
		}
	}
	return rounds
}

// accept 让一条消息走真正的入口，等它引出的轮次都收了尾，返回新起的多听轮次。
func (f *continuityFixture) accept(message platformapi.Message) []InboxItem {
	f.t.Helper()
	return f.acceptIn(f.sub, message)
}

func (f *continuityFixture) acceptIn(sub dingconfig.SubscriptionConfig, message platformapi.Message) []InboxItem {
	f.t.Helper()
	before := map[string]bool{}
	for _, item := range f.listenRounds() {
		before[item.ID] = true
	}
	f.archive(message)
	f.e.acceptMessage(sub, message, false)
	var opened []InboxItem
	for _, item := range f.listenRounds() {
		if !before[item.ID] {
			f.settled(item.ID)
			opened = append(opened, *f.e.store.ItemSnapshot(item.ID))
		}
	}
	return opened
}

// settled 等一轮收尾做完再往下走，收尾之前的批准不在覆盖范围内，见 docs/mission-continuity-prototype.md。
func (f *continuityFixture) settled(itemID string) {
	f.t.Helper()
	waitFor(f.t, roundTestTimeout, func() bool {
		item := f.e.store.ItemSnapshot(itemID)
		if item == nil || item.Status == StatusQueued || item.Status == StatusProcessing {
			return false
		}
		f.e.mu.Lock()
		workers := make([]*subWorker, 0, len(f.e.workers))
		for _, w := range f.e.workers {
			workers = append(workers, w)
		}
		f.e.mu.Unlock()
		for _, w := range workers {
			w.mu.Lock()
			running := w.running[itemID]
			w.mu.Unlock()
			if running {
				return false
			}
		}
		return true
	}, "listening round to finish")
}

// triggered 等命中触发条件的消息引出的普通轮次收尾。
func (f *continuityFixture) triggered(messageID string) {
	f.t.Helper()
	id := ""
	waitFor(f.t, roundTestTimeout, func() bool {
		for _, item := range f.e.store.ListInbox() {
			if item.Listen == nil && slices.Contains(item.TriggeredMessageIDs, messageID) {
				id = item.ID
			}
		}
		return id != ""
	}, "the triggered round to start")
	f.settled(id)
}

func (f *continuityFixture) heard(message platformapi.Message) InboxItem {
	f.t.Helper()
	opened := f.accept(message)
	if len(opened) != 1 {
		f.t.Fatalf("message %s opened %d listening rounds, want 1", message.ID, len(opened))
	}
	return opened[0]
}

func (f *continuityFixture) notHeard(why string, message platformapi.Message) {
	f.t.Helper()
	if opened := f.accept(message); len(opened) != 0 {
		f.t.Fatalf("%s: opened a listening round", why)
	}
}

func TestMissionListeningDispatch(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	f.notHeard("nothing to listen for yet", f.msg("n0", "amy", "随便说一句"))
	f.follow(r.ID, true)
	f.owner("members", MissionRecordRequest{ID: r.ID, Change: "add", Person: &MissionPerson{UserID: "bob", Name: "乙"}})

	first := f.msg("h1", "amy", "样例放好了")
	item := f.heard(first)
	if item.CCID != f.cc.ID || item.StandID != f.cc.StandID || item.CCStacked || item.SendPolicy != dingconfig.SendPolicyApproval ||
		!slices.Equal(item.TriggeredMessageIDs, []string{"h1"}) || item.Listen.UserID != "amy" || !slices.Equal(item.Listen.MissionIDs, []string{r.ID}) {
		t.Fatalf("listening round = %+v", item)
	}
	if item.Status != StatusDraft || item.ActionPlan.MissionID != r.ID || item.ActionPlan.MissionVia != missionViaListen {
		t.Fatalf("the reply should wait for approval and belong to the mission: %s %+v", item.Status, item.ActionPlan)
	}
	f.notHeard("replayed message", first)
	if got := f.heard(f.msg("h2", "bob", "我也看过了")); got.Listen.UserID != "bob" {
		t.Fatalf("member round = %+v", got.Listen)
	}

	f.notHeard("somebody else", f.msg("n1", "carol", "样例放好了"))
	f.notHeard("the owner", f.msg("n2", "me", "样例放好了"))
	f.notHeard("no stable user id", f.msg("n3", "", "样例放好了"))
	early := f.msg("n4", "amy", "上个月说的话")
	early.CreateTimeUnixMilli = time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	f.notHeard("said before the mission existed", early)
	f.notHeard("matches the origin CC's trigger", f.msg("n5", "amy", "@我 样例放好了"))
	f.triggered("n5") // 一轮在跑的时候新消息按它开跑时的设置判断；下面要改 CC，等它收尾

	moved := f.sub
	moved.Source.TargetOpenID = "open-elsewhere"
	if opened := f.acceptIn(moved, f.msg("n6", "amy", "样例放好了")); len(opened) != 0 {
		t.Fatal("the conversation now points somewhere else")
	}
	unknown := f.msg("n7", "amy", "样例放好了")
	unknown.Profile = "corp-unknown"
	f.notHeard("cannot tell whether the owner said it", unknown)

	f.cc.State = CCStatePaused
	f.putCC()
	f.notHeard("origin CC paused", f.msg("n8", "amy", "样例放好了"))
	f.cc.State, f.cc.When.TriggerScope = CCStateActive, dingconfig.TriggerScopeNone
	f.putCC()
	f.notHeard("conversation set to leave alone", f.msg("n9", "amy", "样例放好了"))
	f.cc.When.TriggerScope = dingconfig.TriggerScopeAll
	f.putCC()

	// 上面每一种「不听」都不是因为多听坏了：条件恢复之后又听得到，漏掉的不补听。
	if got := f.heard(f.msg("h3", "amy", "还在吗")); !slices.Equal(got.TriggeredMessageIDs, []string{"h3"}) {
		t.Fatalf("missed messages must not be picked up later: %v", got.TriggeredMessageIDs)
	}
	if err := f.e.store.DeleteCC(f.cc.ID); err != nil {
		t.Fatal(err)
	}
	f.e.reloadCCs()
	f.notHeard("origin CC deleted", f.msg("n10", "amy", "样例放好了"))
	if v := f.view(r.ID); !slices.Contains(v.Marks, missionMarkCCMissing) {
		t.Fatalf("marks = %v", v.Marks)
	}
	if f.sends() != 0 {
		t.Fatalf("listening sent %d messages without approval", f.sends())
	}
}

// 来源 CC 设成自动发送，也只对命中触发条件的消息算数；多听引出的回复照样停在草稿。
func TestMissionListeningRepliesAlwaysWaitForApproval(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		t.Run(policy, func(t *testing.T) {
			f := newContinuityFixture(t)
			r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
			f.follow(r.ID, true)
			f.cc.Boundary = &CCBoundary{SendPolicy: policy}
			f.putCC()

			f.notHeard("matches the trigger", f.msg("t1", "amy", "@我 现在到哪了"))
			f.triggered("t1")
			waitFor(t, roundTestTimeout, func() bool { return f.sends() == 1 }, "the triggered round to send by itself")

			item := f.heard(f.msg("h1", "amy", "样例放好了"))
			if item.Status != StatusDraft || item.ActionPlan == nil || item.ActionPlanApproved || f.sends() != 1 {
				t.Fatalf("listening round: status %s, approved %v, sends %d", item.Status, item.ActionPlanApproved, f.sends())
			}
		})
	}
}

func TestMissionListeningOneRoundForSeveralMissions(t *testing.T) {
	f := newContinuityFixture(t)
	a := f.start("第一件", f.msg("m1", "amy", "@我 第一件"))
	b := f.start("第二件", f.msg("m2", "amy", "@我 第二件"))
	f.follow(a.ID, true)
	f.follow(b.ID, true)
	item := f.heard(f.msg("h1", "amy", "都好了"))
	if !slices.Equal(item.Listen.MissionIDs, []string{a.ID, b.ID}) {
		t.Fatalf("missions = %v", item.Listen.MissionIDs)
	}
	if item.ActionPlan.MissionID != "" || item.ActionPlan.MissionVia != "" {
		t.Fatalf("with several missions the reply must not guess one: %+v", item.ActionPlan)
	}
}

func TestMissionListeningHourlyLimitHoldsMessages(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	f.follow(r.ID, true)
	f.owner("members", MissionRecordRequest{ID: r.ID, Change: "add", Person: &MissionPerson{UserID: "bob"}})
	for i := range missionListenPerHour {
		f.heard(f.msg(fmt.Sprintf("h%d", i), "amy", "又一句"))
	}
	f.notHeard("seventh message in the hour", f.msg("held1", "amy", "第七句"))
	f.notHeard("eighth message in the hour", f.msg("held2", "amy", "第八句"))
	f.heard(f.msg("bob1", "bob", "每个人单独算"))

	f.setClock(f.offset + 61*time.Minute)
	item := f.heard(f.msg("later", "amy", "一小时以后"))
	if !slices.Equal(item.TriggeredMessageIDs, []string{"held1", "held2", "later"}) || len(item.AllMessages()) != 3 {
		t.Fatalf("held messages should ride along: %v", item.TriggeredMessageIDs)
	}
	if next := f.heard(f.msg("later2", "amy", "再一句")); !slices.Equal(next.TriggeredMessageIDs, []string{"later2"}) {
		t.Fatalf("held messages must be taken once: %v", next.TriggeredMessageIDs)
	}
}

// 同一条消息不管同时进来几次，只受理一次；还没开始的那一轮吸收后来的消息。
func TestMissionListeningAdmissionIsAtomic(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	f.follow(r.ID, true)
	var messages []platformapi.Message
	for i := range 4 {
		messages = append(messages, f.msg(fmt.Sprintf("h%d", i), "amy", "一句话"))
	}
	f.archive(messages...)
	var (
		wg              sync.WaitGroup
		mu              sync.Mutex
		created, joined int
	)
	for range 8 {
		for _, m := range messages {
			wg.Go(func() {
				item, isNew, err := f.e.store.admitMissionListening(context.Background(), f.sub, f.cc, false, m, []string{r.ID})
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err != nil:
					t.Error(err)
				case item != nil && isNew:
					created++
				case item != nil:
					joined++
				}
			})
		}
	}
	wg.Wait()
	rounds := f.listenRounds()
	if created != 1 || joined != 3 || len(rounds) != 1 {
		t.Fatalf("created %d, joined %d, rounds %d", created, joined, len(rounds))
	}
	got := slices.Sorted(slices.Values(rounds[0].TriggeredMessageIDs))
	if !slices.Equal(got, []string{"h0", "h1", "h2", "h3"}) || len(rounds[0].AllMessages()) != 4 {
		t.Fatalf("round messages = %v", got)
	}
}

func TestResolveReplyMission(t *testing.T) {
	f := newContinuityFixture(t)
	a := f.start("第一件", f.msg("m1", "amy", "@我 第一件"))
	normal := f.e.store.ItemSnapshot("round-1")
	b := f.start("第二件", f.msg("m2", "amy", "@我 第二件"))
	ended := f.start("结束了的", f.msg("m3", "amy", "@我 第三件"))
	f.owner("archive", MissionRecordRequest{ID: ended.ID})
	f.round(nil, f.msg("m4", "amy", "@我 两件事"))
	for _, goal := range []string{"第四件", "第五件"} {
		if _, err := f.command("start", MissionRecordRequest{Goal: &goal}, false); err != nil {
			t.Fatal(err)
		}
	}
	double := f.e.store.ItemSnapshot("round-4")
	elsewhere := f.round(nil, f.msg("m5", "amy", "@我 别的 CC"))
	elsewhere.CCID = "cc_other"
	one := f.round([]string{a.ID}, f.msg("m6", "amy", "一句"))
	two := f.round([]string{a.ID, b.ID}, f.msg("m7", "amy", "一句"))

	for _, tc := range []struct {
		name      string
		item      *InboxItem
		requested string
		id, via   string
		err       string
	}{
		{name: "listening for one", item: one, id: a.ID, via: missionViaListen},
		{name: "listening for two, unnamed", item: two},
		{name: "listening for two, named", item: two, requested: b.ID, id: b.ID, via: missionViaListen},
		{name: "listening, named another", item: one, requested: b.ID, err: "mission_not_in_round"},
		{name: "round that created one", item: normal, id: a.ID, via: missionViaReply},
		{name: "round that created two", item: double},
		{name: "ordinary round, named", item: normal, requested: b.ID, id: b.ID, via: missionViaReply},
		{name: "ordinary round, ended mission", item: normal, requested: ended.ID, err: "mission_archived"},
		{name: "another CC's round", item: elsewhere, requested: a.ID, err: "mission_cc_required"},
		{name: "unknown mission", item: normal, requested: "nope", err: sql.ErrNoRows.Error()},
	} {
		id, via, err := f.e.store.resolveReplyMission(context.Background(), tc.item, tc.requested)
		if tc.err != "" {
			if err == nil || err.Error() != tc.err || id != "" {
				t.Errorf("%s: %q, %v", tc.name, id, err)
			}
			continue
		}
		if err != nil || id != tc.id || via != tc.via {
			t.Errorf("%s: got %q via %q, %v; want %q via %q", tc.name, id, via, err, tc.id, tc.via)
		}
	}
}

func TestValidateListenActions(t *testing.T) {
	listening := &InboxItem{Listen: &MissionListen{UserID: "amy"}}
	reply := ActionRequest{Type: ActionTypeReply, Content: "好"}
	mention := ActionRequest{Type: ActionTypeReply, Content: "好", AdditionalOpenIDs: []string{"open-other"}}
	for _, tc := range []struct {
		name    string
		item    *InboxItem
		action  ActionRequest
		human   bool
		refused bool
	}{
		{name: "reply", item: listening, action: reply},
		{name: "mention somebody else", item: listening, action: mention, refused: true},
		{name: "react", item: listening, action: ActionRequest{Type: ActionTypeReact}, refused: true},
		{name: "the owner may", item: listening, action: mention, human: true},
		{name: "ordinary round", item: &InboxItem{}, action: mention},
	} {
		err := validateListenActions(tc.item, ActionPlanRequest{Actions: []ActionRequest{tc.action}}, ActionPlanAuthorization{HumanAuthorized: tc.human})
		if errors.Is(err, errMissionListenRefused) != tc.refused || !tc.refused && err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// 批准的是内容，不是此后无论发生什么都要发出去：认领发送时归属不对就退回草稿，解除之后要本人再批准。
func TestMissionDeliveryRechecksOwnershipAtClaim(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		broke, mend  func(*continuityFixture, MissionRecord)
	}{
		{name: "mission ended", reason: "这一轮要说的事项都已结束",
			broke: func(f *continuityFixture, r MissionRecord) {
				f.owner("archive", MissionRecordRequest{ID: r.ID, Reason: "cancelled"})
			},
			mend: func(f *continuityFixture, r MissionRecord) { f.owner("reopen", MissionRecordRequest{ID: r.ID}) }},
		{name: "CC deleted", reason: "来源 CC 已不可用，或它的边界不再允许这个动作",
			broke: func(f *continuityFixture, _ MissionRecord) {
				if err := f.e.store.DeleteCC(f.cc.ID); err != nil {
					f.t.Fatal(err)
				}
				f.e.reloadCCs()
			},
			mend: func(f *continuityFixture, _ MissionRecord) { f.putCC() }},
		{name: "CC may no longer reply", reason: "来源 CC 已不可用，或它的边界不再允许这个动作",
			broke: func(f *continuityFixture, _ MissionRecord) {
				f.cc.Boundary = &CCBoundary{AllowedActions: []string{string(ActionTypeReact)}}
				f.putCC()
			},
			mend: func(f *continuityFixture, _ MissionRecord) { f.cc.Boundary = nil; f.putCC() }},
		{name: "conversation moved", reason: "对话已改绑到别的群或账号",
			broke: func(f *continuityFixture, _ MissionRecord) { f.retarget("open-elsewhere") },
			mend:  func(f *continuityFixture, _ MissionRecord) { f.retarget("open-u1") }},
	} {
		for _, busy := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/busy=%v", tc.name, busy), func(t *testing.T) {
				f := newContinuityFixture(t)
				r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
				f.follow(r.ID, true)
				item := f.heard(f.msg("h1", "amy", "样例放好了"))
				if busy {
					// 来源 CC 有另一轮正在跑，引擎手里固定着开跑时的旧设置；认领要看的是现在的。
					other := f.round(nil, f.msg("m2", "amy", "@我 另一件事"))
					if _, state, reason := f.e.beginCCRound(f.sub.ID, other.ID); state != ccRoundActive {
						t.Fatalf("begin another round: %s", reason)
					}
				}
				tc.broke(f, r)
				if err := f.e.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err != nil {
					t.Logf("approve while refused: %v", err)
				}
				got := f.e.store.ItemSnapshot(item.ID)
				if got.Status != StatusDraft || got.ActionPlanApproved || got.Error != "没有发出："+tc.reason || got.ActionPlan == nil {
					t.Fatalf("refused item = %s approved=%v error=%q", got.Status, got.ActionPlanApproved, got.Error)
				}
				_, ledger := f.read(r.ID)
				if last := ledger.last(); last.Kind != missionKindBlocked || last.Reason != tc.reason || last.ItemID != item.ID || f.count(r.ID, missionKindOutbound) != 0 {
					t.Fatalf("ledger = %+v", last)
				}
				if f.sends() != 0 {
					t.Fatal("a refused delivery was sent")
				}

				tc.mend(f, r)
				time.Sleep(50 * time.Millisecond)
				if f.sends() != 0 || f.e.store.ItemSnapshot(item.ID).Status != StatusDraft {
					t.Fatal("lifting the obstacle must not send by itself")
				}
				if err := f.e.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err != nil {
					t.Fatal(err)
				}
				waitFor(t, roundTestTimeout, func() bool { return f.e.store.ItemSnapshot(item.ID).Status == StatusSent }, "delivery")
				_ = f.e.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID)
				_, ledger = f.read(r.ID)
				outbound := ledger.outbound()
				if f.sends() != 1 || len(outbound) != 1 || outbound[0].Via != missionViaListen || outbound[0].Approval != missionByOwner || outbound[0].Status != string(ActionDeliverySent) {
					t.Fatalf("sends = %d, outbound = %+v", f.sends(), outbound)
				}
			})
		}
	}
}

// 暂停管的是不再起新的轮次；已经在等批准的草稿仍由本人决定。
func TestMissionDeliveryIgnoresPause(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	f.follow(r.ID, true)
	item := f.heard(f.msg("h1", "amy", "样例放好了"))
	f.cc.State = CCStatePaused
	f.putCC()
	if err := f.e.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, roundTestTimeout, func() bool { return f.e.store.ItemSnapshot(item.ID).Status == StatusSent }, "delivery")
	if f.sends() != 1 || f.count(r.ID, missionKindBlocked) != 0 {
		t.Fatalf("sends = %d", f.sends())
	}
}

func (f *continuityFixture) retarget(openID string) {
	f.e.pollMu.Lock()
	defer f.e.pollMu.Unlock()
	f.e.cfg.Subscriptions[0].Source.TargetOpenID = openID
}

func TestMissionDeliverySurvivesTheRoundEndingItself(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	f.expect(r.ID, "给出样例")
	reply := f.act
	f.act = func(itemID string) {
		turn, err := f.e.ResolveProxyTurnContext(f.sub.ID)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := f.e.MissionRecordCommand(context.Background(), "archive", MissionRecordRequest{ID: r.ID, Reason: "done", ProxySubscriptionID: f.sub.ID}, turn.Capability, false); err != nil {
			t.Error(err)
		}
		reply(itemID)
	}
	item := f.heard(f.msg("h1", "amy", "样例放好了，这事完了"))
	if record, _ := f.read(r.ID); record.ArchivedAt == nil {
		t.Fatal("the Stand should have ended the mission in this round")
	}
	if err := f.e.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, roundTestTimeout, func() bool { return f.e.store.ItemSnapshot(item.ID).Status == StatusSent }, "delivery")
	if f.sends() != 1 || f.count(r.ID, missionKindBlocked) != 0 {
		t.Fatalf("sends = %d", f.sends())
	}
	f.notHeard("the mission has ended", f.msg("h2", "amy", "谢谢"))
}

// 台账的 outbound 只是抄件：和 Inbox 对不上时以 Inbox 为准，并标出来。
func TestMissionReplyStatusFollowsInbox(t *testing.T) {
	f := newContinuityFixture(t)
	r := f.start("定命名", f.msg("m1", "amy", "@我 帮我定一下命名"))
	f.follow(r.ID, true)
	item := f.heard(f.msg("h1", "amy", "样例放好了"))
	if v := f.view(r.ID); len(v.Replies) != 1 || v.Replies[0].Status != missionAwaitingApprove || v.Summary.Feedback.LastOutbound != nil ||
		!slices.ContainsFunc(v.Summary.Blocked.Read, func(line string) bool { return strings.Contains(line, "等本人批准") }) {
		t.Fatalf("a draft must read as waiting for approval: %+v", v)
	}
	if err := f.e.ApproveExpected(context.Background(), item.ID, item.ActionPlan.PlanID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, roundTestTimeout, func() bool { return f.e.store.ItemSnapshot(item.ID).Status == StatusSent }, "delivery")
	if v := f.view(r.ID); len(v.Replies) != 1 || v.Replies[0].Status != string(ActionDeliverySent) || v.Replies[0].Stale != "" {
		t.Fatalf("sent reply = %+v", v.Replies)
	}
	// 绕过正常的写入口改 Inbox，模拟两边对不上。
	exec := func(query string) {
		f.e.store.mu.Lock()
		defer f.e.store.mu.Unlock()
		if _, err := f.e.store.db.db.Exec(query, item.ID); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE inbox SET data=json_set(data,'$.action_attempts[0].status','delivery_unknown') WHERE id=?`)
	if last := f.view(r.ID).Summary.Feedback.LastOutbound; last.Status != "delivery_unknown" || last.Stale != missionStatusStale {
		t.Fatalf("the view must follow the Inbox and say so: %+v", last)
	}
	exec(`DELETE FROM inbox WHERE id=?`)
	if last := f.view(r.ID).Summary.Feedback.LastOutbound; last == nil || last.Stale != missionStatusStale {
		t.Fatalf("a record without its Inbox item is stale: %+v", last)
	}
}
