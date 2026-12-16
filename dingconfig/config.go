package dingconfig

import (
	"encoding/json"
	"fmt"
	"github.com/alibaba/cc-stand/internal/distribution"
	platformapi "github.com/alibaba/cc-stand/platform"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	ModeTransparent         = "transparent"
	ModeTranslateWithSource = "translate_with_source"
	ModeTranslatePrivate    = "translate_private"

	SendPolicyApproval = "approval"
	SendPolicyAuto     = "auto"
	SendPolicyAlways   = "always"

	ExecutionPolicyRequired = "required"
	ExecutionPolicyAuto     = "auto"
	ExecutionPolicyDisabled = "disabled"

	FirstMatchCreateAndProcess = "create_and_process"
	FirstMatchCreatePassive    = "create_passive"
	FirstMatchCreateOnly       = "create_only"

	ReplyModeFull       = "full"
	ReplyModeResultOnly = "result_only"

	DefaultSubscriptionCreatedBy         = "default_subscription"
	DefaultSubscriptionKindDirect        = "direct"
	DefaultSubscriptionKindGroupMentions = "group_mentions"

	replyDisclaimerBaseURLEnv = "CC_STAND_DISCLAIMER_BASE_URL"

	PromptRoleGeneral     = "general"
	PromptRoleOperations  = "operations"
	PromptRoleHR          = "hr"
	PromptRoleEngineering = "engineering"
	PromptRoleHandoff     = "handoff"

	PromptRiskPermissive   = "permissive"
	PromptRiskBalanced     = "balanced"
	PromptRiskConservative = "conservative"

	PromptTemplateMaxBytes = 16 << 10
	PromptSourceMaxBytes   = 64 << 10
)

// DefaultReplyDisclaimerText is the built-in AI-send disclaimer. The OSS build
// links to the public project site; the internal build keeps the company
// homepage (both resolved in internal/distribution).
// CC_STAND_DISCLAIMER_BASE_URL swaps the link without forking.
func DefaultReplyDisclaimerText() string {
	if base := strings.TrimSpace(os.Getenv(replyDisclaimerBaseURLEnv)); base != "" {
		return "来自 [cc-stand](" + strings.TrimRight(base, "/") + "/)"
	}
	return distribution.ReplyDisclaimerText()
}

type Config struct {
	DefaultProxyAgent     string                    `yaml:"default_proxy_agent,omitempty" json:"default_proxy_agent"`
	DefaultExecutionAgent string                    `yaml:"default_execution_agent,omitempty" json:"default_execution_agent"`
	GlobalExecutionRules  string                    `yaml:"global_execution_rules,omitempty" json:"global_execution_rules"`
	GlobalReplyRules      string                    `yaml:"global_reply_rules,omitempty" json:"global_reply_rules"`
	PromptProfile         PromptProfileConfig       `yaml:"prompt_profile,omitempty" json:"prompt_profile"`
	Runtime               RuntimeConfig             `yaml:"runtime" json:"runtime"`
	Agents                map[string]AgentConfig    `yaml:"agents" json:"agents"`
	Platforms             map[string]PlatformConfig `yaml:"platforms" json:"platforms"`
	Subscriptions         []SubscriptionConfig      `yaml:"subscriptions" json:"subscriptions"`
	Notifications         NotificationsConfig       `yaml:"notifications" json:"notifications"`
	A2A                   A2AConfig                 `yaml:"a2a" json:"a2a"`
	DeliveryRetry         DeliveryRetryConfig       `yaml:"delivery_retry,omitempty" json:"delivery_retry"`
}

// PromptProfileConfig selects two orthogonal Proxy prompt presets and stores
// the Markdown source produced from them. Source is the canonical editable
// document shared by WebUI, CLI, and skills. Empty Source keeps compatibility
// with older configs by compiling the selected built-in/override templates.
// On a subscription, empty role/risk fields inherit their global counterparts.
// AgentRole is deliberately separate: it controls cc-stand global-assistant
// privileges, while PromptProfile.Role only controls business working style.
type PromptProfileConfig struct {
	Role             string `yaml:"role,omitempty" json:"role,omitempty"`
	Risk             string `yaml:"risk,omitempty" json:"risk,omitempty"`
	Source           string `yaml:"source,omitempty" json:"source,omitempty"`
	RoleInstructions string `yaml:"role_instructions,omitempty" json:"role_instructions,omitempty"`
	RiskInstructions string `yaml:"risk_instructions,omitempty" json:"risk_instructions,omitempty"`
}

// DeliveryRetryConfig 控制出站 DWS 发送的有界重试策略（issue #688837）。
// 发送失败按性质三分类：瞬态（限流/网络）可重试；确定业务拒绝立即 failed；
// 结果不明（超时/中断）默认不重试，仅当 send_idempotent_replay 显式开启时
// 才凭 uuid 服务端去重做安全重放。零重复发送优先于送达率。
type DeliveryRetryConfig struct {
	// SendAttempts 是单条出站消息的总尝试次数上限（含首次）。<=0 用默认 3。
	SendAttempts int `yaml:"send_attempts,omitempty" json:"send_attempts,omitempty"`
	// SendRetryBackoff 是重试基础间隔，按 4 倍递增（默认 2s -> 2s/8s）。
	SendRetryBackoff time.Duration `yaml:"send_retry_backoff,omitempty" json:"send_retry_backoff,omitempty"`
	// SendIdempotentReplay 允许对结果不明的发送凭同一 uuid 重放；DWS 服务端
	// 对重复 uuid 直接拒绝（实测确认），重放不会产生第二条消息。
	// nil（未配置）= 默认开启；显式 false 关闭，仅保留 unknown 对账路径。
	SendIdempotentReplay *bool `yaml:"send_idempotent_replay,omitempty" json:"send_idempotent_replay,omitempty"`
}

// SendIdempotentReplayEnabled 解析三态开关：未配置时默认开启。
func (c DeliveryRetryConfig) SendIdempotentReplayEnabled() bool {
	return c.SendIdempotentReplay == nil || *c.SendIdempotentReplay
}

// Clone returns a detached configuration snapshot. Runtime code publishes
// these snapshots to HTTP/SSE readers so config updates never expose live
// slices, maps, or pointer fields while they are being replaced.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	out := *c
	out.Runtime.AutoSubscribeTypes = append([]string(nil), c.Runtime.AutoSubscribeTypes...)
	out.Runtime.SessionRotate.Enabled = cloneBool(c.Runtime.SessionRotate.Enabled)
	out.Agents = make(map[string]AgentConfig, len(c.Agents))
	for name, agent := range c.Agents {
		agent.Options = cloneStringAnyMap(agent.Options)
		out.Agents[name] = agent
	}
	out.Platforms = make(map[string]PlatformConfig, len(c.Platforms))
	for name, platform := range c.Platforms {
		platform.Options = cloneStringAnyMap(platform.Options)
		out.Platforms[name] = platform
	}
	out.Subscriptions = append([]SubscriptionConfig(nil), c.Subscriptions...)
	for i := range out.Subscriptions {
		sub := &out.Subscriptions[i]
		sub.Enabled = cloneBool(sub.Enabled)
		sub.ReplyDisclaimer = cloneBool(sub.ReplyDisclaimer)
		sub.AllowCrossSubscriptionCoordination = cloneBool(sub.AllowCrossSubscriptionCoordination)
		sub.TriggerKeywords = append([]string(nil), sub.TriggerKeywords...)
		sub.TriggerMatch = cloneTriggerMatch(sub.TriggerMatch)
		sub.HandoffRequires = cloneSubscriptionTemplateRequires(sub.HandoffRequires)
		sub.HandoffRequiresSelf = append([]string(nil), sub.HandoffRequiresSelf...)
		sub.Proxy.Options = cloneStringAnyMap(sub.Proxy.Options)
		sub.Execution.Options = cloneStringAnyMap(sub.Execution.Options)
	}
	out.A2A.Enabled = cloneBool(c.A2A.Enabled)
	out.A2A.Targets = append([]A2ATarget(nil), c.A2A.Targets...)
	out.DeliveryRetry.SendIdempotentReplay = cloneBool(c.DeliveryRetry.SendIdempotentReplay)
	return &out
}

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

// cloneTriggerMatch 深拷贝结构化触发条件树：运行时快照（Clone）必须与配置
// 对象完全脱离，HTTP/SSE 读者不能看到正在被替换的切片。
func cloneTriggerMatch(node *TriggerMatch) *TriggerMatch {
	if node == nil {
		return nil
	}
	out := *node
	out.All = cloneTriggerMatchList(node.All)
	out.Any = cloneTriggerMatchList(node.Any)
	out.In = append([]string(nil), node.In...)
	out.NotIn = append([]string(nil), node.NotIn...)
	return &out
}

func cloneTriggerMatchList(nodes []TriggerMatch) []TriggerMatch {
	if nodes == nil {
		return nil
	}
	out := make([]TriggerMatch, len(nodes))
	for i := range nodes {
		cloned := cloneTriggerMatch(&nodes[i])
		out[i] = *cloned
	}
	return out
}

// ConfigTopLevelJSONKeys 返回 Config 顶层字段的 JSON 键名，按结构体定义顺序。
// 供整份配置提交（PUT /api/config）判定 body 是否携带完整顶层键：新增顶层
// 字段自动进入要求集合，HTTP 层不需要维护第二份清单。
func ConfigTopLevelJSONKeys() []string {
	typ := reflect.TypeOf(Config{})
	keys := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" {
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		keys = append(keys, name)
	}
	return keys
}

func cloneStringAnyMap(values map[string]any) map[string]any {
	if values == nil {
		return nil
	}
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[key] = cloneConfigValue(value)
	}
	return out
}

func cloneConfigValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneStringAnyMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = cloneConfigValue(typed[i])
		}
		return out
	case []string:
		return append([]string(nil), typed...)
	default:
		return value
	}
}

