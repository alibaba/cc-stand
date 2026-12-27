package dingconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// CCSchedule 是定时 CC 的计划，指定时刻、日历规则与固定间隔三选一。
type CCSchedule struct {
	CronExpr        string `yaml:"cron_expr,omitempty" json:"cron_expr,omitempty"`
	OnceAt          string `yaml:"once_at,omitempty" json:"once_at,omitempty"`
	IntervalSeconds int64  `yaml:"interval_seconds,omitempty" json:"interval_seconds,omitempty"`
}

func (s *CCSchedule) UnmarshalJSON(data []byte) error {
	type plain CCSchedule
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*plain)(s))
}

// CCScript 是临时监测的单次检查，解释器参数由 Engine 固定。
type CCScript struct {
	Summary  string `yaml:"summary,omitempty" json:"summary,omitempty"` // 仅用于面板，执行时仍使用完整 Prompt。
	Language string `yaml:"language" json:"language"`
	Code     string `yaml:"code" json:"code,omitempty"`
}

// CCWhen 是 CC 的「什么时候」；对话来源沿用订阅的消息触发字段。
// 定义放在这里，是因为新对话的默认规则（存在 config.yaml）和 CC（存在 state.db）共用这一个形状。
type CCWhen struct {
	Script          *CCScript        `yaml:"script,omitempty" json:"script,omitempty"`
	Schedule        *CCSchedule      `yaml:"schedule,omitempty" json:"schedule,omitempty"`
	Semantic        *SemanticTrigger `yaml:"semantic_trigger,omitempty" json:"semantic_trigger,omitempty"`
	TriggerScope    string           `yaml:"trigger_scope,omitempty" json:"trigger_scope,omitempty"`
	TriggerKeywords []string         `yaml:"trigger_keywords,omitempty" json:"trigger_keywords,omitempty"`
	TriggerMatch    *TriggerMatch    `yaml:"trigger_match,omitempty" json:"trigger_match,omitempty"`
	ReactionEmoji   string           `yaml:"reaction_emoji,omitempty" json:"reaction_emoji,omitempty"`
	PluginParams    map[string]any   `yaml:"plugin_params,omitempty" json:"plugin_params,omitempty"`
}

// IsZero：一项都没写。
func (w CCWhen) IsZero() bool {
	return w.Script == nil && w.Schedule == nil && w.Semantic == nil && w.TriggerScope == "" && w.TriggerKeywords == nil && w.TriggerMatch == nil && w.ReactionEmoji == "" && len(w.PluginParams) == 0
}

// Clone 返回不共享切片和指针的副本。
func (w CCWhen) Clone() CCWhen {
	out := w
	if w.Script != nil {
		v := *w.Script
		out.Script = &v
	}
	if w.Schedule != nil {
		v := *w.Schedule
		out.Schedule = &v
	}
	if w.Semantic != nil {
		v := *w.Semantic
		out.Semantic = &v
	}
	if w.TriggerKeywords != nil {
		out.TriggerKeywords = append([]string{}, w.TriggerKeywords...)
	}
	out.TriggerMatch = cloneTriggerMatch(w.TriggerMatch)
	if w.PluginParams != nil {
		cp := make(map[string]any, len(w.PluginParams))
		for k, v := range w.PluginParams {
			cp[k] = v
		}
		out.PluginParams = cp
	}
	return out
}

// DefaultSubscriptionRule 是新对话的默认规则：一份 CC 形状的模板。
// 新对话建立时照着它建接管 CC；之后在对话里改的以对话为准，这里再改不回写已有对话。
type DefaultSubscriptionRule struct {
	// Enabled：这类对话是否自动建立。手动加的对话不看它，但同样照这份模板建接管 CC。
	Enabled bool `yaml:"enabled" json:"enabled"`
	// StandID 为空表示交给新对话自己的 Stand；否则是一个已有 Stand 的 id（找不到时回落到自己的 Stand）。
	StandID  string                      `yaml:"stand_id,omitempty" json:"stand_id"`
	When     CCWhen                      `yaml:"when,omitempty" json:"when"`
	Prompt   string                      `yaml:"prompt,omitempty" json:"prompt"`
	Boundary DefaultSubscriptionBoundary `yaml:"boundary,omitempty" json:"boundary"`

	enabledSet bool
	// legacyPassive：读到旧键 first_match: create_passive，等知道类型后在 applyDefaults 里换成触发条件。
	legacyPassive bool
}

