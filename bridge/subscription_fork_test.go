package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestSubscriptionForkReceiptSummarizesUserVisibleConfig(t *testing.T) {
	receipt := subscriptionForkReceipt(subscriptionForkBootstrap{
		sourceName: "图穷匕见🔪",
		subscription: dingconfig.SubscriptionConfig{
			ID:              "sub_internal",
			Name:            "丁小禾群",
			SendPolicy:      dingconfig.SendPolicyAlways,
			ExecutionPolicy: dingconfig.ExecutionPolicyAuto,
			TriggerScope:    "all",
			TriggerKeywords: []string{"鱼鱼"},
			Proxy:           dingconfig.AgentConfig{WorkDir: "/workspace/merchant_ai_agent"},
			Execution:       dingconfig.AgentConfig{WorkDir: "/workspace/merchant_ai_agent"},
		},
	})
	want := "[cc-stand] 已基于「图穷匕见🔪」为「丁小禾群」创建订阅。\n" +
		"触发词：鱼鱼｜项目：merchant_ai_agent｜回复：直接发送｜任务：自动执行\n" +
		"已继承原订阅的 Proxy 记忆。"
	if receipt != want {
		t.Fatalf("receipt = %q, want %q", receipt, want)
	}
	for _, unwanted := range []string{"sub_internal", "/workspace/", "状态目录"} {
		if strings.Contains(receipt, unwanted) {
			t.Fatalf("receipt leaked %q: %s", unwanted, receipt)
		}
	}
}

func TestForkSubscriptionAPIClonesConfigMemoryAndBootstraps(t *testing.T) {
	dataDir := t.TempDir()
	projectDir := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	source := dingconfig.SubscriptionConfig{
		ID:              "sub_source",
		Name:            "图穷匕见🔪",
		Platform:        "dingtalkdws",
		Source:          dingconfig.SourceConfig{Type: "group", Target: "cid-source"},
		Mode:            dingconfig.ModeTranslatePrivate,
		SendPolicy:      dingconfig.SendPolicyAlways,
		ExecutionPolicy: dingconfig.ExecutionPolicyAuto,
		ProxyAgent:      "subscription_proxy",
		ExecutionAgent:  "execution",
		Proxy:           dingconfig.AgentConfig{WorkDir: projectDir, Options: map[string]any{"model": "proxy-model"}},
		Execution:       dingconfig.AgentConfig{WorkDir: projectDir, Options: map[string]any{"model": "execution-model"}},
		Rules:           "保留规则",
		TriggerScope:    "all",
		TriggerKeywords: []string{"鱼鱼"},
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: dataDir},
		Subscriptions: []dingconfig.SubscriptionConfig{source},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.skipProactiveProcessingForTest = true
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	server := forkTestServer(cfg, engine, func(saved *dingconfig.Config) error {
		return saved.Validate()
	})

	sourceProxyDir := ProxyWorkDir(dataDir, source.ID)
	mustWriteForkTestFile(t, filepath.Join(sourceProxyDir, "memory.md"), "long lived memory")
	mustWriteForkTestFile(t, filepath.Join(sourceProxyDir, "artifacts", "design.md"), "design")
	mustWriteForkTestFile(t, filepath.Join(sourceProxyDir, "archive", "raw.jsonl"), "history")
	mustWriteForkTestFile(t, filepath.Join(sourceProxyDir, "memory", "session-summary.md"), "runtime")
	mustWriteForkTestFile(t, filepath.Join(sourceProxyDir, ".cc-stand", "attachments", "new.txt"), "new staging")
	mustWriteForkTestFile(t, filepath.Join(sourceProxyDir, ".cc-connect", "attachments", "legacy.txt"), "legacy staging")

	body := []byte(`{
		"type": "group",
		"target": "cid-target",
		"name": "丁小禾群"
	}`)
	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions/sub_source/fork", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created dingconfig.SubscriptionConfig
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	targetSource := dingconfig.SourceConfig{
		Type:           "group",
		Target:         "cid-target",
		ConversationID: "cid-target",
	}
	targetID := deriveSubscriptionID(targetSource)
	if created.ID != targetID || created.Name != "丁小禾群" || created.Source != targetSource {
		t.Fatalf("created subscription = %#v", created)
	}
	if created.Proxy.WorkDir != source.Proxy.WorkDir || created.Execution.WorkDir != source.Execution.WorkDir {
		t.Fatalf("work dirs not inherited: proxy=%q execution=%q", created.Proxy.WorkDir, created.Execution.WorkDir)
	}
	if created.Rules != source.Rules || created.SendPolicy != source.SendPolicy || created.Proxy.Options["model"] != "proxy-model" {
		t.Fatalf("source settings not inherited: %#v", created)
	}
	created.Proxy.Options["model"] = "changed"
	if cfg.Subscriptions[0].Proxy.Options["model"] != "proxy-model" {
		t.Fatal("fork mutated source options")
	}

	targetProxyDir := ProxyWorkDir(dataDir, targetID)
	assertForkTestFile(t, filepath.Join(targetProxyDir, "memory.md"), "long lived memory")
	assertForkTestFile(t, filepath.Join(targetProxyDir, "artifacts", "design.md"), "design")
	for _, excluded := range []string{
		filepath.Join(targetProxyDir, "archive", "raw.jsonl"),
		filepath.Join(targetProxyDir, ".cc-stand", "attachments", "new.txt"),
		filepath.Join(targetProxyDir, ".cc-connect", "attachments", "legacy.txt"),
	} {
		if _, err := os.Stat(excluded); !os.IsNotExist(err) {
			t.Fatalf("runtime file %q should not be inherited, stat err=%v", excluded, err)
		}
	}
	if summary, err := os.ReadFile(filepath.Join(targetProxyDir, "memory", "session-summary.md")); err == nil &&
		strings.Contains(string(summary), "runtime") {
		t.Fatalf("source session summary was inherited: %s", summary)
	}
	agents, err := os.ReadFile(filepath.Join(targetProxyDir, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(agents), targetID) {
		t.Fatalf("target AGENTS.md does not identify forked subscription: %s", agents)
	}

	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"--group cid-target",
		"已基于「图穷匕见🔪」为「丁小禾群」创建订阅",
		"触发词：鱼鱼",
		"项目：project",
		"回复：直接发送",
		"任务：自动执行",
		"已继承原订阅的 Proxy 记忆",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("machine receipt missing %q; calls=%s", want, data)
		}
	}
	for _, unwanted := range []string{targetID, projectDir, "状态目录"} {
		if strings.Contains(string(data), unwanted) {
			t.Fatalf("machine receipt leaked %q; calls=%s", unwanted, data)
		}
	}
	items := store.ListInboxForSubscription(targetID)
	if len(items) != 2 {
		t.Fatalf("forked subscription inbox items = %d, want receipt + proactive hello; items=%#v", len(items), items)
	}
	var proactive *InboxItem
	for _, item := range items {
		if !item.Direct {
			proactive = item
		}
	}
	if proactive == nil || !strings.Contains(proactive.Message.Content, "只回复：你好") {
		t.Fatalf("proactive hello item = %#v", proactive)
	}
}

