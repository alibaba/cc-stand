package bridge

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestNewEngineInitializesGlobalSelfMemoryWithoutOverwriting(t *testing.T) {
	dataDir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dataDir
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	NewEngine(cfg, store)
	path := globalSelfPath(dataDir)
	initial, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("self.md should be initialized: %v", err)
	}
	if !strings.Contains(string(initial), "所有订阅共享") {
		t.Fatalf("unexpected self.md scaffold:\n%s", initial)
	}

	const customized = "# Self\n\n- 所有订阅都先说结论。\n"
	if err := os.WriteFile(path, []byte(customized), 0o644); err != nil {
		t.Fatal(err)
	}
	NewEngine(cfg, store)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != customized {
		t.Fatalf("existing self.md was overwritten:\n%s", got)
	}
}

func singleProfileTestOptions(dwsBin string) map[string]any {
	return map[string]any{"dws_bin": dwsBin, "discover_profiles": false}
}

func TestNewEngineUsesScaledListenIntervalAsBatchWindow(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cfg.Runtime.ListenInterval = 40 * time.Second
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	e := NewEngine(cfg, store)
	want := 100 * time.Second
	if e.batchWindow != want {
		t.Fatalf("batchWindow = %s, want %s", e.batchWindow, want)
	}
}

type configPathRecordingAgent struct{ env []string }

func (a *configPathRecordingAgent) Name() string { return "config-path-recorder" }
func (a *configPathRecordingAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	return nil, nil
}
func (a *configPathRecordingAgent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *configPathRecordingAgent) Stop() error { return nil }
func (a *configPathRecordingAgent) SetSessionEnv(env []string) {
	a.env = append([]string(nil), env...)
}

func TestInjectAgentSessionEnvOverridesSessionEnvironment(t *testing.T) {
	agent := &configPathRecordingAgent{env: []string{"CC_STAND_CONFIG=wrong-config.yaml"}}

	if err := injectAgentSessionEnv(agent, `C:\cc-stand\config.yaml`, "sub-proxy"); err != nil {
		t.Fatal(err)
	}

	want := []string{OwnerControlTokenEnv, ExecHistoryCapabilityEnv, `CC_STAND_CONFIG=C:\cc-stand\config.yaml`, ProxySubscriptionEnv + "=sub-proxy", ProxyTurnCapabilityEnv}
	if !reflect.DeepEqual(agent.env, want) {
		t.Fatalf("session env = %v, want %v", agent.env, want)
	}
}

func TestInjectAgentSessionEnvClearsProxyBindingForExecution(t *testing.T) {
	agent := &configPathRecordingAgent{}

	if err := injectAgentSessionEnv(agent, `C:\cc-stand\config.yaml`, ""); err != nil {
		t.Fatal(err)
	}

	want := []string{OwnerControlTokenEnv, ExecHistoryCapabilityEnv, `CC_STAND_CONFIG=C:\cc-stand\config.yaml`, ProxySubscriptionEnv, ProxyTurnCapabilityEnv}
	if !reflect.DeepEqual(agent.env, want) {
		t.Fatalf("execution session env = %v, want %v", agent.env, want)
	}
}

func TestInjectAgentSessionEnvFailsClosedWhenOwnerAuthorityCannotBeScrubbed(t *testing.T) {
	t.Setenv(OwnerControlTokenEnv, strings.Repeat("s", 32))
	agent := struct{ agentruntime.Agent }{}
	if err := injectAgentSessionEnv(agent, `C:\cc-stand\config.yaml`, ""); err == nil {
		t.Fatal("execution Agent without environment isolation inherited owner authority")
	}
}

func TestInjectAgentSessionEnvRejectsProxyWithoutEnvInjector(t *testing.T) {
	agent := struct{ agentruntime.Agent }{}
	err := injectAgentSessionEnv(agent, `C:\cc-stand\config.yaml`, "sub-proxy")
	if err == nil || !strings.Contains(err.Error(), "subscription-bound") {
		t.Fatalf("injectAgentSessionEnv error = %v, want subscription binding rejection", err)
	}

	// Execution runtimes do not carry a proxy subscription binding, so adapters
	// without per-session environment support remain valid in that role.
	if err := injectAgentSessionEnv(agent, `C:\cc-stand\config.yaml`, ""); err != nil {
		t.Fatalf("execution agent without subscription binding should remain supported: %v", err)
	}
}

func TestNewEngineWithConfigPathStoresAbsolutePath(t *testing.T) {
	dataDir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dataDir
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	configPath := filepath.Join("relative", "config.yaml")
	want, err := filepath.Abs(configPath)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngineWithConfigPath(cfg, store, configPath)

	if engine.configPath != filepath.Clean(want) {
		t.Fatalf("configPath = %q, want %q", engine.configPath, filepath.Clean(want))
	}
}

