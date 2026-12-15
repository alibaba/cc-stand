package bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

// ctxUsageSession is a minimal agentruntime.AgentSession + agentruntime.ContextUsageReporter used
// to drive maybeRotateForContextLoad without pulling in the whole stub agent.
type ctxUsageSession struct {
	closed       atomic.Bool
	usage        *agentruntime.ContextUsage
	events       chan agentruntime.Event
	closeMu      sync.Mutex
	pid          int
	pidOnSend    int
	resultOnSend bool
	closeOnSend  bool
}

func newCtxUsageSession(usage *agentruntime.ContextUsage) *ctxUsageSession {
	return &ctxUsageSession{usage: usage, events: make(chan agentruntime.Event, 4)}
}

func (s *ctxUsageSession) Send(prompt string, images []agentruntime.ImageAttachment, _ []agentruntime.FileAttachment) error {
	if s.pidOnSend > 0 {
		s.pid = s.pidOnSend
	}
	if s.resultOnSend {
		s.events <- agentruntime.Event{Type: agentruntime.EventResult, Content: "ok", Done: true}
	}
	if s.closeOnSend {
		s.closed.Store(true)
		close(s.events)
	}
	return nil
}
func (s *ctxUsageSession) RespondPermission(string, agentruntime.PermissionResult) error { return nil }
func (s *ctxUsageSession) Events() <-chan agentruntime.Event                             { return s.events }
func (s *ctxUsageSession) CurrentSessionID() string                                      { return "rotate-test" }
func (s *ctxUsageSession) Alive() bool                                                   { return !s.closed.Load() }
func (s *ctxUsageSession) PID() int                                                      { return s.pid }
func (s *ctxUsageSession) Close() error {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.closed.CompareAndSwap(false, true) {
		close(s.events)
	}
	return nil
}
func (s *ctxUsageSession) GetContextUsage() *agentruntime.ContextUsage { return s.usage }

var _ agentruntime.AgentSession = (*ctxUsageSession)(nil)
var _ agentruntime.ContextUsageReporter = (*ctxUsageSession)(nil)

// rotatableAgent stands in for codex: it explicitly opts in to harness-side
// context rotation via agentruntime.SessionRotatable. The recommended threshold is
// configurable per instance to cover agent-provided / default-fallback /
// disable-rotation scenarios.
type rotatableAgent struct{ thresholdPct int }

func (a *rotatableAgent) Name() string { return "fake-rotatable" }
func (a *rotatableAgent) Stop() error  { return nil }
func (a *rotatableAgent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *rotatableAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	return nil, nil
}
func (a *rotatableAgent) SetSessionEnv([]string)        {}
func (a *rotatableAgent) RotateOnContextPressure() bool { return true }
func (a *rotatableAgent) RotateThresholdPct() int       { return a.thresholdPct }

var _ agentruntime.Agent = (*rotatableAgent)(nil)
var _ agentruntime.SessionRotatable = (*rotatableAgent)(nil)

// nonRotatableAgent stands in for Claude Code / qoder / opencode / iflow: it
// does NOT implement agentruntime.SessionRotatable, so bridge must never rotate it,
// no matter what its session reports.
type nonRotatableAgent struct{}

func (a *nonRotatableAgent) Name() string { return "fake-non-rotatable" }
func (a *nonRotatableAgent) Stop() error  { return nil }
func (a *nonRotatableAgent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *nonRotatableAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	return nil, nil
}
func (a *nonRotatableAgent) SetSessionEnv([]string) {}

var _ agentruntime.Agent = (*nonRotatableAgent)(nil)

// optedOutAgent implements agentruntime.SessionRotatable but returns false. Guards
// against a treat-implementation-as-opt-in bug: presence of the interface
// alone must not authorise rotate — the method's return value is the contract.
type optedOutAgent struct{}