// A2AConfig 控制 A2A（Agent2Agent）能力：
//   - 本地 A2A server（把显式配置的 agent 暴露成 A2A agent）
//   - `cc-stand a2a` 客户端可调用的命名外部目标
type A2AConfig struct {
	// Enabled 控制是否挂载本地 A2A server。nil（未设）= 自动：能解析出 backend 就挂。
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// BackendAgent 指定 A2A server 桥接到 agents 里的哪个 agent（按 key 名）。
	// 留空时不挂载本地 A2A server。
	BackendAgent string `yaml:"backend_agent,omitempty" json:"backend_agent,omitempty"`
	// CardName / CardDescription 覆盖 agent card 的展示信息（留空用默认）。
	CardName        string `yaml:"card_name,omitempty" json:"card_name,omitempty"`
	CardDescription string `yaml:"card_description,omitempty" json:"card_description,omitempty"`
	// AuthToken 若非空，则本地 /a2a 端点与 agent card 需带 Bearer <token> 才能访问。
	AuthToken string `yaml:"auth_token,omitempty" json:"auth_token,omitempty"`
	// Targets 注册命名的外部 A2A agent，供 `cc-stand a2a --target <name>` 使用。
	Targets []A2ATarget `yaml:"targets,omitempty" json:"targets,omitempty"`
}

// A2ATarget 是一个命名的 A2A 调用目标。
type A2ATarget struct {
	Name      string `yaml:"name" json:"name"`
	URL       string `yaml:"url" json:"url"`
	CardURL   string `yaml:"card_url,omitempty" json:"card_url,omitempty"`
	AuthToken string `yaml:"auth_token,omitempty" json:"auth_token,omitempty"`
}

// A2AServerEnabled 报告是否应挂载本地 A2A server。
func (a A2AConfig) A2AServerEnabled() bool {
	return a.Enabled == nil || *a.Enabled
}

// Target 按名查找已配置的外部 A2A 目标。
func (a A2AConfig) Target(name string) (A2ATarget, bool) {
	for _, t := range a.Targets {
		if t.Name == name {
			return t, true
		}
	}
	return A2ATarget{}, false
}

// NotificationsConfig 控制浏览器通知行为。
type NotificationsConfig struct {
	Enabled       bool `yaml:"enabled" json:"enabled"`
	ReplySent     bool `yaml:"reply_sent" json:"reply_sent"`
	DraftReady    bool `yaml:"draft_ready" json:"draft_ready"`
	ExecutionDone bool `yaml:"execution_done" json:"execution_done"`
	Failed        bool `yaml:"failed" json:"failed"`
	AgentNotify   bool `yaml:"agent_notify" json:"agent_notify"`
}

func yamlHasKey(node *yaml.Node, key string) bool {
	if node == nil || node.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return true
		}
	}
	return false
}

func jsonHasKey(data []byte, key string) bool {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return false
	}
	_, ok := raw[key]
	return ok
}

type RuntimeConfig struct {
	// UsageRetentionDays bounds only the token usage ledger; zero selects 90 days.
	UsageRetentionDays  int           `yaml:"usage_retention_days" json:"usage_retention_days"`
	DataDir             string        `yaml:"data_dir" json:"data_dir"`
	ListenInterval      time.Duration `yaml:"listen_interval" json:"listen_interval"`
	MessageProcessDelay time.Duration `yaml:"message_process_delay" json:"message_process_delay"`
	ServerAddr          string        `yaml:"server_addr" json:"server_addr"`
	// InboxTerminalRetention bounds how long terminal inbox rounds (sent /
	// ignored / superseded) stay resident in memory after their last activity.
	// Older terminal rounds are evicted from the in-memory State.Inbox; their
	// SQLite rows remain authoritative and are read back on demand. Zero means
	// "use the default" (see ApplyDefaults); a negative value disables eviction.
	InboxTerminalRetention time.Duration `yaml:"inbox_terminal_retention" json:"inbox_terminal_retention"`
	// MaxConcurrentSessions 限制同时运行的 agent turn 数（SVIP-3 并发闸）；
	// 超限 turn FIFO 排队不丢。未配置时用 DefaultMaxConcurrentSessions；
	// 显式 0 = 不限制。
	MaxConcurrentSessions int `yaml:"max_concurrent_sessions" json:"max_concurrent_sessions"`
	// SessionIdleRetention 是空闲 session 回收窗口（SVIP-3）：超龄未活动的
	// session 进程被回收，下条消息 resume 重建（resume 失败新建）。0 = 用
	// 默认值，负值 = 关闭回收。
	SessionIdleRetention time.Duration `yaml:"session_idle_retention" json:"session_idle_retention"`
	// HandoffWait 是 server 启动 bind 失败（EADDRINUSE）后，进程内等待在位者
	// 释放端口并接管的总时长上限（SVIP-1）。超时才以退出码 3 退出。
	// 0 = 用默认值（DefaultHandoffWait）；负值 = 关闭等待，恢复立即退 3 的
	// 旧行为。
	HandoffWait time.Duration `yaml:"handoff_wait" json:"handoff_wait"`
	// ExternalURL is the public URL when WebUI is exposed behind a reverse proxy
	// or port mapping. The origin CSRF check in handleSelfOverride also accepts
	// this host (and X-Forwarded-Host) in addition to r.Host, so browser requests
	// arriving through the proxy are not rejected as "origin mismatch".
	ExternalURL          string                     `yaml:"external_url,omitempty" json:"external_url,omitempty"`
	DefaultSubscriptions DefaultSubscriptionsConfig `yaml:"default_subscriptions" json:"default_subscriptions"`
	InlineEvents         bool                       `yaml:"inline_events" json:"inline_events"`
	ReplyDisclaimer      bool                       `yaml:"reply_disclaimer" json:"reply_disclaimer"`
	ReplyDisclaimerText  string                     `yaml:"reply_disclaimer_text,omitempty" json:"reply_disclaimer_text"`
	DreamEnabled         bool                       `yaml:"dream_enabled" json:"dream_enabled"`
	DreamTime            string                     `yaml:"dream_time" json:"dream_time"`
	DreamNetwork         bool                       `yaml:"dream_network" json:"dream_network"`
	ScheduleEnabled      bool                       `yaml:"schedule_enabled" json:"schedule_enabled"`
	SessionRotate        SessionRotateConfig        `yaml:"session_rotate" json:"session_rotate"`
	// AllowCrossSubscriptionCoordination is the initiation default inherited by enabled
	// user/group subscriptions. A subscription may explicitly override it in
	// either direction; this is deliberately not a global master switch.
	AllowCrossSubscriptionCoordination bool `yaml:"allow_cross_subscription_coordination" json:"allow_cross_subscription_coordination"`

	AutoSubscribeActive        bool     `yaml:"-" json:"-"`
	AutoSubscribeTypes         []string `yaml:"-" json:"-"`
	AutoSubscribeTriggerUnread bool     `yaml:"-" json:"-"`

	autoSubscribeActiveSet        bool
	autoSubscribeTypesSet         bool
	autoSubscribeTriggerUnreadSet bool
	defaultSubscriptionsSet       bool
	maxConcurrentSessionsSet      bool
	replyDisclaimerSet            bool
	replyDisclaimerTextSet        bool
	scheduleEnabledSet            bool
}

type DefaultSubscriptionsConfig struct {
	Direct        DefaultSubscriptionRule `yaml:"direct" json:"direct"`
	GroupMentions DefaultSubscriptionRule `yaml:"group_mentions" json:"group_mentions"`
}

type DefaultSubscriptionRule struct {
	Enabled    bool   `yaml:"enabled" json:"enabled"`
	FirstMatch string `yaml:"first_match" json:"first_match"`
	SendPolicy string `yaml:"send_policy" json:"send_policy"`
	// ReplyRules 只在默认发现创建订阅时快照进新订阅的 reply_rules，之后不回写。
	ReplyRules string `yaml:"reply_rules,omitempty" json:"reply_rules"`

	enabledSet bool
}

func (r *DefaultSubscriptionRule) UnmarshalYAML(value *yaml.Node) error {
	type rawRule struct {
		Enabled    bool   `yaml:"enabled"`
		FirstMatch string `yaml:"first_match"`
		SendPolicy string `yaml:"send_policy"`
		ReplyRules string `yaml:"reply_rules"`
	}
	var raw rawRule
	if err := value.Decode(&raw); err != nil {
		return err
	}
	r.Enabled = raw.Enabled
	r.FirstMatch = raw.FirstMatch
	r.SendPolicy = raw.SendPolicy
	r.ReplyRules = raw.ReplyRules
	r.enabledSet = yamlHasKey(value, "enabled")
	return nil
}

func (r *DefaultSubscriptionRule) UnmarshalJSON(data []byte) error {
	type rawRule DefaultSubscriptionRule
	var raw rawRule
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*r = DefaultSubscriptionRule(raw)
	r.enabledSet = jsonHasKey(data, "enabled")
	return nil
}

// SessionRotateConfig 控制 proxy session 因累积上下文过大而自动轮转的行为。
//
// 触发时机(三条互补路径):
//   - 上下文压力:每轮开始前检查 agent 上报的 InputTokens/ContextWindow,达到
//     agent 建议阈值时 rotate。
//   - 预防式:每轮 proxy turn 结束后 stat 对应 Claude Code CLI 的 session jsonl,
//     字节数超过 ThresholdBytes 就标记该订阅"下一轮开始前 rotate"。
//   - 响应式 fallback:当 Anthropic API 返回 6MB body 超限错误时(request body >
//     6291456 字节),立即紧急 rotate + 重跑当前 user turn 一次。
//
// Enabled 显式为 false 时三条路径全部关闭。
//
// Rotate 动作 = 触发一次做梦(DreamHandoff)把上下文摘要写入 memory/YYYY-MM-DD.md
// 追加段,然后清空 proxy 的 session-id,下一 turn 起新 Claude session,新 session 通过
// AGENTS.md Read Protocol 自然读入最新 memory 继承长期记忆。
//
// Enabled 用 *bool 是为了区分"未在 YAML 里指定"(nil,取默认 false)和"显式开启"
// (显式 true)。保守策略:功能涉及 API 调用成本和状态变更,需显式配置才启用。
type SessionRotateConfig struct {
	Enabled            *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	ThresholdBytes     int64 `yaml:"threshold_bytes" json:"threshold_bytes"`
	HandoffRecentTurns int   `yaml:"handoff_recent_turns" json:"handoff_recent_turns"`
}

