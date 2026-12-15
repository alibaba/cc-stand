package bridge

// issue #690686 回归测试：proxy session 轮转兜底后，store 里残留的幽灵
// session id（对应 jsonl 从未落盘）曾让订阅陷入 "--resume → No conversation
// found → 判失败 → 下次触发再 resume 新幽灵 id" 的死循环。这组测试覆盖两层
// 防线：resume 前的 agentruntime.SessionIDValidator 校验，以及命中 missing-resume
// 错误后清空 session id 并当场用 fresh session 重跑本轮（有界，只重试一次）。
//
// 全部用 stub agent，不依赖真实 $HOME 下的 ~/.claude/projects，也不依赖 dws。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
)

// ghostResumeStubAgent 在 stubAgent 之上叠加可控的 session 校验与
// StartSession 失败注入。
type ghostResumeStubAgent struct {
	*stubAgent
	validateFunc func(sessionID string) bool
	startErrFor  func(sessionID string) error
	startCalls   atomic.Int32
	validated    []string
}

func (a *ghostResumeStubAgent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	a.startCalls.Add(1)
	if a.startErrFor != nil {
		if err := a.startErrFor(sessionID); err != nil {
			return nil, err
		}
	}
	return a.stubAgent.StartSession(ctx, sessionID)
}

func (a *ghostResumeStubAgent) ValidateSessionID(_ context.Context, sessionID string) bool {
	a.validated = append(a.validated, sessionID)
	if a.validateFunc != nil {
		return a.validateFunc(sessionID)
	}
	return true
}

var _ agentruntime.SessionIDValidator = (*ghostResumeStubAgent)(nil)

const ghostResumeErrMsg = "claudecode process failed: exit status 1: No conversation found with session ID: ghost-session"

func TestGhostSessionIDRejectedBeforeResume(t *testing.T) {
	agent := &ghostResumeStubAgent{
		stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}},
		validateFunc: func(sessionID string) bool {
			return sessionID != "ghost-session"
		},
	}
	engine, sub := newRoundTestEngine(t, agent)
	rt, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	sKey := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(sKey, "ghost-session", rt.promptHash, rt.agentType, rt.configHash); err != nil {
		t.Fatal(err)
	}

	seedTurnOutputItem(t, engine, "item-ghost-validate")
	got, err := engine.runAgentTurn(context.Background(), sub, "item-ghost-validate", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil)
	if err != nil {
		t.Fatalf("turn should recover with fresh session, got error: %v", err)
	}
	if got != "完成" {
		t.Fatalf("result = %q, want agent output", got)
	}
	if ids := agent.startedSessionIDs(); len(ids) != 1 || ids[0] != "" {
		t.Fatalf("StartSession ids = %#v, want single fresh start (no ghost resume)", ids)
	}
	if len(agent.validated) != 1 || agent.validated[0] != "ghost-session" {
		t.Fatalf("validated ids = %#v, want ghost-session checked once", agent.validated)
	}
	if stored := engine.store.Session(sKey); stored != "stub-session" {
		t.Fatalf("stored session = %q, want fresh session persisted", stored)
	}
}

func TestMissingResumeStartSessionRetriesFreshInRound(t *testing.T) {
	agent := &ghostResumeStubAgent{
		stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}},
		startErrFor: func(sessionID string) error {
			if sessionID == "ghost-session" {
				return errors.New(ghostResumeErrMsg)
			}
			return nil
		},
	}
	engine, sub := newRoundTestEngine(t, agent)
	rt, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	sKey := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(sKey, "ghost-session", rt.promptHash, rt.agentType, rt.configHash); err != nil {
		t.Fatal(err)
	}

	seedTurnOutputItem(t, engine, "item-ghost-start")
	got, err := engine.runAgentTurn(context.Background(), sub, "item-ghost-start", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil)
	if err != nil {
		t.Fatalf("turn should retry fresh within the same round, got error: %v", err)
	}
	if got != "完成" {
		t.Fatalf("result = %q, want agent output", got)
	}
	// 失败的 StartSession 在 stub 记录 id 前就返回，所以只留下成功重试的
	// fresh 记录；用 startCalls 核对幽灵 resume 确实发生过。
	if ids := agent.startedSessionIDs(); len(ids) != 1 || ids[0] != "" {
		t.Fatalf("StartSession ids = %#v, want single fresh retry", ids)
	}
	if calls := agent.startCalls.Load(); calls != 2 {
		t.Fatalf("StartSession called %d times, want failed ghost resume + fresh retry", calls)
	}
	if stored := engine.store.Session(sKey); stored != "stub-session" {
		t.Fatalf("stored session = %q, want fresh session persisted", stored)
	}
}