func TestForkSubscriptionSupportsUserTarget(t *testing.T) {
	dataDir := t.TempDir()
	// 空 profile 单聊 fork 需要 DWS 发现主组织做物化，用 fake dws 保证确定性。
	bin := writeTwoOrgFakeDWS(t, dataDir)
	source := dingconfig.SubscriptionConfig{
		ID:         "sub_source",
		Name:       "来源群",
		Platform:   "dingtalkdws",
		Source:     dingconfig.SourceConfig{Type: "group", Target: "cid-source"},
		SendPolicy: dingconfig.SendPolicyApproval,
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: dataDir},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}},
		Subscriptions: []dingconfig.SubscriptionConfig{source},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	server := forkTestServer(cfg, NewEngine(cfg, store), func(saved *dingconfig.Config) error {
		return saved.Validate()
	})
	bootstrap, err := server.forkSubscription(context.Background(), source.ID, SubscriptionForkRequest{
		Type:         "user",
		Target:       "user-target",
		TargetOpenID: "open-target",
		Name:         "小鱼",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := bootstrap.subscription
	if got.Name != "小鱼" || got.Source.Type != "user" || got.Source.Target != "user-target" || got.Source.TargetOpenID != "open-target" {
		t.Fatalf("forked user subscription = %#v", got)
	}
}

func TestForkSubscriptionRecoversOrphanedTargetWorkspace(t *testing.T) {
	dataDir := t.TempDir()
	source := dingconfig.SubscriptionConfig{
		ID:       "sub_source",
		Name:     "来源群",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-source"},
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: dataDir},
		Subscriptions: []dingconfig.SubscriptionConfig{source},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	server := forkTestServer(cfg, NewEngine(cfg, store), func(saved *dingconfig.Config) error {
		return saved.Validate()
	})
	mustWriteForkTestFile(t, filepath.Join(ProxyWorkDir(dataDir, source.ID), "memory.md"), "source memory")
	targetSource := dingconfig.SourceConfig{Type: "group", Target: "cid-target", ConversationID: "cid-target"}
	targetDir := ProxyWorkDir(dataDir, deriveSubscriptionID(targetSource))
	mustWriteForkTestFile(t, filepath.Join(targetDir, "orphan.txt"), "stale")

	if _, err := server.forkSubscription(context.Background(), source.ID, SubscriptionForkRequest{
		Type: "group", Target: "cid-target", Name: "目标群",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "orphan.txt")); !os.IsNotExist(err) {
		t.Fatalf("orphaned file survived recovery, stat err=%v", err)
	}
	assertForkTestFile(t, filepath.Join(targetDir, "memory.md"), "source memory")
}

func TestForkSubscriptionRollsBackWorkspaceWhenConfigSaveFails(t *testing.T) {
	dataDir := t.TempDir()
	source := dingconfig.SubscriptionConfig{
		ID:       "sub_source",
		Name:     "来源群",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-source"},
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: dataDir},
		Subscriptions: []dingconfig.SubscriptionConfig{source},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	server := forkTestServer(cfg, NewEngine(cfg, store), func(*dingconfig.Config) error {
		return errors.New("disk full")
	})

	_, err = server.forkSubscription(context.Background(), source.ID, SubscriptionForkRequest{
		Type: "group", Target: "cid-target", Name: "目标群",
	})
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("fork error = %v, want disk full", err)
	}
	targetID := deriveSubscriptionID(dingconfig.SourceConfig{
		Type: "group", Target: "cid-target", ConversationID: "cid-target",
	})
	if subscriptionIndexByID(cfg.Subscriptions, targetID) >= 0 {
		t.Fatalf("failed fork left subscription %q in config", targetID)
	}
	if _, err := os.Stat(ProxyWorkDir(dataDir, targetID)); !os.IsNotExist(err) {
		t.Fatalf("failed fork left proxy workspace, stat err=%v", err)
	}
}

