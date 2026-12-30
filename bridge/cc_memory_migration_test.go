package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

func writeCCMemoryFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func importCCMemoryForTest(t *testing.T, dir string, ws tree.Workspace, b ccBinding) error {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	src, err := readSubscriptionMemory(root, b.rule.Source.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if src.empty() {
		return nil
	}
	return importSubscriptionMemory(root, ws, b, src)
}

func TestCCMemoryMigrationTemplates(t *testing.T) {
	sub := ccTestSubscription("sub-test", "例会", "group")
	template := defaultLongTermMemory(sub, time.Unix(0, 0), time.Unix(86400, 0))
	for _, tc := range []struct {
		name, old, current, want string
	}{
		{"empty", " \n", "", ""},
		{"seed", strings.ReplaceAll(template, "\n", "\r\n"), "", ""},
		{"edited_seed", template + "每周五复盘", "", "每周五复盘"},
		{"preserve_existing", "旧版内容", "手动整理的记录", "手动整理的记录"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dir string
			server, _, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
				dir = cfg.Runtime.DataDir
				cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
				writeCCMemoryFile(t, filepath.Join(ProxyWorkDir(dir, sub.ID), "memory.md"), tc.old)
			})
			b, ok := server.engine.activeCCTakeover(sub.ID)
			if !ok {
				t.Fatal("missing takeover CC")
			}
			target := filepath.Join(b.workDir, "MEMORY.md")
			if got := mustReadFile(t, target); got != initialCCMemory(b.rule.Folder) {
				t.Fatal("fresh 4.0 installation imported a subscription file")
			}
			if tc.current != "" {
				writeCCMemoryFile(t, target, tc.current)
			}
			if err := importCCMemoryForTest(t, dir, ws, b); err != nil {
				t.Fatal(err)
			}
			got := mustReadFile(t, target)
			switch {
			case tc.current != "" && got != tc.current:
				t.Fatal("existing memory overwritten")
			case tc.want == "" && got != initialCCMemory(b.rule.Folder):
				t.Fatal("empty source changed the initial memory")
			case !strings.Contains(got, tc.want):
				t.Fatal("edited memory lost")
			}
		})
	}
}

func TestCCMemoryMigrationRetryAfterArchiveFailure(t *testing.T) {
	dir := t.TempDir()
	seedCCMemoryV7(t, dir)
	sub := ccTestSubscription("sub-retry", "重试", "group")
	writeCCMemoryV7(t, dir, sub.ID)
	handoff := filepath.Join(ProxyWorkDir(dir, sub.ID), "memory", "session-handoff.md")
	if err := os.Remove(handoff); err != nil {
		t.Fatal(err)
	}
	// 交接文件指向另一个订阅。读取失败不能发布索引或清除迁移标记。
	other := filepath.Join(ProxyWorkDir(dir, "other"), "memory", "session-handoff.md")
	writeCCMemoryFile(t, other, "另一个对话的交接")
	if err := os.Symlink(other, handoff); err != nil {
		if err := os.Mkdir(handoff, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg, engine := openCCMemoryTest(t, dir, sub)
	store := engine.Store()
	if server, err := NewServer("", cfg, engine); err == nil {
		server.Close()
		t.Fatal("unsafe handoff source accepted")
	}
	if pending, err := store.subscriptionMemoryPending(); err != nil || !pending {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	b, ok := engine.activeCCTakeover(sub.ID)
	if !ok {
		t.Fatal("missing takeover CC")
	}
	archive := filepath.Join(b.workDir, "memory", "旧版资料")
	target := filepath.Join(b.workDir, "MEMORY.md")
	if mustReadFile(t, target) != initialCCMemory(b.rule.Folder) {
		t.Fatal("published memory before validating handoff")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(handoff); err != nil {
		t.Fatal(err)
	}
	writeCCMemoryFile(t, handoff, v7MemoryHandoff)
	// 模拟中断时已复制摘要，重启后应复用同名同内容的文件并补齐交接。
	summary := filepath.Join(archive, "session-summary.md")
	writeCCMemoryFile(t, summary, v7MemorySummary)
	startCCMemoryTest(t, dir, sub)
	if strings.Count(mustReadFile(t, target), v7MemoryFact) != 1 ||
		mustReadFile(t, summary) != v7MemorySummary ||
		mustReadFile(t, filepath.Join(archive, "session-handoff.md")) != v7MemoryHandoff {
		t.Fatal("restart did not complete the migration exactly once")
	}
}

func TestCCMemoryMigrationRejectsLinkedTarget(t *testing.T) {
	sub := ccTestSubscription("sub-a", "同名会话", "group")
	other := ccTestSubscription("sub-b", sub.Name, "group")
	var dir string
	server, _, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		dir = cfg.Runtime.DataDir
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub, other}
		writeCCMemoryV7(t, dir, sub.ID)
	})
	a, ok := server.engine.activeCCTakeover(sub.ID)
	b, found := server.engine.activeCCTakeover(other.ID)
	if !ok || !found || a.workDir == b.workDir {
		t.Fatal("expected two independent work directories")
	}
	dst := filepath.Join(a.workDir, "MEMORY.md")
	victim := filepath.Join(b.workDir, "MEMORY.md")
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, dst); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := importCCMemoryForTest(t, dir, ws, a); err == nil {
		t.Fatal("accepted a link to another conversation")
	}
	if mustReadFile(t, victim) != initialCCMemory(b.rule.Folder) {
		t.Fatal("overwrote memory in a different conversation")
	}
}