func TestMissingResumeMidTurnEventRetriesFreshInRound(t *testing.T) {
	// 真实 claudecode 的失败形态：StartSession 成功拉起进程，进程随即以
	// "No conversation found" 退出，错误经 EventError 进入事件循环。
	agent := &ghostResumeStubAgent{
		stubAgent: &stubAgent{behaviors: []stubBehavior{
			{terminalError: errors.New(ghostResumeErrMsg)},
			{respond: func(string) string { return "完成" }},
		}},
	}
	engine, sub := newRoundTestEngine(t, agent)
	rt, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	sKey := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(sKey, "ghost-session", rt.promptHash, rt.agentType, rt.configHash); err != nil {
		t.Fatal(err)
	}

	seedTurnOutputItem(t, engine, "item-ghost-event")
	got, err := engine.runAgentTurn(context.Background(), sub, "item-ghost-event", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil)
	if err != nil {
		t.Fatalf("turn should retry fresh within the same round, got error: %v", err)
	}
	if got != "完成" {
		t.Fatalf("result = %q, want agent output", got)
	}
	if ids := agent.startedSessionIDs(); len(ids) != 2 || ids[0] != "ghost-session" || ids[1] != "" {
		t.Fatalf("StartSession ids = %#v, want ghost resume then fresh retry", ids)
	}
	if stored := engine.store.Session(sKey); stored != "stub-session" {
		t.Fatalf("stored session = %q, want fresh session persisted", stored)
	}
}

func TestMissingResumeRetryIsBounded(t *testing.T) {
	// fresh 重试仍报 missing-resume（异常环境）时不得继续循环：
	// 一次原始尝试 + 一次重试后把错误抛给上层。
	agent := &ghostResumeStubAgent{
		stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}},
		startErrFor: func(string) error {
			return fmt.Errorf("%w", errors.New(ghostResumeErrMsg))
		},
	}
	engine, sub := newRoundTestEngine(t, agent)
	rt, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	sKey := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(sKey, "ghost-session", rt.promptHash, rt.agentType, rt.configHash); err != nil {
		t.Fatal(err)
	}

	if _, err := engine.runAgentTurn(context.Background(), sub, "item-ghost-bounded", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil); err == nil {
		t.Fatal("turn should fail after the bounded retry")
	}
	if calls := agent.startCalls.Load(); calls != 2 {
		t.Fatalf("StartSession called %d times, want exactly 2 (one retry)", calls)
	}
	if stored := engine.store.Session(sKey); stored != "" {
		t.Fatalf("stored session = %q, want ghost id cleared", stored)
	}
}

func TestUnrestoredResumePromptRetriesFreshInRound(t *testing.T) {
	agent := &ghostResumeStubAgent{
		stubAgent: &stubAgent{behaviors: []stubBehavior{
			{terminalError: errors.New("acp: prompt: resumed session was not restored (stop_reason=refusal): stored session could not be resumed")},
			{respond: func(string) string { return "完成" }},
		}},
	}
	engine, sub := newRoundTestEngine(t, agent)
	rt, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	sKey := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(sKey, "stale-session", rt.promptHash, rt.agentType, rt.configHash); err != nil {
		t.Fatal(err)
	}

	seedTurnOutputItem(t, engine, "item-unrestored-prompt")
	got, err := engine.runAgentTurn(context.Background(), sub, "item-unrestored-prompt", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil)
	if err != nil {
		t.Fatalf("turn should retry fresh within the same round, got error: %v", err)
	}
	if got != "完成" {
		t.Fatalf("result = %q, want agent output", got)
	}
	if ids := agent.startedSessionIDs(); len(ids) != 2 || ids[0] != "stale-session" || ids[1] != "" {
		t.Fatalf("StartSession ids = %#v, want stale resume then fresh retry", ids)
	}
	if stored := engine.store.Session(sKey); stored != "stub-session" {
		t.Fatalf("stored session = %q, want fresh session persisted", stored)
	}
}

