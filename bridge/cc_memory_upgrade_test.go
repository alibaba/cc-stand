package bridge

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// 从 3.x 的空库开始，避免把新库的 CC、事件表或迁移标记带进升级测试。
func seedCCMemoryV7(t *testing.T, dir string) {
	t.Helper()
	db, err := openSQLiteBackend(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.close() }()
	tx, err := db.beginTx()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, create := range []func(*sql.Tx) error{createMissionRecordSchema, createUsageSchemaTx, createProgramNotificationSchemaTx} {
		if err := create(tx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`
		CREATE TABLE missions (id TEXT PRIMARY KEY, data TEXT NOT NULL);
		CREATE TABLE mission_link_index (link_key TEXT PRIMARY KEY, item_id TEXT NOT NULL, mission_id TEXT NOT NULL);
		INSERT INTO meta (key, value) VALUES ('migrated', 'fresh'), ('schema_version', '7');`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := ensureSQLiteAuthorityFence(dir); err != nil {
		t.Fatal(err)
	}
}

const (
	v7MemoryFact    = "验收暗号是蓝杉-472。"
	v7MemorySummary = "旧摘要编号是橙塔-318。"
	v7MemoryHandoff = "上轮交接代号是紫桥-956。"
)

func writeCCMemoryV7(t *testing.T, dir, subID string) {
	t.Helper()
	src := ProxyWorkDir(dir, subID)
	if err := os.MkdirAll(filepath.Join(src, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"memory.md":                 v7MemoryFact,
		"memory/session-summary.md": v7MemorySummary,
		"memory/session-handoff.md": v7MemoryHandoff,
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCCMemoryUpgradeFirstTurnAndRestart(t *testing.T) {
	dir := t.TempDir()
	seedCCMemoryV7(t, dir)
	sub := ccTestSubscription("sub-peer", "测试对话", "user")
	sub.ID = deriveSubscriptionID(sub.Source)
	sub.SendPolicy = dingconfig.SendPolicyApproval
	writeCCMemoryV7(t, dir, sub.ID)

	const selfFact = "私人备忘是云雀-825。"
	self := ccTestSubscription("sub-self", "我自己", "user")
	// 保留旧 ID，覆盖启动时先改订阅 ID、再迁移记忆的路径。
	self.OwnerName = "我"
	selfDir := ProxyWorkDir(dir, self.ID)
	if err := os.MkdirAll(selfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(selfDir, "memory.md"), []byte(selfFact), 0o600); err != nil {
		t.Fatal(err)
	}

	var engine *Engine
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
		_ = engine.InternalIgnore(extractTestItemID(prompt, engine), "无需回复")
		return "已处理"
	}}}}
	agentType := fmt.Sprintf("stub-memory-upgrade-%d", time.Now().UnixNano())
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	stubDWSConfig(t, cfg)
	cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub, self}
	cfg.ApplyDefaults()
	path := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(path, cfg); err != nil {
		t.Fatal(err)
	}

	start := func() *Server {
		t.Helper()
		cfg, err := dingconfig.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		store, err := NewStoreWithSubscriptionCleanup(dir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		e := NewEngine(cfg, store)
		e.SetBatchWindow(20 * time.Millisecond)
		server := mustNewServer(t, path, cfg, e)
		t.Cleanup(server.Close)
		t.Cleanup(func() { drainEngine(e) })
		return server
	}

	server := start()
	engine = server.engine
	cc := mustTakeoverCC(t, engine.Store(), sub.ID)
	if cc.StandID != mustOwnStand(t, server.workspace, sub.ID).ID {
		t.Fatal("upgraded conversation did not go to its own Stand")
	}
	selfCC := mustTakeoverCC(t, engine.Store(), deriveSubscriptionID(self.Source))
	if selfCC.StandID != tree.RootID || selfCC.Folder == "" {
		t.Fatal("self subscription must use a subfolder of the root Stand")
	}
	workDir := func(rule CCRule) string {
		t.Helper()
		path, err := server.workspace.Abs(rule.StandID, rule.Folder)
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	if got := mustReadFile(t, filepath.Join(workDir(selfCC), "MEMORY.md")); !strings.Contains(got, selfFact) || strings.Contains(got, v7MemoryFact) {
		t.Fatal("self subscription must inherit only its own memory")
	}
	work := workDir(cc)
	dest := filepath.Join(work, "MEMORY.md")
	if got := mustReadFile(t, dest); !strings.Contains(got, v7MemoryFact) || strings.Contains(got, selfFact) {
		t.Fatal("peer subscription must inherit only its own memory")
	}
	archive := filepath.Join(work, "memory", "旧版资料")
	for name, text := range map[string]string{"session-summary.md": v7MemorySummary, "session-handoff.md": v7MemoryHandoff} {
		if got := mustReadFile(t, filepath.Join(archive, name)); got != text {
			t.Fatalf("archived %s = %q, want %q", name, got, text)
		}
	}

	peer, _ := engine.rawSubscription(sub.ID)
	engine.EnqueueMessage(peer, testMessage("m1", "验收暗号是什么？"))
	waitFor(t, roundTestTimeout, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusIgnored && item.CCID == cc.ID
	}, "upgraded takeover CC to complete its first round")
	drainEngine(engine)
	if n := agent.promptCount(); n != 1 {
		t.Fatalf("got %d prompts, want a single first turn", n)
	}
	prompt := agent.prompts[0]
	if !strings.Contains(prompt, v7MemoryFact) {
		t.Fatal("first turn missing long-term fact")
	}
	for _, excluded := range []string{v7MemorySummary, v7MemoryHandoff, selfFact} {
		if strings.Contains(prompt, excluded) {
			t.Fatalf("unexpected first-turn context: %q", excluded)
		}
	}
	server.Close()
	if err := engine.Store().Close(); err != nil {
		t.Fatal(err)
	}

	// 用户主动删掉的内容，即使旧订阅仍在也不能在下次启动时重新出现。
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	removed := filepath.Join(archive, "session-handoff.md")
	if err := os.Remove(removed); err != nil {
		t.Fatal(err)
	}
	restarted := start()
	if got := mustTakeoverCC(t, restarted.engine.Store(), sub.ID); got.ID != cc.ID {
		t.Fatalf("takeover CC changed after restart: %s -> %s", cc.ID, got.ID)
	}
	if strings.Contains(mustReadFile(t, dest), v7MemoryFact) {
		t.Fatal("restart resurrected deleted long-term memory")
	}
	if _, err := os.Stat(removed); !os.IsNotExist(err) {
		t.Fatalf("deleted handoff should stay deleted, stat error: %v", err)
	}
	src := ProxyWorkDir(dir, sub.ID)
	if mustReadFile(t, filepath.Join(src, "memory.md")) != v7MemoryFact ||
		mustReadFile(t, filepath.Join(src, "memory", "session-summary.md")) != v7MemorySummary ||
		mustReadFile(t, filepath.Join(src, "memory", "session-handoff.md")) != v7MemoryHandoff {
		t.Fatal("upgrade changed the original subscription memory")
	}
}
