package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// profile 绑定修复引擎（D1）。空 profile 订阅把路由身份绑在可变的"当前
// primary"上，primary 切换时订阅被静默改路由；本引擎把所有空 profile 订阅
// 钉死为显式 profile，收编三处既有触发器：
//
//   - 采集批次出现目标群会话        → collected_secondary_conversation
//   - 跨组织权限错后逐 profile 探测 → unique_profile_after_cross_org_denial
//   - 启动期探测                    → startup
//   - 刷新连接手动触发              → manual
//
// 判定沿用 rebind 保守语义：恰好唯一候选才绑定；无任何证据（无反向证据）
// 时把 legacy 的"跟随 primary"语义显式固化到当前 primary；多候选不猜，
// fail-closed 生成 blank_profile_unresolved issue。落盘走 commitConfigIncrement
// 窄增量：保 legacy ID/游标/inbox，仅写 Source.Profile，且只允许"空→非空"。

// ProfileRepairTrigger 标识一次修复运行的触发源。
type ProfileRepairTrigger string

const (
	// ProfileRepairTriggerStartup 启动期一次性解析：只探测单聊订阅；空 profile
	// 群订阅留给采集证据触发器和手动触发，避免探测拖慢启动。
	ProfileRepairTriggerStartup ProfileRepairTrigger = "startup"
	// ProfileRepairTriggerManual 手动触发（刷新连接）：单聊与群订阅全量探测。
	ProfileRepairTriggerManual ProfileRepairTrigger = "manual"
	// ProfileRepairTriggerUnified 统一修复（/api/dws/fix）触发：群订阅全量
	// 探测；空 profile 单聊不做静默钉，延迟到存量固化预览由用户一键确认
	//（见 docs/stock-blank-subscription-migration-design.md）。
	ProfileRepairTriggerUnified ProfileRepairTrigger = "unified"
)

const (
	// profileRepairProbeTimeout 约束单次探测调用。
	profileRepairProbeTimeout = 8 * time.Second
	// profileRepairGroupProbeWindow 约束手动模式群探测回看窗口；一条消息即
	// 足够作为证据，窗口大小不影响读取成本。
	profileRepairGroupProbeWindow = 365 * 24 * time.Hour

	// 每订阅提示第二行（action）：统一引导到顶部「刷新连接」入口。判断失败
	// 类用「重试」结尾，其余用「修复」。禁词：一键修复、恢复方式、下一步：。
	profileRepairActionFix   = "请通过顶部「刷新连接」修复"
	profileRepairActionRetry = "请通过顶部「刷新连接」重试"

	// 每订阅提示第一行（message）：「现象（原因）」，括号内 ≤14 字，整行
	// ≤24 字。多组织歧义的具名变体在调用点拼接（最多列两个组织显示名）。
	profileRepairMessageNoClue   = "未绑定组织（组织归属为空）"
	profileRepairMessageUnknown  = "未绑定组织（暂时判断不出归属）"
	profileRepairMessageCrossOrg = "未绑定组织（会话属于其他组织）"
	profileRepairMessageMultiOrg = "未绑定组织（多个组织都能读到）"
)

// RepairEntry 是 RepairReport 的单条结果。
type RepairEntry struct {
	SubscriptionID   string `json:"subscription_id"`
	SubscriptionName string `json:"subscription_name,omitempty"`
	// Action: repaired（已改绑）/ unresolved（fail-closed 上报）/ skipped（已绑定或不适用）。
	Action  string `json:"action"`
	Trigger string `json:"trigger"`
	// Profile 为 repaired 时写入的显式 profile。
	Profile string `json:"profile,omitempty"`
	// Reason 携带证据摘要或 skip/unresolved 原因。
	Reason string `json:"reason,omitempty"`
}

// RepairReport 是一次修复运行的完整输出。
type RepairReport struct {
	Trigger    string        `json:"trigger"`
	Repaired   []RepairEntry `json:"repaired"`
	Unresolved []RepairEntry `json:"unresolved"`
	Skipped    []RepairEntry `json:"skipped"`
	// Merged 记录本次运行合并掉的存量重复订阅对数（SVIP-5 合并路径）。
	Merged int                    `json:"merged,omitempty"`
	Issues []DWSAvailabilityIssue `json:"issues,omitempty"`
}

