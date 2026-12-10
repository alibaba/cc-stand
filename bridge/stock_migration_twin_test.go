package bridge

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// userTwinPair 造一对路由到同一个人（同 Source.Target+TargetOpenID）的订阅：
// 一条空 profile 且无 conversation_id（legacy 存量），一条已显式绑定到 primary
// 且带 conversation_id（auto-discovery 后来学到 cid 的那条）。
//
// v2.5.3 死角：两者派生出不同 ID（deriveSubscriptionID 含 profile，#692954），
// 且 subscriptionConversationKey 一个按 target+open_id、另一个按 cid → 落到不同
// merge 组 → MergeDuplicateConversationSubscriptions 看不见这对，永不合并；但
// applyProfileRepairs 的 conflict 守卫只比 Target+profile → 看得见、永远放弃给
// 空白改绑（同 target 已被显式孪生占用）。合并清不掉、一键也绑不上 → 永久 skip，
// 且 summary.Status 仍报 completed（鸵鸟假成功）。这是刘新顺 84 条空白单聊
// 一键修复后仍不收敛、计数 90~92 不降、订阅 257→260 只增的根因。
//
// v2.5.4 修复：带 cid 的单聊额外登记到 person 键（target+open_id），legacy 空白
// 孪生与显式孪生在合并阶段相遇，经 profile 证据判定（孪生显式 profile == 空白方
// 隐式 primary）折叠成一条——空白在 conflict 守卫触发前就已被合并消灭。
func userTwinPair(idx int) (blank, bound dingconfig.SubscriptionConfig) {
	target := fmt.Sprintf("user-%d", idx)
	openID := fmt.Sprintf("open-%d", idx)
	cid := fmt.Sprintf("cid-user-%d", idx)
	blankSource := dingconfig.SourceConfig{Type: "user", Target: target, TargetOpenID: openID}
	boundSource := dingconfig.SourceConfig{Type: "user", Target: target, TargetOpenID: openID, Profile: "corp-primary", ConversationID: cid}
	blank = dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(blankSource),
		Name:     fmt.Sprintf("空白同事%d", idx),
		Platform: "dingtalkdws",
		Source:   blankSource,
	}
	bound = dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(boundSource),
		Name:     fmt.Sprintf("已绑定孪生%d", idx),
		Platform: "dingtalkdws",
		Source:   boundSource,
	}
	return blank, bound
}

// countBlankUserSubs 统计 live 配置里仍为空 profile 的单聊数量。
func countBlankUserSubs(cfg *dingconfig.Config) int {
	n := 0
	for i := range cfg.Subscriptions {
		if cfg.Subscriptions[i].Source.Type == "user" && cfg.Subscriptions[i].Source.Profile == "" {
			n++
		}
	}
	return n
}