func TestUnrestoredResumeSetupRetriesFreshInRound(t *testing.T) {
	agent := &ghostResumeStubAgent{
		stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}},
		startErrFor: func(sessionID string) error {
			if sessionID == "stale-session" {
				return errors.New("acp: set model: session/set_model: agent request failed (ACP code -32603); check agent configuration and diagnostics: stored session could not be resumed")
			}
			return nil
		},
	}
	engine, sub := newRoundTestEngine(t, agent)
	rt, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	sKey := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(sKey, "stale-session", rt.promptHash, rt.agentType, rt.configHash); err != nil {
		t.Fatal(err)
	}

	seedTurnOutputItem(t, engine, "item-unrestored-setup")
	got, err := engine.runAgentTurn(context.Background(), sub, "item-unrestored-setup", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil)
	if err != nil {
		t.Fatalf("turn should retry fresh within the same round, got error: %v", err)
	}
	if got != "完成" {
		t.Fatalf("result = %q, want agent output", got)
	}
	if calls := agent.startCalls.Load(); calls != 2 {
		t.Fatalf("StartSession called %d times, want failed resume setup + fresh retry", calls)
	}
	if stored := engine.store.Session(sKey); stored != "stub-session" {
		t.Fatalf("stored session = %q, want fresh session persisted", stored)
	}
}

type lazySetupStubAgent struct {
	*stubAgent
	sendErrorFor func(string) error
	progress     bool
}

func (a *lazySetupStubAgent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	session, err := a.stubAgent.StartSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	lazy := &lazySetupStubSession{AgentSession: session, sendError: func() error { return a.sendErrorFor(sessionID) }}
	if a.progress {
		return &lazySetupProgressSession{lazy}, nil
	}
	return lazy, nil
}

type lazySetupStubSession struct {
	agentruntime.AgentSession
	sendError func() error
}

func (s *lazySetupStubSession) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	if err := s.sendError(); err != nil {
		return err
	}
	return s.AgentSession.Send(prompt, images, files)
}

type lazySetupProgressSession struct{ *lazySetupStubSession }

func (s *lazySetupProgressSession) SendWithProgress(_ context.Context, prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment, _ func(agentruntime.SessionStartupProgress)) error {
	return s.Send(prompt, images, files)
}

