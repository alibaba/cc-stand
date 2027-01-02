package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"gopkg.in/yaml.v3"
)

type capturedAgentOptions struct {
	mu   sync.Mutex
	opts []map[string]any
}

func (c *capturedAgentOptions) last() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.opts) == 0 {
		return nil
	}
	return c.opts[len(c.opts)-1]
}

func replyingStubAgent(engine **Engine, text string) *stubAgent {
	return &stubAgent{behaviors: []stubBehavior{{
		respond: func(prompt string) string {
			if itemID := extractTestItemID(prompt, *engine); itemID != "" {
				_, _ = (*engine).InternalReply(context.Background(), itemID, text, false, nil)
			}
			return "已处理"
		},
	}}}
}

// replyingStubAgentOn 和 replyingStubAgent 一样提交一条回复，但按 Proxy 会话的绑定值（处理键）找到
// 自己那条通道上的轮次：同一个对话上几条通道同时在跑时，没有「唯一活动的轮次」可猜。
func replyingStubAgentOn(engine **Engine, binding, text string) *stubAgent {
	return &stubAgent{behaviors: []stubBehavior{{
		respond: func(string) string {
			if turn, err := (*engine).ResolveProxyTurnContext(binding); err == nil {
				_, _ = (*engine).InternalReply(context.Background(), turn.ItemID, text, false, nil)
			}
			return "已处理"
		},
	}}}
}

// 接管 CC：对话的轮次由 Stand 跑——Stand 的 Agent、工作子目录、交办说明和 AGENTS.md；
// 处理完在工作子目录留记录；接管 CC 从库里拿掉后，引擎不再叠加它的覆盖。
func TestTakeoverCCRunsRoundInStand(t *testing.T) {
	var engine *Engine
	legacy := replyingStubAgent(&engine, "旧体系")
	standAgent := replyingStubAgent(&engine, "Stand 处理")
	legacyType := fmt.Sprintf("stub-legacy-%d", time.Now().UnixNano())
	standType := fmt.Sprintf("stub-stand-%d", time.Now().UnixNano())
	registerTestAgent(t, legacyType, func(map[string]any) (agentruntime.Agent, error) { return legacy, nil })
	captured := &capturedAgentOptions{}
	registerTestAgent(t, standType, func(opts map[string]any) (agentruntime.Agent, error) {
		captured.mu.Lock()
		captured.opts = append(captured.opts, opts)
		captured.mu.Unlock()
		return standAgent, nil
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
			"subscription_proxy": {Type: legacyType},
			"execution":          {Type: legacyType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID: "sub_test", Name: "测试订阅", Platform: "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			Mode:       dingconfig.ModeTranslatePrivate,
			SendPolicy: dingconfig.SendPolicyAuto,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	engine = NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	t.Cleanup(func() { drainEngine(engine) })
	sub := cfg.Subscriptions[0]

	ws, err := tree.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	stand, err := ws.CreateStand("", "评审", "# 评审\n\n只看评审相关的事。")
	if err != nil {
		t.Fatal(err)
	}
	meta, _ := yaml.Marshal(map[string]string{"id": stand.ID, "proxy_agent": standType})
	if err := os.WriteFile(filepath.Join(dir, "workspace", "评审", ".stand", "stand.yaml"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	rule := CCRule{ID: "cc_takeover", StandID: stand.ID, Folder: "默认处理", Takeover: true,
		Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}, Prompt: "先判断是不是评审相关的"}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	// 旧订阅目录里的记忆不该带进 Stand；工作子目录里的记忆要读到
	oldDir := ProxyWorkDir(dir, sub.ID)
	if err := os.MkdirAll(filepath.Join(oldDir, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "memory.md"), []byte("旧订阅的秘密记忆"), 0o644); err != nil {
		t.Fatal(err)
	}
	folderDir := filepath.Join(dir, "workspace", "评审", "默认处理")
	if err := os.MkdirAll(folderDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folderDir, "MEMORY.md"), []byte("工作子目录里的新记忆"), 0o644); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)

	// 接管后：配置覆盖生效（订阅本身是 auto，CC 没写发送策略 → 请求批准）
	live, _ := engine.subscription(sub.ID)
	realDir, _ := filepath.EvalSymlinks(dir)
	workDir := filepath.Join(realDir, "workspace", "评审", "默认处理")
	if live.SendPolicy != dingconfig.SendPolicyApproval || live.ProxyAgent != standType || live.Proxy.WorkDir != workDir {
		t.Fatalf("takeover override = policy %q agent %q workdir %q", live.SendPolicy, live.ProxyAgent, live.Proxy.WorkDir)
	}

	engine.EnqueueMessage(sub, testMessage("m1", "帮我看下这个评审"))
	waitFor(t, 3*time.Second, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusDraft
	}, "cc round to reach draft")
	item := soleOpenItem(engine)
	if item.CCID != rule.ID || item.StandID != stand.ID || item.ReplyDraft != "Stand 处理" {
		t.Fatalf("cc round item = cc %q stand %q draft %q", item.CCID, item.StandID, item.ReplyDraft)
	}
	if legacy.promptCount() != 0 || standAgent.promptCount() != 1 {
		t.Fatalf("prompts: legacy %d stand %d", legacy.promptCount(), standAgent.promptCount())
	}
	if first := standAgent.prompts[0]; !strings.Contains(first, "工作子目录里的新记忆") || strings.Contains(first, "旧订阅的秘密记忆") {
		t.Fatalf("cold start context should come from the work folder only:\n%s", first)
	}
	if _, err := os.Stat(filepath.Join(oldDir, "memory", "session-summary.md")); !os.IsNotExist(err) {
		t.Fatalf("cc round must not write the old subscription summary: %v", err)
	}
	opts := captured.last()
	if opts["work_dir"] != workDir {
		t.Fatalf("work_dir = %v", opts["work_dir"])
	}
	system, _ := opts["system_prompt"].(string)
	for _, want := range []string{"Stand：评审", "先判断是不是评审相关的", "只看评审相关的事", workDir} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing %q", want)
		}
	}
	if _, err := os.Stat(filepath.Join(workDir, "MEMORY.md")); err != nil {
		t.Fatalf("folder MEMORY.md: %v", err)
	}
	waitFor(t, time.Second, func() bool {
		data, _ := os.ReadFile(filepath.Join(workDir, "memory", time.Now().Format("2006-01-02")+".md"))
		return strings.Contains(string(data), "「测试订阅」1 条消息") && strings.Contains(string(data), "回复：Stand 处理")
	}, "round log in folder memory")

	// 接管 CC 从库里拿掉（没经过接口）：对话配置不再叠加它的覆盖。
	// 下一个轮询周期开头或下一个轮次开始时会给对话补一条新的，见 TestConversationsFromOtherEntriesGetTakeoverCC。
	if err := store.DeleteCC(rule.ID); err != nil {
		t.Fatal(err)
	}
	engine.reloadCCs()
	if live, _ := engine.subscription(sub.ID); live.SendPolicy != dingconfig.SendPolicyAuto || live.Proxy.WorkDir != "" {
		t.Fatalf("after removing takeover = policy %q workdir %q", live.SendPolicy, live.Proxy.WorkDir)
	}
}

