package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// 存量空白单聊订阅固化（v2.5.3 追加阶段）。7/15 多组织路由的兼容决策约定
// 「空 profile = 主组织」，在单聊上留下组织归属歧义（警示三角）；本阶段把
// 存量空 profile 单聊显式固化到组织，为该兼容决策收尾。
//
// 交互：「一键到底」（主人拍板，取消独立的二次确认步骤）——/api/dws/fix
// 带 one_click 时在统一修复阶段产出固化预览后直接落盘，歧义（证据冲突）
// 订阅按既有语义归入当前主组织，兜底是保 ID 改绑、订阅页可改回。
// 不带 one_click 的 /api/dws/fix 仍保持「预填不落盘」，产物可经
// /api/dws/stock-migration/confirm 消费（端点保留，行为不变）。
//
// 固化规则：
//
//   - 摄取证据唯一：该订阅已摄取消息带显式供数 profile 且唯一 → 钉次组织
//     （basis=evidence）；
//   - 多个显式供数组织（证据冲突）→ 归入当前主组织默认落盘（并入一键）；
//   - 无摄取证据 → 默认钉当前主组织显式 selector（basis=default）；
//   - 无法确认主组织 → 不钉，进手动清单。
//
// 设计见 docs/stock-blank-subscription-migration-design.md。

const (
	// stockMigrationProbeTimeout 约束主组织探测与账号列表读取。
	stockMigrationProbeTimeout = 10 * time.Second

	StockMigrationBasisDefault  = "default"
	StockMigrationBasisEvidence = "evidence"
)

// StockMigrationEntry 是固化预览的一行：一条存量空 profile 单聊、将钉的
// 组织与依据。
type StockMigrationEntry struct {
	SubscriptionID   string `json:"subscription_id"`
	SubscriptionName string `json:"subscription_name,omitempty"`
	// Profile 为将写入的显式稳定 selector；确认前不落盘。
	Profile      string `json:"profile"`
	Organization string `json:"organization,omitempty"`
	// Basis: default（无证据按 7/15 语义钉主组织）| evidence（摄取记录钉次组织）。
	Basis string `json:"basis"`
	// Evidence 是依据的可读摘要，供修复面板展示。
	Evidence string `json:"evidence,omitempty"`
}

// StockMigrationPreview 是一轮统一修复产出的存量固化预填清单。
// Entries 可一键落盘（含歧义归入默认组织项）；Manual 仅保留无法确认主
// 组织的项，不动配置。
type StockMigrationPreview struct {
	Entries []StockMigrationEntry      `json:"entries"`
	Manual  []UnifiedRepairManualEntry `json:"manual"`
}

// StockMigrationConfirmEntryResult 是确认阶段单条订阅的落盘结果。
type StockMigrationConfirmEntryResult struct {
	SubscriptionID   string `json:"subscription_id"`
	SubscriptionName string `json:"subscription_name,omitempty"`
	Profile          string `json:"profile"`
	Status           string `json:"status"` // confirmed | skipped
	Reason           string `json:"reason,omitempty"`
}

// StockMigrationConfirmResponse 是一键确认的结构化汇总。
type StockMigrationConfirmResponse struct {
	Confirmed []StockMigrationConfirmEntryResult `json:"confirmed"`
	Skipped   []StockMigrationConfirmEntryResult `json:"skipped"`
}

// stockMigrationState 挂在 Server 上：预览只在 /api/dws/fix 统一修复阶段
// 生成，确认端点消费后即清空。未确认的预览不影响任何配置。
type stockMigrationState struct {
	mu      sync.Mutex
	preview *StockMigrationPreview
}

func (s *stockMigrationState) set(preview *StockMigrationPreview) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.preview = preview
}

// take 取出并清空预览；没有待确认预览时返回 nil。
func (s *stockMigrationState) take() *StockMigrationPreview {
	s.mu.Lock()
	defer s.mu.Unlock()
	preview := s.preview
	s.preview = nil
	return preview
}