func TestMatchesTriggerKeyword(t *testing.T) {
	e := &Engine{selfInfo: &platformapi.SelfInfo{Name: "庄潮丰", Nick: "墨陌"}}
	sub := dingconfig.SubscriptionConfig{
		TriggerKeywords: []string{"{me}", "机器人", "help"},
	}

	tests := []struct {
		content string
		want    bool
	}{
		{"@庄潮丰(墨陌MoBAi) 帮我看下", true},
		{"@庄潮丰 帮我看下", true},
		{"请机器人处理", true},
		{"I need help", true},
		{"@墨陌 帮我看下", false},
		{"大家好", false},
		{"", false},
	}
	for _, tt := range tests {
		got := e.matchesTriggerKeyword(sub, platformapi.Message{Content: tt.content})
		if got != tt.want {
			t.Errorf("matchesTriggerKeyword(%q) = %v, want %v", tt.content, got, tt.want)
		}
	}
}

func TestMatchesTriggerKeyword_MeWithoutSelfInfo(t *testing.T) {
	e := &Engine{}
	sub := dingconfig.SubscriptionConfig{
		TriggerKeywords: []string{"{me}"},
	}
	got := e.matchesTriggerKeyword(sub, platformapi.Message{Content: "任何消息"})
	if got {
		t.Error("unknown identity must not make {me} match arbitrary messages")
	}
}

func TestMatchesTriggerKeywordUsesMessageProfileIdentity(t *testing.T) {
	e := &Engine{
		selfInfo: &platformapi.SelfInfo{Name: "主组织姓名"},
		profileSelfInfo: map[string]*platformapi.SelfInfo{
			"external": {Name: "外部组织姓名"},
		},
	}
	sub := dingconfig.SubscriptionConfig{TriggerKeywords: []string{"{me}"}}
	if !e.matchesTriggerKeyword(sub, platformapi.Message{Profile: "external", Content: "@外部组织姓名 请看"}) {
		t.Fatal("secondary profile mention should use that profile's identity")
	}
	if e.matchesTriggerKeyword(sub, platformapi.Message{Profile: "external", Content: "@主组织姓名 请看"}) {
		t.Fatal("secondary profile mention must not use the primary profile identity")
	}
}

func TestMatchesTriggerKeywordMissingSecondaryIdentityFailsClosed(t *testing.T) {
	e := &Engine{selfInfo: &platformapi.SelfInfo{Name: "主组织姓名"}}
	sub := dingconfig.SubscriptionConfig{TriggerKeywords: []string{"{me}"}}
	if e.matchesTriggerKeyword(sub, platformapi.Message{Profile: "external", Content: "普通群消息"}) {
		t.Fatal("missing secondary profile identity must not make {me} match every message")
	}
}

func TestMatchesTriggerKeyword_Empty(t *testing.T) {
	e := &Engine{selfInfo: &platformapi.SelfInfo{Nick: "张三"}}
	sub := dingconfig.SubscriptionConfig{}
	// HasTriggerKeywords() == false, so matchesTriggerKeyword is never called.
	// But if it were, empty list should match nothing.
	got := e.matchesTriggerKeyword(sub, platformapi.Message{Content: "hello"})
	if got {
		t.Error("empty keywords should not match")
	}
}

func TestIsSelfMessage(t *testing.T) {
	e := &Engine{selfInfo: &platformapi.SelfInfo{UserID: "U123", OpenID: "O456"}}

	if !e.isSelfMessage(platformapi.Message{SenderUserID: "U123"}) {
		t.Error("should match by UserID")
	}
	if !e.isSelfMessage(platformapi.Message{SenderOpenID: "O456"}) {
		t.Error("should match by OpenID")
	}
	if e.isSelfMessage(platformapi.Message{SenderUserID: "other"}) {
		t.Error("should not match different UserID")
	}
	if e.isSelfMessage(platformapi.Message{}) {
		t.Error("should not match empty sender")
	}
}

func TestClassifySelfMessageRequiresComparableSenderID(t *testing.T) {
	e := &Engine{selfInfo: &platformapi.SelfInfo{UserID: "U123", OpenID: "O456", Name: "邓鑫怀", Nick: "有怀"}}

	isSelf, err := e.classifySelfMessage(platformapi.Message{Sender: "有怀"})
	if err == nil {
		t.Fatal("expected missing sender identity error")
	}
	if isSelf {
		t.Error("missing sender IDs must not be treated as self by sender name")
	}
}

