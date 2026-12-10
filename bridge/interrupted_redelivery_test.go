package bridge

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 本文件是 specs/epic-fixed-hermes-proxy.md 任务 T2（中断分支不推进投递游标）的
// L1 回归。场景形状与门禁场景 chatter_while_proxy_running 同形：轮次进行中新消息
// 到达，agent 不支持 steer（无 agentruntime.TurnSteerCapturer）→ bridge 走「中断+重投」。
//
// hermesShapeStubAgent/hemesShapeStubSession 复刻 hermes `-z` one-shot 的关键
// 形状：声明 agentruntime.StatelessTurnSession，且**既不实现** agentruntime.TurnSteerCapturer
// **也不实现** agentruntime.TurnInterruptCapturer（用字段组合而非内嵌 *stubSession，
// 使 capturer 方法不在方法集里）。中断时走协议兜底：关 session + 置
// sessionTainted，与真实 hermes 路径一致。

type hermesShapeStubAgent struct {
	*stubAgent
}

func (a *hermesShapeStubAgent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	sess, err := a.stubAgent.StartSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	inner, ok := sess.(*stubSession)
	if !ok {
		return sess, nil
	}
	return &hermesShapeStubSession{inner: inner}, nil
}

type hermesShapeStubSession struct {
	inner *stubSession
}

func (s *hermesShapeStubSession) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	return s.inner.Send(prompt, images, files)
}

func (s *hermesShapeStubSession) RespondPermission(requestID string, result agentruntime.PermissionResult) error {
	return s.inner.RespondPermission(requestID, result)
}

func (s *hermesShapeStubSession) Events() <-chan agentruntime.Event { return s.inner.Events() }
func (s *hermesShapeStubSession) CurrentSessionID() string          { return s.inner.CurrentSessionID() }
func (s *hermesShapeStubSession) Alive() bool                       { return s.inner.Alive() }
func (s *hermesShapeStubSession) Close() error                      { return s.inner.Close() }

// StatelessTurns 是 hermes 的声明形状：每轮都是全新模型上下文。
func (s *hermesShapeStubSession) StatelessTurns() bool { return true }

// enqueueInterruptScenario 驱动「轮内新消息 → 中断 + 重投」：m-a 启动轮次并挂起，
// m-b 在轮次进行中到达。返回被领养进同一 Round 的 item。
func enqueueInterruptScenario(t *testing.T, engine *Engine, sub dingconfig.SubscriptionConfig, agent *stubAgent) *InboxItem {
	t.Helper()
	engine.EnqueueMessage(sub, platformapi.Message{
		ID: "m-a", OpenMessageID: "m-a", ConversationID: sub.Source.Target,
		Sender: "A", SenderOpenID: "open-a", Content: "请回复：库存还有 3 件",
		CreateTimeUnixMilli: 1,
	})
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 1 }, "initial proxy turn")

	engine.EnqueueMessage(sub, platformapi.Message{
		ID: "m-b", OpenMessageID: "m-b", ConversationID: sub.Source.Target,
		Sender: "B", SenderOpenID: "open-b", Content: "收到",
		CreateTimeUnixMilli: 2,
	})

	var item *InboxItem
	waitFor(t, 2*time.Second, func() bool {
		item = soleOpenItem(engine)
		return item != nil && len(item.AllMessages()) == 2 && item.CurrentRevision() == 2
	}, "mid-turn message adopted into the active round")
	return item
}

// newFlagsByContent 收集 turn input 里每条会话消息的 new 标记。
func newFlagsByContent(t *testing.T, prompt string) map[string]bool {
	t.Helper()
	input := mustParseProxyTurnInputForTest(t, prompt)
	flags := map[string]bool{}
	for _, message := range input.ConversationMessages.Messages {
		flags[message.Content] = message.New
	}
	return flags
}

// waitForReplacementTurnCompletion 等替代轮完成：投递游标追上全部消息且 item
// 离开 processing（NO_REPLY 文本会落在 pending_reply，不是终态，所以不以终态作判据）。
func waitForReplacementTurnCompletion(t *testing.T, engine *Engine, agent *stubAgent) {
	t.Helper()
	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 2 }, "replacement turn after interrupt")
	waitFor(t, 2*time.Second, func() bool {
		current := soleOpenItem(engine)
		return current != nil && current.DeliveredMsgCount >= 2 && current.Status != StatusProcessing
	}, "replacement turn completed and cursors caught up")
}

// TestInterruptedStatelessRedeliversKilledTurnInputAsNew 是 T2 主修复的正向回归：
// 无状态（且被 taint）的 session 被中断后，被杀轮未答的输入必须以 new:true 在替代
// 轮重投——替代轮恢复到与全新轮同形的信息量。修复前 m-a 被
// markDeliveredInputThrough 标成已投递，替代轮只看到 new:true 的 m-b，期望的
// reply 需要模型违抗「不要重新处理历史消息」指令，这正是门禁场景 2/3 翻转的根因。
func TestInterruptedStatelessRedeliversKilledTurnInputAsNew(t *testing.T) {
	agent := &hermesShapeStubAgent{stubAgent: &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{respond: func(string) string { return "NO_REPLY" }},
	}}}
	engine, sub := newRoundTestEngine(t, agent)

	item := enqueueInterruptScenario(t, engine, sub, agent.stubAgent)
	_ = item

	waitForReplacementTurnCompletion(t, engine, agent.stubAgent)

	agent.mu.Lock()
	prompts := append([]string(nil), agent.prompts...)
	agent.mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("prompts = %d, want the interrupted turn plus one replacement", len(prompts))
	}

	// 被杀轮的 m-a 必须以全新输入（new:true）重投，而不是已处理历史。
	flags := newFlagsByContent(t, prompts[1])
	if got := flags["请回复：库存还有 3 件"]; !got {
		t.Fatalf("replacement turn redelivered m-a with new=%t, want true (killed turn's unanswered input must re-enter as fresh input); flags=%#v",
			got, flags)
	}
	if got := flags["收到"]; !got {
		t.Fatalf("replacement turn lost m-b: flags=%#v", flags)
	}
}

