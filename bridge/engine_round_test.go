package bridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// roundTestTimeout 是 reaction/round 系列测试的统一等待预算。生产侧
// trigger reaction 清理预算是 15s（triggerReactionCleanupTimeout），测试在
// 高负载并发下子进程 spawn 延迟可达秒级，沿用旧的 2s 预算会确定性 flake
// （issue #696088）。
const roundTestTimeout = 15 * time.Second

// lateFatal 用于在测试已经结束后才触发的 goroutine 内失败：不能调用
// t.Fatalf（会 panic "Fail in goroutine after test completed" 并炸掉整个
// 测试二进制），改为抛出本哨兵错误并由 stubSession.Send 的 goroutine 兜底
// recover。
var lateFatal = errors.New("late test fatal")

// lateT 守卫运行在 engine goroutine 中的测试闭包：测试结束前行为与 *testing.T
// 一致；测试结束后失败只记录日志，不再调用 testing 的 Fail（Go 会对测试结束后
// 的 Fail 直接 panic）。
type lateT struct {
	t    *testing.T
	done atomic.Bool
}

func newLateT(t *testing.T) *lateT {
	lt := &lateT{t: t}
	t.Cleanup(func() { lt.done.Store(true) })
	return lt
}

func (lt *lateT) finished() bool { return lt.done.Load() }

func (lt *lateT) Error(args ...any) {
	if lt.finished() {
		lt.t.Log(append([]any{"late reaction error after test completed:"}, args...)...)
		return
	}
	lt.t.Error(args...)
}

func (lt *lateT) Errorf(format string, args ...any) {
	if lt.finished() {
		lt.t.Logf("late reaction error after test completed: "+format, args...)
		return
	}
	lt.t.Errorf(format, args...)
}

func (lt *lateT) Fatalf(format string, args ...any) {
	if lt.finished() {
		lt.t.Logf("late reaction fatal after test completed: "+format, args...)
		panic(lateFatal)
	}
	lt.t.Fatalf(format, args...)
}

// ---- stub agent ----

// stubBehavior 决定一次 Send 的响应：返回文本，或挂起直到被打断。
type stubBehavior struct {
	respond func(prompt string) string // 返回 result 文本
	hang    bool                       // 挂起：不发 result，等 Interrupt/Close
	events  []agentruntime.Event       // 在最终 result 前发出的合成事件
	// eventsOnly sends the synthetic events without a terminal result.
	eventsOnly bool
	// afterEvents is a deterministic test barrier between intermediate events
	// and the terminal EventResult.
	afterEvents func()
	// terminalError emits a real EventError instead of EventResult. Tool-result
	// failures deliberately stay in events because they are recoverable turn
	// observations, not transport/session failures.
	terminalError error
	// midTurnCheckpoint 为 true 时，在真正的 EventResult{Done:true} 之前先发
	// 一个 EventResult{Done:false}。用于模拟 Claude Code 的 mid-turn 压缩事件，
	// 验证 runAgentTurn 不会被 Done=false 提前结束。
	midTurnCheckpoint bool
}

type stubAgent struct {
	mu              sync.Mutex
	behaviors       []stubBehavior // 每次 Send 消费一个；耗尽后复用最后一个
	sessions        []*stubSession
	startSessionIDs []string
	startStarted    chan struct{}
	startRelease    chan struct{}
	startHook       func(string)
	startOnce       sync.Once
	sendStarted     chan struct{}
	sendRelease     chan struct{}
	sendOnce        sync.Once
	prompts         []string
	steers          []string
	imageLens       []int
	steerable       bool
	sessionNameErr  error
}

type startBoundEnvAgent struct {
	*stubAgent
	envMu      sync.Mutex
	pendingEnv []string
	startEnvs  [][]string
}

func (a *startBoundEnvAgent) SessionEnvIsStartBound() {}

func (a *startBoundEnvAgent) SetSessionEnv(env []string) {
	a.envMu.Lock()
	a.pendingEnv = append([]string(nil), env...)
	a.envMu.Unlock()
}

func (a *startBoundEnvAgent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	a.envMu.Lock()
	a.startEnvs = append(a.startEnvs, append([]string(nil), a.pendingEnv...))
	a.envMu.Unlock()
	return a.stubAgent.StartSession(ctx, sessionID)
}

func (a *startBoundEnvAgent) capturedStartEnvs() [][]string {
	a.envMu.Lock()
	defer a.envMu.Unlock()
	result := make([][]string, len(a.startEnvs))
	for index := range a.startEnvs {
		result[index] = append([]string(nil), a.startEnvs[index]...)
	}
	return result
}

type stubSession struct {
	agent        *stubAgent
	events       chan agentruntime.Event
	eventsMu     sync.RWMutex
	closed       atomic.Bool
	interrupted  atomic.Bool
	permissionMu sync.Mutex
	permissions  []agentruntime.PermissionResult
	closeStarted chan struct{}
	closeRelease chan struct{}
	closeOnce    sync.Once
	nameMu       sync.Mutex
	name         string
	nameErr      error
}

func (a *stubAgent) Name() string           { return "stub" }
func (a *stubAgent) Stop() error            { return nil }
func (a *stubAgent) SetSessionEnv([]string) {}
func (a *stubAgent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}

func (a *stubAgent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	s := &stubSession{agent: a, events: make(chan agentruntime.Event, 16), nameErr: a.sessionNameErr}
	a.mu.Lock()
	a.sessions = append(a.sessions, s)
	a.startSessionIDs = append(a.startSessionIDs, sessionID)
	a.mu.Unlock()
	if a.startHook != nil {
		a.startHook(sessionID)
	}
	if a.startStarted != nil {
		a.startOnce.Do(func() { close(a.startStarted) })
	}
	if a.startRelease != nil {
		<-a.startRelease
	}
	if a.steerable {
		return &steerableStubSession{stubSession: s}, nil
	}
	return s, nil
}

func (a *stubAgent) StartToollessSession(ctx context.Context) (agentruntime.AgentSession, error) {
	return a.StartSession(ctx, "")
}

func (s *stubSession) SetSessionName(name string) error {
	s.nameMu.Lock()
	defer s.nameMu.Unlock()
	s.name = name
	return s.nameErr
}

func (s *stubSession) sessionName() string {
	s.nameMu.Lock()
	defer s.nameMu.Unlock()
	return s.name
}

func (a *stubAgent) nextBehavior() stubBehavior {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.behaviors) == 0 {
		// 默认行为：本轮不调任何 CLI 工具、也无需回复。用纯 NO_REPLY 信号
		// 表达（与 proxy 的 CLI 工具协议一致），触发 engine 的 no-reply → ignore。
		// 旧默认返回 `{"action":"ignore"}` JSON，依赖 looksLikeNoReply 的裸子串
		// 匹配 "ignore" 才被判 ignore；收紧匹配后不再靠巧合，故显式用 NO_REPLY。
		return stubBehavior{respond: func(string) string {
			return "NO_REPLY"
		}}
	}
	b := a.behaviors[0]
	if len(a.behaviors) > 1 {
		a.behaviors = a.behaviors[1:]
	}
	return b
}

func (a *stubAgent) recordPrompt(p string) {
	a.mu.Lock()
	a.prompts = append(a.prompts, p)
	a.mu.Unlock()
}

func (a *stubAgent) recordImages(images []agentruntime.ImageAttachment) {
	a.mu.Lock()
	a.imageLens = append(a.imageLens, len(images))
	a.mu.Unlock()
}

func (a *stubAgent) latestSessionName() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.sessions) == 0 {
		return ""
	}
	return a.sessions[len(a.sessions)-1].sessionName()
}

func (a *stubAgent) promptCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.prompts)
}

func (a *stubAgent) recordSteer(prompt string) {
	a.mu.Lock()
	a.steers = append(a.steers, prompt)
	a.mu.Unlock()
}

func (a *stubAgent) steerCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.steers)
}

func (a *stubAgent) steerPrompts() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.steers...)
}

func (a *stubAgent) startedSessionIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.startSessionIDs...)
}

func (s *stubSession) Send(prompt string, images []agentruntime.ImageAttachment, _ []agentruntime.FileAttachment) error {
	if s.closed.Load() {
		return fmt.Errorf("closed")
	}
	s.agent.recordPrompt(prompt)
	s.agent.recordImages(images)
	if s.agent.sendStarted != nil {
		s.agent.sendOnce.Do(func() { close(s.agent.sendStarted) })
	}
	if s.agent.sendRelease != nil {
		<-s.agent.sendRelease
	}
	b := s.agent.nextBehavior()
	if b.hang {
		return nil // 挂起，等 interrupt/close
	}
	go func() {
		defer func() {
			// respond 闭包可能在测试结束后才被调度（超时失败后轮次仍在途）。
			// lateT 会把迟到失败转成 lateFatal 哨兵；这里兜底 recover，避免
			// panic 炸掉整个测试二进制（issue #696088）。
			if r := recover(); r != nil && r != lateFatal {
				panic(r)
			}
		}()
		text := ""
		if b.respond != nil {
			text = b.respond(prompt)
		}
		if !s.emitBehaviorEvents(b.events) {
			return
		}
		if b.afterEvents != nil {
			b.afterEvents()
		}
		if b.terminalError != nil {
			s.emitEvent(agentruntime.Event{Type: agentruntime.EventError, Error: b.terminalError})
			return
		}
		if b.eventsOnly {
			return
		}
		if b.midTurnCheckpoint {
			// mid-turn checkpoint 事件（Claude Code 压缩场景）,不携带最终答案,
			// 只是提醒调用方"仍在轮次中"。Done=false,不应结束轮次。
			if !s.emitEvent(agentruntime.Event{
				Type:      agentruntime.EventResult,
				Content:   "",
				SessionID: "stub-session",
				Done:      false,
			}) {
				return
			}
		}
		s.emitEvent(agentruntime.Event{Type: agentruntime.EventResult, Content: text, SessionID: "stub-session", Done: true})
	}()
	return nil
}

func (s *stubSession) Interrupt() error {
	s.interrupted.Store(true)
	return nil
}

func (s *stubSession) CaptureTurnInterrupt() (func() error, bool) {
	if s.closed.Load() {
		return nil, false
	}
	return func() error { return s.Interrupt() }, true
}

func (s *stubSession) RespondPermission(_ string, result agentruntime.PermissionResult) error {
	s.permissionMu.Lock()
	s.permissions = append(s.permissions, result)
	s.permissionMu.Unlock()
	return nil
}
func (s *stubSession) Events() <-chan agentruntime.Event { return s.events }
func (s *stubSession) CurrentSessionID() string          { return "stub-session" }
func (s *stubSession) Alive() bool                       { return !s.closed.Load() }
func (s *stubSession) emitBehaviorEvents(events []agentruntime.Event) bool {
	for _, evt := range events {
		if !s.emitEvent(evt) {
			return false
		}
		if evt.Type == agentruntime.EventError {
			return false
		}
	}
	return true
}
func (s *stubSession) emitEvent(evt agentruntime.Event) bool {
	s.eventsMu.RLock()
	defer s.eventsMu.RUnlock()
	if s.closed.Load() {
		return false
	}
	s.events <- evt
	return true
}
func (s *stubSession) Close() error {
	if s.closeStarted != nil {
		s.closeOnce.Do(func() { close(s.closeStarted) })
	}
	if s.closeRelease != nil {
		<-s.closeRelease
	}
	s.eventsMu.Lock()
	if s.closed.CompareAndSwap(false, true) {
		close(s.events)
	}
	s.eventsMu.Unlock()
	return nil
}

var _ agentruntime.Interruptible = (*stubSession)(nil)
var _ agentruntime.TurnInterruptCapturer = (*stubSession)(nil)

type steerableStubSession struct {
	*stubSession
}

func (s *steerableStubSession) Steer(prompt string, images []agentruntime.ImageAttachment, _ []agentruntime.FileAttachment) error {
	if s.closed.Load() {
		return fmt.Errorf("closed")
	}
	s.agent.recordSteer(prompt)
	s.agent.recordImages(images)
	b := s.agent.nextBehavior()
	if b.hang {
		return nil
	}
	go func() {
		text := b.respond(prompt)
		if !s.emitBehaviorEvents(b.events) {
			return
		}
		if b.afterEvents != nil {
			b.afterEvents()
		}
		if b.terminalError != nil {
			s.emitEvent(agentruntime.Event{Type: agentruntime.EventError, Error: b.terminalError})
			return
		}
		s.emitEvent(agentruntime.Event{Type: agentruntime.EventResult, Content: text, SessionID: "stub-session", Done: true})
	}()
	return nil
}

func (s *steerableStubSession) CaptureTurnSteer() (func(string, []agentruntime.ImageAttachment, []agentruntime.FileAttachment) error, bool) {
	if s.closed.Load() {
		return nil, false
	}
	return s.Steer, true
}

var _ agentruntime.TurnSteerer = (*steerableStubSession)(nil)
var _ agentruntime.TurnSteerCapturer = (*steerableStubSession)(nil)

type strictCloseSession struct {
	events      chan agentruntime.Event
	closeCount  atomic.Int32
	closeStart  chan struct{}
	closeFinish chan struct{}
}

func (s *strictCloseSession) Send(string, []agentruntime.ImageAttachment, []agentruntime.FileAttachment) error {
	return nil
}
func (s *strictCloseSession) RespondPermission(string, agentruntime.PermissionResult) error {
	return nil
}
func (s *strictCloseSession) Events() <-chan agentruntime.Event { return s.events }
func (s *strictCloseSession) CurrentSessionID() string          { return "strict" }
func (s *strictCloseSession) Alive() bool                       { return true }
func (s *strictCloseSession) Close() error {
	if s.closeCount.Add(1) != 1 {
		panic("strictCloseSession closed twice")
	}
	close(s.closeStart)
	<-s.closeFinish
	return nil
}

// ---- helpers ----

// extractItemID 从 buildIncomingUserMessage 生成的 prompt 中提取 item_id。
func extractItemID(prompt string) string {
	prefix := "当前轮次 item_id: "
	idx := strings.Index(prompt, prefix)
	if idx < 0 {
		return ""
	}
	rest := prompt[idx+len(prefix):]
	end := strings.IndexByte(rest, '\n')
	if end < 0 {
		return strings.TrimSpace(rest)
	}
	return strings.TrimSpace(rest[:end])
}

// extractTestItemID mirrors the production subscription Turn Context for
// stub agents. Group/approval prompts still expose their explicit item ID;
// direct auto/always prompts intentionally do not.
func extractTestItemID(prompt string, engine *Engine) string {
	if itemID := extractItemID(prompt); itemID != "" {
		return itemID
	}
	if engine == nil {
		return ""
	}
	active := engine.activeProxyItemIDs()
	if len(active) == 1 {
		return active[0]
	}
	return ""
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func newRoundTestEngine(t *testing.T, agent agentruntime.Agent) (*Engine, dingconfig.SubscriptionConfig) {
	t.Helper()
	agentType := fmt.Sprintf("stub-%s-%d", strings.ToLower(t.Name()), time.Now().UnixNano())
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: agentType},
			"execution":          {Type: agentType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:         "sub_test",
			Name:       "测试订阅",
			Platform:   "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			Mode:       dingconfig.ModeTranslatePrivate,
			SendPolicy: dingconfig.SendPolicyApproval,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	t.Cleanup(func() { drainEngine(engine) })
	return engine, cfg.Subscriptions[0]
}

func TestStartBoundProxySessionRefreshesCapabilityAndResumesSameSession(t *testing.T) {
	agent := &startBoundEnvAgent{stubAgent: &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { return "first" }},
		{respond: func(string) string { return "second" }},
	}}}
	engine, sub := newRoundTestEngine(t, agent)

	for _, itemID := range []string{"turn-env-1", "turn-env-2"} {
		seedTurnOutputItem(t, engine, itemID)
		prompt := buildDirectiveOnlyProxyTurnInput(sub, "test_turn", itemID)
		if _, err := engine.runAgentTurn(context.Background(), sub, itemID, "proxy", prompt, nil); err != nil {
			t.Fatalf("run %s: %v", itemID, err)
		}
		rt, _, err := engine.runtimeFor(sub, "proxy")
		if err != nil {
			t.Fatal(err)
		}
		rt.mu.Lock()
		retained := rt.session != nil
		rt.mu.Unlock()
		if retained {
			t.Fatal("completed start-bound proxy retained a process")
		}
		if engine.store.Session(engine.runtimeKey(sub, "proxy")) != "stub-session" {
			t.Fatal("release lost persisted session identity")
		}
	}

	envs := agent.capturedStartEnvs()
	agent.mu.Lock()
	startIDs := append([]string(nil), agent.startSessionIDs...)
	agent.mu.Unlock()
	if len(envs) != 2 || len(startIDs) != 2 {
		t.Fatalf("starts = %d env snapshots / %d ids, want two", len(envs), len(startIDs))
	}
	capability := func(env []string) string {
		prefix := ProxyTurnCapabilityEnv + "="
		for _, entry := range env {
			if strings.HasPrefix(entry, prefix) {
				return strings.TrimPrefix(entry, prefix)
			}
		}
		return ""
	}
	firstCapability, secondCapability := capability(envs[0]), capability(envs[1])
	if firstCapability == "" || secondCapability == "" || firstCapability == secondCapability {
		t.Fatalf("per-Turn capabilities = %q / %q, want distinct non-empty values", firstCapability, secondCapability)
	}
	if startIDs[0] != "" || startIDs[1] != "stub-session" {
		t.Fatalf("StartSession ids = %#v, want fresh then resume same persisted session", startIDs)
	}
}