func (r *RepairReport) appendRepaired(entry RepairEntry) {
	entry.Action = "repaired"
	r.Repaired = append(r.Repaired, entry)
}

func (r *RepairReport) appendUnresolved(entry RepairEntry, issue DWSAvailabilityIssue) {
	entry.Action = "unresolved"
	r.Unresolved = append(r.Unresolved, entry)
	r.Issues = append(r.Issues, issue)
}

func (r *RepairReport) appendSkipped(entry RepairEntry) {
	entry.Action = "skipped"
	r.Skipped = append(r.Skipped, entry)
}

// RunProfileRepair 对空 profile 订阅执行分类扫描、证据收集、唯一候选改绑。
// 幂等：已绑定订阅直接 skip；重复运行结果不变。落盘是窄增量，失败时内存
// 配置保持不变并返回错误。
func (e *Engine) RunProfileRepair(ctx context.Context, trigger ProfileRepairTrigger) (*RepairReport, error) {
	report := &RepairReport{Trigger: string(trigger)}
	cfg := e.Config()

	type blankSub struct {
		sub      dingconfig.SubscriptionConfig
		platform string
	}
	var targets []blankSub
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
		targets = append(targets, blankSub{sub: sub, platform: platform})
	}
	if len(targets) == 0 {
		return report, nil
	}

	adapters := make(map[string]*dingtalkdws.Adapter)
	adapterFor := func(platform string) *dingtalkdws.Adapter {
		if adapter := adapters[platform]; adapter != nil {
			return adapter
		}
		adapter := e.dwsAdapterFor(platform)
		if adapter == nil {
			if pcfg, ok := cfg.Platforms[platform]; ok {
				adapter = dingtalkdws.New(pcfg.Options)
			}
		}
		adapters[platform] = adapter
		return adapter
	}

	var repaired []profileRepairCommit
	for _, target := range targets {
		sub := target.sub
		entry := RepairEntry{
			SubscriptionID:   sub.ID,
			SubscriptionName: sub.Name,
			Trigger:          string(trigger),
		}
		if ctx.Err() != nil {
			report.appendUnresolved(entry, repairIssue(sub, profileRepairMessageUnknown, profileRepairActionRetry))
			continue
		}
		adapter := adapterFor(target.platform)
		if adapter == nil {
			report.appendUnresolved(entry, repairIssue(sub, profileRepairMessageUnknown, profileRepairActionRetry))
			continue
		}
		if !adapter.AllowsBlankProfileSource() {
			// 显式钉住组织清单（discover_profiles=false）时没有隐式主组织，
			// 空 profile 本来就无法路由；修复引擎不猜组织，但必须显性上报
			//（空 profile 是待修状态，不是稳态）。
			report.appendUnresolved(entry, repairIssue(sub, profileRepairMessageUnknown, profileRepairActionRetry))
			continue
		}
		selectorsCtx, cancelSelectors := context.WithTimeout(ctx, profileRepairProbeTimeout)
		selectors, err := adapter.ActiveProfileSelectors(selectorsCtx)
		cancelSelectors()
		if err != nil {
			slog.Warn("profile repair skipped subscription: profile discovery unavailable",
				"subscription_id", sub.ID, "subscription", sub.Name, "trigger", string(trigger), "error", err)
			report.appendUnresolved(entry, repairIssue(sub, profileRepairMessageUnknown, profileRepairActionRetry))
			continue
		}
		if len(selectors) == 0 {
			// fail-closed：没有任何可用组织账号（未登录或账号列表为空），
			// 绝不猜绑。
			report.appendUnresolved(entry, repairIssue(sub, profileRepairMessageNoClue, profileRepairActionFix))
			continue
		}
		if len(selectors) == 1 {
			// 单组织也物化（v2.5.3 不变量变更）：空 profile 是待修状态，
			// 唯一可用组织即无歧义终局，直接显式绑定，不再保持 legacy 空值。
			repaired = append(repaired, profileRepairCommit{
				id:       sub.ID,
				platform: target.platform,
				subType:  sub.Source.Type,
				target:   sub.Source.Target,
				profile:  selectors[0],
			})
			entry.Profile = selectors[0]
			report.appendRepaired(withReason(entry, "单组织无歧义，物化绑定唯一组织"))
			continue
		}
		if trigger == ProfileRepairTriggerUnified && sub.Source.Type == "user" {
			// 存量空 profile 单聊不做静默钉：由统一修复的固化预览预填组织，
			// 用户一键确认后才改绑。issue 保持可见直到确认落盘。
			report.appendUnresolved(entry, stockMigrationPendingIssue(sub))
			continue
		}
		if trigger == ProfileRepairTriggerStartup && sub.Source.Type == "group" {
			// 启动期不判断群订阅组织归属（避免拖慢启动），但空 profile 必须
			// 显性可见：上报 issue，终局由采集证据触发器或顶部「刷新连接」给出。
			report.appendUnresolved(entry, repairIssue(sub, profileRepairMessageNoClue, profileRepairActionFix))
			continue
		}

		candidates, inconclusive := e.probeBlankProfileEvidence(ctx, adapter, sub, selectors)
		switch {
		case len(candidates) == 1:
			repaired = append(repaired, profileRepairCommit{
				id:       sub.ID,
				platform: target.platform,
				subType:  sub.Source.Type,
				target:   sub.Source.Target,
				profile:  candidates[0],
			})
			entry.Profile = candidates[0]
			report.appendRepaired(withReason(entry, "唯一 active 组织返回会话证据"))
		case len(candidates) == 0 && len(inconclusive) == 0:
			// 无反向证据：把 legacy"跟随 primary"语义显式固化到当前 primary，
			// 今后 primary 切换不再静默改路由。
			repaired = append(repaired, profileRepairCommit{
				id:       sub.ID,
				platform: target.platform,
				subType:  sub.Source.Type,
				target:   sub.Source.Target,
				profile:  selectors[0],
			})
			entry.Profile = selectors[0]
			report.appendRepaired(withReason(entry, "无会话证据，按既有语义钉到当前 primary"))
		default:
			message := profileRepairMessageUnknown
			action := profileRepairActionRetry
			if len(candidates) > 1 {
				names := orgDisplayNames(ctx, adapter)
				if len(candidates) > 2 {
					message = profileRepairMessageMultiOrg
				} else {
					labels := make([]string, 0, len(candidates))
					for _, candidate := range candidates {
						labels = append(labels, orgLabel(names, candidate))
					}
					message = fmt.Sprintf("未绑定组织（%s都能读到）", strings.Join(labels, "、"))
				}
				action = profileRepairActionFix
			} else if allCrossOrgDenied(inconclusive) {
				// 拒绝错误只带错误码、不带外部组织名，无法具名时退回泛指。
				message = profileRepairMessageCrossOrg
				action = profileRepairActionFix
			}
			slog.Warn("blank profile subscription unresolved",
				"subscription_id", sub.ID, "subscription", sub.Name, "trigger", string(trigger),
				"candidates", strings.Join(candidates, ","),
				"inconclusive", errors.Join(inconclusive...))
			report.appendUnresolved(entry, repairIssue(sub, message, action))
		}
	}

	if len(repaired) > 0 {
		if err := e.applyProfileRepairs(repaired); err != nil {
			return report, fmt.Errorf("persist profile repairs: %w", err)
		}
		// 与 live 配置核对：并发保存可能已抢先写入 profile，守卫会放弃该条；
		// 未真正落盘的条目降级为 skipped，报告不虚报。
		live := e.Config()
		liveByID := make(map[string]string, len(live.Subscriptions))
		for _, sub := range live.Subscriptions {
			liveByID[sub.ID] = strings.TrimSpace(sub.Source.Profile)
		}
		var kept []RepairEntry
		for _, entry := range report.Repaired {
			if liveByID[entry.SubscriptionID] == entry.Profile {
				kept = append(kept, entry)
				continue
			}
			entry.Action = ""
			report.appendSkipped(withReason(entry, "live 配置已被并发保存更新"))
		}
		report.Repaired = kept
	}
	return report, nil
}

