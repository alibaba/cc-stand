package codex

import (
	"testing"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestConfiguredModels_BoundaryConditions(t *testing.T) {
	a := &Agent{
		providers: []agentruntime.ProviderConfig{
			{Models: []agentruntime.ModelOption{{Name: "first"}}},
			{Models: []agentruntime.ModelOption{{Name: "second"}}},
		},
	}

	tests := []struct {
		name      string
		activeIdx int
		wantNil   bool
		wantName  string
	}{
		{name: "negative index", activeIdx: -1, wantNil: true},
		{name: "out of range", activeIdx: 2, wantNil: true},
		{name: "valid index", activeIdx: 1, wantName: "second"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a.activeIdx = tt.activeIdx
			got := a.configuredModels()
			if tt.wantNil {
				if got != nil {
					t.Fatalf("configuredModels() = %v, want nil", got)
				}
				return
			}
			if len(got) != 1 || got[0].Name != tt.wantName {
				t.Fatalf("configuredModels() = %v, want %q", got, tt.wantName)
			}
		})
	}
}

func TestGetModel_PrefersActiveProviderModel(t *testing.T) {
	a := &Agent{
		model: "gpt-4.1-mini",
		providers: []agentruntime.ProviderConfig{
			{Name: "openai", Model: "gpt-5.4"},
		},
		activeIdx: 0,
	}

	if got := a.GetModel(); got != "gpt-5.4" {
		t.Fatalf("GetModel() = %q, want gpt-5.4", got)
	}
}

func TestNormalizeCodexModel_DefaultUsesGPT55(t *testing.T) {
	tests := []string{"default", " Default ", "DEFAULT"}
	for _, raw := range tests {
		if got := normalizeCodexModel(raw); got != codexDefaultModel {
			t.Fatalf("normalizeCodexModel(%q) = %q, want %q", raw, got, codexDefaultModel)
		}
	}
}

func TestGetModel_NormalizesDefaultModel(t *testing.T) {
	a := &Agent{model: "default"}
	if got := a.GetModel(); got != codexDefaultModel {
		t.Fatalf("GetModel() = %q, want %q", got, codexDefaultModel)
	}

	a = &Agent{
		model: "gpt-5.4",
		providers: []agentruntime.ProviderConfig{
			{Name: "openai", Model: "default"},
		},
		activeIdx: 0,
	}
	if got := a.GetModel(); got != codexDefaultModel {
		t.Fatalf("GetModel() with provider default = %q, want %q", got, codexDefaultModel)
	}
}

func TestNormalizeAppServerURL_StdIOIsExplicit(t *testing.T) {
	for _, raw := range []string{"stdio", " stdio "} {
		if got := normalizeAppServerURL(raw); got != "stdio://" {
			t.Fatalf("normalizeAppServerURL(%q) = %q, want stdio://", raw, got)
		}
	}
}

func TestNormalizeAppServerURL_EmptyUsesStdIO(t *testing.T) {
	if got := normalizeAppServerURL(""); got != "stdio://" {
		t.Fatalf("normalizeAppServerURL(empty) = %q, want stdio://", got)
	}
}
