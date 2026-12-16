package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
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

// 接管 CC：对话的轮次改由 Stand 跑——Stand 的 Agent、工作子目录、交办说明和 AGENTS.md；
// 处理完在工作子目录留记录；撤掉接管 CC 后回到旧体系。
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

	// 撤掉接管：回到旧体系（旧 Agent、旧发送策略）
	if err := store.DeleteCC(rule.ID); err != nil {
		t.Fatal(err)
	}
	engine.reloadCCTakeovers()
	if live, _ := engine.subscription(sub.ID); live.SendPolicy != dingconfig.SendPolicyAuto || live.Proxy.WorkDir != "" {
		t.Fatalf("after removing takeover = policy %q workdir %q", live.SendPolicy, live.Proxy.WorkDir)
	}
}

func TestTakeoverCCBrokenOrPausedDoesNotTrigger(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	ws, err := tree.New(engine.runtimeConfigSnapshot().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	rule := CCRule{ID: "cc_gone", StandID: "stand_missing", Folder: "x", Takeover: true,
		Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	if live, _ := engine.subscription(sub.ID); live.TriggerScope != dingconfig.TriggerScopeNone {
		t.Fatalf("broken takeover scope = %q", live.TriggerScope)
	}
	engine.EnqueueMessage(sub, testMessage("m1", "hi"))
	time.Sleep(50 * time.Millisecond)
	if got := len(engine.store.ListInbox()); got != 0 {
		t.Fatalf("broken takeover created %d rounds", got)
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
}