func TestLazyUnrestoredResumeSetupRetriesFreshInRound(t *testing.T) {
	resumeErr := fmt.Errorf("acp: set model: %w", acpsession.ErrSessionNotRestored)
	ordinaryErr := errors.New("agent configuration rejected")
	cases := []struct {
		name          string
		role          string
		progress      bool
		freshFails    bool
		recoverySpent bool
		interrupted   bool
		ordinary      bool
		wantErr       error
		wantIDs       []string
		wantStored    string
	}{
		{name: "proxy Send", role: "proxy", wantIDs: []string{"stale-session", ""}, wantStored: "stub-session"},
		{name: "proxy SendWithProgress", role: "proxy", progress: true, wantIDs: []string{"stale-session", ""}, wantStored: "stub-session"},
		{name: "execution Send", role: "execution", wantIDs: []string{"stale-session", ""}, wantStored: "stub-session"},
		{name: "execution SendWithProgress", role: "execution", progress: true, wantIDs: []string{"stale-session", ""}, wantStored: "stub-session"},
		{name: "fresh failure is bounded", role: "proxy", progress: true, freshFails: true, wantErr: acpsession.ErrSessionNotRestored, wantIDs: []string{"stale-session", ""}, wantStored: ""},
		{name: "spent recovery preserves identity", role: "proxy", progress: true, recoverySpent: true, wantErr: acpsession.ErrSessionNotRestored, wantIDs: []string{"stale-session"}, wantStored: "stale-session"},
		{name: "user interruption preserves identity", role: "proxy", progress: true, interrupted: true, wantErr: errTurnInterrupted, wantIDs: []string{"stale-session"}, wantStored: "stale-session"},
		{name: "ordinary failure preserves identity", role: "proxy", progress: true, ordinary: true, wantErr: ordinaryErr, wantIDs: []string{"stale-session"}, wantStored: "stale-session"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent := &lazySetupStubAgent{
				stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}},
				progress:  tc.progress,
			}
			engine, sub := newRoundTestEngine(t, agent)
			const itemID = "item-lazy-unrestored"
			agent.sendErrorFor = func(sessionID string) error {
				if tc.interrupted {
					if _, err := engine.store.MutateItem(itemID, func(i *InboxItem) { i.UserInterrupted = true }); err != nil {
						t.Fatal(err)
					}
				}
				if tc.ordinary {
					return ordinaryErr
				}
				if sessionID != "" || tc.freshFails {
					return resumeErr
				}
				return nil
			}
			rt, _, err := engine.runtimeFor(sub, tc.role)
			if err != nil {
				t.Fatal(err)
			}
			sKey := engine.runtimeKey(sub, tc.role)
			if err := engine.store.SetSessionWithRuntimeMetadata(sKey, "stale-session", rt.promptHash, rt.agentType, rt.configHash); err != nil {
				t.Fatal(err)
			}
			seedTurnOutputItem(t, engine, itemID)
			if tc.recoverySpent {
				if _, err := engine.store.MutateItem(itemID, func(i *InboxItem) { i.ACPPromptRecoveryCount = 1 }); err != nil {
					t.Fatal(err)
				}
			}
			got, err := engine.runAgentTurn(context.Background(), sub, itemID, tc.role, buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil)
			if tc.wantErr == nil {
				if err != nil || got != "完成" {
					t.Errorf("turn = %q, %v, want fresh session output", got, err)
				}
			} else if !errors.Is(err, tc.wantErr) {
				t.Errorf("turn error = %v, want %v", err, tc.wantErr)
			}
			ids := agent.startedSessionIDs()
			if !slices.Equal(ids, tc.wantIDs) {
				t.Errorf("StartSession ids = %#v, want %#v", ids, tc.wantIDs)
			}
			if stored := engine.store.Session(sKey); stored != tc.wantStored {
				t.Errorf("stored session = %q, want %q", stored, tc.wantStored)
			}
			agent.mu.Lock()
			sessions := append([]*stubSession(nil), agent.sessions...)
			agent.mu.Unlock()
			for index, session := range sessions {
				if (tc.wantErr != nil || index == 0) && session.Alive() {
					t.Errorf("failed session %d is still alive", index)
				}
			}
		})
	}
}

func TestValidSessionIDStillResumes(t *testing.T) {
	// 校验通过的正常 session 保持 resume 语义，不被 ghost 守卫误伤。
	agent := &ghostResumeStubAgent{
		stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "完成" }}}},
	}
	engine, sub := newRoundTestEngine(t, agent)
	rt, _, err := engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	sKey := engine.runtimeKey(sub, "proxy")
	if err := engine.store.SetSessionWithRuntimeMetadata(sKey, "existing-session", rt.promptHash, rt.agentType, rt.configHash); err != nil {
		t.Fatal(err)
	}

	seedTurnOutputItem(t, engine, "item-valid-resume")
	if _, err := engine.runAgentTurn(context.Background(), sub, "item-valid-resume", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "处理本轮"), nil); err != nil {
		t.Fatal(err)
	}
	if ids := agent.startedSessionIDs(); len(ids) != 1 || ids[0] != "existing-session" {
		t.Fatalf("StartSession ids = %#v, want resume of validated session", ids)
	}
}
