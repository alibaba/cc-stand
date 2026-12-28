package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/bridge/heartbeat"
	"github.com/alibaba/cc-stand/dingconfig"
)

func storeTimerForScheduler(t *testing.T, f *standChatFixture, id string, schedule dingconfig.CCSchedule) CCRule {
	t.Helper()
	rule := CCRule{
		ID: id, StandID: f.stand.ID, Folder: "work", Prompt: "整理待办",
		Source: CCSource{Kind: CCSourceTimer, Ref: "sub-self"},
		When:   CCWhen{Schedule: &schedule},
	}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	// 恢复时允许规则的计划点在过去，模拟服务关机前已落库的规则。
	stored, err := f.store.PutCC(rule, time.Now().Add(-10*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestTimerSchedulerIntervalDelivery(t *testing.T) {
	f := newStandChatFixture(t, true)
	e := f.engine
	e.skipProactiveProcessingForTest = true
	now := time.Now().Truncate(time.Millisecond)
	start := now.Add(-3*time.Minute - 5*time.Second)
	rule := timerAPIRule(f.stand.ID)
	rule.Source.Ref = "sub-self"
	rule.When.Schedule = &dingconfig.CCSchedule{IntervalSeconds: 60}
	rule, err := e.PutTimerCC(rule, "", start)
	if err != nil {
		t.Fatal(err)
	}
	entry := e.timerCCEntries(now)[0]
	due := start.Add(3 * time.Minute)
	if entry.RunAtStart || !entry.Schedule.Next(now).Equal(due.Add(time.Minute)) || timerIncludesDue(rule, due.Add(time.Millisecond)) {
		t.Fatalf("invalid interval registration or due: %v", due)
	}
	for range 2 {
		if err := entry.Run(t.Context(), due); err != nil {
			t.Fatal(err)
		}
	}
	items := f.store.ListInbox()
	if len(items) != 1 || !items[0].timerTaskCurrent(rule) || !items[0].TimerDueAt.Equal(due) {
		t.Fatalf("expected one current round for %v, got %d rounds", due, len(items))
	}
	// 换成 7 分钟间隔后，旧规则中不再有效的计划点不能开轮。
	version := ccVersion(rule)
	rule.When.Schedule = &dingconfig.CCSchedule{IntervalSeconds: 420}
	if _, err := e.PutTimerCC(rule, version, now); err != nil {
		t.Fatal(err)
	}
	if event := fireTimer(t, e, rule, start.Add(2*time.Minute)); event.Outcome != "skipped:rule" {
		t.Fatalf("old interval event outcome: %s", event.Outcome)
	}
}

func TestTimerSchedulerFollowsCCAndConfig(t *testing.T) {
	f := newStandChatFixture(t, true)
	due := time.Now().Add(time.Hour)
	rule := storeTimerForScheduler(t, f, "once", dingconfig.CCSchedule{OnceAt: due.Format(time.RFC3339Nano)})
	f.engine.reloadCCs()
	defer f.engine.startHeartbeat(t.Context())()
	h := f.engine.heartbeat.Load()
	h.Sync("another", []heartbeat.Entry{{Key: rule.ID, Schedule: heartbeat.Every(time.Hour)}})
	expect := func(want ...string) {
		t.Helper()
		waitUntil(t, fmt.Sprintf("registered timers %v", want), func() bool {
			var keys []string
			for _, st := range h.Status() {
				if st.Owner == CCSourceTimer {
					keys = append(keys, st.Key)
					if st.Key == rule.ID && !st.NextDue.Equal(due) {
						return false // Once 首次检查结束后才显示未来计划点。
					}
				}
			}
			return slices.Equal(keys, want)
		})
	}
	expect("once")
	storeTimerForScheduler(t, f, "cron", dingconfig.CCSchedule{CronExpr: fmt.Sprintf("0 %d * * *", time.Now().Add(12*time.Hour).Hour())})
	f.engine.reloadCCs()
	expect("cron", "once")
	rule.State = CCStatePaused
	if _, err := f.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.engine.reloadCCs()
	expect("cron")
	edit := func(mutate func(*dingconfig.Config)) {
		t.Helper()
		if _, _, err := f.engine.UpdateConfig(func(c *dingconfig.Config) error { mutate(c); return nil }, func(*dingconfig.Config) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	edit(func(c *dingconfig.Config) { c.Runtime.SetScheduleEnabled(false) })
	expect()
	edit(func(c *dingconfig.Config) { c.Runtime.SetScheduleEnabled(true) })
	expect("cron")
	edit(func(c *dingconfig.Config) { off := false; c.Subscriptions[0].Enabled = &off })
	expect()
	edit(func(c *dingconfig.Config) { c.Subscriptions[0].Enabled = nil })
	expect("cron")
	if err := f.store.DeleteCC("cron"); err != nil {
		t.Fatal(err)
	}
	f.engine.reloadCCs()
	expect()
	if st := h.Status(); len(st) != 1 || st[0].Owner != "another" {
		t.Fatalf("other owner changed: %+v", st)
	}
}

func TestTimerSchedulerCatchUpRestoresOriginalDue(t *testing.T) {
	f := newStandChatFixture(t, true)
	now := time.Now()
	due := now.Add(-3 * time.Hour)
	rule := storeTimerForScheduler(t, f, "once", dingconfig.CCSchedule{OnceAt: due.Format(time.RFC3339Nano)})
	storeTimerForScheduler(t, f, "old", dingconfig.CCSchedule{OnceAt: now.Add(-eventRetention - time.Second).Format(time.RFC3339Nano)})
	storeTimerForScheduler(t, f, "cron", dingconfig.CCSchedule{CronExpr: fmt.Sprintf("0 %d * * *", now.Add(12*time.Hour).Hour())})
	f.engine.reloadCCs()
	var deliveries atomic.Int32
	f.engine.eventDispatcher().Handle(eventSourceCron, eventKindTimer, func(_ context.Context, event eventinbox.Event) (dispatch.Outcome, error) {
		deliveries.Add(1)
		var p timerEventPayload
		if err := json.Unmarshal(event.Payload, &p); err != nil {
			return dispatch.Outcome{}, err
		}
		if p.CCID != "once" || !p.DueAt.Equal(due) {
			t.Errorf("unexpected catch-up: %+v, want once due at %v", p, due)
		}
		return dispatch.Outcome{Ref: "round"}, nil
	})
	for range 2 {
		func() {
			defer f.engine.startHeartbeat(t.Context())()
			h := f.engine.heartbeat.Load()
			check := func() {
				waitUntil(t, "once catch-up completed", func() bool {
					st := h.Status()
					return len(st) == 2 &&
						st[0].Key == "cron" && st[0].NextDue.After(now) && st[0].LastSuccess.IsZero() &&
						st[1].Key == "once" && !st[1].LastSuccess.IsZero() && st[1].NextDue.IsZero()
				})
			}
			check()
			h.Sync(CCSourceTimer, f.engine.timerCCEntries(time.Now()))
			if st := h.Status()[1]; !st.NextDue.IsZero() || !st.StartedAt.IsZero() {
				t.Fatalf("equivalent sync rescheduled a completed Once: %+v", st)
			}
			for _, state := range []string{CCStatePaused, CCStateActive} {
				rule.State = state
				if _, err := f.store.PutCC(rule, now); err != nil {
					t.Fatal(err)
				}
				f.engine.reloadCCs()
				if state == CCStatePaused {
					waitUntil(t, "withdraw paused Once", func() bool { return len(h.Status()) == 1 })
				}
			}
			check()
		}()
	}
	if n := deliveries.Load(); n != 1 {
		t.Fatalf("got %d deliveries across restart and resume", n)
	}
}

// 人为把计划点夹在 RunAtStart 回调和 finish 之间，无需靠真实时间碰撞。
func TestTimerSchedulerCrossDueDuringFirstCheck(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.engine.skipProactiveProcessingForTest = true
	at := time.Now().Add(-time.Second)
	storeTimerForScheduler(t, f, "once", dingconfig.CCSchedule{OnceAt: at.Format(time.RFC3339Nano)})
	f.engine.reloadCCs()
	before := at.Add(-time.Nanosecond)
	entry := f.engine.timerCCEntries(before)[0]
	if !entry.RunAtStart {
		t.Fatal("Once must check on registration")
	}
	if err := entry.Run(t.Context(), before); err != nil {
		t.Fatal(err)
	}
	if rows, err := f.store.EventInbox().ForSource(eventSourceCron, 1); err != nil || len(rows) != 0 {
		t.Fatalf("unexpected early event: %+v, error %v", rows, err)
	}
	next := entry.Schedule.Next(at)
	if !next.After(at) {
		t.Fatalf("lost the Once while finishing the first check: %v", next)
	}
	if err := entry.Run(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	if items := f.store.ListInbox(); len(items) != 1 || !items[0].TimerDueAt.Equal(at) || !entry.Schedule.Next(next).IsZero() {
		t.Fatal("expected one round at the original due time and no future checks")
	}
}

func TestTimerSchedulerRescheduleAlreadyDue(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.engine.skipProactiveProcessingForTest = true
	at := time.Now().Add(time.Hour)
	storeTimerForScheduler(t, f, "once", dingconfig.CCSchedule{OnceAt: at.Format(time.RFC3339Nano)})
	f.engine.reloadCCs()
	defer f.engine.startHeartbeat(t.Context())()
	h := f.engine.heartbeat.Load()
	waitUntil(t, "initial check finished", func() bool {
		st := h.Status()
		return len(st) == 1 && !st[0].LastSuccess.IsZero() && st[0].NextDue.Equal(at)
	})
	// 用户改期时计划尚未到点，等异步刷新时已经到点。同一个 Key 不再执行 RunAtStart。
	due := time.Now().Add(-time.Second)
	storeTimerForScheduler(t, f, "once", dingconfig.CCSchedule{OnceAt: due.Format(time.RFC3339Nano)})
	f.engine.reloadCCs()
	waitUntil(t, "newly due plan was delivered", func() bool {
		items := f.store.ListInbox()
		return len(items) == 1 && items[0].TimerDueAt.Equal(due)
	})
}

func TestTimerSchedulerOnceRecordsActiveTalkSkip(t *testing.T) {
	f := newStandChatFixture(t, true)
	due := time.Now().Add(-time.Minute)
	rule := storeTimerForScheduler(t, f, "once", dingconfig.CCSchedule{OnceAt: due.Format(time.RFC3339Nano)})
	f.engine.reloadCCs()
	sub, ok := f.engine.rawSubscription(rule.Source.Ref)
	if !ok {
		t.Fatal("missing test subscription")
	}
	talk := storeTalkFixture("temporary", sub.Source.Profile, sub.Source.TargetOpenID)
	if created, err := f.store.CreateTalk(talk); err != nil || !created || !f.engine.talkOwnsSource(sub) {
		t.Fatalf("failed to activate temporary talk: %v", err)
	}
	first := fireTimer(t, f.engine, rule, due)
	if first.Outcome != "skipped:talk" || len(f.store.ListInbox()) != 0 {
		t.Fatalf("active talk must skip the timer with a receipt: %+v", first)
	}
	if _, err := f.store.MutateTalk(talk.ID, func(r *TalkRecord) error { r.State = "closed"; return nil }); err != nil {
		t.Fatal(err)
	}
	if again := fireTimer(t, f.engine, rule, due); again.ID != first.ID || again.Outcome != first.Outcome || len(f.store.ListInbox()) != 0 {
		t.Fatalf("closing the talk retriggered a skipped once: %+v", again)
	}
}
