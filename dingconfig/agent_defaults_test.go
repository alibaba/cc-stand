package dingconfig

import (
	"path/filepath"
	"testing"
)

func TestAgentProfileDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.DefaultAgentName("proxy") != "subscription_proxy" || cfg.DefaultAgentName("execution") != "execution" {
		t.Fatal("legacy defaults changed")
	}
	cfg.Agents["fast"] = AgentConfig{Type: "codex", Model: "fast-model"}
	cfg.DefaultProxyAgent = "fast"
	cfg.Subscriptions = []SubscriptionConfig{
		{ID: "new", Source: SourceConfig{Type: "group", Target: "new"}},
		{ID: "existing", Source: SourceConfig{Type: "group", Target: "existing"}, ProxyAgent: "subscription_proxy", ExecutionAgent: "execution"},
	}
	cfg.ApplyDefaults()
	if cfg.Subscriptions[0].ProxyAgent != "fast" || cfg.Subscriptions[0].ExecutionAgent != "execution" {
		t.Fatal("new subscription did not use role defaults")
	}
	cfg.DefaultExecutionAgent = "fast"
	cfg.ApplyDefaults()
	if cfg.Subscriptions[0].ExecutionAgent != "execution" || cfg.Subscriptions[1].ProxyAgent != "subscription_proxy" {
		t.Fatal("changing defaults rewrote existing selections")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DefaultProxyAgent != "fast" || loaded.DefaultExecutionAgent != "fast" {
		t.Fatal("default references did not survive save/load")
	}
	if loaded.Clone().DefaultProxyAgent != "fast" {
		t.Fatal("clone lost defaults")
	}
}

func TestAgentProfileDefaultsRejectMissingAndUnsuitable(t *testing.T) {
	for _, role := range []string{"proxy", "execution"} {
		cfg := DefaultConfig()
		if role == "proxy" {
			cfg.DefaultProxyAgent = "missing"
		} else {
			cfg.DefaultExecutionAgent = "missing"
		}
		if cfg.Validate() == nil {
			t.Fatalf("accepted missing %s profile", role)
		}
	}
	const typ = "test-default-proxy-unsuitable"
	proxyRoleUnsuitable[typ] = "synthetic rejection"
	defer delete(proxyRoleUnsuitable, typ)
	cfg := DefaultConfig()
	cfg.Agents["custom"] = AgentConfig{Type: typ}
	cfg.DefaultProxyAgent = "custom"
	if cfg.Validate() == nil {
		t.Fatal("accepted unsuitable default Proxy without subscriptions")
	}
}
