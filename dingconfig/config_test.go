package dingconfig

import (
	"encoding/json"
	"github.com/alibaba/cc-stand/internal/distribution"

	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDefaultConfigUsesClaudecodeAgents(t *testing.T) {
	cfg := DefaultConfig()
	for _, name := range []string{"subscription_proxy", "execution"} {
		if got := cfg.Agents[name].Type; got != "claudecode" {
			t.Fatalf("default agent %q type = %q, want claudecode", name, got)
		}
	}
}

func TestSubscriptionConfigHasNoResponsePlanField(t *testing.T) {
	typ := reflect.TypeOf(SubscriptionConfig{})
	if _, ok := typ.FieldByName("ResponsePlanEnabled"); ok {
		t.Fatal("retired response plan config field is still present")
	}
	data, err := yaml.Marshal(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(data)), "response_plan") {
		t.Fatalf("default config still exposes retired protocol:\n%s", data)
	}
}

func TestGlobalRulesPersistAndLegacyConfigDefaultsToEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := DefaultConfig()
	cfg.GlobalExecutionRules = "先执行测试"
	cfg.GlobalReplyRules = "回复保持简短"
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.GlobalExecutionRules != "先执行测试" || loaded.GlobalReplyRules != "回复保持简短" {
		t.Fatalf("loaded global rules = (%q, %q)", loaded.GlobalExecutionRules, loaded.GlobalReplyRules)
	}

	legacyPath := filepath.Join(dir, "legacy.yaml")
	if err := os.WriteFile(legacyPath, []byte("runtime:\n  data_dir: "+dir+"\nagents: {}\nplatforms: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacy, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("Load(legacy) error = %v", err)
	}
	if legacy.GlobalExecutionRules != "" || legacy.GlobalReplyRules != "" {
		t.Fatalf("legacy global rules = (%q, %q), want empty", legacy.GlobalExecutionRules, legacy.GlobalReplyRules)
	}
}

func TestSourceProfileYAMLRoundTrip(t *testing.T) {
	source := SourceConfig{Type: "group", Target: "cid-1", ConversationID: "cid-1", Profile: "corp-secondary"}
	data, err := yaml.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "profile: corp-secondary") {
		t.Fatalf("yaml output missing profile: %s", data)
	}
	if !strings.Contains(string(data), "conversation_id: cid-1") {
		t.Fatalf("yaml output missing conversation_id: %s", data)
	}
	var decoded SourceConfig
	if err := yaml.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != source {
		t.Fatalf("decoded source = %#v, want %#v", decoded, source)
	}
}

func TestValidateRejectsCSVSourceProfile(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:         "sub-profile",
		Name:       "跨组织群",
		Platform:   "dingtalkdws",
		Source:     SourceConfig{Type: "group", Target: "cid-1", Profile: "corp-a,corp-b"},
		SendPolicy: SendPolicyApproval,
	}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "exactly one DWS profile") {
		t.Fatalf("Validate() error = %v, want source.profile validation error", err)
	}
}

func TestSetDefaultAgentTypePreservesTemplateSettingsAndSubscriptionOverrides(t *testing.T) {
	cfg := DefaultConfig()
	proxy := cfg.Agents["subscription_proxy"]
	proxy.Model = "custom-proxy-model"
	cfg.Agents["subscription_proxy"] = proxy
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:             "sub-explicit",
		ProxyAgent:     "codex",
		ExecutionAgent: "qoder",
	}}

	cfg.SetDefaultAgentType("qoder")

	if got := cfg.Agents["subscription_proxy"]; got.Type != "qoder" || got.Model != "custom-proxy-model" {
		t.Fatalf("proxy template = %+v, want qoder with existing model preserved", got)
	}
	if got := cfg.Agents["execution"].Type; got != "qoder" {
		t.Fatalf("execution template type = %q, want qoder", got)
	}
	if got := cfg.Subscriptions[0]; got.ProxyAgent != "codex" || got.ExecutionAgent != "qoder" {
		t.Fatalf("explicit subscription agents changed: %+v", got)
	}
}

