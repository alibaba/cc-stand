package bridge

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

// SVIP-3 定向测试：全局并发闸（FIFO 排队不丢）与空闲 session 回收
//（超龄 kill，下条消息 resume 重建）。

func TestSessionGateGrantsFIFOOrder(t *testing.T) {
	gate := newSessionGate(1)
	if err := gate.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	order := make(chan int, 3)
	var started sync.WaitGroup
	for i := 1; i <= 3; i++ {
		started.Add(1)
		go func(n int) {
			started.Done()
			if err := gate.acquire(context.Background()); err != nil {
				t.Error(err)
				return
			}
			order <- n
			gate.release()
		}(i)
		// 保证入队顺序确定：等待上一个 waiter 已挂起。
		time.Sleep(10 * time.Millisecond)
	}
	started.Wait()
	gate.release()
	for want := 1; want <= 3; want++ {
		select {
		case got := <-order:
			if got != want {
				t.Fatalf("grant order got %d, want %d (FIFO)", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("waiter %d never granted", want)
		}
	}
}

func TestSessionGateCancelWhileQueued(t *testing.T) {
	gate := newSessionGate(1)
	if err := gate.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := make(chan error, 1)
	go func() { cancelled <- gate.acquire(ctx) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case err := <-cancelled:
		if err == nil {
			t.Fatal("cancelled acquire returned nil")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled acquire did not return")
	}
	// 取消不能吞掉槽位：下一个 waiter 仍能拿到授权。
	done := make(chan struct{})
	go func() {
		if err := gate.acquire(context.Background()); err != nil {
			t.Error(err)
		}
		close(done)
	}()
	time.Sleep(10 * time.Millisecond)
	gate.release()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("slot lost to cancelled waiter")
	}
}

// newGateTestEngine 构造双订阅引擎，便于并发跑两个 turn。
func newGateTestEngine(t *testing.T, agent agentruntime.Agent) *Engine {
	t.Helper()
	agentType := fmt.Sprintf("gate-%s-%d", strings.ToLower(t.Name()), time.Now().UnixNano())
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentType},
			"execution":          {Type: agentType},
		},
	}
	for i := 1; i <= 2; i++ {
		cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{
			ID:         fmt.Sprintf("sub_gate_%d", i),
			Name:       fmt.Sprintf("订阅%d", i),
			Platform:   "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: fmt.Sprintf("u%d", i), TargetOpenID: fmt.Sprintf("open-u%d", i)},
			Mode:       dingconfig.ModeTranslatePrivate,
			SendPolicy: dingconfig.SendPolicyApproval,
			ProxyAgent: "subscription_proxy",
		})
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	t.Cleanup(func() { drainEngine(engine) })
	return engine
}

