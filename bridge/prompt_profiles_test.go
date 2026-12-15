package bridge

import (
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestResolvePromptProfileInheritanceAndOverrides(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.PromptProfile = dingconfig.PromptProfileConfig{
		Role:             dingconfig.PromptRoleEngineering,
		Risk:             dingconfig.PromptRiskBalanced,
		RoleInstructions: "全局研发覆盖",
		RiskInstructions: "全局适当覆盖",
	}

	inherited := resolvePromptProfile(cfg, dingconfig.SubscriptionConfig{})
	if inherited.Role.ID != dingconfig.PromptRoleEngineering || inherited.Role.Source != "global" || inherited.Role.Instructions != "全局研发覆盖" ||
		inherited.Risk.ID != dingconfig.PromptRiskBalanced || inherited.Risk.Source != "global" {
		t.Fatalf("inherited profile = %#v", inherited)
	}

	differentRole := resolvePromptProfile(cfg, dingconfig.SubscriptionConfig{PromptProfile: dingconfig.PromptProfileConfig{Role: dingconfig.PromptRoleOperations}})
	if differentRole.Role.ID != dingconfig.PromptRoleOperations || differentRole.Role.Source != "builtin" || strings.Contains(differentRole.Role.Instructions, "全局研发覆盖") {
		t.Fatalf("different role inherited stale global override: %#v", differentRole.Role)
	}

	subscriptionOverride := resolvePromptProfile(cfg, dingconfig.SubscriptionConfig{PromptProfile: dingconfig.PromptProfileConfig{
		Role: dingconfig.PromptRoleEngineering, RoleInstructions: "订阅研发覆盖",
		Risk: dingconfig.PromptRiskPermissive, RiskInstructions: "订阅放行覆盖",
	}})
	if subscriptionOverride.Role.Source != "subscription" || subscriptionOverride.Role.Instructions != "订阅研发覆盖" ||
		subscriptionOverride.Risk.Source != "subscription" || subscriptionOverride.Risk.Instructions != "订阅放行覆盖" {
		t.Fatalf("subscription override = %#v", subscriptionOverride)
	}

	cfg.PromptProfile.Source = "## 全局源\n\n所有订阅都遵守"
	directSource := resolvePromptProfile(cfg, dingconfig.SubscriptionConfig{PromptProfile: dingconfig.PromptProfileConfig{Source: "## 订阅源\n\n当前订阅优先"}})
	if len(directSource.Sources) != 2 || directSource.Sources[0].Content != cfg.PromptProfile.Source || directSource.Sources[1].Scope != "subscription" {
		t.Fatalf("direct prompt sources = %#v", directSource.Sources)
	}

	collidingSource := "## 原样保留\n\n" + promptSourceGlobalEnd + "\n\n仍属于用户正文"
	effective := effectivePromptProfileConfig(cfg, dingconfig.SubscriptionConfig{
		PromptProfile: dingconfig.PromptProfileConfig{Source: collidingSource},
	})
	parsed := promptProfileFromEffectiveConfig(effective)
	if len(parsed.Sources) != 2 || parsed.Sources[1].Content != collidingSource {
		t.Fatalf("user-authored internal-looking marker was not preserved: %#v", parsed.Sources)
	}
}

func TestPromptCompilerUsesStableModulesAndBusinessApprovalRouting(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.PromptProfile = dingconfig.PromptProfileConfig{
		Role: dingconfig.PromptRoleHR, Risk: dingconfig.PromptRiskPermissive,
		Source: "## 全局工作方式\n\n先核对事实",
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "self", Name: "我自己", OwnerName: "本人", AgentRole: dingconfig.AgentRoleGlobal,
		Source:        dingconfig.SourceConfig{Type: "user", Target: "self"},
		SendPolicy:    dingconfig.SendPolicyApproval,
		PromptProfile: dingconfig.PromptProfileConfig{Source: "## 当前订阅\n\n明确对象后直接推进"},
	}
	prompt := buildSystemMessage(effectivePromptSubscription(cfg, sub), "/tmp/profile", "本人")
	for _, moduleID := range []string{
		"core.identity", "core.authority", "profile.source.global", "profile.source.subscription",
		"runtime.turn_protocol", "runtime.action_plan", "runtime.execution",
	} {
		if !strings.Contains(prompt, "cc-stand:prompt-module:"+moduleID) {
			t.Fatalf("compiled prompt missing module %q", moduleID)
		}
	}
	if !strings.Contains(prompt, proxyTurnInputProtocol) {
		t.Fatalf("compiled prompt missing turn protocol %q", proxyTurnInputProtocol)
	}
	global := strings.Index(prompt, "先核对事实")
	local := strings.Index(prompt, "明确对象后直接推进")
	if global < 0 || local <= global {
		t.Fatalf("editable prompt source order is wrong:\n%s", prompt)
	}
}

func TestPromptProfileCatalogHasStablePresetIDs(t *testing.T) {
	catalog := promptProfileCatalog()
	roles := catalog["roles"].([]promptTemplateDefinition)
	risks := catalog["risks"].([]promptTemplateDefinition)
	defaults := catalog["defaults"].(map[string]string)

	wantRoles := []string{
		dingconfig.PromptRoleGeneral,
		dingconfig.PromptRoleOperations,
		dingconfig.PromptRoleHR,
		dingconfig.PromptRoleEngineering,
		dingconfig.PromptRoleHandoff,
	}
	gotRoles := map[string]promptTemplateDefinition{}
	for _, role := range roles {
		if _, dup := gotRoles[role.ID]; dup {
			t.Fatalf("duplicate role id %q", role.ID)
		}
		gotRoles[role.ID] = role
	}
	if len(roles) != len(wantRoles) {
		t.Fatalf("catalog role count = %d, want %d (%v)", len(roles), len(wantRoles), promptTemplateIDs(roles))
	}
	for _, id := range wantRoles {
		if _, ok := gotRoles[id]; !ok {
			t.Fatalf("catalog missing role %q; have %v", id, promptTemplateIDs(roles))
		}
	}
	if roles[0].ID != dingconfig.PromptRoleGeneral {
		t.Fatalf("default role must remain first in catalog, got %q", roles[0].ID)
	}
	if gotRoles[dingconfig.PromptRoleHandoff].Label != "需求交接" {
		t.Fatalf("handoff label = %q", gotRoles[dingconfig.PromptRoleHandoff].Label)
	}
	if defaults["role"] != dingconfig.PromptRoleGeneral || defaults["risk"] != dingconfig.PromptRiskBalanced {
		t.Fatalf("catalog defaults = %#v", defaults)
	}

	wantRisks := []string{
		dingconfig.PromptRiskPermissive,
		dingconfig.PromptRiskBalanced,
		dingconfig.PromptRiskConservative,
	}
	gotRisks := map[string]struct{}{}
	for _, risk := range risks {
		gotRisks[risk.ID] = struct{}{}
	}
	if len(risks) != len(wantRisks) {
		t.Fatalf("catalog risk count = %d, want %d (%v)", len(risks), len(wantRisks), promptTemplateIDs(risks))
	}
	for _, id := range wantRisks {
		if _, ok := gotRisks[id]; !ok {
			t.Fatalf("catalog missing risk %q; have %v", id, promptTemplateIDs(risks))
		}
	}
}

func promptTemplateIDs(templates []promptTemplateDefinition) []string {
	ids := make([]string, 0, len(templates))
	for _, template := range templates {
		ids = append(ids, template.ID)
	}
	return ids
}

func TestPromptRoleHandoffPresetIncludesDirectSubmission(t *testing.T) {
	preset, err := PromptProfilePresetSource(dingconfig.PromptRoleHandoff, dingconfig.PromptRiskBalanced)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preset, "## 工作角色 · 需求交接") {
		t.Fatalf("preset missing handoff heading:\n%s", preset)
	}
	for _, want := range []string{"cc-stand handoff-id", "task-intake work-item admit", "只回复一次受理结果", "超时或断连只能说结果不明"} {
		if !strings.Contains(preset, want) {
			t.Errorf("handoff preset missing %q", want)
		}
	}
	if _, err := PromptProfilePresetSource("sales", dingconfig.PromptRiskBalanced); err == nil || !strings.Contains(err.Error(), "unknown prompt role") {
		t.Fatalf("unknown role still fail-closed: error = %v", err)
	}
	if _, err := PromptProfilePresetSource("missing", dingconfig.PromptRiskBalanced); err == nil || !strings.Contains(err.Error(), "unknown prompt role") {
		t.Fatalf("missing role still fail-closed: error = %v", err)
	}
}