// DefaultSessionRotateConfig 返回一份全部字段都填了合理默认值的配置。
// 用于 DefaultConfig() 初始化。ApplyDefaults 里则是"仅零值字段回填",
// 两者共享同一份数值来源(避免默认值飘)。
func DefaultSessionRotateConfig() SessionRotateConfig {
	on := true
	return SessionRotateConfig{
		Enabled:            &on,
		ThresholdBytes:     defaultSessionRotateThresholdBytes,
		HandoffRecentTurns: defaultSessionRotateHandoffRecentTurns,
	}
}

const (
	defaultSessionRotateThresholdBytes     = 4 * 1024 * 1024 // 4MB, Anthropic API 6MB body 上限留 2MB buffer
	defaultSessionRotateHandoffRecentTurns = 30

	// DefaultInboxTerminalRetention is how long terminal inbox rounds stay
	// resident in memory after their last activity before eviction (issue
	// #688576). SQLite rows are unaffected, so evicted rounds remain readable.
	DefaultInboxTerminalRetention = 7 * 24 * time.Hour
	DefaultUsageRetentionDays     = 90

	// DefaultMaxConcurrentSessions 限制同时运行的 agent turn 数（SVIP-3）。
	// 每个 turn 对应一个 agent 子进程（claude ~150MB+），6GB 无 swap 主机上
	// 8 个并发即 OOM；4 是保守默认。显式配置 0 = 不限制。
	DefaultMaxConcurrentSessions = 4

	// DefaultSessionIdleRetention 是空闲 session 回收窗口（SVIP-3）：超龄
	// 未活动的 session 进程被回收，下条消息 resume 重建。0 = 用默认值，
	// 负值 = 关闭回收。
	DefaultSessionIdleRetention = 30 * time.Minute

	// DefaultHandoffWait 是 bind 失败（EADDRINUSE）后进程内等待在位者释放
	// 端口并接管的默认总时长上限（SVIP-1）。取值覆盖一次典型升级窗口：
	// 旧实例退出、端口释放通常在分钟级完成；超时才退回退出码 3 由人介入。
	DefaultHandoffWait = 10 * time.Minute

	// minHandoffWait 是正数 runtime.handoff_wait 的下限。短于此的等待窗口
	// 覆盖不了一次退避重试周期（初始 2s），与直接关闭等待无区别。
	minHandoffWait = 10 * time.Second

	// minInboxTerminalRetention is the lower bound for a positive
	// runtime.inbox_terminal_retention. It mirrors EchoGuardWindow: terminal rounds
	// must stay resident at least as long as a guard may still reference them,
	// otherwise eviction could drop a round while its sent echo is still being
	// filtered, or while the same-turn duplicate gate could still cite it.
	minInboxTerminalRetention = EchoGuardWindow
)

// EchoGuardWindow is how far back bridge looks for this instance's own outbound when
// deciding whether a polled-back message is an echo, and — because the guards that
// use it scan only resident rounds — also the upper bound on any window a
// resident-only judgement may use. Consumers (all of them in bridge):
//
//   - outboundEchoFilterFor / outboundEchoEvidenceFor: the echo filter's content leg
//     (two ingestion paths) and the owner-reply guard's two evaluations;
//   - duplicateOutboundWindow: the same-turn duplicate outbound gate (G3).
//
// Exported so those call sites derive their value instead of restating `10 * time
// Minute` as a local literal: the invariant "a round the guard may reference is still
// resident" only holds while every one of them is <= minInboxTerminalRetention, and
// six independent literals kept that true by hand. See
// docs/bug-outbound-echo-reprocess.md and docs/duplicate-outbound-gate-design.md.
const EchoGuardWindow = 10 * time.Minute

// applyDefaults 只填零值字段;显式设置的字段不动。
// Enabled 用 *bool 区分,nil → 默认 false(保守策略,需显式开启);非 nil → 保留用户选择。
func (s *SessionRotateConfig) applyDefaults() {
	if s.Enabled == nil {
		on := true
		s.Enabled = &on
	}
	if s.ThresholdBytes <= 0 {
		s.ThresholdBytes = defaultSessionRotateThresholdBytes
	}
	if s.HandoffRecentTurns <= 0 {
		s.HandoffRecentTurns = defaultSessionRotateHandoffRecentTurns
	}
}

// IsEnabled 返回 rotation 机制是否启用。
// Enabled 为 nil 时返回 true(默认开启);显式配置 enabled: false 才关闭。
func (s SessionRotateConfig) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

func (r *RuntimeConfig) UnmarshalYAML(value *yaml.Node) error {
	type rawRuntime struct {
		UsageRetentionDays                 int                        `yaml:"usage_retention_days" json:"usage_retention_days"`
		DataDir                            string                     `yaml:"data_dir"`
		ListenInterval                     yaml.Node                  `yaml:"listen_interval"`
		MessageProcessDelay                yaml.Node                  `yaml:"message_process_delay"`
		InboxTerminalRetention             yaml.Node                  `yaml:"inbox_terminal_retention"`
		MaxConcurrentSessions              int                        `yaml:"max_concurrent_sessions"`
		SessionIdleRetention               yaml.Node                  `yaml:"session_idle_retention"`
		HandoffWait                        yaml.Node                  `yaml:"handoff_wait"`
		ServerAddr                         string                     `yaml:"server_addr"`
		ExternalURL                        string                     `yaml:"external_url"`
		AutoSubscribeActive                bool                       `yaml:"auto_subscribe_active_conversations"`
		AutoSubscribeTypes                 []string                   `yaml:"auto_subscribe_active_conversation_types"`
		AutoSubscribeTriggerUnread         bool                       `yaml:"auto_subscribe_trigger_unread"`
		DefaultSubscriptions               DefaultSubscriptionsConfig `yaml:"default_subscriptions"`
		InlineEvents                       bool                       `yaml:"inline_events"`
		ReplyDisclaimer                    bool                       `yaml:"reply_disclaimer"`
		ReplyDisclaimerText                string                     `yaml:"reply_disclaimer_text"`
		DreamEnabled                       bool                       `yaml:"dream_enabled"`
		DreamTime                          string                     `yaml:"dream_time"`
		DreamNetwork                       bool                       `yaml:"dream_network"`
		ScheduleEnabled                    bool                       `yaml:"schedule_enabled"`
		SessionRotate                      SessionRotateConfig        `yaml:"session_rotate"`
		AllowCrossSubscriptionCoordination bool                       `yaml:"allow_cross_subscription_coordination"`
	}
	var raw rawRuntime
	if err := value.Decode(&raw); err != nil {
		return err
	}
	r.UsageRetentionDays = raw.UsageRetentionDays
	r.DataDir = raw.DataDir
	r.ServerAddr = raw.ServerAddr
	r.ExternalURL = raw.ExternalURL
	r.AutoSubscribeActive = raw.AutoSubscribeActive
	r.AutoSubscribeTypes = raw.AutoSubscribeTypes
	r.AutoSubscribeTriggerUnread = raw.AutoSubscribeTriggerUnread
	r.autoSubscribeActiveSet = yamlHasKey(value, "auto_subscribe_active_conversations")
	r.autoSubscribeTypesSet = yamlHasKey(value, "auto_subscribe_active_conversation_types")
	r.autoSubscribeTriggerUnreadSet = yamlHasKey(value, "auto_subscribe_trigger_unread")
	r.DefaultSubscriptions = raw.DefaultSubscriptions
	r.defaultSubscriptionsSet = yamlHasKey(value, "default_subscriptions")
	r.InlineEvents = raw.InlineEvents
	r.ReplyDisclaimer = raw.ReplyDisclaimer
	r.ReplyDisclaimerText = raw.ReplyDisclaimerText
	r.replyDisclaimerSet = yamlHasKey(value, "reply_disclaimer")
	r.replyDisclaimerTextSet = yamlHasKey(value, "reply_disclaimer_text")
	r.DreamEnabled = raw.DreamEnabled
	r.DreamTime = raw.DreamTime
	r.DreamNetwork = raw.DreamNetwork
	r.ScheduleEnabled = raw.ScheduleEnabled
	r.scheduleEnabledSet = yamlHasKey(value, "schedule_enabled")
	r.SessionRotate = raw.SessionRotate
	r.AllowCrossSubscriptionCoordination = raw.AllowCrossSubscriptionCoordination
	r.MaxConcurrentSessions = raw.MaxConcurrentSessions
	r.maxConcurrentSessionsSet = yamlHasKey(value, "max_concurrent_sessions")
	// session_idle_retention（SVIP-3 空闲 session 回收窗口）。接受 Go duration
	// 字符串或裸整数（纳秒），与 inbox_terminal_retention 一致；负值合法，
	// 表示关闭回收。
	if raw.SessionIdleRetention.Value != "" {
		if d, err := time.ParseDuration(raw.SessionIdleRetention.Value); err == nil {
			r.SessionIdleRetention = d
		} else if n, err := strconv.ParseInt(raw.SessionIdleRetention.Value, 10, 64); err == nil {
			r.SessionIdleRetention = time.Duration(n)
		} else {
			return fmt.Errorf("invalid runtime.session_idle_retention %q", raw.SessionIdleRetention.Value)
		}
	}
	// handoff_wait（SVIP-1 端口接管等待上限）。接受 Go duration 字符串或裸整数
	// （纳秒），与 session_idle_retention 一致；负值合法，表示关闭等待、
	// 恢复立即退 3 的旧行为。正值下限在 Validate 中校验。
	if raw.HandoffWait.Value != "" {
		if d, err := time.ParseDuration(raw.HandoffWait.Value); err == nil {
			r.HandoffWait = d
		} else if n, err := strconv.ParseInt(raw.HandoffWait.Value, 10, 64); err == nil {
			r.HandoffWait = time.Duration(n)
		} else {
			return fmt.Errorf("invalid runtime.handoff_wait %q", raw.HandoffWait.Value)
		}
	}
	// inbox_terminal_retention（终态 inbox 内存保留窗口）。接受 Go duration 字符串
	// 或裸整数（纳秒），与 listen_interval 一致。负值合法，表示关闭逐出；
	// 正值下限在 Validate 中按回显守卫窗口校验。
	if raw.InboxTerminalRetention.Value != "" {
		if d, err := time.ParseDuration(raw.InboxTerminalRetention.Value); err == nil {
			r.InboxTerminalRetention = d
		} else if n, err := strconv.ParseInt(raw.InboxTerminalRetention.Value, 10, 64); err == nil {
			r.InboxTerminalRetention = time.Duration(n)
		} else {
			return fmt.Errorf("invalid runtime.inbox_terminal_retention %q", raw.InboxTerminalRetention.Value)
		}
	}
	if raw.ListenInterval.Value == "" {
		return nil
	}
	if d, err := time.ParseDuration(raw.ListenInterval.Value); err == nil {
		r.ListenInterval = d
	} else if n, err := strconv.ParseInt(raw.ListenInterval.Value, 10, 64); err == nil {
		r.ListenInterval = time.Duration(n)
	} else {
		return fmt.Errorf("invalid runtime.listen_interval %q", raw.ListenInterval.Value)
	}
	// message_process_delay
	if raw.MessageProcessDelay.Value != "" {
		if d, err := time.ParseDuration(raw.MessageProcessDelay.Value); err == nil {
			r.MessageProcessDelay = d
		} else if n, err := strconv.ParseInt(raw.MessageProcessDelay.Value, 10, 64); err == nil {
			r.MessageProcessDelay = time.Duration(n)
		} else {
			return fmt.Errorf("invalid runtime.message_process_delay %q", raw.MessageProcessDelay.Value)
		}
	}
	return nil
}