// TestInterruptedStatefulKeepsDeliveredCursor 是控制组：有状态且未被 taint 的
// session（stubSession 实现 CaptureTurnInterrupt，中断可捕获、上下文仍在）被中断
// 时**不得**回退投递游标——被杀轮已投递的输入留在转录里，重投会重复上下文。
// 这保护 T2 之前的既有语义不被扩大化：中断时游标照常推进到已投递边界（注：
// activeMsgEnd 是轮起点的快照，轮中被领养的消息不在其中，所以只推进到 m-a
// 之后），替代轮只重投从未投递过的 m-b，m-a 保持「已处理历史」标记。
func TestInterruptedStatefulKeepsDeliveredCursor(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{respond: func(string) string { return "NO_REPLY" }},
	}}
	engine, sub := newRoundTestEngine(t, agent)

	var mu sync.Mutex
	reentryDelivered := -1
	engine.beforeProxyAgentTurnForTest = func(_, itemID, prompt string) {
		item := engine.store.ItemSnapshot(itemID)
		if item == nil {
			return
		}
		mu.Lock()
		reentryDelivered = item.DeliveredMsgCount
		mu.Unlock()
	}

	item := enqueueInterruptScenario(t, engine, sub, agent)

	waitFor(t, 2*time.Second, func() bool { return agent.promptCount() == 2 }, "replacement turn after interrupt")
	waitFor(t, 2*time.Second, func() bool {
		current := engine.store.ItemSnapshot(item.ID)
		return current != nil && current.DeliveredMsgCount == 2 && current.Status != StatusProcessing
	}, "replacement turn completed and cursors caught up")

	// 关键差异断言：重入时游标已推进过 m-a（被杀轮已投递的部分不回退）。
	mu.Lock()
	delivered := reentryDelivered
	mu.Unlock()
	if delivered != 1 {
		t.Fatalf("stateful re-entry started with DeliveredMsgCount=%d, want 1 (cursor must still advance past the killed turn's delivered input)", delivered)
	}

	agent.mu.Lock()
	prompts := append([]string(nil), agent.prompts...)
	agent.mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("prompts = %d, want interrupted + replacement", len(prompts))
	}
	// m-a 保持 new:false（已在转录里），m-b 以 new:true 重投（从未投递）。
	input := mustParseProxyTurnInputForTest(t, prompts[1])
	for _, message := range input.ConversationMessages.Messages {
		switch message.Content {
		case "请回复：库存还有 3 件":
			if message.New {
				t.Fatalf("stateful replacement turn redelivered m-a as new:true; the delivered input must stay marked processed: %#v", message)
			}
		case "收到":
			if !message.New {
				t.Fatalf("stateful replacement turn lost m-b's new flag: %#v", message)
			}
		}
	}
}

// TestInterruptedCursorMatchesMissionEvidenceWindow 钉死 T2 的硬约束：
// DeliveredMsgCount 同时是 prompt 增量与 Mission 证据闸门
// （missionCurrentTurnEvidenceMessages）的唯一游标。重入轮提交给模型的 new:true
// 消息集合必须与同一时刻的证据窗口集合完全一致——否则模型引用重投消息作证据会
// 被 invalid_report 拒收，形成「模型没错但 bridge 拒收」的隐性故障。

func TestInterruptedBootstrapExcludesRedeliveredMessages(t *testing.T) {
	agent := &hermesShapeStubAgent{stubAgent: &stubAgent{behaviors: []stubBehavior{
		{hang: true},
		{respond: func(string) string { return "NO_REPLY" }},
	}}}
	engine, sub := newRoundTestEngine(t, agent)

	repoMessages := []platformapi.Message{
		{ID: "m-a", OpenMessageID: "m-a", ConversationID: sub.Source.Target,
			Sender: "A", SenderOpenID: "open-a", Content: "请回复：库存还有 3 件", CreateTimeUnixMilli: 1},
		{ID: "m-b", OpenMessageID: "m-b", ConversationID: sub.Source.Target,
			Sender: "B", SenderOpenID: "open-b", Content: "收到", CreateTimeUnixMilli: 2},
	}
	engine.store.AppendMessages(sub.ID, repoMessages)

	enqueueInterruptScenario(t, engine, sub, agent.stubAgent)
	waitForReplacementTurnCompletion(t, engine, agent.stubAgent)

	agent.mu.Lock()
	prompts := append([]string(nil), agent.prompts...)
	agent.mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("prompts = %d, want the interrupted turn plus one replacement", len(prompts))
	}

	input := mustParseProxyTurnInputForTest(t, prompts[1])
	for _, msg := range input.SessionBootstrap.RecentMessages.Messages {
		if msg.MessageID == "m-a" || msg.MessageID == "m-b" || strings.Contains(msg.Content, "库存还有 3 件") || msg.Content == "收到" {
			t.Fatalf("re-entry bootstrap re-injected a redelivered round message: %#v", msg)
		}
	}
	// 反向守卫：重投本身仍然发生（本测试没有把 T2 主修复测没）。
	flags := newFlagsByContent(t, prompts[1])
	if !flags["请回复：库存还有 3 件"] {
		t.Fatalf("replacement turn did not redeliver m-a as new input: %#v", flags)
	}
}