func withReason(entry RepairEntry, reason string) RepairEntry {
	entry.Reason = reason
	return entry
}

// explicitProfileSelector 是生成侧显式化（D1 L5）：把轮询 tag 解析成显式
// profile selector。空 tag 钉到当前 primary corpId，自动订阅创建时不再产生
// 新的空 profile 订阅。v2.5.3 不变量：单组织也物化——只要发现到至少一个
// 组织就绑定唯一/主组织；仅 discovery 不可用、被禁用或零组织时原样返回空
// tag（fail-soft，由修复引擎兜底显性上报）。
func (e *Engine) explicitProfileSelector(ctx context.Context, adapter *dingtalkdws.Adapter, tag string) string {
	tag = strings.TrimSpace(tag)
	if adapter == nil || tag != "" || !adapter.AllowsBlankProfileSource() {
		return tag
	}
	selectorsCtx, cancel := context.WithTimeout(ctx, profileRepairProbeTimeout)
	selectors, err := adapter.ActiveProfileSelectors(selectorsCtx)
	cancel()
	if err != nil || len(selectors) == 0 {
		return tag
	}
	return selectors[0]
}

type profileRepairCommit struct {
	id       string
	platform string
	subType  string
	target   string
	profile  string
}

// applyProfileRepairs 以单次窄增量落盘全部改绑。每条写入都在 live 配置上
// 重新判定：订阅仍存在、类型未变、profile 仍为空（routing-immutable，只走
// 空→非空），且没有其他订阅已占用同一 profile+target 路由。
func (e *Engine) applyProfileRepairs(repairs []profileRepairCommit) error {
	if len(repairs) == 0 {
		return nil
	}
	return e.commitConfigIncrement(func(next *dingconfig.Config) error {
		changed := false
		for _, repair := range repairs {
			if strings.TrimSpace(repair.profile) == "" {
				return fmt.Errorf("profile repair for subscription %q must bind a non-empty profile", repair.id)
			}
			for i := range next.Subscriptions {
				live := &next.Subscriptions[i]
				if live.ID != repair.id || live.Platform != repair.platform || live.Source.Type != repair.subType {
					continue
				}
				if strings.TrimSpace(live.Source.Profile) != "" {
					// 并发保存已写入 profile：用户值优先，不改写。
					break
				}
				// 路由唯一键用真实会话身份（cid > target > open_id），不能用裸
				// target：自动发现的私聊常只有 conversation_id/open_id 而 target
				// 为空，若以 target 作键，单组织下所有空 target 订阅会被判成同一
				// 路由互相拦死（org_bound=0，反复刷新永不收敛）。同 cid 的真实
				// 重复路由仍会被拦下。
				liveRoute := subscriptionRouteIdentity(live.Source)
				conflict := false
				for j := range next.Subscriptions {
					other := next.Subscriptions[j]
					if j != i && other.Platform == repair.platform && other.Source.Type == repair.subType &&
						strings.TrimSpace(other.Source.Profile) == repair.profile &&
						liveRoute != "" && subscriptionRouteIdentity(other.Source) == liveRoute {
						conflict = true
						break
					}
				}
				if conflict {
					break
				}
				live.Source.Profile = repair.profile
				changed = true
				slog.Info("repaired blank profile subscription",
					"subscription", live.ID, "profile", repair.profile, "reason", "engine")
				break
			}
		}
		if !changed {
			return errConfigIncrementUnchanged
		}
		return nil
	})
}