func (r *RuntimeConfig) UnmarshalJSON(data []byte) error {
	type rawRuntime struct {
		UsageRetentionDays                 int                        `yaml:"usage_retention_days" json:"usage_retention_days"`
		DataDir                            string                     `json:"data_dir"`
		ListenInterval                     time.Duration              `json:"listen_interval"`
		MessageProcessDelay                time.Duration              `json:"message_process_delay"`
		InboxTerminalRetention             time.Duration              `json:"inbox_terminal_retention"`
		MaxConcurrentSessions              int                        `json:"max_concurrent_sessions"`
		SessionIdleRetention               time.Duration              `json:"session_idle_retention"`
		HandoffWait                        time.Duration              `json:"handoff_wait"`
		ServerAddr                         string                     `json:"server_addr"`
		ExternalURL                        string                     `json:"external_url"`
		AutoSubscribeActive                bool                       `json:"auto_subscribe_active_conversations"`
		AutoSubscribeTypes                 []string                   `json:"auto_subscribe_active_conversation_types"`
		AutoSubscribeTriggerUnread         bool                       `json:"auto_subscribe_trigger_unread"`
		DefaultSubscriptions               DefaultSubscriptionsConfig `json:"default_subscriptions"`
		InlineEvents                       bool                       `json:"inline_events"`
		ReplyDisclaimer                    bool                       `json:"reply_disclaimer"`
		ReplyDisclaimerText                string                     `json:"reply_disclaimer_text"`
		DreamEnabled                       bool                       `json:"dream_enabled"`
		DreamTime                          string                     `json:"dream_time"`
		DreamNetwork                       bool                       `json:"dream_network"`
		ScheduleEnabled                    bool                       `json:"schedule_enabled"`
		SessionRotate                      SessionRotateConfig        `json:"session_rotate"`
		AllowCrossSubscriptionCoordination bool                       `json:"allow_cross_subscription_coordination"`
	}
	var raw rawRuntime
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	r.UsageRetentionDays = raw.UsageRetentionDays
	r.DataDir = raw.DataDir
	r.ListenInterval = raw.ListenInterval
	r.MessageProcessDelay = raw.MessageProcessDelay
	r.InboxTerminalRetention = raw.InboxTerminalRetention
	r.MaxConcurrentSessions = raw.MaxConcurrentSessions
	r.SessionIdleRetention = raw.SessionIdleRetention
	r.HandoffWait = raw.HandoffWait
	r.ServerAddr = raw.ServerAddr
	r.ExternalURL = raw.ExternalURL
	r.AutoSubscribeActive = raw.AutoSubscribeActive
	r.AutoSubscribeTypes = raw.AutoSubscribeTypes
	r.AutoSubscribeTriggerUnread = raw.AutoSubscribeTriggerUnread
	r.DefaultSubscriptions = raw.DefaultSubscriptions
	r.InlineEvents = raw.InlineEvents
	r.ReplyDisclaimer = raw.ReplyDisclaimer
	r.ReplyDisclaimerText = raw.ReplyDisclaimerText
	r.DreamEnabled = raw.DreamEnabled
	r.DreamTime = raw.DreamTime
	r.DreamNetwork = raw.DreamNetwork
	r.ScheduleEnabled = raw.ScheduleEnabled
	r.SessionRotate = raw.SessionRotate
	r.AllowCrossSubscriptionCoordination = raw.AllowCrossSubscriptionCoordination
	r.autoSubscribeActiveSet = jsonHasKey(data, "auto_subscribe_active_conversations")
	r.autoSubscribeTypesSet = jsonHasKey(data, "auto_subscribe_active_conversation_types")
	r.autoSubscribeTriggerUnreadSet = jsonHasKey(data, "auto_subscribe_trigger_unread")
	r.defaultSubscriptionsSet = jsonHasKey(data, "default_subscriptions")
	r.maxConcurrentSessionsSet = jsonHasKey(data, "max_concurrent_sessions")
	r.replyDisclaimerSet = jsonHasKey(data, "reply_disclaimer")
	r.replyDisclaimerTextSet = jsonHasKey(data, "reply_disclaimer_text")
	r.scheduleEnabledSet = jsonHasKey(data, "schedule_enabled")
	return nil
}

func (r RuntimeConfig) MarshalYAML() (any, error) {
	return struct {
		UsageRetentionDays                 int                        `yaml:"usage_retention_days"`
		DataDir                            string                     `yaml:"data_dir"`
		ListenInterval                     string                     `yaml:"listen_interval"`
		MessageProcessDelay                string                     `yaml:"message_process_delay"`
		InboxTerminalRetention             string                     `yaml:"inbox_terminal_retention"`
		MaxConcurrentSessions              int                        `yaml:"max_concurrent_sessions"`
		SessionIdleRetention               string                     `yaml:"session_idle_retention"`
		HandoffWait                        string                     `yaml:"handoff_wait"`
		ServerAddr                         string                     `yaml:"server_addr"`
		ExternalURL                        string                     `yaml:"external_url,omitempty"`
		DefaultSubscriptions               DefaultSubscriptionsConfig `yaml:"default_subscriptions"`
		InlineEvents                       bool                       `yaml:"inline_events"`
		ReplyDisclaimer                    bool                       `yaml:"reply_disclaimer"`
		ReplyDisclaimerText                string                     `yaml:"reply_disclaimer_text"`
		DreamEnabled                       bool                       `yaml:"dream_enabled"`
		DreamTime                          string                     `yaml:"dream_time"`
		DreamNetwork                       bool                       `yaml:"dream_network"`
		ScheduleEnabled                    bool                       `yaml:"schedule_enabled"`
		SessionRotate                      SessionRotateConfig        `yaml:"session_rotate"`
		AllowCrossSubscriptionCoordination bool                       `yaml:"allow_cross_subscription_coordination"`
	}{
		UsageRetentionDays:                 r.UsageRetentionDays,
		DataDir:                            r.DataDir,
		ListenInterval:                     r.ListenInterval.String(),
		MessageProcessDelay:                r.MessageProcessDelay.String(),
		InboxTerminalRetention:             r.InboxTerminalRetention.String(),
		MaxConcurrentSessions:              r.MaxConcurrentSessions,
		SessionIdleRetention:               r.SessionIdleRetention.String(),
		HandoffWait:                        r.HandoffWait.String(),
		ServerAddr:                         r.ServerAddr,
		ExternalURL:                        r.ExternalURL,
		DefaultSubscriptions:               r.DefaultSubscriptions,
		InlineEvents:                       r.InlineEvents,
		ReplyDisclaimer:                    r.ReplyDisclaimer,
		ReplyDisclaimerText:                r.ReplyDisclaimerText,
		DreamEnabled:                       r.DreamEnabled,
		DreamTime:                          r.DreamTime,
		DreamNetwork:                       r.DreamNetwork,
		ScheduleEnabled:                    r.ScheduleEnabled,
		SessionRotate:                      r.SessionRotate,
		AllowCrossSubscriptionCoordination: r.AllowCrossSubscriptionCoordination,
	}, nil
}

func (r *RuntimeConfig) SetScheduleEnabled(enabled bool) {
	r.ScheduleEnabled = enabled
	r.scheduleEnabledSet = true
}

func (r RuntimeConfig) ScheduleEnabledExplicit() bool {
	return r.scheduleEnabledSet
}

type AgentConfig struct {
	Type           string         `yaml:"type" json:"type"`
	WorkDir        string         `yaml:"work_dir" json:"work_dir"`
	PermissionMode string         `yaml:"permission_mode" json:"permission_mode"`
	SystemPrompt   string         `yaml:"system_prompt" json:"system_prompt"`
	Model          string         `yaml:"model" json:"model"`
	Options        map[string]any `yaml:"options" json:"options"`
}