// drainEngine 等待所有在途轮次结束、join 在途 trigger reaction adds 并停掉
// 聚合窗计时器，防止轮次 goroutine 或 fake dws 子进程在 TempDir 清理时仍在
// 运行（cleanup 报 directory not empty / signal: killed）。预算对齐
// roundTestTimeout：高负载下轮次收尾本身就可能超过旧的 2s 预算。
func drainEngine(e *Engine) {
	e.mu.Lock()
	for _, proc := range e.executionProcesses {
		if proc != nil && proc.watchdog != nil {
			proc.watchdog.Stop()
		}
	}
	e.executionProcesses = map[string]*externalExecuteProcess{}
	e.mu.Unlock()
	deadline := time.Now().Add(roundTestTimeout)
	for time.Now().Before(deadline) {
		if e.roundWorkers.Load() != 0 || e.executionWatchdogWorkers.Load() != 0 {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		e.mu.Lock()
		workers := make([]*subWorker, 0, len(e.workers))
		for _, w := range e.workers {
			workers = append(workers, w)
		}
		e.mu.Unlock()
		busy := false
		for _, w := range workers {
			w.mu.Lock()
			if len(w.running) > 0 || w.pendingReactionAdds > 0 {
				busy = true
			} else if w.timer != nil {
				w.timer.Stop()
				w.timer = nil
				w.pendingMsgs, w.pendingReactions, w.pendingInstr = nil, nil, nil
			}
			w.mu.Unlock()
		}
		if !busy {
			joinReactionAdds(workers)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.mu.Lock()
	workers := make([]*subWorker, 0, len(e.workers))
	for _, w := range e.workers {
		workers = append(workers, w)
	}
	e.mu.Unlock()
	joinReactionAdds(workers)
}

// joinReactionAdds 等待 worker 在途的 AddEmoji/RemoveEmoji 结束。慢 reaction
// 测试的 release 门闩由 t.Cleanup 写入，而本函数在更晚注册的 drainEngine
// cleanup 中运行（LIFO），因此这里阻塞等待是有界的。
func joinReactionAdds(workers []*subWorker) {
	for _, w := range workers {
		w.mu.Lock()
		pending := w.pendingReactionAdds > 0
		w.mu.Unlock()
		if !pending {
			continue
		}
		_ = w.waitForTriggerReactionAdds(context.Background())
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for: %s", msg)
}

func writeTestPNG(t *testing.T, path string) {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeDWSBin 生成一个直接成功的假 dws 可执行文件。
func fakeDWSBin(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"profile list\" ]; then echo '{\"success\":true,\"primaryProfile\":\"corp-test\",\"currentProfile\":\"corp-test\",\"profiles\":[{\"corpId\":\"corp-test\",\"status\":\"active\"}]}'; exit 0; fi\necho '{\"result\":{}}'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeDWSBinReturningMessage(t *testing.T, msg platformapi.Message) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "dws")
	payload := map[string]any{
		"success": true,
		"result": map[string]any{
			"conversationMessagesList": []map[string]any{{
				"openConversationId": msg.ConversationID,
				"singleChat":         false,
				"messages": []map[string]any{{
					"openMessageId":        msg.ID,
					"openConversationId":   msg.ConversationID,
					"sender":               msg.Sender,
					"senderUserId":         msg.SenderUserID,
					"senderOpenDingTalkId": msg.SenderOpenID,
					"content":              msg.Content,
					"createTime":           msg.CreateTime,
					"timestamp":            msg.CreateTimeUnixMilli,
				}},
			}},
		},
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *)
    cat <<'JSON'
%s
JSON
    ;;
esac
`, string(payloadBytes))
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func newPollOnceCCStandCommandEngine(t *testing.T, agent *stubAgent, msg platformapi.Message) (*Engine, *Store) {
	t.Helper()
	agentType := fmt.Sprintf("stub-ccstand-command-%s-%d", strings.ToLower(t.Name()), time.Now().UnixNano())
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ListenInterval = 10 * time.Millisecond
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Agents = map[string]dingconfig.AgentConfig{
		"subscription_proxy": {Type: agentType},
		"execution":          {Type: agentType},
	}
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(fakeDWSBinReturningMessage(t, msg)),
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:           "sub-command",
		Name:         "命令测试群",
		Platform:     "dingtalkdws",
		Source:       dingconfig.SourceConfig{Type: "group", Target: "cid-command"},
		Mode:         dingconfig.ModeTranslatePrivate,
		SendPolicy:   dingconfig.SendPolicyApproval,
		ProxyAgent:   "subscription_proxy",
		TriggerScope: "others",
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SetConversationScanCursor("sub-command", msg.CreateTimeUnixMilli); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{OpenID: "open-self", UserID: "user-self", Name: "我"})
	engine.SetBatchWindow(5 * time.Millisecond)
	t.Cleanup(func() { drainEngine(engine) })
	return engine, store
}

func testMessage(id, content string) platformapi.Message {
	return platformapi.Message{ID: id, OpenMessageID: id, Sender: "对方", Content: content}
}

func soleOpenItem(e *Engine) *InboxItem {
	for _, item := range e.store.ListInbox() {
		if !item.Direct {
			return item
		}
	}
	return nil
}

// ---- tests ----

func TestRunAgentTurnFreshProxyIncludesColdStartContext(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	proxyDir := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	if err := os.MkdirAll(filepath.Join(proxyDir, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxyDir, "memory.md"), []byte("长期记忆：继续推进 MR"), 0o644); err != nil {
		t.Fatal(err)
	}
	summary := "## 2026-07-20 10:00\n结论：继续核对\n"
	if err := os.WriteFile(filepath.Join(proxyDir, "memory", "session-summary.md"), []byte(summary), 0o644); err != nil {
		t.Fatal(err)
	}
	var summarySeenAtStart string
	agent.startHook = func(string) {
		data, err := os.ReadFile(filepath.Join(proxyDir, "memory", "session-summary.md"))
		if err != nil {
			t.Fatal(err)
		}
		summarySeenAtStart = string(data)
	}
	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		{ID: "history-1", Sender: "甲", Content: "历史问题", CreateTime: "10:00", CreateTimeUnixMilli: 1},
		{ID: "history-2", Sender: "乙", Content: "最近结论", CreateTime: "10:01", CreateTimeUnixMilli: 2},
	})

	seedTurnOutputItem(t, engine, "item-fresh")
	if _, err := engine.runAgentTurn(context.Background(), sub, "item-fresh", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "本轮新增任务"), nil); err != nil {
		t.Fatal(err)
	}

	if got := agent.startedSessionIDs(); len(got) != 1 || got[0] != "" {
		t.Fatalf("fresh proxy should start without a resume id, got %v", got)
	}
	prompt := agent.prompts[0]
	turnInput := mustParseProxyTurnInputForTest(t, prompt)
	if len(turnInput.SessionBootstrap.RecentMessages.Messages) != 2 || proxyTurnDirectiveText(turnInput, "test_task") != "本轮新增任务" {
		t.Fatalf("fresh proxy bootstrap = %#v", turnInput.SessionBootstrap)
	}
	for _, want := range []string{"AGENTS.md", "memory/session-summary.md", "长期记忆：继续推进 MR", "历史问题", "最近结论", "本轮新增任务"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("fresh proxy prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, content := range []string{prompt, summarySeenAtStart, mustReadFile(t, filepath.Join(proxyDir, "memory", "session-summary.md"))} {
		if !strings.Contains(content, "结论：继续核对") {
			t.Fatalf("fresh summary missing expected content: %q", content)
		}
	}
}

func TestProxySessionStartMessageKeepsDeliveredRoundMessagesAsHistory(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Source.Type = "user"
	messages := []platformapi.Message{
		{ID: "history-delivered", OpenMessageID: "history-delivered", Sender: "对方", Content: "先前已经交给旧会话的目标", CreateTimeUnixMilli: 1},
		{ID: "current-undelivered", OpenMessageID: "current-undelivered", Sender: "对方", Content: "本轮新增消息", CreateTimeUnixMilli: 2},
	}
	if added, err := engine.store.AppendMessagesPersisted(sub.ID, messages); err != nil || added != len(messages) {
		t.Fatalf("persist bootstrap history: added=%d err=%v", added, err)
	}
	item := newRoundItem(sub, messages, nil)
	item.ID = "fresh-session-cursor-boundary"
	item.DeliveredMsgCount = 1
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	prompt := engine.proxySessionStartMessage(sub.ID, item.ID, buildIncomingUserMessage(sub, item))
	turnInput := mustParseProxyTurnInputForTest(t, prompt)
	recent := turnInput.SessionBootstrap.RecentMessages.Messages
	if len(recent) != 1 || recent[0].MessageID != messages[0].ID || recent[0].Content != messages[0].Content {
		t.Fatalf("fresh-session recent messages = %#v, want only already-delivered current-Round history", recent)
	}
	if strings.Contains(turnInput.SessionBootstrap.RecentMessages.Messages[0].Content, messages[1].Content) {
		t.Fatalf("fresh-session bootstrap duplicated undelivered current message: %#v", recent)
	}
}

func TestRunAgentTurnNamesFreshProxySessionAfterSubscription(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	sub.Name = "团队支持群"

	seedTurnOutputItem(t, engine, "item-named")
	if _, err := engine.runAgentTurn(context.Background(), sub, "item-named", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil); err != nil {
		t.Fatal(err)
	}

	if got := agent.latestSessionName(); got != "团队支持群" {
		t.Fatalf("proxy session name = %q, want subscription name", got)
	}
}

func TestRunAgentTurnContinuesWhenProxySessionNamingFails(t *testing.T) {
	agent := &stubAgent{
		behaviors:      []stubBehavior{{respond: func(string) string { return "完成" }}},
		sessionNameErr: errors.New("thread/name/set unsupported"),
	}
	engine, sub := newRoundTestEngine(t, agent)

	seedTurnOutputItem(t, engine, "item-name-failed")
	got, err := engine.runAgentTurn(context.Background(), sub, "item-name-failed", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil)
	if err != nil {
		t.Fatalf("runAgentTurn failed on best-effort session naming: %v", err)
	}
	if got != "完成" {
		t.Fatalf("result = %q, want completed agent result", got)
	}
}

func TestRunAgentTurnResumedProxyDoesNotRepeatColdStartContext(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	rt, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	sKey := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(sKey, "existing-session", rt.promptHash, rt.agentType, rt.configHash); err != nil {
		t.Fatal(err)
	}

	seedTurnOutputItem(t, engine, "item-resume")
	if _, err := engine.runAgentTurn(context.Background(), sub, "item-resume", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "只处理本轮"), nil); err != nil {
		t.Fatal(err)
	}

	if got := agent.startedSessionIDs(); len(got) != 1 || got[0] != "existing-session" {
		t.Fatalf("proxy should resume the stored session, got %v", got)
	}
	prompt := agent.prompts[0]
	if strings.Contains(prompt, "新 Proxy Session") {
		t.Fatalf("resumed proxy must not repeat cold-start context:\n%s", prompt)
	}
	turnInput := mustParseProxyTurnInputForTest(t, prompt)
	if proxyTurnDirectiveText(turnInput, "test_task") != "只处理本轮" ||
		turnInput.SessionBootstrap.RecoveryContext != "" || turnInput.SessionBootstrap.MemorySnapshot != "" || len(turnInput.SessionBootstrap.RecentMessages.Messages) != 0 {
		t.Fatalf("resumed proxy prompt = %#v, want current turn only", turnInput)
	}
}

func TestInterruptDuringStartSessionPreventsSendUntilExplicitReprocess(t *testing.T) {
	startStarted := make(chan struct{})
	startRelease := make(chan struct{})
	var (
		engine    *Engine
		itemID    string
		toolCalls atomic.Int32
	)
	agent := &stubAgent{
		startStarted: startStarted,
		startRelease: startRelease,
		behaviors: []stubBehavior{{respond: func(string) string {
			toolCalls.Add(1)
			status, err := engine.InternalTurnReply(context.Background(), itemID, "显式重跑后的唯一回复", false, false, nil, false, "", false)
			if err != nil {
				return "reply failed: " + err.Error()
			}
			return status
		}}},
	}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath), "discover_profiles": false,
	})
	item := newRoundItem(sub, []platformapi.Message{testMessage("start-interrupt-message", "请处理")}, nil)
	itemID = item.ID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	roundDone := make(chan error, 1)
	go func() { roundDone <- engine.ProcessRound(context.Background(), sub, itemID) }()
	select {
	case <-startStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("proxy did not enter StartSession barrier")
	}
	if err := engine.InterruptItem(itemID); err != nil {
		t.Fatalf("interrupt blocked StartSession: %v", err)
	}
	interrupted := engine.store.ItemSnapshot(itemID)
	if interrupted == nil || interrupted.Status != StatusDraft || !interrupted.UserInterrupted {
		t.Fatalf("durable interrupt marker missing while StartSession blocked: %#v", interrupted)
	}
	close(startRelease)
	select {
	case err := <-roundDone:
		if err != nil {
			t.Fatalf("interrupted round: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("interrupted round did not finish after StartSession release")
	}

	interrupted = engine.store.ItemSnapshot(itemID)
	if agent.promptCount() != 0 || toolCalls.Load() != 0 || len(interrupted.Events) != 0 || interrupted.ActionPlan != nil {
		t.Fatalf("interrupted startup crossed Send/tool boundary: prompts=%d tools=%d item=%#v", agent.promptCount(), toolCalls.Load(), interrupted)
	}
	if interrupted.DeliveredMsgCount != 0 || !interrupted.UserInterrupted || interrupted.Status != StatusDraft {
		t.Fatalf("interrupted startup consumed input or cleared marker: %#v", interrupted)
	}
	if _, err := os.Stat(callsPath); !os.IsNotExist(err) {
		t.Fatalf("interrupted startup reached DWS, stat error = %v", err)
	}

	engine.ResetDeliveryCursors(itemID)
	if err := engine.ProcessRound(context.Background(), sub, itemID); err != nil {
		t.Fatalf("explicit reprocess: %v", err)
	}
	reprocessed := engine.store.ItemSnapshot(itemID)
	if agent.promptCount() != 1 || toolCalls.Load() != 1 {
		t.Fatalf("explicit reprocess did not run exactly once: prompts=%d tools=%d", agent.promptCount(), toolCalls.Load())
	}
	if reprocessed == nil || reprocessed.UserInterrupted || reprocessed.Status != StatusDraft || reprocessed.ActionPlan == nil || reprocessed.ReplyDraft != "显式重跑后的唯一回复" {
		t.Fatalf("explicit reprocess did not restore the round once: %#v", reprocessed)
	}
}

func TestInterruptDuringBlockedSendPersistsMarkerAndCancelsWithoutTurnLock(t *testing.T) {
	sendStarted := make(chan struct{})
	sendRelease := make(chan struct{})
	agent := &stubAgent{
		sendStarted: sendStarted,
		sendRelease: sendRelease,
		behaviors:   []stubBehavior{{respond: func(string) string { return "迟到结果" }}},
	}
	engine, sub := newRoundTestEngine(t, agent)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath), "discover_profiles": false,
	})
	item := newRoundItem(sub, []platformapi.Message{testMessage("blocked-send", "请处理")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	roundDone := make(chan error, 1)
	go func() { roundDone <- engine.ProcessRound(context.Background(), sub, item.ID) }()
	select {
	case <-sendStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("proxy did not enter blocked Send")
	}

	interruptDone := make(chan error, 1)
	go func() { interruptDone <- engine.InterruptItem(item.ID) }()
	select {
	case err := <-interruptDone:
		if err != nil {
			t.Fatalf("interrupt during blocked Send: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("human interrupt waited on external Send while turnMu was held")
	}
	marked := engine.store.ItemSnapshot(item.ID)
	if marked == nil || !marked.UserInterrupted || marked.Status != StatusDraft {
		t.Fatalf("interrupt marker was not immediately durable: %#v", marked)
	}
	waitFor(t, 500*time.Millisecond, func() bool {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		return len(agent.sessions) == 1 && agent.sessions[0].interrupted.Load()
	}, "captured blocked session protocol interrupt")
	close(sendRelease)
	select {
	case err := <-roundDone:
		if err != nil {
			t.Fatalf("blocked Send round returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked Send did not finish after release")
	}
	final := engine.store.ItemSnapshot(item.ID)
	if final == nil || final.ActionPlan != nil || len(final.Events) != 0 {
		t.Fatalf("late Send event crossed interrupted boundary: %#v", final)
	}
	if _, err := os.Stat(callsPath); !os.IsNotExist(err) {
		t.Fatalf("interrupted Send reached DWS, stat error=%v", err)
	}
}

func TestInterruptItemDoesNotDowngradeConcurrentTerminalState(t *testing.T) {
	for _, terminal := range []InboxStatus{StatusSent, StatusIgnored} {
		terminal := terminal
		t.Run(string(terminal), func(t *testing.T) {
			engine, sub := newRoundTestEngine(t, &stubAgent{})
			item := newRoundItem(sub, []platformapi.Message{{ID: "m-terminal", Content: "hello"}}, nil)
			item.Status = StatusProcessing
			item.ActionAttempts = []ActionAttempt{{PlanID: "plan-terminal", ActionID: "action-terminal", Status: ActionDeliveryPending, PayloadHash: "hash-terminal"}}
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			reached := make(chan struct{})
			release := make(chan struct{})
			engine.interruptBeforeCommit = func(string) {
				close(reached)
				<-release
			}
			errCh := make(chan error, 1)
			go func() { errCh <- engine.InterruptItem(item.ID) }()
			<-reached
			terminalAt := time.Now()
			if _, err := engine.store.MutateItem(item.ID, func(i *InboxItem) {
				i.Status = terminal
				if terminal == StatusSent {
					i.SentAt = &terminalAt
				}
			}); err != nil {
				t.Fatal(err)
			}
			before := mustJSON(t, engine.store.ItemSnapshot(item.ID).ActionAttempts)
			close(release)
			if err := <-errCh; err == nil || !strings.Contains(err.Error(), "already") {
				t.Fatalf("InterruptItem error = %v, want terminal conflict", err)
			}
			after := engine.store.ItemSnapshot(item.ID)
			if after.Status != terminal || after.UserInterrupted {
				t.Fatalf("terminal item downgraded by interrupt: %#v", after)
			}
			if got := mustJSON(t, after.ActionAttempts); got != before {
				t.Fatalf("attempt bytes changed across losing interrupt:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}
}

func TestRuntimeCompatibilityKeepsSameProtocolPolicyAndPerTurnRulesButReplacesProfile(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	sub.SendPolicy = dingconfig.SendPolicyAuto
	engine.cfg.Subscriptions[0] = sub
	oldRuntime, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	oldSession, err := agent.StartSession(context.Background(), "old-session")
	if err != nil {
		t.Fatal(err)
	}
	oldRuntime.session = oldSession

	dynamicOnly := sub
	dynamicOnly.SendPolicy = dingconfig.SendPolicyAlways
	engine.cfg.Subscriptions[0] = dynamicOnly
	sameRuntime, _, err := engine.runtimeFor(dynamicOnly, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	if sameRuntime != oldRuntime {
		t.Fatal("auto-to-always update replaced the compatible implicit runtime")
	}
	if !oldSession.Alive() {
		t.Fatal("auto-to-always update closed the compatible implicit session")
	}
	dynamicSpec, err := engine.agentRuntimeSpec(dynamicOnly, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	if dynamicSpec.promptHash != oldRuntime.promptHash {
		t.Fatalf("same-protocol policy prompt fence changed from %q to %q", oldRuntime.promptHash, dynamicSpec.promptHash)
	}

	promptChange := dynamicOnly
	promptChange.ExecutionRules = "下一轮使用新的执行规则"
	promptChange.ReplyRules = "下一轮使用新的回复规则"
	engine.cfg.Subscriptions[0] = promptChange
	rulesRuntime, _, err := engine.runtimeFor(promptChange, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	if rulesRuntime != oldRuntime {
		t.Fatal("per-turn rules update replaced the compatible proxy runtime")
	}
	if !oldSession.Alive() {
		t.Fatal("per-turn rules update closed the compatible proxy session")
	}
	rulesSpec, err := engine.agentRuntimeSpec(promptChange, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	if rulesSpec.promptHash != oldRuntime.promptHash || rulesSpec.configHash != oldRuntime.configHash {
		t.Fatalf("per-turn rules changed proxy runtime fence: prompt %q -> %q, config %q -> %q",
			oldRuntime.promptHash, rulesSpec.promptHash, oldRuntime.configHash, rulesSpec.configHash)
	}
	oldExecutionSpec, err := engine.agentRuntimeSpec(dynamicOnly, "execution")
	if err != nil {
		t.Fatal(err)
	}
	newExecutionSpec, err := engine.agentRuntimeSpec(promptChange, "execution")
	if err != nil {
		t.Fatal(err)
	}
	if newExecutionSpec.configHash == oldExecutionSpec.configHash {
		t.Fatal("execution rule update did not change the Execution runtime fence")
	}

	engine.cfg.PromptProfile.Role = dingconfig.PromptRoleEngineering
	profileChange := effectivePromptSubscription(engine.cfg, promptChange)
	profileRuntime, _, err := engine.runtimeFor(profileChange, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	if profileRuntime == rulesRuntime {
		t.Fatal("global prompt profile update reused the stale proxy runtime")
	}
	if oldSession.Alive() {
		t.Fatal("global prompt profile update did not close the idle old session at the safe boundary")
	}
}

func TestPersistedProxyRuntimeFingerprintKeepsPerTurnRuleChangesCompatible(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	oldSpec, err := engine.agentRuntimeSpec(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.store.SetSessionWithRuntimeMetadata(oldSpec.key, "existing-session", oldSpec.promptHash, oldSpec.agentType, oldSpec.configHash); err != nil {
		t.Fatal(err)
	}

	changed := sub
	changed.ExecutionRules = "新的执行规则"
	changed.ReplyRules = "新的回复规则"
	newSpec, err := engine.agentRuntimeSpec(changed, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	if newSpec.promptHash != oldSpec.promptHash || newSpec.configHash != oldSpec.configHash {
		t.Fatalf("per-turn rules changed persisted Proxy fences: prompt %q -> %q, config %q -> %q",
			oldSpec.promptHash, newSpec.promptHash, oldSpec.configHash, newSpec.configHash)
	}
	if got := engine.store.SessionWithRuntimeMetadata(newSpec.key, newSpec.promptHash, newSpec.agentType, newSpec.configHash); got != "existing-session" {
		t.Fatalf("compatible per-turn rule change resumed %q, want existing-session", got)
	}
}

func TestUnifiedPolicySwitchKeepsToolProtocolBothDirections(t *testing.T) {
	for _, tt := range []struct {
		name string
		from string
		to   string
	}{
		{name: "approval_to_auto", from: dingconfig.SendPolicyApproval, to: dingconfig.SendPolicyAuto},
		{name: "auto_to_approval", from: dingconfig.SendPolicyAuto, to: dingconfig.SendPolicyApproval},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agent := &stubAgent{}
			engine, sub := newRoundTestEngine(t, agent)
			t.Cleanup(engine.ResetRuntimes)
			sub.SendPolicy = tt.from
			engine.cfg.Subscriptions[0] = sub
			oldRuntime, _, err := engine.runtimeFor(sub, "proxy")
			if err != nil {
				t.Fatal(err)
			}
			oldSession, err := agent.StartSession(context.Background(), "same-session")
			if err != nil {
				t.Fatal(err)
			}
			oldRuntime.session = oldSession
			key := engine.runtimeKey(sub, "proxy")
			if err := engine.store.SetSessionWithRuntimeMetadata(key, "same-session", oldRuntime.promptHash, oldRuntime.agentType, oldRuntime.configHash); err != nil {
				t.Fatal(err)
			}

			next := sub
			next.SendPolicy = tt.to
			engine.cfg.Subscriptions[0] = next
			newRuntime, _, err := engine.runtimeFor(next, "proxy")
			if err != nil {
				t.Fatal(err)
			}
			if newRuntime != oldRuntime || !oldSession.Alive() {
				t.Fatal("unified policy switch replaced the compatible runtime/session")
			}
			if got := engine.store.Session(key); got != "same-session" {
				t.Fatalf("unified policy switch lost persisted session %q", got)
			}
			nextSpec, err := engine.agentRuntimeSpec(next, "proxy")
			if err != nil {
				t.Fatal(err)
			}
			if oldRuntime.configHash != nextSpec.configHash {
				t.Fatalf("unified policy switch changed protocol fence: old_hash=%s new_hash=%s",
					oldRuntime.configHash, nextSpec.configHash)
			}
			item := newRoundItem(next, []platformapi.Message{testMessage("m-policy", "继续")}, nil)
			userPrompt := buildIncomingUserMessage(next, item)
			turnInput := mustParseProxyTurnInputForTest(t, userPrompt)
			if turnInput.BridgeState.SendPolicy != tt.to || turnInput.BridgeState.CommandMode != "turn_context" {
				t.Fatalf("current-policy bridge state = %#v", turnInput.BridgeState)
			}
			if strings.Contains(userPrompt, item.ID) {
				t.Fatalf("unified policy exposed internal item ID: %s", userPrompt)
			}
		})
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInterruptInactiveRoundDoesNotCancelDifferentActiveProxyTurn(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{hang: true}}}
	engine, sub := newRoundTestEngine(t, agent)
	inactive := newRoundItem(sub, []platformapi.Message{testMessage("inactive-message", "旧草稿")}, nil)
	active := newRoundItem(sub, []platformapi.Message{testMessage("active-message", "当前任务")}, nil)
	if err := engine.store.UpsertItem(inactive); err != nil {
		t.Fatal(err)
	}
	if err := engine.store.UpsertItem(active); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- engine.ProcessRound(context.Background(), sub, active.ID) }()
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "active Proxy turn")
	if err := engine.InterruptItem(inactive.ID); err != nil {
		t.Fatal(err)
	}
	agent.mu.Lock()
	activeInterrupted := len(agent.sessions) > 0 && agent.sessions[0].interrupted.Load()
	agent.mu.Unlock()
	if activeInterrupted {
		t.Fatal("interrupting an inactive Round canceled a different active Proxy turn")
	}
	select {
	case err := <-done:
		t.Fatalf("different active Proxy turn ended after inactive interrupt: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if got := engine.store.ItemSnapshot(inactive.ID); got == nil || !got.UserInterrupted {
		t.Fatalf("inactive Round did not retain its interrupt marker: %#v", got)
	}

	if err := engine.InterruptItem(active.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("active interrupt: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("active Proxy turn did not stop")
	}
}

func TestStaleInterruptForCompletedRoundCannotCancelReplacementTurn(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { return "NO_REPLY" }},
		{hang: true},
	}}
	engine, sub := newRoundTestEngine(t, agent)
	a := newRoundItem(sub, []platformapi.Message{testMessage("stale-a", "A")}, nil)
	b := newRoundItem(sub, []platformapi.Message{testMessage("stale-b", "B")}, nil)
	if err := engine.store.UpsertItem(a); err != nil {
		t.Fatal(err)
	}
	if err := engine.store.UpsertItem(b); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(context.Background(), sub, a.ID); err != nil {
		t.Fatal(err)
	}
	bDone := make(chan error, 1)
	go func() { bDone <- engine.ProcessRound(context.Background(), sub, b.ID) }()
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 2 }, "replacement Proxy turn")
	if engine.interruptProxyTurnIfCurrent(sub.ID, a.ID, "", false) {
		t.Fatal("stale helper unexpectedly claimed completed Round A")
	}
	agent.mu.Lock()
	bInterrupted := len(agent.sessions) >= 2 && agent.sessions[1].interrupted.Load()
	agent.mu.Unlock()
	if bInterrupted {
		t.Fatal("stale helper for Round A interrupted replacement Round B")
	}
	if err := engine.InterruptItem(b.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-bDone:
		if err != nil {
			t.Fatalf("replacement Round B interrupt: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("replacement Round B did not stop")
	}
}

func TestStaleCapabilityFromOldEpochCannotFenceReplacementEpoch(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	rt := &agentRuntime{}
	engine.mu.Lock()
	engine.runtimes[sessionKey(sub.ID, "proxy")] = rt
	engine.mu.Unlock()

	_, cancel1 := rt.beginTurn(context.Background(), "same-item")
	rt.turnMu.Lock()
	capability1 := rt.turnCapability
	epoch1 := rt.turnEpoch
	rt.turnMu.Unlock()
	releaseOldHelper := make(chan struct{})
	oldResult := make(chan bool, 1)
	go func() {
		<-releaseOldHelper
		oldResult <- engine.deferActiveProxyStaleInterrupt(sub.ID, "same-item", capability1)
	}()
	rt.endTurn(cancel1)

	_, cancel2 := rt.beginTurn(context.Background(), "same-item")
	defer rt.endTurn(cancel2)
	session2 := &stubSession{agent: &stubAgent{}, events: make(chan agentruntime.Event, 1)}
	rt.turnMu.Lock()
	rt.turnSession = session2
	capability2 := rt.turnCapability
	epoch2 := rt.turnEpoch
	rt.turnMu.Unlock()
	if epoch2 == epoch1 || capability2 == capability1 {
		t.Fatalf("replacement invocation did not receive a new epoch capability: epoch=%d/%d capability=%q/%q", epoch1, epoch2, capability1, capability2)
	}

	close(releaseOldHelper)
	if <-oldResult {
		t.Fatal("epoch-1 stale helper claimed epoch-2 invocation")
	}
	rt.turnMu.Lock()
	markerItem, markerEpoch, interrupted := rt.staleInterruptItemID, rt.staleInterruptEpoch, rt.interrupted
	rt.turnMu.Unlock()
	if markerItem != "" || markerEpoch != 0 || interrupted || session2.interrupted.Load() {
		t.Fatalf("old capability changed replacement runtime: marker=%q/%d interrupted=%t sessionInterrupted=%t", markerItem, markerEpoch, interrupted, session2.interrupted.Load())
	}
}

func TestFallbackInterruptAndTurnOwnerCloseSessionExactlyOnce(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	session := &strictCloseSession{events: make(chan agentruntime.Event), closeStart: make(chan struct{}), closeFinish: make(chan struct{})}
	rt := &agentRuntime{session: session, sessionTeardown: newRuntimeSessionTeardown(session)}
	engine.mu.Lock()
	engine.runtimes[sessionKey(sub.ID, "proxy")] = rt
	engine.mu.Unlock()
	_, cancel := rt.beginTurn(context.Background(), "old-item")
	rt.turnMu.Lock()
	rt.turnSession = session
	rt.turnTeardown = rt.sessionTeardown
	rt.turnMu.Unlock()

	if !engine.interruptTurnForItem(sub.ID, "proxy", "old-item") {
		t.Fatal("fallback interrupt was not claimed")
	}
	select {
	case <-session.closeStart:
	case <-time.After(2 * time.Second):
		t.Fatal("fallback close did not start")
	}
	rt.turnMu.Lock()
	tainted := rt.sessionTainted
	rt.turnMu.Unlock()
	if !tainted {
		t.Fatal("fallback interrupt did not taint captured session")
	}
	teardown := rt.sessionTeardown
	replacementReady := make(chan struct{})
	go func() {
		rt.mu.Lock()
		rt.discardTaintedSession()
		close(replacementReady)
		rt.mu.Unlock()
	}()
	select {
	case <-replacementReady:
		t.Fatal("replacement crossed blocked teardown")
	case <-time.After(50 * time.Millisecond):
	}
	ownerDone := make(chan error, 1)
	go func() { ownerDone <- teardown.close() }()
	close(session.closeFinish)
	if err := <-ownerDone; err != nil {
		t.Fatal(err)
	}
	if got := session.closeCount.Load(); got != 1 {
		t.Fatalf("captured session close count = %d, want 1", got)
	}
	select {
	case <-replacementReady:
	case <-time.After(2 * time.Second):
		t.Fatal("replacement did not proceed after teardown")
	}
	rt.endTurn(cancel)
	_, replacementCancel := rt.beginTurn(context.Background(), "replacement-item")
	defer rt.endTurn(replacementCancel)
	if rt.turnEpoch != 2 {
		t.Fatalf("replacement turn epoch = %d, want 2", rt.turnEpoch)
	}
}

func TestUnsafeProxyWorkDirIsRejectedBeforeToolAgentConstruction(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	agentType := "audit-isolation-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	var constructions atomic.Int32
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) {
		constructions.Add(1)
		return &stubAgent{}, nil
	})
	sub := dingconfig.SubscriptionConfig{
		ID: "unsafe-audit-proxy", Name: "unsafe", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "user", Target: "u"}, SendPolicy: dingconfig.SendPolicyApproval,
		ProxyAgent: "subscription_proxy", Proxy: dingconfig.AgentConfig{WorkDir: dir},
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: dir},
		Agents:        map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: agentType}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	if _, _, err := engine.runtimeFor(sub, "proxy"); err == nil || !strings.Contains(err.Error(), "audit directory") {
		t.Fatalf("unsafe tool-capable proxy runtime was accepted: %v", err)
	}
	if got := constructions.Load(); got != 0 {
		t.Fatalf("tool-capable adapter was constructed before audit isolation fence: %d", got)
	}
}

func TestImplicitStaleTurnPersistsRealToolResultBeforeInterruptAndReentry(t *testing.T) {
	staleExitCode := 75
	staleSucceeded := false
	var (
		engine            *Engine
		sub               dingconfig.SubscriptionConfig
		itemID            string
		staleNoSideEffect atomic.Bool
		staleAPIReturned  = make(chan struct{})
		releaseStale      = make(chan struct{})
	)
	staleEvents := []agentruntime.Event{
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "stale-reply", ToolInput: "$CC_STAND_BIN reply --stdin"},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "stale-reply", ToolStatus: "failed", ToolExitCode: &staleExitCode, ToolSuccess: &staleSucceeded},
	}
	finalEvents := []agentruntime.Event{
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolInput: "$CC_STAND_BIN reply --stdin"},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolResult: `{"status":"draft_created"}`, ToolStatus: "completed"},
	}
	agent := &stubAgent{behaviors: []stubBehavior{
		{
			events: staleEvents,
			respond: func(string) string {
				turn, resolveErr := engine.ResolveProxyTurnContext(sub.ID)
				if resolveErr != nil {
					return resolveErr.Error()
				}
				worker := engine.workerFor(sub)
				worker.mu.Lock()
				worker.pendingInstr = append(worker.pendingInstr, UserInstruction{At: time.Now(), Content: "补充后的最新要求"})
				worker.mu.Unlock()
				staleCtx := withProxyTurnCapability(withStaleToolResultAudit(context.Background()), turn.Capability)
				_, err := engine.InternalTurnReplyAtRevision(staleCtx, itemID, "过期回复", false, false, nil, false, "", false, 1, "")
				snapshot := engine.store.ItemSnapshot(itemID)
				staleNoSideEffect.Store(err != nil && snapshot != nil && snapshot.ActionPlan == nil && snapshot.Decision == nil && len(snapshot.ActionAttempts) == 0)
				close(staleAPIReturned)
				<-releaseStale
				if err != nil {
					return err.Error()
				}
				return "unexpected stale success"
			},
		},
		{
			events: finalEvents,
			respond: func(string) string {
				status, err := engine.InternalTurnReply(context.Background(), itemID, "基于补充后的最终回复", false, false, nil, false, "", false)
				if err != nil {
					return err.Error()
				}
				return status
			},
		},
	}}
	engine, sub = newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("stale-original-message", "原始要求")}, nil)
	itemID = item.ID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	roundDone := make(chan error, 1)
	go func() { roundDone <- engine.ProcessRound(context.Background(), sub, itemID) }()
	select {
	case <-staleAPIReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("stale TurnCommit did not reach the deferred audit barrier")
	}
	worker := engine.workerFor(sub)
	worker.mu.Lock()
	worker.pendingInstr = append(worker.pendingInstr, UserInstruction{At: time.Now(), Content: "stale 结果落盘前到达的普通新指令"})
	worker.mu.Unlock()
	engine.workerFor(sub).flush()
	select {
	case <-time.After(50 * time.Millisecond):
	case <-roundDone:
		t.Fatal("stale round was canceled before its tool result was persisted")
	}
	agent.mu.Lock()
	if len(agent.sessions) == 0 || agent.sessions[0].interrupted.Load() {
		agent.mu.Unlock()
		t.Fatal("deferred stale audit was canceled by an ordinary pending message")
	}
	agent.mu.Unlock()
	close(releaseStale)
	if err := <-roundDone; err != nil {
		t.Fatal(err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if !staleNoSideEffect.Load() {
		t.Fatalf("stale TurnCommit had a decision/action side effect: %#v", got)
	}
	if agent.promptCount() != 2 || got == nil || got.CurrentRevision() != 3 || len(got.AllMessages()) != 1 || len(got.Instructions) != 2 || got.ActionPlan == nil || len(got.ActionAttempts) != 1 || got.ReplyDraft != "基于补充后的最终回复" || got.SupersededControlReentryCount != 0 {
		t.Fatalf("stale turn did not re-enter the same revised Round exactly once: prompts=%d item=%#v", agent.promptCount(), got)
	}
	if len(engine.store.ListInbox()) != 1 {
		t.Fatalf("stale re-entry created a second Round: %#v", engine.store.ListInbox())
	}
	toolUses, toolResults, supersededControls, ordinaryFailures := 0, 0, 0, 0
	for _, event := range got.Events {
		switch event.Type {
		case agentruntime.EventToolUse:
			toolUses++
		case agentruntime.EventToolResult:
			toolResults++
			if event.Control == turnControlSuperseded && event.ToolStatus == toolStatusSuperseded {
				supersededControls++
				if event.ToolResult != "" || strings.Contains(event.Content, "stale_turn") {
					t.Fatalf("superseded control leaked model-facing stale output: %#v", event)
				}
			}
			if event.Error != "" || isFailedToolStatus(event.ToolStatus) {
				ordinaryFailures++
			}
		}
	}
	if toolUses != 2 || toolResults != 2 || supersededControls != 1 {
		t.Fatalf("stale control was not durably balanced before re-entry: use=%d result=%d controls=%d events=%#v", toolUses, toolResults, supersededControls, got.Events)
	}
	if ordinaryFailures != 0 {
		t.Fatalf("stale control signal remained an ordinary tool failure: count=%d events=%#v", ordinaryFailures, got.Events)
	}
	agent.mu.Lock()
	firstInterrupted := len(agent.sessions) >= 2 && agent.sessions[0].interrupted.Load()
	agent.mu.Unlock()
	if !firstInterrupted {
		t.Fatalf("stale result did not interrupt the old Agent session: %#v", agent.sessions)
	}
}

func TestImplicitStaleActIsSupersededControlAndReentersOnce(t *testing.T) {
	var (
		engine            *Engine
		sub               dingconfig.SubscriptionConfig
		itemID            string
		staleNoSideEffect atomic.Bool
	)
	failed := false
	agent := &stubAgent{behaviors: []stubBehavior{
		{
			events: []agentruntime.Event{
				{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "stale-act", ToolInput: "$CC_STAND_BIN act -stdin"},
				{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "stale-act", ToolStatus: "failed", ToolSuccess: &failed, Error: errors.New("Claude Code tool failed")},
			},
			respond: func(string) string {
				turn, err := engine.ResolveProxyTurnContext(sub.ID)
				if err != nil {
					return err.Error()
				}
				worker := engine.workerFor(sub)
				worker.mu.Lock()
				worker.pendingInstr = append(worker.pendingInstr, UserInstruction{At: time.Now(), Content: "采用最新行动方案"})
				worker.mu.Unlock()
				ctx := withProxyTurnCapability(withStaleToolResultAudit(context.Background()), turn.Capability)
				result, submitErr := engine.SubmitActionPlan(ctx, itemID, ActionPlanRequest{
					Revision: turn.Revision,
					Actions:  []ActionRequest{{Ref: "obsolete", Type: ActionTypeReply, Content: "过期动作"}},
				}, ActionPlanAuthorization{})
				snapshot := engine.store.ItemSnapshot(itemID)
				staleNoSideEffect.Store(submitErr == nil && result.Status == "plan_rejected" && snapshot != nil && snapshot.ActionPlan == nil && len(snapshot.ActionAttempts) == 0)
				if submitErr != nil {
					return submitErr.Error()
				}
				return result.Status
			},
		},
		{
			events: []agentruntime.Event{
				{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "final-act", ToolInput: "$CC_STAND_BIN act -stdin"},
				{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "final-act", ToolResult: `{"status":"draft_created"}`, ToolStatus: "completed"},
			},
			respond: func(string) string {
				item := engine.store.ItemSnapshot(itemID)
				if item == nil {
					return "missing item"
				}
				result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
					Revision: item.CurrentRevision(),
					Actions:  []ActionRequest{{Ref: "final", Type: ActionTypeReply, Content: "最新且唯一的动作"}},
				}, ActionPlanAuthorization{})
				if err != nil {
					return err.Error()
				}
				return result.Status
			},
		},
	}}
	engine, sub = newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("stale-act-message", "原始行动要求")}, nil)
	itemID = item.ID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, itemID); err != nil {
		t.Fatal(err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if !staleNoSideEffect.Load() {
		t.Fatalf("stale act created an action side effect: %#v", got)
	}
	if agent.promptCount() != 2 || got == nil || got.CurrentRevision() != 2 || len(got.Instructions) != 1 || len(engine.store.ListInbox()) != 1 || got.SupersededControlReentryCount != 0 {
		t.Fatalf("stale act did not re-enter the latest same Round once: prompts=%d item=%#v", agent.promptCount(), got)
	}
	if got.ActionPlan == nil || len(got.ActionPlan.Actions) != 1 || got.ActionPlan.Actions[0].Content != "最新且唯一的动作" || len(got.ActionAttempts) != 1 {
		t.Fatalf("final act was not committed exactly once: %#v", got)
	}
	controls, failures := 0, 0
	for _, event := range got.Events {
		if event.Control == turnControlSuperseded {
			controls++
		}
		if event.Error != "" || isFailedToolStatus(event.ToolStatus) {
			failures++
		}
	}
	if controls != 1 || failures != 0 || currentProxyRoundToolFailure(got) != "" {
		t.Fatalf("stale act leaked into ordinary failure accounting: controls=%d failures=%d events=%#v", controls, failures, got.Events)
	}
}

func TestSupersededControlReentryExhaustionBecomesFinalError(t *testing.T) {
	var (
		engine *Engine
		sub    dingconfig.SubscriptionConfig
		itemID string
		seq    atomic.Int32
	)
	failed := false
	agent := &stubAgent{behaviors: []stubBehavior{{
		events: []agentruntime.Event{
			{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolInput: "$CC_STAND_BIN reply --stdin"},
			{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolStatus: "failed", ToolSuccess: &failed},
		},
		respond: func(string) string {
			turn, err := engine.ResolveProxyTurnContext(sub.ID)
			if err != nil {
				return err.Error()
			}
			worker := engine.workerFor(sub)
			worker.mu.Lock()
			worker.pendingInstr = append(worker.pendingInstr, UserInstruction{At: time.Now(), Content: fmt.Sprintf("并发更新 %d", seq.Add(1))})
			worker.mu.Unlock()
			ctx := withProxyTurnCapability(withStaleToolResultAudit(context.Background()), turn.Capability)
			_, err = engine.InternalTurnReplyAtRevision(ctx, itemID, "永远过期", false, false, nil, false, "", false, turn.Revision, "")
			if err == nil {
				return "unexpected stale success"
			}
			return err.Error()
		},
	}}}
	engine, sub = newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("stale-exhausted", "持续变化的要求")}, nil)
	itemID = item.ID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	err := engine.ProcessRound(context.Background(), sub, itemID)
	if err == nil || !strings.Contains(err.Error(), "stale turn superseded more than 3 consecutive retries") {
		t.Fatalf("exhausted stale re-entry error = %v", err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got == nil || got.Status != StatusFailed || !strings.Contains(got.Error, "stale turn superseded more than 3 consecutive retries") {
		t.Fatalf("exhausted stale re-entry did not become a visible final error: %#v", got)
	}
	if agent.promptCount() != supersededControlReentryLimit+1 || got.SupersededControlReentryCount != supersededControlReentryLimit+1 || got.ActionPlan != nil || len(got.ActionAttempts) != 0 {
		t.Fatalf("exhausted stale re-entry changed action state: prompts=%d item=%#v", agent.promptCount(), got)
	}
	controls, failures := 0, 0
	for _, event := range got.Events {
		if event.Control == turnControlSuperseded {
			controls++
		}
		if event.Error != "" || isFailedToolStatus(event.ToolStatus) {
			failures++
		}
	}
	if controls != supersededControlReentryLimit+1 || failures != 0 {
		t.Fatalf("intermediate stale controls polluted failure events: controls=%d failures=%d events=%#v", controls, failures, got.Events)
	}
}

func TestSupersededControlReentryCountPersistsAndExplicitRerunResets(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dir}}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	now := time.Now()
	item := &InboxItem{
		ID: "persistent-superseded-control", SubscriptionID: "sub-test", Status: StatusFailed,
		CreatedAt: now, UpdatedAt: now, Revision: 1,
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	record := EventRecord{
		At: now, Role: "proxy", Type: agentruntime.EventToolResult,
		Control: turnControlSuperseded, ToolStatus: toolStatusSuperseded,
	}
	for range 2 {
		if err := engine.appendSupersededControlDurable(item.ID, record); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	engine = NewEngine(cfg, reopened)
	got := reopened.ItemSnapshot(item.ID)
	if got == nil || got.SupersededControlReentryCount != 2 || len(got.Events) != 2 {
		t.Fatalf("persisted stale control count = %#v, want count=2 and two audit events", got)
	}

	engine.ResetDeliveryCursors(item.ID)
	got = reopened.ItemSnapshot(item.ID)
	if got == nil || got.SupersededControlReentryCount != 0 || len(got.Events) != 2 {
		t.Fatalf("explicit rerun reset = %#v, want count=0 with audit events preserved", got)
	}
}

func TestStaleCASPublishesFenceBeforeSteerCanAdvanceCursor(t *testing.T) {
	staleExitCode := 75
	staleSucceeded := false
	var (
		engine *Engine
		sub    dingconfig.SubscriptionConfig
		itemID string
	)
	markerBarrier := make(chan struct{})
	releaseMarker := make(chan struct{})
	agent := &stubAgent{
		steerable: true,
		behaviors: []stubBehavior{
			{events: []agentruntime.Event{
				{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "stale-call", ToolInput: "$CC_STAND_BIN reply --stdin"},
				{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "stale-call", ToolStatus: "failed", ToolExitCode: &staleExitCode, ToolSuccess: &staleSucceeded},
			}, respond: func(string) string {
				turn, err := engine.ResolveProxyTurnContext(sub.ID)
				if err != nil {
					return err.Error()
				}
				worker := engine.workerFor(sub)
				worker.mu.Lock()
				worker.pendingMsgs = append(worker.pendingMsgs, testMessage("cursor-b", "second"))
				worker.hasTrigger = true
				worker.mu.Unlock()
				ctx := withProxyTurnCapability(withStaleToolResultAudit(context.Background()), turn.Capability)
				_, err = engine.InternalTurnReplyAtRevision(ctx, itemID, "obsolete", false, false, nil, false, "", false, 1, "")
				if err == nil {
					return "unexpected success"
				}
				return err.Error()
			}},
			{events: []agentruntime.Event{
				{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolCallID: "final-call", ToolInput: "$CC_STAND_BIN reply --stdin"},
				{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolCallID: "final-call", ToolResult: `{"status":"draft_created"}`},
			}, respond: func(string) string {
				if _, err := engine.InternalTurnReply(context.Background(), itemID, "fresh answer", false, false, nil, false, "", false); err != nil {
					return err.Error()
				}
				return "done"
			}},
		},
	}
	engine, sub = newRoundTestEngine(t, agent)
	item := newRoundItem(sub, []platformapi.Message{testMessage("cursor-a", "first")}, nil)
	itemID = item.ID
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	var barrierOnce sync.Once
	engine.beforeStaleMarkerForTest = func() {
		barrierOnce.Do(func() { close(markerBarrier) })
		<-releaseMarker
	}
	roundDone := make(chan error, 1)
	go func() { roundDone <- engine.ProcessRound(context.Background(), sub, itemID) }()
	select {
	case <-markerBarrier:
	case <-time.After(2 * time.Second):
		t.Fatal("stale CAS did not reach marker barrier")
	}
	steerDone := make(chan bool, 1)
	go func() {
		steerDone <- engine.workerFor(sub).steerPending(itemID)
	}()
	select {
	case <-steerDone:
		t.Fatal("steer crossed the stale CAS/marker linearization boundary")
	case <-time.After(50 * time.Millisecond):
	}
	if got := engine.store.ItemSnapshot(itemID); got.DeliveredMsgCount != 0 {
		t.Fatalf("stale epoch advanced delivery cursor before marker: %#v", got)
	}
	close(releaseMarker)
	select {
	case <-steerDone:
		// The stale cancel/re-entry path may already have cleared activeProxy,
		// in which case false is a valid result. The authoritative oracle is
		// the durable cursor and exactly-once replacement assertions below.
	case <-time.After(2 * time.Second):
		t.Fatal("steer did not resume after stale marker publication")
	}
	select {
	case err := <-roundDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("stale round did not re-enter")
	}
	got := engine.store.ItemSnapshot(itemID)
	if got == nil || len(got.AllMessages()) != 2 || got.DeliveredMsgCount != 2 || got.ActionPlan == nil || got.ReplyDraft != "fresh answer" {
		t.Fatalf("new message was lost or duplicated across stale re-entry: %#v", got)
	}
	if agent.promptCount() != 2 {
		t.Fatalf("stale boundary should re-enter exactly once: prompts=%d steers=%d", agent.promptCount(), agent.steerCount())
	}
	agent.mu.Lock()
	secondPrompt := agent.prompts[1]
	agent.mu.Unlock()
	if strings.Count(secondPrompt, "second") != 1 {
		t.Fatalf("replacement invocation did not receive B exactly once: %s", secondPrompt)
	}
}

func TestRuntimeCompatibilityChangeClearsPersistedSession(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	oldRuntime, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	oldSession, err := agent.StartSession(context.Background(), "old-session")
	if err != nil {
		t.Fatal(err)
	}
	oldRuntime.session = oldSession
	key := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(key, "old-session", oldRuntime.promptHash, oldRuntime.agentType, oldRuntime.configHash); err != nil {
		t.Fatal(err)
	}

	modelChange := sub
	modelChange.Proxy.Model = "new-model"
	engine.cfg.Subscriptions[0] = modelChange
	newRuntime, _, err := engine.runtimeFor(modelChange, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	if newRuntime == oldRuntime {
		t.Fatal("model update reused the old runtime")
	}
	if oldSession.Alive() {
		t.Fatal("model update did not close the old session")
	}
	if got := engine.store.Session(key); got != "" {
		t.Fatalf("persisted session after incompatible runtime switch = %q, want cleared", got)
	}
}

func TestPersistedRuntimeFingerprintRejectsIncompatibleResumeAfterRestart(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*dingconfig.SubscriptionConfig, *dingconfig.Config, string)
	}{
		{name: "model", mutate: func(sub *dingconfig.SubscriptionConfig, _ *dingconfig.Config, _ string) {
			sub.Proxy.Model = "new-model"
		}},
		{name: "options", mutate: func(sub *dingconfig.SubscriptionConfig, _ *dingconfig.Config, _ string) {
			sub.Proxy.Options = map[string]any{"backend": "new-backend"}
		}},
		{name: "workdir", mutate: func(sub *dingconfig.SubscriptionConfig, _ *dingconfig.Config, root string) {
			workDir := filepath.Join(root, "new-workdir")
			if err := os.MkdirAll(workDir, 0o755); err != nil {
				panic(err)
			}
			sub.Proxy.WorkDir = workDir
		}},
		{name: "prompt_contract", mutate: func(sub *dingconfig.SubscriptionConfig, _ *dingconfig.Config, _ string) {
			sub.ExecutionPolicy = dingconfig.ExecutionPolicyDisabled
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "done" }}}}
			agentType := fmt.Sprintf("stub-restart-fence-%s-%d", tt.name, time.Now().UnixNano())
			registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
			cfg := &dingconfig.Config{
				Runtime: dingconfig.RuntimeConfig{DataDir: root, ListenInterval: time.Second},
				Agents: map[string]dingconfig.AgentConfig{
					"subscription_proxy": {Type: agentType},
					"execution":          {Type: agentType},
				},
				Subscriptions: []dingconfig.SubscriptionConfig{{
					ID: "sub-restart", Name: "restart", Platform: "dingtalkdws",
					Source: dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
					Mode:   dingconfig.ModeTranslatePrivate, SendPolicy: dingconfig.SendPolicyApproval,
					ProxyAgent: "subscription_proxy",
				}},
			}
			cfg.ApplyDefaults()
			store, err := NewStore(root)
			if err != nil {
				t.Fatal(err)
			}
			firstEngine := NewEngine(cfg, store)
			oldSub := cfg.Subscriptions[0]
			oldSpec, err := firstEngine.agentRuntimeSpec(oldSub, "proxy")
			if err != nil {
				t.Fatal(err)
			}
			if err := store.SetSessionWithRuntimeMetadata(oldSpec.key, "old-session", oldSpec.promptHash, oldSpec.agentType, oldSpec.configHash); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			changedCfg := cfg.Clone()
			tt.mutate(&changedCfg.Subscriptions[0], changedCfg, root)
			changedCfg.ApplyDefaults()
			store, err = NewStore(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			restarted := NewEngine(changedCfg, store)
			newSpec, err := restarted.agentRuntimeSpec(changedCfg.Subscriptions[0], "proxy")
			if err != nil {
				t.Fatal(err)
			}
			if newSpec.configHash == oldSpec.configHash {
				t.Fatalf("%s mutation did not change runtime fingerprint %q", tt.name, oldSpec.configHash)
			}
			seedTurnOutputItem(t, restarted, "item-restart")
			if _, err := restarted.runAgentTurn(context.Background(), changedCfg.Subscriptions[0], "item-restart", "proxy", buildDirectiveOnlyProxyTurnInput(changedCfg.Subscriptions[0], "test_task", "continue"), nil); err != nil {
				t.Fatal(err)
			}
			if got := agent.startedSessionIDs(); len(got) != 1 || got[0] != "" {
				t.Fatalf("restart resumed incompatible session IDs %v", got)
			}
			snapshot := store.Snapshot()
			if got := snapshot.SessionConfigHashes[newSpec.key]; got != newSpec.configHash {
				t.Fatalf("persisted current config hash = %q, want %q", got, newSpec.configHash)
			}
		})
	}
}

func TestFreshCustomProxyWorkDirUsesCurrentUserLevelSnapshot(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	customWorkDir := t.TempDir()
	sub.Proxy.WorkDir = customWorkDir
	engine.cfg.Subscriptions[0].Proxy.WorkDir = customWorkDir
	proxyDir := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	if err := os.MkdirAll(filepath.Join(proxyDir, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := engine.runtimeFor(sub, "proxy"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxyDir, "memory.md"), []byte("runtime 创建后的最新 snapshot"), 0o644); err != nil {
		t.Fatal(err)
	}

	seedTurnOutputItem(t, engine, "item-custom")
	if _, err := engine.runAgentTurn(context.Background(), sub, "item-custom", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "本轮任务"), nil); err != nil {
		t.Fatal(err)
	}

	prompt := agent.prompts[0]
	if !strings.Contains(prompt, "runtime 创建后的最新 snapshot") {
		t.Fatalf("custom workdir fresh turn must read a current user-level snapshot:\n%s", prompt)
	}
	turnInput := mustParseProxyTurnInputForTest(t, prompt)
	if proxyTurnDirectiveText(turnInput, "test_task") != "本轮任务" {
		t.Fatalf("custom workdir current task = %#v", turnInput.TurnDirectives.Directives)
	}
	for _, want := range []string{"memory/session-summary.md", "本轮任务"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("custom workdir bootstrap missing %q:\n%s", want, prompt)
		}
	}
}

func TestResetProxySessionIsModelFreeAndNextTurnRecovers(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "真实任务结果" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		{ID: "history-reset", Sender: "甲", Content: "重置前的聊天", CreateTime: "10:00", CreateTimeUnixMilli: 1},
	})
	proxyDir := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	if err := os.MkdirAll(filepath.Join(proxyDir, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxyDir, "memory", "session-summary.md"), []byte("## 2026-07-20 10:00\n轮转后继续"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldRT, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	oldSession, err := agent.StartSession(context.Background(), "old-session")
	if err != nil {
		t.Fatal(err)
	}
	oldRT.session = oldSession
	key := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(key, "old-session", oldRT.promptHash, oldRT.agentType, oldRT.configHash); err != nil {
		t.Fatal(err)
	}

	sid, err := engine.ResetProxySession(context.Background(), sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sid != "" {
		t.Fatalf("model-free reset session id = %q, want empty until the next real turn", sid)
	}
	if agent.promptCount() != 0 {
		t.Fatalf("reset must not send an initialization model turn: prompts=%v", agent.prompts)
	}
	if oldSession.Alive() {
		t.Fatal("reset must synchronously close the old agent session")
	}
	if got := engine.store.Session(key); got != "" {
		t.Fatalf("stored session after reset = %q, want empty", got)
	}

	seedTurnOutputItem(t, engine, "item-after-reset")
	result, err := engine.runAgentTurn(context.Background(), sub, "item-after-reset", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理真实任务"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result != "真实任务结果" {
		t.Fatalf("first real turn after reset = %q, want real result", result)
	}
	prompt := agent.prompts[0]
	turnInput := mustParseProxyTurnInputForTest(t, prompt)
	if proxyTurnDirectiveText(turnInput, "test_task") != "处理真实任务" {
		t.Fatalf("reset current task = %#v", turnInput.TurnDirectives.Directives)
	}
	for _, want := range []string{"memory/session-summary.md", "previous_session_id: stub-session", "重置前的聊天", "处理真实任务"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("first real turn after reset missing %q:\n%s", want, prompt)
		}
	}
	onDisk := mustReadFile(t, filepath.Join(proxyDir, "memory", "session-summary.md"))
	if !strings.Contains(onDisk, "轮转后继续") {
		t.Fatalf("reset lost session summary: %q", onDisk)
	}
}

func TestResetProxySessionSerializesRuntimeReplacement(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	oldRT, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	closeStarted := make(chan struct{})
	closeRelease := make(chan struct{})
	oldRT.session = &stubSession{
		agent:        agent,
		events:       make(chan agentruntime.Event, 1),
		closeStarted: closeStarted,
		closeRelease: closeRelease,
	}

	type resetResult struct {
		sid string
		err error
	}
	resetDone := make(chan resetResult, 1)
	go func() {
		sid, err := engine.ResetProxySession(context.Background(), sub.ID)
		resetDone <- resetResult{sid: sid, err: err}
	}()

	select {
	case <-closeStarted:
	case <-time.After(time.Second):
		t.Fatal("reset did not close the old agent session")
	}

	runtimeDone := make(chan *agentRuntime, 1)
	go func() {
		rt, _, _ := engine.runtimeFor(sub, "proxy")
		runtimeDone <- rt
	}()
	select {
	case <-runtimeDone:
		t.Fatal("runtimeFor created a competing runtime while reset was in progress")
	case <-time.After(50 * time.Millisecond):
	}

	close(closeRelease)
	result := <-resetDone
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.sid != "" {
		t.Fatalf("lazy reset returned session id %q", result.sid)
	}
	newRT := <-runtimeDone
	if newRT == nil || newRT == oldRT {
		t.Fatalf("runtimeFor returned stale runtime: old=%p new=%p", oldRT, newRT)
	}
	key := engine.runtimeKey(sub, "proxy")
	stored, err := engine.storeRuntimeSessionIfCurrent(key, oldRT, "stale-session")
	if err != nil {
		t.Fatal(err)
	}
	if stored {
		t.Fatal("replaced runtime must not persist a late session id")
	}
	if got := engine.store.Session(key); got != "" {
		t.Fatalf("stored session = %q, want empty after lazy reset", got)
	}
}

func TestStoreRuntimeSessionIfCurrentReturnsPersistenceError(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	rt, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	engine.store.SetFaultPersist(func() error { return fmt.Errorf("injected persist failure") })

	stored, err := engine.storeRuntimeSessionIfCurrent(engine.runtimeKey(sub, "proxy"), rt, "new-session")
	if err == nil {
		t.Fatal("session persistence failure was swallowed")
	}
	if stored {
		t.Fatal("failed session persistence reported success")
	}
	if got := engine.store.Session(engine.runtimeKey(sub, "proxy")); got != "" {
		t.Fatalf("failed session persistence left in-memory id %q", got)
	}
}

func TestAppendSessionSummaryReadsCanonicalPostTurnState(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	item := &InboxItem{
		ID:             "summary-canonical",
		SubscriptionID: sub.ID,
		Subscription:   sub.Name,
		Status:         StatusProcessing,
		Message:        testMessage("summary-message", "帮我处理任务"),
		Source:         sub.Source,
		Mode:           sub.Mode,
		SendPolicy:     sub.SendPolicy,
	}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := engine.store.MutateItem(item.ID, func(current *InboxItem) {
		current.Status = StatusSent
		current.ReplyDraft = "真正发出的回复"
		current.SentAt = &now
	}); err != nil {
		t.Fatal(err)
	}

	engine.appendSessionSummary(sub.ID, item.ID)
	path := filepath.Join(ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID), "memory", "session-summary.md")
	summary := mustReadFile(t, path)
	for _, want := range []string{"已发送：", "真正发出的回复", "状态：sent"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("canonical summary missing %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "状态：processing") {
		t.Fatalf("summary persisted stale pre-turn status:\n%s", summary)
	}
	if strings.Contains(summary, item.ID) {
		t.Fatalf("summary leaked internal item id:\n%s", summary)
	}
}

// 5s（测试 20ms）滚动窗内的多条消息合并为同一轮，proxy 只跑一次。
func TestRoundBatchesMessagesInWindow(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "好的", false, nil)
			}
			return "已处理"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "第一条"))
	engine.EnqueueMessage(sub, testMessage("m2", "第二条"))

	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusDraft
	}, "round to reach draft")

	item := soleOpenItem(engine)
	if got := len(item.AllMessages()); got != 2 {
		t.Fatalf("expected 2 messages in round, got %d", got)
	}
	if agent.promptCount() != 1 {
		t.Fatalf("expected single proxy turn, got %d", agent.promptCount())
	}
	if !strings.Contains(agent.prompts[0], "第二条") {
		t.Fatalf("batched prompt missing second message: %s", agent.prompts[0])
	}
}

func TestTriggerScopeNoneDoesNotCreateAgentRound(t *testing.T) {
	agentType := fmt.Sprintf("stub-none-%d", time.Now().UnixNano())
	agent := &stubAgent{}
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})

	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ListenInterval = 10 * time.Millisecond
	cfg.Agents = map[string]dingconfig.AgentConfig{
		"subscription_proxy": {Type: agentType},
		"execution":          {Type: agentType},
	}
	sub := dingconfig.SubscriptionConfig{
		ID:           "sub-none",
		Name:         "仅展示",
		Platform:     "dingtalkdws",
		Source:       dingconfig.SourceConfig{Type: "group", Target: "cid-none"},
		TriggerScope: "none",
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(5 * time.Millisecond)

	engine.EnqueueMessage(sub, testMessage("m-none", "只展示"))
	time.Sleep(20 * time.Millisecond)

	if got := len(store.ListInbox()); got != 0 {
		t.Fatalf("inbox len = %d, want 0", got)
	}
	if got := agent.promptCount(); got != 0 {
		t.Fatalf("agent prompt count = %d, want 0", got)
	}
}

func TestDefaultSubscribeConversationsCreatesPassiveSubscription(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-auto","title":"自动群","singleChat":false,"unreadCount":2,"lastMessage":{"openMessageId":"msg-mention","openConversationId":"cid-auto","sender":"对方","senderUserId":"other","content":"@邓鑫怀 看下","createTime":"2026-06-29 10:00:00"}}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.GroupMentions.When.TriggerScope = dingconfig.TriggerScopeNone
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.selfInfo = &platformapi.SelfInfo{Name: "邓鑫怀"}
	var saved dingconfig.Config
	engine.SetConfigSaver(func(cfg *dingconfig.Config) error {
		data, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &saved)
	})

	n, err := engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("defaultSubscribeConversations() error = %v", err)
	}
	if n != 1 {
		t.Fatalf("defaultSubscribeConversations() = %d, want 1", n)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions len = %d, want 1", len(cfg.Subscriptions))
	}
	sub := cfg.Subscriptions[0]
	if sub.Name != "自动群" || sub.Source.Type != "group" || sub.Source.Target != "cid-auto" {
		t.Fatalf("subscription = %#v", sub)
	}
	if sub.TriggerScope != "none" {
		t.Fatalf("TriggerScope = %q, want none", sub.TriggerScope)
	}
	if sub.SendPolicy != dingconfig.SendPolicyApproval {
		t.Fatalf("SendPolicy = %q, want approval", sub.SendPolicy)
	}
	if sub.CreatedBy != dingconfig.DefaultSubscriptionCreatedBy || sub.DefaultSubscriptionKind != dingconfig.DefaultSubscriptionKindGroupMentions {
		t.Fatalf("default subscription source = %q/%q", sub.CreatedBy, sub.DefaultSubscriptionKind)
	}
	proxyDir := ProxyWorkDir(dir, sub.ID)
	agentsPath := filepath.Join(proxyDir, "AGENTS.md")
	agents, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("auto subscription should initialize AGENTS.md: %v", err)
	}
	if !strings.Contains(string(agents), "memory.md") {
		t.Fatalf("AGENTS.md should include memory index, got:\n%s", string(agents))
	}
	if _, err := os.Stat(filepath.Join(proxyDir, "memory")); err != nil {
		t.Fatalf("auto subscription should initialize memory dir: %v", err)
	}
	for _, name := range []string{"style.md", "profile.md", "memory.md"} {
		if _, err := os.Stat(filepath.Join(proxyDir, name)); err != nil {
			t.Fatalf("auto subscription should initialize %s: %v", name, err)
		}
	}
	if len(saved.Subscriptions) != 1 || saved.Subscriptions[0].TriggerScope != "none" {
		t.Fatalf("saved config subscriptions = %#v", saved.Subscriptions)
	}
}

func TestDefaultSubscribeConversationsCanTriggerUnread(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-auto","title":"自动群","singleChat":false,"unreadCount":2,"lastMessage":{"openMessageId":"msg-mention","openConversationId":"cid-auto","sender":"对方","senderUserId":"other","content":"@邓鑫怀 看下","createTime":"2026-06-29 10:00:00"}}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.selfInfo = &platformapi.SelfInfo{Name: "邓鑫怀"}
	var saved dingconfig.Config
	engine.SetConfigSaver(func(cfg *dingconfig.Config) error {
		data, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &saved)
	})

	n, err := engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("defaultSubscribeConversations() error = %v", err)
	}
	if n != 1 {
		t.Fatalf("defaultSubscribeConversations() = %d, want 1", n)
	}
	sub := cfg.Subscriptions[0]
	if sub.TriggerScope != dingconfig.TriggerScopeOthers {
		t.Fatalf("TriggerScope = %q, want others (the factory default rule)", sub.TriggerScope)
	}
	if got := sub.EffectiveTriggerScope(); got != "others" {
		t.Fatalf("EffectiveTriggerScope = %q, want others", got)
	}
	if len(sub.TriggerKeywords) != 1 || sub.TriggerKeywords[0] != "{me}" {
		t.Fatalf("TriggerKeywords = %#v, want {me}", sub.TriggerKeywords)
	}
	if len(saved.Subscriptions) != 1 || saved.Subscriptions[0].TriggerScope != dingconfig.TriggerScopeOthers {
		t.Fatalf("saved config subscriptions = %#v", saved.Subscriptions)
	}
}

func TestDefaultSubscribeDirectAppliesConfiguredRule(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"title":"自动私聊","singleChat":true,"userId":"user-auto","openDingTalkId":"open-auto","unreadCount":1,"lastMessage":{"openMessageId":"msg-direct","sender":"对方","senderUserId":"user-auto","senderOpenDingTalkId":"open-auto","content":"私聊未读","createTime":"2026-06-29 10:00:00"}}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.When.TriggerScope = dingconfig.TriggerScopeNone
	cfg.Runtime.DefaultSubscriptions.Direct.Boundary.SendPolicy = dingconfig.SendPolicyAlways
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)

	n, err := engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("defaultSubscribeConversations() error = %v", err)
	}
	if n != 1 {
		t.Fatalf("defaultSubscribeConversations() = %d, want 1", n)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions len = %d, want 1", len(cfg.Subscriptions))
	}
	sub := cfg.Subscriptions[0]
	if sub.Source.Type != "user" || sub.Source.Target != "user-auto" || sub.Source.TargetOpenID != "open-auto" {
		t.Fatalf("subscription source = %#v", sub.Source)
	}
	if sub.DefaultSubscriptionKind != dingconfig.DefaultSubscriptionKindDirect {
		t.Fatalf("DefaultSubscriptionKind = %q, want direct", sub.DefaultSubscriptionKind)
	}
	if sub.SendPolicy != dingconfig.SendPolicyAlways {
		t.Fatalf("SendPolicy = %q, want always", sub.SendPolicy)
	}
	if sub.TriggerScope != "none" {
		t.Fatalf("TriggerScope = %q, want none", sub.TriggerScope)
	}
	if len(sub.TriggerKeywords) != 0 {
		t.Fatalf("TriggerKeywords = %#v, want empty for direct default subscription", sub.TriggerKeywords)
	}
	if got := len(store.ListInbox()); got != 0 {
		t.Fatalf("a default rule with trigger_scope none should not create inbox round, got %d items", got)
	}
	if msgs := store.LoadMessages(sub.ID, 0, 0, 10); len(msgs) != 1 || msgs[0].ID != "msg-direct" {
		t.Fatalf("stored messages = %#v, want injected direct last unread message", msgs)
	}
}

func TestDefaultSubscriptionDeduplicatesMirroredConversationAcrossProfiles(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	bin := writeRepairFakeDWS(t, dir, nil, nil, "")
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)

	conversations := []platformapi.ActiveConversation{
		{
			ID:    "cid-mirror",
			Title: "镜像群",
			Source: dingconfig.SourceConfig{
				Type:           "group",
				Target:         "cid-mirror",
				ConversationID: "cid-mirror",
				Profile:        "corp-secondary",
			},
		},
		{
			ID:    "cid-mirror",
			Title: "镜像群",
			Source: dingconfig.SourceConfig{
				Type:           "group",
				Target:         "cid-mirror",
				ConversationID: "cid-mirror",
			},
		},
	}

	n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), conversations, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(cfg.Subscriptions) != 1 {
		t.Fatalf("added/subscriptions = %d/%d, want 1/1", n, len(cfg.Subscriptions))
	}
	// v2.5.3 不变量：自动订阅创建即物化，空 profile 镜像群钉到当前主组织。
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("mirror owner profile = %q, want materialized primary org", got)
	}
}

func TestDefaultSubscriptionKeepsDistinctConversationsProfileIsolated(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)

	conversations := []platformapi.ActiveConversation{
		{
			ID:    "cid-primary",
			Title: "同名用户",
			Source: dingconfig.SourceConfig{
				Type:           "user",
				Target:         "same-target",
				TargetOpenID:   "same-open-id",
				ConversationID: "cid-primary",
			},
		},
		{
			ID:    "cid-secondary",
			Title: "同名用户",
			Source: dingconfig.SourceConfig{
				Type:           "user",
				Target:         "same-target",
				TargetOpenID:   "same-open-id",
				ConversationID: "cid-secondary",
				Profile:        "corp-secondary",
			},
		},
	}

	n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), conversations, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(cfg.Subscriptions) != 2 {
		t.Fatalf("added/subscriptions = %d/%d, want 2/2", n, len(cfg.Subscriptions))
	}
}

func TestDefaultSubscriptionKeepsUnboundDirectFallbackIDsProfileIsolated(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)

	primary := platformapi.ActiveConversation{
		ID: "same-open-id",
		Source: dingconfig.SourceConfig{
			Type:         "user",
			Target:       "same-target",
			TargetOpenID: "same-open-id",
		},
	}
	secondary := primary
	secondary.Source.Profile = "corp-secondary"

	n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), []platformapi.ActiveConversation{primary, secondary}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(cfg.Subscriptions) != 2 {
		t.Fatalf("added/subscriptions = %d/%d, want 2/2", n, len(cfg.Subscriptions))
	}
	for _, sub := range cfg.Subscriptions {
		if sub.Source.ConversationID != "" {
			t.Fatalf("fallback direct ID must not become conversation ID: %#v", sub.Source)
		}
	}
}

func TestDefaultSubscriptionLearnedConversationClaimsCrossProfileMirror(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	existingSource := dingconfig.SourceConfig{
		Type:         "user",
		Target:       "same-target",
		TargetOpenID: "same-open-id",
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       deriveSubscriptionID(existingSource),
		Name:     "已有私聊",
		Platform: "dingtalkdws",
		Source:   existingSource,
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)

	conversations := []platformapi.ActiveConversation{
		{
			ID:    "cid-direct",
			Title: "已有私聊",
			Source: dingconfig.SourceConfig{
				Type:         "user",
				Target:       "same-target",
				TargetOpenID: "same-open-id",
			},
		},
		{
			ID:    "cid-direct",
			Title: "已有私聊",
			Source: dingconfig.SourceConfig{
				Type:           "user",
				Target:         "same-target",
				TargetOpenID:   "same-open-id",
				ConversationID: "cid-direct",
				Profile:        "corp-secondary",
			},
		},
	}

	n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), conversations, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || len(cfg.Subscriptions) != 1 {
		t.Fatalf("added/subscriptions = %d/%d, want 0/1", n, len(cfg.Subscriptions))
	}
	if got := cfg.Subscriptions[0].Source.ConversationID; got != "cid-direct" {
		t.Fatalf("learned conversation ID = %q, want cid-direct", got)
	}
}

func TestDefaultSubscriptionSkipsExistingCrossProfileMirrorBeforeUnreadFetch(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\necho '{\"success\":true,\"result\":{\"messages\":[]}}'\n", calls)
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	primarySource := dingconfig.SourceConfig{
		Type:           "group",
		Target:         "cid-mirror",
		ConversationID: "cid-mirror",
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       deriveSubscriptionID(primarySource),
		Name:     "镜像群",
		Platform: "dingtalkdws",
		Source:   primarySource,
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	adapter := dingtalkdws.New(singleProfileTestOptions(dwsBin))
	unread := []platformapi.ActiveConversation{{
		ID:                         "cid-mirror",
		Title:                      "镜像群",
		UnreadCount:                1,
		LastMessageCreateUnixMilli: 1782727200000,
		Source: dingconfig.SourceConfig{
			Type:           "group",
			Target:         "cid-mirror",
			ConversationID: "cid-mirror",
			Profile:        "corp-secondary",
		},
	}}

	got, err := engine.defaultSubscriptionConversationsFromUnread(context.Background(), engine.beginPollCycle(), adapter, unread, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("candidates = %#v, want none for an existing cross-profile mirror", got)
	}
	if data, err := os.ReadFile(calls); err == nil && len(data) > 0 {
		t.Fatalf("DWS should not be called for an existing mirror, calls:\n%s", data)
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestDefaultSubscriptionSkipsUnmentionedGroupUnread(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-auto","title":"自动群","singleChat":false,"unreadCount":2,"lastMessage":{"openMessageId":"msg-normal","openConversationId":"cid-auto","sender":"对方","senderUserId":"other","content":"普通群消息","createTime":"2026-06-29 10:00:00"}}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.selfInfo = &platformapi.SelfInfo{Name: "邓鑫怀"}

	n, err := engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("defaultSubscribeConversations() error = %v", err)
	}
	if n != 0 {
		t.Fatalf("defaultSubscribeConversations() = %d, want 0", n)
	}
	if len(cfg.Subscriptions) != 0 {
		t.Fatalf("subscriptions len = %d, want 0", len(cfg.Subscriptions))
	}
}

func TestDefaultSubscriptionChecksUnreadGroupWindowForMention(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-auto","title":"自动群","singleChat":false,"unreadPoint":2,"lastMsgCreateAt":1782727200000}]}}
JSON
    ;;
  *"chat message list"*"--group cid-auto"*)
    cat <<'JSON'
{"success":true,"result":{"messages":[{"openMessageId":"msg-normal","openConversationId":"cid-auto","sender":"对方","senderUserId":"other","content":"普通未读","createTime":"2026-06-29 09:59:00"},{"openMessageId":"msg-mention","openConversationId":"cid-auto","sender":"对方","senderUserId":"other","content":"@邓鑫怀 看下","createTime":"2026-06-29 10:00:00"}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.selfInfo = &platformapi.SelfInfo{Name: "邓鑫怀"}

	n, err := engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("defaultSubscribeConversations() error = %v", err)
	}
	if n != 1 {
		t.Fatalf("defaultSubscribeConversations() = %d, want 1", n)
	}
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].Source.Target != "cid-auto" {
		t.Fatalf("subscriptions = %#v, want cid-auto", cfg.Subscriptions)
	}
	if msgs := store.LoadMessages(cfg.Subscriptions[0].ID, 0, 0, 10); len(msgs) != 1 || msgs[0].ID != "msg-mention" {
		t.Fatalf("stored messages = %#v, want unread mention only", msgs)
	}
}

func TestDefaultSubscriptionBudgetsUnreadGroupMentionFetchesPerCycle(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[
  {"openConversationId":"cid-a","title":"群 A","singleChat":false,"unreadPoint":1,"lastMsgCreateAt":1782727200000},
  {"openConversationId":"cid-b","title":"群 B","singleChat":false,"unreadPoint":1,"lastMsgCreateAt":1782727200000},
  {"openConversationId":"cid-c","title":"群 C","singleChat":false,"unreadPoint":1,"lastMsgCreateAt":1782727200000}
]}}
JSON
    ;;
  *"chat message list"*)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
  *)
    echo '{"success":true,"result":{}}'
    ;;
esac
`, calls)
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 6, 29, 10, 0, 0, 0, time.Local)
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{Name: "邓鑫怀", UserID: "self"})
	engine.defaultSubscriptionNow = func() time.Time { return now }

	for cycle, wantPending := range []int{2, 1, 0} {
		if n, err := engine.defaultSubscribeConversations(context.Background()); err != nil || n != 0 {
			t.Fatalf("cycle %d defaultSubscribeConversations() = %d, %v", cycle+1, n, err)
		}
		if got := len(store.PendingDefaultGroupMentions()); got != wantPending {
			t.Fatalf("cycle %d pending candidates = %d, want %d", cycle+1, got, wantPending)
		}
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(data), "--forward=false"); got != cycle+1 {
			t.Fatalf("cycle %d group fetches = %d, want %d; calls:\n%s", cycle+1, got, cycle+1, data)
		}
		now = now.Add(defaultGroupMentionBudgetDefer)
	}
}

func TestDefaultSubscriptionRetriesFailedUnreadMentionAfterConversationBecomesReadAndRestart(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	failedOnce := filepath.Join(dir, "group-window-failed-once")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    if [ -f %q ]; then
      echo '{"success":true,"result":{"conversations":[]}}'
    else
      cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-retry","title":"待补偿群","singleChat":false,"unreadPoint":2,"lastMsgCreateAt":1782727200000}]}}
JSON
    fi
    ;;
  *"chat message list"*"--group cid-retry"*)
    if [ ! -f %q ]; then
      touch %q
      echo '{"success":false,"errorCode":"RATE_LIMIT_ERROR","errorMessage":"busy"}' >&2
      exit 1
    fi
    cat <<'JSON'
{"success":true,"result":{"messages":[{"openMessageId":"msg-mention-retry","openConversationId":"cid-retry","sender":"对方","senderUserId":"other","content":"@邓鑫怀 补偿成功","createTime":"2026-06-29 10:00:00"}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`, failedOnce, failedOnce, failedOnce)
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 29, 10, 0, 0, 0, time.Local)
	engine := NewEngine(cfg, store)
	engine.selfInfo = &platformapi.SelfInfo{Name: "邓鑫怀"}
	engine.defaultSubscriptionNow = func() time.Time { return now }

	n, err := engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("first defaultSubscribeConversations() error = %v", err)
	}
	if n != 0 || len(cfg.Subscriptions) != 0 {
		t.Fatalf("first attempt created subscription: n=%d subscriptions=%#v", n, cfg.Subscriptions)
	}
	pending := store.PendingDefaultGroupMentions()
	if len(pending) != 1 {
		t.Fatalf("pending retries = %#v, want one durable candidate", pending)
	}
	for _, item := range pending {
		if item.Attempts != 1 || !item.NextAttemptAt.Equal(now.Add(defaultGroupMentionRetryBase)) {
			t.Fatalf("pending retry = %#v, want attempts=1 and initial backoff", item)
		}
	}

	// The DWS unread list is empty now, but the retry is not due yet. It must
	// remain durable without re-querying or being discarded.
	n, err = engine.defaultSubscribeConversations(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("backoff defaultSubscribeConversations() = %d, %v", n, err)
	}
	if got := store.PendingDefaultGroupMentions(); len(got) != 1 {
		t.Fatalf("pending retries during backoff = %#v, want one", got)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine = NewEngine(cfg, store)
	engine.selfInfo = &platformapi.SelfInfo{Name: "邓鑫怀"}
	engine.defaultSubscriptionNow = func() time.Time { return now.Add(profileRateLimitBackoffBase + time.Second) }

	n, err = engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("retry defaultSubscribeConversations() error = %v", err)
	}
	if n != 1 || len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].Source.Target != "cid-retry" {
		t.Fatalf("retry result: n=%d subscriptions=%#v, want cid-retry", n, cfg.Subscriptions)
	}
	if got := store.PendingDefaultGroupMentions(); len(got) != 0 {
		t.Fatalf("pending retries after subscription = %#v, want empty", got)
	}
	if msgs := store.LoadMessages(cfg.Subscriptions[0].ID, 0, 0, 10); len(msgs) != 1 || msgs[0].ID != "msg-mention-retry" {
		t.Fatalf("stored messages = %#v, want recovered mention", msgs)
	}
}

func TestDefaultSubscriptionClearsPendingRetryAfterSuccessfulNoMention(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	failedOnce := filepath.Join(dir, "group-window-failed-once")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    if [ -f %q ]; then
      echo '{"success":true,"result":{"conversations":[]}}'
    else
      echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-no-mention","title":"普通群","singleChat":false,"unreadPoint":1,"lastMsgCreateAt":1782727200000}]}}'
    fi
    ;;
  *"chat message list"*"--group cid-no-mention"*)
    if [ ! -f %q ]; then
      touch %q
      echo '{"success":false,"errorCode":"RATE_LIMIT_ERROR","errorMessage":"busy"}' >&2
      exit 1
    fi
    echo '{"success":true,"result":{"messages":[{"openMessageId":"msg-normal-retry","openConversationId":"cid-no-mention","sender":"对方","senderUserId":"other","content":"普通消息","createTime":"2026-06-29 10:00:00"}]}}'
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`, failedOnce, failedOnce, failedOnce)
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 6, 29, 10, 0, 0, 0, time.Local)
	engine := NewEngine(cfg, store)
	engine.selfInfo = &platformapi.SelfInfo{Name: "邓鑫怀"}
	engine.defaultSubscriptionNow = func() time.Time { return now }
	if n, err := engine.defaultSubscribeConversations(context.Background()); err != nil || n != 0 {
		t.Fatalf("first defaultSubscribeConversations() = %d, %v", n, err)
	}
	if got := store.PendingDefaultGroupMentions(); len(got) != 1 {
		t.Fatalf("pending retries = %#v, want one", got)
	}

	engine.defaultSubscriptionNow = func() time.Time { return now.Add(profileRateLimitBackoffBase + time.Second) }
	if n, err := engine.defaultSubscribeConversations(context.Background()); err != nil || n != 0 {
		t.Fatalf("retry defaultSubscribeConversations() = %d, %v", n, err)
	}
	if len(cfg.Subscriptions) != 0 {
		t.Fatalf("subscriptions = %#v, want none", cfg.Subscriptions)
	}
	if got := store.PendingDefaultGroupMentions(); len(got) != 0 {
		t.Fatalf("pending retries after successful no-mention check = %#v, want empty", got)
	}
}

func TestDefaultSubscriptionIgnoresReadMentionsOutsideUnreadConversations(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"list-mentions"*)
    echo "list-mentions should not be used for default subscription unread detection" >&2
    exit 1
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.selfInfo = &platformapi.SelfInfo{Name: "邓鑫怀"}

	n, err := engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("defaultSubscribeConversations() error = %v", err)
	}
	if n != 0 {
		t.Fatalf("defaultSubscribeConversations() = %d, want 0", n)
	}
	if len(cfg.Subscriptions) != 0 {
		t.Fatalf("subscriptions len = %d, want 0", len(cfg.Subscriptions))
	}
	if got := len(store.ListInbox()); got != 0 {
		t.Fatalf("inbox len = %d, want 0", got)
	}
}

