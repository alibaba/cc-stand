package bridge

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 自订阅持久化的重复 ID 回归（v2.6.5 现场事故）。
//
// 不变量：config.yaml 里任何时刻都不得出现两条同 ID 的订阅。Load 会因
// `duplicate subscription id` 拒绝整份配置，后果是轮询每轮在配置装载阶段失败
// （succeeded_at 恒为零）、重启拒启，所有钉钉订阅停止摄取。
//
// 触发形状是真实的：v2.5.3 之前创建的自订阅带「无组织段」的 pre-profile ID，
// 之后被修复引擎钉到显式组织但保留 ID（docs/stock-blank-subscription-migration-design.md）。
// 组织 discovery 不可用时 selfProfile 为空，严格的 profile 闸会把这条订阅跳过，
// 再新建一条空白 profile 自订阅——两者派生出同一个 ID。

// selfDupFixture 造一台带 fake DWS 的引擎：fake dws 的 get-self 固定应答
// owner / owner-open；profileListJSON 为空表示组织发现不可用（selfProfile 为空）。
func selfDupFixture(t *testing.T, profileListJSON string, subs ...dingconfig.SubscriptionConfig) (*Engine, *dingconfig.Config, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	writeConfigFakeDWS(t, bin, "", profileListJSON)

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	platformCfg := cfg.Platforms["dingtalkdws"]
	platformCfg.Options = map[string]any{"dws_bin": bin, "discover_profiles": true}
	cfg.Platforms["dingtalkdws"] = platformCfg
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Subscriptions = subs
	cfg.ApplyDefaults()

	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{Name: "Test owner", Nick: "Owner", UserID: "owner", OpenID: "owner-open"})
	return engine, cfg, filepath.Join(dir, "config.yaml")
}

// selfDupLegacyID 是 pre-profile 时代的自订阅确定性 ID。
func selfDupLegacyID() string {
	return deriveSubscriptionID(dingconfig.SourceConfig{Type: "user", TargetOpenID: "owner-open"})
}

func assertNoDuplicateSubscriptionIDs(t *testing.T, subs []dingconfig.SubscriptionConfig) {
	t.Helper()
	seen := map[string]int{}
	for _, sub := range subs {
		seen[sub.ID]++
		if seen[sub.ID] > 1 {
			t.Fatalf("subscription id %q written %d times: %#v", sub.ID, seen[sub.ID], subs)
		}
	}
}

// TestEnsureSelfSubscriptionReusesLegacyIDProfileBoundSelf 是事故原样：单条带
// conversation_id + 显式 profile 的自订阅，ID 是 pre-profile 派生的，组织发现不可用。
// 修复前它会再追加一条同 ID 的自订阅，落盘的 config.yaml 下次启动直接装载失败。
func TestEnsureSelfSubscriptionReusesLegacyIDProfileBoundSelf(t *testing.T) {
	boundSource := dingconfig.SourceConfig{
		Type:           "user",
		Target:         "owner",
		TargetOpenID:   "owner-open",
		ConversationID: "cid-self",
		Profile:        "corp-primary",
	}
	legacyID := selfDupLegacyID()
	if deriveSubscriptionID(boundSource) == legacyID {
		t.Fatal("fixture assumes profile-inclusive derivation differs from the legacy ID")
	}
	engine, cfg, configPath := selfDupFixture(t, "", dingconfig.SubscriptionConfig{
		ID:        legacyID,
		Name:      "我(Owner)",
		OwnerName: "Owner",
		Platform:  "dingtalkdws",
		Source:    boundSource,
	})

	engine.EnsureSelfSubscription(configPath)

	assertNoDuplicateSubscriptionIDs(t, cfg.Subscriptions)
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions = %d, want the legacy self subscription reused, not duplicated: %#v",
			len(cfg.Subscriptions), cfg.Subscriptions)
	}
	if cfg.Subscriptions[0].ID != legacyID {
		t.Fatalf("subscription ID = %q, want pre-profile ID %q preserved (inbox/memory key on it)",
			cfg.Subscriptions[0].ID, legacyID)
	}
	// 认亲只改名：profile 是路由身份，discovery 不可用时不能改写。
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("self profile = %q, want the repaired explicit binding untouched", got)
	}
	if got := cfg.Subscriptions[0].Source.ConversationID; got != "cid-self" {
		t.Fatalf("self conversation_id = %q, want cid-self preserved", got)
	}
	// 落盘必须仍然可装载：这是事故里真正致命的一步。
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("config not persisted: %v", err)
	}
	reloaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("reload persisted config: %v", err)
	}
	if len(reloaded.Subscriptions) != 1 || reloaded.Subscriptions[0].ID != legacyID {
		t.Fatalf("persisted subscriptions = %#v, want the single reused self subscription", reloaded.Subscriptions)
	}
}

