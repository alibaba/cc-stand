package dingconfig

import "testing"

func TestValidateAllowsAlwaysSendPolicy(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:         "sub_always",
		Name:       "完全自动",
		Platform:   "dingtalkdws",
		Source:     SourceConfig{Type: "group", Target: "cid-1"},
		Mode:       ModeTranslatePrivate,
		SendPolicy: SendPolicyAlways,
	}}
	cfg.ApplyDefaults()

	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() returned error: %v", err)
	}
}

func TestValidateRejectsUnknownSendPolicy(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:         "sub_invalid",
		Name:       "未知策略",
		Platform:   "dingtalkdws",
		Source:     SourceConfig{Type: "group", Target: "cid-1"},
		Mode:       ModeTranslatePrivate,
		SendPolicy: "draft_only",
	}}
	cfg.ApplyDefaults()

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate() succeeded, want error")
	}
}

func TestValidateRejectsUnknownDefaultSubscriptionSendPolicy(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Runtime.DefaultSubscriptions.Direct.Boundary.SendPolicy = "draft_only"

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate() succeeded, want error")
	}
}

func TestValidateRejectsUnknownDefaultSubscriptionTriggerScope(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Runtime.DefaultSubscriptions.GroupMentions.When.TriggerScope = "observe"

	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate() succeeded, want error")
	}
}