// DefaultSubscriptionBoundary 和 CC 的边界同义：allowed_actions 为 nil 表示全部允许，
// 空列表表示只整理信息；send_policy 为空表示请求批准。
type DefaultSubscriptionBoundary struct {
	AllowedActions []string `json:"allowed_actions"`
	SendPolicy     string   `json:"send_policy"`
}

// IsZero 让 yaml 的 omitempty 只在两项都没写时省略；空列表和 nil 意思相反，不能当成没写。
func (b DefaultSubscriptionBoundary) IsZero() bool {
	return b.AllowedActions == nil && b.SendPolicy == ""
}

type defaultSubscriptionBoundaryYAML struct {
	AllowedActions *[]string `yaml:"allowed_actions,omitempty"`
	SendPolicy     string    `yaml:"send_policy,omitempty"`
}

func (b DefaultSubscriptionBoundary) MarshalYAML() (any, error) {
	out := defaultSubscriptionBoundaryYAML{SendPolicy: b.SendPolicy}
	if b.AllowedActions != nil {
		actions := b.AllowedActions
		out.AllowedActions = &actions
	}
	return out, nil
}

func (b *DefaultSubscriptionBoundary) UnmarshalYAML(value *yaml.Node) error {
	var raw defaultSubscriptionBoundaryYAML
	if err := value.Decode(&raw); err != nil {
		return err
	}
	b.SendPolicy = raw.SendPolicy
	b.AllowedActions = nil
	if raw.AllowedActions != nil {
		b.AllowedActions = append([]string{}, *raw.AllowedActions...)
	}
	return nil
}

// Clone 返回不共享切片和指针的副本；空列表仍是空列表，不变成 nil。
func (r DefaultSubscriptionRule) Clone() DefaultSubscriptionRule {
	out := r
	out.When = r.When.Clone()
	if r.Boundary.AllowedActions != nil {
		out.Boundary.AllowedActions = append([]string{}, r.Boundary.AllowedActions...)
	}
	return out
}

// 旧版默认规则的键：first_match / send_policy / reply_rules。只读不写——读到时映射到新字段，
// 保存后配置里只剩新键。
const (
	legacyFirstMatchCreatePassive = "create_passive"
	legacyFirstMatchCreateOnly    = "create_only"
)

type defaultSubscriptionRuleRaw struct {
	Enabled  bool                        `yaml:"enabled" json:"enabled"`
	StandID  string                      `yaml:"stand_id" json:"stand_id"`
	When     CCWhen                      `yaml:"when" json:"when"`
	Prompt   string                      `yaml:"prompt" json:"prompt"`
	Boundary DefaultSubscriptionBoundary `yaml:"boundary" json:"boundary"`

	FirstMatch string `yaml:"first_match" json:"first_match"`
	SendPolicy string `yaml:"send_policy" json:"send_policy"`
	ReplyRules string `yaml:"reply_rules" json:"reply_rules"`
}

// assign 把读到的内容落到规则上；新键没写而旧键写了的，按旧键映射。
func (r *DefaultSubscriptionRule) assign(raw defaultSubscriptionRuleRaw, hasKey func(string) bool) {
	r.Enabled = raw.Enabled
	r.StandID = raw.StandID
	r.When = raw.When
	r.Prompt = raw.Prompt
	r.Boundary = raw.Boundary
	r.enabledSet = hasKey("enabled")
	r.legacyPassive = !hasKey("when") && (raw.FirstMatch == legacyFirstMatchCreatePassive || raw.FirstMatch == legacyFirstMatchCreateOnly)
	if !hasKey("boundary") && raw.SendPolicy != "" && raw.SendPolicy != SendPolicyApproval {
		r.Boundary.SendPolicy = raw.SendPolicy
	}
	if !hasKey("prompt") {
		r.Prompt = raw.ReplyRules
	}
}

func (r *DefaultSubscriptionRule) UnmarshalYAML(value *yaml.Node) error {
	var raw defaultSubscriptionRuleRaw
	if err := value.Decode(&raw); err != nil {
		return err
	}
	r.assign(raw, func(key string) bool { return yamlHasKey(value, key) })
	return nil
}