type PlatformConfig struct {
	Type    string         `yaml:"type" json:"type"`
	Options map[string]any `yaml:"options" json:"options"`
}

type SubscriptionConfig struct {
	ID                  string              `yaml:"id" json:"id"`
	Name                string              `yaml:"name" json:"name"`
	OwnerName           string              `yaml:"owner_name,omitempty" json:"owner_name,omitempty"`
	AgentRole           string              `yaml:"agent_role,omitempty" json:"agent_role,omitempty"`
	PromptProfile       PromptProfileConfig `yaml:"prompt_profile,omitempty" json:"prompt_profile"`
	Platform            string              `yaml:"platform" json:"platform"`
	Source              SourceConfig        `yaml:"source" json:"source"`
	Mode                string              `yaml:"mode" json:"mode"`
	SendPolicy          string              `yaml:"send_policy" json:"send_policy"`
	ExecutionPolicy     string              `yaml:"execution_policy,omitempty" json:"execution_policy,omitempty"`
	Rules               string              `yaml:"rules" json:"rules"`
	ExecutionRules      string              `yaml:"execution_rules" json:"execution_rules"`
	ReplyRules          string              `yaml:"reply_rules" json:"reply_rules"`
	ReplyDisclaimer     *bool               `yaml:"reply_disclaimer,omitempty" json:"reply_disclaimer,omitempty"`
	ReplyDisclaimerText string              `yaml:"reply_disclaimer_text,omitempty" json:"reply_disclaimer_text,omitempty"`
	ProxyAgent          string              `yaml:"proxy_agent" json:"proxy_agent"`
	ExecutionAgent      string              `yaml:"execution_agent" json:"execution_agent"`
	Proxy               AgentConfig         `yaml:"proxy" json:"proxy"`
	ReplyMode           string              `yaml:"reply_mode,omitempty" json:"reply_mode,omitempty"`
	Execution           AgentConfig         `yaml:"execution" json:"execution"`
	Enabled             *bool               `yaml:"enabled" json:"enabled"`
	DreamEnabled        bool                `yaml:"dream_enabled,omitempty" json:"dream_enabled"`
	TriggerScope        string              `yaml:"trigger_scope,omitempty" json:"trigger_scope,omitempty"`
	TriggerKeywords     []string            `yaml:"trigger_keywords,omitempty" json:"trigger_keywords,omitempty"`
	// TriggerMatch 是 trigger_keywords 之外的结构化触发条件，在进 Proxy 之前
	// 做廉价过滤。两者同时配置时按 AND 叠加：关键词列表是「或」，结构化条件
	// 整体必须为真。nil 表示不配置，行为与旧配置逐字相同。
	// 形状、上限与失败模式见 docs/trigger-matcher-design.md。
	TriggerMatch *TriggerMatch `yaml:"trigger_match,omitempty" json:"trigger_match,omitempty"`
	// HandoffRequires 是规则模板 requires 导入后留下的对端能力声明。
	// nil 表示这份订阅没有声明；doctor 只对非空声明做预检。
	HandoffRequires *SubscriptionTemplateRequires `yaml:"handoff_requires,omitempty" json:"handoff_requires,omitempty"`
	// HandoffRequiresSelf 是本机构建要提供的能力，例如 handoff-id --stable-key。
	// 不拿去问 task-intake 的能力面。
	HandoffRequiresSelf []string `yaml:"handoff_requires_self,omitempty" json:"handoff_requires_self,omitempty"`
	ReactionEmoji       string   `yaml:"reaction_emoji,omitempty" json:"reaction_emoji,omitempty"`
	ReactionScope       string   `yaml:"reaction_scope,omitempty" json:"reaction_scope,omitempty"`
	AllowExtendedSend   bool     `yaml:"allow_extended_send" json:"allow_extended_send"`
	// AllowCrossSubscriptionCoordination overrides the runtime default for this
	// subscription initiation. nil inherits; true/false are explicit choices.
	// Receiving and scoped replies remain available regardless of this setting.
	AllowCrossSubscriptionCoordination *bool `yaml:"allow_cross_subscription_coordination,omitempty" json:"allow_cross_subscription_coordination,omitempty"`
	// SkipIfOwnerReplied 控制单聊里：若账号本人在触发消息之后已手动回复对方,
	// 则自动跳过本轮 AI 自动发送(auto/always)。nil 视为开启,显式 false 关闭。
	// 仅对单聊生效;群聊难以可靠判断本人回复的是哪条消息,暂不处理。
	//
	// 这是**发送时**闸：它防止 AI 在真人已经接手后重复外发。
	SkipIfOwnerReplied *bool `yaml:"skip_if_owner_replied,omitempty" json:"skip_if_owner_replied,omitempty"`
	// SkipPreRoundIfOwnerReplied 独立控制 **pre-round** 闸（agent 启动前就判定
	// 已回复、直接 ignored，省下一次 session 的 token）。
	//
	// 两道闸共用一个开关时只能全有或全无：同一钉钉账号被多个消费方共用
	//（例如云端数字员工实例 + 本机 cc-stand）时，另一个实例发出的 self 消息
	// 与本人手动回复在 DWS 层不可区分，pre-round 闸会把本机实例对单聊静默
	// 关掉；而关掉整个开关又同时失去了发送时的防重复安全网。拆开之后可以
	// 只关 pre-round、保留发送前再判一次。
	//
	// nil 继承 SkipIfOwnerReplied；显式 true/false 独立生效。
	SkipPreRoundIfOwnerReplied *bool  `yaml:"skip_pre_round_if_owner_replied,omitempty" json:"skip_pre_round_if_owner_replied,omitempty"`
	CreatedBy                  string `yaml:"created_by,omitempty" json:"created_by,omitempty"`
	DefaultSubscriptionKind    string `yaml:"default_subscription_kind,omitempty" json:"default_subscription_kind,omitempty"`
	allowExtendedSendSet       bool

	// CCID 只在运行时出现：这份配置是按某条 CC 叠加出来的（见 bridge/cc_engine.go），
	// 不落盘、不出接口。
	CCID string `yaml:"-" json:"-"`
}

func (s *SubscriptionConfig) UnmarshalYAML(value *yaml.Node) error {
	type plain SubscriptionConfig
	var decoded plain
	if err := value.Decode(&decoded); err != nil {
		return err
	}
	*s = SubscriptionConfig(decoded)
	s.allowExtendedSendSet = yamlHasKey(value, "allow_extended_send")
	return nil
}

func (s *SubscriptionConfig) UnmarshalJSON(data []byte) error {
	type plain SubscriptionConfig
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*s = SubscriptionConfig(decoded)
	s.allowExtendedSendSet = jsonHasKey(data, "allow_extended_send")
	return nil
}

// SetAllowExtendedSend records an explicit user choice. This is distinct from
// the default used when legacy configuration omits allow_extended_send.
func (s *SubscriptionConfig) SetAllowExtendedSend(allow bool) {
	s.AllowExtendedSend = allow
	s.allowExtendedSendSet = true
}

// ShouldSkipOwnerReplied reports whether AI auto-send should be skipped when the
// account owner already replied after the trigger message. Defaults to true when
// unset (nil), matching the conservative "don't double-reply" behavior.
//
// This is the **send-time** gate. See ShouldSkipPreRoundOwnerReplied for the
// independent pre-round gate.
func (s *SubscriptionConfig) ShouldSkipOwnerReplied() bool {
	return s.SkipIfOwnerReplied == nil || *s.SkipIfOwnerReplied
}

// ShouldSkipPreRoundOwnerReplied reports whether a round should be dropped
// before the agent starts because a self message already answered the peer.
//
// nil inherits the send-time switch so existing configuration keeps its current
// behavior; an explicit value decouples the two. Turning this off while
// ShouldSkipOwnerReplied stays on costs one agent session per already-answered
// round but keeps the round visible in the Inbox with a real decision instead of
// a silent pre-round ignore — which is what a same-account multi-instance
// deployment needs, because the pre-round check cannot tell "the human replied"
// from "another consumer of this account replied".
func (s *SubscriptionConfig) ShouldSkipPreRoundOwnerReplied() bool {
	if s.SkipPreRoundIfOwnerReplied == nil {
		return s.ShouldSkipOwnerReplied()
	}
	return *s.SkipPreRoundIfOwnerReplied
}

const (
	AgentRoleStandard          = "standard"
	AgentRoleGlobal            = "global"
	GlobalAgentGroupNameMarker = "cc-stand"
)

// SourceConfig preserves the existing YAML schema; platform owns the transport contract.
type SourceConfig = platformapi.Source

func DefaultPath() string {
	if v := os.Getenv("CC_STAND_CONFIG"); v != "" {
		return v
	}
	return filepath.Join(DefaultDataDir(), "config.yaml")
}

func DefaultDataDir() string {
	if v := os.Getenv("CC_STAND_DATA_DIR"); v != "" {
		return v
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		newDir := filepath.Join(home, ".cc-stand")
		oldDir := filepath.Join(home, ".stand")
		if _, err := os.Stat(newDir); os.IsNotExist(err) {
			if _, err := os.Stat(oldDir); err == nil {
				return oldDir
			}
		}
		return newDir
	}
	return "/tmp/cc-stand"
}

func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func Save(path string, cfg *Config) error {
	if path == "" {
		// 显式报错而非 fallback 到 DefaultPath()：空路径几乎总是调用方
		// 缺陷（如测试忘记传 configPath），静默写生产配置造成过真实事故。
		return fmt.Errorf("dingconfig: Save called with empty path")
	}
	// 落盘前的重复 ID 闸。Load 会因 duplicate subscription id 拒绝整份配置，
	// 后果是重启拒启、依赖装载配置的每一轮动作全部失败；这种事故必须在写盘前
	// 拦下，而不是等下次启动再炸。放在 ApplyDefaults 之前：拒绝写盘时调用方的
	// 内存态也不动（默认值补齐不改 ID，两种顺序判定等价）。只查重复（不查空 ID）：
	// 空 ID 仍由 Validate 拦，写盘路径上不因此弄坏存量调用方。
	if id, dup := duplicateSubscriptionID(cfg.Subscriptions); dup {
		return fmt.Errorf("dingconfig: refusing to save %s: duplicate subscription id %q (this config cannot be loaded back; the previous file is kept)", path, id)
	}
	cfg.ApplyDefaults()
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, data, 0o600)
}

