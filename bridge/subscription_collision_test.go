package bridge

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 覆盖 issue #692954（确定性 ID 碰撞导致启动 fail-closed）与
// issue #696057（config 加载缺路由身份唯一性校验）。

func writeFakeDWSProfileBin(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// TestServerMigrationCollisionSkipsOnlyConflictingSubscription 复现 target
// conflict 场景：一条带 profile 的群订阅保留无 profile 旧 ID（既有先例），
// 另一条同群无 profile 旧 ID 订阅派生出同一确定性 ID。启动必须成功，
// 冲突订阅保留旧 ID 被跳过，其余订阅照常迁移。
func TestServerMigrationCollisionSkipsOnlyConflictingSubscription(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeDWSProfileBin(t, dir)
	keeperSource := dingconfig.SourceConfig{Type: "group", Target: "cid-shared"}
	keeperID := deriveSubscriptionID(keeperSource)
	reboundSource := keeperSource
	reboundSource.Profile = "corp-secondary"
	collisionOldID := "sub-legacy-collision"
	normalSource := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"}
	normalOldID := "sub-legacy-normal"
	// D1 启动修复先于 ID 迁移运行：单聊空 profile 订阅无会话证据时钉到当前
	// primary（fake dws 报 corp-primary），迁移 ID 按显式 profile 派生。
	// 群订阅启动期不探测，保留组（keeper/冲突）行为不受影响。
	pinnedNormalSource := normalSource
	pinnedNormalSource.Profile = "corp-primary"
	normalNewID := deriveSubscriptionID(pinnedNormalSource)
	if keeperID == normalNewID {
		t.Fatal("test setup requires distinct derived IDs")
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: keeperID, Name: "保留群", Platform: "dingtalkdws", Source: reboundSource, TriggerScope: "none", SendPolicy: dingconfig.SendPolicyApproval},
		{ID: collisionOldID, Name: "冲突订阅", Platform: "dingtalkdws", Source: keeperSource, TriggerScope: "none", SendPolicy: dingconfig.SendPolicyApproval},
		{ID: normalOldID, Name: "正常订阅", Platform: "dingtalkdws", Source: normalSource, TriggerScope: "none", SendPolicy: dingconfig.SendPolicyApproval},
	}
	cfg.ApplyDefaults()
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSession(sessionKey(keeperID, "proxy"), "session-keeper"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSession(sessionKey(collisionOldID, "proxy"), "session-collision"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSession(sessionKey(normalOldID, "proxy"), "session-normal"); err != nil {
		t.Fatal(err)
	}

	server, err := NewServer(configPath, cfg, NewEngine(cfg, store))
	if err != nil {
		t.Fatalf("startup must not fail on subscription ID collision: %v", err)
	}
	defer server.Close()

	if got := cfg.Subscriptions[0].ID; got != keeperID {
		t.Fatalf("keeper subscription ID = %q, want %q", got, keeperID)
	}
	if got := cfg.Subscriptions[1].ID; got != collisionOldID {
		t.Fatalf("conflicting subscription ID = %q, want kept old ID %q", got, collisionOldID)
	}
	if got := cfg.Subscriptions[2].ID; got != normalNewID {
		t.Fatalf("normal subscription ID = %q, want migrated %q", got, normalNewID)
	}

	persisted, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := persisted.Subscriptions[1].ID; got != collisionOldID {
		t.Fatalf("persisted conflicting subscription ID = %q, want kept old ID %q", got, collisionOldID)
	}
	if got := persisted.Subscriptions[2].ID; got != normalNewID {
		t.Fatalf("persisted normal subscription ID = %q, want migrated %q", got, normalNewID)
	}

	if got := store.Session(sessionKey(keeperID, "proxy")); got != "session-keeper" {
		t.Fatalf("keeper proxy session = %q", got)
	}
	if got := store.Session(sessionKey(collisionOldID, "proxy")); got != "session-collision" {
		t.Fatalf("conflicting proxy session = %q, want kept under old ID", got)
	}
	if got := store.Session(sessionKey(normalNewID, "proxy")); got != "session-normal" {
		t.Fatalf("migrated proxy session = %q", got)
	}
	if got := store.Session(sessionKey(normalOldID, "proxy")); got != "" {
		t.Fatalf("old proxy session not moved = %q", got)
	}
}

// TestServerMergesDuplicateRoutingSubscriptionsAtLoad 覆盖 config 加载收敛：
// 路由身份完全相同的两条订阅，保留第一条、合并后一条并持久化，启动成功。
func TestServerMergesDuplicateRoutingSubscriptionsAtLoad(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeDWSProfileBin(t, dir)
	source := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1", Profile: "corp-primary"}
	newID := deriveSubscriptionID(source)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "sub-dup-1", Name: "第一条", Platform: "dingtalkdws", Source: source, TriggerScope: "none", SendPolicy: dingconfig.SendPolicyApproval},
		{ID: "sub-dup-2", Name: "第二条", Platform: "dingtalkdws", Source: source, TriggerScope: "none", SendPolicy: dingconfig.SendPolicyApproval},
	}
	cfg.ApplyDefaults()
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSession(sessionKey("sub-dup-1", "proxy"), "session-first"); err != nil {
		t.Fatal(err)
	}

	server, err := NewServer(configPath, cfg, NewEngine(cfg, store))
	if err != nil {
		t.Fatalf("startup must not fail on duplicate routing identity: %v", err)
	}
	defer server.Close()

	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions = %d, want duplicate merged into one", len(cfg.Subscriptions))
	}
	if !cfg.Subscriptions[0].IsEnabled() {
		t.Fatal("first subscription was disabled, want kept")
	}
	if got := cfg.Subscriptions[0].ID; got != newID {
		t.Fatalf("kept subscription ID = %q, want migrated %q", got, newID)
	}

	persisted, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted.Subscriptions) != 1 {
		t.Fatalf("persisted subscriptions = %d, want duplicate merged into one", len(persisted.Subscriptions))
	}
	if !persisted.Subscriptions[0].IsEnabled() {
		t.Fatal("persisted first subscription disabled, want kept enabled")
	}
	if got := store.Session(sessionKey(newID, "proxy")); got != "session-first" {
		t.Fatalf("kept subscription proxy session = %q", got)
	}
}

// TestServerKeepsEnabledDuplicateWhenEarlierOneDisabled 覆盖查重边界：
// 首条重复订阅已被手动禁用时，不能把启用中的第二条也禁掉。
func TestServerKeepsEnabledDuplicateWhenEarlierOneDisabled(t *testing.T) {
	dir := t.TempDir()
	source := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"}
	disabled := false
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "sub-dup-off", Name: "已禁用", Platform: "dingtalkdws", Source: source, Enabled: &disabled, TriggerScope: "none", SendPolicy: dingconfig.SendPolicyApproval},
		{ID: "sub-dup-on", Name: "启用中", Platform: "dingtalkdws", Source: source, TriggerScope: "none", SendPolicy: dingconfig.SendPolicyApproval},
	}
	cfg.ApplyDefaults()
	configPath := filepath.Join(dir, "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	server, err := NewServer(configPath, cfg, NewEngine(cfg, store))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	if cfg.Subscriptions[0].IsEnabled() {
		t.Fatal("manually disabled subscription was re-enabled")
	}
	if !cfg.Subscriptions[1].IsEnabled() {
		t.Fatal("enabled duplicate was disabled although the earlier one is already disabled")
	}
	if got := cfg.Subscriptions[1].ID; got != deriveSubscriptionID(source) {
		t.Fatalf("enabled duplicate ID = %q, want migrated deterministic ID", got)
	}
}