// buildStockMigrationPreview 对存量空 profile 单聊订阅生成固化预览。
// 只读：不修改配置，不落盘；产物经 stockMigrationState 暂存等待确认。
func (s *Server) buildStockMigrationPreview(ctx context.Context) *StockMigrationPreview {
	preview := &StockMigrationPreview{
		Entries: []StockMigrationEntry{},
		Manual:  []UnifiedRepairManualEntry{},
	}
	cfg := s.configSnapshot()
	var blanks []dingconfig.SubscriptionConfig
	for _, sub := range cfg.Subscriptions {
		platform := strings.TrimSpace(sub.Platform)
		if platform == "" {
			platform = "dingtalkdws"
		}
		if platform != "dingtalkdws" || sub.Source.Type != "user" || strings.TrimSpace(sub.Source.Profile) != "" {
			continue
		}
		blanks = append(blanks, sub)
	}
	if len(blanks) == 0 {
		return preview
	}

	pcfg := cfg.Platforms["dingtalkdws"]
	adapter := dingtalkdws.New(pcfg.Options)
	orgNames := s.stockMigrationOrgNames(ctx, adapter)

	for _, sub := range blanks {
		suppliers, err := s.engine.store.archiveSupplierProfiles(ctx, sub.ID)
		if err != nil {
			preview.Manual = append(preview.Manual, UnifiedRepairManualEntry{SubscriptionID: sub.ID, SubscriptionName: sub.Name, Reason: "读取消息来源失败，无法确认组织"})
			continue
		}
		explicit := make([]string, 0, len(suppliers))
		for profile := range suppliers {
			if strings.TrimSpace(profile) != "" {
				explicit = append(explicit, profile)
			}
		}
		sort.Strings(explicit)

		switch {
		case len(explicit) == 1:
			profile := explicit[0]
			preview.Entries = append(preview.Entries, StockMigrationEntry{
				SubscriptionID:   sub.ID,
				SubscriptionName: sub.Name,
				Profile:          profile,
				Organization:     orgNames[profile],
				Basis:            StockMigrationBasisEvidence,
				Evidence:         fmt.Sprintf("%d 条已摄取消息由该组织供数", suppliers[profile]),
			})
		case len(explicit) > 1:
			// 歧义并入一键：证据冲突不再进手动清单，按既有语义归入当前主
			// 组织（可在订阅页改回）；无法确认主组织时才留手动清单。
			names := make([]string, 0, len(explicit))
			for _, profile := range explicit {
				name := orgNames[profile]
				if name == "" {
					name = profile
				}
				names = append(names, name)
			}
			entry, manual := s.stockMigrationDefaultEntry(ctx, adapter, sub, orgNames,
				fmt.Sprintf("摄取证据冲突（%s 都曾供数），按既有语义归入当前主组织", strings.Join(names, "、")))
			if manual != nil {
				preview.Manual = append(preview.Manual, *manual)
				continue
			}
			if entry != nil {
				preview.Entries = append(preview.Entries, *entry)
			}
		default:
			entry, manual := s.stockMigrationDefaultEntry(ctx, adapter, sub, orgNames, "")
			if manual != nil {
				preview.Manual = append(preview.Manual, *manual)
				continue
			}
			if entry != nil {
				preview.Entries = append(preview.Entries, *entry)
			}
		}
	}

	sort.Slice(preview.Entries, func(i, j int) bool {
		return preview.Entries[i].SubscriptionID < preview.Entries[j].SubscriptionID
	})
	sort.Slice(preview.Manual, func(i, j int) bool {
		return preview.Manual[i].SubscriptionID < preview.Manual[j].SubscriptionID
	})
	return preview
}