// subscriptionRouteIdentity 返回一条 dingtalkdws 订阅的路由唯一身份：优先会话
// ID（最权威的会话路由），其次 target（组织内稳定的 userId，原守卫即以它作键），
// 最后 open_id 兜底，各自带前缀避免跨字段误撞。三者皆空时返回 ""——空身份绝不
// 能互相判等，否则自动发现的私聊（常只有 cid/open_id 而 target 为空）在单组织下
// 会全部塌成同一个空 target 键、彼此拦死，导致 org_bound=0 永久不收敛。群聊的
// target 即会话 ID，落到 tgt 分支同样唯一。
func subscriptionRouteIdentity(src dingconfig.SourceConfig) string {
	if cid := strings.TrimSpace(src.ConversationID); cid != "" {
		return "cid:" + cid
	}
	if t := strings.TrimSpace(src.Target); t != "" {
		return "tgt:" + t
	}
	if oid := strings.TrimSpace(src.TargetOpenID); oid != "" {
		return "oid:" + oid
	}
	return ""
}

// probeBlankProfileEvidence 逐 active profile 收集会话证据。单聊走轻量
// list-direct 探测；群走 profile-pinned Poll（一条消息即证据）。返回值：
// candidates 为能读到（或可访问）该会话的 profile；inconclusive 为无法判定
// 的探测失败（ctx 取消、非跨组织权限错等）。跨组织权限拒绝不是反向证据，
// 只说明该组织读不到。
func (e *Engine) probeBlankProfileEvidence(ctx context.Context, adapter *dingtalkdws.Adapter, sub dingconfig.SubscriptionConfig, selectors []string) (candidates []string, inconclusive []error) {
	switch sub.Source.Type {
	case "user":
		for _, selector := range selectors {
			if ctx.Err() != nil {
				inconclusive = append(inconclusive, ctx.Err())
				break
			}
			probeCtx, cancelProbe := context.WithTimeout(ctx, profileRepairProbeTimeout)
			ok, probeErr := adapter.ProbeDirectChatEvidence(probeCtx, selector, sub.Source.Target, sub.Source.TargetOpenID)
			cancelProbe()
			if probeErr != nil {
				if !errors.Is(probeErr, context.DeadlineExceeded) {
					slog.Warn("blank profile subscription probe failed",
						"subscription_id", sub.ID, "profile", selector, "error", probeErr)
				}
				inconclusive = append(inconclusive, fmt.Errorf("profile %q: %w", selector, probeErr))
				continue
			}
			if ok {
				candidates = append(candidates, selector)
			}
		}
	case "group":
		end := time.Now()
		start := end.Add(-profileRepairGroupProbeWindow)
		for _, selector := range selectors {
			if ctx.Err() != nil {
				inconclusive = append(inconclusive, ctx.Err())
				break
			}
			source := sub.Source
			source.Profile = selector
			probeCtx, cancelProbe := context.WithTimeout(ctx, profileRepairProbeTimeout)
			_, probeErr := adapter.Poll(probeCtx, source, start, end, 1)
			cancelProbe()
			if probeErr == nil {
				candidates = append(candidates, selector)
				continue
			}
			if isDWSCrossOrgPermissionError(probeErr) {
				continue
			}
			if !errors.Is(probeErr, context.DeadlineExceeded) {
				slog.Warn("blank profile group subscription probe failed",
					"subscription_id", sub.ID, "profile", selector, "error", probeErr)
			}
			inconclusive = append(inconclusive, fmt.Errorf("profile %q: %w", selector, probeErr))
		}
	}
	return candidates, inconclusive
}

