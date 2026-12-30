package dingconfig

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSemanticWhenStorage(t *testing.T) {
	w := CCWhen{TriggerScope: "others", Semantic: &SemanticTrigger{Description: "确认时间"}}
	if w.IsZero() {
		t.Fatal("empty condition")
	}
	clone := w.Clone()
	clone.Semantic.Description = "changed"
	if w.Semantic.Description != "确认时间" {
		t.Fatal("shared description")
	}
	data, err := yaml.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var legacy struct {
		Scope string `yaml:"trigger_scope"`
	}
	if err = yaml.Unmarshal(data, &legacy); err != nil || legacy.Scope != "none" {
		t.Fatalf("legacy widened: %s %v", data, err)
	}
	var restored CCWhen
	if err = yaml.Unmarshal(data, &restored); err != nil || restored.TriggerScope != "others" || restored.Semantic == nil {
		t.Fatalf("scope lost: %s %v", data, err)
	}
	for _, input := range []string{`{"semantic_trigger":null}`, `{"semantic_trigger":{}}`, `{"semantic_trigger":{"description":"   "}}`, `{"semantic_trigger":{"description":"ok","operator":"and"}}`, `{"trigger_keywords":[],"semantic_trigger":{"description":"ok"}}`} {
		var bad CCWhen
		if json.Unmarshal([]byte(input), &bad) == nil && bad.ValidateSemantic() == nil {
			t.Errorf("accepted %s", input)
		}
	}
	w.Semantic.Description = strings.Repeat("字", 501)
	if w.ValidateSemantic() == nil {
		t.Fatal("long description")
	}
}

func TestSemanticMatcherDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if _, ok := cfg.Agents["semantic_matcher"]; !ok || cfg.DefaultAgentName("router") != "semantic_matcher" {
		t.Fatal("new installation missing semantic matcher")
	}
	proxy, router := cfg.Agents[DefaultProxyAgentName], cfg.Agents[SemanticMatcherProfile]
	if router.Type == "" || router.Type != proxy.Type || router.Model != proxy.Model {
		t.Fatal("matcher must start with the proxy agent type and model")
	}
	cfg.SetDefaultAgentType("codex")
	if cfg.Agents[SemanticMatcherProfile].Type != router.Type {
		t.Fatal("changing the proxy also changed the matcher")
	}
	cfg.Agents["semantic_matcher"] = AgentConfig{Type: "pi", Model: "small"}
	cfg.SetDefaultAgentType("codex")
	cfg.ApplyDefaults()
	if router := cfg.Agents["semantic_matcher"]; router.Type != "pi" || router.Model != "small" {
		t.Fatal("overwrote independent matcher")
	}
}

func TestMissingSemanticMatcherUsesActiveProxyOnce(t *testing.T) {
	cfg := DefaultConfig()
	delete(cfg.Agents, SemanticMatcherProfile)
	cfg.DefaultProxyAgent = "work"
	cfg.DefaultRouterAgent = "fast"
	cfg.Agents["work"] = AgentConfig{Type: "codex", Model: "ordinary", WorkDir: "private", PermissionMode: "custom", SystemPrompt: "private", Options: map[string]any{"cli_path": "private"}}
	cfg.Agents["fast"] = AgentConfig{Type: "pi", Model: "lightweight"}
	cfg.ApplyDefaults()
	r := cfg.Agents[SemanticMatcherProfile]
	if r.Type != "codex" || r.Model != "ordinary" || r.WorkDir != "" || r.PermissionMode != "" || r.SystemPrompt != "" || r.Options != nil {
		t.Fatal("matcher must only copy the type and model of the selected message processor")
	}
	if cfg.DefaultAgentName("router") != "fast" {
		t.Fatal("custom default matcher dropped")
	}
	cfg.DefaultProxyAgent = ""
	cfg.ApplyDefaults()
	if cfg.Agents[SemanticMatcherProfile].Model != "ordinary" {
		t.Fatal("existing matcher should stay independent")
	}
}

func TestSemanticRuntimeRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DefaultRouterAgent = "subscription_proxy"
	cfg.Runtime.DefaultSubscriptions.Direct.When = CCWhen{TriggerScope: "others", Semantic: &SemanticTrigger{Description: "活动邀请"}}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var round Config
	if err = yaml.Unmarshal(data, &round); err != nil {
		t.Fatal(err)
	}
	if round.DefaultRouterAgent != "subscription_proxy" || round.Runtime.DefaultSubscriptions.Direct.When.TriggerScope != "others" || round.Runtime.DefaultSubscriptions.Direct.When.Semantic == nil {
		t.Fatal("lost default matcher on YAML round trip")
	}
	data, err = json.Marshal(round)
	if err != nil {
		t.Fatal(err)
	}
	var api Config
	if err = json.Unmarshal(data, &api); err != nil || api.DefaultRouterAgent != "subscription_proxy" || api.Runtime.DefaultSubscriptions.Direct.When.Semantic == nil {
		t.Fatal("lost matcher in API", err)
	}
	cfg.DefaultRouterAgent = "unconfigured"
	if err = cfg.Validate(); err == nil || !strings.Contains(err.Error(), "default_router_agent") {
		t.Fatal("missing profile accepted", err)
	}
}