// TestStockMigrationUserTwinsConvergeViaMerge 验证 v2.5.4 端到端收敛：84 对
// cid-mismatched 孪生（空白无 cid + 已绑定 primary 带 cid），启动期合并把每对
// 折叠成一条显式订阅，84 条空白一次性清零；随后 one_click 刷新连接时预览里已无
// 空白可固化（OrgBound=0 是「无事可做」的诚实零，而非 v2.5.3「承诺 84 却交付 0」
// 的假成功零），空白不再复现。
func TestStockMigrationUserTwinsConvergeViaMerge(t *testing.T) {
	const pairs = 84
	subs := make([]dingconfig.SubscriptionConfig, 0, pairs*2)
	for i := 0; i < pairs; i++ {
		blank, bound := userTwinPair(i)
		if blank.ID == bound.ID {
			t.Fatalf("twin IDs collide at %d: %q", i, blank.ID)
		}
		subs = append(subs, blank, bound)
	}
	// newServer 构造即跑启动期合并（server.go:187，trigger=startup）——v2.5.4 的
	// 修复让 84 对 cid-mismatched 孪生在服务启动瞬间折叠成 84 条显式订阅，空白清零，
	// 用户无需点任何按钮（刘新顺重启后 91 条空白会自动收敛到个位数）。
	server, cfg := newStockMigrationServer(t, subs...)

	// 收敛：只剩 84 条显式订阅，空白清零，全部 corp-primary。
	if len(cfg.Subscriptions) != pairs {
		t.Fatalf("post-startup subs = %d, want %d (孪生应在启动合并时折叠)", len(cfg.Subscriptions), pairs)
	}
	if got := countBlankUserSubs(cfg); got != 0 {
		t.Fatalf("post-startup blank user subs = %d, want 0 (孪生空白已被折叠消灭)", got)
	}
	for i := range cfg.Subscriptions {
		if cfg.Subscriptions[i].Source.Profile != "corp-primary" {
			t.Fatalf("post-startup sub %d profile = %q, want corp-primary", i, cfg.Subscriptions[i].Source.Profile)
		}
	}

	// 启动合并幂等：再跑一次不增不减（不会反复增删订阅）。
	again, err := server.engine.MergeDuplicateConversationSubscriptions(context.Background(), "startup")
	if err != nil {
		t.Fatalf("second MergeDuplicateConversationSubscriptions() error = %v", err)
	}
	if again != 0 || len(cfg.Subscriptions) != pairs || countBlankUserSubs(cfg) != 0 {
		t.Fatalf("second merge = %d, subs = %d, blanks = %d, want stable 0/%d/0", again, len(cfg.Subscriptions), countBlankUserSubs(cfg), pairs)
	}

	// one_click 刷新连接：预览里已无空白可固化，OrgBound=0 是诚实的「无事可做」，
	// 且不会凭空造回空白。
	summary := server.runUnifiedSubscriptionRepair(context.Background(), nil, true)
	if summary.OrgBound != 0 {
		t.Fatalf("OrgBound = %d, want 0 (没有空白剩下可绑定)", summary.OrgBound)
	}
	if summary.StockMigration != nil && len(summary.StockMigration.Entries) != 0 {
		t.Fatalf("preview entries = %d, want 0 (孪生已合并，无空白进预览)", len(summary.StockMigration.Entries))
	}
	if got := countBlankUserSubs(cfg); got != 0 {
		t.Fatalf("blank user subs after one_click = %d, want 0 (不得复现空白)", got)
	}
}

// TestStockMigrationUserNoTwinConverges 是对照组：没有已绑定孪生时，同一条
// 空白单聊 one_click 能正常绑上（OrgBound=1），证明 conflict 守卫才是 bulk
// 不收敛的充要条件，而不是 one_click 链路本身坏了。
func TestStockMigrationUserNoTwinConverges(t *testing.T) {
	blank, _ := userTwinPair(0)
	server, cfg := newStockMigrationServer(t, blank)

	idx := -1
	for i := range cfg.Subscriptions {
		if cfg.Subscriptions[i].ID == blank.ID {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("blank sub %q not found in live config", blank.ID)
	}

	summary := server.runUnifiedSubscriptionRepair(context.Background(), nil, true)
	if summary.OrgBound != 1 {
		t.Fatalf("OrgBound = %d, want 1 (no twin → conflict guard does not fire)", summary.OrgBound)
	}
	if got := cfg.Subscriptions[idx].Source.Profile; got != "corp-primary" {
		t.Fatalf("blank profile = %q, want corp-primary", got)
	}
}

// guardConflictPair 造一对 #1 合并折叠不掉、但 conflict 守卫拦得住的残留：两条
// 单聊同 Source.Target、不同 TargetOpenID、都无 conversation_id，一条空白一条已
// 绑定 corp-primary。person 键（target+open_id）因 open_id 不同分到两组 → 启动
// 合并不折叠；守卫只比 Target+profile → 空白那条一键绑定时被已绑定孪生占用同
// target+corp-primary 拦下，永久 skipped 且仍空白。v2.5.3 把它丢弃 → 弹窗假报
// 「没有需要修复的问题」；v2.5.4 经 stockMigrationSkippedStillBlank 诚实进
// manual_required。
func guardConflictPair() (blank, bound dingconfig.SubscriptionConfig) {
	blankSource := dingconfig.SourceConfig{Type: "user", Target: "user-9", TargetOpenID: "open-blank"}
	boundSource := dingconfig.SourceConfig{Type: "user", Target: "user-9", TargetOpenID: "open-bound", Profile: "corp-primary"}
	blank = dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(blankSource),
		Name:     "空白守卫冲突",
		Platform: "dingtalkdws",
		Source:   blankSource,
	}
	bound = dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(boundSource),
		Name:     "已绑定同target",
		Platform: "dingtalkdws",
		Source:   boundSource,
	}
	return blank, bound
}

