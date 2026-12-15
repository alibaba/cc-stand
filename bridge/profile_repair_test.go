package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// writeRepairFakeDWS 构造双组织 fake dws：profile list 固定返回 corp-primary
// （primary）和 corp-secondary；单聊证据按 directEvidence 决定 list-direct
// 返回；群证据按 groupEvidence 决定 `chat message list --group <target>`
// 返回（未列出的组织返回跨组织权限错）。
func writeRepairFakeDWS(t *testing.T, dir string, directEvidence, groupEvidence map[string]bool, groupTarget string) string {
	t.Helper()
	bin := filepath.Join(dir, "dws")
	var cases strings.Builder
	for _, profile := range []string{"corp-primary", "corp-secondary"} {
		direct := `{"result":{"messages":[]}}`
		if directEvidence[profile] {
			direct = `{"result":{"messages":[{"msgId":"m-1","openConversationId":"cid-direct","text":"hello"}]}}`
		}
		cases.WriteString(fmt.Sprintf(`  *"chat message list-direct"*"--profile %s"*)
    echo '%s'
    ;;
`, profile, direct))
		if groupTarget != "" {
			switch {
			case groupEvidence[profile]:
				cases.WriteString(fmt.Sprintf(`  *"chat message list --group %s"*"--profile %s"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-g1","openConversationId":"%s","content":"hello","timestamp":1785830400000}]}}'
    ;;
`, groupTarget, profile, groupTarget))
			default:
				cases.WriteString(fmt.Sprintf(`  *"chat message list --group %s"*"--profile %s"*)
    echo 'CrossOrgPermissionDenied' >&2
    exit 1
    ;;
`, groupTarget, profile))
			}
		}
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"Primary Org","status":"active"},{"corpId":"corp-secondary","corpName":"Secondary Org","status":"active"}]}'
    ;;