func TestDetectSelfClassifiesSecondaryProfileIdentity(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *"--profile corp-secondary"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Secondary User","nick":"secondary","userId":"secondary-user","openId":"secondary-open"}}]}'
    ;;
  *)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Primary User","nick":"primary","userId":"primary-user","openId":"primary-open"}}]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	engine := NewEngine(cfg, store)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": bin})

	engine.DetectSelf()
	isSelf, err := engine.classifySelfMessage(platformapi.Message{
		Profile:      "corp-secondary",
		SenderUserID: "secondary-user",
		SenderOpenID: "secondary-open",
	})
	if err != nil {
		t.Fatalf("classify secondary self message returned error: %v", err)
	}
	if !isSelf {
		t.Fatal("secondary profile self message was classified as another user")
	}
}

func TestRefreshDWSProfilesDiscoversNewSecondaryIdentity(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	modePath := filepath.Join(dir, "mode")
	if err := os.WriteFile(modePath, []byte("single"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    if [ "$(cat '` + modePath + `')" = "multi" ]; then
      echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    else
      echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}'
    fi
    ;;
  *"--profile corp-secondary"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Secondary User","userId":"secondary-user","openId":"secondary-open"}}]}'
    ;;
  *)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Primary User","userId":"primary-user","openId":"primary-open"}}]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	engine := NewEngine(cfg, store)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": bin})

	engine.DetectSelf()
	if _, err := engine.classifySelfMessage(platformapi.Message{Profile: "corp-secondary", SenderUserID: "secondary-user"}); err == nil {
		t.Fatal("secondary identity existed before the profile was authorized")
	}
	if err := os.WriteFile(modePath, []byte("multi"), 0o600); err != nil {
		t.Fatal(err)
	}
	engine.RefreshDWSProfiles()

	isSelf, err := engine.classifySelfMessage(platformapi.Message{
		Profile:      "corp-secondary",
		SenderUserID: "secondary-user",
		SenderOpenID: "secondary-open",
	})
	if err != nil {
		t.Fatalf("classify refreshed secondary identity: %v", err)
	}
	if !isSelf {
		t.Fatal("new secondary profile identity was not refreshed")
	}
	if err := os.WriteFile(modePath, []byte("single"), 0o600); err != nil {
		t.Fatal(err)
	}
	engine.RefreshDWSProfiles()
	if _, err := engine.classifySelfMessage(platformapi.Message{Profile: "corp-secondary", SenderUserID: "secondary-user"}); err == nil {
		t.Fatal("removed secondary profile retained a stale identity")
	}
}

func TestClassifySecondaryProfileWithoutIdentityFailsClosed(t *testing.T) {
	engine := &Engine{
		selfInfo:        &platformapi.SelfInfo{UserID: "primary-user", OpenID: "primary-open"},
		profileSelfInfo: map[string]*platformapi.SelfInfo{},
	}
	isSelf, err := engine.classifySelfMessage(platformapi.Message{
		Profile:      "corp-secondary",
		SenderUserID: "secondary-user",
	})
	if err == nil {
		t.Fatal("missing secondary profile identity did not fail closed")
	}
	if isSelf {
		t.Fatal("message without a matching profile identity was classified as self")
	}
}

func TestIsSelfMessageDoesNotFallbackToNameWhenIDDiffers(t *testing.T) {
	e := &Engine{selfInfo: &platformapi.SelfInfo{UserID: "U123", Nick: "有怀"}}

	if e.isSelfMessage(platformapi.Message{Sender: "有怀", SenderUserID: "other"}) {
		t.Error("should not match by sender name when a comparable ID differs")
	}
}

func TestIsSelfMessage_NilSelfInfo(t *testing.T) {
	e := &Engine{}
	if e.isSelfMessage(platformapi.Message{SenderUserID: "U123"}) {
		t.Error("nil selfInfo should return false")
	}
}

func TestNewEngineLoadsSelfInfoFromSelfSubscription(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:        "self",
		Name:      "我(邓鑫怀·有怀)",
		OwnerName: "有怀",
		Platform:  "dingtalkdws",
		Source: dingconfig.SourceConfig{
			Type:         "user",
			Target:       "223367",
			TargetOpenID: "open-self",
		},
	}}
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	e := NewEngine(cfg, store)
	if e.selfInfo == nil {
		t.Fatal("selfInfo should be loaded from self subscription")
	}
	if e.selfInfo.UserID != "223367" || e.selfInfo.OpenID != "open-self" || e.selfInfo.Nick != "有怀" {
		t.Fatalf("selfInfo = %#v", e.selfInfo)
	}
	if !e.isSelfMessage(platformapi.Message{SenderOpenID: "open-self"}) {
		t.Fatal("message with configured self open id should be self")
	}
}