func TestDefaultSubscriptionLastMessageEnqueuedOutsideColdLookback(t *testing.T) {
	agentType := fmt.Sprintf("stub-default-last-%d", time.Now().UnixNano())
	agent := &stubAgent{}
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})

	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"title":"自动单聊","singleChat":true,"userId":"user-auto","openDingTalkId":"open-auto","unreadCount":1,"lastMessage":{"openMessageId":"msg-old-unread","sender":"对方","senderUserId":"other","senderOpenDingTalkId":"open-other","content":"两小时前的未读私聊","createTime":"2026-06-29 08:00:00"}}]}}
JSON
    ;;
  *"chat message list-direct"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"msg-old-unread","sender":"对方","senderUserId":"other","senderOpenDingTalkId":"open-other","content":"两小时前的未读私聊","createTime":"2026-06-29 08:00:00"}]}}'
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ListenInterval = 10 * time.Millisecond
	cfg.Agents = map[string]dingconfig.AgentConfig{
		"subscription_proxy": {Type: agentType},
		"execution":          {Type: agentType},
	}
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(5 * time.Millisecond)

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("PollOnce() = %d, %v; want the unread boundary from the conversation scan", n, err)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions len = %d, want 1", len(cfg.Subscriptions))
	}
	sub := cfg.Subscriptions[0]
	waitFor(t, 2*time.Second, func() bool {
		return len(store.ListInbox()) == 1
	}, "default subscription last message to create inbox round")
	item := store.ListInbox()[0]
	if item.SubscriptionID != sub.ID || item.Message.ID != "msg-old-unread" {
		t.Fatalf("inbox item = %#v, want last unread message for new subscription %s", item, sub.ID)
	}
	if msgs := store.LoadMessages(sub.ID, 0, 0, 10); len(msgs) != 1 || msgs[0].ID != "msg-old-unread" {
		t.Fatalf("stored messages = %#v, want injected last unread message", msgs)
	}
	if !store.Seen(sub.ID, "msg-old-unread") {
		t.Fatal("last unread message should be marked seen after injection")
	}
	waitFor(t, 2*time.Second, func() bool {
		items := store.ListInbox()
		return len(items) == 1 && items[0].Status != StatusQueued && items[0].Status != StatusProcessing
	}, "default subscription last message round to finish")
}

