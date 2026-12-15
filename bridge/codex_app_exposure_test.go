package bridge

import (
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestApplyCodexAppExposureDefault(t *testing.T) {
	tests := []struct {
		name      string
		agentType string
		role      string
		opts      map[string]any
		want      any
		wantSet   bool
	}{
		{name: "proxy defaults enabled", agentType: "codex", role: "proxy", opts: map[string]any{}, want: true, wantSet: true},
		{name: "execution defaults disabled", agentType: "codex", role: "execution", opts: map[string]any{}, want: false, wantSet: true},
		{name: "proxy explicit false is preserved", agentType: "codex", role: "proxy", opts: map[string]any{"expose_in_codex_app": false}, want: false, wantSet: true},
		{name: "execution explicit true is preserved", agentType: "codex", role: "execution", opts: map[string]any{"expose_in_codex_app": true}, want: true, wantSet: true},
		{name: "non codex remains untouched", agentType: "claudecode", role: "execution", opts: map[string]any{}, wantSet: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			applyCodexAppExposureDefault(tt.agentType, tt.role, tt.opts)
			got, ok := tt.opts["expose_in_codex_app"]
			if ok != tt.wantSet {
				t.Fatalf("option presence = %v, want %v", ok, tt.wantSet)
			}
			if ok && got != tt.want {
				t.Fatalf("expose_in_codex_app = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestMergeSubscriptionAgentOverrideMergesCodexOptions(t *testing.T) {
	base := dingconfig.AgentConfig{
		Model: "gpt-5.5",
		Options: map[string]any{
			"reasoning_effort":    "medium",
			"expose_in_codex_app": false,
		},
	}
	override := dingconfig.AgentConfig{
		Options: map[string]any{
			"reasoning_effort":    "high",
			"expose_in_codex_app": true,
		},
	}

	got := mergeSubscriptionAgentOverride(base, override)
	if got.Model != "gpt-5.5" {
		t.Fatalf("model = %q, want inherited gpt-5.5", got.Model)
	}
	if got.Options["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %#v, want high", got.Options["reasoning_effort"])
	}
	if got.Options["expose_in_codex_app"] != true {
		t.Fatalf("expose_in_codex_app = %#v, want true", got.Options["expose_in_codex_app"])
	}
}
