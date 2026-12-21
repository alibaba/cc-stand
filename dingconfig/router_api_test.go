package dingconfig

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRouterAPIConfig(t *testing.T) {
	cfg := DefaultConfig()
	a := AgentConfig{Type: APIOnly, APIProtocol: ProtocolJev, BaseURL: "https://api.typesafe.ai", APIKey: "synthetic", Model: "jev-latest"}
	cfg.Agents["fast"] = a
	cfg.DefaultRouterAgent = "fast"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if endpoint, err := a.RouterEndpoint(); err != nil || endpoint != "https://api.typesafe.ai/v1/systemone" {
		t.Fatal("systemone endpoint")
	}
	for _, url := range []string{"", "file:///tmp/config", "https://user:secret@host", "http://example.org", "https://host/api?key=abc", "https://host/#fragment"} {
		a.BaseURL = url
		if _, err := a.RouterEndpoint(); err == nil {
			t.Errorf("accepted %s", url)
		}
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.DefaultProxyAgent = "fast" },
		func(c *Config) { c.DefaultExecutionAgent = "fast" },
		func(c *Config) { c.Agents[DefaultProxyAgentName] = c.Agents["fast"] },
		func(c *Config) { c.Agents["execution"] = c.Agents["fast"] },
		func(c *Config) { c.A2A.BackendAgent = "fast" },
		func(c *Config) {
			c.Subscriptions = []SubscriptionConfig{{ID: "one", Source: SourceConfig{Type: "group", Target: "fake"}, ProxyAgent: "fast"}}
		},
		func(c *Config) {
			c.Subscriptions = []SubscriptionConfig{{ID: "one", Source: SourceConfig{Type: "group", Target: "fake"}, ExecutionAgent: "fast"}}
		},
		func(c *Config) { p := c.Agents["fast"]; p.APIKey = ""; c.Agents["fast"] = p },
		func(c *Config) { p := c.Agents["fast"]; p.Model = ""; c.Agents["fast"] = p },
	} {
		next := cfg.Clone()
		change(next)
		next.ApplyDefaults()
		if err := next.Validate(); err == nil {
			t.Error("invalid role or incomplete API profile accepted")
		}
	}
}

func TestRouterAPIKeyRedaction(t *testing.T) {
	const fakeKey = "synthetic-key-for-round-trip"
	profile := AgentConfig{Type: APIOnly, BaseURL: "https://example.invalid/v1", Model: "classifier", APIKey: fakeKey}
	body, err := json.Marshal(profile)
	if err != nil || strings.Contains(string(body), fakeKey) || strings.Contains(fmt.Sprintf("%v %+v %#v", profile, profile, profile), fakeKey) {
		t.Fatal("key present in JSON or diagnostic formatting")
	}
	data, err := yaml.Marshal(profile)
	var restored AgentConfig
	if err != nil || yaml.Unmarshal(data, &restored) != nil || restored.APIKey != fakeKey {
		t.Fatal("key did not round-trip through local YAML")
	}
}

func TestRouterFieldsRejectedOnSubscriptionOverrides(t *testing.T) {
	for _, a := range []AgentConfig{{APIKey: "synthetic"}, {APIProtocol: "openai"}, {BaseURL: "https://example.invalid"}, {Type: APIOnly}} {
		for _, sub := range []SubscriptionConfig{{Proxy: a}, {Execution: a}} {
			cfg := DefaultConfig()
			sub.ID = "one"
			sub.Source = SourceConfig{Type: "group", Target: "fake"}
			cfg.Subscriptions = []SubscriptionConfig{sub}
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "仅 API") {
				t.Fatalf("wrong subscription validation result: %v", err)
			}
		}
	}
}

func TestRouterAPIExplicitProtocol(t *testing.T) {
	for _, tc := range []struct{ protocol, base, want string }{
		{"", "https://api.typesafe.ai", "https://api.typesafe.ai/v1/chat/completions"},
		{ProtocolOpenAI, "https://gateway.test/v1/", "https://gateway.test/v1/chat/completions"},
		{ProtocolAnthropic, "https://gateway.test/v1/", "https://gateway.test/v1/messages"},
		{ProtocolJev, "https://gateway.test/v1/", "https://gateway.test/v1/systemone"},
		{ProtocolAnthropic, "https://gateway.test", "https://gateway.test/v1/messages"},
		{ProtocolAnthropic, "https://gateway.test/proxy/v1/messages/", "https://gateway.test/proxy/v1/messages"},
		{ProtocolOpenAI, "https://gateway.test/v1/messages", ""},
		{ProtocolAnthropic, "https://gateway.test/v1/systemone", ""},
		{"unknown", "https://gateway.test/v1", ""},
	} {
		u, err := (AgentConfig{APIProtocol: tc.protocol, BaseURL: tc.base}).RouterEndpoint()
		if u != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("protocol %q base %q: got %q err %v", tc.protocol, tc.base, u, err)
		}
	}
}