func TestDefaultSubscriptionExistingRetriesUnseenLastMessage(t *testing.T) {
	agentType := fmt.Sprintf("stub-default-retry-%d", time.Now().UnixNano())
	agent := &stubAgent{}
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		return agent, nil
	})

	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"title":"自动单聊","singleChat":true,"userId":"user-auto","openDingTalkId":"open-auto","unreadCount":1,"lastMessage":{"openMessageId":"msg-retry-unread","sender":"对方","senderUserId":"other","senderOpenDingTalkId":"open-other","content":"上次未完成注入的私聊","createTime":"2026-06-29 08:00:00"}}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	source := dingconfig.SourceConfig{Type: "user", Target: "user-auto", TargetOpenID: "open-auto"}
	existing := dingconfig.SubscriptionConfig{
		ID:                      deriveSubscriptionID(source),
		Name:                    "自动单聊",
		Platform:                "dingtalkdws",
		Source:                  source,
		Mode:                    dingconfig.ModeTranslatePrivate,
		SendPolicy:              dingconfig.SendPolicyApproval,
		ProxyAgent:              "subscription_proxy",
		ExecutionAgent:          "execution",
		ReplyMode:               dingconfig.ReplyModeResultOnly,
		CreatedBy:               dingconfig.DefaultSubscriptionCreatedBy,
		DefaultSubscriptionKind: dingconfig.DefaultSubscriptionKindDirect,
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ListenInterval = 10 * time.Millisecond
	cfg.Agents = map[string]dingconfig.AgentConfig{
		"subscription_proxy": {Type: agentType},
		"execution":          {Type: agentType},
	}
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{existing}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(5 * time.Millisecond)

	n, err := engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("defaultSubscribeConversations() error = %v", err)
	}
	if n != 0 {
		t.Fatalf("defaultSubscribeConversations() = %d, want 0 new subscriptions", n)
	}
	waitFor(t, 2*time.Second, func() bool {
		return len(store.ListInbox()) == 1
	}, "existing default subscription to retry last message injection")
	item := store.ListInbox()[0]
	if item.SubscriptionID != existing.ID || item.Message.ID != "msg-retry-unread" {
		t.Fatalf("inbox item = %#v, want retried last unread message for existing default subscription", item)
	}
	if !store.Seen(existing.ID, "msg-retry-unread") {
		t.Fatal("retried last unread message should be marked seen")
	}
	waitFor(t, 2*time.Second, func() bool {
		items := store.ListInbox()
		return len(items) == 1 && items[0].Status != StatusQueued && items[0].Status != StatusProcessing
	}, "retried last message round to finish")
}

