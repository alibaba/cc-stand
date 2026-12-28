package mission

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var day0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func at(days float64) time.Time { return day0.Add(time.Duration(days * 24 * float64(time.Hour))) }

// ledger 按先后编号；没写时间的都在 day0。
func ledger(entries ...Entry) Ledger {
	for i := range entries {
		entries[i].Seq = int64(i + 1)
		if entries[i].CreatedAt.IsZero() {
			entries[i].CreatedAt = day0
		}
	}
	return entries
}

func wait(by, text string) Entry {
	return Entry{Kind: KindQuestion, Data: Data{By: by, Expects: ExpectsCondition, Text: text, WaitFor: &WaitFor{Who: WaitRequester}}}
}

func note(by, text string) Entry {
	return Entry{Kind: KindFollowup, Data: Data{By: by, Text: text}}
}

func settled(ref int64) Entry { return Entry{Kind: KindDismissed, Data: Data{By: ByOwner, Ref: ref}} }

func reasons(w Work) []string {
	out := []string{}
	for _, s := range w.Stopped {
		out = append(out, s.Reason)
	}
	return out
}

func TestWorkStatusComesFromTheLedger(t *testing.T) {
	proposal := Entry{Kind: KindPending, Data: Data{By: ByStand, Purpose: PurposeEnd}}
	changed := Entry{Kind: KindStateChanged, Data: Data{State: StateReopened}}
	for _, tc := range []struct {
		name    string
		ledger  Ledger
		facts   Facts
		status  Status
		waiting []int64
		stopped []string
	}{
		{"空台账", nil, Facts{}, StatusFollowing, nil, nil},
		{"只有经过", ledger(note(ByStand, "查过了")), Facts{}, StatusFollowing, nil, nil},
		{"在等两样", ledger(wait(ByStand, "样例"), wait(ByOwner, "排期")), Facts{}, StatusWaiting, []int64{1, 2}, nil},
		{"撤掉一样", ledger(wait(ByStand, "样例"), wait(ByStand, "排期"), settled(1)), Facts{}, StatusWaiting, []int64{2}, nil},
		{"早期开发版留下的提问和待确认不算", ledger(Entry{Kind: KindQuestion, Data: Data{Expects: "answer"}}, Entry{Kind: KindPending, Data: Data{Purpose: "answer"}}), Facts{}, StatusFollowing, nil, nil},
		{"都撤了", ledger(wait(ByStand, "样例"), settled(1)), Facts{}, StatusFollowing, nil, nil},
		{"提议结束", ledger(proposal), Facts{}, StatusFollowing, nil, []string{StopEndProposed}},
		{"不采纳提议", ledger(proposal, settled(1)), Facts{}, StatusFollowing, nil, nil},
		{"结束又重开，旧提议作废、等的还在", ledger(wait(ByStand, "样例"), proposal, changed), Facts{}, StatusWaiting, []int64{1}, nil},
		{"已结束，什么都不催", ledger(wait(ByStand, "样例"), proposal), Facts{Ended: true, Active: true}, StatusEnded, nil, nil},
		{"处理记录清理过", ledger(Entry{Kind: KindCleared}), Facts{}, StatusFollowing, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.ledger.Work(tc.facts, day0)
			var waiting []int64
			for _, w := range got.Waiting {
				waiting = append(waiting, w.Seq)
			}
			if got.Status != tc.status || !slices.Equal(waiting, tc.waiting) || !slices.Equal(reasons(got), tc.stopped) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestListeningAndRemindersFollowTheClock(t *testing.T) {
	week, fortnight := &Follow{Since: day0, ReminderDays: 7}, &Follow{Since: day0, ReminderDays: 14}
	open := ledger(wait(ByStand, "样例"))
	closed := ledger(wait(ByStand, "样例"), Entry{Kind: KindFollowChanged, CreatedAt: at(30), Data: Data{State: StateOff}})
	acked := ledger(wait(ByStand, "样例"), Entry{Kind: KindFollowup, CreatedAt: at(8), Data: Data{By: ByOwner}})
	for _, tc := range []struct {
		name      string
		ledger    Ledger
		follow    *Follow
		days      float64
		listening bool
		stopped   []string
	}{
		{"没有在等的，本来就不听", ledger(note(ByStand, "x")), nil, 1, false, nil},
		{"没有在等的，过多久也不提示", ledger(note(ByStand, "x")), nil, 30, false, nil},
		{"7 天之内", open, nil, 7, true, nil},
		{"过了 7 天", open, nil, 7.01, false, []string{StopListenStopped}},
		{"本人点过再听", acked, nil, 14, true, nil},
		{"再听也过了 7 天", acked, nil, 15.01, false, []string{StopListenStopped}},
		{"开着长期跟进，没有在等的也听", ledger(note(ByStand, "x")), week, 6, true, nil},
		{"到了提醒天数还在听", open, week, 7.01, true, []string{StopNoProgress}},
		{"提醒天数按本人选的", open, fortnight, 13, true, nil},
		{"过了本人选的天数", open, fortnight, 14.01, true, []string{StopNoProgress}},
		{"关掉那一刻起再算 7 天", closed, nil, 36, true, nil},
		{"关掉 7 天之后", closed, nil, 37.01, false, []string{StopListenStopped}},
		{"台账空着，从开启算起", nil, week, 7.01, true, []string{StopNoProgress}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listening, _ := tc.ledger.Listening(tc.follow, at(tc.days))
			got := tc.ledger.Work(Facts{Follow: tc.follow, Active: true}, at(tc.days))
			if listening != tc.listening || !slices.Equal(reasons(got), append([]string{}, tc.stopped...)) {
				t.Fatalf("listening=%v %+v", listening, got)
			}
			for _, s := range got.Stopped {
				if last := tc.ledger.last(); s.Entry != last {
					t.Fatalf("the reason must point at the last record: %+v", s)
				}
			}
		})
	}
	// 来源 CC 不能接着办的时候，停住的是归属，不提「不再多听」。
	if got := open.Work(Facts{}, at(30)); len(got.Stopped) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestSummaryFallsBehindOnlyOnNewFacts(t *testing.T) {
	written := Facts{Summarized: true, SummarySeq: 2}
	base := []Entry{note(ByStand, "写摘要之前"), {Kind: KindFollowup, Data: Data{By: ByStand, Part: "next", Text: "抄下的摘要"}}}
	for _, tc := range []struct {
		name  string
		added []Entry
		facts Facts
		want  map[Kind]int
	}{
		{"刚写完", nil, written, nil},
		{"又有两条跟进记录", []Entry{note(ByStand, "a"), note(ByOwner, "b")}, written, map[Kind]int{KindFollowup: 2}},
		{"本人只点了知道了", []Entry{note(ByOwner, "")}, written, nil},
		{"开关、名单、等待条件和抄下的旧版都不算", []Entry{{Kind: KindFollowChanged}, {Kind: KindMembersChanged}, wait(ByStand, "样例"), base[1]}, written, nil},
		{"从没写过摘要", []Entry{note(ByStand, "a")}, Facts{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ledger(append(slices.Clone(base), tc.added...)...).Work(tc.facts, day0)
			if !reflect.DeepEqual(got.Behind, tc.want) {
				t.Fatalf("behind %v, want %v", got.Behind, tc.want)
			}
		})
	}
}

func TestFeedbackIsTheOtherSidesOwnWords(t *testing.T) {
	quoted := func(text string, self bool) Entry {
		e := note(ByStand, "Stand 的转述")
		e.Message = &Quote{MessageID: "m", UserID: "u1", Name: "甲", AgentSent: "yes", Self: self, Text: text}
		return e
	}
	replaced := Entry{Kind: KindMembersChanged, Data: Data{State: StateRequester, Message: &Quote{Text: "原来那位的话"}}}
	got := ledger(quoted("第一句", false), quoted("第二句", false), note(ByStand, "只有转述"), quoted("本人说的", true), replaced).Work(Facts{}, day0)
	if got.Feedback == nil || got.Feedback.Seq != 2 || got.Feedback.Message.Text != "第二句" || got.Feedback.Message.AgentSent != "yes" {
		t.Fatalf("%+v", got.Feedback)
	}
	if none := ledger(note(ByStand, "只有转述")).Work(Facts{}, day0); none.Feedback != nil {
		t.Fatalf("a retelling became the other side's words: %+v", none.Feedback)
	}
}

func TestWorkForAgentHidesInternalFields(t *testing.T) {
	e := wait(ByStand, "样例")
	e.WaitFor = &WaitFor{Who: WaitMember, Person: Person{UserID: "u2", Name: "乙"}}
	n := note(ByStand, "记一条")
	n.ByRound, n.Message = "round-1", &Quote{MessageID: "m1", UserID: "u1", Name: "甲", AgentSent: "yes", Text: "原话"}
	p := Entry{Kind: KindPending, Data: Data{By: ByStand, ByRound: "round-2", Purpose: PurposeEnd}}
	l := ledger(e, n, p)
	before := l.Work(Facts{Follow: &Follow{Since: day0, ReminderDays: 1}}, at(9))
	if !slices.Equal(reasons(before), []string{StopNoProgress, StopEndProposed}) {
		t.Fatalf("%+v", before.Stopped)
	}
	got := before.ForAgent()
	if !slices.Equal(reasons(got), []string{StopEndProposed}) || got.Stopped[0].Entry.ByRound != "" ||
		got.Waiting[0].UserID != "" || got.Waiting[0].Name != "乙" ||
		got.Feedback.Message.UserID != "" || got.Feedback.Message.AgentSent != "" || got.Feedback.Message.Text != "原话" ||
		len(got.Recent) != 1 || got.Recent[0].ByRound != "" || got.Recent[0].Message != nil {
		t.Fatalf("%+v", got)
	}
	// 本人那一份不受影响。
	if before.Waiting[0].UserID != "u2" || before.Feedback.Message.UserID != "u1" || before.Recent[0].Message == nil || l[1].ByRound != "round-1" {
		t.Fatalf("the owner's copy changed: %+v", before)
	}
}

func TestRecentNotesKeepTheLastFew(t *testing.T) {
	var entries []Entry
	for _, text := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		entries = append(entries, note(ByStand, text), Entry{Kind: KindFollowup, Data: Data{Part: "progress", Text: "抄下的 " + text}})
	}
	var got []string
	for _, e := range ledger(entries...).Work(Facts{}, day0).Recent {
		got = append(got, e.Text)
	}
	if !slices.Equal(got, []string{"3", "4", "5", "6", "7"}) {
		t.Fatalf("%v", got)
	}
}

func TestExpectAndDropLimits(t *testing.T) {
	l := ledger(wait(ByStand, "1"), wait(ByOwner, "2"), wait(ByStand, "3"), wait(ByStand, "4"))
	if err := l.CheckExpect(ByStand); !errors.Is(err, ErrTooManyWaits) {
		t.Fatalf("a fourth Stand condition: %v", err)
	}
	if err := l.CheckExpect(ByOwner); err != nil {
		t.Fatalf("the owner is not limited: %v", err)
	}
	if err := ledger(append(slices.Clone(l), settled(1))...).CheckExpect(ByStand); err != nil {
		t.Fatalf("withdrawing one frees a place: %v", err)
	}
	for _, tc := range []struct {
		seq  int64
		by   string
		want error
	}{{1, ByStand, nil}, {2, ByStand, ErrWaitNotOwn}, {2, ByOwner, nil}, {9, ByOwner, ErrWaitNotFound}, {0, ByStand, ErrWaitNotFound}} {
		if err := l.CheckDrop(tc.seq, tc.by); !errors.Is(err, tc.want) {
			t.Fatalf("drop %d by %s: %v", tc.seq, tc.by, err)
		}
	}
	// 只能撤等待条件，不能拿它去撤别的记录。
	if err := ledger(note(ByStand, "x")).CheckDrop(1, ByOwner); !errors.Is(err, ErrWaitNotFound) {
		t.Fatal(err)
	}
}

func TestWaitForMustNameSomeoneReal(t *testing.T) {
	members := []Person{{UserID: "u1", Name: "甲"}, {UserID: "u2", Name: "乙"}, {UserID: "u3", Name: "乙"}}
	for _, tc := range []struct {
		name         string
		wait         WaitFor
		hasRequester bool
		want         WaitFor
		err          error
	}{
		{"发起人", WaitFor{Who: WaitRequester}, true, WaitFor{Who: WaitRequester}, nil},
		{"没有发起人", WaitFor{Who: WaitRequester}, false, WaitFor{}, ErrNoRequester},
		{"本人", WaitFor{Who: WaitOwner}, false, WaitFor{Who: WaitOwner}, nil},
		{"对话之外的事不带人", WaitFor{Who: WaitExternal, Person: Person{UserID: "u1"}}, false, WaitFor{Who: WaitExternal}, nil},
		{"按名字找成员", WaitFor{Who: WaitMember, Person: Person{Name: " 甲 "}}, false, WaitFor{Who: WaitMember, Person: members[0]}, nil},
		{"按 ID 找成员，名字以名单为准", WaitFor{Who: WaitMember, Person: Person{UserID: "u3", Name: "冒名"}}, false, WaitFor{Who: WaitMember, Person: members[2]}, nil},
		{"同名对不上唯一一个", WaitFor{Who: WaitMember, Person: Person{Name: "乙"}}, false, WaitFor{}, ErrMemberNotFound},
		{"不在名单里", WaitFor{Who: WaitMember, Person: Person{UserID: "u9"}}, false, WaitFor{}, ErrMemberNotFound},
		{"没说是谁", WaitFor{Who: WaitMember}, false, WaitFor{}, ErrMemberNotFound},
		{"没有这一种", WaitFor{Who: "somebody"}, true, WaitFor{}, ErrInvalidWaitFor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.wait.Resolve(tc.hasRequester, members)
			if !errors.Is(err, tc.err) || err == nil && got != tc.want {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

func TestFollowSwitch(t *testing.T) {
	on, changed, err := NextFollow(nil, true, 0, day0)
	if err != nil || !changed || on.ReminderDays != 7 || !on.Since.Equal(day0) {
		t.Fatalf("%+v %v %v", on, changed, err)
	}
	if same, changed, _ := NextFollow(on, true, 7, at(3)); changed || !same.Since.Equal(day0) {
		t.Fatalf("the same setting twice: %+v", same)
	}
	if later, changed, _ := NextFollow(on, true, 30, at(3)); !changed || later.ReminderDays != 30 || !later.Since.Equal(day0) {
		t.Fatalf("changing the reminder must keep the start: %+v", later)
	}
	for _, days := range []int{-1, 366} {
		if kept, changed, err := NextFollow(on, true, days, day0); !errors.Is(err, ErrFollowDays) || changed || kept != on {
			t.Fatalf("%d days: %v", days, err)
		}
	}
	if off, changed, _ := NextFollow(on, false, 0, day0); off != nil || !changed {
		t.Fatal("switching off")
	}
	if _, changed, _ := NextFollow(nil, false, 0, day0); changed {
		t.Fatal("already off")
	}
}

func TestMemberList(t *testing.T) {
	var members []Person
	for _, id := range []string{"1", "2", "3", "4", "5"} {
		next, changed, err := AddMember(members, Person{UserID: id, Name: "成员" + id})
		if err != nil || !changed {
			t.Fatal(id, err)
		}
		members = next
	}
	if _, changed, err := AddMember(members, Person{UserID: "3"}); changed || err != nil {
		t.Fatalf("adding someone twice: %v", err)
	}
	if _, _, err := AddMember(members, Person{UserID: "6"}); !errors.Is(err, ErrTooManyMembers) {
		t.Fatalf("a sixth member: %v", err)
	}
	next, removed := RemoveMember(members, "2")
	if removed == nil || removed.Name != "成员2" || len(next) != 4 || len(members) != 5 || members[1].UserID != "2" {
		t.Fatalf("%+v %+v", next, members)
	}
	if _, removed := RemoveMember(members, "9"); removed != nil {
		t.Fatal("removed a stranger")
	}
	if _, err := (Person{UserID: "  ", Name: "只有名字"}).Clean(); !errors.Is(err, ErrUserIDRequired) {
		t.Fatal(err)
	}
	if p, err := (Person{UserID: " u1 ", Name: strings.Repeat("长", 200)}).Clean(); err != nil || p.UserID != "u1" || len([]rune(p.Name)) != 100 {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestTextLimits(t *testing.T) {
	if CheckNote("", true) != nil || !errors.Is(CheckNote("", false), ErrTextRequired) {
		t.Fatal("only the owner may leave a note without text")
	}
	if CheckNote(strings.Repeat("长", 4000), false) != nil || !errors.Is(CheckNote(strings.Repeat("长", 4001), true), ErrTextTooLong) {
		t.Fatal("note length")
	}
	ok, long := strings.Repeat("长", 1000), strings.Repeat("长", 1001)
	if CheckBrief(nil) != nil || CheckBrief(&ok) != nil || !errors.Is(CheckBrief(&long), ErrBriefTooLong) {
		t.Fatal("brief length")
	}
}
