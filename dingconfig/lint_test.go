package dingconfig

import (
	"strings"
	"testing"
)

// TestLintWarnsOnUnknownTriggerScope covers the shipped-documentation bug: the
// configuration reference showed `trigger_scope: keywords`, which is not a legal
// value. EffectiveTriggerScope silently fell back to "others", so an operator who
// believed they had narrowed the subscription to keyword-only triggering actually
// got "every peer message, filtered by keywords" — a different and much wider
// behavior, with no diagnostic anywhere.
//
// This cannot be a Validate() error: Load validates, so rejecting an
// already-written config would stop the server from booting for everyone who
// followed that documentation. It is a warning surfaced by doctor and at server
// startup instead.
func TestLintWarnsOnUnknownTriggerScope(t *testing.T) {
	cfg := Config{Subscriptions: []SubscriptionConfig{
		{ID: "sub_keywords", TriggerScope: "keywords", TriggerKeywords: []string{"帮忙"}},
		{ID: "sub_ok", TriggerScope: TriggerScopeOthers},
		{ID: "sub_empty"},
	}}

	warnings := cfg.Lint()
	if len(warnings) != 1 {
		t.Fatalf("warnings = %+v, want exactly one for sub_keywords", warnings)
	}
	w := warnings[0]
	if w.Path != "subscriptions[sub_keywords].trigger_scope" {
		t.Fatalf("path = %q, want the offending subscription field", w.Path)
	}
	for _, want := range []string{"keywords", TriggerScopeOthers, TriggerScopeAll, TriggerScopeMe, TriggerScopeNone, "trigger_keywords"} {
		if !strings.Contains(w.Message, want) {
			t.Fatalf("message = %q, want it to mention %q", w.Message, want)
		}
	}
	if got := cfg.Subscriptions[0].EffectiveTriggerScope(); got != TriggerScopeOthers {
		t.Fatalf("EffectiveTriggerScope = %q, want the documented fallback %q", got, TriggerScopeOthers)
	}
}

func TestValidTriggerScope(t *testing.T) {
	for _, value := range []string{"", TriggerScopeAll, TriggerScopeOthers, TriggerScopeMe, TriggerScopeNone} {
		if !ValidTriggerScope(value) {
			t.Errorf("ValidTriggerScope(%q) = false, want true", value)
		}
	}
	for _, value := range []string{"keywords", "ALL", "none ", "keyword"} {
		if ValidTriggerScope(value) {
			t.Errorf("ValidTriggerScope(%q) = true, want false", value)
		}
	}
}

// TestLintDoesNotMutateConfig keeps Lint safe to call on a shared config
// snapshot: doctor and server startup both read the live config.
func TestLintDoesNotMutateConfig(t *testing.T) {
	cfg := Config{Subscriptions: []SubscriptionConfig{{ID: "s1", TriggerScope: "keywords"}}}
	before := cfg.Subscriptions[0].TriggerScope
	_ = cfg.Lint()
	_ = cfg.Lint()
	if cfg.Subscriptions[0].TriggerScope != before {
		t.Fatalf("Lint mutated trigger_scope: %q -> %q", before, cfg.Subscriptions[0].TriggerScope)
	}
}