// findLiveSub 按谓词在 live 配置里找唯一订阅，找不到或找到多条都 fail。
func findLiveSub(t *testing.T, cfg *dingconfig.Config, desc string, match func(dingconfig.SubscriptionConfig) bool) dingconfig.SubscriptionConfig {
	t.Helper()
	var found *dingconfig.SubscriptionConfig
	for i := range cfg.Subscriptions {
		if match(cfg.Subscriptions[i]) {
			if found != nil {
				t.Fatalf("expected exactly one %s, got multiple", desc)
			}
			found = &cfg.Subscriptions[i]
		}
	}
	if found == nil {
		t.Fatalf("no %s found in live config", desc)
	}
	return *found
}

// TestStockMigrationSkippedStillBlankSurfacesManual 验证 #2 诚实上报：conflict
// 守卫拦下、一键固化后仍空白的 skipped 订阅必须进 manual_required，OrgBound 报
// 诚实的 0，空白订阅不被静默丢弃（仍在 live 配置里、仍空白，等下一轮或人工）。
func TestStockMigrationSkippedStillBlankSurfacesManual(t *testing.T) {
	blank, bound := guardConflictPair()
	if blank.ID == bound.ID {
		t.Fatalf("guard-conflict IDs collide: %q", blank.ID)
	}
	server, cfg := newStockMigrationServer(t, blank, bound)

	// 启动合并不折叠这对（open_id 不同 → person 键不同组），两条都在、空白仍空白。
	if len(cfg.Subscriptions) != 2 {
		t.Fatalf("post-startup subs = %d, want 2 (不同 open_id 不应被合并)", len(cfg.Subscriptions))
	}
	liveBlank := findLiveSub(t, cfg, "blank sub", func(s dingconfig.SubscriptionConfig) bool {
		return s.Source.Type == "user" && strings.TrimSpace(s.Source.Profile) == ""
	})
	if liveBlank.ID != blank.ID {
		t.Fatalf("live blank ID = %q, want %q", liveBlank.ID, blank.ID)
	}

	summary := server.runUnifiedSubscriptionRepair(context.Background(), nil, true)

	// 守卫拦下 → 一条都没绑上，OrgBound 报诚实的 0（而非假成功）。
	if summary.OrgBound != 0 {
		t.Fatalf("OrgBound = %d, want 0 (conflict 守卫拦下，空白未绑定)", summary.OrgBound)
	}
	// 仍空白的 skipped 必须诚实进 manual_required，指向那条 live 空白订阅。
	if len(summary.ManualRequired) != 1 {
		t.Fatalf("ManualRequired = %d 条 (%#v), want 1 (仍空白的 skipped 应诚实上报)", len(summary.ManualRequired), summary.ManualRequired)
	}
	if summary.ManualRequired[0].SubscriptionID != blank.ID {
		t.Fatalf("ManualRequired[0].SubscriptionID = %q, want %q", summary.ManualRequired[0].SubscriptionID, blank.ID)
	}
	// 不静默丢弃：空白订阅仍在 live 配置里、仍空白（等下一轮/人工，不被假成功掩盖）。
	after := findLiveSub(t, server.configSnapshot(), "blank sub after repair", func(s dingconfig.SubscriptionConfig) bool {
		return s.ID == blank.ID
	})
	if strings.TrimSpace(after.Source.Profile) != "" {
		t.Fatalf("blank profile after repair = %q, want still blank (守卫拦下不应被绑定)", after.Source.Profile)
	}
}