// TestEnsureSelfSubscriptionConvergesAfterSecondStart 覆盖现场的第二次启动：
// 上一轮已经落盘了正确的自订阅，重启不得再改订阅集合，也不得再写一次配置。
func TestEnsureSelfSubscriptionConvergesAfterSecondStart(t *testing.T) {
	boundSource := dingconfig.SourceConfig{
		Type:           "user",
		Target:         "owner",
		TargetOpenID:   "owner-open",
		ConversationID: "cid-self",
		Profile:        "corp-primary",
	}
	engine, cfg, configPath := selfDupFixture(t, "", dingconfig.SubscriptionConfig{
		ID:        selfDupLegacyID(),
		Name:      "我(Test owner·Owner)",
		OwnerName: "Owner",
		Platform:  "dingtalkdws",
		Source:    boundSource,
	})

	if changed := engine.EnsureSelfSubscription(configPath); changed {
		t.Fatalf("EnsureSelfSubscription changed = true on an already-converged self subscription: %#v", cfg.Subscriptions)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions = %d, want 1: %#v", len(cfg.Subscriptions), cfg.Subscriptions)
	}
	// 不变量 6：收敛时零写盘，不只是「返回 false」。
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("converged self subscription still rewrote config.yaml (err=%v)", err)
	}
}

// TestEnsureSelfSubscriptionStillMaterializesPrimarySelfWhenDiscoveryWorks 保证
// 修复没有动 v2.5.3 的「自订阅物化到当前主组织」不变量：组织发现可用、已有条目钉在
// 另一个组织时，仍然新建主组织自订阅，两条 ID 不冲突。
func TestEnsureSelfSubscriptionStillMaterializesPrimarySelfWhenDiscoveryWorks(t *testing.T) {
	boundSource := dingconfig.SourceConfig{
		Type:         "user",
		Target:       "owner",
		TargetOpenID: "owner-open",
		Profile:      "corp-secondary",
	}
	engine, cfg, configPath := selfDupFixture(t,
		`{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"Primary","status":"active"},{"corpId":"corp-secondary","corpName":"Secondary","status":"active"}]}`,
		dingconfig.SubscriptionConfig{
			ID:       deriveSubscriptionID(boundSource),
			Name:     "外部组织同工号同事",
			Platform: "dingtalkdws",
			Source:   boundSource,
		})

	if changed := engine.EnsureSelfSubscription(configPath); !changed {
		t.Fatal("EnsureSelfSubscription changed = false, want a materialized primary self subscription")
	}
	assertNoDuplicateSubscriptionIDs(t, cfg.Subscriptions)
	if len(cfg.Subscriptions) != 2 {
		t.Fatalf("subscriptions = %d, want primary self plus untouched secondary: %#v", len(cfg.Subscriptions), cfg.Subscriptions)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("primary self profile = %q, want corp-primary", got)
	}
	if got := cfg.Subscriptions[0].OwnerName; got != "Owner" {
		t.Fatalf("self owner_name = %q, want Owner", got)
	}
	if got := cfg.Subscriptions[1].Name; got != "外部组织同工号同事" {
		t.Fatalf("secondary subscription was mutated: name = %q", got)
	}
	if _, err := dingconfig.Load(configPath); err != nil {
		t.Fatalf("reload persisted config: %v", err)
	}
}

// TestEnsureSelfSubscriptionDoesNotAdoptSameUserIDPeerWhenDiscoveryUnavailable 是
// 兜底认亲的反例：组织发现不可用时，只靠「工号相同」不能把外部组织的同事改名
// 置顶成「我自己」。open id 不重叠且没有自订阅标记时，仍旧走新建（空白 profile
// 的 legacy 行为），同事条目零扰动。
func TestEnsureSelfSubscriptionDoesNotAdoptSameUserIDPeerWhenDiscoveryUnavailable(t *testing.T) {
	peerSource := dingconfig.SourceConfig{
		Type:         "user",
		Target:       "owner", // 与本人同 user-id（工号），但是另一个人
		TargetOpenID: "other-open",
		Profile:      "corp-secondary",
	}
	engine, cfg, configPath := selfDupFixture(t, "", dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(peerSource),
		Name:     "外部组织同工号同事",
		Platform: "dingtalkdws",
		Source:   peerSource,
	})

	if changed := engine.EnsureSelfSubscription(configPath); !changed {
		t.Fatal("EnsureSelfSubscription changed = false, want the peer subscription kept and a self entry created")
	}
	assertNoDuplicateSubscriptionIDs(t, cfg.Subscriptions)
	if len(cfg.Subscriptions) != 2 {
		t.Fatalf("subscriptions = %d, want self plus untouched peer: %#v", len(cfg.Subscriptions), cfg.Subscriptions)
	}
	peer := cfg.Subscriptions[1]
	if peer.Name != "外部组织同工号同事" || peer.OwnerName != "" || peer.Source.Profile != "corp-secondary" {
		t.Fatalf("peer subscription mutated during adoption: %#v", peer)
	}
	if _, err := dingconfig.Load(configPath); err != nil {
		t.Fatalf("reload persisted config: %v", err)
	}
}