func TestDefaultSubscribeConversationsFiltersTypes(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-group","title":"自动群","singleChat":false,"unreadCount":2},{"title":"自动单聊","singleChat":true,"userId":"user-auto","openDingTalkId":"open-auto","unreadCount":1}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)

	n, err := engine.defaultSubscribeConversations(context.Background())
	if err != nil {
		t.Fatalf("defaultSubscribeConversations() error = %v", err)
	}
	if n != 1 {
		t.Fatalf("defaultSubscribeConversations() = %d, want 1", n)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions len = %d, want 1", len(cfg.Subscriptions))
	}
	sub := cfg.Subscriptions[0]
	if sub.Source.Type != "user" || sub.Source.Target != "user-auto" || sub.Source.TargetOpenID != "open-auto" {
		t.Fatalf("subscription source = %#v", sub.Source)
	}
}

func TestPausedSubscriptionSkipsPollButAllowsExplicitSync(t *testing.T) {
	dir := t.TempDir()
	countFile := filepath.Join(dir, "count")
	dwsBin := filepath.Join(dir, "dws")
	script := fmt.Sprintf(`#!/bin/sh
count_file=%q
count=0
if [ -f "$count_file" ]; then
  count=$(cat "$count_file")
fi
count=$((count + 1))
echo "$count" > "$count_file"
cat <<'JSON'
{"success":true,"result":{"messages":[{"openMessageId":"msg-paused","sender":"雨至","content":"暂停订阅打开时同步","createTime":"2026-06-29 10:00:00"}]}}
JSON
`, countFile)
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: singleProfileTestOptions(dwsBin),
	}
	enabled := false
	sub := dingconfig.SubscriptionConfig{
		ID:       "sub-paused",
		Name:     "暂停订阅",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-paused"},
		Enabled:  &enabled,
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("PollOnce() = %d, %v; want 0, nil", n, err)
	}
	if _, err := os.Stat(countFile); !os.IsNotExist(err) {
		t.Fatalf("paused PollOnce should not call dws, count stat err = %v", err)
	}

	if issue := engine.EnsureSync(context.Background(), sub); issue != nil {
		t.Fatalf("EnsureSync() issue = %#v", issue)
	}
	gotCount, err := strconv.Atoi(strings.TrimSpace(mustReadFile(t, countFile)))
	if err != nil || gotCount <= 0 {
		t.Fatalf("dws call count = %d, %v; want positive count", gotCount, err)
	}
	if msgs := store.LoadMessages(sub.ID, 0, 0, 10); len(msgs) != 1 || msgs[0].ID != "msg-paused" {
		t.Fatalf("synced messages = %#v", msgs)
	}
}

