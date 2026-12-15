package acpsession

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestListModelOptionsReadsSessionConfig(t *testing.T) {
	cfg, record := scriptedConfig(t, map[string][]any{
		"session/new": {map[string]any{
			"sessionId": "probe-session",
			"configOptions": []any{
				map[string]any{"type": "select", "id": "mode", "name": "Mode", "currentValue": "agent",
					"options": []any{map[string]any{"value": "agent", "name": "Agent"}}},
				map[string]any{"type": "select", "id": "model", "name": "Model", "currentValue": "default",
					"options": []any{
						map[string]any{"value": "default", "name": "Auto"},
						map[string]any{"value": "composer-2.5", "name": "Composer 2.5"},
					}},
			},
		}},
	})
	models, err := ListModelOptions(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := []agentruntime.ModelOption{{Name: "default", Desc: "Auto"}, {Name: "composer-2.5", Desc: "Composer 2.5"}}
	if !reflect.DeepEqual(models, want) {
		t.Fatalf("models = %#v, want %#v", models, want)
	}
	launches, probes := 0, 0
	for _, m := range acptest.Read(t, record) {
		switch m.Method {
		case "launch":
			launches++
			cwd, _ := m.Params["cwd"].(string)
			if !strings.HasPrefix(filepath.Base(cwd), "cc-stand-acp-models-") {
				t.Fatalf("probe launched in %q; a model catalog must be probed in a private temp dir, not the caller workspace", cwd)
			}
			if _, err := os.Stat(cwd); !os.IsNotExist(err) {
				t.Fatalf("probe dir %q was not cleaned up", cwd)
			}
		case "session/new":
			probes++
			cwd, _ := m.Params["cwd"].(string)
			if !strings.HasPrefix(filepath.Base(cwd), "cc-stand-acp-models-") {
				t.Fatalf("session/new cwd = %q, want a private temp dir", cwd)
			}
		}
	}
	if launches != 1 || probes != 1 {
		t.Fatalf("launches/probes = %d/%d", launches, probes)
	}
}

func TestListModelOptionsConfiguredSelectorPreservesOpaqueValues(t *testing.T) {
	const first = `  ["synthetic-provider",  "synthetic-\\model\"name"]  `
	const second = ` ["synthetic-provider", "synthetic-\u006dodel"] `
	entries := []any{
		map[string]any{"value": first, "name": "  First model  "},
		map[string]any{"value": second, "name": "  Second model  "},
	}
	for _, id := range []string{"model", "model_catalog"} {
		for _, grouped := range []bool{false, true} {
			t.Run(id+map[bool]string{false: "/ungrouped", true: "/grouped"}[grouped], func(t *testing.T) {
				var options any = entries
				if grouped {
					options = []any{
						map[string]any{"group": "first", "name": "First", "options": entries[:1]},
						map[string]any{"group": "second", "name": "Second", "options": entries[1:]},
					}
				}
				catalog := []any{map[string]any{
					"type": "select", "id": id, "name": "Model", "currentValue": first, "options": options,
				}}
				if id != "model" {
					catalog = append([]any{modelConfigSelectFixture("model", "legacy", false, "legacy")}, catalog...)
				}
				cfg, _ := scriptedConfig(t, modelConfigOpenFixture("session/new", catalog))
				cfg.ModelConfigID = id
				models, err := ListModelOptions(t.Context(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				want := []agentruntime.ModelOption{{Name: first, Desc: "First model"}, {Name: second, Desc: "Second model"}}
				if !reflect.DeepEqual(models, want) {
					t.Fatalf("models = %#v, want native opaque values %#v", models, want)
				}
			})
		}
	}
}

func TestListModelOptionsConfiguredSelectorRejectsInvalidCatalog(t *testing.T) {
	selector := modelConfigSelectFixture("model_catalog", "native", false, "native")
	boolean := map[string]any{"type": "boolean", "id": "model_catalog", "name": "Toggle", "currentValue": false}
	for _, tc := range []struct {
		name    string
		options []any
		wantErr string
	}{
		{"missing", nil, "did not advertise the requested model config option"},
		{"duplicate", []any{selector, selector}, "ambiguous model config options"},
		{"boolean collision", []any{selector, boolean}, "ambiguous model config options"},
		{"not select", []any{boolean}, "model config option is not a select"},
		{"empty", []any{modelConfigSelectFixture("model_catalog", "", false)}, "did not advertise a model config option"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := append([]any{modelConfigSelectFixture("model", "legacy", false, "legacy")}, tc.options...)
			cfg, _ := scriptedConfig(t, modelConfigOpenFixture("session/new", catalog))
			cfg.ModelConfigID = "model_catalog"
			models, err := ListModelOptions(t.Context(), cfg)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("models = %#v, error = %v, want %q", models, err, tc.wantErr)
			}
		})
	}
}

func TestListModelOptionsLegacyNormalizesFirstSelector(t *testing.T) {
	const raw = `  ["synthetic-provider",  "synthetic-\\model\"name"]  `
	cfg, _ := scriptedConfig(t, modelConfigOpenFixture("session/new", []any{
		modelConfigSelectFixture("model_catalog", "other", false, "other"),
		map[string]any{
			"type": "select", "id": "model", "name": "Model", "currentValue": raw,
			"options": []any{
				map[string]any{"value": raw, "name": "  Opaque model  "},
				map[string]any{"value": "  ", "name": "Blank"},
			},
		},
		modelConfigSelectFixture("model", "second", false, "second"),
	}))
	models, err := ListModelOptions(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := []agentruntime.ModelOption{{Name: strings.TrimSpace(raw), Desc: "Opaque model"}}
	if !reflect.DeepEqual(models, want) {
		t.Fatalf("legacy models = %#v, want %#v", models, want)
	}
}

func TestListModelOptionsRejectsEmptyCatalog(t *testing.T) {
	cfg, _ := testConfig(t)
	if _, err := ListModelOptions(t.Context(), cfg); err == nil {
		t.Fatal("agent without a model config option was accepted")
	}
}

func TestModelOptionsFromConfigOptions(t *testing.T) {
	selectWith := func(id acp.SessionConfigId, options acp.SessionConfigSelectOptions) acp.SessionConfigOption {
		return acp.SessionConfigOption{Select: &acp.SessionConfigOptionSelect{Id: id, Options: options}}
	}
	ungrouped := func(entries ...acp.SessionConfigSelectOption) acp.SessionConfigSelectOptions {
		options := acp.SessionConfigSelectOptionsUngrouped(entries)
		return acp.SessionConfigSelectOptions{Ungrouped: &options}
	}
	t.Run("ungrouped skips other selectors and empty values", func(t *testing.T) {
		options := []acp.SessionConfigOption{
			{Boolean: &acp.SessionConfigOptionBoolean{Id: "fast"}},
			selectWith("mode", ungrouped(acp.SessionConfigSelectOption{Value: "agent", Name: "Agent"})),
			selectWith("model", ungrouped(
				acp.SessionConfigSelectOption{Value: "default", Name: "Auto"},
				acp.SessionConfigSelectOption{Value: "composer-2.5", Name: "Composer 2.5"},
				acp.SessionConfigSelectOption{Value: "  ", Name: "blank"},
			)),
		}
		want := []agentruntime.ModelOption{{Name: "default", Desc: "Auto"}, {Name: "composer-2.5", Desc: "Composer 2.5"}}
		if got := modelOptionsFromConfigOptions(options); !reflect.DeepEqual(got, want) {
			t.Fatalf("models = %#v, want %#v", got, want)
		}
	})
	t.Run("grouped options flatten in group order", func(t *testing.T) {
		groups := acp.SessionConfigSelectOptionsGrouped{
			{Name: "First", Options: []acp.SessionConfigSelectOption{{Value: "grok-4.7", Name: "Grok 4.7"}}},
			{Name: "Second", Options: []acp.SessionConfigSelectOption{{Value: "gpt-5.2", Name: "GPT-5.2"}}},
		}
		options := []acp.SessionConfigOption{selectWith("model", acp.SessionConfigSelectOptions{Grouped: &groups})}
		want := []agentruntime.ModelOption{{Name: "grok-4.7", Desc: "Grok 4.7"}, {Name: "gpt-5.2", Desc: "GPT-5.2"}}
		if got := modelOptionsFromConfigOptions(options); !reflect.DeepEqual(got, want) {
			t.Fatalf("models = %#v, want %#v", got, want)
		}
	})
	t.Run("catalog trims opaque values and keeps first model selector", func(t *testing.T) {
		options := []acp.SessionConfigOption{
			selectWith("model", ungrouped(acp.SessionConfigSelectOption{
				Value: `  ["synthetic-provider","synthetic-model"]  `, Name: "  Opaque model  ",
			})),
			selectWith("model", ungrouped(acp.SessionConfigSelectOption{Value: "second", Name: "Second"})),
		}
		want := []agentruntime.ModelOption{{Name: `["synthetic-provider","synthetic-model"]`, Desc: "Opaque model"}}
		if got := modelOptionsFromConfigOptions(options); !reflect.DeepEqual(got, want) {
			t.Fatalf("models = %#v, want %#v", got, want)
		}
	})
	t.Run("missing model selector yields nothing", func(t *testing.T) {
		options := []acp.SessionConfigOption{selectWith("mode", ungrouped(acp.SessionConfigSelectOption{Value: "agent", Name: "Agent"}))}
		if got := modelOptionsFromConfigOptions(options); len(got) != 0 {
			t.Fatalf("models = %#v, want empty", got)
		}
	})
}