// duplicateSubscriptionID 返回订阅列表里第一个重复出现的 ID。空 ID 不参与：
// 那是 Validate 管的“必填”问题，不是写盘闸要拦的冲突。它与 Validate 里的逐条
// 查重是同一条件的两个入口（读 / 写），改动时两处要一起看。
func duplicateSubscriptionID(subscriptions []SubscriptionConfig) (string, bool) {
	seen := make(map[string]bool, len(subscriptions))
	for _, s := range subscriptions {
		if s.ID == "" {
			continue
		}
		if seen[s.ID] {
			return s.ID, true
		}
		seen[s.ID] = true
	}
	return "", false
}

// WriteFileAtomic durably replaces path with data from a temporary file in the
// same directory. It is also used by startup migrations to restore an exact
// pre-transaction config snapshot after an injected or partial writer failure.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	if path == "" {
		return fmt.Errorf("dingconfig: atomic write called with empty path")
	}
	dir := filepath.Dir(path)
	if info, statErr := os.Stat(path); statErr == nil {
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	if mode == 0 {
		mode = 0o600
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.yaml.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := atomicReplaceFile(tmpPath, path); err != nil {
		return err
	}
	if dirHandle, err := os.Open(dir); err == nil {
		_ = dirHandle.Sync()
		_ = dirHandle.Close()
	}
	return nil
}

func Ensure(path string) (*Config, error) {
	cfg, err := Load(path)
	if err == nil {
		return cfg, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	cfg = DefaultConfig()
	if err := Save(path, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func DefaultConfig() *Config {
	dataDir := DefaultDataDir()
	return &Config{
		PromptProfile: PromptProfileConfig{
			Role: PromptRoleGeneral,
			Risk: PromptRiskBalanced,
		},
		Runtime: RuntimeConfig{
			UsageRetentionDays:      DefaultUsageRetentionDays,
			DataDir:                 dataDir,
			ListenInterval:          time.Second,
			ServerAddr:              ":8420",
			DefaultSubscriptions:    DefaultDefaultSubscriptionsConfig(),
			defaultSubscriptionsSet: true,
			ReplyDisclaimer:         true,
			ReplyDisclaimerText:     DefaultReplyDisclaimerText(),
			DreamTime:               "03:30",
			ScheduleEnabled:         true,
			scheduleEnabledSet:      true,
			SessionRotate:           DefaultSessionRotateConfig(),
		},
		Agents: map[string]AgentConfig{
			"subscription_proxy": {
				Type:    "claudecode",
				WorkDir: ".",
				// proxy 必须能在收到消息的当轮直接调用 stand reply/execute（Bash）。
				// plan 模式会强制先出计划+ExitPlanMode 才能动手，导致第一轮永远不回复
				// （停在空草稿，用户被迫重发），故默认放行本地 agent 工具权限。
				PermissionMode: "bypassPermissions",
				SystemPrompt:   "你是 cc-stand 的订阅代理，负责理解消息、转换任务、润色回复。",
			},
			"execution": {
				Type:           "claudecode",
				WorkDir:        ".",
				PermissionMode: "bypassPermissions",
				SystemPrompt:   "你是 cc-stand 的执行代理，负责完成代码和工程任务。你不能发送钉钉消息，只能返回执行结果。",
			},
		},
		Platforms: map[string]PlatformConfig{
			"dingtalkdws": {
				Type: "dingtalkdws",
				Options: map[string]any{
					"dws_bin": "~/.local/bin/dws",
				},
			},
		},
		Subscriptions: []SubscriptionConfig{},
		Notifications: NotificationsConfig{
			Enabled: true, ReplySent: true, DraftReady: true,
			ExecutionDone: true, Failed: true, AgentNotify: true,
		},
	}
}

// SetDefaultAgentType changes the agent type inherited by subscriptions that
// use the built-in proxy and execution templates. Explicit per-subscription
// agent selections and all other template settings remain unchanged.
func (c *Config) SetDefaultAgentType(agentType string) {
	if c.Agents == nil {
		c.Agents = map[string]AgentConfig{}
	}
	for _, name := range []string{"subscription_proxy", "execution"} {
		agent := c.Agents[name]
		agent.Type = agentType
		c.Agents[name] = agent
	}
}

func DefaultDefaultSubscriptionsConfig() DefaultSubscriptionsConfig {
	return DefaultSubscriptionsConfig{
		Direct:        defaultDefaultSubscriptionRule(),
		GroupMentions: defaultDefaultSubscriptionRule(),
	}
}

func defaultDefaultSubscriptionRule() DefaultSubscriptionRule {
	return DefaultSubscriptionRule{
		Enabled:    true,
		FirstMatch: FirstMatchCreateAndProcess,
		SendPolicy: SendPolicyApproval,
	}
}

func (c *Config) ApplyDefaults() {
	if c.PromptProfile.Role == "" {
		c.PromptProfile.Role = PromptRoleGeneral
	}
	if c.PromptProfile.Risk == "" {
		c.PromptProfile.Risk = PromptRiskBalanced
	}
	if c.Runtime.DataDir == "" {
		c.Runtime.DataDir = DefaultDataDir()
	}
	if c.Runtime.ListenInterval <= 0 {
		c.Runtime.ListenInterval = time.Second
	}
	if c.Runtime.UsageRetentionDays == 0 {
		c.Runtime.UsageRetentionDays = DefaultUsageRetentionDays
	}
	if c.Runtime.InboxTerminalRetention == 0 {
		c.Runtime.InboxTerminalRetention = DefaultInboxTerminalRetention
	}
	if !c.Runtime.maxConcurrentSessionsSet {
		c.Runtime.MaxConcurrentSessions = DefaultMaxConcurrentSessions
	}
	if c.Runtime.SessionIdleRetention == 0 {
		c.Runtime.SessionIdleRetention = DefaultSessionIdleRetention
	}
	if c.Runtime.HandoffWait == 0 {
		c.Runtime.HandoffWait = DefaultHandoffWait
	}
	if c.Runtime.ServerAddr == "" {
		c.Runtime.ServerAddr = ":8420"
	}
	c.Runtime.applyDefaultSubscriptionsDefaults()
	if !c.Runtime.replyDisclaimerSet {
		c.Runtime.ReplyDisclaimer = true
	}
	if !c.Runtime.replyDisclaimerTextSet {
		c.Runtime.ReplyDisclaimerText = DefaultReplyDisclaimerText()
	}
	if c.Runtime.DreamTime == "" {
		c.Runtime.DreamTime = "03:30"
	}
	if !c.Runtime.scheduleEnabledSet {
		c.Runtime.ScheduleEnabled = true
	}
	c.Runtime.SessionRotate.applyDefaults()
	if c.DeliveryRetry.SendAttempts <= 0 {
		c.DeliveryRetry.SendAttempts = 3
	}
	if c.DeliveryRetry.SendRetryBackoff <= 0 {
		c.DeliveryRetry.SendRetryBackoff = 2 * time.Second
	}
	if c.Agents == nil {
		c.Agents = map[string]AgentConfig{}
	}
	if c.Platforms == nil {
		c.Platforms = map[string]PlatformConfig{}
	}
	for _, name := range []string{"subscription_proxy", "execution"} {
		a, ok := c.Agents[name]
		if ok && autoDefaultsToBypassPermissions(a.Type) && a.PermissionMode == "auto" {
			a.PermissionMode = "bypassPermissions"
			c.Agents[name] = a
		}
	}
	for i := range c.Subscriptions {
		s := &c.Subscriptions[i]
		if !s.allowExtendedSendSet {
			s.AllowExtendedSend = true
		}
		if s.OwnerName != "" {
			s.Enabled = nil
		}
		if s.Platform == "" {
			s.Platform = "dingtalkdws"
		}
		if s.Mode == "" {
			s.Mode = ModeTranslatePrivate
		}
		if s.SendPolicy == "" {
			s.SendPolicy = SendPolicyApproval
		}
		if s.ExecutionPolicy == "" {
			s.ExecutionPolicy = ExecutionPolicyRequired
		}
		if s.ReactionScope == "" {
			s.ReactionScope = ReactionScopeTriggered
		}
		if s.ReplyRules == "" && s.Rules != "" {
			s.ReplyRules = s.Rules
		}
		if s.ProxyAgent == "" {
			s.ProxyAgent = c.DefaultAgentName("proxy")
		}
		if s.ExecutionAgent == "" {
			s.ExecutionAgent = c.DefaultAgentName("execution")
		}
		if s.ReplyMode == "" {
			s.ReplyMode = ReplyModeResultOnly
		}
	}
}

func (r *RuntimeConfig) applyDefaultSubscriptionsDefaults() {
	if !r.defaultSubscriptionsSet && (r.autoSubscribeActiveSet || r.autoSubscribeTypesSet || r.autoSubscribeTriggerUnreadSet) {
		r.DefaultSubscriptions = migrateLegacyDefaultSubscriptions(
			r.AutoSubscribeActive,
			r.autoSubscribeActiveSet,
			r.AutoSubscribeTypes,
			r.AutoSubscribeTriggerUnread,
			r.autoSubscribeTriggerUnreadSet,
		)
		return
	}
	if !r.defaultSubscriptionsSet {
		r.DefaultSubscriptions = disabledDefaultSubscriptionsConfig()
		return
	}
	r.DefaultSubscriptions.Direct.applyDefaults()
	r.DefaultSubscriptions.GroupMentions.applyDefaults()
}

func (r *DefaultSubscriptionRule) applyDefaults() {
	if !r.enabledSet {
		r.Enabled = true
	}
	r.FirstMatch = normalizeDefaultSubscriptionFirstMatch(r.FirstMatch)
	if r.FirstMatch == "" {
		r.FirstMatch = FirstMatchCreateAndProcess
	}
	if r.SendPolicy == "" {
		r.SendPolicy = SendPolicyApproval
	}
	r.ReplyRules = strings.TrimSpace(r.ReplyRules)
}

func migrateLegacyDefaultSubscriptions(active bool, activeSet bool, types []string, triggerUnread bool, triggerUnreadSet bool) DefaultSubscriptionsConfig {
	cfg := DefaultDefaultSubscriptionsConfig()
	if !activeSet || !active {
		cfg.Direct.Enabled = false
		cfg.GroupMentions.Enabled = false
		firstMatch := FirstMatchCreateAndProcess
		if triggerUnreadSet && !triggerUnread {
			firstMatch = FirstMatchCreatePassive
		}
		cfg.Direct.FirstMatch = firstMatch
		cfg.GroupMentions.FirstMatch = firstMatch
		return cfg
	}
	direct := legacyAutoSubscribeTypeAllowed(types, "user")
	group := legacyAutoSubscribeTypeAllowed(types, "group")
	cfg.Direct.Enabled = direct
	cfg.GroupMentions.Enabled = group
	firstMatch := FirstMatchCreateAndProcess
	if triggerUnreadSet && !triggerUnread {
		firstMatch = FirstMatchCreatePassive
	}
	cfg.Direct.FirstMatch = firstMatch
	cfg.GroupMentions.FirstMatch = firstMatch
	cfg.Direct.SendPolicy = SendPolicyApproval
	cfg.GroupMentions.SendPolicy = SendPolicyApproval
	return cfg
}

func disabledDefaultSubscriptionsConfig() DefaultSubscriptionsConfig {
	cfg := DefaultDefaultSubscriptionsConfig()
	cfg.Direct.Enabled = false
	cfg.GroupMentions.Enabled = false
	return cfg
}

func legacyAutoSubscribeTypeAllowed(types []string, sourceType string) bool {
	if len(types) == 0 {
		return true
	}
	for _, typ := range types {
		if typ == sourceType {
			return true
		}
	}
	return false
}

// DefaultAgentName returns the configured default profile without mutating subscriptions.
func (c *Config) DefaultAgentName(role string) string {
	if role == "execution" {
		if c.DefaultExecutionAgent != "" {
			return c.DefaultExecutionAgent
		}
		return "execution"
	}
	if c.DefaultProxyAgent != "" {
		return c.DefaultProxyAgent
	}
	return "subscription_proxy"
}

func (c *Config) Validate() error {
	if d := c.Runtime.UsageRetentionDays; d != 0 && (d < 30 || d > 36500) {
		return fmt.Errorf("runtime.usage_retention_days 必须在 30 至 36500 天之间，0 使用默认 90 天")
	}
	for field, name := range map[string]string{"default_proxy_agent": c.DefaultProxyAgent, "default_execution_agent": c.DefaultExecutionAgent} {
		if name != "" {
			if _, ok := c.Agents[name]; !ok {
				return fmt.Errorf("%s: agent profile %q not found", field, name)
			}
		}
	}

	if err := validatePromptProfile("prompt_profile", c.PromptProfile); err != nil {
		return err
	}
	// Zero means "use the default" and negative disables eviction; both are
	// exempt. A positive value below the echo guard window floor is rejected:
	// eviction could drop a terminal round while the outbound echo guard still
	// needs it (see docs/inbox-terminal-eviction-design.md).
	if v := c.Runtime.InboxTerminalRetention; v > 0 && v < minInboxTerminalRetention {
		return fmt.Errorf("runtime.inbox_terminal_retention %s is below the %s minimum (echo guard window); use at least %s, 0 for the default, or a negative value to disable eviction", v, minInboxTerminalRetention, minInboxTerminalRetention)
	}
	// Zero means "use the default" and negative disables the handoff wait
	// (SVIP-1, immediate rc=3); both are exempt.
	if v := c.Runtime.HandoffWait; v > 0 && v < minHandoffWait {
		return fmt.Errorf("runtime.handoff_wait %s is below the %s minimum; use at least %s, 0 for the default, or a negative value to disable the port handoff wait", v, minHandoffWait, minHandoffWait)
	}
	for _, typ := range c.Runtime.AutoSubscribeTypes {
		if typ != "user" && typ != "group" {
			return fmt.Errorf("runtime.auto_subscribe_active_conversation_types: invalid value %q (must be \"user\" or \"group\")", typ)
		}
	}
	if err := validateDefaultSubscriptionRule("runtime.default_subscriptions.direct", c.Runtime.DefaultSubscriptions.Direct); err != nil {
		return err
	}
	if err := validateDefaultSubscriptionRule("runtime.default_subscriptions.group_mentions", c.Runtime.DefaultSubscriptions.GroupMentions); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, s := range c.Subscriptions {
		if s.ID == "" {
			return fmt.Errorf("subscription id is required")
		}
		if seen[s.ID] {
			return fmt.Errorf("duplicate subscription id %q", s.ID)
		}
		seen[s.ID] = true
		if err := validatePromptProfile(fmt.Sprintf("subscription %q prompt_profile", s.ID), s.PromptProfile); err != nil {
			return err
		}
		if workDir := strings.TrimSpace(s.Proxy.WorkDir); workDir != "" {
			if err := ValidateProxyWorkDirIsolation(c.Runtime.DataDir, workDir); err != nil {
				return fmt.Errorf("subscription %q %w", s.ID, err)
			}
		}
		switch s.AgentRole {
		case "", AgentRoleStandard, AgentRoleGlobal:
			// valid; owner_name remains the legacy marker for the self subscription.
		default:
			return fmt.Errorf("subscription %q agent_role must be standard or global", s.ID)
		}
		if strings.TrimSpace(s.OwnerName) != "" && s.AgentRole == AgentRoleStandard {
			return fmt.Errorf("subscription %q is the self subscription and cannot use standard agent_role", s.ID)
		}
		if s.AgentRole == AgentRoleGlobal && s.Source.Type != "group" && strings.TrimSpace(s.OwnerName) == "" {
			return fmt.Errorf("subscription %q global agent_role requires a group source or the self subscription", s.ID)
		}
		if s.AgentRole == AgentRoleGlobal && strings.TrimSpace(s.OwnerName) == "" && !s.CanEnableGlobalAgent() {
			return fmt.Errorf("subscription %q global agent_role requires the group name to contain %q", s.ID, GlobalAgentGroupNameMarker)
		}
		switch s.ReplyMode {
		case "", ReplyModeFull, ReplyModeResultOnly:
			// valid
		default:
			return fmt.Errorf("subscription %q reply_mode must be full or result_only", s.ID)
		}
		switch s.SendPolicy {
		case SendPolicyApproval, SendPolicyAuto, SendPolicyAlways:
			// valid
		default:
			return fmt.Errorf("subscription %q send_policy must be approval, auto, or always", s.ID)
		}
		switch s.ExecutionPolicy {
		case "", ExecutionPolicyRequired, ExecutionPolicyAuto, ExecutionPolicyDisabled:
			// valid
		default:
			return fmt.Errorf("subscription %q execution_policy must be required, auto, or disabled", s.ID)
		}
		if s.Source.Type != "user" && s.Source.Type != "group" {
			return fmt.Errorf("subscription %q source.type must be user or group", s.ID)
		}
		if s.Source.Target == "" && s.Source.TargetOpenID == "" {
			return fmt.Errorf("subscription %q source target is required", s.ID)
		}
		pcfg := c.Platforms[s.Platform]
		isDWS := pcfg.Type == "dingtalkdws" || (pcfg.Type == "" && (s.Platform == "" || s.Platform == "dingtalkdws"))
		if isDWS && strings.Contains(s.Source.Profile, ",") {
			return fmt.Errorf("subscription %q source.profile must identify exactly one DWS profile", s.ID)
		}
		if isDWS && !IsReactionEmojiSetting(s.ReactionEmoji) {
			return fmt.Errorf("subscription %q reaction_emoji must be empty, %q, or a default DingTalk emoji name", s.ID, ReactionEmojiRandom)
		}
		if err := ValidateTriggerMatch(s.TriggerMatch); err != nil {
			return fmt.Errorf("subscription %q %w", s.ID, err)
		}
		if !IsReactionScopeSetting(s.ReactionScope) {
			return fmt.Errorf("subscription %q reaction_scope must be empty, %q, or %q", s.ID, ReactionScopeTriggered, ReactionScopeMentions)
		}
		if s.ReactionScope == ReactionScopeMentions && s.Source.Type != "group" {
			return fmt.Errorf("subscription %q reaction_scope %q requires a group source", s.ID, ReactionScopeMentions)
		}
	}
	a2aSeen := map[string]bool{}
	for _, t := range c.A2A.Targets {
		if t.Name == "" {
			return fmt.Errorf("a2a target name is required")
		}
		if a2aSeen[t.Name] {
			return fmt.Errorf("duplicate a2a target name %q", t.Name)
		}
		a2aSeen[t.Name] = true
		if t.URL == "" {
			return fmt.Errorf("a2a target %q url is required", t.Name)
		}
	}
	if c.A2A.BackendAgent != "" {
		if _, ok := c.Agents[c.A2A.BackendAgent]; !ok {
			return fmt.Errorf("a2a backend_agent %q not found in agents", c.A2A.BackendAgent)
		}
	}
	return c.validateProxyRoleAgents()
}

// ValidateProxyWorkDirIsolation ensures a tool-capable Proxy cannot receive an
// audit directory (or one of its ancestors) as its filesystem workspace.
func ValidateProxyWorkDirIsolation(dataDir, workDir string) error {
	resolvedWorkDir, err := canonicalPathForIsolation(ExpandPath(workDir))
	if err != nil {
		return fmt.Errorf("resolve proxy.work_dir: %w", err)
	}
	auditDir, err := canonicalPathForIsolation(filepath.Join(ExpandPath(dataDir), "audit"))
	if err != nil {
		return fmt.Errorf("resolve cc-stand audit directory: %w", err)
	}
	if pathContains(resolvedWorkDir, auditDir) || pathContains(auditDir, resolvedWorkDir) {
		return fmt.Errorf("proxy.work_dir must not overlap or contain the cc-stand audit directory")
	}
	return nil
}

// canonicalPathForIsolation resolves every existing path component and only
// appends a not-yet-created suffix. Errors other than a missing leaf fail
// closed, so permission and symlink-resolution failures cannot become an
// authorization bypass.
func canonicalPathForIsolation(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	probe := filepath.Clean(absolute)
	var suffix []string
	for {
		_, statErr := os.Lstat(probe)
		if statErr == nil {
			resolved, resolveErr := filepath.EvalSymlinks(probe)
			if resolveErr != nil {
				return "", resolveErr
			}
			for index := len(suffix) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, suffix[index])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(statErr) {
			return "", statErr
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return "", statErr
		}
		suffix = append(suffix, filepath.Base(probe))
		probe = parent
	}
}

func pathContains(parent, child string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func validatePromptProfile(name string, profile PromptProfileConfig) error {
	switch strings.TrimSpace(profile.Role) {
	case "", PromptRoleGeneral, PromptRoleOperations, PromptRoleHR, PromptRoleEngineering, PromptRoleHandoff:
		// Empty means the built-in default globally, and inheritance on a subscription.
	default:
		return fmt.Errorf("%s.role must be general, operations, hr, engineering, or handoff", name)
	}
	switch strings.TrimSpace(profile.Risk) {
	case "", PromptRiskPermissive, PromptRiskBalanced, PromptRiskConservative:
		// Empty means the built-in default globally, and inheritance on a subscription.
	default:
		return fmt.Errorf("%s.risk must be permissive, balanced, or conservative", name)
	}
	if len(profile.RoleInstructions) > PromptTemplateMaxBytes {
		return fmt.Errorf("%s.role_instructions exceeds %d bytes", name, PromptTemplateMaxBytes)
	}
	if len(profile.RiskInstructions) > PromptTemplateMaxBytes {
		return fmt.Errorf("%s.risk_instructions exceeds %d bytes", name, PromptTemplateMaxBytes)
	}
	if len(profile.Source) > PromptSourceMaxBytes {
		return fmt.Errorf("%s.source exceeds %d bytes", name, PromptSourceMaxBytes)
	}
	return nil
}

func validateDefaultSubscriptionRule(name string, rule DefaultSubscriptionRule) error {
	switch normalizeDefaultSubscriptionFirstMatch(rule.FirstMatch) {
	case FirstMatchCreateAndProcess, FirstMatchCreatePassive:
		// valid
	default:
		return fmt.Errorf("%s.first_match must be create_and_process or create_passive", name)
	}
	switch rule.SendPolicy {
	case SendPolicyApproval, SendPolicyAuto, SendPolicyAlways:
		// valid
	default:
		return fmt.Errorf("%s.send_policy must be approval, auto, or always", name)
	}
	return nil
}

func normalizeDefaultSubscriptionFirstMatch(firstMatch string) string {
	if firstMatch == FirstMatchCreateOnly {
		return FirstMatchCreatePassive
	}
	return firstMatch
}

func (s SubscriptionConfig) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// EffectiveAllowCrossSubscriptionCoordination returns the subscription's
// effective source-side authorization. The runtime value is an overridable
// default, not a master gate: an explicit subscription value always wins.
func (s SubscriptionConfig) EffectiveAllowCrossSubscriptionCoordination(runtime RuntimeConfig) bool {
	if s.AllowCrossSubscriptionCoordination != nil {
		return *s.AllowCrossSubscriptionCoordination
	}
	return runtime.AllowCrossSubscriptionCoordination
}

// CrossSubscriptionCoordinationEnabled is the canonical source eligibility
// check used by Prompt projection, Bridge authorization, and delivery fences.
// Global administrators already have this capability. Standard subscriptions
// use the explicit/inherited initiation switch. Enabled receivers and scoped
// replies do not require initiation eligibility.
func (c *Config) CrossSubscriptionCoordinationEnabled(sub SubscriptionConfig) bool {
	if c == nil {
		return false
	}
	return sub.IsEnabled() && (sub.Source.Type == "user" || sub.Source.Type == "group") &&
		(sub.IsGlobalAgent() || sub.EffectiveAllowCrossSubscriptionCoordination(c.Runtime))
}

func (s SubscriptionConfig) HasTriggerKeywords() bool {
	return len(s.TriggerKeywords) > 0
}

// EffectiveAgentRole keeps legacy owner_name self subscriptions working while
// allowing trusted group conversations to opt into the global assistant role.
func (s SubscriptionConfig) EffectiveAgentRole() string {
	if strings.TrimSpace(s.OwnerName) != "" || s.AgentRole == AgentRoleGlobal {
		return AgentRoleGlobal
	}
	return AgentRoleStandard
}

func (s SubscriptionConfig) IsGlobalAgent() bool {
	return s.EffectiveAgentRole() == AgentRoleGlobal
}

// CanEnableGlobalAgent is an intent guard for trusted group entry points.
// Authorization still depends on the runtime DWS self identity check.
func (s SubscriptionConfig) CanEnableGlobalAgent() bool {
	return s.Source.Type == "group" && strings.Contains(strings.ToLower(s.Name), GlobalAgentGroupNameMarker)
}

// trigger_scope 的四个合法取值。关键词不是 scope：`trigger_keywords` 是在
// scope 命中之后叠加的过滤器，写成 `trigger_scope: keywords` 会静默回落为
// others（参见 Config.Lint）。
const (
	TriggerScopeAll    = "all"
	TriggerScopeOthers = "others"
	TriggerScopeMe     = "me"
	TriggerScopeNone   = "none"
)

// EffectiveTriggerScope returns the trigger scope, defaulting to "others".
//
// The legal value set lives in ValidTriggerScope alone: keeping a second copy of
// the case list here is how a value can be accepted in one place and silently
// defaulted in the other.
func (s SubscriptionConfig) EffectiveTriggerScope() string {
	// The empty string is valid but means "unset", so it still takes the default.
	if s.TriggerScope != "" && ValidTriggerScope(s.TriggerScope) {
		return s.TriggerScope
	}
	return TriggerScopeOthers
}

// ValidTriggerScope reports whether value is an accepted trigger_scope. The
// empty string is valid and means "use the default".
func ValidTriggerScope(value string) bool {
	switch value {
	case "", TriggerScopeAll, TriggerScopeOthers, TriggerScopeMe, TriggerScopeNone:
		return true
	default:
		return false
	}
}

// ConfigWarning is a non-fatal configuration problem: the value still works, but
// almost certainly not the way the operator meant.
//
// Validate rejects configuration that cannot be honored at all. Warnings cover
// the other failure class — a value that silently falls back to a default.
// Those cannot be hard errors: Load validates, so rejecting an already-written
// config would stop the server from booting. An unknown trigger_scope is the
// concrete case: shipped documentation once showed `trigger_scope: keywords`,
// which silently became `others` and changed which messages start a round.
type ConfigWarning struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Lint returns the soft configuration warnings for this config. It never
// mutates the receiver and never returns an error.
func (c Config) Lint() []ConfigWarning {
	var warnings []ConfigWarning
	for _, s := range c.Subscriptions {
		if !ValidTriggerScope(s.TriggerScope) {
			warnings = append(warnings, ConfigWarning{
				Path: fmt.Sprintf("subscriptions[%s].trigger_scope", s.ID),
				Message: fmt.Sprintf(
					"trigger_scope %q 不是有效值，已回落为 %q；有效值：%s/%s/%s/%s。trigger_keywords 是叠加过滤，不是 trigger_scope 的取值",
					s.TriggerScope, TriggerScopeOthers, TriggerScopeAll, TriggerScopeOthers, TriggerScopeMe, TriggerScopeNone),
			})
		}
		warnings = append(warnings, TriggerMatchMeWitnessWarnings(
			fmt.Sprintf("subscriptions[%s].trigger_match", s.ID), s.TriggerMatch)...)
	}
	return warnings
}

func (s SubscriptionConfig) EffectiveReactionScope() string {
	if s.ReactionScope == ReactionScopeMentions {
		return ReactionScopeMentions
	}
	return ReactionScopeTriggered
}

func (a AgentConfig) ToOptions(fallbackWorkDir string) map[string]any {
	opts := map[string]any{}
	for k, v := range a.Options {
		opts[k] = v
	}
	if a.Type == "qwenwork" && fallbackWorkDir != "" {
		if dir, _ := opts["auth_dir"].(string); dir == "" {
			opts["auth_dir"] = filepath.Join(fallbackWorkDir, "qwenwork")
		}
	}
	if a.Type == "pi" && fallbackWorkDir != "" {
		if dir, _ := opts["session_root"].(string); dir == "" {
			opts["session_root"] = filepath.Join(fallbackWorkDir, "pi", "sessions")
		}
	}
	workDir := a.WorkDir
	if workDir == "" {
		workDir = fallbackWorkDir
	}
	if workDir != "" {
		opts["work_dir"] = workDir
	}
	if a.PermissionMode != "" {
		opts["mode"] = a.PermissionMode
	}
	if a.SystemPrompt != "" {
		opts["system_prompt"] = a.SystemPrompt
	}
	if a.Model != "" {
		opts["model"] = a.Model
	}
	return opts
}

func autoDefaultsToBypassPermissions(agentType string) bool {
	switch agentType {
	case "claudecode", "qoder", "qoderclicn", "qwenwork", "kimi", "traecli", "antigravity", "qwen":
		return true
	default:
		return false
	}
}

func ExpandPath(path string) string {
	if path == "" {
		return path
	}
	if path == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
	}
	if len(path) > 1 && path[:2] == "~/" {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}
