package bridge

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// 统一修复（右上角「一键修复」一轮）：/api/dws/fix 先跑既有的 D1 空 profile
// 修复，再由本文件批量下发跨组织数据授权，最后合成一份结构化汇总。设计见
// docs/unified-subscription-repair-design.md。
//
// 不变量：
//   - 批量授权只对有 active cross_org_unauthorized 隔离的账号下发；无隔离时
//     完全跳过，不触碰 DWS。
//   - 授权只读（scope=chat.data:cross-org）、账号级全量（targetOrgId=*），
//     与单条授权端点共用 adapter.GrantCrossOrgDataAuth，语义不漂移。
//   - 固定 24h timed：到期自动失效是 DWS 唯一的自助回滚，批量路径永不
//     permanent。
//   - 命令成功 ≠ 生效：钉钉宿主可能弹二次确认，汇总如实标注「已提交」。

// unifiedRepairCrossOrgTTL 是批量跨组织授权的固定有效期
// （回滚约束见 docs/user-guide/troubleshooting.md「外部组织会话拉不到消息」）。
const unifiedRepairCrossOrgTTL = "24h"

var (
	// unifiedRepairHTTPTimeout 是 /api/dws/fix 内联等待跨组织批量授权的预算；
	// 超时不失败，批量在后台续跑，汇总降级为 status=background（隔离解除与
	// 回补在 goroutine 内完成，不依赖响应）。
	unifiedRepairHTTPTimeout = 30 * time.Second
	// unifiedRepairBackgroundTimeout 约束后台续跑的总时长。
	unifiedRepairBackgroundTimeout = 5 * time.Minute
	// unifiedRepairGrantTimeout 是单次授权命令的上限，与单条授权端点一致。
	unifiedRepairGrantTimeout = 2 * time.Minute
)

