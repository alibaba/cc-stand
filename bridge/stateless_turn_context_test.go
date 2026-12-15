package bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/agent/runtime"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// statelessStubAgent hands out sessions that declare
// agentruntime.StatelessTurnSession — the shape of hermes' one-shot CLI, where every
// turn is an independent model context.
type statelessStubAgent struct {
	*stubAgent
}

func (a *statelessStubAgent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	sess, err := a.stubAgent.StartSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	inner, ok := sess.(*stubSession)
	if !ok {
		return sess, nil
	}
	return &statelessStubSession{stubSession: inner}, nil
}

type statelessStubSession struct {
	*stubSession
}

func (s *statelessStubSession) StatelessTurns() bool { return true }

// TestStatelessProxySessionRebuildsContextEveryTurn is the regression for
// hermes' cross-turn continuity gap: the adapter's one-shot entry keeps no
// transcript, so a second turn that only carries "this round's new task" has
// lost every earlier fact. The recovery must come from bridge deterministically
// — NOT from the model choosing to call `cc-stand history`, and NOT from a
// memory file the model happened to write. This test writes no memory file at
// all and still requires the earlier message in turn 2's prompt.
func TestStatelessProxySessionRebuildsContextEveryTurn(t *testing.T) {
	agent := &statelessStubAgent{stubAgent: &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { return "记住了" }},
		{respond: func(string) string { return "校验码是 NONCE-7F3A21" }},
	}}}
	engine, sub := newRoundTestEngine(t, agent)
	seedTurnOutputItem(t, engine, "item-stateless-1")
	seedTurnOutputItem(t, engine, "item-stateless-2")

	proxyDir := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		{ID: "m-1", Sender: "测试者", Content: "请记住校验码 NONCE-7F3A21", CreateTimeUnixMilli: 1},
	})

	if _, err := engine.runAgentTurn(context.Background(), sub, "item-stateless-1", "proxy",
		buildDirectiveOnlyProxyTurnInput(sub, "test_task", "确认已记下"), nil); err != nil {
		t.Fatalf("turn 1: %v", err)
	}

	// No memory file is written between the turns on purpose: memory is the
	// channel measured to be the only one that carried the fact before this
	// change, and it depends on the model behaving.
	assertNoProxyMemoryFile(t, proxyDir)

	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		{ID: "m-2", Sender: "测试者", Content: "刚才的校验码是什么？", CreateTimeUnixMilli: 2},
	})
	if _, err := engine.runAgentTurn(context.Background(), sub, "item-stateless-2", "proxy",
		buildDirectiveOnlyProxyTurnInput(sub, "test_task", "回答校验码"), nil); err != nil {
		t.Fatalf("turn 2: %v", err)
	}

	agent.mu.Lock()
	prompts := append([]string(nil), agent.prompts...)
	sessionIDs := append([]string(nil), agent.startSessionIDs...)
	agent.mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("prompts = %d, want two turns", len(prompts))
	}
	// The session itself must still be reused: this changes what bridge sends,
	// not how sessions are tracked. A second StartSession would mean the fix
	// degenerated into "restart the session every turn".
	if len(sessionIDs) != 1 || sessionIDs[0] != "" {
		t.Fatalf("StartSession ids = %#v, want exactly one fresh start reused across both turns", sessionIDs)
	}

	second := mustParseProxyTurnInputForTest(t, prompts[1])
	if len(second.SessionBootstrap.RecentMessages.Messages) == 0 {
		t.Fatalf("stateless turn 2 got no session bootstrap: %#v", second.SessionBootstrap)
	}
	if !strings.Contains(prompts[1], "NONCE-7F3A21") {
		t.Fatalf("stateless turn 2 prompt lost the earlier fact:\n%s", prompts[1])
	}
	if proxyTurnDirectiveText(second, "test_task") != "回答校验码" {
		t.Fatalf("stateless turn 2 lost its own task: %#v", second.TurnDirectives)
	}
}

// TestStatefulProxySessionStillSkipsRepeatedBootstrap is the control: the
// stateless path must not become the default. A normal agent remembers its own
// transcript, so repeating bootstrap every turn would burn prompt budget and
// re-show history it has already seen.
func TestStatefulProxySessionStillSkipsRepeatedBootstrap(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{
		{respond: func(string) string { return "第一轮" }},
		{respond: func(string) string { return "第二轮" }},
	}}
	engine, sub := newRoundTestEngine(t, agent)
	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		{ID: "m-1", Sender: "测试者", Content: "请记住校验码 NONCE-STATEFUL", CreateTimeUnixMilli: 1},
	})

	for index, itemID := range []string{"item-stateful-1", "item-stateful-2"} {
		seedTurnOutputItem(t, engine, itemID)
		if _, err := engine.runAgentTurn(context.Background(), sub, itemID, "proxy",
			buildDirectiveOnlyProxyTurnInput(sub, "test_task", "第 "+string(rune('1'+index))+" 轮"), nil); err != nil {
			t.Fatalf("turn %d: %v", index+1, err)
		}
	}

	agent.mu.Lock()
	prompts := append([]string(nil), agent.prompts...)
	agent.mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("prompts = %d, want two turns", len(prompts))
	}
	second := mustParseProxyTurnInputForTest(t, prompts[1])
	if len(second.SessionBootstrap.RecentMessages.Messages) != 0 ||
		second.SessionBootstrap.RecoveryContext != "" || second.SessionBootstrap.MemorySnapshot != "" {
		t.Fatalf("stateful turn 2 repeated the cold-start bootstrap: %#v", second.SessionBootstrap)
	}
}

func assertNoProxyMemoryFile(t *testing.T, proxyDir string) {
	t.Helper()
	for _, name := range []string{"memory.md", filepath.Join("memory", "session-summary.md")} {
		if data, err := os.ReadFile(filepath.Join(proxyDir, name)); err == nil && strings.Contains(string(data), "NONCE-") {
			t.Fatalf("%s already carries the fact; the probe cannot prove bridge-side recovery", name)
		}
	}
}
