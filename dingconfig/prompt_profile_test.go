package dingconfig

import (
	"strings"
	"testing"
)

func TestPromptProfileDefaultsAndYAMLRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.PromptProfile.Role != PromptRoleGeneral || cfg.PromptProfile.Risk != PromptRiskBalanced {
		t.Fatalf("default prompt profile = %#v", cfg.PromptProfile)
	}
	cfg.PromptProfile = PromptProfileConfig{
		Role:             PromptRoleEngineering,
		Risk:             PromptRiskPermissive,
		Source:           "## 我的全局 Prompt\n\n先验证再结论",
		RoleInstructions: "先验证再结论",
	}
	cfg.Subscriptions = []SubscriptionConfig{{
		ID: "sub-profile", Name: "研发群", Platform: "dingtalkdws",
		Source:        SourceConfig{Type: "group", Target: "cid-profile"},
		SendPolicy:    SendPolicyApproval,
		PromptProfile: PromptProfileConfig{Risk: PromptRiskConservative, Source: "## 当前订阅\n\n所有写操作逐项确认", RiskInstructions: "所有写操作逐项确认"},
	}}
	path := t.TempDir() + "/config.yaml"
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.PromptProfile != cfg.PromptProfile || loaded.Subscriptions[0].PromptProfile != cfg.Subscriptions[0].PromptProfile {
		t.Fatalf("round trip profiles = global %#v sub %#v", loaded.PromptProfile, loaded.Subscriptions[0].PromptProfile)
	}
}

func TestPromptProfileLegacyConfigUsesSafeDefaults(t *testing.T) {
	cfg := &Config{}
	cfg.ApplyDefaults()
	if cfg.PromptProfile.Role != PromptRoleGeneral || cfg.PromptProfile.Risk != PromptRiskBalanced {
		t.Fatalf("legacy defaults = %#v", cfg.PromptProfile)
	}
}

func TestPromptProfileAcceptsHandoffRoleWithoutChangingDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.PromptProfile.Role != PromptRoleGeneral || cfg.PromptProfile.Risk != PromptRiskBalanced {
		t.Fatalf("default prompt profile = %#v", cfg.PromptProfile)
	}
	cfg.PromptProfile.Role = PromptRoleHandoff
	if err := cfg.Validate(); err != nil {
		t.Fatalf("handoff role should be valid: %v", err)
	}
	if cfg.PromptProfile.Role != PromptRoleHandoff {
		t.Fatalf("handoff role was rewritten: %#v", cfg.PromptProfile)
	}
}

func TestPromptProfileValidation(t *testing.T) {
	tests := []struct {
		name    string
		profile PromptProfileConfig
		want    string
	}{
		{name: "unknown role", profile: PromptProfileConfig{Role: "sales", Risk: PromptRiskBalanced}, want: ".role"},
		{name: "unknown risk", profile: PromptProfileConfig{Role: PromptRoleGeneral, Risk: "reckless"}, want: ".risk"},
		{name: "role template too large", profile: PromptProfileConfig{RoleInstructions: strings.Repeat("x", PromptTemplateMaxBytes+1)}, want: "role_instructions"},
		{name: "risk template too large", profile: PromptProfileConfig{RiskInstructions: strings.Repeat("x", PromptTemplateMaxBytes+1)}, want: "risk_instructions"},
		{name: "prompt source too large", profile: PromptProfileConfig{Source: strings.Repeat("x", PromptSourceMaxBytes+1)}, want: ".source"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.PromptProfile = test.profile
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate() error = %v, want %q", err, test.want)
			}
		})
	}
}