func TestSessionGateSerializesConcurrentTurns(t *testing.T) {
	var running, peak atomic.Int32
	release := make(chan struct{})
	firstIn := make(chan struct{})
	var firstOnce sync.Once
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		cur := running.Add(1)
		for {
			old := peak.Load()
			if cur <= old || peak.CompareAndSwap(old, cur) {
				break
			}
		}
		firstOnce.Do(func() { close(firstIn) })
		<-release // 挂住第一个 turn，逼第二个排队
		running.Add(-1)
		return "ok"
	}}}}
	engine := newGateTestEngine(t, agent)
	engine.sessionGate = newSessionGate(1)

	runTurn := func(sub dingconfig.SubscriptionConfig, item string) error {
		prompt := buildDirectiveOnlyProxyTurnInput(sub, "test_turn", item)
		_, err := engine.runAgentTurn(context.Background(), sub, item, "proxy", prompt, nil)
		return err
	}
	errs := make(chan error, 2)
	for i, sub := range engine.Config().Subscriptions {
		sub := sub
		if err := engine.store.UpsertItem(&InboxItem{ID: fmt.Sprintf("gate-item-%d", i), SubscriptionID: sub.ID, Status: StatusProcessing, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		go func(n int) { errs <- runTurn(sub, fmt.Sprintf("gate-item-%d", n)) }(i)
	}
	<-firstIn
	// 第一个 turn 未放行前，第二个必须排队：峰值并发恒为 1。
	select {
	case err := <-errs:
		t.Fatalf("a turn finished while the gate should hold it: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("queued turn failed: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("queued turn never ran (turn dropped or deadlocked)")
		}
	}
	if got := peak.Load(); got != 1 {
		t.Fatalf("peak concurrent turns = %d, want 1 under gate", got)
	}
}

func TestReapIdleSessionKillsAndNextTurnResumes(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "ok" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	engine.pollMu.Lock()
	engine.cfg.Runtime.SessionIdleRetention = time.Millisecond
	engine.pollMu.Unlock()
	seedTurnOutputItem(t, engine, "reap-1")
	seedTurnOutputItem(t, engine, "reap-2")

	prompt := buildDirectiveOnlyProxyTurnInput(sub, "test_turn", "reap-1")
	if _, err := engine.runAgentTurn(context.Background(), sub, "reap-1", "proxy", prompt, nil); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	agent.mu.Lock()
	sessionsBefore := len(agent.sessions)
	agent.mu.Unlock()
	if sessionsBefore == 0 {
		t.Fatal("no session created by first turn")
	}

	time.Sleep(10 * time.Millisecond)
	engine.reapIdleSessions(time.Now())

	sKey := sessionKey(sub.ID, "proxy")
	engine.mu.Lock()
	rt := engine.runtimes[sKey]
	engine.mu.Unlock()
	if rt == nil {
		t.Fatal("runtime removed by reap; want session closed but runtime kept")
	}
	rt.mu.Lock()
	alive := rt.session != nil
	rt.mu.Unlock()
	if alive {
		t.Fatal("idle session not reaped")
	}
	agent.mu.Lock()
	firstSession := agent.sessions[0]
	agent.mu.Unlock()
	if !firstSession.closed.Load() {
		t.Fatal("reaped session process not closed")
	}

	// 下条消息重建会话（resume 路径）：turn 成功且拉起新 session。
	prompt = buildDirectiveOnlyProxyTurnInput(sub, "test_turn", "reap-2")
	if _, err := engine.runAgentTurn(context.Background(), sub, "reap-2", "proxy", prompt, nil); err != nil {
		t.Fatalf("turn after reap: %v", err)
	}
	agent.mu.Lock()
	sessionsAfter := len(agent.sessions)
	agent.mu.Unlock()
	if sessionsAfter <= sessionsBefore {
		t.Fatalf("sessions = %d, want a rebuilt session after reap", sessionsAfter)
	}
}

func TestReapSkipsRuntimeWithRunningTurn(t *testing.T) {
	release := make(chan struct{})
	inTurn := make(chan struct{})
	var once sync.Once
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		once.Do(func() { close(inTurn) })
		<-release
		return "ok"
	}}}}
	engine, sub := newRoundTestEngine(t, agent)
	engine.pollMu.Lock()
	engine.cfg.Runtime.SessionIdleRetention = time.Nanosecond
	engine.pollMu.Unlock()
	seedTurnOutputItem(t, engine, "reap-busy")

	done := make(chan error, 1)
	go func() {
		prompt := buildDirectiveOnlyProxyTurnInput(sub, "test_turn", "reap-busy")
		_, err := engine.runAgentTurn(context.Background(), sub, "reap-busy", "proxy", prompt, nil)
		done <- err
	}()
	<-inTurn
	// 预置一个超龄的 lastActive，使回收判定只被 TryLock（turn 占用）挡住。
	engine.mu.Lock()
	rt := engine.runtimes[sessionKey(sub.ID, "proxy")]
	engine.mu.Unlock()
	if rt == nil {
		t.Fatal("runtime not created before reap")
	}
	rt.lastActiveUnix.Store(time.Now().Add(-time.Hour).UnixMilli())
	// turn 运行中回收扫描必须跳过（TryLock 拿不到 rt.mu）。
	engine.reapIdleSessions(time.Now())
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("turn interrupted by reap: %v", err)
	}
}
