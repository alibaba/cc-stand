package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 复刻真实 sandbox（self=墨陌）实测到的不收敛形态：整个实例只授权了一个组织
// dingd8e1123006514592（阿里巴巴），56 条空白单聊都是自动发现的私聊——带
// conversation_id 与 target_open_id，但 target 为空。fake dws 固定返回单组织、
// 单聊探测不可判定（无摄取证据），逼出「默认钉主组织」分支。
func writeSingleOrgFakeDWS(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"chat message list-direct"*)
    echo 'probe unavailable' >&2
    exit 1
    ;;
  *)
    echo '{"success":true,"primaryProfile":"dingd8e1123006514592","currentProfile":"dingd8e1123006514592","profiles":[{"corpId":"dingd8e1123006514592","corpName":"阿里巴巴","status":"active"}]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func newSingleOrgServer(t *testing.T, subs ...dingconfig.SubscriptionConfig) *Server {
	t.Helper()
	dir := t.TempDir()
	bin := writeSingleOrgFakeDWS(t, dir)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = subs
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	engine := NewEngine(cfg, store)
	return mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
}

// emptyTargetBlankDM 是真实 56 条空白单聊的最小形态：target 为空、带唯一
// conversation_id 与 open_id。
func emptyTargetBlankDM(id, cid, openID string) dingconfig.SubscriptionConfig {
	return dingconfig.SubscriptionConfig{
		ID:       id,
		Name:     id,
		Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{
			Type:           "user",
			Target:         "",
			TargetOpenID:   openID,
			ConversationID: cid,
		},
	}
}

// TestStockMigrationBindsEmptyTargetDistinctConversations 是本次实锤的核心
// harness。v2.5.4 的 applyProfileRepairs 路由冲突守卫以 Source.Target 作唯一键：
// 56 条空白单聊 target 全为空、又都钉同一个组织，于是彼此（以及一条同样空 target
// 的已绑定订阅）都被判成「同一路由」，全部被 conflict 守卫拦下——org_bound=0，
// 反复点「刷新连接」永远不收敛。守卫必须改用真实会话身份（cid > open_id > target）
// 作唯一键：会话各不相同就不该互斥。
func TestStockMigrationBindsEmptyTargetDistinctConversations(t *testing.T) {
	const n = 56
	subs := make([]dingconfig.SubscriptionConfig, 0, n+1)
	// 一条同样空 target、已绑定到唯一组织的订阅：修复前它会成为压垮第 1 条的冲突锚。
	subs = append(subs, dingconfig.SubscriptionConfig{
		ID:       "sub-bound-anchor",
		Name:     "已绑定锚",
		Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{
			Type:           "user",
			Target:         "",
			TargetOpenID:   "oid-anchor",
			ConversationID: "cid-anchor",
			Profile:        "dingd8e1123006514592",
		},
	})
	for i := 0; i < n; i++ {
		subs = append(subs, emptyTargetBlankDM(fmt.Sprintf("sub-blank-%02d", i), fmt.Sprintf("cid-%02d", i), fmt.Sprintf("oid-%02d", i)))
	}

	server := newSingleOrgServer(t, subs...)
	// 启动期自动 profile 修复与一键修复都走 applyProfileRepairs；不论哪条路径先
	// 命中，终局必须收敛，故只断言最终配置态。
	_ = server.runUnifiedSubscriptionRepair(context.Background(), nil, true)

	// 启动期会把 legacy ID 迁移成派生 ID，故按稳定的 conversation_id 断言。
	live := server.engine.Config().Subscriptions
	profileByCID := make(map[string]string, len(live))
	blank := 0
	for _, s := range live {
		if s.Source.Type != "user" {
			continue
		}
		if strings.TrimSpace(s.Source.Profile) == "" {
			blank++
			continue
		}
		profileByCID[s.Source.ConversationID] = s.Source.Profile
	}
	if blank != 0 {
		t.Fatalf("blank user subs after one_click = %d, want 0（不得复现空白）", blank)
	}
	for i := 0; i < n; i++ {
		cid := fmt.Sprintf("cid-%02d", i)
		if profileByCID[cid] != "dingd8e1123006514592" {
			t.Fatalf("conversation %s profile = %q, want dingd8e1123006514592（会话各异的空白单聊必须各自绑定）", cid, profileByCID[cid])
		}
	}
}

// TestApplyProfileRepairsStillBlocksSameConversationDuplicate 守住守卫的真实意图：
// 改用会话身份作键后，指向同一会话（cid 相同）的两条空白单聊仍不得都绑定，否则
// 会制造重复路由。
func TestApplyProfileRepairsStillBlocksSameConversationDuplicate(t *testing.T) {
	a := emptyTargetBlankDM("sub-dup-a", "cid-same", "oid-a")
	b := emptyTargetBlankDM("sub-dup-b", "cid-same", "oid-b")
	server := newSingleOrgServer(t, a, b)

	server.runUnifiedSubscriptionRepair(context.Background(), nil, true)
	// 同 cid 的两条不得都留下绑定：守卫拦下或启动期合并，最终该会话只剩一条绑定。
	boundSameCID := 0
	for _, s := range server.engine.Config().Subscriptions {
		if s.Source.ConversationID == "cid-same" && strings.TrimSpace(s.Source.Profile) != "" {
			boundSameCID++
		}
	}
	if boundSameCID != 1 {
		t.Fatalf("bound subs for cid-same = %d, want 1（同会话不得产生重复绑定路由）", boundSameCID)
	}
}