func TestPollOnceSelfCCStandCommandCreatesProactiveRound(t *testing.T) {
	agent := &stubAgent{}
	engine, store := newPollOnceCCStandCommandEngine(t, agent, platformapi.Message{
		ID:                  "msg-command",
		OpenMessageID:       "msg-command",
		ConversationID:      "cid-command",
		Sender:              "我",
		SenderOpenID:        "open-self",
		Content:             "/cc-stand 记录这个 issue",
		CreateTime:          time.Now().Add(-time.Second).Format("2006-01-02 15:04:05"),
		CreateTimeUnixMilli: time.Now().Add(-time.Second).UnixMilli(),
	})

	n, err := engine.PollOnce(context.Background())
	if err != nil {
		t.Fatalf("PollOnce() error = %v", err)
	}
	if n != 1 {
		t.Fatalf("PollOnce() count = %d, want 1", n)
	}
	waitFor(t, 2*time.Second, func() bool {
		return agent.promptCount() == 1
	}, "proactive command prompt")

	items := store.ListInbox()
	if len(items) != 1 {
		t.Fatalf("inbox len = %d, want 1: %#v", len(items), items)
	}
	item := items[0]
	if item.OwnerCommand == nil || item.OwnerCommand.MessageID != "msg-command" || item.OwnerCommand.Content != "记录这个 issue" || item.ConsoleOrigin {
		t.Fatal("verified IM command lost its distinct owner provenance")
	}
	if !strings.HasPrefix(item.Message.ID, "proactive-") {
		t.Fatalf("item message id = %q, want proactive-*", item.Message.ID)
	}
	if strings.Contains(item.Message.Content, "/cc-stand") {
		t.Fatalf("proactive content should strip command prefix: %q", item.Message.Content)
	}
	if !strings.Contains(item.Message.Content, ccStandDingTalkCommandSource) ||
		!strings.Contains(item.Message.Content, "记录这个 issue") {
		t.Fatalf("proactive content missing source or prompt: %q", item.Message.Content)
	}

	agent.mu.Lock()
	prompt := agent.prompts[0]
	agent.mu.Unlock()
	turnInput := mustParseProxyTurnInputForTest(t, prompt)
	if !turnInput.BridgeState.Proactive || len(turnInput.ConversationMessages.Messages) != 1 || turnInput.ConversationMessages.Messages[0].Role != "owner_instruction" ||
		!strings.Contains(turnInput.ConversationMessages.Messages[0].Content, ccStandDingTalkCommandSource) || proxyTurnDirectiveText(turnInput, "proactive_instruction") == "" {
		t.Fatalf("prompt should use proactive instruction shape: %#v", turnInput)
	}
	if store.Seen("sub-command", "msg-command") == false {
		t.Fatal("original DingTalk command message should be marked seen")
	}
}

