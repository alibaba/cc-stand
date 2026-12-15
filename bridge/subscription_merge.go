package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// 同一会话的双订阅合并（SVIP-5，8/25 实锤）。订阅去重与覆盖判定用全量
// 身份（target+profile），同一 conversation_id 但 target 表示不同（同一人
// 的两种 ID 格式：staffId vs userId）+ profile 不同（空 vs 显式）→ 被判为
// 可并存 → 双启用 → 同一条请求被答两遍。deriveSubscriptionID 含 profile
// 又让两者派生出不同 ID，#692954 的同 ID 路由查重同样看不见。D1 修复引擎
// 只把空 profile 改成显式，且显式路由已被占用时会放弃改绑，不会合并存量
// 重复对；这里补检测+合并：状态并入保留订阅后删除另一个，落盘走
// commitConfigIncrement 窄增量（persist-before-publish）。

// MergeDuplicateConversationSubscriptions 合并路由到同一会话的重复订阅。
// 判定键（conversation_id 是权威会话身份）：
//   - conversation_id 相同 → 同一订阅，target 表示差异（同一人的 staffId /
//     userId 两种 ID 格式）与 profile 空/显式差异都不构成区别，直接合并；
//     keeper 仍为空 profile 时借对方的显式 profile 显式化（只走空→非空）。
//   - legacy 无 conversation_id（只有 target+open_id）→ 需要 profile 证据：
//     双方显式 profile 相同；或一方为空且 profile 发现可用、其隐式 primary
//     恰为另一方的显式 profile（空 profile 语义就是跟随当前 primary）。
//     发现不可用时 fail-closed 不合并。
//   - cid 不匹配的孪生（v2.5.4，刘新顺 84 条空白单聊不收敛根因）：一方是
//     legacy 空白、无 conversation_id（按 target+open_id 归组），另一方被
//     auto-discovery 学到 cid（按 cid 归组）→ 落到不同组，旧逻辑永不相遇，
//     合并清不掉；而 applyProfileRepairs 的 conflict 守卫只比 target+profile
//     → 看得见、永远放弃给空白改绑 → 永久 skip。修复：带 cid 的单聊额外登记
//     到 person 键（target+open_id），两条在 person 组相遇；这对没有共享 cid，
//     落到上面的 legacy profile 证据分支判定（空白方隐式 primary == 显式方
//     profile 才折叠，跨组织 fail-closed 不合并），空白在守卫触发前已被消灭。
//
// keeper 取 send policy 更强、历史/游标更多的一方；仍同分时保留显式
// profile 一方。幂等：合并后同一会话只剩一个订阅，重复运行无操作。
func (e *Engine) MergeDuplicateConversationSubscriptions(ctx context.Context, trigger string) (int, error) {
	merged := 0
	// Exclude unordered pairs to prevent retries without hiding other candidates.
	excluded := make(map[[2]string]struct{})
	for {
		if ctx.Err() != nil {
			return merged, ctx.Err()
		}
		keeper, loser, profile, ok := e.findDuplicateSubscriptionPair(ctx, excluded)
		if !ok {
			return merged, nil
		}
		if err := e.commitSubscriptionMerge(keeper, loser, profile, trigger); err != nil {
			if errors.Is(err, errSubscriptionMergeCleanupProtected) {
				excluded[subscriptionMergePairKey(keeper.ID, loser.ID)] = struct{}{}
				slog.Warn("duplicate subscription merge deferred by cleanup safety metadata",
					"keeper_subscription", keeper.ID, "loser_subscription", loser.ID, "trigger", trigger)
				continue
			}
			return merged, fmt.Errorf("merge duplicate subscriptions %q and %q: %w", keeper.ID, loser.ID, err)
		}
		merged++
	}
}

func subscriptionMergePairKey(a, b string) [2]string {
	if a > b {
		a, b = b, a
	}
	return [2]string{a, b}
}