func TestForkSubscriptionRejectsGlobalSourceAndExistingTarget(t *testing.T) {
	dataDir := t.TempDir()
	existingSource := dingconfig.SourceConfig{Type: "group", Target: "cid-existing", ConversationID: "cid-existing"}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir},
		Subscriptions: []dingconfig.SubscriptionConfig{
			{ID: "sub_source", Name: "来源群", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-source"}},
			{ID: "sub_global", Name: "全局", Platform: "dingtalkdws", AgentRole: dingconfig.AgentRoleGlobal, Source: dingconfig.SourceConfig{Type: "group", Target: "cid-global"}},
			{ID: deriveSubscriptionID(existingSource), Name: "已有群", Platform: "dingtalkdws", Source: existingSource},
		},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	server := forkTestServer(cfg, NewEngine(cfg, store), func(saved *dingconfig.Config) error {
		return saved.Validate()
	})
	if _, err := server.forkSubscription(context.Background(), "sub_global", SubscriptionForkRequest{
		Type: "group", Target: "cid-new", Name: "新群",
	}); err == nil || !strings.Contains(err.Error(), "global") {
		t.Fatalf("global source error = %v", err)
	}
	if _, err := server.forkSubscription(context.Background(), "sub_source", SubscriptionForkRequest{
		Type: "group", Target: "cid-existing", Name: "已有群",
	}); err == nil || !strings.Contains(err.Error(), "already") {
		t.Fatalf("existing target error = %v", err)
	}
}

func forkTestServer(
	cfg *dingconfig.Config,
	engine *Engine,
	save func(*dingconfig.Config) error,
) *Server {
	server := &Server{
		engine:      engine,
		config:      cfg,
		configSaver: save,
		clients:     map[chan sseMessage]bool{},
	}
	engine.SetBroadcast(server.Broadcast)
	return server
}

func mustWriteForkTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertForkTestFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Fatalf("%s = %q, want %q", path, data, want)
	}
}
