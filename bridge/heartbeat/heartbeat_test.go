package heartbeat

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// runLog 记下每次执行的时刻（相对开始）。
type runLog struct {
	mu    sync.Mutex
	start time.Time
	at    []time.Duration
	due   []time.Time
}

func newRunLog() *runLog { return &runLog{start: time.Now()} }

func (l *runLog) add(due time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.at = append(l.at, time.Since(l.start))
	l.due = append(l.due, due)
}

func (l *runLog) minutes() []int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []int{}
	for _, d := range l.at {
		out = append(out, int(d/time.Minute))
	}
	return out
}

func (l *runLog) want(t *testing.T, minutes ...int) {
	t.Helper()
	if got := l.minutes(); !slices.Equal(got, minutes) {
		t.Fatalf("ran at minutes %v, want %v", got, minutes)
	}
}

func (l *runLog) run(err error) func(context.Context, time.Time) error {
	return func(_ context.Context, due time.Time) error { l.add(due); return err }
}

func startScheduler(t *testing.T, s *Scheduler) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	return func() { cancel(); <-done }
}

func statusOf(t *testing.T, s *Scheduler, key string) Status {
	t.Helper()
	for _, st := range s.Status() {
		if st.Key == key {
			return st
		}
	}
	t.Fatalf("no status for %q in %+v", key, s.Status())
	return Status{}
}

// settle 越过当前时刻的边界，让恰好此刻到期的条目执行完。
func settle(d time.Duration) { time.Sleep(d + time.Second); synctest.Wait() }

func TestStuckRunDoesNotDelayOthersOrReenter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		ok, stuck := newRunLog(), newRunLog()
		release := make(chan struct{})
		began := time.Now().Round(0)
		s.Sync("p", []Entry{
			{Key: "ok", Schedule: Every(time.Minute), RunAtStart: true, Run: ok.run(nil)},
			{Key: "stuck", Schedule: Every(time.Minute), RunAtStart: true, Run: func(_ context.Context, due time.Time) error {
				stuck.add(due)
				<-release // 不响应取消
				return nil
			}},
		})
		stop := startScheduler(t, s)
		settle(3 * time.Minute)
		ok.want(t, 0, 1, 2, 3)
		stuck.want(t, 0)
		if st := s.StatusFor("p", "stuck"); !st.StartedAt.Equal(began) || !st.NextDue.IsZero() {
			t.Fatalf("stuck status = %+v, want started at %v", st, began)
		}
		// 不响应取消的执行不能卡住停止。
		before := time.Now()
		stop()
		if waited := time.Since(before); waited != stopTimeout {
			t.Fatalf("stop waited %v, want %v", waited, stopTimeout)
		}
		close(release)
	})
}

func TestNextRunIsCountedFromTheEndOfTheLastOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		log := newRunLog()
		s.Sync("p", []Entry{{Key: "slow", Schedule: Every(time.Minute), RunAtStart: true, Run: func(_ context.Context, due time.Time) error {
			log.add(due)
			time.Sleep(3 * time.Minute)
			return nil
		}}})
		stop := startScheduler(t, s)
		settle(11 * time.Minute)
		log.want(t, 0, 4, 8)
		stop()
	})
}

func TestFailuresBackOffAndRecover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		log := newRunLog()
		entry := Entry{Key: "k", Rev: "1", Schedule: Every(time.Minute), RunAtStart: true, MaxBackoff: 8, Run: log.run(errors.New("boom"))}
		s.Sync("p", []Entry{entry})
		stop := startScheduler(t, s)
		defer stop()
		settle(0)
		if st := statusOf(t, s, "k"); st.BackingOff || st.LastError != "boom" {
			t.Fatalf("after one failure: %+v", st)
		}
		settle(25 * time.Minute)
		log.want(t, 0, 1, 3, 7, 15, 23)
		if st := statusOf(t, s, "k"); !st.BackingOff || st.Failures != 6 {
			t.Fatalf("status = %+v, want backing off", st)
		}
		// 降频期间：提示被忽略，同样的内容再提交也不提前。
		s.Wake("p", "k")
		s.Sync("p", []Entry{entry})
		settle(0)
		log.want(t, 0, 1, 3, 7, 15, 23)
		// 用户改了配置：马上重试；成功后恢复原来的间隔。
		entry.Rev, entry.Run = "2", log.run(nil)
		s.Sync("p", []Entry{entry})
		settle(time.Minute)
		log.want(t, 0, 1, 3, 7, 15, 23, 25, 26)
		if st := statusOf(t, s, "k"); st.BackingOff || st.LastError != "" || st.LastSuccess.IsZero() {
			t.Fatalf("status after recovery = %+v", st)
		}
	})
}

func TestEditDuringAFailingRunRetriesAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		log := newRunLog()
		entry := Entry{Key: "k", Rev: "old", Schedule: Every(time.Hour), RunAtStart: true, MaxBackoff: 8, Run: func(_ context.Context, due time.Time) error {
			log.add(due)
			time.Sleep(2 * time.Minute)
			return errors.New("old config")
		}}
		s.Sync("p", []Entry{entry})
		stop := startScheduler(t, s)
		defer stop()
		settle(time.Minute)
		entry.Rev, entry.Run = "new", log.run(nil)
		s.Sync("p", []Entry{entry})
		settle(2 * time.Minute)
		log.want(t, 0, 2)
	})
}

func TestGroupLimitsConcurrentRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(map[string]int{"script": 1})
		var running, peak atomic.Int32
		log := newRunLog()
		var entries []Entry
		for _, key := range []string{"a", "b", "c"} {
			entries = append(entries, Entry{Key: key, Schedule: Every(time.Hour), RunAtStart: true, Group: "script", Run: func(_ context.Context, due time.Time) error {
				log.add(due)
				peak.Store(max(peak.Load(), running.Add(1)))
				defer running.Add(-1)
				time.Sleep(time.Minute)
				return nil
			}})
		}
		builtin := newRunLog()
		entries = append(entries, Entry{Key: "builtin", Schedule: Every(time.Minute), RunAtStart: true, Run: builtin.run(nil)})
		s.Sync("p", entries)
		stop := startScheduler(t, s)
		defer stop()
		settle(0)
		waiting := 0
		for _, st := range s.Status() {
			if st.StartedAt.IsZero() && !st.NextDue.After(time.Now()) {
				waiting++
			}
		}
		if waiting != 2 {
			t.Fatalf("%d entries wait for a slot, want 2: %+v", waiting, s.Status())
		}
		settle(3 * time.Minute)
		// 拿到名额后才调用 Run，等待的时间不会算进 Run 自己的时限。
		log.want(t, 0, 1, 2)
		if peak.Load() != 1 {
			t.Fatalf("%d runs at once, want 1", peak.Load())
		}
		builtin.want(t, 0, 1, 2, 3)
	})
}

func TestChangesWhileWaitingForASlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(map[string]int{"g": 1})
		began := time.Now().Round(0)
		s.Sync("block", []Entry{{Key: "hold", Schedule: Every(time.Hour), RunAtStart: true, Group: "g", Run: func(context.Context, time.Time) error {
			time.Sleep(10 * time.Minute)
			return nil
		}}})
		stop := startScheduler(t, s)
		defer stop()
		settle(0)
		moved, edited := newRunLog(), newRunLog()
		old := func(context.Context, time.Time) error { t.Error("ran the outdated entry"); return nil }
		s.Sync("cc", []Entry{
			{Key: "moved", Schedule: at(began.Add(time.Minute)), Group: "g", Run: old},
			{Key: "edited", Schedule: at(began.Add(time.Minute)), Group: "g", Run: old},
		})
		settle(2 * time.Minute)
		// 计划从第 1 分钟改到第 30 分钟：旧的那一次不能在拿到名额后补跑。内容变了则用新内容执行。
		s.Sync("cc", []Entry{
			{Key: "moved", Schedule: at(began.Add(30 * time.Minute)), Group: "g", Run: moved.run(nil)},
			{Key: "edited", Rev: "2", Schedule: at(began.Add(time.Minute)), Group: "g", Run: edited.run(nil)},
		})
		settle(40 * time.Minute)
		if len(moved.due) != 1 || !moved.due[0].Equal(began.Add(30*time.Minute)) {
			t.Fatalf("moved entry ran for %v, want only the new plan", moved.due)
		}
		if len(edited.due) != 1 || !edited.due[0].Equal(began.Add(time.Minute)) {
			t.Fatalf("edited entry ran for %v, want its unchanged plan once", edited.due)
		}
	})
}

func TestGroupChangeWhileWaitingUsesTheNewGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(map[string]int{"old": 1, "new": 1})
		hold := func(group string, d time.Duration) Entry {
			return Entry{Key: group, Schedule: Every(24 * time.Hour), RunAtStart: true, Group: group, Run: func(context.Context, time.Time) error { time.Sleep(d); return nil }}
		}
		s.Sync("block", []Entry{hold("old", 5*time.Minute), hold("new", 20*time.Minute)})
		stop := startScheduler(t, s)
		defer stop()
		settle(0)
		log := newRunLog()
		entry := Entry{Key: "k", Schedule: Every(24 * time.Hour), RunAtStart: true, Group: "old", Run: log.run(nil)}
		s.Sync("p", []Entry{entry})
		settle(time.Minute)
		entry.Group = "new"
		s.Sync("p", []Entry{entry})
		settle(30 * time.Minute)
		log.want(t, 19) // 从登记算起，新分组在第 20 分钟放出名额
	})
}

func TestWakeWhileWaitingForASlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(map[string]int{"g": 1})
		s.Sync("block", []Entry{{Key: "hold", Schedule: Every(24 * time.Hour), RunAtStart: true, Group: "g", Run: func(context.Context, time.Time) error {
			time.Sleep(5 * time.Minute)
			return nil
		}}})
		stop := startScheduler(t, s)
		defer stop()
		settle(0)
		same, moved := newRunLog(), newRunLog()
		entries := []Entry{
			{Key: "same", Schedule: Every(time.Hour), RunAtStart: true, Group: "g", Run: same.run(nil)},
			{Key: "moved", Schedule: Every(time.Hour), RunAtStart: true, Group: "g", Run: moved.run(nil)},
		}
		s.Sync("p", entries)
		settle(0)
		s.Wake("p", "same")
		s.Wake("p", "moved")
		entries[1].Schedule = Every(2 * time.Hour)
		s.Sync("p", entries)
		settle(30 * time.Minute)
		// 还没开始就收到的提示，等到的那次就算，不会多跑一次；改了计划，提示仍然有效。
		if len(same.at) != 1 || len(moved.at) != 1 {
			t.Fatalf("ran %v and %v, want once each", same.at, moved.at)
		}
	})
}

func TestSyncReplacesOnlyItsOwnersEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		a, b, other := newRunLog(), newRunLog(), newRunLog()
		entry := func(key string, l *runLog) Entry {
			return Entry{Key: key, Schedule: Every(time.Minute), RunAtStart: true, Run: l.run(nil)}
		}
		s.Sync("p", []Entry{entry("a", a)})
		s.Sync("q", []Entry{entry("a", other)})
		stop := startScheduler(t, s)
		defer stop()
		settle(29 * time.Second) // 0:30
		// 新增条目、重复提交都不改变已有条目的到期时间。
		changed := entry("a", a)
		changed.Rev = "2"
		s.Sync("p", []Entry{changed, entry("b", b)})
		settle(time.Minute) // 1:31
		a.want(t, 0, 1)
		b.want(t, 0, 1)
		s.Sync("p", []Entry{entry("b", b)})
		if s.StatusFor("p", "a") != (Status{}) || s.StatusFor("q", "a").Owner != "q" {
			t.Fatal("status must only reflect the specified owner's active entry")
		}
		settle(time.Minute)
		a.want(t, 0, 1)
		b.want(t, 0, 1, 2)
		other.want(t, 0, 1, 2)
	})
}

func TestScheduleChangeRecountsFromNow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		log := newRunLog()
		entry := Entry{Key: "k", Schedule: Every(time.Hour), Run: log.run(nil)}
		s.Sync("p", []Entry{entry})
		stop := startScheduler(t, s)
		defer stop()
		settle(10 * time.Minute)
		log.want(t)
		entry.Schedule = Every(5 * time.Minute)
		s.Sync("p", []Entry{entry})
		settle(11 * time.Minute)
		log.want(t, 15, 20)
	})
}

func TestRemovedEntryIsCanceledAndDoesNotReenterWhenReadded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		var running, peak, canceled atomic.Int32
		log := newRunLog()
		entry := Entry{Key: "k", Schedule: Every(time.Hour), RunAtStart: true, Run: func(ctx context.Context, due time.Time) error {
			log.add(due)
			peak.Store(max(peak.Load(), running.Add(1)))
			defer running.Add(-1)
			if canceled.Load() > 0 {
				return nil
			}
			<-ctx.Done()
			canceled.Add(1)
			time.Sleep(3 * time.Minute) // 收到取消后迟迟不退
			return ctx.Err()
		}}
		s.Sync("p", []Entry{entry})
		stop := startScheduler(t, s)
		defer stop()
		settle(0)
		s.Sync("p", nil)
		settle(time.Minute)
		if canceled.Load() != 1 || len(s.Status()) != 0 {
			t.Fatalf("canceled=%d status=%+v", canceled.Load(), s.Status())
		}
		s.Sync("p", []Entry{entry})
		settle(time.Minute)
		log.want(t, 0)
		settle(time.Minute)
		log.want(t, 0, 3)
		if peak.Load() != 1 {
			t.Fatalf("%d runs at once, want 1", peak.Load())
		}
		if st := statusOf(t, s, "k"); st.LastError != "" || st.Failures != 0 {
			t.Fatalf("a canceled run counted as a failure: %+v", st)
		}
	})
}