func (a *optedOutAgent) Name() string { return "fake-opted-out" }
func (a *optedOutAgent) Stop() error  { return nil }
func (a *optedOutAgent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *optedOutAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	return nil, nil
}
func (a *optedOutAgent) RotateOnContextPressure() bool { return false }
func (a *optedOutAgent) RotateThresholdPct() int       { return 0 }

var _ agentruntime.Agent = (*optedOutAgent)(nil)
var _ agentruntime.SessionRotatable = (*optedOutAgent)(nil)

func newRotateTestEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: "fake"},
			"execution":          {Type: "fake"},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:   "sub_rotate",
			Name: "rotate-test",
		}},
	}
	cfg.ApplyDefaults()
	return NewEngine(cfg, store), "sub_rotate:proxy"
}

// installRotateTestRuntime stamps manually constructed runtimes with the same
// effective-config fingerprint as production-created runtimes. This keeps the
// tests focused on turn/session teardown while preserving the production rule
// that an incompatible runtime must be replaced before the next turn.
func installRotateTestRuntime(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig, role string, rt *agentRuntime) {
	t.Helper()
	spec, err := engine.agentRuntimeSpec(sub, role)
	if err != nil {
		t.Fatal(err)
	}
	rt.configHash = spec.configHash
	if rt.agentType == "" {
		rt.agentType = spec.agentType
	}
	if rt.role == "" {
		rt.role = role
	}
	if rt.subID == "" {
		rt.subID = sub.ID
	}
	engine.runtimes[spec.key] = rt
}

// TestMaybeRotateForContextLoad_UnderThreshold verifies that an opt-in agent
// with input tokens below the configured threshold keeps running: no Close,
// no store mutation, no rotated event.
func TestMaybeRotateForContextLoad_UnderThreshold(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	events := make(chan string, 4)
	engine.SetBroadcast(func(evt string, _ any) { events <- evt })

	// 输入用满 70% window,低于 75% 阈值 → 不应 rotate。
	sess := newCtxUsageSession(&agentruntime.ContextUsage{
		InputTokens:   70_000,
		ContextWindow: 100_000,
	})
	rt := &agentRuntime{agent: &rotatableAgent{thresholdPct: 75}, session: sess}

	// 提前塞一个 stored session id,验证 rotate 不发生时它不会被误清。
	_ = engine.store.SetSession(sKey, "existing-thread-id")

	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if !sess.Alive() {
		t.Fatal("session must stay alive when usage is under threshold")
	}
	if rt.session == nil {
		t.Fatal("rt.session must not be cleared when usage is under threshold")
	}
	if got := engine.store.Session(sKey); got != "existing-thread-id" {
		t.Fatalf("stored session id must be preserved, got %q", got)
	}
	select {
	case evt := <-events:
		t.Fatalf("no event should fire under threshold, got %q", evt)
	default:
	}
}

// TestMaybeRotateForContextLoad_ConfigDisabled verifies that the runtime
// session_rotate switch disables context-pressure rotation as well as the
// size/body-limit rotation paths.
func TestMaybeRotateForContextLoad_ConfigDisabled(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	off := false
	engine.cfg.Runtime.SessionRotate.Enabled = &off
	engine.SetBroadcast(func(evt string, _ any) {
		t.Fatalf("no event should fire when session rotation is disabled, got %q", evt)
	})

	sess := newCtxUsageSession(&agentruntime.ContextUsage{
		InputTokens:   90_000,
		ContextWindow: 100_000,
	})
	rt := &agentRuntime{agent: &rotatableAgent{thresholdPct: 75}, session: sess}
	_ = engine.store.SetSession(sKey, "existing-thread-id")

	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if !sess.Alive() {
		t.Fatal("session must stay alive when session rotation is disabled")
	}
	if rt.session == nil {
		t.Fatal("rt.session must not be cleared when session rotation is disabled")
	}
	if got := engine.store.Session(sKey); got != "existing-thread-id" {
		t.Fatalf("stored session id must be preserved, got %q", got)
	}
}