%s  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`, cases.String())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func repairTestEngine(t *testing.T, bin string, subs ...dingconfig.SubscriptionConfig) (*Engine, *dingconfig.Config, *int) {
	t.Helper()
	dir := t.TempDir()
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
	saves := 0
	engine.SetConfigSaver(func(*dingconfig.Config) error {
		saves++
		return nil
	})
	return engine, cfg, &saves
}

func TestManualRepairBindsDirectSubscriptionToUniqueSecondaryEvidence(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), map[string]bool{"corp-secondary": true}, nil, "")
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	legacyID := deriveSubscriptionID(source)
	engine, cfg, saves := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: legacyID, Name: "单聊对端", Platform: "dingtalkdws", Source: source,
	})

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err != nil {
		t.Fatalf("RunProfileRepair() error = %v", err)
	}
	if len(report.Repaired) != 1 || report.Repaired[0].Profile != "corp-secondary" || len(report.Unresolved) != 0 {
		t.Fatalf("report = %+v, want one repair to corp-secondary", report)
	}
	sub := cfg.Subscriptions[0]
	if sub.Source.Profile != "corp-secondary" {
		t.Fatalf("profile = %q, want corp-secondary", sub.Source.Profile)
	}
	if sub.ID != legacyID {
		t.Fatalf("subscription ID = %q, want legacy blank-profile ID preserved", sub.ID)
	}
	if *saves != 1 {
		t.Fatalf("config saves = %d, want 1", *saves)
	}

	// 幂等：已绑定订阅直接 skip，重复运行不落盘。
	again, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err != nil {
		t.Fatalf("second RunProfileRepair() error = %v", err)
	}
	if len(again.Repaired) != 0 || len(again.Unresolved) != 0 || len(again.Skipped) != 0 {
		t.Fatalf("second report = %+v, want empty (bound subscription is not a target)", again)
	}
	if *saves != 1 {
		t.Fatalf("config saves after rerun = %d, want still 1", *saves)
	}
}

func TestManualRepairPinsBlankSubscriptionToPrimaryWithoutEvidence(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), map[string]bool{}, nil, "")
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	engine, cfg, saves := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(source), Name: "无证据", Platform: "dingtalkdws", Source: source,
	})

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err != nil {
		t.Fatalf("RunProfileRepair() error = %v", err)
	}
	if len(report.Repaired) != 1 || report.Repaired[0].Profile != "corp-primary" || len(report.Unresolved) != 0 {
		t.Fatalf("report = %+v, want no-evidence subscription pinned to current primary", report)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("profile = %q, want explicit primary pinned", got)
	}
	if *saves != 1 {
		t.Fatalf("config saves = %d, want 1", *saves)
	}
}

func TestManualRepairAmbiguousDirectCandidatesUnresolved(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), map[string]bool{"corp-primary": true, "corp-secondary": true}, nil, "")
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	engine, cfg, saves := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(source), Name: "双组织可见", Platform: "dingtalkdws", Source: source,
	})

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err != nil {
		t.Fatalf("RunProfileRepair() error = %v", err)
	}
	if len(report.Repaired) != 0 || len(report.Unresolved) != 1 {
		t.Fatalf("report = %+v, want ambiguous subscription unresolved", report)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile = %q, want blank kept when ambiguous", got)
	}
	if *saves != 0 {
		t.Fatalf("config saves = %d, want none", *saves)
	}
	issue := report.Issues[0]
	if issue.Kind != "blank_profile_unresolved" || issue.SubscriptionID != cfg.Subscriptions[0].ID || issue.Action == "" {
		t.Fatalf("issue = %#v, want fail-closed issue attributed to the subscription with a recovery action", issue)
	}
	if issue.Action != profileRepairActionFix {
		t.Fatalf("issue action = %q, want the v2.1 second line guiding to 刷新连接", issue.Action)
	}
	if issue.Message != "未绑定组织（Primary Org、Secondary Org都能读到）" {
		t.Fatalf("issue message = %q, want the v2.1 first line naming both readable orgs", issue.Message)
	}
	if issue.Hint != "" {
		t.Fatalf("issue hint = %q, want empty under the v2.1 two-line format", issue.Hint)
	}
}

// TestManualRepairCrossOrgDeniedActionTyped：所有组织的探测都是跨组织权限
// 拒绝时，v2.1 第一行报「会话属于其他组织」、第二行引导顶部「刷新连接」。
func TestManualRepairCrossOrgDeniedActionTyped(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"Primary Org","status":"active"},{"corpId":"corp-secondary","corpName":"Secondary Org","status":"active"}]}'
    ;;
  *"chat message list-direct"*)
    echo 'CrossOrgPermissionDenied' >&2
    exit 1
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	engine, cfg, saves := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(source), Name: "全组织拒绝", Platform: "dingtalkdws", Source: source,
	})

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err != nil {
		t.Fatalf("RunProfileRepair() error = %v", err)
	}
	if len(report.Repaired) != 0 || len(report.Unresolved) != 1 {
		t.Fatalf("report = %+v, want all-denied subscription unresolved", report)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile = %q, want blank kept", got)
	}
	if *saves != 0 {
		t.Fatalf("config saves = %d, want none", *saves)
	}
	issue := report.Issues[0]
	if issue.Action != profileRepairActionFix {
		t.Fatalf("issue action = %q, want the v2.1 second line guiding to 刷新连接", issue.Action)
	}
	if issue.Message != profileRepairMessageCrossOrg || issue.Hint != "" {
		t.Fatalf("issue = %+v, want the v2.1 cross-org first line with empty hint", issue)
	}
}

func TestManualRepairRepairsBlankGroupSubscriptionFromUniqueProbe(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, map[string]bool{"corp-secondary": true}, "cid-group")
	source := dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	legacyID := deriveSubscriptionID(source)
	engine, cfg, saves := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: legacyID, Name: "群订阅", Platform: "dingtalkdws", Source: source,
	})

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err != nil {
		t.Fatalf("RunProfileRepair() error = %v", err)
	}
	if len(report.Repaired) != 1 || report.Repaired[0].Profile != "corp-secondary" || len(report.Unresolved) != 0 {
		t.Fatalf("report = %+v, want group subscription repaired to unique probing profile", report)
	}
	sub := cfg.Subscriptions[0]
	if sub.Source.Profile != "corp-secondary" || sub.ID != legacyID {
		t.Fatalf("subscription = %#v, want corp-secondary bound with legacy ID kept", sub)
	}
	if *saves != 1 {
		t.Fatalf("config saves = %d, want 1", *saves)
	}

	// 改绑后消息 tag↔订阅匹配：secondary tag 的群会话必须路由到该订阅。
	adapter := engine.dwsAdapterFor("dingtalkdws")
	if index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "corp-secondary", adapter, platformapi.ConversationMessages{
		ConversationID: "cid-group",
	}); index != 0 {
		t.Fatalf("repaired group subscription matched index %d, want 0", index)
	}
}

func TestManualRepairPinsGroupToPrimaryWhenNoProfileAccessible(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, map[string]bool{}, "cid-group")
	source := dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	engine, cfg, _ := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(source), Name: "群无证据", Platform: "dingtalkdws", Source: source,
	})

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err != nil {
		t.Fatalf("RunProfileRepair() error = %v", err)
	}
	if len(report.Repaired) != 1 || report.Repaired[0].Profile != "corp-primary" || len(report.Unresolved) != 0 {
		t.Fatalf("report = %+v, want no-evidence group pinned to current primary", report)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("profile = %q, want explicit primary pinned", got)
	}
}

func TestManualRepairGroupMultipleCandidatesUnresolved(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, map[string]bool{"corp-primary": true, "corp-secondary": true}, "cid-group")
	source := dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	engine, cfg, saves := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(source), Name: "双组织群", Platform: "dingtalkdws", Source: source,
	})

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err != nil {
		t.Fatalf("RunProfileRepair() error = %v", err)
	}
	if len(report.Repaired) != 0 || len(report.Unresolved) != 1 {
		t.Fatalf("report = %+v, want multi-candidate group unresolved", report)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile = %q, want blank kept", got)
	}
	if *saves != 0 {
		t.Fatalf("config saves = %d, want none", *saves)
	}
}

func TestManualRepairDiscoveryUnavailableUnresolved(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    echo 'profile discovery unavailable' >&2
    exit 1
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	engine, cfg, saves := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(source), Name: "发现不可用", Platform: "dingtalkdws", Source: source,
	})

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err != nil {
		t.Fatalf("RunProfileRepair() error = %v", err)
	}
	if len(report.Repaired) != 0 || len(report.Unresolved) != 1 {
		t.Fatalf("report = %+v, want discovery failure reported fail-closed", report)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile = %q, want blank kept when discovery unavailable", got)
	}
	if *saves != 0 {
		t.Fatalf("config saves = %d, want none", *saves)
	}
	if issue := report.Issues[0]; issue.Action != profileRepairActionRetry {
		t.Fatalf("issue action = %q, want the neutral retry/manual wording, not 删除并重新添加", issue.Action)
	}
}

func TestRepairBindsSingleOrgAndSurfacesUnbindable(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), map[string]bool{"corp-secondary": true}, nil, "")

	t.Run("named profile untouched", func(t *testing.T) {
		namedSource := dingconfig.SourceConfig{Type: "user", Target: "88001", Profile: "corp-secondary"}
		engine, cfg, saves := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
			ID: deriveSubscriptionID(namedSource), Platform: "dingtalkdws", Source: namedSource,
		})
		report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Repaired) != 0 || len(report.Unresolved) != 0 || cfg.Subscriptions[0].Source.Profile != "corp-secondary" || *saves != 0 {
			t.Fatalf("report = %+v profile = %q saves = %d, want bound subscription untouched", report, cfg.Subscriptions[0].Source.Profile, *saves)
		}
	})

	t.Run("single org materializes", func(t *testing.T) {
		dir := t.TempDir()
		singleBin := filepath.Join(dir, "dws")
		script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
		if err := os.WriteFile(singleBin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
		engine, cfg, saves := repairTestEngine(t, singleBin, dingconfig.SubscriptionConfig{
			ID: deriveSubscriptionID(source), Platform: "dingtalkdws", Source: source,
		})
		report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
		if err != nil {
			t.Fatal(err)
		}
		// v2.5.3 不变量：单组织也物化，唯一组织即终局，不再保持空 profile。
		if len(report.Repaired) != 1 || report.Repaired[0].Profile != "corp-primary" || len(report.Unresolved) != 0 || len(report.Skipped) != 0 {
			t.Fatalf("report = %+v, want single-org blank subscription bound to corp-primary", report)
		}
		if cfg.Subscriptions[0].Source.Profile != "corp-primary" || *saves != 1 {
			t.Fatalf("profile = %q saves = %d, want corp-primary materialized and persisted", cfg.Subscriptions[0].Source.Profile, *saves)
		}
	})

	t.Run("explicit profiles mode surfaces manual", func(t *testing.T) {
		source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
		engine, cfg, saves := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
			ID: deriveSubscriptionID(source), Platform: "dingtalkdws", Source: source,
		})
		engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{
			"discover_profiles": false,
			"profiles":          []any{"corp-a", "corp-b"},
		})
		report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
		if err != nil {
			t.Fatal(err)
		}
		// discovery 关闭、无隐式主组织：不猜绑，但必须显性上报（空 profile 是
		// 待修状态），进 unresolved 且配置不动（fail-closed）。
		if len(report.Repaired) != 0 || len(report.Unresolved) != 1 || len(report.Skipped) != 0 {
			t.Fatalf("report = %+v, want explicit-profiles blank subscription unresolved", report)
		}
		if cfg.Subscriptions[0].Source.Profile != "" || *saves != 0 {
			t.Fatalf("profile = %q saves = %d, want unchanged (fail-closed)", cfg.Subscriptions[0].Source.Profile, *saves)
		}
		if issue := report.Issues[0]; issue.Action != profileRepairActionRetry {
			t.Fatalf("issue action = %q, want the retry/manual guidance", issue.Action)
		}
	})
}

func TestRepairRollsBackOnSaveFailure(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), map[string]bool{"corp-secondary": true}, nil, "")
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	engine, cfg, _ := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(source), Platform: "dingtalkdws", Source: source,
	})
	sentinel := errors.New("disk full")
	engine.SetConfigSaver(func(*dingconfig.Config) error { return sentinel })

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual)
	if err == nil || !errors.Is(err, sentinel) {
		t.Fatalf("RunProfileRepair() error = %v, want save failure", err)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile = %q after failed save, want blank", got)
	}
	if len(report.Repaired) != 1 {
		t.Fatalf("report = %+v, want the decided repair still listed before the failed commit", report)
	}
	if engine.subscriptionSourcesDirty {
		t.Fatal("failed repair changed the prior dirty state")
	}
}

func TestManualRepairPrimaryPinNormalizesToLegacyBlankTag(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), map[string]bool{}, nil, "")
	source := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	engine, cfg, _ := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(source), Name: "primary 归一", Platform: "dingtalkdws", Source: source,
	})

	if _, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerManual); err != nil {
		t.Fatalf("RunProfileRepair() error = %v", err)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-primary" {
		t.Fatalf("profile = %q, want explicit primary", got)
	}
	adapter := engine.dwsAdapterFor("dingtalkdws")
	tag, err := canonicalProfileTag(context.Background(), "dingtalkdws", adapter, cfg.Subscriptions[0].Source.Profile)
	if err != nil {
		t.Fatalf("canonicalProfileTag() error = %v", err)
	}
	if tag != "" {
		t.Fatalf("explicit primary canonical tag = %q, want legacy blank tag so messages keep matching", tag)
	}
	shouldPoll, err := engine.shouldPollProfile(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter)
	if err != nil || !shouldPoll {
		t.Fatalf("shouldPollProfile(blank tag) = %v, %v; explicit-primary subscription must keep routing on the legacy blank tag", shouldPoll, err)
	}
}

func TestStartupRepairSurfacesBlankGroupWithoutProbing(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), map[string]bool{"corp-secondary": true}, map[string]bool{"corp-secondary": true}, "cid-group")
	directSource := dingconfig.SourceConfig{Type: "user", Target: "88001"}
	groupSource := dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	engine, cfg, _ := repairTestEngine(t, bin,
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(directSource), Platform: "dingtalkdws", Source: directSource},
		dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(groupSource), Platform: "dingtalkdws", Source: groupSource},
	)

	report, err := engine.RunProfileRepair(context.Background(), ProfileRepairTriggerStartup)
	if err != nil {
		t.Fatalf("RunProfileRepair(startup) error = %v", err)
	}
	if len(report.Repaired) != 1 || report.Repaired[0].SubscriptionID != cfg.Subscriptions[0].ID {
		t.Fatalf("report = %+v, want only the direct subscription repaired at startup", report)
	}
	// v2.5.3 不变量：启动期不探测群订阅组织归属（避免拖慢启动），但空 profile
	// 群订阅必须显性可见——进 unresolved 并引导顶部「刷新连接」，不再静默 skip。
	if len(report.Unresolved) != 1 || report.Unresolved[0].SubscriptionID != cfg.Subscriptions[1].ID || len(report.Skipped) != 0 {
		t.Fatalf("report = %+v, want the blank group subscription surfaced as unresolved at startup", report)
	}
	if cfg.Subscriptions[1].Source.Profile != "" {
		t.Fatalf("group profile = %q, want unchanged at startup (deferred to the unified repair)", cfg.Subscriptions[1].Source.Profile)
	}
	issue := report.Issues[0]
	if issue.SubscriptionID != cfg.Subscriptions[1].ID || issue.Message != profileRepairMessageNoClue || issue.Action != profileRepairActionFix {
		t.Fatalf("group issue = %+v, want a visible issue with the v2.1 two-line copy guiding to 刷新连接", issue)
	}
}

func TestEvidenceTriggerRebindsCollectedSecondaryConversation(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "legacy-id", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"},
	}}
	engine := &Engine{cfg: cfg}
	engine.SetConfigSaver(func(*dingconfig.Config) error { return nil })

	repaired, err := engine.rebindLegacyGroupProfileFromCollectedConversation(engine.beginPollCycle(), "dingtalkdws", "corp-secondary", "cid-secondary")
	if err != nil || !repaired {
		t.Fatalf("repair = (%v, %v), want collected-conversation rebind", repaired, err)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-secondary" {
		t.Fatalf("profile = %q, want corp-secondary", got)
	}
}

func TestEvidenceTriggerKeepsLegacyIDAndStateOnRebind(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	legacySource := dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"}
	legacyID := deriveSubscriptionID(legacySource)
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: legacyID, Name: "legacy group", Platform: "dingtalkdws", Source: legacySource,
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetConfigSaver(func(*dingconfig.Config) error { return nil })
	if err := store.SetSession(sessionKey(legacyID, "proxy"), "session-before-rebind"); err != nil {
		t.Fatal(err)
	}
	oldMessage := platformapi.Message{ID: "msg-old", ConversationID: "cid-secondary", Content: "before", CreateTimeUnixMilli: time.Now().Add(-time.Hour).UnixMilli()}
	if _, err := store.PersistMessages(legacyID, []platformapi.Message{oldMessage}, oldMessage.CreateTimeUnixMilli); err != nil {
		t.Fatal(err)
	}

	repaired, err := engine.rebindLegacyGroupProfileFromCollectedConversation(engine.beginPollCycle(), "dingtalkdws", "corp-secondary", "cid-secondary")
	if err != nil || !repaired {
		t.Fatalf("repair = (%v, %v), want rebind", repaired, err)
	}
	sub := cfg.Subscriptions[0]
	if sub.ID != legacyID {
		t.Fatalf("subscription ID changed to %q", sub.ID)
	}
	if got := store.Session(sessionKey(legacyID, "proxy")); got != "session-before-rebind" {
		t.Fatalf("proxy session changed to %q", got)
	}
	if messages := store.LoadMessages(legacyID, 0, 0, 10); len(messages) != 1 || messages[0].ID != "msg-old" {
		t.Fatalf("messages under legacy ID = %#v", messages)
	}
	secondarySource := legacySource
	secondarySource.Profile = "corp-secondary"
	if got := store.LoadMessages(deriveSubscriptionID(secondarySource), 0, 0, 10); len(got) != 0 {
		t.Fatalf("messages moved to a new subscription ID: %#v", got)
	}
}

func TestEvidenceTriggerRejectsDuplicateRoutingTarget(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "legacy-id", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"}},
		{ID: "explicit-id", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-secondary", Profile: "corp-secondary"}},
	}
	engine := &Engine{cfg: cfg}
	engine.SetConfigSaver(func(*dingconfig.Config) error { return nil })

	repaired, err := engine.rebindLegacyGroupProfileFromCollectedConversation(engine.beginPollCycle(), "dingtalkdws", "corp-secondary", "cid-secondary")
	if err != nil || repaired {
		t.Fatalf("repair = (%v, %v), want duplicate routing target rejected", repaired, err)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile = %q, want blank kept", got)
	}
}

// TestDefaultSubscriptionCreationWritesExplicitPrimaryProfile：多组织模式下
// 自动订阅创建一律写显式 profile——primary 会话的空 legacy tag 归一到当前
// primary corpId，不再产生新的空 profile 订阅（D1 生成侧）。
func TestDefaultSubscriptionCreationWritesExplicitPrimaryProfile(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
	engine, cfg, _ := repairTestEngine(t, bin)
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = true
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = true

	conversations := []platformapi.ActiveConversation{
		{ID: "cid-direct", Title: "私聊对端", Source: dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1", ConversationID: "cid-direct"}},
		{ID: "cid-group", Title: "群", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-group", ConversationID: "cid-group"}},
	}
	n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), conversations, false, true)
	if err != nil {
		t.Fatalf("apply conversations: %v", err)
	}
	if n != 2 || len(cfg.Subscriptions) != 2 {
		t.Fatalf("added/subscriptions = %d/%d, want 2/2", n, len(cfg.Subscriptions))
	}
	for _, sub := range cfg.Subscriptions {
		if sub.Source.Profile != "corp-primary" {
			t.Fatalf("subscription %q profile = %q, want explicit corp-primary", sub.ID, sub.Source.Profile)
		}
		if sub.ID != deriveSubscriptionID(sub.Source) {
			t.Fatalf("subscription ID = %q, want derived from explicit-profile source %q", sub.ID, deriveSubscriptionID(sub.Source))
		}
	}
}

// TestDefaultSubscriptionCreationSkipsMirrorOfBlankLegacySubscription：迁移
// 窗口内，存量空 profile 订阅按显式 primary ID 预登记，同一会话不再创建
// 镜像订阅（会话无稳定 conversation ID 时尤其重要）。
func TestDefaultSubscriptionCreationSkipsMirrorOfBlankLegacySubscription(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
	blankSource := dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"}
	engine, cfg, _ := repairTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID:       deriveSubscriptionID(blankSource),
		Name:     "存量私聊",
		Platform: "dingtalkdws",
		Source:   blankSource,
	})
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = true

	// conv.ID 与 openID 相同 → 不会被学成 conversation ID，身份去重不可用，
	// 防镜像只能靠显式 primary ID 预登记。
	conversations := []platformapi.ActiveConversation{{ID: "open-u1", Title: "存量私聊", Source: blankSource}}
	n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), conversations, false, false)
	if err != nil {
		t.Fatalf("apply conversations: %v", err)
	}
	if n != 0 || len(cfg.Subscriptions) != 1 {
		t.Fatalf("added/subscriptions = %d/%d, want 0/1 (no mirror)", n, len(cfg.Subscriptions))
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("legacy subscription profile = %q, want untouched by discovery", got)
	}
}

// TestDefaultSubscriptionCreationKeepsBlankWhenDiscoveryUnavailable：profile
// 发现不可用时 fail-soft，保持 legacy 空 profile（修复引擎后续兜底）。
func TestDefaultSubscriptionCreationKeepsBlankWhenDiscoveryUnavailable(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'profile discovery unavailable' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	engine, cfg, _ := repairTestEngine(t, bin)
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = true

	conversations := []platformapi.ActiveConversation{
		{ID: "cid-direct", Title: "私聊对端", Source: dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1", ConversationID: "cid-direct"}},
	}
	n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), conversations, false, false)
	if err != nil {
		t.Fatalf("apply conversations: %v", err)
	}
	if n != 1 || len(cfg.Subscriptions) != 1 {
		t.Fatalf("added/subscriptions = %d/%d, want 1/1", n, len(cfg.Subscriptions))
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile = %q, want blank kept when discovery unavailable", got)
	}
}

// TestGroupSubscriptionCommandWritesExplicitPrimaryProfile：primary 组织群内
// 的 owner 订阅命令创建的订阅也带显式 profile，不产生新的空 profile 订阅。
func TestGroupSubscriptionCommandWritesExplicitPrimaryProfile(t *testing.T) {
	bin := writeRepairFakeDWS(t, t.TempDir(), nil, nil, "")
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "owner-user"})

	conversation := platformapi.ConversationMessages{
		ConversationID: "cid-target",
		Title:          "目标群",
		Messages: []platformapi.Message{{
			ID: "msg-command", SenderUserID: "owner-user", Content: "/cc-stand create",
		}},
	}
	created, err := engine.processGroupSubscriptionCommands(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", []platformapi.ConversationMessages{conversation})
	if err != nil || len(created) != 1 {
		t.Fatalf("created = %d, err = %v, want one command-created subscription", len(created), err)
	}
	if got := created[0].subscription.Source.Profile; got != "corp-primary" {
		t.Fatalf("command subscription profile = %q, want explicit corp-primary", got)
	}
}
