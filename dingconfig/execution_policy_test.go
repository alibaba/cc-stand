package dingconfig

import (
	"strings"
	"testing"
)

func TestApplyDefaultsUsesRequiredExecutionPolicyForLegacySubscription(t *testing.T) {
	cfg := Config{Subscriptions: []SubscriptionConfig{{
		ID:     "legacy",
		Source: SourceConfig{Type: "group", Target: "cid"},
	}}}

	cfg.ApplyDefaults()

	if got := cfg.Subscriptions[0].ExecutionPolicy; got != ExecutionPolicyRequired {
		t.Fatalf("execution_policy = %q, want %q", got, ExecutionPolicyRequired)
	}
}

func TestValidateExecutionPolicy(t *testing.T) {
	for _, policy := range []string{ExecutionPolicyRequired, ExecutionPolicyAuto, ExecutionPolicyDisabled} {
		t.Run(policy, func(t *testing.T) {
			cfg := Config{Subscriptions: []SubscriptionConfig{{
				ID:              "sub",
				Source:          SourceConfig{Type: "group", Target: "cid"},
				ExecutionPolicy: policy,
			}}}
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
		})
	}

	cfg := Config{Subscriptions: []SubscriptionConfig{{
		ID:              "sub",
		Source:          SourceConfig{Type: "group", Target: "cid"},
		ExecutionPolicy: "sometimes",
	}}}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "execution_policy") {
		t.Fatalf("Validate() error = %v, want execution_policy error", err)
	}
}