// stockMigrationDefaultEntry 处理无摄取证据或证据冲突的订阅：默认钉当前
// 主组织。evidenceOverride 非空时作为依据摘要（歧义归入默认组织的场景）。
// v2.5.3 不变量：空 profile 必须终局——单组织也物化（唯一组织即终局，产出
// 默认条目），零组织或无法确认主组织时进手动清单，绝不静默丢弃。
func (s *Server) stockMigrationDefaultEntry(
	ctx context.Context,
	adapter *dingtalkdws.Adapter,
	sub dingconfig.SubscriptionConfig,
	orgNames map[string]string,
	evidenceOverride string,
) (*StockMigrationEntry, *UnifiedRepairManualEntry) {
	if !adapter.AllowsBlankProfileSource() {
		return nil, &UnifiedRepairManualEntry{
			SubscriptionID:   sub.ID,
			SubscriptionName: sub.Name,
			Reason:           "当前没有开启组织自动发现，也没有指定默认组织，请在订阅设置里手动指定组织",
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, stockMigrationProbeTimeout)
	selectors, err := adapter.ActiveProfileSelectors(probeCtx)
	cancel()
	if err != nil {
		slog.Warn("stock migration default entry: profile discovery unavailable",
			"subscription_id", sub.ID, "subscription", sub.Name, "error", err)
		return nil, &UnifiedRepairManualEntry{
			SubscriptionID:   sub.ID,
			SubscriptionName: sub.Name,
			Reason:           "读取组织列表失败，暂时定不下来该归哪个组织，请点顶部「刷新连接」重试或手动指定组织",
		}
	}
	if len(selectors) == 0 {
		return nil, &UnifiedRepairManualEntry{
			SubscriptionID:   sub.ID,
			SubscriptionName: sub.Name,
			Reason:           "没有可用的组织账号，判断不出该归哪个组织，请点顶部「刷新连接」重试或手动指定组织",
		}
	}
	primary := selectors[0]
	evidence := evidenceOverride
	if evidence == "" {
		evidence = "无摄取证据，按既有语义默认当前主组织"
	}
	return &StockMigrationEntry{
		SubscriptionID:   sub.ID,
		SubscriptionName: sub.Name,
		Profile:          primary,
		Organization:     orgNames[primary],
		Basis:            StockMigrationBasisDefault,
		Evidence:         evidence,
	}, nil
}

// stockMigrationOrgNames 读一次账号列表建立 selector → 组织名映射，供预览
// 展示；失败时返回空映射，预览仍能产出（组织名降级为空）。
func (s *Server) stockMigrationOrgNames(ctx context.Context, adapter *dingtalkdws.Adapter) map[string]string {
	names := make(map[string]string)
	listCtx, cancel := context.WithTimeout(ctx, stockMigrationProbeTimeout)
	defer cancel()
	profiles, err := adapter.ManagedProfiles(listCtx)
	if err != nil {
		return names
	}
	for _, profile := range profiles {
		if profile.Selector != "" {
			names[profile.Selector] = profile.Organization
		}
	}
	return names
}

// subscriptionSupplierProfiles 统计该订阅已摄取消息的供数 profile 分布：
// 键为消息上的显式 profile（空串=主组织通道），值为消息条数。
func subscriptionSupplierProfiles(messages []platformapi.Message) map[string]int {
	suppliers := make(map[string]int)
	for _, msg := range messages {
		suppliers[strings.TrimSpace(msg.Profile)]++
	}
	return suppliers
}

// stockMigrationPendingIssue 是统一修复延迟空 profile 单聊时的占位 issue：
// 问题提示保持可见，文案是 v2.1 固定两行（现象（原因）/ 顶部「刷新连接」）。
// 确认落盘后由 clearRepairIssuesForSubscriptions 立即移除。
func stockMigrationPendingIssue(sub dingconfig.SubscriptionConfig) DWSAvailabilityIssue {
	return repairIssue(sub, "未绑定组织（已按默认组织预填）", profileRepairActionFix)
}

// handleStockMigrationConfirm 是一键确认端点：消费最近一轮固化预览，走
// D1 同款窄增量改绑（保 ID，记忆/游标零损失），并把确认结果逐条汇总。
// 没有待确认预览时 400，提示先经顶部「刷新连接」生成清单。
func (s *Server) handleStockMigrationConfirm(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	preview := s.stockMigration.take()
	if preview == nil || len(preview.Entries) == 0 {
		return nil, httpError{
			status: http.StatusBadRequest,
			msg:    "没有待确认的组织绑定；请先点顶部「刷新连接」生成清单",
		}
	}
	return s.confirmStockMigrationPreview(preview)
}

// confirmStockMigrationPreview 把一份固化预览落盘：在 live 配置上重建每条
// 改绑（订阅仍存在、仍是空 profile 单聊才写入），走 applyProfileRepairs
// 窄增量，逐条汇总 confirmed / skipped，并移除已确认订阅的警示三角。
// 落盘失败时把预览放回暂存，允许经确认端点或重跑一键修复重试。
// /api/dws/fix（one_click）与 /api/dws/stock-migration/confirm 共用。
func (s *Server) confirmStockMigrationPreview(preview *StockMigrationPreview) (StockMigrationConfirmResponse, error) {
	live := s.engine.Config()
	repairs := make([]profileRepairCommit, 0, len(preview.Entries))
	entryByID := make(map[string]StockMigrationEntry, len(preview.Entries))
	for _, entry := range preview.Entries {
		entryByID[entry.SubscriptionID] = entry
	}
	for _, sub := range live.Subscriptions {
		entry, ok := entryByID[sub.ID]
		if !ok || strings.TrimSpace(sub.Source.Profile) != "" || sub.Source.Type != "user" {
			continue
		}
		repairs = append(repairs, profileRepairCommit{
			id:       sub.ID,
			platform: "dingtalkdws",
			subType:  "user",
			target:   sub.Source.Target,
			profile:  entry.Profile,
		})
	}
	if len(repairs) == 0 {
		// 预览生成后订阅已被并发更新（全部不再满足空→非空）：预览放回，
		// 等待下一轮修复重新生成；如实汇总为空。
		s.stockMigration.set(preview)
		return StockMigrationConfirmResponse{
			Confirmed: []StockMigrationConfirmEntryResult{},
			Skipped:   []StockMigrationConfirmEntryResult{},
		}, nil
	}
	if err := s.engine.applyProfileRepairs(repairs); err != nil {
		// 落盘失败：预览放回去允许重试，配置保持原样。
		s.stockMigration.set(preview)
		return StockMigrationConfirmResponse{}, fmt.Errorf("固化落盘失败：%w", err)
	}

	after := s.engine.Config()
	liveProfile := make(map[string]string, len(after.Subscriptions))
	for _, sub := range after.Subscriptions {
		liveProfile[sub.ID] = strings.TrimSpace(sub.Source.Profile)
	}
	response := StockMigrationConfirmResponse{
		Confirmed: []StockMigrationConfirmEntryResult{},
		Skipped:   []StockMigrationConfirmEntryResult{},
	}
	confirmedIDs := make([]string, 0, len(preview.Entries))
	for _, entry := range preview.Entries {
		result := StockMigrationConfirmEntryResult{
			SubscriptionID:   entry.SubscriptionID,
			SubscriptionName: entry.SubscriptionName,
			Profile:          entry.Profile,
		}
		if liveProfile[entry.SubscriptionID] == entry.Profile {
			result.Status = "confirmed"
			response.Confirmed = append(response.Confirmed, result)
			confirmedIDs = append(confirmedIDs, entry.SubscriptionID)
			continue
		}
		result.Status = "skipped"
		result.Reason = "订阅在确认前已被更新（已绑定组织或路由变化），请重新点顶部「刷新连接」"
		response.Skipped = append(response.Skipped, result)
	}
	s.clearRepairIssuesForSubscriptions(confirmedIDs)
	return response, nil
}

// clearRepairIssuesForSubscriptions 让确认固化的订阅的警示三角立即消失：
// 从 /api/dws/status 暴露的修复 issue 集合中移除它们（下一轮修复也会因
// profile 已显式而不再上报）。
func (s *Server) clearRepairIssuesForSubscriptions(ids []string) {
	if len(ids) == 0 {
		return
	}
	confirmed := make(map[string]bool, len(ids))
	for _, id := range ids {
		confirmed[id] = true
	}
	s.repairMu.Lock()
	defer s.repairMu.Unlock()
	if !s.repairIssuesValid {
		return
	}
	kept := make([]DWSAvailabilityIssue, 0, len(s.repairIssues))
	for _, issue := range s.repairIssues {
		if confirmed[issue.SubscriptionID] {
			continue
		}
		kept = append(kept, issue)
	}
	s.repairIssues = kept
}

// blankSubscriptionSet 返回 live 配置里仍为空 profile 的订阅 ID 集合，供诚实
// 上报判定「skipped 后是否仍未收敛」。stock 固化（user 路径）与 D1 profile
// 修复（group 路径）共用同一判定，避免两条路径对「仍空白」的标准漂移。
func (s *Server) blankSubscriptionSet() map[string]bool {
	blank := map[string]bool{}
	for _, sub := range s.configSnapshot().Subscriptions {
		if strings.TrimSpace(sub.Source.Profile) == "" {
			blank[sub.ID] = true
		}
	}
	return blank
}

// stockMigrationSkippedStillBlank 把一键固化 skipped 的条目里「仍是空白
// profile」的订阅转成诚实的待处理项。skipped 有两种：订阅已被并发绑定到别的
// 组织或删除（良性，无需打扰），以及 conflict 守卫拦下后仍空白（真问题——
// v2.5.3 把这类 skipped 直接丢弃，弹窗误报「没有需要修复的问题」）。只有后者
// 进 manual_required，既不让未收敛的空白订阅被假成功掩盖，也不拿良性 skipped
// 打扰用户。
func (s *Server) stockMigrationSkippedStillBlank(skipped []StockMigrationConfirmEntryResult) []UnifiedRepairManualEntry {
	if len(skipped) == 0 {
		return nil
	}
	blank := s.blankSubscriptionSet()
	out := make([]UnifiedRepairManualEntry, 0, len(skipped))
	for _, entry := range skipped {
		if !blank[entry.SubscriptionID] {
			continue
		}
		out = append(out, UnifiedRepairManualEntry{
			SubscriptionID:   entry.SubscriptionID,
			SubscriptionName: entry.SubscriptionName,
			Reason:           "组织归属本轮未确定，未绑定；请重新点顶部「刷新连接」",
		})
	}
	return out
}

// RepairPreviewCounts 是修复面板修复前态的两分类计数：
// 「订阅组织不明确」（空白 profile 与歧义合并）与「跨组织权限未开通」。
type RepairPreviewCounts struct {
	OrgUnclearTotal      int `json:"org_unclear_total"`
	OrgUnclearResolvable int `json:"org_unclear_resolvable"`
	OrgUnclearDefault    int `json:"org_unclear_default"`
	CrossOrgUnauthorized int `json:"cross_org_unauthorized"`
}

// handleRepairPreview 给修复面板修复前态提供只读两分类计数；不触发任何
// 修复动作。
func (s *Server) handleRepairPreview(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	return s.repairPreviewCounts(), nil
}

// repairPreviewCounts 只读统计：空 profile 订阅按摄取证据分为「可直接确定」
// （唯一显式供数组织）与「将归入默认组织」（其余，含证据冲突）；跨组织
// 未开通为 active 隔离中的订阅数。不做 DWS 探测，保证面板轻量。
func (s *Server) repairPreviewCounts() RepairPreviewCounts {
	counts := RepairPreviewCounts{}
	cfg := s.configSnapshot()
	for _, sub := range cfg.Subscriptions {
		platform := strings.TrimSpace(sub.Platform)
		if platform == "" {
			platform = "dingtalkdws"
		}
		if platform != "dingtalkdws" || strings.TrimSpace(sub.Source.Profile) != "" {
			continue
		}
		if sub.Source.Type != "user" && sub.Source.Type != "group" {
			continue
		}
		counts.OrgUnclearTotal++
		suppliers, err := s.engine.store.archiveSupplierProfiles(context.Background(), sub.ID)
		if err != nil {
			continue
		}
		explicit := 0
		for profile := range suppliers {
			if strings.TrimSpace(profile) != "" {
				explicit++
			}
		}
		if explicit == 1 {
			counts.OrgUnclearResolvable++
		} else {
			counts.OrgUnclearDefault++
		}
	}
	for _, ids := range s.pendingCrossOrgIssues() {
		counts.CrossOrgUnauthorized += len(ids)
	}
	return counts
}