// TestStockMigrationSkippedStillBlankDiscriminates 验证 helper 只把「仍空白」的
// skipped 转成待处理项：已被并发绑定到组织的良性 skipped 不打扰用户。
func TestStockMigrationSkippedStillBlankDiscriminates(t *testing.T) {
	blank, bound := guardConflictPair()
	server, cfg := newStockMigrationServer(t, blank, bound)

	liveBlank := findLiveSub(t, cfg, "blank sub", func(s dingconfig.SubscriptionConfig) bool {
		return s.Source.Type == "user" && strings.TrimSpace(s.Source.Profile) == ""
	})
	liveBound := findLiveSub(t, cfg, "bound sub", func(s dingconfig.SubscriptionConfig) bool {
		return s.Source.Type == "user" && strings.TrimSpace(s.Source.Profile) == "corp-primary"
	})

	skipped := []StockMigrationConfirmEntryResult{
		{SubscriptionID: liveBlank.ID, SubscriptionName: liveBlank.Name, Profile: "corp-primary", Status: "skipped"},
		{SubscriptionID: liveBound.ID, SubscriptionName: liveBound.Name, Profile: "corp-primary", Status: "skipped"},
	}
	got := server.stockMigrationSkippedStillBlank(skipped)
	if len(got) != 1 {
		t.Fatalf("stockMigrationSkippedStillBlank = %d 条 (%#v), want 1 (只有仍空白的进清单)", len(got), got)
	}
	if got[0].SubscriptionID != liveBlank.ID {
		t.Fatalf("manual entry = %q, want blank %q (良性已绑定 skipped 不应上报)", got[0].SubscriptionID, liveBlank.ID)
	}
	if got[0].Reason == "" {
		t.Fatalf("manual entry reason is empty, want a non-empty honest hint")
	}
}

// TestProfileRepairPayloadCarriesSkippedItems 验证 group 路径的 skipped 明细
// 经 payload 带出（v2.5.3 只带 count，明细丢失 → 弹窗无从诚实上报）。
func TestProfileRepairPayloadCarriesSkippedItems(t *testing.T) {
	server, _ := newStockMigrationServer(t)

	report := &RepairReport{Skipped: []RepairEntry{
		{SubscriptionID: "s1", SubscriptionName: "群孪生", Action: "skipped", Reason: "live 配置已被并发保存更新"},
	}}
	payload := server.profileRepairPayload(report)
	items, ok := payload["skipped_items"].([]RepairEntry)
	if !ok || len(items) != 1 || items[0].SubscriptionID != "s1" {
		t.Fatalf("payload[skipped_items] = %#v (ok=%v), want the one skipped entry s1", payload["skipped_items"], ok)
	}

	empty := server.profileRepairPayload(&RepairReport{})
	if _, present := empty["skipped_items"]; present {
		t.Fatalf("payload[skipped_items] present for empty report, want omitted")
	}
}

// TestUnifiedRepairSurfacesStillBlankProfileRepairSkip 验证 #2 group 路径诚实
// 上报：D1 修复 skipped 里仍空白的订阅（conflict 守卫拦下的群孪生）折进
// manual_required，良性已绑定的不上报，且用诚实文案而非内部误导串。
func TestUnifiedRepairSurfacesStillBlankProfileRepairSkip(t *testing.T) {
	blank, bound := guardConflictPair()
	server, cfg := newStockMigrationServer(t, blank, bound)

	liveBlank := findLiveSub(t, cfg, "blank sub", func(s dingconfig.SubscriptionConfig) bool {
		return s.Source.Type == "user" && strings.TrimSpace(s.Source.Profile) == ""
	})
	liveBound := findLiveSub(t, cfg, "bound sub", func(s dingconfig.SubscriptionConfig) bool {
		return s.Source.Type == "user" && strings.TrimSpace(s.Source.Profile) == "corp-primary"
	})

	payload := map[string]any{
		"status":   "completed",
		"repaired": 0,
		"skipped_items": []RepairEntry{
			{SubscriptionID: liveBlank.ID, SubscriptionName: liveBlank.Name, Action: "skipped", Reason: "live 配置已被并发保存更新"},
			{SubscriptionID: liveBound.ID, SubscriptionName: liveBound.Name, Action: "skipped", Reason: "already bound"},
		},
	}
	summary := server.unifiedRepairFromProfileRepair(payload, nil)

	if len(summary.ManualRequired) != 1 {
		t.Fatalf("ManualRequired = %d 条 (%#v), want 1 (只有仍空白的 group skipped 上报)", len(summary.ManualRequired), summary.ManualRequired)
	}
	entry := summary.ManualRequired[0]
	if entry.SubscriptionID != liveBlank.ID {
		t.Fatalf("ManualRequired[0].SubscriptionID = %q, want blank %q", entry.SubscriptionID, liveBlank.ID)
	}
	if entry.Reason == "" || entry.Reason == "live 配置已被并发保存更新" {
		t.Fatalf("ManualRequired[0].Reason = %q, want an honest routing-conflict hint, not the misleading internal string", entry.Reason)
	}
}