// TestMaybeRotateForContextLoad_OverThreshold verifies rotation actually
// happens when an opt-in agent's input tokens cross the threshold:
// session.Close is invoked, rt.session is nil'd, the persisted session id is
// cleared, and a session_rotated event is broadcast so the UI can react.
func TestMaybeRotateForContextLoad_OverThreshold(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	type evt struct {
		name    string
		payload any
	}
	events := make(chan evt, 4)
	engine.SetBroadcast(func(name string, payload any) { events <- evt{name, payload} })

	// 输入 85K/100K = 85%,越过 75% 阈值 → rotate。
	sess := newCtxUsageSession(&agentruntime.ContextUsage{
		InputTokens:   85_000,
		ContextWindow: 100_000,
	})
	rt := &agentRuntime{agent: &rotatableAgent{thresholdPct: 75}, session: sess}
	engine.runtimes[sKey] = rt
	_ = engine.store.SetSession(sKey, "old-thread-id")

	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if sess.Alive() {
		t.Fatal("session must be closed after rotation")
	}
	if rt.session != nil {
		t.Fatal("rt.session must be nil so runAgentTurn will StartSession fresh")
	}
	if got := engine.store.Session(sKey); got != "" {
		t.Fatalf("stored session id must be cleared to force a new thread, got %q", got)
	}
	handoff, err := os.ReadFile(filepath.Join(
		ProxyWorkDir(engine.cfg.Runtime.DataDir, "sub_rotate"),
		filepath.FromSlash(sessionHandoffRelativePath),
	))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(handoff), "previous_session_id: rotate-test") {
		t.Fatalf("context rotation handoff missing previous session id:\n%s", handoff)
	}

	select {
	case e := <-events:
		if e.name != "session_rotated" {
			t.Fatalf("expected session_rotated event, got %q", e.name)
		}
		payload, ok := e.payload.(map[string]any)
		if !ok {
			t.Fatalf("session_rotated payload should be map[string]any, got %T", e.payload)
		}
		if payload["subscription_id"] != "sub_rotate" || payload["role"] != "proxy" {
			t.Fatalf("payload identity mismatch: %+v", payload)
		}
		if payload["reason"] != "context_near_window" {
			t.Fatalf("reason should be context_near_window, got %v", payload["reason"])
		}
	case <-time.After(time.Second):
		t.Fatal("session_rotated event was never broadcast")
	}
}

// TestMaybeRotateForContextLoad_NonRotatableAgentIsSkipped is the primary
// isolation test: even when the session reports usage way over the threshold
// AND implements ContextUsageReporter, an agent that has not opted in to
// SessionRotatable must NOT be rotated. This protects Claude Code and other
// self-managing agents (they hit their own /compact path instead).
func TestMaybeRotateForContextLoad_NonRotatableAgentIsSkipped(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	engine.SetBroadcast(func(evt string, _ any) {
		t.Fatalf("no event should fire when agent has not opted in, got %q", evt)
	})

	sess := newCtxUsageSession(&agentruntime.ContextUsage{
		InputTokens:   90_000,
		ContextWindow: 100_000,
	})
	rt := &agentRuntime{agent: &nonRotatableAgent{}, session: sess}
	_ = engine.store.SetSession(sKey, "claude-thread-id")

	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if !sess.Alive() {
		t.Fatal("non-rotatable agent's session must not be closed by rotate")
	}
	if rt.session == nil {
		t.Fatal("rt.session must not be cleared for non-rotatable agent")
	}
	if got := engine.store.Session(sKey); got != "claude-thread-id" {
		t.Fatalf("stored session id must survive for non-rotatable agent, got %q", got)
	}
}