// repairIssue 生成 fail-closed 的 blank_profile_unresolved issue。v2.1 固定
// 两行：message 是第一行整句「现象（原因）」，action 是第二行整句，hint 留空
// （细节归订阅设置页展开态）。Kind 是内部 JSON 字段，不受用户可见禁词约束。
func repairIssue(sub dingconfig.SubscriptionConfig, message, action string) DWSAvailabilityIssue {
	return DWSAvailabilityIssue{
		Kind:           "blank_profile_unresolved",
		Message:        message,
		Hint:           "",
		Action:         action,
		SubscriptionID: sub.ID,
	}
}

// orgDisplayNames 读取账号列表建立 selector → 组织显示名映射，供 unresolved
// 文案用显示名（淘宝闪购 / 阿里巴巴）而不是裸 corpId；失败时返回空映射，
// 文案退回 selector。只在歧义等 unresolved 分支调用，不在热路径。
func orgDisplayNames(ctx context.Context, adapter *dingtalkdws.Adapter) map[string]string {
	names := make(map[string]string)
	if adapter == nil {
		return names
	}
	listCtx, cancel := context.WithTimeout(ctx, profileRepairProbeTimeout)
	defer cancel()
	profiles, err := adapter.ManagedProfiles(listCtx)
	if err != nil {
		return names
	}
	for _, profile := range profiles {
		if profile.Selector != "" && strings.TrimSpace(profile.Organization) != "" {
			names[profile.Selector] = profile.Organization
		}
	}
	return names
}

// orgLabel 返回组织显示名，拿不到显示名时退回 selector 本身。
func orgLabel(names map[string]string, selector string) string {
	if name := strings.TrimSpace(names[selector]); name != "" {
		return name
	}
	return selector
}