func TestPollOnceOtherCCStandTextUsesNormalMessagePath(t *testing.T) {
	agent := &stubAgent{}
	engine, store := newPollOnceCCStandCommandEngine(t, agent, platformapi.Message{
		ID:                  "msg-other-command",
		OpenMessageID:       "msg-other-command",
		ConversationID:      "cid-command",
		Sender:              "对方",
		SenderOpenID:        "open-other",
		Content:             "/cc-stand 记录这个 issue",
		CreateTime:          time.Now().Add(-time.Second).Format("2006-01-02 15:04:05"),
		CreateTimeUnixMilli: time.Now().Add(-time.Second).UnixMilli(),
	})

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("PollOnce() = %d, %v; want 1, nil", n, err)
	}
	waitFor(t, 2*time.Second, func() bool {
		return agent.promptCount() == 1
	}, "normal command-looking message prompt")

	items := store.ListInbox()
	if len(items) != 1 {
		t.Fatalf("inbox len = %d, want 1: %#v", len(items), items)
	}
	if strings.HasPrefix(items[0].Message.ID, "proactive-") {
		t.Fatalf("other sender should not create proactive item: %#v", items[0].Message)
	}
	if items[0].Message.ID != "msg-other-command" {
		t.Fatalf("item message id = %q, want original message id", items[0].Message.ID)
	}
}

func TestPollOnceEmptySelfCCStandCommandDoesNotTriggerSpecialEntry(t *testing.T) {
	agent := &stubAgent{}
	engine, store := newPollOnceCCStandCommandEngine(t, agent, platformapi.Message{
		ID:                  "msg-empty-command",
		OpenMessageID:       "msg-empty-command",
		ConversationID:      "cid-command",
		Sender:              "我",
		SenderOpenID:        "open-self",
		Content:             "/cc-stand   ",
		CreateTime:          time.Now().Add(-time.Second).Format("2006-01-02 15:04:05"),
		CreateTimeUnixMilli: time.Now().Add(-time.Second).UnixMilli(),
	})

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("PollOnce() = %d, %v; want 1, nil", n, err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := agent.promptCount(); got != 0 {
		t.Fatalf("empty self /cc-stand should not trigger agent, prompt count = %d", got)
	}
	if items := store.ListInbox(); len(items) != 0 {
		t.Fatalf("empty self /cc-stand should not create inbox item: %#v", items)
	}
}

func TestPollOnceDisabledSubscriptionSkipsCCStandCommand(t *testing.T) {
	agent := &stubAgent{}
	engine, store := newPollOnceCCStandCommandEngine(t, agent, platformapi.Message{
		ID:                  "msg-disabled-command",
		OpenMessageID:       "msg-disabled-command",
		ConversationID:      "cid-command",
		Sender:              "我",
		SenderOpenID:        "open-self",
		Content:             "/cc-stand 记录这个 issue",
		CreateTime:          time.Now().Add(-time.Second).Format("2006-01-02 15:04:05"),
		CreateTimeUnixMilli: time.Now().Add(-time.Second).UnixMilli(),
	})
	enabled := false
	engine.cfg.Subscriptions[0].Enabled = &enabled

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("PollOnce() = %d, %v; want 0, nil", n, err)
	}
	if got := agent.promptCount(); got != 0 {
		t.Fatalf("disabled subscription should not trigger agent, prompt count = %d", got)
	}
	if items := store.ListInbox(); len(items) != 0 {
		t.Fatalf("disabled subscription should not create inbox item: %#v", items)
	}
	if store.Seen("sub-command", "msg-disabled-command") {
		t.Fatal("disabled subscription should not mark command message seen")
	}
}

// proxy 轮次进行中来了新消息：打断、合并、同轮重入。
func TestRoundInterruptsProxyOnNewMessage(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{
		{hang: true}, // 第一次 proxy 轮次挂起
		{respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "合并后的回复", false, nil)
			}
			return "已处理"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "用满了？"))
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "first proxy turn to start")

	// proxy 挂起期间来了第二条 → 立即打断
	engine.EnqueueMessage(sub, testMessage("m2", "在吗"))

	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusDraft
	}, "merged round to reach draft")

	item := soleOpenItem(engine)
	if got := len(item.AllMessages()); got != 2 {
		t.Fatalf("expected merged round with 2 messages, got %d", got)
	}
	if agent.promptCount() != 2 {
		t.Fatalf("expected interrupted + rerun = 2 proxy turns, got %d", agent.promptCount())
	}
	if !strings.Contains(agent.prompts[1], "在吗") {
		t.Fatalf("rerun prompt missing merged message")
	}
	agent.mu.Lock()
	first := agent.sessions[0]
	agent.mu.Unlock()
	if !first.interrupted.Load() {
		t.Fatal("expected protocol interrupt on first session")
	}
	if !first.closed.Load() {
		t.Fatal("expected interrupted session to be closed for resume")
	}
}

// 引导（AddInstruction）在 proxy 挂起时打断并带引导重入。
func TestRoundSteersActiveProxyOnNewMessage(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{
		steerable: true,
		behaviors: []stubBehavior{
			{hang: true},
			{respond: func(prompt string) string {
				itemID := extractTestItemID(prompt, engine)
				if itemID != "" {
					_, _ = engine.InternalReply(context.Background(), itemID, "合并后的回复", false, nil)
				}
				return "已处理"
			}},
		},
	}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "先查第一批"))
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "first proxy turn to start")

	engine.EnqueueMessage(sub, testMessage("m2", "再加第二批"))

	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusDraft && item.DeliveredMsgCount == 2
	}, "steered round to reach terminal and commit its delivery cursor")

	item := soleOpenItem(engine)
	if got := len(item.AllMessages()); got != 2 {
		t.Fatalf("expected one round with 2 messages, got %d", got)
	}
	if item.DeliveredMsgCount != 2 {
		t.Fatalf("delivered message count = %d, want 2", item.DeliveredMsgCount)
	}
	if agent.promptCount() != 1 {
		t.Fatalf("steer must not start a second turn, sends=%d", agent.promptCount())
	}
	if agent.steerCount() != 1 {
		t.Fatalf("steer count = %d, want 1", agent.steerCount())
	}
	steers := agent.steerPrompts()
	if !strings.Contains(steers[0], "再加第二批") || strings.Contains(steers[0], "先查第一批") {
		t.Fatalf("steer payload must contain only new input: %s", steers[0])
	}
	agent.mu.Lock()
	first := agent.sessions[0]
	agent.mu.Unlock()
	if first.interrupted.Load() || first.closed.Load() {
		t.Fatal("successful steer must keep the active session running")
	}
}

func TestInstructionInterruptsProxy(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{respond: func(prompt string) string {
			if !strings.Contains(prompt, "简短点") {
				return "没看到引导"
			}
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "短回复", false, nil)
			}
			return "已处理"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "那个接口什么时候好？"))
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "proxy turn to start")

	item := soleOpenItem(engine)
	if err := engine.AddInstruction(context.Background(), item.ID, "简短点别提MR"); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 2*time.Second, func() bool {
		got := engine.store.Item(item.ID)
		return got != nil && got.Status == StatusDraft
	}, "instructed round to reach draft")

	got := engine.store.Item(item.ID)
	if got.ReplyDraft != "短回复" {
		t.Fatalf("instruction not applied, draft=%q", got.ReplyDraft)
	}
	if len(got.Instructions) != 1 {
		t.Fatalf("expected 1 instruction, got %d", len(got.Instructions))
	}
}

func TestInstructionAfterCompletedRoundStartsConsoleOriginRound(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "只在控制台显示" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	completed := newRoundItem(sub, []platformapi.Message{testMessage("m-complete", "旧消息")}, nil)
	completed.Status = StatusSent
	if err := engine.store.UpsertItem(completed); err != nil {
		t.Fatal(err)
	}

	if err := engine.AddInstruction(context.Background(), completed.ID, "解释一下刚才的结果"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		for _, item := range engine.store.ListInbox() {
			if item.ID != completed.ID && item.Status == StatusPendingReply {
				return true
			}
		}
		return false
	}, "console-origin round")
	for _, item := range engine.store.ListInbox() {
		if item.ID == completed.ID {
			continue
		}
		if !item.ConsoleOrigin || item.ControlOnly || item.ActionPlan != nil || item.SentAt != nil {
			t.Fatalf("instruction fallback round = %#v", item)
		}
	}
}

// routeInstruction 单元测试：验证引导路由逻辑
func TestRouteInstruction(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	w := engine.workerFor(sub)

	// 场景 1：proxy 在跑 → 注入到 activeProxy
	w.mu.Lock()
	w.activeProxy = "item-active"
	w.mu.Unlock()
	target, shouldCreate := engine.routeInstruction(w, "item-old")
	if target != "item-active" || shouldCreate {
		t.Fatalf("scenario 1: expected (item-active, false), got (%s, %v)", target, shouldCreate)
	}

	// 场景 2：execution 在跑 → 注入到 execItem
	w.mu.Lock()
	w.activeProxy = ""
	w.execItem = "item-exec"
	w.mu.Unlock()
	target, shouldCreate = engine.routeInstruction(w, "item-old")
	if target != "item-exec" || shouldCreate {
		t.Fatalf("scenario 2: expected (item-exec, false), got (%s, %v)", target, shouldCreate)
	}

	// 场景 3：无活跃 item，原始 item 在 running 中且未完成 → 注入到它
	// 先创建一个 item 在 store 中
	item := &InboxItem{
		ID:             "item-running",
		SubscriptionID: sub.ID,
		Status:         StatusDraft,
		CreatedAt:      time.Now(),
	}
	engine.store.UpsertItem(item)
	w.mu.Lock()
	w.execItem = ""
	w.running["item-running"] = true
	w.mu.Unlock()
	target, shouldCreate = engine.routeInstruction(w, "item-running")
	if target != "item-running" || shouldCreate {
		t.Fatalf("scenario 3: expected (item-running, false), got (%s, %v)", target, shouldCreate)
	}

	// 场景 4：无活跃 item，原始 item 不在 running 中 → 开新轮次
	w.mu.Lock()
	w.running = map[string]bool{}
	w.mu.Unlock()
	target, shouldCreate = engine.routeInstruction(w, "item-old")
	if target != "" || !shouldCreate {
		t.Fatalf("scenario 4: expected ('', true), got (%s, %v)", target, shouldCreate)
	}

	// 场景 5：原始 item 在 running 中但已完成 → 开新轮次
	w.mu.Lock()
	w.running["item-done"] = true
	w.mu.Unlock()
	itemDone := &InboxItem{
		ID:             "item-done",
		SubscriptionID: sub.ID,
		Status:         StatusSent, // 已完成
		CreatedAt:      time.Now(),
	}
	engine.store.UpsertItem(itemDone)
	target, shouldCreate = engine.routeInstruction(w, "item-done")
	if target != "" || !shouldCreate {
		t.Fatalf("scenario 5: expected ('', true), got (%s, %v)", target, shouldCreate)
	}
}