// findDuplicateSubscriptionPair 在 live 配置里找第一组可合并的重复订阅。
// profile 相等性判定需要 DWS profile 发现；发现不可用时该组 fail-closed
// 跳过，与 D1 修复引擎语义一致。
func (e *Engine) findDuplicateSubscriptionPair(ctx context.Context, excluded map[[2]string]struct{}) (keeper, loser dingconfig.SubscriptionConfig, profile string, ok bool) {
	cfg := e.Config()
	groups := map[string][]dingconfig.SubscriptionConfig{}
	order := []string{}
	addToGroup := func(key string, sub dingconfig.SubscriptionConfig) {
		if key == "" {
			return
		}
		if len(groups[key]) == 0 {
			order = append(order, key)
		}
		groups[key] = append(groups[key], sub)
	}
	for _, sub := range cfg.Subscriptions {
		platform := strings.TrimSpace(sub.Platform)
		if platform == "" {
			platform = "dingtalkdws"
		}
		if platform != "dingtalkdws" || !sub.IsEnabled() {
			continue
		}
		if sub.Source.Type != "user" && sub.Source.Type != "group" {
			continue
		}
		key := subscriptionConversationKey(sub)
		if key == "" {
			continue
		}
		addToGroup(key, sub)
		// 单聊额外按「人」身份（target+open_id）归组：legacy 空白单聊没有
		// conversation_id（按 target+open_id 归组），而它已学到 cid 的显式
		// 孪生按 cid 归组，两者本不相遇 → 合并看不见这对，conflict 守卫又
		// 挡住给空白改绑（同 target 已被显式孪生占用）→ 永久死角。把带 cid
		// 的单聊也登记到 person 键，让空白孪生与它落进同一组，再由下面的
		// profile 证据判定（fail-closed：仅当孪生显式 profile 恰为空白方的
		// 隐式 primary 才合并）决定，跨组织同人不会被误并。
		if sub.Source.Type == "user" && strings.TrimSpace(sub.Source.ConversationID) != "" {
			addToGroup(userPersonKey(sub), sub)
		}
	}

	var selectors []string
	selectorsDone := false
	var adapter *dingtalkdws.Adapter
	adapterDone := false
	adapterFor := func() *dingtalkdws.Adapter {
		if !adapterDone {
			adapter = e.dwsAdapterFor("dingtalkdws")
			if adapter == nil {
				if pcfg, ok := e.Config().Platforms["dingtalkdws"]; ok {
					adapter = dingtalkdws.New(pcfg.Options)
				}
			}
			adapterDone = true
		}
		return adapter
	}
	selectorsFor := func(adapter *dingtalkdws.Adapter) ([]string, bool) {
		if adapter == nil {
			return nil, false
		}
		if !selectorsDone {
			selectorsCtx, cancel := context.WithTimeout(ctx, profileRepairProbeTimeout)
			discovered, err := adapter.ActiveProfileSelectors(selectorsCtx)
			cancel()
			if err == nil {
				selectors = discovered
			}
			selectorsDone = true
		}
		return selectors, len(selectors) > 0
	}

	for _, key := range order {
		subs := groups[key]
		for i := 0; i < len(subs); i++ {
			for j := i + 1; j < len(subs); j++ {
				a, b := subs[i], subs[j]
				if _, skip := excluded[subscriptionMergePairKey(a.ID, b.ID)]; skip {
					continue
				}
				profileA := strings.TrimSpace(a.Source.Profile)
				profileB := strings.TrimSpace(b.Source.Profile)
				// conversation_id 是权威会话身份，但只有「双方都带且完全相同」
				// 才走免发现的借 profile 短路。一方无 cid（legacy 空白）时必须
				// 退回 profile 证据判定（fail-closed），否则会把空白误并到非主
				// 组织的孪生上，违背「空 profile 跟随当前 primary」语义。
				pairByCID := strings.TrimSpace(a.Source.ConversationID) != "" &&
					a.Source.ConversationID == b.Source.ConversationID
				mergeProfile := ""
				switch {
				case pairByCID:
					// conversation_id 相同即同一订阅：target 表示差异与
					// profile 空/显式差异都不构成区别。显式 profile 是已
					// 验证可达该会话的路由，借给仍为空的一方（空→非空）。
					if profileA != "" {
						mergeProfile = profileA
					} else {
						mergeProfile = profileB
					}
				case profileA != "" && profileA == profileB:
					mergeProfile = profileA
				case profileA == "" && profileB != "":
					adapter := adapterFor()
					if adapter == nil || !adapter.AllowsBlankProfileSource() {
						continue
					}
					selectors, discovered := selectorsFor(adapter)
					if !discovered || len(selectors) == 0 || selectors[0] != profileB {
						continue
					}
					mergeProfile = profileB
				case profileB == "" && profileA != "":
					adapter := adapterFor()
					if adapter == nil || !adapter.AllowsBlankProfileSource() {
						continue
					}
					selectors, discovered := selectorsFor(adapter)
					if !discovered || len(selectors) == 0 || selectors[0] != profileA {
						continue
					}
					mergeProfile = profileA
				default:
					// 两个不同显式 profile 路由到不同组织，不是重复。
					continue
				}
				if mergeProfile == "" {
					// 双空 profile 合并（仅 byConversationID 双方都空时到达）：
					// 单组织无歧义时物化唯一组织，避免合并产物仍是空 profile
					//（v2.5.3 不变量）；多组织留给修复引擎/固化预览给终局。
					if adapter := adapterFor(); adapter != nil && adapter.AllowsBlankProfileSource() {
						if selectors, discovered := selectorsFor(adapter); discovered && len(selectors) == 1 {
							mergeProfile = selectors[0]
						}
					}
				}
				keeper, loser := e.chooseMergeKeeper(a, b)
				return keeper, loser, mergeProfile, true
			}
		}
	}
	return dingconfig.SubscriptionConfig{}, dingconfig.SubscriptionConfig{}, "", false
}