func openCCMemoryTest(t *testing.T, dir string, subs ...dingconfig.SubscriptionConfig) (*dingconfig.Config, *Engine) {
	t.Helper()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	stubDWSConfig(t, cfg)
	cfg.Subscriptions = subs
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return cfg, NewEngine(cfg, store)
}

func startCCMemoryTest(t *testing.T, dir string, subs ...dingconfig.SubscriptionConfig) *Engine {
	t.Helper()
	cfg, e := openCCMemoryTest(t, dir, subs...)
	server := mustNewServer(t, "", cfg, e)
	t.Cleanup(server.Close)
	if pending, err := e.Store().subscriptionMemoryPending(); err != nil || pending {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	return e
}

func TestCCMemoryMigrationSkipsSharedSelfFolder(t *testing.T) {
	for _, tc := range []struct{ name, first, second string }{
		{"same", "我自己", "我自己"},
		{"unicode", "Caf\u00e9", "Cafe\u0301"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			a := ccTestSubscription("one", tc.first, "user")
			b := ccTestSubscription("two", tc.second, "user")
			a.OwnerName, b.OwnerName = "本人", "本人"
			// b 没有旧资料，但共享同一目录时也不能迁入 a 的记忆。
			writeCCMemoryV7(t, dir, a.ID)
			seedCCMemoryV7(t, dir)
			e := startCCMemoryTest(t, dir, a, b)
			first, ok := e.activeCCTakeover(a.ID)
			second, found := e.activeCCTakeover(b.ID)
			if !ok || !found || first.stand.ID != tree.RootID || second.stand.ID != tree.RootID {
				t.Fatal("expected two takeovers on the global Stand")
			}
			left, err := os.Stat(first.workDir)
			if err != nil {
				t.Fatal(err)
			}
			right, err := os.Stat(second.workDir)
			if err != nil {
				t.Fatal(err)
			}
			// 组合字符是否等价取决于实际文件系统。
			shared := os.SameFile(left, right)
			if got := mustReadFile(t, filepath.Join(first.workDir, "MEMORY.md")); strings.Contains(got, v7MemoryFact) == shared {
				t.Fatalf("incorrect memory ownership, shared=%v", shared)
			}
			if got := mustReadFile(t, filepath.Join(second.workDir, "MEMORY.md")); strings.Contains(got, v7MemoryFact) {
				t.Fatal("second subscription inherited private memory")
			}
			if _, err := os.Stat(filepath.Join(second.workDir, "memory", "旧版资料")); !os.IsNotExist(err) {
				t.Fatal("second subscription inherited private archives")
			}
		})
	}
}

func TestCCMemoryMigrationIndependentFolders(t *testing.T) {
	dir := t.TempDir()
	// 两个对话有独立的 Stand。显示名转小写后相同，不代表目录共享。
	a := ccTestSubscription("sub-a", "\u0130", "group")
	b := ccTestSubscription("sub-b", "i", "group")
	for _, sub := range []dingconfig.SubscriptionConfig{a, b} {
		writeCCMemoryFile(t, filepath.Join(ProxyWorkDir(dir, sub.ID), "memory.md"), sub.ID)
	}
	seedCCMemoryV7(t, dir)
	e := startCCMemoryTest(t, dir, a, b)
	for _, sub := range []dingconfig.SubscriptionConfig{a, b} {
		binding, ok := e.activeCCTakeover(sub.ID)
		if !ok || !strings.Contains(mustReadFile(t, filepath.Join(binding.workDir, "MEMORY.md")), sub.ID) {
			t.Fatalf("missing independent memory for %s", sub.ID)
		}
	}
}

func TestCCMemoryMigrationSkipsEmptyBrokenCC(t *testing.T) {
	dir := t.TempDir()
	empty := ccTestSubscription("sub-empty", "空订阅", "group")
	template := defaultLongTermMemory(empty, time.Unix(0, 0), time.Unix(86400, 0))
	writeCCMemoryFile(t, filepath.Join(ProxyWorkDir(dir, empty.ID), "memory.md"), template)
	// 人为占住 memory/，让这条空订阅的 CC 无法初始化。
	ws, err := tree.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	stand, _, err := ws.EnsureConversationStand(empty.ID, empty.Name)
	if err != nil {
		t.Fatal(err)
	}
	writeCCMemoryFile(t, filepath.Join(dir, "workspace", stand.Path, empty.Name, "memory"), "占位")

	// 另一条有记忆的订阅与 Stand 指南同名，仍应成功迁移到独立目录。
	peer := ccTestSubscription("sub-peer", "AGENTS.md", "group")
	writeCCMemoryV7(t, dir, peer.ID)
	seedCCMemoryV7(t, dir)
	e := startCCMemoryTest(t, dir, empty, peer)
	if _, ok := e.activeCCTakeover(empty.ID); ok {
		t.Fatal("expected an unavailable takeover CC for the empty subscription")
	}
	b, ok := e.activeCCTakeover(peer.ID)
	if !ok || !strings.HasPrefix(b.rule.Folder, "AGENTS.md-") ||
		!strings.Contains(mustReadFile(t, filepath.Join(b.workDir, "MEMORY.md")), v7MemoryFact) {
		t.Fatal("failed to migrate the other subscription alongside the Stand guide")
	}
}