func (r *DefaultSubscriptionRule) UnmarshalJSON(data []byte) error {
	var raw defaultSubscriptionRuleRaw
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	r.assign(raw, func(key string) bool { return jsonHasKey(data, key) })
	return nil
}

func DefaultDefaultSubscriptionsConfig() DefaultSubscriptionsConfig {
	return DefaultSubscriptionsConfig{
		Direct:        DefaultSubscriptionRule{Enabled: true, When: DefaultSubscriptionWhen(DefaultSubscriptionKindDirect)},
		GroupMentions: DefaultSubscriptionRule{Enabled: true, When: DefaultSubscriptionWhen(DefaultSubscriptionKindGroupMentions)},
	}
}

// DefaultSubscriptionWhen 是出厂的触发条件：新私聊处理对方发来的消息，新群聊只处理 @ 我的消息。
func DefaultSubscriptionWhen(kind string) CCWhen {
	if kind == DefaultSubscriptionKindGroupMentions {
		return CCWhen{TriggerScope: TriggerScopeOthers, TriggerKeywords: []string{"{me}"}}
	}
	return CCWhen{TriggerScope: TriggerScopeOthers}
}

// Rule 按类型取默认规则；不认识的类型返回 false。
func (c DefaultSubscriptionsConfig) Rule(kind string) (DefaultSubscriptionRule, bool) {
	switch kind {
	case DefaultSubscriptionKindDirect:
		return c.Direct, true
	case DefaultSubscriptionKindGroupMentions:
		return c.GroupMentions, true
	default:
		return DefaultSubscriptionRule{}, false
	}
}

// SetDefaultSubscriptionRule 写一类新对话的默认规则，并记下这一段是明确配过的：
// 之后的 ApplyDefaults 不再把它当成没配、也不再改 enabled。不认识的类型返回 false。
func (r *RuntimeConfig) SetDefaultSubscriptionRule(kind string, rule DefaultSubscriptionRule) bool {
	switch kind {
	case DefaultSubscriptionKindDirect:
		r.DefaultSubscriptions.Direct = rule
	case DefaultSubscriptionKindGroupMentions:
		r.DefaultSubscriptions.GroupMentions = rule
	default:
		return false
	}
	r.DefaultSubscriptions.Direct.enabledSet = true
	r.DefaultSubscriptions.GroupMentions.enabledSet = true
	r.defaultSubscriptionsSet = true
	return true
}

func (r *DefaultSubscriptionRule) applyDefaults(kind string) {
	if !r.enabledSet {
		r.Enabled = true
	}
	r.StandID = strings.TrimSpace(r.StandID)
	r.Prompt = strings.TrimSpace(r.Prompt)
	// 默认规则没有「沿用对话原来的」可言：一项都没写就用出厂的触发条件。
	if r.When.IsZero() {
		r.When = DefaultSubscriptionWhen(kind)
	}
	if r.legacyPassive {
		// 建立但先不处理
		r.When.TriggerScope = TriggerScopeNone
		r.legacyPassive = false
	}
}

func validateDefaultSubscriptionRule(name string, rule DefaultSubscriptionRule) error {
	if rule.When.Script != nil {
		return fmt.Errorf("%s.when.script 仅适用于脚本 CC", name)
	}
	if rule.When.Schedule != nil {
		return fmt.Errorf("%s.when.schedule 仅适用于定时 CC", name)
	}
	if err := rule.When.ValidateSemantic(); err != nil {
		return fmt.Errorf("%s.when: %w", name, err)
	}
	if !ValidTriggerScope(rule.When.TriggerScope) {
		return fmt.Errorf("%s.when.trigger_scope must be all, others, me, or none", name)
	}
	if rule.When.TriggerMatch != nil {
		if err := ValidateTriggerMatch(rule.When.TriggerMatch); err != nil {
			return fmt.Errorf("%s.when.trigger_match: %w", name, err)
		}
	}
	switch rule.Boundary.SendPolicy {
	case "", SendPolicyApproval, SendPolicyAuto, SendPolicyAlways:
		// valid
	default:
		return fmt.Errorf("%s.boundary.send_policy must be approval, auto, or always", name)
	}
	return nil
}