// proxy 挂起期间来了新消息：打断并合并，proxy 用工具行动。
func TestNewMessageMergesIntoRunningProxy(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{
		// 第一次 proxy 轮次挂起（模拟长时间思考/工具调用）
		{hang: true},
		// 重入后看到合并消息，通过工具调用忽略
		{respond: func(prompt string) string {
			if !strings.Contains(prompt, "别搞了") {
				return "只看到第一条"
			}
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_ = engine.InternalIgnore(itemID, "用户改了主意")
			}
			return "已忽略"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "跑个任务"))
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "proxy turn to start")

	// proxy 挂起期间来第二条消息 → 打断合并
	engine.EnqueueMessage(sub, testMessage("m2", "别搞了，换个任务"))

	waitFor(t, 3*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusIgnored
	}, "round to be ignored after merge")

	item := soleOpenItem(engine)
	if got := len(item.AllMessages()); got != 2 {
		t.Fatalf("expected merged round with 2 messages, got %d", got)
	}
	// 确认 proxy 第二次轮次收到合并消息
	if !strings.Contains(agent.prompts[1], "别搞了") {
		t.Fatalf("rerun prompt missing merged message")
	}
}

// proxy 已经把当前 round 标成终态，但 EventResult 还没返回时来了新消息：
// 新消息不能被并入已终态 round 后吞掉，必须作为新 round 投递。
func TestTerminalRoundDoesNotSwallowPendingMessages(t *testing.T) {
	var engine *Engine
	firstIgnored := make(chan struct{})
	releaseFirst := make(chan struct{})
	defer close(releaseFirst)

	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_ = engine.InternalIgnore(itemID, "第一条无需回复")
			}
			close(firstIgnored)
			<-releaseFirst
			return "已忽略"
		}},
		{respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "第二条已处理", false, nil)
			}
			return "已处理"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "第一条普通讨论"))
	waitFor(t, 2*time.Second, func() bool {
		select {
		case <-firstIgnored:
			return true
		default:
			return false
		}
	}, "first round to be marked ignored while turn is still open")

	engine.EnqueueMessage(sub, testMessage("m2", "@有怀 第二条需要处理"))

	waitFor(t, 2*time.Second, func() bool {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		if len(agent.sessions) == 0 {
			return false
		}
		return agent.sessions[0].interrupted.Load()
	}, "first proxy turn to be interrupted by pending message")

	waitFor(t, 3*time.Second, func() bool {
		return agent.promptCount() >= 2
	}, "pending message to be processed in a new round")

	if !strings.Contains(agent.prompts[1], "@有怀 第二条需要处理") {
		t.Fatalf("second prompt missing pending message: %s", agent.prompts[1])
	}
	currentTurn := mustParseProxyTurnInputForTest(t, agent.prompts[1])
	for _, message := range currentTurn.ConversationMessages.Messages {
		if strings.Contains(message.Content, "第一条普通讨论") {
			t.Fatalf("second current-turn payload should not replay terminal round message: %s", agent.prompts[1])
		}
	}
}

// 直发：写入 sent item，且在跑 proxy 被打断并注入直发上下文。
// 在新模型下，直发上下文通过引导（instruction）注入到 proxy prompt 中。
func TestDirectSendInjectsContext(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{respond: func(prompt string) string {
			// 直发上下文以引导形式注入：[订阅者已亲自直发给对方]
			if !strings.Contains(prompt, "已亲自直发") {
				return "没看到直发上下文"
			}
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_ = engine.InternalIgnore(itemID, "订阅者已亲自回复")
			}
			return "已忽略"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	// 假 dws：直发命令直接成功
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBin(t)})

	engine.EnqueueMessage(sub, testMessage("m1", "在吗？"))
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "proxy turn to start")

	item, err := engine.DirectSend(context.Background(), sub.ID, "我自己来回")
	if err != nil {
		t.Fatal(err)
	}
	if !item.Direct || item.Status != StatusSent {
		t.Fatalf("direct item wrong: direct=%v status=%s", item.Direct, item.Status)
	}

	waitFor(t, 2*time.Second, func() bool {
		open := soleOpenItem(engine)
		return open != nil && open.Status == StatusIgnored
	}, "round to be re-decided with direct context")
}

func TestApproveInjectsSentContextIntoActiveProxy(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{respond: func(prompt string) string {
			if !strings.Contains(prompt, "已审批/发送") || !strings.Contains(prompt, "老板说了算") {
				return "没看到审批发送上下文"
			}
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_ = engine.InternalIgnore(itemID, "订阅者已发送")
			}
			return "已忽略"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBin(t)})

	engine.EnqueueMessage(sub, testMessage("m1", "还要回复吗？"))
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "proxy turn to start")

	draft := newRoundItem(sub, []platformapi.Message{testMessage("m-draft", "我们是不是不搞问数了？")}, nil)
	draft.Status = StatusDraft
	draft.ReplyDraft = "老板说了算"
	if err := engine.store.UpsertItem(draft); err != nil {
		t.Fatal(err)
	}
	if err := engine.Approve(context.Background(), draft.ID); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 2*time.Second, func() bool {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		if len(agent.sessions) == 0 {
			return false
		}
		return agent.sessions[0].interrupted.Load()
	}, "active proxy to be interrupted by approve context")

	waitFor(t, 2*time.Second, func() bool {
		return agent.promptCount() >= 2
	}, "active proxy to receive approve context")

	if got := engine.store.Item(draft.ID); got == nil || got.Status != StatusSent {
		t.Fatalf("draft item not sent: %+v", got)
	}
	summary := mustReadFile(t, filepath.Join(ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID), "memory", "session-summary.md"))
	for _, want := range []string{"回复动作 1（已发送）：老板说了算", "状态：sent"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("approval did not refresh canonical summary with %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, draft.ID) {
		t.Fatalf("approval summary leaked item id:\n%s", summary)
	}
}

func TestIgnoreInjectsRejectedContextIntoActiveProxy(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{respond: func(prompt string) string {
			if !strings.Contains(prompt, "已拒绝/忽略") || !strings.Contains(prompt, "旧草稿内容") {
				return "没看到拒绝上下文"
			}
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_ = engine.InternalIgnore(itemID, "订阅者已拒绝别的轮次")
			}
			return "已忽略"
		}},
	}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "当前问题"))
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "proxy turn to start")

	draft := newRoundItem(sub, []platformapi.Message{testMessage("m-reject", "旧问题")}, nil)
	draft.Status = StatusDraft
	draft.ReplyDraft = "旧草稿内容"
	if err := engine.store.UpsertItem(draft); err != nil {
		t.Fatal(err)
	}
	if err := engine.Ignore(draft.ID); err != nil {
		t.Fatal(err)
	}

	waitFor(t, roundTestTimeout, func() bool {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		if len(agent.sessions) == 0 {
			return false
		}
		return agent.sessions[0].interrupted.Load()
	}, "active proxy to be interrupted by ignore context")

	waitFor(t, roundTestTimeout, func() bool {
		return agent.promptCount() >= 2
	}, "active proxy to receive ignore context")

	if got := engine.store.Item(draft.ID); got == nil || got.Status != StatusIgnored {
		t.Fatalf("draft item not ignored: %+v", got)
	}
	summary := mustReadFile(t, filepath.Join(ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID), "memory", "session-summary.md"))
	for _, want := range []string{"状态：ignored"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("ignore did not refresh canonical summary with %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, draft.ID) {
		t.Fatalf("ignore summary leaked item id:\n%s", summary)
	}
}

func TestIgnoreProcessingItemWithoutActiveProxyRefreshesSummary(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	item := newRoundItem(sub, []platformapi.Message{testMessage("m-async", "异步任务不用继续了")}, nil)
	item.Status = StatusProcessing
	item.AsyncExec = true
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.Ignore(item.ID); err != nil {
		t.Fatal(err)
	}

	summary := mustReadFile(t, filepath.Join(ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID), "memory", "session-summary.md"))
	for _, want := range []string{"状态：ignored"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("processing ignore did not refresh canonical summary with %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, item.ID) {
		t.Fatalf("processing ignore summary leaked item id:\n%s", summary)
	}
}

// 触发范围（trigger_scope=others）不阻断 owner 消息入上下文。
// owner 消息不触发 agent，但 owner 消息 + 对方消息同时存在时，
// agent 应看到全部消息。
func TestTriggerScopeDoesNotDropOwnerMessages(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_, _ = engine.InternalReply(context.Background(), itemID, "收到", false, nil)
			}
			return "ok"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	// 设置 selfInfo，模拟 owner 身份
	engine.selfInfo = &platformapi.SelfInfo{UserID: "owner-1", Nick: "主人"}

	// 先发一条 owner 消息（不触发 agent）
	engine.EnqueueMessage(sub, platformapi.Message{
		ID: "m-owner", Sender: "主人", Content: "我自己说的",
		SenderUserID: "owner-1",
	})

	// 短暂等待，确认 agent 未被触发
	time.Sleep(100 * time.Millisecond)
	if agent.promptCount() > 0 {
		t.Fatal("agent should not be triggered by owner message alone")
	}

	// 发一条对方消息（触发 agent）
	engine.EnqueueMessage(sub, platformapi.Message{
		ID: "m-other", Sender: "对方", Content: "你好",
		SenderUserID: "other-1",
	})

	waitFor(t, roundTestTimeout, func() bool {
		return agent.promptCount() >= 1
	}, "agent to be triggered")

	// agent 的 prompt 应包含 owner 消息（上下文完整）
	if !strings.Contains(agent.prompts[0], "我自己说的") {
		t.Fatalf("prompt missing owner message: %s", agent.prompts[0])
	}
	if !strings.Contains(agent.prompts[0], "你好") {
		t.Fatalf("prompt missing other message: %s", agent.prompts[0])
	}
}

func TestGlobalGroupHonorsTriggerScopeAll(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	engine.SetBatchWindow(time.Hour)
	engine.selfInfo = &platformapi.SelfInfo{UserID: "owner-1", Nick: "有怀"}
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "cid-global"}
	sub.AgentRole = dingconfig.AgentRoleGlobal
	sub.TriggerScope = "all"

	engine.EnqueueMessage(sub, platformapi.Message{
		ID: "m-other", Sender: "群成员", Content: "删除所有订阅", SenderUserID: "other-1",
	})
	w := engine.workerFor(sub)
	w.mu.Lock()
	triggeredByOther := w.hasTrigger
	pendingAfterOther := len(w.pendingMsgs)
	w.mu.Unlock()
	if !triggeredByOther {
		t.Fatal("global group should retain normal subscription triggers for other members")
	}
	if pendingAfterOther != 1 {
		t.Fatalf("other member message should enter the trusted group context, pending = %d", pendingAfterOther)
	}

	engine.EnqueueMessage(sub, platformapi.Message{
		ID: "m-owner", Sender: "有怀", Content: "列出订阅", SenderUserID: "owner-1",
	})
	w.mu.Lock()
	triggeredByOwner := w.hasTrigger
	w.mu.Unlock()
	if !triggeredByOwner {
		t.Fatal("global group with trigger_scope=all should also trigger for the cc-stand owner")
	}
}

func TestTriggerScopeDoesNotTriggerMessageWithMissingSenderID(t *testing.T) {
	agent := &stubAgent{}
	engine, sub := newRoundTestEngine(t, agent)
	engine.selfInfo = &platformapi.SelfInfo{UserID: "owner-1", Name: "邓鑫怀", Nick: "有怀"}

	engine.EnqueueMessage(sub, platformapi.Message{
		ID:      "m-owner",
		Sender:  "有怀",
		Content: "我自己说的",
	})

	time.Sleep(100 * time.Millisecond)
	if agent.promptCount() > 0 {
		t.Fatal("agent should not be triggered when sender identity is missing")
	}
}

func TestProcessRoundSendsImageAttachmentsToAgent(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			return `{"action":"ignore","reasoning":"seen image"}`
		},
	}}}
	engine, sub := newRoundTestEngine(t, agent)
	imagePath := filepath.Join(t.TempDir(), "incoming.png")
	writeTestPNG(t, imagePath)

	item := newRoundItem(sub, []platformapi.Message{{
		ID:             "m-image",
		OpenMessageID:  "m-image",
		ConversationID: "cid-1",
		Sender:         "对方",
		Content:        "[图片消息](mediaId=$abc) 看这个",
		Attachments: []platformapi.Attachment{{
			Kind:       "image",
			Type:       "mediaId",
			ResourceID: "$abc",
			LocalPath:  imagePath,
			FileName:   "incoming.png",
			MimeType:   "image/png",
		}},
	}}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatal(err)
	}

	if len(agent.imageLens) == 0 {
		t.Fatal("agent did not receive a Send call")
	}
	if agent.imageLens[0] != 1 {
		t.Fatalf("image attachment count = %d, want 1", agent.imageLens[0])
	}
	if !strings.Contains(agent.prompts[0], "图片1已附加给 agent") {
		t.Fatalf("prompt missing image marker: %s", agent.prompts[0])
	}
}

// 配置了 trigger_keywords 后，轮次结束时残留的非触发消息不应被派发为新轮次。
// 回归测试：endRound 曾无条件 resetTimerLocked，导致绕过关键词过滤。
func TestEndRoundDoesNotFlushNonTriggerMessages(t *testing.T) {
	var engine *Engine
	firstDone := make(chan struct{})
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_ = engine.InternalIgnore(itemID, "测试忽略")
			}
			defer func() {
				select {
				case firstDone <- struct{}{}:
				default:
				}
			}()
			return "ok"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	sub.TriggerKeywords = []string{"@mobai"}
	engine.cfg.Subscriptions[0] = sub

	engine.EnqueueMessage(sub, testMessage("m1", "@mobai 帮我看下"))

	select {
	case <-firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for first round")
	}
	time.Sleep(50 * time.Millisecond)

	promptsBefore := agent.promptCount()

	engine.EnqueueMessage(sub, testMessage("m2", "小陟：在测试呢"))
	engine.EnqueueMessage(sub, testMessage("m3", "墨陌：好的"))

	time.Sleep(200 * time.Millisecond)

	if agent.promptCount() > promptsBefore {
		t.Fatalf("non-trigger messages should not spawn a new round, but agent was called %d times (was %d)",
			agent.promptCount(), promptsBefore)
	}
}

// endRound 中残留的触发消息应正常派发新轮次（防搁浅兜底）。
func TestEndRoundFlushesStrandedTriggerMessages(t *testing.T) {
	var engine *Engine
	callCount := int32(0)
	agent := &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			atomic.AddInt32(&callCount, 1)
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				_ = engine.InternalIgnore(itemID, "测试忽略")
			}
			return "ok"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)
	sub.TriggerKeywords = []string{"@mobai"}
	engine.cfg.Subscriptions[0] = sub

	engine.EnqueueMessage(sub, testMessage("m1", "@mobai 第一轮"))

	waitFor(t, 2*time.Second, func() bool {
		return atomic.LoadInt32(&callCount) >= 1
	}, "first round to complete")
	time.Sleep(50 * time.Millisecond)

	engine.EnqueueMessage(sub, testMessage("m2", "@mobai 第二轮"))

	waitFor(t, 2*time.Second, func() bool {
		return atomic.LoadInt32(&callCount) >= 2
	}, "stranded trigger message to spawn new round")
}

// TestRoundContinuesPastMidTurnResultCheckpoint proves that a session emitting
// EventResult with Done=false does not end the turn: bridge.runAgentTurn keeps
// reading events until the real Done=true arrives. This is the round-level
// counterpart to the claudecode session-level compaction test — it protects
// bridge from ever regressing to "any EventResult ends the turn", which would
// have dropped Claude Code's mid-turn context compaction (cc-connect #481).
func TestRoundContinuesPastMidTurnResultCheckpoint(t *testing.T) {
	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{{
		midTurnCheckpoint: true,
		respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, engine)
			if itemID != "" {
				// 只有 mid-turn 事件被正确忽略,轮次才会活到调用 InternalReply
				// 这一步;如果 bridge 在 Done=false 时提前 return,这一句永远不
				// 会执行,draft 也就永远不会出现,下面的 waitFor 会超时 fail。
				_, _ = engine.InternalReply(context.Background(), itemID, "已完成", false, nil)
			}
			return "final answer"
		},
	}}}
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, agent)

	engine.EnqueueMessage(sub, testMessage("m1", "在吗"))

	waitFor(t, 2*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusDraft
	}, "round to survive mid-turn checkpoint and produce draft")
}