// TestEnsureSelfSubscriptionNeverAdoptsForeignOpenIDPeer 钉住评审指出的错绑：
// 工号与本人相同、但 target_open_id 是别人的条目，在严格档里既不能被改名置顶，
// 也不能被把 target_open_id 改写成本人 open id。这里覆盖两种 profile：
// 空白 profile（旧版兼容形状）和已经对上当前主组织的 profile —— 后者连
// discovery 正常时都会错绑，比只在 discovery 不可用时更危险。
func TestEnsureSelfSubscriptionNeverAdoptsForeignOpenIDPeer(t *testing.T) {
	cases := []struct {
		name            string
		profileListJSON string
		peerProfile     string
	}{{
		name:            "discovery unavailable",
		profileListJSON: "",
		peerProfile:     "",
	}, {
		name:            "discovery primary matches peer profile",
		profileListJSON: `{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"Primary","status":"active"}]}`,
		peerProfile:     "corp-primary",
	}}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			peerSource := dingconfig.SourceConfig{
				Type:           "user",
				Target:         "owner", // 与本人同 user-id（工号）
				TargetOpenID:   "other-open",
				ConversationID: "cid-peer",
				Profile:        tc.peerProfile,
			}
			engine, cfg, configPath := selfDupFixture(t, tc.profileListJSON, dingconfig.SubscriptionConfig{
				ID:       deriveSubscriptionID(peerSource),
				Name:     "外部同工号同事",
				Platform: "dingtalkdws",
				Source:   peerSource,
			})

			engine.EnsureSelfSubscription(configPath)

			assertNoDuplicateSubscriptionIDs(t, cfg.Subscriptions)
			peer := cfg.Subscriptions[len(cfg.Subscriptions)-1]
			if peer.Name != "外部同工号同事" {
				t.Fatalf("peer renamed to %q, want it untouched", peer.Name)
			}
			if peer.OwnerName != "" {
				t.Fatalf("peer got the self marker owner_name=%q", peer.OwnerName)
			}
			if peer.Source.TargetOpenID != "other-open" {
				t.Fatalf("peer target_open_id rewritten to %q, want other-open preserved", peer.Source.TargetOpenID)
			}
			if len(cfg.Subscriptions) != 2 {
				t.Fatalf("subscriptions = %d, want a separate self entry created: %#v", len(cfg.Subscriptions), cfg.Subscriptions)
			}
			if _, err := dingconfig.Load(configPath); err != nil {
				t.Fatalf("reload persisted config: %v", err)
			}
		})
	}
}

// TestEnsureSelfSubscriptionStillRepairsLegacyUserIDInOpenIDField 是上一条的反方向
// 守卫：旧版把 userId 误写进 target_open_id（Target 为空）是自订阅自己的形状，
// 不能被「外来 open id」拦下来 —— 否则就丢掉了纠形能力，还会多建一条孪生。
func TestEnsureSelfSubscriptionStillRepairsLegacyUserIDInOpenIDField(t *testing.T) {
	legacySource := dingconfig.SourceConfig{Type: "user", TargetOpenID: "owner"}
	engine, cfg, configPath := selfDupFixture(t, "", dingconfig.SubscriptionConfig{
		ID:        deriveSubscriptionID(legacySource),
		Name:      "我(Owner)",
		OwnerName: "Owner",
		Platform:  "dingtalkdws",
		Source:    legacySource,
	})

	engine.EnsureSelfSubscription(configPath)

	assertNoDuplicateSubscriptionIDs(t, cfg.Subscriptions)
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions = %d, want the legacy self subscription repaired in place: %#v",
			len(cfg.Subscriptions), cfg.Subscriptions)
	}
	got := cfg.Subscriptions[0].Source
	if got.Target != "owner" || got.TargetOpenID != "owner-open" {
		t.Fatalf("legacy source not repaired: target=%q target_open_id=%q, want owner / owner-open",
			got.Target, got.TargetOpenID)
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("repaired self subscription not persisted: %v", err)
	}
}

// TestEnsureSelfSubscriptionRefusesToOverwriteForeignIDHolder 覆盖最后一道闸：
// 候选 ID 已被一条认不出是「我自己」的订阅占用（手改过 ID、历史脏数据）。这时
// 宁可不建自订阅，也绝不写出重复 ID；那条订阅本身也不许被改名。
func TestEnsureSelfSubscriptionRefusesToOverwriteForeignIDHolder(t *testing.T) {
	engine, cfg, configPath := selfDupFixture(t, "", dingconfig.SubscriptionConfig{
		ID:       selfDupLegacyID(),
		Name:     "同名 ID 的同事",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "user", Target: "someone-else", ConversationID: "cid-other"},
	})

	if changed := engine.EnsureSelfSubscription(configPath); changed {
		t.Fatalf("EnsureSelfSubscription changed = true, want the colliding creation refused: %#v", cfg.Subscriptions)
	}
	assertNoDuplicateSubscriptionIDs(t, cfg.Subscriptions)
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions = %d, want the foreign holder alone: %#v", len(cfg.Subscriptions), cfg.Subscriptions)
	}
	if got := cfg.Subscriptions[0].Name; got != "同名 ID 的同事" {
		t.Fatalf("foreign holder renamed to %q, want it untouched", got)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("config written after a refused creation (err=%v), want no write at all", err)
	}
}