func TestCheckNow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		log := newRunLog()
		s.Sync("p", []Entry{{Key: "k", Rev: "v1", Schedule: Every(time.Hour), Run: func(_ context.Context, due time.Time) error {
			log.add(due)
			time.Sleep(2 * time.Minute)
			return nil
		}}})
		stop := startScheduler(t, s)
		defer stop()
		if s.CheckNow("p", "k", "old") || !s.CheckNow("p", "k", "v1") {
			t.Fatal("manual check must target current revision")
		}
		settle(time.Minute)
		if s.CheckNow("p", "k", "v1") {
			t.Fatal("must not enqueue while busy")
		}
		settle(60 * time.Minute)
		log.want(t, 0)
		settle(4 * time.Minute) // 让第二次检查也在结束测试前返回。
		log.want(t, 0, 62)
	})
}

func TestWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		log := newRunLog()
		s.Sync("p", []Entry{{Key: "k", Schedule: Every(time.Hour), Run: func(_ context.Context, due time.Time) error {
			log.add(due)
			time.Sleep(2 * time.Minute)
			return nil
		}}})
		stop := startScheduler(t, s)
		defer stop()
		s.Wake("p", "missing")
		s.Wake("p", "k")
		settle(time.Minute)
		log.want(t, 0)
		// 执行期间的多次提示合成一次。
		s.Wake("p", "k")
		s.Wake("p", "k")
		settle(10 * time.Minute)
		log.want(t, 0, 2)
	})
}

// at 是一次性的计划：内核不认识它，照样能用。
type at time.Time

func (a at) Next(after time.Time) time.Time {
	if time.Time(a).After(after) {
		return time.Time(a)
	}
	return time.Time{}
}
func (a at) String() string { return "at:" + time.Time(a).UTC().Format(time.RFC3339Nano) }

func TestOneShotScheduleGetsItsPlannedTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(map[string]int{"g": 1})
		log := newRunLog()
		plan := time.Now().Round(0).Add(10 * time.Minute)
		s.Sync("block", []Entry{{Key: "hold", Schedule: at(plan.Add(-time.Second)), Group: "g", Run: func(context.Context, time.Time) error {
			time.Sleep(5 * time.Minute)
			return nil
		}}})
		s.Sync("cc", []Entry{{Key: "once", Schedule: at(plan), Group: "g", Run: log.run(nil)}})
		stop := startScheduler(t, s)
		defer stop()
		settle(24 * time.Hour)
		log.want(t, 14)
		if !log.due[0].Equal(plan) {
			t.Fatalf("due = %v, want the planned %v", log.due[0], plan)
		}
		if st := statusOf(t, s, "once"); !st.NextDue.IsZero() {
			t.Fatalf("one-shot entry is due again: %+v", st)
		}
	})
}

func TestSystemClockJumps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		var offset atomic.Int64
		s.clock = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		log := newRunLog()
		s.Sync("p", []Entry{{Key: "k", Schedule: Every(10 * time.Minute), RunAtStart: true, Run: log.run(nil)}})
		stop := startScheduler(t, s)
		defer stop()
		settle(time.Minute)
		// 休眠一小时：单调时钟没走，醒来后最多 30 秒内补一次，且只补一次。
		offset.Store(int64(time.Hour))
		settle(time.Minute)
		log.want(t, 0, 1)
		// 系统时间往回调一天：发现后（最多 30 秒）重新算一个周期，不能等到「一天后」才执行。
		offset.Store(-int64(24 * time.Hour))
		settle(11 * time.Minute)
		log.want(t, 0, 1, 12)
	})
}

// secretError 也是 runtime.Error：它的文字同样不能进日志。
type secretError struct{}

func (secretError) Error() string { return "secret detail" }
func (secretError) RuntimeError() {}

func TestPanicAndUnknownGroupAreFailures(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	synctest.Test(t, func(t *testing.T) {
		s := New(nil)
		s.Sync("p", []Entry{
			{Key: "panic", Schedule: Every(time.Minute), RunAtStart: true, Run: func(context.Context, time.Time) error { panic(secretError{}) }},
			{Key: "group", Schedule: Every(time.Minute), RunAtStart: true, Group: "nope", Run: func(context.Context, time.Time) error { return nil }},
		})
		stop := startScheduler(t, s)
		settle(0)
		if st := statusOf(t, s, "panic"); st.LastError != "heartbeat: run panicked" || !st.StartedAt.IsZero() {
			t.Fatalf("panic status = %+v", st)
		}
		if st := statusOf(t, s, "group"); st.Failures != 1 {
			t.Fatalf("unknown group status = %+v", st)
		}
		stop()
	})
	if out := logs.String(); !strings.Contains(out, "run panicked") || strings.Contains(out, "secret detail") {
		t.Fatalf("log must mention the panic but not its content:\n%s", out)
	}
}