// TestMaybeRotateForContextLoad_OptedOutAgentIsSkipped guards against a
// treat-interface-implementation-as-opt-in bug: presence of the interface
// alone is not authorisation — the method must return true. An agent that
// implements SessionRotatable but returns false must be treated as if it had
// never declared the interface.
func TestMaybeRotateForContextLoad_OptedOutAgentIsSkipped(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	engine.SetBroadcast(func(evt string, _ any) {
		t.Fatalf("no event should fire when RotateOnContextPressure returns false, got %q", evt)
	})

	sess := newCtxUsageSession(&agentruntime.ContextUsage{
		InputTokens:   90_000,
		ContextWindow: 100_000,
	})
	rt := &agentRuntime{agent: &optedOutAgent{}, session: sess}

	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if !sess.Alive() {
		t.Fatal("opted-out agent's session must not be closed by rotate")
	}
	if rt.session == nil {
		t.Fatal("rt.session must not be cleared for opted-out agent")
	}
}

// TestMaybeRotateForContextLoad_NonReporterSession verifies that opt-in agents
// whose sessions do not implement ContextUsageReporter are left alone (no
// panic, no rotate). The rotate policy needs an actual usage signal to act on.
func TestMaybeRotateForContextLoad_NonReporterSession(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	engine.SetBroadcast(func(string, any) {
		t.Fatal("no event should fire when session cannot report context usage")
	})

	sess := &stubSession{agent: &stubAgent{}, events: make(chan agentruntime.Event, 1)}
	rt := &agentRuntime{agent: &rotatableAgent{thresholdPct: 75}, session: sess}

	// stubSession 不实现 ContextUsageReporter,即使 agent opted in,helper 也
	// 应静默 no-op(缺少判据不做假设)。
	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if !sess.Alive() {
		t.Fatal("stub session must not be closed by rotate check")
	}
	if rt.session == nil {
		t.Fatal("rt.session must not be cleared for non-reporter session")
	}
}

// TestMaybeRotateForContextLoad_UnknownContextWindow guards against divide-by-zero
// / spurious rotation when the agent has not yet learned the model window
// (fresh session, first turn, rollout not yet flushed).
func TestMaybeRotateForContextLoad_UnknownContextWindow(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	engine.SetBroadcast(func(string, any) {
		t.Fatal("no rotation before context window is known")
	})

	sess := newCtxUsageSession(&agentruntime.ContextUsage{InputTokens: 999_999, ContextWindow: 0})
	rt := &agentRuntime{agent: &rotatableAgent{thresholdPct: 75}, session: sess}

	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if !sess.Alive() {
		t.Fatal("session must not be closed when ContextWindow is unknown (0)")
	}
	if rt.session == nil {
		t.Fatal("rt.session must not be cleared when ContextWindow is unknown (0)")
	}
}

// TestMaybeRotateForContextLoad_AgentThresholdRecommendationIsHonoured
// verifies that when an opt-in agent returns a non-default RotateThresholdPct
// (e.g. codex recommends 75), the harness uses THAT value — not its own
// fallback default. Otherwise SessionRotatable.RotateThresholdPct would be
// vestigial and every rotatable agent would share one hardcoded number, which
// is exactly the coupling the interface exists to prevent.
func TestMaybeRotateForContextLoad_AgentThresholdRecommendationIsHonoured(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	events := make(chan map[string]any, 4)
	engine.SetBroadcast(func(_ string, payload any) {
		if m, ok := payload.(map[string]any); ok {
			events <- m
		}
	})

	// Agent recommends a lax 90 % threshold. Session at 85 % must NOT be
	// rotated (85 < 90): the harness must obey the agent's recommendation
	// rather than fall back to its more conservative default of 60.
	sess := newCtxUsageSession(&agentruntime.ContextUsage{
		InputTokens:   85_000,
		ContextWindow: 100_000,
	})
	rt := &agentRuntime{agent: &rotatableAgent{thresholdPct: 90}, session: sess}
	_ = engine.store.SetSession(sKey, "stable-thread-id")

	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if !sess.Alive() {
		t.Fatal("session must not be closed: 85 % load is below agent-recommended 90 % threshold")
	}
	if rt.session == nil {
		t.Fatal("rt.session must not be cleared under agent-recommended threshold")
	}
	if got := engine.store.Session(sKey); got != "stable-thread-id" {
		t.Fatalf("stored session id must survive, got %q", got)
	}
	select {
	case evt := <-events:
		t.Fatalf("no event should fire when load is below agent threshold, got %+v", evt)
	default:
	}
}