// subscriptionConversationKey 归一会话身份：conversation_id 是权威身份，
// 相同 conversation_id 即同一订阅——target 的不同表示（同一人的 staffId /
// userId 两种 ID 格式）在 cid 键下自然归一；仅 legacy 无 conversation_id
// 时回退 target+open_id。
func subscriptionConversationKey(sub dingconfig.SubscriptionConfig) string {
	conversationID := strings.TrimSpace(sub.Source.ConversationID)
	if conversationID != "" {
		return sub.Source.Type + "\x00cid\x00" + conversationID
	}
	target := strings.TrimSpace(sub.Source.Target)
	if target == "" {
		return ""
	}
	return sub.Source.Type + "\x00target\x00" + target + "\x00" + strings.TrimSpace(sub.Source.TargetOpenID)
}

// userPersonKey 是单聊的「人」身份键，格式与 subscriptionConversationKey 在
// 无 conversation_id 时的回退键完全一致（type\x00target\x00TARGET\x00OPENID）。
// 带 cid 的显式单聊额外登记到这个键，使 legacy 空白单聊（无 cid，本就用这个
// 回退键归组）能与它相遇，再交给 profile 证据判定（fail-closed）合并。
func userPersonKey(sub dingconfig.SubscriptionConfig) string {
	target := strings.TrimSpace(sub.Source.Target)
	if target == "" {
		return ""
	}
	return sub.Source.Type + "\x00target\x00" + target + "\x00" + strings.TrimSpace(sub.Source.TargetOpenID)
}

// chooseMergeKeeper 优先保留 send policy 更强的一方（合并后不降级用户已
// 放开的发送策略），其次保留带历史/游标的一方（poll cursor、sync cursor、
// inbox 条数计分）；仍同分时保留显式 profile 一方；再同分保留配置顺序在前者。
func (e *Engine) chooseMergeKeeper(a, b dingconfig.SubscriptionConfig) (keeper, loser dingconfig.SubscriptionConfig) {
	rankA, rankB := sendPolicyRank(a.SendPolicy), sendPolicyRank(b.SendPolicy)
	if rankA > rankB {
		return a, b
	}
	if rankB > rankA {
		return b, a
	}
	scoreA, scoreB := e.subscriptionMergeScore(a.ID), e.subscriptionMergeScore(b.ID)
	if scoreA > scoreB {
		return a, b
	}
	if scoreB > scoreA {
		return b, a
	}
	aExplicit := strings.TrimSpace(a.Source.Profile) != ""
	bExplicit := strings.TrimSpace(b.Source.Profile) != ""
	if aExplicit && !bExplicit {
		return a, b
	}
	if bExplicit && !aExplicit {
		return b, a
	}
	return a, b
}

// sendPolicyRank 发送策略强度：always > auto > approval；未知/空值最弱。
func sendPolicyRank(policy string) int {
	switch strings.TrimSpace(policy) {
	case dingconfig.SendPolicyAlways:
		return 3
	case dingconfig.SendPolicyAuto:
		return 2
	case dingconfig.SendPolicyApproval:
		return 1
	default:
		return 0
	}
}

func (e *Engine) subscriptionMergeScore(subID string) int {
	store := e.Store()
	if store == nil {
		return 0
	}
	score := 0
	if store.PollCursor(subID).TimestampUnixMilli > 0 {
		score += 4
	}
	if store.SyncCursor(subID) > 0 {
		score += 2
	}
	for _, item := range store.ListInboxFor(InboxReadPurposeRecovery) {
		if item.SubscriptionID == subID {
			score++
		}
	}
	return score
}

// commitSubscriptionMerge 先把 loser 状态并入 keeper（store 自身原子落盘），
// 再走窄增量删除 loser 并把 keeper 显式化。顺序保证崩溃后重跑安全：配置未
// 删时重复对仍在，下一轮重做幂等合并。
func (e *Engine) commitSubscriptionMerge(keeper, loser dingconfig.SubscriptionConfig, profile, trigger string) error {
	if store := e.Store(); store != nil {
		if err := store.MergeSubscriptionState(loser.ID, keeper.ID); err != nil {
			return fmt.Errorf("merge subscription state: %w", err)
		}
	}
	err := e.commitConfigIncrement(func(next *dingconfig.Config) error {
		keeperIndex := -1
		loserIndex := -1
		for i := range next.Subscriptions {
			switch next.Subscriptions[i].ID {
			case keeper.ID:
				keeperIndex = i
			case loser.ID:
				loserIndex = i
			}
		}
		if keeperIndex < 0 || loserIndex < 0 {
			// 并发保存已改变订阅集：放弃本次合并。
			return errConfigIncrementUnchanged
		}
		keeperProfile := strings.TrimSpace(next.Subscriptions[keeperIndex].Source.Profile)
		if keeperProfile == "" && strings.TrimSpace(profile) != "" {
			// 只走空→非空：借对方的显式 profile 把 keeper 显式化。
			next.Subscriptions[keeperIndex].Source.Profile = profile
		}
		next.Subscriptions = append(next.Subscriptions[:loserIndex], next.Subscriptions[loserIndex+1:]...)
		return nil
	})
	if err != nil {
		return err
	}
	slog.Info("merged duplicate conversation subscriptions",
		"kept_subscription", keeper.ID, "removed_subscription", loser.ID,
		"profile", profile, "trigger", trigger)
	return nil
}