func TestNewEngineLoadsSelfInfoFromStoreBeforeConfig(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:        "self",
		Name:      "我(邓鑫怀·有怀)",
		OwnerName: "旧花名",
		Platform:  "dingtalkdws",
		Source: dingconfig.SourceConfig{
			Type:         "user",
			Target:       "old-user",
			TargetOpenID: "old-open",
		},
	}}
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSelfInfo(&platformapi.SelfInfo{
		Nick:   "有怀",
		Name:   "邓鑫怀",
		UserID: "223367",
		OpenID: "open-current",
	}); err != nil {
		t.Fatal(err)
	}

	e := NewEngine(cfg, store)
	if e.selfInfo == nil {
		t.Fatal("selfInfo should be loaded from store")
	}
	if e.selfInfo.UserID != "223367" || e.selfInfo.OpenID != "open-current" || e.selfInfo.Nick != "有怀" {
		t.Fatalf("selfInfo = %#v", e.selfInfo)
	}
}

func TestSetSelfInfoPreservesCachedFieldsForSameUser(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	e := NewEngine(cfg, store)

	e.SetSelfInfo(&platformapi.SelfInfo{
		Nick:   "有怀",
		Name:   "邓鑫怀",
		UserID: "223367",
		OpenID: "open-current",
	})
	e.SetSelfInfo(&platformapi.SelfInfo{
		Nick:   "有怀",
		Name:   "邓鑫怀",
		UserID: "223367",
	})

	got := e.SelfInfo()
	if got == nil || got.OpenID != "open-current" {
		t.Fatalf("selfInfo = %#v, want cached open id preserved", got)
	}
	if persisted := store.SelfInfo(); persisted == nil || persisted.OpenID != "open-current" {
		t.Fatalf("persisted selfInfo = %#v, want cached open id preserved", persisted)
	}
}

func TestEnsureSelfSubscriptionPersistsExistingSubscriptionUpgrade(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "existing",
		Name:     "公共账号",
		Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{
			Type:         "user",
			TargetOpenID: "open-public",
		},
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{
		Name:   "公共账号",
		OpenID: "open-public",
	})

	if changed := engine.EnsureSelfSubscription(configPath); !changed {
		t.Fatal("EnsureSelfSubscription changed = false, want existing subscription upgraded")
	}
	if cfg.Subscriptions[0].OwnerName != "公共账号" {
		t.Fatalf("OwnerName = %q, want 公共账号", cfg.Subscriptions[0].OwnerName)
	}
	reloaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatalf("load persisted config: %v", err)
	}
	if len(reloaded.Subscriptions) != 1 || reloaded.Subscriptions[0].OwnerName != "公共账号" {
		t.Fatalf("persisted subscriptions = %#v, want upgraded self subscription", reloaded.Subscriptions)
	}
}

func TestEnsureSelfSubscriptionDoesNotReuseSecondaryProfileCollision(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	bin := writeRepairFakeDWS(t, dir, nil, nil, "")
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "secondary-collision",
		Name:     "外部组织同工号用户",
		Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{
			Type:    "user",
			Target:  "same-user-id",
			Profile: "corp-secondary",
		},
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{
		Name:   "主组织用户",
		UserID: "same-user-id",
		OpenID: "primary-open-id",
	})

	if changed := engine.EnsureSelfSubscription(configPath); !changed {
		t.Fatal("EnsureSelfSubscription changed = false, want a distinct primary self subscription")
	}
	if len(cfg.Subscriptions) != 2 {
		t.Fatalf("subscriptions = %#v, want primary self plus preserved secondary", cfg.Subscriptions)
	}
	// v2.5.3 不变量：新建「我自己」单聊物化到当前主组织，不再留空 profile。
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("primary self profile = %q, want materialized corp-primary", got)
	}
	if got := cfg.Subscriptions[0].Source.Target; got != "same-user-id" {
		t.Fatalf("primary self target = %q, want same-user-id", got)
	}
	if got := cfg.Subscriptions[1].Source.Profile; got != "corp-secondary" {
		t.Fatalf("secondary profile = %q, want preserved corp-secondary", got)
	}
	if got := cfg.Subscriptions[1].Name; got != "外部组织同工号用户" {
		t.Fatalf("secondary subscription was mutated: name = %q", got)
	}
}