// TestMaybeRotateForContextLoad_AgentZeroThresholdFallsBackToHarnessDefault
// verifies the "no opinion" contract of RotateThresholdPct: return 0 (or any
// value <= the harness pre-gate) means "no opinion, harness picks". Session
// at 75 % load must rotate at the 70 % harness floor. The emitted event must
// additionally carry `threshold_source: "harness_default"` so operators can
// tell which side chose the number.
func TestMaybeRotateForContextLoad_AgentZeroThresholdFallsBackToHarnessDefault(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	got := make(chan map[string]any, 4)
	engine.SetBroadcast(func(name string, payload any) {
		if name != "session_rotated" {
			return
		}
		if m, ok := payload.(map[string]any); ok {
			got <- m
		}
	})

	sess := newCtxUsageSession(&agentruntime.ContextUsage{
		InputTokens:   75_000,
		ContextWindow: 100_000,
	})
	rt := &agentRuntime{agent: &rotatableAgent{thresholdPct: 0}, session: sess}
	engine.runtimes[sKey] = rt
	_ = engine.store.SetSession(sKey, "will-be-cleared")

	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if sess.Alive() {
		t.Fatal("session must be closed: 75 % load exceeds harness pre-gate 70 % fallback")
	}
	if rt.session != nil {
		t.Fatal("rt.session must be nil after rotate")
	}

	select {
	case payload := <-got:
		if src := payload["threshold_source"]; src != "harness_default" {
			t.Errorf("threshold_source = %v, want harness_default (agent returned 0)", src)
		}
		if pct := payload["threshold_pct"]; pct != proxySessionRotateMinPct {
			t.Errorf("threshold_pct = %v, want %d (harness pre-gate == fallback)", pct, proxySessionRotateMinPct)
		}
	case <-time.After(time.Second):
		t.Fatal("session_rotated event was never broadcast")
	}
}

// TestMaybeRotateForContextLoad_PreGateBlocksLowLoad guards the harness
// pre-gate: even when an opt-in agent recommends a threshold *below* the
// pre-gate (65 %), the harness must not rotate before its own 70 % floor
// is crossed. This protects upstream KV-cache prefix reuse — rotating
// early would throw away accumulated cache that's still cheap to keep.
func TestMaybeRotateForContextLoad_PreGateBlocksLowLoad(t *testing.T) {
	engine, sKey := newRotateTestEngine(t)
	engine.SetBroadcast(func(evt string, _ any) {
		t.Fatalf("no event should fire below the 70 %% pre-gate, got %q", evt)
	})

	// Agent asks for 65 % but harness minimum is 70 %; session sits at 65 %.
	// Both "agent wants to rotate now" and "session hit agent threshold" are
	// true — but the pre-gate must veto until 70 % is reached.
	sess := newCtxUsageSession(&agentruntime.ContextUsage{
		InputTokens:   65_000,
		ContextWindow: 100_000,
	})
	rt := &agentRuntime{agent: &rotatableAgent{thresholdPct: 65}, session: sess}
	_ = engine.store.SetSession(sKey, "stays-alive")

	engine.maybeRotateForContextLoad("sub_rotate", "proxy", sKey, rt)

	if !sess.Alive() {
		t.Fatal("session must stay alive below pre-gate even if agent asked for lower threshold")
	}
	if rt.session == nil {
		t.Fatal("rt.session must not be cleared below pre-gate")
	}
	if got := engine.store.Session(sKey); got != "stays-alive" {
		t.Fatalf("stored session id must survive, got %q", got)
	}
}