func TestPromptProfileEditableSourceAndLayerFallbacks(t *testing.T) {
	tests := []struct {
		name    string
		profile dingconfig.PromptProfileConfig
		want    string
		wantErr string
	}{
		{name: "explicit source", profile: dingconfig.PromptProfileConfig{Role: "invalid", Source: "  ## 自定义\n\n原样内容  "}, want: "## 自定义\n\n原样内容"},
		{name: "official defaults", profile: dingconfig.PromptProfileConfig{}, want: "工作角色 · 通用"},
		// legacy overrides records the fallback: RoleInstructions replace the
		// builtin template wholesale. That is prompt-profile design, not a claim
		// that handoff redlines still apply after the override (CX-3).
		{name: "legacy overrides", profile: dingconfig.PromptProfileConfig{Role: dingconfig.PromptRoleHR, Risk: dingconfig.PromptRiskConservative, RoleInstructions: "只写客观事实", RiskInstructions: "逐项确认"}, want: "只写客观事实"},
		{name: "unknown role", profile: dingconfig.PromptProfileConfig{Role: "sales", Risk: dingconfig.PromptRiskBalanced}, wantErr: "unknown prompt role"},
		{name: "unknown risk", profile: dingconfig.PromptProfileConfig{Role: dingconfig.PromptRoleGeneral, Risk: "reckless"}, wantErr: "unknown prompt risk"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := PromptProfileEditableSource(test.profile)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("PromptProfileEditableSource() error = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil || !strings.Contains(got, test.want) {
				t.Fatalf("PromptProfileEditableSource() = %q, %v, want %q", got, err, test.want)
			}
		})
	}

	preset, err := PromptProfilePresetSource(dingconfig.PromptRoleOperations, dingconfig.PromptRiskPermissive)
	if err != nil || !strings.Contains(preset, "工作角色 · 运营") || !strings.Contains(preset, "风险偏好 · 放行") {
		t.Fatalf("PromptProfilePresetSource() = %q, %v", preset, err)
	}
	if _, err := PromptProfilePresetSource("missing", dingconfig.PromptRiskBalanced); err == nil {
		t.Fatal("PromptProfilePresetSource() accepted an unknown role")
	}
	if fallback := promptTemplateByID(promptRoleTemplates, "missing"); fallback.ID != dingconfig.PromptRoleGeneral {
		t.Fatalf("promptTemplateByID() fallback = %#v", fallback)
	}

	if got := parseCompiledPromptSourceLayers("  "); got != nil {
		t.Fatalf("empty compiled source = %#v", got)
	}
	malformed := promptSourceGlobalStart + "\nnot-base64\n" + promptSourceGlobalEnd
	parsed := parseCompiledPromptSourceLayers(malformed)
	if len(parsed) != 1 || parsed[0].Scope != "effective" || parsed[0].Content != malformed {
		t.Fatalf("malformed handoff fallback = %#v", parsed)
	}
	if got := compilePromptSourceLayers([]resolvedPromptSource{{Scope: "global", Content: "  "}}); got != "" {
		t.Fatalf("blank source compiled as %q", got)
	}

	var sb strings.Builder
	writePromptProfileModules(&sb, resolvedPromptProfile{Sources: []resolvedPromptSource{{Scope: "global", Content: "  "}}})
	if sb.Len() != 0 {
		t.Fatalf("blank source rendered as %q", sb.String())
	}
}
