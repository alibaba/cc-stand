package bridge

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/heartbeat"
)

func TestSourcesShareTheEngineHeartbeat(t *testing.T) {
	f := newTriggerFixture(t)
	f.putCC("cc-1", "demo:a")
	stop := f.engine.startHeartbeat(context.Background())
	shared := f.engine.heartbeat.Load()
	f.sched = newTriggerScheduler(f.engine, f.pm, f.sched.bind)

	var runs atomic.Int32
	canceled := make(chan struct{})
	shared.Sync("test-timer", []heartbeat.Entry{
		// 和插件的条目同名，owner 不同，互不影响。
		{Key: "demo", Schedule: heartbeat.Every(time.Hour), Run: func(context.Context, time.Time) error { return nil }},
		{Key: "tick", Schedule: heartbeat.Every(5 * time.Millisecond), RunAtStart: true, Run: func(context.Context, time.Time) error { runs.Add(1); return nil }},
		{Key: "long", Schedule: heartbeat.Every(time.Hour), RunAtStart: true, Run: func(ctx context.Context, _ time.Time) error { <-ctx.Done(); close(canceled); return ctx.Err() }},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.sched.Run(ctx) }()
	waitUntil(t, "both sources run", func() bool { return len(f.source.checked()) == 1 && runs.Load() > 0 })
	waitUntil(t, "the check finishes", func() bool { return f.status("cc-1").CheckingFrom.IsZero() })
	if st := f.status("cc-1"); st.LastSuccess.IsZero() || time.Until(st.NextCheck) > 2*time.Minute {
		t.Fatalf("status shows another source's entry: %+v", st)
	}

	// 一个来源停止：只撤销它自己的条目，别的来源照常。
	cancel()
	<-done
	for _, st := range shared.Status() {
		if st.Owner != "test-timer" {
			t.Fatalf("entry %s/%s is still registered after its source stopped", st.Owner, st.Key)
		}
	}
	before := runs.Load()
	waitUntil(t, "the other source keeps running", func() bool { return runs.Load() > before })

	stop()
	select {
	case <-canceled:
	default:
		t.Fatal("stop returned before the running entry was canceled")
	}
	if f.engine.heartbeat.Load() != nil {
		t.Fatal("a stopped heartbeat is still offered to sources")
	}
}

// 对账已经读完 CC、正等着登记时来源停止了：内核还在为别的来源运行，不能再登记进去。
func TestStoppedSourceCannotRegisterAgain(t *testing.T) {
	f := newTriggerFixture(t)
	f.putCC("cc-1", "demo:a")
	defer f.engine.startHeartbeat(context.Background())()
	bound := make(chan struct{})
	f.sched = newTriggerScheduler(f.engine, f.pm, func(PluginManifest, PluginTrigger) (TriggerBinding, bool) {
		close(bound)
		return f.binding["demo:a"], true
	})
	ctx, cancel := context.WithCancel(context.Background())
	f.sched.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- f.sched.reconcile(ctx) }()
	<-bound
	time.Sleep(50 * time.Millisecond)
	cancel()
	f.sched.mu.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("reconcile after stop = %v", err)
	}
	if keys := f.entryKeys(); len(keys) != 0 {
		t.Fatalf("a stopped source registered %v", keys)
	}
}

// 停止时对账卡住：条目马上撤销，不等它。
func TestStoppingASourceWithdrawsBeforeWaiting(t *testing.T) {
	f := newTriggerFixture(t)
	f.putCC("cc-1", "demo:a")
	defer f.engine.startHeartbeat(context.Background())()
	var block atomic.Bool
	blocked, release := make(chan struct{}), make(chan struct{})
	f.sched = newTriggerScheduler(f.engine, f.pm, func(PluginManifest, PluginTrigger) (TriggerBinding, bool) {
		if block.CompareAndSwap(true, false) {
			close(blocked)
			<-release
		}
		return f.binding["demo:a"], true
	})
	f.sched.stopTimeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.sched.Run(ctx) }()
	waitUntil(t, "the first check", func() bool { return len(f.source.checked()) == 1 })
	block.Store(true)
	f.sched.Refresh()
	<-blocked
	cancel()
	waitUntil(t, "the entries are withdrawn", func() bool { return len(f.entryKeys()) == 0 })
	select {
	case <-done:
		t.Error("stop did not wait for the reconcile")
	default:
	}
	close(release)
	<-done
	if keys := f.entryKeys(); len(keys) != 0 {
		t.Fatalf("the late reconcile registered %v", keys)
	}
}