func TestCleanupOwnedProxyProcessStopsPidfileProcess(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	pidFile := proxyPIDFile(engine.cfg.Runtime.DataDir, sub.ID)
	if err := os.WriteFile(pidFile, []byte(`{"pid":12345,"identity":"owned"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var killed int
	engine.proxyProcessAlive = func(pid int) bool { return pid == 12345 }
	engine.proxyProcessIdentityForTest = func(int) (string, error) { return "owned", nil }
	engine.proxyProcessKiller = func(pid int) error {
		killed = pid
		return nil
	}

	engine.cleanupOwnedProxyProcess(sub.ID)

	if killed != 12345 {
		t.Fatalf("killed pid = %d, want 12345", killed)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("pidfile should be removed, stat err = %v", err)
	}
}

func TestCloseRuntimeSessionForgetsMatchingProxyPidfile(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(nil)
	sess.pid = 24680
	pidFile := proxyPIDFile(engine.cfg.Runtime.DataDir, sub.ID)
	if err := os.WriteFile(pidFile, []byte("24680"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := &agentRuntime{subID: sub.ID, role: "proxy", session: sess}

	engine.closeRuntimeSession(sub.ID, "proxy", rt)

	if sess.Alive() {
		t.Fatal("session should be closed")
	}
	if rt.session != nil {
		t.Fatal("runtime session should be nil")
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("pidfile should be removed, stat err = %v", err)
	}
}

func TestResetRuntimesClosesProxySessionAndPidfile(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(nil)
	sess.pid = 11223
	engine.runtimes[sessionKey(sub.ID, "proxy")] = &agentRuntime{
		agent:   &nonRotatableAgent{},
		session: sess,
		role:    "proxy",
		subID:   sub.ID,
	}
	pidFile := proxyPIDFile(engine.cfg.Runtime.DataDir, sub.ID)
	if err := os.WriteFile(pidFile, []byte("11223"), 0o644); err != nil {
		t.Fatal(err)
	}

	engine.ResetRuntimes()

	if sess.Alive() {
		t.Fatal("ResetRuntimes should close proxy session")
	}
	if _, ok := engine.runtimes[sessionKey(sub.ID, "proxy")]; ok {
		t.Fatal("ResetRuntimes should clear proxy runtime")
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("pidfile should be removed, stat err = %v", err)
	}
}

func TestServerCloseClosesLiveRuntimeOnce(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(nil)
	engine.runtimes[sessionKey(sub.ID, "proxy")] = &agentRuntime{
		agent:   &nonRotatableAgent{},
		session: sess,
		role:    "proxy",
		subID:   sub.ID,
	}
	server := &Server{engine: engine}

	server.Close()
	server.Close()

	if sess.Alive() {
		t.Fatal("Server.Close should close live Agent sessions")
	}
	if len(engine.runtimes) != 0 {
		t.Fatalf("Server.Close retained runtimes: %#v", engine.runtimes)
	}
}

func TestRunAgentTurnCanceledClosesSession(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(nil)
	rt := &agentRuntime{
		agent:     &nonRotatableAgent{},
		session:   sess,
		agentType: "fake",
		role:      "proxy",
	}
	installRotateTestRuntime(t, engine, sub, "proxy", rt)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := engine.runAgentTurn(ctx, sub, "item-canceled", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "hello"), nil)
	if err == nil {
		t.Fatal("runAgentTurn should return a cancellation error")
	}
	if sess.Alive() {
		t.Fatal("canceled turn should close the session")
	}
	if rt.session != nil {
		t.Fatal("canceled turn should nil rt.session")
	}
}

func TestRunAgentTurnEventErrorClosesProxySessionAndPidfile(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(nil)
	sess.pid = 13579
	sess.events <- agentruntime.Event{Type: agentruntime.EventError, Content: "Model quota exceeded or balance insufficient"}
	rt := &agentRuntime{
		agent:     &nonRotatableAgent{},
		session:   sess,
		agentType: "fake",
		role:      "proxy",
		subID:     sub.ID,
	}
	installRotateTestRuntime(t, engine, sub, "proxy", rt)
	pidFile := proxyPIDFile(engine.cfg.Runtime.DataDir, sub.ID)
	if err := os.WriteFile(pidFile, []byte("13579"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := engine.runAgentTurn(context.Background(), sub, "item-error", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "hello"), nil)
	if err == nil {
		t.Fatal("runAgentTurn should return event error")
	}
	if sess.Alive() {
		t.Fatal("event error should close the session")
	}
	if rt.session != nil {
		t.Fatal("event error should nil rt.session")
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("pidfile should be removed, stat err = %v", err)
	}
}

func TestRunAgentTurnClosedEventsForgetsProxyPidfile(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(nil)
	sess.pid = 97531
	sess.closeOnSend = true
	rt := &agentRuntime{
		agent:     &nonRotatableAgent{},
		session:   sess,
		agentType: "fake",
		role:      "proxy",
		subID:     sub.ID,
	}
	installRotateTestRuntime(t, engine, sub, "proxy", rt)
	pidFile := proxyPIDFile(engine.cfg.Runtime.DataDir, sub.ID)
	if err := os.WriteFile(pidFile, []byte("97531"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := engine.runAgentTurn(context.Background(), sub, "item-closed", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "hello"), nil)
	if err == nil {
		t.Fatal("runAgentTurn should return session closed error")
	}
	if rt.session != nil {
		t.Fatal("closed events should nil rt.session")
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("pidfile should be removed, stat err = %v", err)
	}
}

func TestRunAgentTurnRemembersProxyPIDAfterSend(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(nil)
	engine.proxyProcessIdentityForTest = func(int) (string, error) { return "owned", nil }
	sess.pidOnSend = 4242
	sess.resultOnSend = true
	rt := &agentRuntime{
		agent:     &nonRotatableAgent{},
		session:   sess,
		agentType: "fake",
		role:      "proxy",
		subID:     sub.ID,
	}
	installRotateTestRuntime(t, engine, sub, "proxy", rt)

	seedTurnOutputItem(t, engine, "item-ok")
	if _, err := engine.runAgentTurn(context.Background(), sub, "item-ok", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "hello"), nil); err != nil {
		t.Fatalf("runAgentTurn returned error: %v", err)
	}
	data, err := os.ReadFile(proxyPIDFile(engine.cfg.Runtime.DataDir, sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if got := readProxyProcessRecord(data); got.PID != 4242 || got.Identity != "owned" {
		t.Fatalf("pidfile = %+v, want 4242/owned", got)
	}
}

func TestRunAgentTurnPreservingSessionSkipsContextRotation(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	sub := engine.cfg.Subscriptions[0]
	sess := newCtxUsageSession(&agentruntime.ContextUsage{
		InputTokens:   90_000,
		ContextWindow: 100_000,
	})
	sess.resultOnSend = true
	rt := &agentRuntime{
		agent:     &rotatableAgent{thresholdPct: 75},
		session:   sess,
		agentType: "fake",
		role:      "proxy",
		subID:     sub.ID,
	}
	installRotateTestRuntime(t, engine, sub, "proxy", rt)

	seedTurnOutputItem(t, engine, "item-recovery")
	result, err := engine.runAgentTurnPreservingSession(context.Background(), sub, "item-recovery", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_recovery", "recover"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result != "ok" {
		t.Fatalf("preserving turn result = %q, want ok", result)
	}
	if !sess.Alive() || rt.session != sess {
		t.Fatal("preserving recovery turn rotated away from the live session")
	}
}