func TestParseCCStandDingTalkCommand(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
		ok      bool
	}{
		{"space", "/cc-stand foo", "foo", true},
		{"newline", "/cc-stand\nfoo", "foo", true},
		{"trim", " /cc-stand   foo ", "foo", true},
		{"empty", "/cc-stand", "", false},
		{"blank", "/cc-stand   ", "", false},
		{"longer command", "/cc-standing foo", "", false},
		{"uppercase", "/CC-STAND foo", "", false},
		{"embedded", "hi /cc-stand foo", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseCCStandDingTalkCommand(tt.content)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("parseCCStandDingTalkCommand(%q) = %q, %v; want %q, %v",
					tt.content, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestParseDecisionToleratesQuotedReasoning(t *testing.T) {
	got, err := parseDecision("```json\n{\n  \"action\": \"reply\",\n  \"reasoning\": \"用户发送\"机器人\"，属于日常对话\",\n  \"task\": \"\",\n  \"reply_draft\": \"在的，有什么可以帮你的吗？\",\n  \"send_policy_override\": \"\"\n}\n```")
	if err != nil {
		t.Fatalf("parseDecision returned error: %v", err)
	}
	if got.Action != "reply" {
		t.Fatalf("Action = %q, want reply", got.Action)
	}
	if got.ReplyDraft != "在的，有什么可以帮你的吗？" {
		t.Fatalf("ReplyDraft = %q", got.ReplyDraft)
	}
}

// TestMatchesTriggerKeywordIsCaseInsensitive pins the fix for the field report
// that an English keyword such as `task-intake` only fired on one exact casing.
// CJK keywords are unaffected by case folding, so the gap never showed up in
// self-testing.
func TestMatchesTriggerKeywordIsCaseInsensitive(t *testing.T) {
	e := &Engine{}
	sub := dingconfig.SubscriptionConfig{TriggerKeywords: []string{"task-intake", "Code Review"}}

	for _, content := range []string{
		"task-intake 上报数据",
		"Task-Intake 上报数据",
		"请查 TASK-INTAKE",
		"TASK-INTAKE",
		"code review 一下",
		"CODE REVIEW",
		"Code Review",
	} {
		if !e.matchesTriggerKeyword(sub, platformapi.Message{Content: content}) {
			t.Errorf("matchesTriggerKeyword(%q) = false, want true", content)
		}
	}
	for _, content := range []string{
		"task intake 上报数据", // a space is not a hyphen: whitespace stays significant
		"Task Intake",
		"无关消息",
		"",
	} {
		if e.matchesTriggerKeyword(sub, platformapi.Message{Content: content}) {
			t.Errorf("matchesTriggerKeyword(%q) = true, want false", content)
		}
	}
}

// TestMatchesTriggerKeywordIgnoresBlankKeyword guards against an empty or
// whitespace-only keyword turning the subscription into trigger_scope: all,
// which strings.Contains(content, "") would otherwise do silently.
//
// The two blank shapes fail differently, so both need a sample that can tell them apart:
//   - `""` untrimmed still matches EVERYTHING (Contains(content, "") is always true), so
//     any content catches it;
//   - `"   "` untrimmed does not match everything — it degrades into a real substring
//     matcher for runs of three spaces, so a content without spaces cannot see it.
//
// Measured before the second sample was added: dropping strings.TrimSpace(kw) in
// matchesTriggerKeyword left this whole family green, because "任意消息" contains no
// spaces, while the behaviour really changed ("a   b" and "前缀    后缀" started
// matching a subscription whose only keyword is blank). The comment above claimed the
// whitespace half was guarded; only the empty half was.
func TestMatchesTriggerKeywordIgnoresBlankKeyword(t *testing.T) {
	e := &Engine{selfInfo: &platformapi.SelfInfo{Name: "张三"}}
	sub := dingconfig.SubscriptionConfig{TriggerKeywords: []string{"", "   "}}
	for _, content := range []string{"任意消息", "a   b", "前缀    后缀"} {
		if e.matchesTriggerKeyword(sub, platformapi.Message{Content: content}) {
			t.Fatalf("blank keywords must not match %q", content)
		}
	}
}

// TestMatchesTriggerKeywordMeIsCaseInsensitive covers the {me} expansion path:
// the mention text is built from the account's real name, which a client may
// render in a different case for Latin-script names.
func TestMatchesTriggerKeywordMeIsCaseInsensitive(t *testing.T) {
	e := &Engine{selfInfo: &platformapi.SelfInfo{Name: "Alice"}}
	sub := dingconfig.SubscriptionConfig{TriggerKeywords: []string{"{me}"}}
	if !e.matchesTriggerKeyword(sub, platformapi.Message{Content: "@alice 看一下"}) {
		t.Fatal("{me} expansion must match case-insensitively")
	}
}