func TestStoppingAnOldHeartbeatKeepsTheNewOne(t *testing.T) {
	e := &Engine{}
	stopOld := e.startHeartbeat(context.Background())
	old := e.heartbeat.Load()
	stopNew := e.startHeartbeat(context.Background())
	defer stopNew()
	stopOld()
	if h := e.heartbeat.Load(); h == nil || h == old {
		t.Fatal("stopping the previous run dropped the current heartbeat")
	}
}

func TestDaemonOwnsTheHeartbeat(t *testing.T) {
	f := newStandChatFixture(t, false)
	var previous *heartbeat.Scheduler
	for range 2 {
		if _, err := f.server.StartDaemon(); err != nil {
			t.Fatal(err)
		}
		// 启动返回时就要有，不能等 daemon 的协程。
		h := f.engine.heartbeat.Load()
		if h == nil || h == previous {
			t.Fatal("the daemon did not start a new heartbeat")
		}
		previous = h
		f.server.stopDaemon()
		if f.engine.heartbeat.Load() != nil {
			t.Fatal("the heartbeat outlived the daemon")
		}
	}
}

// 修复 DWS 后重启的 daemon 和正常启动的一样：停止时等的是它自己。
func TestDaemonRestartedByDWSFixIsWaitedFor(t *testing.T) {
	server, _ := newDWSFixTestServer(t, `
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.2.3"}' ;;
  "contact user get-self --format json") echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","nick":"Tester","userId":"u1","openId":"o1"}}]}' ;;
  "cache refresh") echo '{"success":true}' ;;
  *) echo '{"messages":[]}' ;;
esac
`)
	if _, err := server.StartDaemon(); err != nil {
		t.Fatal(err)
	}
	server.daemonMu.Lock()
	previous := server.daemonDone
	server.daemonMu.Unlock()
	if rec := postDWSFix(t, server); rec.Code != http.StatusOK {
		t.Fatalf("DWS fix status = %d, body=%s", rec.Code, rec.Body.String())
	}
	server.daemonMu.Lock()
	current := server.daemonDone
	server.daemonMu.Unlock()
	if current == nil || current == previous {
		t.Fatal("the restarted daemon has no exit signal of its own")
	}
	server.stopDaemon()
	select {
	case <-current:
	default:
		t.Fatal("stop returned before the restarted daemon exited")
	}
	if server.engine.heartbeat.Load() != nil {
		t.Fatal("the heartbeat outlived the restarted daemon")
	}
}

// 旧的 daemon 已经停止，它的协程却在新的启动之后才开始跑。
func TestLateDaemonLeavesTheNewHeartbeatAlone(t *testing.T) {
	f := newTriggerFixture(t)
	if _, err := f.pm.Install("calendar", []string{"calendar.read", "calendar.write"}, ""); err != nil {
		t.Fatal(err)
	}
	f.putCC("cc-1", "calendar:before_event")
	oldCtx, cancelOld := context.WithCancel(context.Background())
	stopOld := f.engine.startHeartbeat(oldCtx)
	cancelOld()
	if _, err := f.server.StartDaemon(); err != nil {
		t.Fatal(err)
	}
	defer f.server.stopDaemon()
	current, triggers := f.engine.heartbeat.Load(), f.server.triggers.Load()
	f.sched = triggers
	waitUntil(t, "the current daemon to register its entries", func() bool { return len(f.entryKeys()) == 1 })

	f.server.runInProcessDaemon(oldCtx, 0, nil, stopOld)
	newTriggerScheduler(f.engine, f.pm, triggers.bind).Run(oldCtx)
	if f.engine.heartbeat.Load() != current || f.server.triggers.Load() != triggers {
		t.Fatal("the late daemon replaced the current heartbeat")
	}
	if keys := f.entryKeys(); len(keys) != 1 {
		t.Fatalf("the late daemon withdrew the current entries: %v", keys)
	}
}