// allCrossOrgDenied 判定不可判定探测错误是否全部为跨组织权限拒绝：此时
// 没有任何组织能读到该会话，恢复路径是跨组织授权而不是重试探测。
func allCrossOrgDenied(errs []error) bool {
	if len(errs) == 0 {
		return false
	}
	for _, err := range errs {
		if !isDWSCrossOrgPermissionError(err) {
			return false
		}
	}
	return true
}

// rebindLegacyGroupProfile 是证据驱动群订阅修复的唯一落盘点（收编自原
// engine.go 三件套）。保留 legacy 订阅 ID 即保住其 inbox、消息、memory 和
// agent session；只把现已确定的 DWS 路由以窄增量持久化。cycle 不为 nil 且
// 落盘成功时刷新其快照。
func (e *Engine) rebindLegacyGroupProfile(cycle *pollCycle, index int, platform, profile, trigger string) (bool, error) {
	profile = strings.TrimSpace(profile)
	if index < 0 || index >= len(cycle.cfg.Subscriptions) || platform != "dingtalkdws" || profile == "" {
		return false, nil
	}
	sub := cycle.cfg.Subscriptions[index]
	if sub.Platform != platform || sub.Source.Type != "group" || strings.TrimSpace(sub.Source.Profile) != "" {
		return false, nil
	}
	for i := range cycle.cfg.Subscriptions {
		other := cycle.cfg.Subscriptions[i]
		if i != index && other.Platform == platform && other.Source.Type == "group" &&
			strings.TrimSpace(other.Source.Profile) == profile && other.Source.Target == sub.Source.Target {
			return false, nil
		}
	}

	report, err := e.RunProfileRepairEvidence(cycle, platform, sub.ID, profile, trigger)
	if err != nil {
		return false, fmt.Errorf("persist repaired profile for subscription %q: %w", sub.ID, err)
	}
	changed := len(report.Repaired) > 0
	if changed && cycle != nil {
		e.refreshCycleFromLive(cycle)
		slog.Info("repaired legacy subscription profile", "subscription", sub.ID, "profile", profile, "trigger", trigger)
	}
	return changed, nil
}

// RunProfileRepairEvidence 是"证据触发"模式：采集批次已证明某群会话可从
// profile 读到，直接改绑该 profile（唯一候选即证据本身）。
func (e *Engine) RunProfileRepairEvidence(cycle *pollCycle, platform, subscriptionID, profile, trigger string) (*RepairReport, error) {
	profile = strings.TrimSpace(profile)
	report := &RepairReport{Trigger: trigger}
	if platform != "dingtalkdws" || profile == "" || strings.TrimSpace(subscriptionID) == "" {
		return report, nil
	}
	cfg := e.Config()
	index := subscriptionIndexByID(cfg.Subscriptions, subscriptionID)
	if index < 0 {
		return report, nil
	}
	sub := cfg.Subscriptions[index]
	entry := RepairEntry{SubscriptionID: sub.ID, SubscriptionName: sub.Name, Trigger: trigger, Profile: profile}
	if sub.Platform != platform || sub.Source.Type != "group" || strings.TrimSpace(sub.Source.Profile) != "" {
		report.appendSkipped(withReason(entry, "订阅已绑定 profile 或类型不符"))
		return report, nil
	}
	if err := e.applyProfileRepairs([]profileRepairCommit{{
		id:       sub.ID,
		platform: platform,
		subType:  sub.Source.Type,
		target:   sub.Source.Target,
		profile:  profile,
	}}); err != nil {
		return report, err
	}
	// 与 live 配置核对是否真正写入（并发保存可能已抢先）。
	if live, ok := subscriptionByID(e.Config().Subscriptions, subscriptionID); ok &&
		strings.TrimSpace(live.Source.Profile) == profile {
		report.appendRepaired(withReason(entry, trigger))
	} else {
		report.appendSkipped(withReason(entry, "live 配置已被并发保存更新"))
	}
	return report, nil
}