func TestSubscriptionEffectiveAgentRole(t *testing.T) {
	tests := []struct {
		name string
		sub  SubscriptionConfig
		want string
	}{
		{name: "default", sub: SubscriptionConfig{}, want: AgentRoleStandard},
		{name: "explicit global", sub: SubscriptionConfig{AgentRole: AgentRoleGlobal}, want: AgentRoleGlobal},
		{name: "legacy self", sub: SubscriptionConfig{OwnerName: "有怀"}, want: AgentRoleGlobal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.sub.EffectiveAgentRole(); got != tt.want {
				t.Fatalf("EffectiveAgentRole() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSubscriptionAllowExtendedSendDefaultsOnAndPreservesExplicitFalse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
agents: {}
platforms: {}
subscriptions:
  - id: sub-default
    name: 默认开启
    platform: dingtalkdws
    source:
      type: group
      target: cid-default
    send_policy: approval
  - id: sub-disabled
    name: 显式关闭
    platform: dingtalkdws
    source:
      type: group
      target: cid-disabled
    send_policy: approval
    allow_extended_send: false
`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Subscriptions[0].AllowExtendedSend {
		t.Fatal("allow_extended_send should default to true when omitted")
	}
	if cfg.Subscriptions[1].AllowExtendedSend {
		t.Fatal("allow_extended_send=false should be preserved")
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Subscriptions[0].AllowExtendedSend {
		t.Fatal("defaulted allow_extended_send should stay true after save")
	}
	if reloaded.Subscriptions[1].AllowExtendedSend {
		t.Fatal("explicit allow_extended_send=false should survive save and reload")
	}
}

func TestSubscriptionAllowExtendedSendJSONPresence(t *testing.T) {
	var omitted SubscriptionConfig
	if err := json.Unmarshal([]byte(`{"id":"omitted"}`), &omitted); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Subscriptions: []SubscriptionConfig{omitted}}
	cfg.ApplyDefaults()
	if !cfg.Subscriptions[0].AllowExtendedSend {
		t.Fatal("JSON without allow_extended_send should default to true")
	}

	var disabled SubscriptionConfig
	if err := json.Unmarshal([]byte(`{"id":"disabled","allow_extended_send":false}`), &disabled); err != nil {
		t.Fatal(err)
	}
	cfg = Config{Subscriptions: []SubscriptionConfig{disabled}}
	cfg.ApplyDefaults()
	if cfg.Subscriptions[0].AllowExtendedSend {
		t.Fatal("explicit JSON allow_extended_send=false should be preserved")
	}
}

func TestValidateSubscriptionAgentRole(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:         "sub-group",
		AgentRole:  "admin",
		Platform:   "dingtalkdws",
		Source:     SourceConfig{Type: "group", Target: "cid-1"},
		Mode:       ModeTranslatePrivate,
		SendPolicy: SendPolicyApproval,
	}}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "agent_role") {
		t.Fatalf("Validate() error = %v, want agent_role validation error", err)
	}
}

func TestValidateRejectsGlobalRoleForOrdinaryDirectSubscription(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:         "sub-direct",
		AgentRole:  AgentRoleGlobal,
		Platform:   "dingtalkdws",
		Source:     SourceConfig{Type: "user", Target: "user-1"},
		Mode:       ModeTranslatePrivate,
		SendPolicy: SendPolicyApproval,
	}}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "group source") {
		t.Fatalf("Validate() error = %v, want global group validation error", err)
	}
}

func TestValidateGlobalGroupRoleRequiresCCStandNameMarker(t *testing.T) {
	tests := []struct {
		name      string
		groupName string
		wantErr   bool
	}{
		{name: "missing marker", groupName: "工程群", wantErr: true},
		{name: "contains marker", groupName: "工程群 cc-stand", wantErr: false},
		{name: "case insensitive", groupName: "CC-STAND 控制群", wantErr: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Subscriptions = []SubscriptionConfig{{
				ID:         "sub-group",
				Name:       tt.groupName,
				AgentRole:  AgentRoleGlobal,
				Platform:   "dingtalkdws",
				Source:     SourceConfig{Type: "group", Target: "cid-1"},
				Mode:       ModeTranslatePrivate,
				SendPolicy: SendPolicyApproval,
			}}
			cfg.ApplyDefaults()
			err := cfg.Validate()
			if tt.wantErr && (err == nil || !strings.Contains(err.Error(), "group name")) {
				t.Fatalf("Validate() error = %v, want group name validation error", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
		})
	}
}

func TestReplyDisclaimerDefaultsToAITagEnabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Runtime.ReplyDisclaimer {
		t.Fatal("runtime.reply_disclaimer should default to true")
	}
	if cfg.Runtime.ReplyDisclaimerText != DefaultReplyDisclaimerText() {
		t.Fatalf("runtime.reply_disclaimer_text = %q, want default link suffix", cfg.Runtime.ReplyDisclaimerText)
	}
}

func TestReplyDisclaimerDefaultFollowsDistribution(t *testing.T) {
	original := distribution.Distribution
	t.Cleanup(func() { distribution.Distribution = original })
	t.Setenv(replyDisclaimerBaseURLEnv, "")

	distribution.Distribution = distribution.OSS
	if got, want := DefaultReplyDisclaimerText(), "来自 [cc-stand]("+distribution.DefaultPublicSite+")"; got != want {
		t.Fatalf("oss disclaimer = %q, want %q", got, want)
	}

	// The public source carries no internal site value: without the overlay's
	// distribution_internal.go the internal build resolves through BaseURL(),
	// which the overlay repo pins to the injected literal.
	distribution.Distribution = distribution.Internal
	if got := DefaultReplyDisclaimerText(); got != "来自 [cc-stand]("+distribution.BaseURL()+")" {
		t.Fatalf("internal disclaimer = %q, want the BaseURL-derived text", got)
	}

	t.Setenv(replyDisclaimerBaseURLEnv, "https://example.test/")
	if got, want := DefaultReplyDisclaimerText(), "来自 [cc-stand](https://example.test/)"; got != want {
		t.Fatalf("env disclaimer = %q, want %q", got, want)
	}
}

func TestScheduleEnabledDefaultsAndExplicitFalse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Runtime.ScheduleEnabled {
		t.Fatal("runtime.schedule_enabled should default to true")
	}

	path = filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  schedule_enabled: false
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.ScheduleEnabled {
		t.Fatal("runtime.schedule_enabled=false should be preserved")
	}
}

func TestSetScheduleEnabledPersistsExplicitFalseForLegacyConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Runtime.SetScheduleEnabled(false)
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Runtime.ScheduleEnabled {
		t.Fatal("schedule_enabled=false should persist for legacy config")
	}
	saved := string(mustReadFile(t, path))
	if !strings.Contains(saved, "schedule_enabled: false") {
		t.Fatalf("saved config should contain explicit schedule_enabled: false\n%s", saved)
	}
}

func TestDefaultSubscriptionsDefaultToEnabledApproval(t *testing.T) {
	cfg := DefaultConfig()
	direct := cfg.Runtime.DefaultSubscriptions.Direct
	group := cfg.Runtime.DefaultSubscriptions.GroupMentions
	if !direct.Enabled || !group.Enabled {
		t.Fatalf("default subscriptions should be enabled: direct=%v group=%v", direct.Enabled, group.Enabled)
	}
	if !reflect.DeepEqual(direct.When, CCWhen{TriggerScope: TriggerScopeOthers}) {
		t.Fatalf("direct when = %#v, want others", direct.When)
	}
	if !reflect.DeepEqual(group.When, CCWhen{TriggerScope: TriggerScopeOthers, TriggerKeywords: []string{"{me}"}}) {
		t.Fatalf("group_mentions when = %#v, want others + {me}", group.When)
	}
	for name, rule := range map[string]DefaultSubscriptionRule{"direct": direct, "group_mentions": group} {
		if rule.StandID != "" || rule.Prompt != "" || rule.Boundary.SendPolicy != "" || rule.Boundary.AllowedActions != nil {
			t.Fatalf("%s factory rule = %#v, want own stand / no prompt / approval / all actions", name, rule)
		}
	}
}

func TestLegacyConfigWithoutDefaultSubscriptionsStaysDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	// 未在 YAML 里出现 session_rotate 段 → 走默认(enabled=true, 4MB, 30 turns)
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	direct := cfg.Runtime.DefaultSubscriptions.Direct
	group := cfg.Runtime.DefaultSubscriptions.GroupMentions
	if direct.Enabled || group.Enabled {
		t.Fatalf("legacy config without explicit default_subscriptions should stay disabled: direct=%v group=%v", direct.Enabled, group.Enabled)
	}
	if !cfg.Runtime.SessionRotate.IsEnabled() {
		t.Errorf("SessionRotate should default to enabled")
	}
	if cfg.Runtime.SessionRotate.ThresholdBytes != defaultSessionRotateThresholdBytes {
		t.Errorf("ThresholdBytes = %d, want %d",
			cfg.Runtime.SessionRotate.ThresholdBytes, defaultSessionRotateThresholdBytes)
	}
	if cfg.Runtime.SessionRotate.HandoffRecentTurns != defaultSessionRotateHandoffRecentTurns {
		t.Errorf("HandoffRecentTurns = %d, want %d",
			cfg.Runtime.SessionRotate.HandoffRecentTurns, defaultSessionRotateHandoffRecentTurns)
	}
}

func TestLegacyAutoSubscribeConfigMigratesToDefaultSubscriptions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  auto_subscribe_active_conversations: true
  auto_subscribe_active_conversation_types:
    - group
  auto_subscribe_trigger_unread: false
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.DefaultSubscriptions.Direct.Enabled {
		t.Fatal("legacy group-only types should disable direct default subscription")
	}
	group := cfg.Runtime.DefaultSubscriptions.GroupMentions
	if !group.Enabled {
		t.Fatal("legacy group type should enable group_mentions default subscription")
	}
	if !reflect.DeepEqual(group.When, CCWhen{TriggerScope: TriggerScopeNone, TriggerKeywords: []string{"{me}"}}) {
		t.Fatalf("group when = %#v, want none + {me} (建立但先不处理)", group.When)
	}
	if group.Boundary.SendPolicy != "" {
		t.Fatalf("group boundary.send_policy = %q, want empty (approval)", group.Boundary.SendPolicy)
	}
	if group.Prompt != "" || cfg.Runtime.DefaultSubscriptions.Direct.Prompt != "" {
		t.Fatalf("legacy migration must not invent prompt: %#v", cfg.Runtime.DefaultSubscriptions)
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "auto_subscribe_") {
		t.Fatalf("saved config should not contain legacy auto_subscribe fields:\n%s", string(data))
	}
	if !strings.Contains(string(data), "default_subscriptions:") {
		t.Fatalf("saved config should contain default_subscriptions:\n%s", string(data))
	}
}

// 旧键 first_match / send_policy / reply_rules 只读：读到时映射到新字段，保存后只剩新键。
func TestLoadLegacyDefaultSubscriptionKeysMapToCCShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  default_subscriptions:
    direct:
      enabled: true
      first_match: create_only
      send_policy: always
      reply_rules: "  私聊回复简短，先给结论  "
    group_mentions:
      enabled: false
      first_match: create_and_process
      send_policy: approval
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	direct := cfg.Runtime.DefaultSubscriptions.Direct
	if !direct.Enabled {
		t.Fatal("direct default subscription should be enabled")
	}
	if !reflect.DeepEqual(direct.When, CCWhen{TriggerScope: TriggerScopeNone}) {
		t.Fatalf("direct when = %#v, want none (create_only)", direct.When)
	}
	if direct.Boundary.SendPolicy != SendPolicyAlways || direct.Prompt != "私聊回复简短，先给结论" {
		t.Fatalf("direct rule = %#v, want always + trimmed prompt", direct)
	}
	group := cfg.Runtime.DefaultSubscriptions.GroupMentions
	if group.Enabled {
		t.Fatal("group_mentions default subscription should be disabled")
	}
	if !reflect.DeepEqual(group.When, DefaultSubscriptionWhen(DefaultSubscriptionKindGroupMentions)) || group.Boundary.SendPolicy != "" || group.Prompt != "" {
		t.Fatalf("group_mentions rule = %#v, want factory when / approval / no prompt", group)
	}

	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []string{"first_match", "reply_rules", "create_only"} {
		if strings.Contains(string(data), legacy) {
			t.Fatalf("saved config should not keep legacy key %q:\n%s", legacy, string(data))
		}
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reloaded.Runtime.DefaultSubscriptions.Direct.Clone(), direct.Clone()) {
		t.Fatalf("direct rule after save+load = %#v, want %#v", reloaded.Runtime.DefaultSubscriptions.Direct, direct)
	}
}

func TestDefaultSubscriptionsJSONSurvivesDefaults(t *testing.T) {
	var rt RuntimeConfig
	if err := json.Unmarshal([]byte(`{
  "default_subscriptions": {
    "direct": {"enabled": false, "first_match": "create_and_process", "send_policy": "approval"},
    "group_mentions": {"enabled": true, "first_match": "create_only", "send_policy": "auto", "reply_rules": "  保持简短  "}
  }
}`), &rt); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Runtime: rt}
	cfg.ApplyDefaults()
	if cfg.Runtime.DefaultSubscriptions.Direct.Enabled {
		t.Fatal("JSON direct enabled=false should be preserved")
	}
	group := cfg.Runtime.DefaultSubscriptions.GroupMentions
	if !group.Enabled {
		t.Fatal("JSON group_mentions enabled=true should be preserved")
	}
	if !reflect.DeepEqual(group.When, CCWhen{TriggerScope: TriggerScopeNone, TriggerKeywords: []string{"{me}"}}) {
		t.Fatalf("group_mentions when = %#v, want none + {me}", group.When)
	}
	if group.Boundary.SendPolicy != SendPolicyAuto || group.Prompt != "保持简短" {
		t.Fatalf("group_mentions rule = %#v, want auto + trimmed prompt", group)
	}
}

// 新键和旧键同时出现时以新键为准。
func TestDefaultSubscriptionNewKeysWinOverLegacyKeys(t *testing.T) {
	var rt RuntimeConfig
	if err := json.Unmarshal([]byte(`{
  "default_subscriptions": {
    "direct": {"enabled": true, "first_match": "create_passive", "send_policy": "always", "reply_rules": "旧",
      "when": {"trigger_scope": "all"}, "prompt": "新", "boundary": {"allowed_actions": null, "send_policy": "auto"}},
    "group_mentions": {"enabled": true}
  }
}`), &rt); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Runtime: rt}
	cfg.ApplyDefaults()
	direct := cfg.Runtime.DefaultSubscriptions.Direct
	if direct.When.TriggerScope != TriggerScopeAll || direct.Prompt != "新" || direct.Boundary.SendPolicy != SendPolicyAuto {
		t.Fatalf("direct rule = %#v, want the new keys", direct)
	}
}

// CC 形状的默认规则存进 YAML 再读回来不走样：allowed_actions 的空列表和没写意思相反。
func TestDefaultSubscriptionRuleYAMLRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := DefaultConfig()
	cfg.Runtime.DataDir = "/tmp/cc-stand-test"
	if cfg.Runtime.SetDefaultSubscriptionRule("no_such_kind", DefaultSubscriptionRule{}) {
		t.Fatal("unknown kind accepted")
	}
	if !cfg.Runtime.SetDefaultSubscriptionRule(DefaultSubscriptionKindDirect, DefaultSubscriptionRule{
		Enabled: false, StandID: "stand_1", Prompt: "先给结论",
		When: CCWhen{TriggerScope: TriggerScopeAll, TriggerKeywords: []string{"紧急"}, ReactionEmoji: "收到",
			TriggerMatch: &TriggerMatch{Contains: "发布"}},
		Boundary: DefaultSubscriptionBoundary{AllowedActions: []string{}, SendPolicy: SendPolicyAuto},
	}) {
		t.Fatal("direct kind rejected")
	}
	// 明确写的 enabled=false 不被 ApplyDefaults 改回去
	cfg.ApplyDefaults()
	if cfg.Runtime.DefaultSubscriptions.Direct.Enabled {
		t.Fatal("ApplyDefaults re-enabled an explicitly disabled rule")
	}
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Boundary.AllowedActions = []string{"reply"}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v\n%s", err, mustReadFile(t, path))
	}
	// 只整理信息、请求批准：边界里只有一个空列表，也不能被当成没写而省掉
	infoOnly := cfg.Clone()
	infoOnly.Runtime.DefaultSubscriptions.Direct.Boundary = DefaultSubscriptionBoundary{AllowedActions: []string{}}
	if err := Save(path, infoOnly); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(path); err != nil || got.Runtime.DefaultSubscriptions.Direct.Boundary.AllowedActions == nil {
		t.Fatalf("empty allowed_actions without send_policy came back as nil (%v):\n%s", err, mustReadFile(t, path))
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	want := cfg.Runtime.DefaultSubscriptions
	got := reloaded.Runtime.DefaultSubscriptions
	if !reflect.DeepEqual(got.Direct.Clone(), want.Direct.Clone()) {
		t.Fatalf("direct = %#v, want %#v\n%s", got.Direct, want.Direct, mustReadFile(t, path))
	}
	if got.Direct.Boundary.AllowedActions == nil {
		t.Fatalf("empty allowed_actions came back as nil:\n%s", mustReadFile(t, path))
	}
	if !reflect.DeepEqual(got.GroupMentions.Boundary.AllowedActions, []string{"reply"}) || !got.GroupMentions.Enabled {
		t.Fatalf("group_mentions = %#v", got.GroupMentions)
	}
	// 出厂规则不写 allowed_actions：读回来仍是 nil（全部允许）
	reloaded.Runtime.DefaultSubscriptions.GroupMentions.Boundary.AllowedActions = nil
	if err := Save(path, reloaded); err != nil {
		t.Fatal(err)
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Runtime.DefaultSubscriptions.GroupMentions.Boundary.AllowedActions != nil {
		t.Fatalf("nil allowed_actions came back as %#v", again.Runtime.DefaultSubscriptions.GroupMentions.Boundary.AllowedActions)
	}
	// Clone 不共享切片，也不把空列表变成 nil
	clone := reloaded.Clone()
	clone.Runtime.DefaultSubscriptions.Direct.When.TriggerKeywords[0] = "改了"
	if reloaded.Runtime.DefaultSubscriptions.Direct.When.TriggerKeywords[0] != "紧急" || clone.Runtime.DefaultSubscriptions.Direct.Boundary.AllowedActions == nil {
		t.Fatalf("clone shares or loses default rule slices: %#v", clone.Runtime.DefaultSubscriptions.Direct)
	}
}

func TestSessionRotateExplicitDisable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	// 显式 enabled: false → 保留 false,不被 applyDefaults 覆盖
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  session_rotate:
    enabled: false
    threshold_bytes: 5242880
    handoff_recent_turns: 50
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.SessionRotate.IsEnabled() {
		t.Errorf("explicit enabled=false should be preserved (IsEnabled=%v)",
			cfg.Runtime.SessionRotate.IsEnabled())
	}
	if cfg.Runtime.SessionRotate.ThresholdBytes != 5242880 {
		t.Errorf("threshold_bytes = %d, want 5242880", cfg.Runtime.SessionRotate.ThresholdBytes)
	}
	if cfg.Runtime.SessionRotate.HandoffRecentTurns != 50 {
		t.Errorf("handoff_recent_turns = %d, want 50", cfg.Runtime.SessionRotate.HandoffRecentTurns)
	}
}

func TestLegacyAutoSubscribeJSONTriggerUnreadFalseDoesNotEnableDefaults(t *testing.T) {
	var rt RuntimeConfig
	if err := json.Unmarshal([]byte(`{"auto_subscribe_trigger_unread":false}`), &rt); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Runtime: rt}
	cfg.ApplyDefaults()
	if cfg.Runtime.DefaultSubscriptions.Direct.Enabled || cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled {
		t.Fatalf("legacy trigger_unread=false alone should not enable default subscriptions: %#v", cfg.Runtime.DefaultSubscriptions)
	}
	if got := cfg.Runtime.DefaultSubscriptions.Direct.When.TriggerScope; got != TriggerScopeNone {
		t.Fatalf("direct when.trigger_scope = %q, want none", got)
	}
	if got := cfg.Runtime.DefaultSubscriptions.GroupMentions.When.TriggerScope; got != TriggerScopeNone {
		t.Fatalf("group when.trigger_scope = %q, want none", got)
	}
}

func TestSessionRotateExplicitEnable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	// 显式 enabled: true → 保留 true,不被 applyDefaults 覆盖成 false
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  session_rotate:
    enabled: true
    threshold_bytes: 2097152
    handoff_recent_turns: 20
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Runtime.SessionRotate.IsEnabled() {
		t.Errorf("explicit enabled=true should be preserved (IsEnabled=%v)",
			cfg.Runtime.SessionRotate.IsEnabled())
	}
	if cfg.Runtime.SessionRotate.ThresholdBytes != 2097152 {
		t.Errorf("threshold_bytes = %d, want 2097152", cfg.Runtime.SessionRotate.ThresholdBytes)
	}
	if cfg.Runtime.SessionRotate.HandoffRecentTurns != 20 {
		t.Errorf("handoff_recent_turns = %d, want 20", cfg.Runtime.SessionRotate.HandoffRecentTurns)
	}
}

func TestReplyDisclaimerExplicitFalseSurvivesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  reply_disclaimer: false
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.ReplyDisclaimer {
		t.Fatal("explicit runtime.reply_disclaimer=false should be preserved")
	}
}

func TestReplyDisclaimerJSONExplicitFalseSurvivesDefaults(t *testing.T) {
	var rt RuntimeConfig
	if err := json.Unmarshal([]byte(`{"reply_disclaimer":false}`), &rt); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Runtime: rt}
	cfg.ApplyDefaults()
	if cfg.Runtime.ReplyDisclaimer {
		t.Fatal("JSON runtime.reply_disclaimer=false should be preserved")
	}
}

func TestReplyDisclaimerTextExplicitEmptySurvivesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`runtime:
  data_dir: /tmp/cc-stand-test
  reply_disclaimer_text: ""
agents: {}
platforms: {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.ReplyDisclaimerText != "" {
		t.Fatalf("runtime.reply_disclaimer_text = %q, want explicit empty", cfg.Runtime.ReplyDisclaimerText)
	}

	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Runtime.ReplyDisclaimerText != "" {
		t.Fatalf("reloaded runtime.reply_disclaimer_text = %q, want explicit empty", reloaded.Runtime.ReplyDisclaimerText)
	}
}

func TestReplyDisclaimerTextJSONExplicitEmptySurvivesDefaults(t *testing.T) {
	var rt RuntimeConfig
	if err := json.Unmarshal([]byte(`{"reply_disclaimer_text":""}`), &rt); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Runtime: rt}
	cfg.ApplyDefaults()
	if cfg.Runtime.ReplyDisclaimerText != "" {
		t.Fatalf("runtime.reply_disclaimer_text = %q, want explicit empty", cfg.Runtime.ReplyDisclaimerText)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestRuntimeConfigExternalURLRoundTrip 覆盖 external_url 经 YAML/JSON 保存与加载不丢失。
func TestRuntimeConfigExternalURLRoundTrip(t *testing.T) {
	r := RuntimeConfig{ServerAddr: ":8420", ExternalURL: "https://pub.example.com/cc-stand"}
	out, err := yaml.Marshal(r)
	if err != nil {
		t.Fatalf("yaml marshal: %v", err)
	}
	if !strings.Contains(string(out), "external_url:") {
		t.Fatalf("yaml output missing external_url: %s", out)
	}
	var r2 RuntimeConfig
	if err := yaml.Unmarshal(out, &r2); err != nil {
		t.Fatalf("yaml unmarshal: %v", err)
	}
	if r2.ExternalURL != r.ExternalURL {
		t.Errorf("yaml round-trip ExternalURL = %q, want %q", r2.ExternalURL, r.ExternalURL)
	}
	jb, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	if !strings.Contains(string(jb), "external_url") {
		t.Fatalf("json output missing external_url: %s", jb)
	}
	var r3 RuntimeConfig
	if err := json.Unmarshal(jb, &r3); err != nil {
		t.Fatalf("json unmarshal: %v", err)
	}
	if r3.ExternalURL != r.ExternalURL {
		t.Errorf("json round-trip ExternalURL = %q, want %q", r3.ExternalURL, r.ExternalURL)
	}
}

func TestConfigCloneIsDetached(t *testing.T) {
	cfg := DefaultConfig()
	enabled := true
	disclaimer := false
	cfg.Runtime.AutoSubscribeTypes = []string{"user"}
	cfg.Platforms["dingtalkdws"] = PlatformConfig{Options: map[string]any{
		"profiles": []any{"corp-a", map[string]any{"nested": "value"}},
	}}
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:                  "sub-clone",
		Enabled:             &enabled,
		ReplyDisclaimer:     &disclaimer,
		TriggerKeywords:     []string{"{me}"},
		HandoffRequires:     &SubscriptionTemplateRequires{Peer: "task-intake", Capabilities: []string{"mr_review_admit"}},
		HandoffRequiresSelf: []string{SelfHandoffCapabilityStableKey},
		Proxy:               AgentConfig{Options: map[string]any{"nested": map[string]any{"value": "original"}}},
	}}
	clone := cfg.Clone()
	clone.Runtime.AutoSubscribeTypes[0] = "group"
	*clone.Subscriptions[0].Enabled = false
	*clone.Subscriptions[0].ReplyDisclaimer = true
	clone.Subscriptions[0].TriggerKeywords[0] = "changed"
	clone.Subscriptions[0].HandoffRequires.Capabilities[0] = "changed"
	clone.Subscriptions[0].HandoffRequiresSelf[0] = "changed"
	clone.Subscriptions[0].Proxy.Options["nested"].(map[string]any)["value"] = "changed"
	clone.Platforms["dingtalkdws"].Options["profiles"].([]any)[1].(map[string]any)["nested"] = "changed"
	if cfg.Runtime.AutoSubscribeTypes[0] != "user" || !*cfg.Subscriptions[0].Enabled || *cfg.Subscriptions[0].ReplyDisclaimer {
		t.Fatalf("clone mutation changed scalar/pointer fields in original: %#v", cfg)
	}
	if cfg.Subscriptions[0].TriggerKeywords[0] != "{me}" || cfg.Subscriptions[0].HandoffRequires.Capabilities[0] != "mr_review_admit" || cfg.Subscriptions[0].HandoffRequiresSelf[0] != SelfHandoffCapabilityStableKey || cfg.Subscriptions[0].Proxy.Options["nested"].(map[string]any)["value"] != "original" {
		t.Fatalf("clone mutation changed subscription slices/maps in original: %#v", cfg.Subscriptions[0])
	}
	profiles := cfg.Platforms["dingtalkdws"].Options["profiles"].([]any)
	if profiles[1].(map[string]any)["nested"] != "value" {
		t.Fatalf("clone mutation changed nested platform options in original: %#v", profiles)
	}
}

func TestCrossSubscriptionCoordinationDefaultsAndInheritance(t *testing.T) {
	if DefaultConfig().Runtime.AllowCrossSubscriptionCoordination {
		t.Fatal("cross-subscription coordination must default off")
	}
	on, off := true, false
	tests := []struct {
		name     string
		global   bool
		override *bool
		want     bool
	}{
		{name: "global off inherit", global: false, want: false},
		{name: "global off explicit on", global: false, override: &on, want: true},
		{name: "global on inherit", global: true, want: true},
		{name: "global on explicit off", global: true, override: &off, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Runtime: RuntimeConfig{AllowCrossSubscriptionCoordination: tt.global}}
			sub := SubscriptionConfig{Source: SourceConfig{Type: "user"}, AgentRole: AgentRoleStandard, AllowCrossSubscriptionCoordination: tt.override}
			if got := cfg.CrossSubscriptionCoordinationEnabled(sub); got != tt.want {
				t.Fatalf("effective coordination = %v, want %v", got, tt.want)
			}
		})
	}
	if (&Config{}).CrossSubscriptionCoordinationEnabled(SubscriptionConfig{}) {
		t.Fatal("zero config unexpectedly enables coordination")
	}
	var nilConfig *Config
	if nilConfig.CrossSubscriptionCoordinationEnabled(SubscriptionConfig{AllowCrossSubscriptionCoordination: &on}) {
		t.Fatal("nil config must fail closed even with an override")
	}
	group := SubscriptionConfig{Source: SourceConfig{Type: "group"}, AgentRole: AgentRoleStandard, AllowCrossSubscriptionCoordination: &on}
	if !(&Config{}).CrossSubscriptionCoordinationEnabled(group) {
		t.Fatalf("standard group subscription was not enabled: %#v", group)
	}
	for _, sub := range []SubscriptionConfig{
		{Source: SourceConfig{Type: "channel"}, AgentRole: AgentRoleStandard, AllowCrossSubscriptionCoordination: &on},
		{Source: SourceConfig{Type: "user"}, AgentRole: AgentRoleStandard, Enabled: &off, AllowCrossSubscriptionCoordination: &on},
	} {
		if (&Config{}).CrossSubscriptionCoordinationEnabled(sub) {
			t.Fatalf("ineligible subscription was enabled: %#v", sub)
		}
	}
	for _, sub := range []SubscriptionConfig{
		{Source: SourceConfig{Type: "user"}, AgentRole: AgentRoleGlobal, AllowCrossSubscriptionCoordination: &on},
		{Source: SourceConfig{Type: "group"}, AgentRole: AgentRoleGlobal, AllowCrossSubscriptionCoordination: &on},
		{Source: SourceConfig{Type: "user"}, AgentRole: AgentRoleGlobal, AllowCrossSubscriptionCoordination: &off},
		{Source: SourceConfig{Type: "group"}, AgentRole: AgentRoleGlobal},
		{Source: SourceConfig{Type: "user"}, AgentRole: AgentRoleStandard, OwnerName: "me", AllowCrossSubscriptionCoordination: &on},
	} {
		if !(&Config{}).CrossSubscriptionCoordinationEnabled(sub) {
			t.Fatalf("eligible subscription role was not enabled: %#v", sub)
		}
	}
}

func TestCrossSubscriptionCoordinationYAMLJSONAndCloneRoundTrip(t *testing.T) {
	on := true
	cfg := DefaultConfig()
	cfg.Runtime.AllowCrossSubscriptionCoordination = true
	cfg.Subscriptions = []SubscriptionConfig{{
		ID: "coord-source", Name: "source", Platform: "dingtalkdws",
		Source: SourceConfig{Type: "user", Target: "user-1"}, SendPolicy: SendPolicyApproval,
		AllowCrossSubscriptionCoordination: &on,
	}}

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data := mustReadFile(t, path)
	if !strings.Contains(string(data), "allow_cross_subscription_coordination: true") {
		t.Fatalf("YAML missing coordination fields:\n%s", data)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Runtime.AllowCrossSubscriptionCoordination || loaded.Subscriptions[0].AllowCrossSubscriptionCoordination == nil || !*loaded.Subscriptions[0].AllowCrossSubscriptionCoordination {
		t.Fatalf("YAML round trip lost coordination config: %#v", loaded)
	}

	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Config
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Runtime.AllowCrossSubscriptionCoordination || decoded.Subscriptions[0].AllowCrossSubscriptionCoordination == nil || !*decoded.Subscriptions[0].AllowCrossSubscriptionCoordination {
		t.Fatalf("JSON round trip lost coordination config: %#v", decoded)
	}

	clone := cfg.Clone()
	*clone.Subscriptions[0].AllowCrossSubscriptionCoordination = false
	if !*cfg.Subscriptions[0].AllowCrossSubscriptionCoordination {
		t.Fatal("config clone aliases coordination override")
	}
}

func TestCrossSubscriptionCoordinationOverrideTriStateRoundTrip(t *testing.T) {
	on, off := true, false
	for _, tt := range []struct {
		name  string
		value *bool
	}{
		{name: "inherit"},
		{name: "on", value: &on},
		{name: "off", value: &off},
	} {
		t.Run(tt.name, func(t *testing.T) {
			input := SubscriptionConfig{AllowCrossSubscriptionCoordination: tt.value}
			yamlData, err := yaml.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var yamlOutput SubscriptionConfig
			if err := yaml.Unmarshal(yamlData, &yamlOutput); err != nil {
				t.Fatal(err)
			}
			jsonData, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var jsonOutput SubscriptionConfig
			if err := json.Unmarshal(jsonData, &jsonOutput); err != nil {
				t.Fatal(err)
			}
			for format, output := range map[string]*bool{
				"yaml": yamlOutput.AllowCrossSubscriptionCoordination,
				"json": jsonOutput.AllowCrossSubscriptionCoordination,
			} {
				if tt.value == nil && output != nil {
					t.Fatalf("%s inherited override became explicit %v", format, *output)
				}
				if tt.value != nil && (output == nil || *output != *tt.value) {
					t.Fatalf("%s override = %v, want %v", format, output, *tt.value)
				}
			}
		})
	}
}

func TestValidateRejectsProxyWorkDirContainingSummaryAudit(t *testing.T) {
	dataDir := t.TempDir()
	for _, workDir := range []string{dataDir, filepath.Dir(dataDir), filepath.Join(dataDir, "audit"), filepath.Join(dataDir, "audit", "nested")} {
		cfg := DefaultConfig()
		cfg.Runtime.DataDir = dataDir
		cfg.Subscriptions = []SubscriptionConfig{{
			ID: "unsafe-proxy", Platform: "dingtalkdws", Source: SourceConfig{Type: "user", Target: "user"},
			Proxy: AgentConfig{WorkDir: workDir}, SendPolicy: SendPolicyApproval,
		}}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "audit directory") {
			t.Fatalf("proxy work_dir %q was not fenced from audit: %v", workDir, err)
		}
	}
	allowed := filepath.Join(dataDir, "subscriptions", "safe")
	cfg := DefaultConfig()
	cfg.Runtime.DataDir = dataDir
	cfg.Subscriptions = []SubscriptionConfig{{ID: "safe-proxy", Platform: "dingtalkdws", Source: SourceConfig{Type: "user", Target: "user"}, Proxy: AgentConfig{WorkDir: allowed}, SendPolicy: SendPolicyApproval}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("sibling subscription workdir rejected: %v", err)
	}
}