// UnifiedRepairCrossOrgEntry 记录一个账号的批量跨组织授权结果。
// Status=submitted 表示命令已成功提交，但钉钉宿主可能仍要求二次确认。
type UnifiedRepairCrossOrgEntry struct {
	Profile      string `json:"profile"`
	Organization string `json:"organization,omitempty"`
	Status       string `json:"status"` // submitted | failed
	TTL          string `json:"ttl,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	Message      string `json:"message,omitempty"`
	// ResolvedSubscriptions 是本次解除隔离的订阅 ID；failed 时为空。
	ResolvedSubscriptions []string `json:"resolved_subscriptions"`
}

// UnifiedRepairManualEntry 是统一修复跑完后仍需人工处理的一条订阅。
type UnifiedRepairManualEntry struct {
	SubscriptionID   string `json:"subscription_id"`
	SubscriptionName string `json:"subscription_name,omitempty"`
	Reason           string `json:"reason"`
}

// UnifiedRepairSummary 是一轮统一修复的结构化汇总：
// rebind 成功 N 条、跨组织授权已提交账号列表、仍需手动处理清单。
type UnifiedRepairSummary struct {
	Status string `json:"status"` // completed | background
	// Rebound 为本轮成功改绑的订阅数；ReboundPending 为 true 时表示 profile
	// 修复转后台续跑，本轮无法给出数字。
	Rebound        int  `json:"rebound"`
	ReboundPending bool `json:"rebound_pending,omitempty"`
	// CrossOrgSubmitted/CrossOrgFailed 必为非 nil 切片。
	CrossOrgSubmitted []UnifiedRepairCrossOrgEntry `json:"cross_org_submitted"`
	CrossOrgFailed    []UnifiedRepairCrossOrgEntry `json:"cross_org_failed"`
	// ManualRequired 汇总所有未决项（含 profile 修复 unresolved）。
	ManualRequired []UnifiedRepairManualEntry `json:"manual_required"`
	// StockMigration 为存量空 profile 单聊的固化预填清单；未确认不落盘，
	// 经 /api/dws/stock-migration/confirm 一键确认后改绑。
	StockMigration *StockMigrationPreview `json:"stock_migration,omitempty"`
	// OrgBound 为本轮一键到底直接落盘的存量固化条数（含歧义归入默认组织）。
	OrgBound int `json:"org_bound"`
	// CrossOrgApplied 为本轮已提交授权覆盖（解除隔离）的订阅数；
	// status=background 时本轮给不出数字。
	CrossOrgApplied int `json:"cross_org_applied"`
	// Note 在存在已提交授权时提示去钉钉客户端确认宿主二次确认。
	Note string `json:"note,omitempty"`
}

// runUnifiedSubscriptionRepair 执行统一修复的汇总阶段：存量固化预览 +
// 跨组织批量授权 + 与本轮 profile_repair 结果合成。profileRepair 是同一轮
// runSubscriptionProfileRepair 的返回值。oneClick 为「一键到底」：存量固化
// 预览直接落盘（歧义订阅已折入默认主组织），不再留独立的二次确认步骤；
// 不带该参数时保持预填不落盘、等 /api/dws/stock-migration/confirm 的语义。
func (s *Server) runUnifiedSubscriptionRepair(ctx context.Context, profileRepair map[string]any, oneClick bool) UnifiedRepairSummary {
	// 存量固化预览先行：空 profile 单聊已被 unified 触发器延迟（不静默钉），
	// 这里预填组织并暂存。
	preview := s.buildStockMigrationPreview(ctx)
	s.stockMigration.set(preview)
	summary := s.unifiedRepairFromProfileRepair(profileRepair, preview)
	summary.StockMigration = preview
	if oneClick && preview != nil && len(preview.Entries) > 0 {
		// 一键到底：预览直接走窄增量改绑；先消费暂存，落盘失败时
		// confirmStockMigrationPreview 会把预览放回允许重试。
		s.stockMigration.take()
		confirmResp, err := s.confirmStockMigrationPreview(preview)
		if err != nil {
			slog.Warn("unified repair: one-click stock migration persist failed", "error", err)
		} else {
			summary.OrgBound = len(confirmResp.Confirmed)
			// 诚实上报：skipped 里仍是空白 profile 的订阅（conflict 守卫拦下或
			// 并发变化后未绑定）必须进 manual_required，否则「修复完成」会掩盖
			// 未收敛的空白订阅；良性 skipped（已并发绑定/删除）不打扰用户。
			summary.ManualRequired = append(summary.ManualRequired, s.stockMigrationSkippedStillBlank(confirmResp.Skipped)...)
		}
	}
	if len(s.pendingCrossOrgIssues()) == 0 {
		// 无隔离：不发任何授权命令，直接返回。
		return summary
	}
	outcome := make(chan UnifiedRepairSummary, 1)
	// 先取快照再入 goroutine：超时分支稍后会写 summary.Status，若闭包直接捕获
	// summary，构造调用参数时的读与该写构成数据竞争（-race 可稳定复现）。
	batchSummary := summary
	go func() {
		batchCtx, cancel := context.WithTimeout(context.Background(), unifiedRepairBackgroundTimeout)
		defer cancel()
		outcome <- s.runCrossOrgRepairBatch(batchCtx, batchSummary)
	}()
	timer := time.NewTimer(unifiedRepairHTTPTimeout)
	defer timer.Stop()
	select {
	case done := <-outcome:
		done.CrossOrgApplied = crossOrgAppliedCount(done)
		return done
	case <-timer.C:
	case <-ctx.Done():
	}
	// 超预算或客户端断开：后台续跑；隔离解除与回补已在 goroutine 内发生，
	// 汇总经 /api/dws/status 的隔离行变化可见。
	go func() { <-outcome }()
	summary.Status = "background"
	return summary
}

// crossOrgAppliedCount 统计已提交授权覆盖（解除隔离）的订阅总数。
func crossOrgAppliedCount(summary UnifiedRepairSummary) int {
	applied := 0
	for _, entry := range summary.CrossOrgSubmitted {
		applied += len(entry.ResolvedSubscriptions)
	}
	return applied
}

// unifiedRepairFromProfileRepair 把本轮 profile_repair 负载折进汇总：
// 改绑计数、未决清单，或后台续跑标记。未决条目的原因优先取 entry.Reason，
// 其次取同一轮落下的 issue message（RepairEntry 常不带 Reason，细节在
// issue 里），最后用兜底文案。被存量固化预览覆盖的空 profile 单聊
// （可一键确认项与证据冲突项）不重复进 manual_required：预览清单自带展示。
// v2.5.4：profile_repair 的 skipped 里「仍空白」的条目（group 路径撞
// conflict 守卫的孪生死角）也诚实折进 manual_required；良性 skipped（已绑定/
// 不适用）与被预览覆盖的 user 空白不上报。
func (s *Server) unifiedRepairFromProfileRepair(profileRepair map[string]any, preview *StockMigrationPreview) UnifiedRepairSummary {
	summary := UnifiedRepairSummary{
		Status:            "completed",
		CrossOrgSubmitted: make([]UnifiedRepairCrossOrgEntry, 0),
		CrossOrgFailed:    make([]UnifiedRepairCrossOrgEntry, 0),
		ManualRequired:    make([]UnifiedRepairManualEntry, 0),
	}
	if profileRepair == nil {
		if preview != nil {
			summary.ManualRequired = append(summary.ManualRequired, preview.Manual...)
		}
		return summary
	}
	status, _ := profileRepair["status"].(string)
	if status != "completed" {
		summary.ReboundPending = true
		return summary
	}
	if repaired, ok := profileRepair["repaired"].(int); ok {
		summary.Rebound = repaired
	}
	s.repairMu.Lock()
	issueMessages := make(map[string]string, len(s.repairIssues))
	if s.repairIssuesValid {
		for _, issue := range s.repairIssues {
			if issue.SubscriptionID != "" && issue.Message != "" {
				issueMessages[issue.SubscriptionID] = issue.Message
			}
		}
	}
	s.repairMu.Unlock()
	coveredByPreview := make(map[string]bool)
	if preview != nil {
		for _, entry := range preview.Entries {
			coveredByPreview[entry.SubscriptionID] = true
		}
		for _, manual := range preview.Manual {
			coveredByPreview[manual.SubscriptionID] = true
		}
	}
	if items, ok := profileRepair["unresolved_items"].([]RepairEntry); ok {
		for _, item := range items {
			if coveredByPreview[item.SubscriptionID] {
				continue
			}
			reason := item.Reason
			if reason == "" {
				reason = issueMessages[item.SubscriptionID]
			}
			if reason == "" {
				reason = "组织归属不明确，需手动处理"
			}
			summary.ManualRequired = append(summary.ManualRequired, UnifiedRepairManualEntry{
				SubscriptionID:   item.SubscriptionID,
				SubscriptionName: item.SubscriptionName,
				Reason:           reason,
			})
		}
	}
	if items, ok := profileRepair["skipped_items"].([]RepairEntry); ok && len(items) > 0 {
		// D1 profile 修复（group 路径）的 skipped：同 target 已有显式孪生占用
		// 路由时，conflict 守卫放弃给空白改绑（不制造重复路由），条目从
		// repaired 降级为 skipped 且仍空白。v2.5.3 弹窗丢弃它 → 假报「修复
		// 完成」；v2.5.4 把仍空白的诚实折进 manual_required。良性 skipped
		// （已绑定/不适用）与被存量固化预览覆盖的（user 路径）都不上报。
		blank := s.blankSubscriptionSet()
		for _, item := range items {
			if coveredByPreview[item.SubscriptionID] || !blank[item.SubscriptionID] {
				continue
			}
			summary.ManualRequired = append(summary.ManualRequired, UnifiedRepairManualEntry{
				SubscriptionID:   item.SubscriptionID,
				SubscriptionName: item.SubscriptionName,
				Reason:           "与已有订阅路由冲突，本轮未绑定；请重新点顶部「刷新连接」或在订阅页手动指定组织",
			})
		}
	}
	if preview != nil {
		summary.ManualRequired = append(summary.ManualRequired, preview.Manual...)
	}
	return summary
}

// pendingCrossOrgIssues 按订阅配置的 profile 写法归组当前 active 的
// 跨组织隔离。同一账号的多个订阅归到同一组；组内与组间排序保证确定性。
func (s *Server) pendingCrossOrgIssues() map[string][]string {
	tags := make(map[string][]string)
	for subID, issue := range s.engine.store.SubscriptionIngestIssues() {
		if issue.Kind != SubscriptionIngestIssueCrossOrgUnauthorized || !issue.Active() {
			continue
		}
		tags[issue.Profile] = append(tags[issue.Profile], subID)
	}
	for _, ids := range tags {
		sort.Strings(ids)
	}
	return tags
}

// runCrossOrgRepairBatch 对每个有待解隔离的账号下发一次 24h 跨组织授权。
// 单账号失败不阻断其余账号；失败与无法定位账号的订阅进入 ManualRequired。
func (s *Server) runCrossOrgRepairBatch(ctx context.Context, summary UnifiedRepairSummary) UnifiedRepairSummary {
	pending := s.pendingCrossOrgIssues()
	if len(pending) == 0 {
		return summary
	}
	cfg := s.configSnapshot()
	names := subscriptionNameLookup(cfg.Subscriptions)

	listCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	profiles, err := newDWSAdapter(cfg).ManagedProfiles(listCtx)
	cancel()
	if err != nil {
		slog.Warn("unified repair: read DWS profiles failed", "error", err)
		for _, tag := range sortedTagKeys(pending) {
			for _, subID := range pending[tag] {
				summary.ManualRequired = append(summary.ManualRequired, UnifiedRepairManualEntry{
					SubscriptionID:   subID,
					SubscriptionName: names[subID],
					Reason:           "无法读取 DWS 账号列表，未发起跨组织授权",
				})
			}
		}
		return summary
	}

	type accountGrant struct {
		target        dingtalkdws.ManagedProfile
		subscriptions []string
	}
	grants := make(map[string]*accountGrant)
	grantOrder := make([]string, 0)
	for _, tag := range sortedTagKeys(pending) {
		target := resolveCrossOrgTarget(profiles, tag)
		if target == nil {
			for _, subID := range pending[tag] {
				summary.ManualRequired = append(summary.ManualRequired, UnifiedRepairManualEntry{
					SubscriptionID:   subID,
					SubscriptionName: names[subID],
					Reason:           "订阅对应的钉钉账号不可用或已变化，请重新登录或改绑订阅",
				})
			}
			continue
		}
		grant, ok := grants[target.Selector]
		if !ok {
			grant = &accountGrant{target: *target}
			grants[target.Selector] = grant
			grantOrder = append(grantOrder, target.Selector)
		}
		grant.subscriptions = append(grant.subscriptions, pending[tag]...)
	}

	replayNeeded := false
	for _, selector := range grantOrder {
		grant := grants[selector]
		entry := UnifiedRepairCrossOrgEntry{
			Profile:               selector,
			Organization:          grant.target.Organization,
			ResolvedSubscriptions: make([]string, 0),
		}
		grantCtx, cancel := context.WithTimeout(ctx, unifiedRepairGrantTimeout)
		result, grantErr := newDWSAdapter(cfg).GrantCrossOrgDataAuth(grantCtx, selector, dingtalkdws.CrossOrgGrantTypeTimed, unifiedRepairCrossOrgTTL)
		cancel()
		if grantErr != nil {
			entry.Status = "failed"
			entry.Message = grantErr.Error()
			summary.CrossOrgFailed = append(summary.CrossOrgFailed, entry)
			for _, subID := range grant.subscriptions {
				summary.ManualRequired = append(summary.ManualRequired, UnifiedRepairManualEntry{
					SubscriptionID:   subID,
					SubscriptionName: names[subID],
					Reason:           "跨组织授权提交失败：" + grantErr.Error(),
				})
			}
			slog.Warn("unified repair: cross-org grant failed", "profile", selector, "error", grantErr)
			continue
		}
		// 命令成功只是「已提交」：钉钉宿主可能弹二次确认，生效以回补为准。
		entry.Status = "submitted"
		entry.TTL = result.TTL
		entry.ExpiresAt = result.ExpiresAt
		entry.Message = "已提交，待宿主确认"
		entry.ResolvedSubscriptions = s.engine.ClearCrossOrgIngestQuarantine(CrossOrgProfileTarget{
			Selector: grant.target.Selector,
			CorpID:   grant.target.CorpID,
			Primary:  grant.target.Primary,
		}, time.Now())
		if len(entry.ResolvedSubscriptions) > 0 {
			replayNeeded = true
		}
		summary.CrossOrgSubmitted = append(summary.CrossOrgSubmitted, entry)
		slog.Info("unified repair: cross-org grant submitted",
			"profile", selector,
			"ttl", unifiedRepairCrossOrgTTL,
			"resolved", len(entry.ResolvedSubscriptions),
		)
	}
	if replayNeeded {
		s.engine.SchedulePostGrantReplay()
	}
	if len(summary.CrossOrgSubmitted) > 0 {
		summary.Note = "跨组织授权已提交；钉钉宿主可能弹出二次确认，请到钉钉客户端确认。确认后隔离期间跳过的消息会自动补齐。"
	}
	return summary
}

// resolveCrossOrgTarget 把一个订阅 profile 写法（空标签=主账号、精确
// selector、corpId）解析为唯一 active 精确账号；解析不到返回 nil。
// 与单条授权端点共用同一解析规则，避免两条路径漂移。
func resolveCrossOrgTarget(profiles []dingtalkdws.ManagedProfile, profileTag string) *dingtalkdws.ManagedProfile {
	for index := range profiles {
		candidate := profiles[index]
		if candidate.Status != "active" || !candidate.Exact {
			continue
		}
		if profileTag == "" {
			if candidate.Primary {
				return &profiles[index]
			}
			continue
		}
		if candidate.Selector == profileTag || candidate.CorpID == profileTag {
			return &profiles[index]
		}
	}
	return nil
}

func subscriptionNameLookup(subscriptions []dingconfig.SubscriptionConfig) map[string]string {
	names := make(map[string]string, len(subscriptions))
	for _, sub := range subscriptions {
		names[sub.ID] = sub.Name
	}
	return names
}

func sortedTagKeys(tags map[string][]string) []string {
	keys := make([]string, 0, len(tags))
	for key := range tags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