// rebindLegacyGroupProfileFromCollectedConversation 在采集批次出现目标群
// 会话时触发修复：二级组织采集到会话本身就是该群属于该组织的证据。
func (e *Engine) rebindLegacyGroupProfileFromCollectedConversation(cycle *pollCycle, platform, profile, conversationID string) (bool, error) {
	profile = strings.TrimSpace(profile)
	conversationID = strings.TrimSpace(conversationID)
	if platform != "dingtalkdws" || profile == "" || conversationID == "" {
		return false, nil
	}
	for i := range cycle.cfg.Subscriptions {
		sub := cycle.cfg.Subscriptions[i]
		if !sub.IsEnabled() || sub.Platform != platform || sub.Source.Type != "group" ||
			strings.TrimSpace(sub.Source.Profile) != "" || sub.Source.Target != conversationID {
			continue
		}
		return e.rebindLegacyGroupProfile(cycle, i, platform, profile, "collected_secondary_conversation")
	}
	return false, nil
}

// probeCrossOrgGroupCandidates 是"权限错触发"模式的探测部分：legacy 空
// profile 群路由遇到跨组织权限错后，逐 active profile 做 profile-pinned
// Poll。恰好唯一 profile 可访问时返回其消息批次；0/多候选或存在不可判定
// 错误时不绑定。
func (e *Engine) probeCrossOrgGroupCandidates(
	ctx context.Context,
	adapter *dingtalkdws.Adapter,
	sub dingconfig.SubscriptionConfig,
	start, end time.Time,
) ([]platformapi.Message, string, error) {
	profiles, err := adapter.ActiveProfileTags(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("discover active profiles for subscription repair: %w", err)
	}
	type candidate struct {
		profile  string
		messages []platformapi.Message
	}
	var candidates []candidate
	var inconclusive []error
	for _, profile := range profiles {
		profile = strings.TrimSpace(profile)
		if profile == "" {
			continue // the legacy primary route already failed
		}
		source := sub.Source
		source.Profile = profile
		messages, probeErr := adapter.Poll(ctx, source, start, end, 50)
		if probeErr == nil {
			candidates = append(candidates, candidate{profile: profile, messages: messages})
			continue
		}
		if !isDWSCrossOrgPermissionError(probeErr) {
			inconclusive = append(inconclusive, fmt.Errorf("profile %q: %w", profile, probeErr))
		}
	}
	if len(inconclusive) > 0 || len(candidates) != 1 {
		if len(candidates) > 1 {
			inconclusive = append(inconclusive, fmt.Errorf("multiple profiles can access subscription %q", sub.ID))
		}
		return nil, "", errors.Join(inconclusive...)
	}
	return candidates[0].messages, candidates[0].profile, nil
}

// rebindLegacyGroupProfileAfterPermissionError 是权限错触发点：跨组织权限
// 错后探测，恰好唯一 profile 成功才改绑并返回其消息批次，其余情况保持原
// 错误不绑定。
func (e *Engine) rebindLegacyGroupProfileAfterPermissionError(
	ctx context.Context,
	cycle *pollCycle,
	index int,
	adapter *dingtalkdws.Adapter,
	start, end time.Time,
	originalErr error,
) ([]platformapi.Message, bool, error) {
	if index < 0 || index >= len(cycle.cfg.Subscriptions) || adapter == nil || !isDWSCrossOrgPermissionError(originalErr) {
		return nil, false, originalErr
	}
	sub := cycle.cfg.Subscriptions[index]
	if sub.Platform != "dingtalkdws" || sub.Source.Type != "group" || strings.TrimSpace(sub.Source.Profile) != "" {
		return nil, false, originalErr
	}
	messages, profile, err := e.probeCrossOrgGroupCandidates(ctx, adapter, sub, start, end)
	if err != nil {
		return nil, false, errors.Join(originalErr, err)
	}
	repaired, err := e.rebindLegacyGroupProfile(cycle, cycleSubscriptionIndexByID(cycle.cfg, sub.ID), sub.Platform, profile, "unique_profile_after_cross_org_denial")
	if err != nil {
		return nil, false, errors.Join(originalErr, err)
	}
	if !repaired {
		return nil, false, originalErr
	}
	return messages, true, nil
}

func subscriptionByID(subscriptions []dingconfig.SubscriptionConfig, id string) (dingconfig.SubscriptionConfig, bool) {
	for _, sub := range subscriptions {
		if sub.ID == id {
			return sub, true
		}
	}
	return dingconfig.SubscriptionConfig{}, false
}