// 接管 CC 用不了（这里是工作子目录落进了另一个 Stand）：对话停下，不触发，也不换到别处去。
func TestTakeoverCCBrokenOrPausedDoesNotTrigger(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	ws, err := tree.New(engine.runtimeConfigSnapshot().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	stand, err := ws.CreateStand("", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.CreateStand("评审", "子", ""); err != nil {
		t.Fatal(err)
	}
	rule := CCRule{ID: "cc_broken", StandID: stand.ID, Folder: "子", Takeover: true,
		Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	if live, _ := engine.subscription(sub.ID); live.TriggerScope != dingconfig.TriggerScopeNone || live.CCID != rule.ID {
		t.Fatalf("broken takeover = scope %q cc %q", live.TriggerScope, live.CCID)
	}
	engine.EnqueueMessage(sub, testMessage("m1", "hi"))
	time.Sleep(50 * time.Millisecond)
	if got := len(engine.store.ListInbox()); got != 0 {
		t.Fatalf("broken takeover created %d rounds", got)
	}
	if kept, found, _ := engine.store.TakeoverCC(sub.ID); !found || kept.ID != rule.ID {
		t.Fatalf("broken takeover was replaced: %+v found=%v", kept, found)
	}
}

// 接管 CC 指向的 Stand 没了：对话回到它自己的 Stand，换一条系统建的接管 CC；原来暂停着的仍然暂停。
// 叠加 CC 遇到同样的情况只是保留、不触发。
func TestTakeoverCCWithMissingStandFallsBackToOwnStand(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	paused := sub
	paused.ID, paused.Name = "sub_paused", "暂停的"
	paused.Source = dingconfig.SourceConfig{Type: "user", Target: "u2", TargetOpenID: "open-u2"}
	if err := engine.withConfigMutation(func() error {
		engine.cfg.Subscriptions = append(engine.cfg.Subscriptions, paused)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ws, err := tree.New(engine.runtimeConfigSnapshot().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []CCRule{
		{ID: "cc_gone", StandID: "stand_missing", Folder: "x", Takeover: true, Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID},
			When: CCWhen{TriggerScope: dingconfig.TriggerScopeAll}, Boundary: &CCBoundary{SendPolicy: dingconfig.SendPolicyAlways}},
		{ID: "cc_gone_paused", StandID: "stand_missing", Folder: "x", Takeover: true, State: CCStatePaused, Source: CCSource{Kind: CCSourceConversation, Ref: paused.ID}},
		{ID: "cc_stacked_gone", StandID: "stand_missing", Folder: "x", Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}},
	} {
		if err := normalizeCC(&rule); err != nil {
			t.Fatal(err)
		}
		if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := engine.store.SetSession(ccSessionKey("cc_gone"), "sess-old"); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)

	stands, err := ws.Stands()
	if err != nil {
		t.Fatal(err)
	}
	own := map[string]tree.Stand{}
	for _, stand := range stands {
		own[stand.ConversationID] = stand
	}
	fresh, found, err := engine.store.TakeoverCC(sub.ID)
	if err != nil || !found || fresh.ID == "cc_gone" || fresh.StandID != own[sub.ID].ID || fresh.CreatedBy != CCCreatedBySystem || fresh.State != CCStateActive {
		t.Fatalf("takeover after its stand vanished = %+v found=%v err=%v; own stand %#v", fresh, found, err, own[sub.ID])
	}
	// 触发条件和边界照默认规则，不沿用那条没了着落的 CC
	if !reflect.DeepEqual(fresh.When, CCWhen{TriggerScope: dingconfig.TriggerScopeOthers}) || fresh.Boundary != nil {
		t.Fatalf("fallen back cc = %+v (boundary %+v)", fresh, fresh.Boundary)
	}
	if _, found, _ := engine.store.GetCC("cc_gone"); found {
		t.Fatal("takeover cc of a vanished stand was kept")
	}
	if got := engine.store.Session(ccSessionKey("cc_gone")); got != "" {
		t.Fatalf("replaced takeover kept its session %q", got)
	}
	live, _ := engine.subscription(sub.ID)
	if live.CCID != fresh.ID || live.TriggerScope != dingconfig.TriggerScopeOthers || !strings.HasSuffix(live.Proxy.WorkDir, filepath.Join(own[sub.ID].Path, "测试订阅")) {
		t.Fatalf("live subscription = cc %q scope %q workdir %q", live.CCID, live.TriggerScope, live.Proxy.WorkDir)
	}
	pausedCC, found, err := engine.store.TakeoverCC(paused.ID)
	if err != nil || !found || pausedCC.ID == "cc_gone_paused" || pausedCC.State != CCStatePaused || pausedCC.StandID != own[paused.ID].ID {
		t.Fatalf("paused takeover after its stand vanished = %+v found=%v err=%v", pausedCC, found, err)
	}
	if live, _ := engine.subscription(paused.ID); live.TriggerScope != dingconfig.TriggerScopeNone {
		t.Fatalf("paused conversation resumed: scope %q", live.TriggerScope)
	}
	if _, found, _ := engine.store.GetCC("cc_stacked_gone"); !found {
		t.Fatal("stacked cc of a vanished stand should be kept (it just does not fire)")
	}
}

func TestCCActionAllowed(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	ws, err := tree.New(engine.runtimeConfigSnapshot().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	stand, err := ws.CreateStand("", "整理", "")
	if err != nil {
		t.Fatal(err)
	}
	rule := CCRule{ID: "cc_quiet", StandID: stand.ID, Folder: "笔记", Takeover: true,
		Source:   CCSource{Kind: CCSourceConversation, Ref: sub.ID},
		Boundary: &CCBoundary{AllowedActions: []string{string(ActionTypeReact)}}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	ccItem := &InboxItem{SubscriptionID: sub.ID, CCID: rule.ID}
	if err := engine.ccActionAllowed(ccItem, ActionTypeReact); err != nil {
		t.Fatalf("react should be allowed: %v", err)
	}
	if err := engine.ccActionAllowed(ccItem, ActionTypeReply); err == nil {
		t.Fatal("reply should be outside the cc boundary")
	}
	if err := engine.ccActionAllowed(&InboxItem{SubscriptionID: sub.ID}, ActionTypeReply); err != nil {
		t.Fatalf("legacy round must not be limited: %v", err)
	}
	// 贴表情不在边界内时，触发时也不自动贴
	if tk, ok := engine.activeCCTakeover(sub.ID); !ok || tk.rule.allows(ActionTypeReactText) {
		t.Fatal("boundary lookup for trigger reaction")
	}
	// CC 删了：属于它的旧轮次不能再对外动作
	if err := engine.store.DeleteCC(rule.ID); err != nil {
		t.Fatal(err)
	}
	engine.reloadCCs()
	if err := engine.ccActionAllowed(ccItem, ActionTypeReact); err == nil {
		t.Fatal("round of a deleted cc must not act externally")
	}
}

// 入队之后接管被暂停：轮次停下，不回退旧 Agent。
func TestPausedTakeoverStopsRoundInsteadOfFallingBack(t *testing.T) {
	var engine *Engine
	legacy := replyingStubAgent(&engine, "旧体系")
	var sub dingconfig.SubscriptionConfig
	engine, sub = newRoundTestEngine(t, legacy)
	ws, err := tree.New(engine.runtimeConfigSnapshot().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	stand, err := ws.CreateStand("", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	rule := CCRule{ID: "cc_t", StandID: stand.ID, Folder: "默认处理", Takeover: true,
		Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	// 只改库、不刷新缓存：入队时仍看到可用接管，轮次开始时才发现已暂停
	rule.State = CCStatePaused
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.EnqueueMessage(sub, testMessage("m1", "hi"))
	waitFor(t, 3*time.Second, func() bool {
		items := engine.store.ListInbox()
		return len(items) == 1 && items[0].Status == StatusIgnored
	}, "round stopped as ignored")
	if legacy.promptCount() != 0 {
		t.Fatalf("paused takeover fell back to the legacy agent (%d prompts)", legacy.promptCount())
	}
	if item := engine.store.ListInbox()[0]; !strings.Contains(item.Error, "cc paused") {
		t.Fatalf("blocked round error = %q", item.Error)
	}
}

// 一轮固定一份接管：轮次中途改 CC，不影响这一轮。
func TestCCRoundPinsTakeoverUntilFinished(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	ws, err := tree.New(engine.runtimeConfigSnapshot().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := ws.CreateStand("", "甲", "")
	b, _ := ws.CreateStand("", "乙", "")
	rule := CCRule{ID: "cc_t", StandID: a.ID, Folder: "默认处理", Takeover: true,
		Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	seedTurnOutputItem(t, engine, "item-pin")
	took, state, _ := engine.beginCCRound(sub.ID, "item-pin")
	if state != ccRoundActive {
		t.Fatalf("state = %v", state)
	}
	rule.StandID = b.ID
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.reloadCCs()
	if live, _ := engine.subscription(sub.ID); live.Proxy.WorkDir != took.workDir {
		t.Fatalf("mid-round change leaked into the running round: %q", live.Proxy.WorkDir)
	}
	engine.finishCCRound(sub, took, "item-pin")
	if live, _ := engine.subscription(sub.ID); !strings.Contains(live.Proxy.WorkDir, "乙") {
		t.Fatalf("next round should use the new stand: %q", live.Proxy.WorkDir)
	}
}

// 触发条件整组取 CC 的；CC 一项没写才沿用订阅的。
func TestTakeoverWhenReplacesSubscriptionTriggers(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.cfg.Subscriptions[0].TriggerKeywords = []string{"旧关键词"}
	engine.cfg.Subscriptions[0].ReactionEmoji = "👍"
	ws, _ := tree.New(engine.runtimeConfigSnapshot().DataDir)
	stand, _ := ws.CreateStand("", "评审", "")
	rule := CCRule{ID: "cc_t", StandID: stand.ID, Folder: "x", Takeover: true,
		Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID},
		When:   CCWhen{TriggerScope: dingconfig.TriggerScopeAll}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	live, _ := engine.subscription(sub.ID)
	if live.TriggerScope != dingconfig.TriggerScopeAll || live.TriggerKeywords != nil || live.ReactionEmoji != "" {
		t.Fatalf("when should replace triggers as a whole: %+v %q %q", live.TriggerKeywords, live.ReactionEmoji, live.TriggerScope)
	}
	rule.When = CCWhen{}
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.reloadCCs()
	if live, _ := engine.subscription(sub.ID); len(live.TriggerKeywords) != 1 || live.ReactionEmoji != "👍" {
		t.Fatalf("empty when should inherit the subscription triggers: %+v %q", live.TriggerKeywords, live.ReactionEmoji)
	}
}

// 叠加 CC：命中的消息另开一个轮次交给 Stand（自己的 Agent、会话、工作子目录和发送策略），
// 对话自己的轮次照旧由它的接管 CC 处理（这里在对话自己的 Stand 上，用对话的 Agent）；没命中的消息不开叠加轮次。
func TestStackedCCRunsBesideTheConversation(t *testing.T) {
	var engine *Engine
	// 对话自己的轮次和叠加 CC 的轮次并行，各按自己的绑定值找轮次。
	legacy := replyingStubAgentOn(&engine, "sub_test", "旧体系")
	standAgent := replyingStubAgentOn(&engine, dispatch.ProcessingKey("sub_test", dispatch.CCLane("cc_review")), "评审记下了")
	legacyType := fmt.Sprintf("stub-legacy-%d", time.Now().UnixNano())
	standType := fmt.Sprintf("stub-stand-%d", time.Now().UnixNano())
	registerTestAgent(t, legacyType, func(map[string]any) (agentruntime.Agent, error) { return legacy, nil })
	registerTestAgent(t, standType, func(map[string]any) (agentruntime.Agent, error) { return standAgent, nil })
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: legacyType},
			"execution":          {Type: legacyType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID: "sub_test", Name: "测试订阅", Platform: "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
			Mode:       dingconfig.ModeTranslatePrivate,
			SendPolicy: dingconfig.SendPolicyApproval,
			ProxyAgent: "subscription_proxy",
		}},
	}
	cfg.ApplyDefaults()
	engine = NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	t.Cleanup(func() { drainEngine(engine) })
	sub := cfg.Subscriptions[0]

	ws, err := tree.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	stand, err := ws.CreateStand("", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	meta, _ := yaml.Marshal(map[string]string{"id": stand.ID, "proxy_agent": standType})
	if err := os.WriteFile(filepath.Join(dir, "workspace", "评审", ".stand", "stand.yaml"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	rule := CCRule{ID: "cc_review", StandID: stand.ID, Folder: "评审请求",
		Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID},
		When:   CCWhen{TriggerScope: dingconfig.TriggerScopeAll, TriggerKeywords: []string{"评审"}}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutCC(rule, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	// 和 server 启动时一样，给对话补上它自己的 Stand 和接管 CC
	engine.ensureConversationCCs(cfg.Subscriptions, ccSeedSubscription, true)
	takeover, found, err := store.TakeoverCC(sub.ID)
	if err != nil || !found || takeover.StandID == stand.ID {
		t.Fatalf("conversation takeover = %+v found=%v err=%v", takeover, found, err)
	}

	// 叠加 CC 不改对话本身：仍然是它自己的接管 CC、对话的 Agent
	if live, _ := engine.subscription(sub.ID); live.CCID != takeover.ID || live.ProxyAgent != "subscription_proxy" {
		t.Fatalf("stacked cc must not change the conversation: %+v", live)
	}

	engine.EnqueueMessage(sub, testMessage("m1", "帮我评审一下这个方案"))
	var ccItem, mainItem *InboxItem
	waitFor(t, 3*time.Second, func() bool {
		ccItem, mainItem = nil, nil
		for _, item := range engine.store.ListInbox() {
			if item.CCStacked {
				ccItem = item
			} else {
				mainItem = item
			}
		}
		return ccItem != nil && mainItem != nil && ccItem.Status == StatusDraft && mainItem.Status == StatusDraft
	}, "both the conversation round and the stacked cc round to finish")
	if ccItem.CCID != rule.ID || ccItem.ReplyDraft != "评审记下了" || len(ccItem.AllMessages()) != 1 {
		t.Fatalf("stacked round = cc %q draft %q msgs %d", ccItem.CCID, ccItem.ReplyDraft, len(ccItem.AllMessages()))
	}
	if mainItem.CCID != takeover.ID || mainItem.StandID != takeover.StandID || mainItem.ReplyDraft != "旧体系" {
		t.Fatalf("conversation round changed: cc %q stand %q draft %q", mainItem.CCID, mainItem.StandID, mainItem.ReplyDraft)
	}
	if legacy.promptCount() != 1 || standAgent.promptCount() != 1 {
		t.Fatalf("prompts: legacy %d stand %d", legacy.promptCount(), standAgent.promptCount())
	}
	if !engine.store.MessageInInbox(sub.ID, "m1") {
		t.Fatal("conversation dedup index lost the message")
	}
	engine.mu.Lock()
	_, ccRuntime := engine.runtimes[ccSessionKey(rule.ID)]
	_, mainRuntime := engine.runtimes[ccSessionKey(takeover.ID)]
	engine.mu.Unlock()
	if !ccRuntime || !mainRuntime {
		t.Fatalf("runtimes: cc %v main %v", ccRuntime, mainRuntime)
	}
	realDir, _ := filepath.EvalSymlinks(dir)
	waitFor(t, time.Second, func() bool {
		data, _ := os.ReadFile(filepath.Join(realDir, "workspace", "评审", "评审请求", "memory", naturalDate(time.Now())+".md"))
		return strings.Contains(string(data), "回复：评审记下了")
	}, "stacked round log in its folder")

	// 没命中的消息只走对话自己的轮次；同一条消息再进来也不重复开 CC 轮次
	engine.EnqueueMessage(sub, testMessage("m2", "随便聊聊"))
	engine.EnqueueMessage(sub, testMessage("m1", "帮我评审一下这个方案"))
	waitFor(t, 3*time.Second, func() bool { return legacy.promptCount() == 2 }, "second conversation round")
	time.Sleep(100 * time.Millisecond)
	if standAgent.promptCount() != 1 {
		t.Fatalf("stacked cc fired on a non-matching or duplicate message: %d", standAgent.promptCount())
	}
}

// 执行结果和进度回到发起执行的那条 CC；CC 的执行和 PID 都和对话自己的分开。
func TestCCExecutionAndProcessIsolation(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	origin := newRoundItem(sub, []platformapi.Message{testMessage("m1", "评审")}, nil)
	origin.ID, origin.CCID, origin.StandID, origin.CCStacked = "cc_origin", "cc_review", "stand_x", true
	if err := engine.store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}
	w := engine.workerFor(sub)
	result := w.newExecutionResultRound(sub, ResultRoundInput{Event: ExecResultEvent{ExecID: "exec-1", ItemID: origin.ID}})
	if result.CCID != "cc_review" || result.StandID != "stand_x" || !result.CCStacked {
		t.Fatalf("result round lost its cc: %+v", result)
	}
	progress := w.newExecutionProgressRound(sub, ExecutionProgressEvent{ExecID: "exec-1", ItemID: origin.ID}, origin)
	if progress.CCID != "cc_review" || !progress.CCStacked {
		t.Fatalf("progress round lost its cc: %+v", progress)
	}

	ccSub := sub
	ccSub.CCID = "cc_review"
	if engine.runtimeKey(ccSub, "execution") == engine.runtimeKey(sub, "execution") ||
		engine.runtimeKey(ccSub, "proxy") == engine.runtimeKey(sub, "proxy") {
		t.Fatal("cc runtimes must not share keys with the conversation")
	}

	dataDir := engine.runtimeConfigSnapshot().DataDir
	mainPID, ccPID := proxyPIDFile(dataDir, sub.ID), proxyPIDFile(dataDir, sub.ID, "cc_review")
	if mainPID == ccPID {
		t.Fatal("cc session shares the conversation pid file")
	}
	if err := os.MkdirAll(filepath.Dir(mainPID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainPID, []byte(`{"pid":999999,"identity":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	engine.cleanupOwnedProxyProcess(sub.ID, "cc_review")
	if _, err := os.Stat(mainPID); err != nil {
		t.Fatalf("cleaning the cc session touched the conversation pid file: %v", err)
	}
}

// 叠加 CC 的轮次发起执行：用 Stand 的 Execution Agent，且是一次性会话。
func TestStackedCCExternalExecuteUsesStandExecutionAgent(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	base := engine.cfg.Agents["execution"]
	standExec := base
	standExec.Model = "stand-exec-model"
	engine.cfg.Agents["stand_exec"] = standExec
	ws, err := tree.New(engine.runtimeConfigSnapshot().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	stand, err := ws.CreateStand("", "执行", "")
	if err != nil {
		t.Fatal(err)
	}
	meta, _ := yaml.Marshal(map[string]string{"id": stand.ID, "execution_agent": "stand_exec"})
	if err := os.WriteFile(filepath.Join(engine.runtimeConfigSnapshot().DataDir, "workspace", "执行", ".stand", "stand.yaml"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	rule := CCRule{ID: "cc_exec", StandID: stand.ID, Folder: "任务", Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	if _, err := engine.store.MutateItem(itemID, func(i *InboxItem) {
		i.CCID, i.StandID, i.CCStacked = rule.ID, stand.ID, true
	}); err != nil {
		t.Fatal(err)
	}
	start, err := engine.BeginExternalExecute(itemID, "跑一下")
	if err != nil {
		t.Fatal(err)
	}
	if start.Agent.Model != "stand-exec-model" || !start.Ephemeral {
		t.Fatalf("stacked cc execution = model %q ephemeral %v", start.Agent.Model, start.Ephemeral)
	}
}

// 叠加 CC 的轮次在它自己的通道上：对话自己的轮次还在跑时它照常处理，两边互不等待。
// 两条通道的 Proxy 会话绑定值是各自的处理键：解析到各自的轮次，capability 不通用，绑定文件分开。
func TestStackedCCRunsInItsOwnLane(t *testing.T) {
	releaseMain, releaseStacked := make(chan struct{}), make(chan struct{})
	main := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { <-releaseMain; return "对话的答复" }}}}
	stacked := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { <-releaseStacked; return "评审的答复" }}}}
	mainType := fmt.Sprintf("stub-lane-main-%d", time.Now().UnixNano())
	stackedType := fmt.Sprintf("stub-lane-stacked-%d", time.Now().UnixNano())
	registerTestAgent(t, mainType, func(map[string]any) (agentruntime.Agent, error) { return main, nil })
	registerTestAgent(t, stackedType, func(map[string]any) (agentruntime.Agent, error) { return stacked, nil })
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: mainType},
			"execution":          {Type: mainType},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID: "sub_test", Name: "测试订阅", Platform: "dingtalkdws",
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
	sub := cfg.Subscriptions[0]
	ws, err := tree.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	stand, err := ws.CreateStand("", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.UpdateStand(stand.ID, tree.StandPatch{ProxyAgent: &stackedType}); err != nil {
		t.Fatal(err)
	}
	rule := CCRule{ID: "cc_review", StandID: stand.ID, Folder: "评审请求",
		Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID},
		When:   CCWhen{TriggerScope: dingconfig.TriggerScopeAll, TriggerKeywords: []string{"评审"}}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutCC(rule, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	engine.ensureConversationCCs(cfg.Subscriptions, ccSeedSubscription, true)
	laneKey := dispatch.ProcessingKey(sub.ID, dispatch.CCLane(rule.ID))

	engine.EnqueueMessage(sub, testMessage("m1", "帮我评审一下这个方案"))
	waitFor(t, roundTestTimeout, func() bool { return main.promptCount() == 1 && stacked.promptCount() == 1 },
		"the conversation round and the stacked cc round to be running at the same time")
	var ccItem, mainItem *InboxItem
	for _, item := range engine.store.ListInbox() {
		if item.CCStacked {
			ccItem = item
		} else {
			mainItem = item
		}
	}
	if ccItem == nil || mainItem == nil || ccItem.Status != StatusProcessing || mainItem.Status != StatusProcessing {
		t.Fatalf("rounds while both agents are busy: cc %+v main %+v", ccItem, mainItem)
	}
	if lane := itemLane(ccItem); lane != dispatch.CCLane(rule.ID) || itemLane(mainItem) != "" {
		t.Fatalf("lanes: stacked %q, conversation %q", lane, itemLane(mainItem))
	}
	engine.mu.Lock()
	mainWorker, laneWorker := engine.workers[sub.ID], engine.workers[laneKey]
	engine.mu.Unlock()
	if mainWorker == nil || laneWorker == nil || mainWorker == laneWorker || laneWorker.subID != sub.ID || laneWorker.lane != dispatch.CCLane(rule.ID) {
		t.Fatalf("workers: conversation %v, stacked lane %v", mainWorker != nil, laneWorker != nil)
	}

	// 各自的绑定值解析到各自的轮次；一条通道的 capability 在另一条上不成立
	mainTurn, err := engine.ResolveProxyTurnContext(sub.ID)
	if err != nil || mainTurn.ItemID != mainItem.ID {
		t.Fatalf("conversation turn = %+v, %v; want item %s", mainTurn, err, mainItem.ID)
	}
	laneTurn, err := engine.ResolveProxyTurnContext(laneKey)
	if err != nil || laneTurn.ItemID != ccItem.ID {
		t.Fatalf("stacked lane turn = %+v, %v; want item %s", laneTurn, err, ccItem.ID)
	}
	if mainTurn.Capability == "" || mainTurn.Capability == laneTurn.Capability {
		t.Fatalf("capabilities must be distinct: %q / %q", mainTurn.Capability, laneTurn.Capability)
	}
	if !engine.proxyTurnCapabilityMatches(laneKey, ccItem.ID, laneTurn.Capability) || !engine.proxyTurnCapabilityMatches(sub.ID, mainItem.ID, mainTurn.Capability) {
		t.Fatal("a lane's own capability must match its own round")
	}
	if engine.proxyTurnCapabilityMatches(sub.ID, mainItem.ID, laneTurn.Capability) || engine.proxyTurnCapabilityMatches(laneKey, ccItem.ID, mainTurn.Capability) {
		t.Fatal("a capability was accepted on the other lane")
	}
	if !engine.activeProxyWillSummarize(sub.ID, ccItem.ID) || !engine.activeProxyWillSummarize(sub.ID, mainItem.ID) {
		t.Fatal("both rounds are active on the conversation, each in its own lane")
	}

	// 绑定文件各用各的，写的是各自的处理键
	stateDir := ProxyWorkDir(dir, sub.ID)
	readBinding := func(name string) ProxyContextFile {
		t.Helper()
		var binding ProxyContextFile
		if err := json.Unmarshal([]byte(mustReadFile(t, filepath.Join(stateDir, name))), &binding); err != nil {
			t.Fatal(err)
		}
		return binding
	}
	if got := readBinding("tool-context.json"); got.SubscriptionID != sub.ID || got.Capability != mainTurn.Capability {
		t.Fatalf("conversation binding file = %+v", got)
	}
	if got := readBinding("tool-context.cc_review.json"); got.SubscriptionID != laneKey || got.Capability != laneTurn.Capability {
		t.Fatalf("stacked lane binding file = %+v", got)
	}

	// 叠加 CC 先跑完，对话自己的轮次还在跑
	finished := func(id string) bool {
		status := engine.store.ItemSnapshot(id).Status
		return status != StatusProcessing && status != StatusQueued
	}
	close(releaseStacked)
	waitFor(t, roundTestTimeout, func() bool { return finished(ccItem.ID) }, "the stacked cc round to finish while the conversation round is still running")
	if finished(mainItem.ID) {
		t.Fatal("the conversation round ended while its agent is still blocked")
	}
	waitFor(t, roundTestTimeout, func() bool { return readBinding("tool-context.cc_review.json").Capability == "" }, "the stacked lane binding to be revoked after its turn")
	if got := readBinding("tool-context.json"); got.Capability != mainTurn.Capability {
		t.Fatalf("finishing the stacked lane touched the conversation binding: %+v", got)
	}
	if _, err := engine.ResolveProxyTurnContext(laneKey); err == nil {
		t.Fatal("the stacked lane still resolves a turn after it finished")
	}
	if turn, err := engine.ResolveProxyTurnContext(sub.ID); err != nil || turn.ItemID != mainItem.ID {
		t.Fatalf("conversation turn after the stacked lane finished = %+v, %v", turn, err)
	}
	close(releaseMain)
	waitFor(t, roundTestTimeout, func() bool { return finished(mainItem.ID) }, "the conversation round to finish")
	drainEngine(engine)
	if main.promptCount() != 1 || stacked.promptCount() != 1 {
		t.Fatalf("prompts: conversation %d stacked %d", main.promptCount(), stacked.promptCount())
	}
}

// 绑定值里取范围键：范围自己的通道上就是对话 id；带通道的取前半段；读配置的入口两种都认。
func TestProxyBindingScope(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	laneKey := dispatch.ProcessingKey(sub.ID, dispatch.CCLane("cc_review"))
	if proxyBindingScope(sub.ID) != sub.ID || proxyBindingScope(" "+laneKey+" ") != sub.ID {
		t.Fatalf("binding scopes: %q / %q", proxyBindingScope(sub.ID), proxyBindingScope(laneKey))
	}
	if live, ok := engine.subscription(laneKey); !ok || live.ID != sub.ID {
		t.Fatalf("config lookup by a lane binding = %+v ok=%v", live, ok)
	}
	if _, err := engine.ResolveProxyTurnContext(laneKey); err == nil {
		t.Fatal("a lane without an active turn resolved a turn context")
	}
	if proxyContextFileName("") != "tool-context.json" || proxyContextFileName(dispatch.CCLane("cc/..\\x")) != "tool-context.cc____x.json" {
		t.Fatalf("binding file names: %q / %q", proxyContextFileName(""), proxyContextFileName(dispatch.CCLane("cc/..\\x")))
	}
}
