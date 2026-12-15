package dingconfig

import (
	"strings"
	"testing"
)

// syntheticBlockedType keeps the gate's three-route coverage independent of
// any real adapter's ban status: entries come and go with L2 evidence, and the
// mechanism tests must not go blind if the map's real entries change.
const syntheticBlockedType = "synthetic-proxy-blocked"

func blockSyntheticType(t *testing.T) {
	t.Helper()
	proxyRoleUnsuitable[syntheticBlockedType] = "test-only entry: exercises the gate mechanics; must stay an execution agent"
	t.Cleanup(func() { delete(proxyRoleUnsuitable, syntheticBlockedType) })
}

// A proxy-unsuitable adapter must be rejected on every route that can decide
// the proxy role, and on none of the routes that decide execution. Without the
// three-route coverage, blocking the shared template alone would leave
// subscription-level overrides as a silent bypass.
func TestValidateRejectsProxyUnsuitableAgentOnEveryProxyRoute(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutate     func(*Config)
		wantSubstr string
	}{
		{
			name: "shared proxy template",
			mutate: func(cfg *Config) {
				proxy := cfg.Agents[DefaultProxyAgentName]
				proxy.Type = syntheticBlockedType
				cfg.Agents[DefaultProxyAgentName] = proxy
			},
			wantSubstr: "agents.subscription_proxy.type",
		},
		{
			name: "per-subscription proxy type override",
			mutate: func(cfg *Config) {
				cfg.Subscriptions = []SubscriptionConfig{{
					ID:         "sub-override",
					Platform:   "dingtalkdws",
					Source:     SourceConfig{Type: "group", Target: "cid-1"},
					Mode:       ModeTranslatePrivate,
					SendPolicy: SendPolicyApproval,
					Proxy:      AgentConfig{Type: syntheticBlockedType},
				}}
			},
			wantSubstr: `subscription "sub-override" proxy.type`,
		},
		{
			name: "named proxy_agent template",
			mutate: func(cfg *Config) {
				cfg.Agents["blocked_proxy"] = AgentConfig{Type: syntheticBlockedType, WorkDir: "."}
				cfg.Subscriptions = []SubscriptionConfig{{
					ID:         "sub-named",
					Platform:   "dingtalkdws",
					Source:     SourceConfig{Type: "group", Target: "cid-1"},
					Mode:       ModeTranslatePrivate,
					SendPolicy: SendPolicyApproval,
					ProxyAgent: "blocked_proxy",
				}}
			},
			wantSubstr: `subscription "sub-named" proxy_agent "blocked_proxy"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blockSyntheticType(t)
			cfg := DefaultConfig()
			tc.mutate(cfg)
			cfg.ApplyDefaults()
			err := cfg.Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want proxy role rejection")
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("Validate() error = %v, want it to name %s", err, tc.wantSubstr)
			}
			// The reason has to travel with the error: this rejection surfaces
			// in the web console and CLI, where the type name alone does not
			// tell the operator which role is still available.
			if !strings.Contains(err.Error(), "execution agent") {
				t.Fatalf("Validate() error = %v, want the reason to name the allowed role", err)
			}
		})
	}
}

// The restriction is role-scoped, not an adapter ban. Execution must stay open,
// otherwise the whole adapter becomes unreachable through config.
func TestValidateAllowsProxyUnsuitableAgentOnExecutionRole(t *testing.T) {
	blockSyntheticType(t)
	cfg := DefaultConfig()
	execution := cfg.Agents["execution"]
	execution.Type = syntheticBlockedType
	cfg.Agents["execution"] = execution
	cfg.Agents["blocked_worker"] = AgentConfig{Type: syntheticBlockedType, WorkDir: "."}
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:             "sub-exec",
		Platform:       "dingtalkdws",
		Source:         SourceConfig{Type: "group", Target: "cid-1"},
		Mode:           ModeTranslatePrivate,
		SendPolicy:     SendPolicyApproval,
		Execution:      AgentConfig{Type: syntheticBlockedType},
		ExecutionAgent: "blocked_worker",
	}}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() error = %v, want a proxy-blocked type accepted on the execution role", err)
	}
}

// An empty proxy_agent means the shared template, both before and after
// ApplyDefaults. Validate runs on both shapes (config load and API PUT), so a
// presence-blind check here would let the pre-defaults shape through.
func TestValidateRejectsProxyUnsuitableSharedTemplateBeforeApplyDefaults(t *testing.T) {
	blockSyntheticType(t)
	cfg := DefaultConfig()
	proxy := cfg.Agents[DefaultProxyAgentName]
	proxy.Type = syntheticBlockedType
	cfg.Agents[DefaultProxyAgentName] = proxy
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:         "sub-no-defaults",
		Platform:   "dingtalkdws",
		Source:     SourceConfig{Type: "group", Target: "cid-1"},
		Mode:       ModeTranslatePrivate,
		SendPolicy: SendPolicyApproval,
	}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate() = nil before ApplyDefaults, want proxy role rejection")
	}
}

func TestProxyRoleRejectionReportsAllowedTypes(t *testing.T) {
	if _, blocked := ProxyRoleRejection("claudecode"); blocked {
		t.Fatal("claudecode must remain usable as the subscription proxy")
	}
	if _, blocked := ProxyRoleRejection(""); blocked {
		t.Fatal("an unset agent type must not be treated as proxy-unsuitable")
	}
}

func TestDeepSeekProfilesCanServeBothRolesWithoutChangingDefaults(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agents["deepseek_proxy"] = AgentConfig{Type: "deepseek", WorkDir: "."}
	cfg.Agents["deepseek_execution"] = AgentConfig{Type: "deepseek", WorkDir: "."}
	cfg.DefaultProxyAgent = "deepseek_proxy"
	cfg.DefaultExecutionAgent = "deepseek_execution"
	cfg.Subscriptions = []SubscriptionConfig{{
		ID: "deepseek-roles", Platform: "dingtalkdws",
		Source: SourceConfig{Type: "group", Target: "synthetic-group"},
		Mode:   ModeTranslatePrivate, SendPolicy: SendPolicyApproval,
		ProxyAgent: "deepseek_proxy", ExecutionAgent: "deepseek_execution",
	}}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DeepSeek role selection: %v", err)
	}
	for _, name := range []string{DefaultProxyAgentName, "execution"} {
		if cfg.Agents[name].Type != "claudecode" {
			t.Fatalf("built-in %s default changed to %q", name, cfg.Agents[name].Type)
		}
	}
}

// TestProxyRoleAllowsHermesAfterL2 pins the 2026-08-27 lifting of the ban
// recorded on 2026-08-17. The lift followed the owner-approved P2 path
// (specs/epic-fixed-hermes-proxy.md appendix C): a neutral carrier scenario
// (simple_ack_while_proxy_running) was added so the gate measures only the
// interrupt-and-redeliver mechanism, and the gate was redefined as
// correction_while_proxy_running + simple_ack_while_proxy_running. Both
// reached clean 3/3 through the production hermes adapter on 2026-08-27, and
// a codex replay baseline confirmed scenario passability
// (docs/agent-interaction-verification.md 2026-08-27 entries). The earlier
// failure shapes — the reply/act/ignored flip and the later conservative
// ignore on the chatter carrier — are documented there; this test guards the
// lifted state, and a future regression must re-record L2 evidence before a
// new entry lands in proxyRoleUnsuitable, not a silent map edit.
func TestProxyRoleAllowsHermesAfterL2(t *testing.T) {
	if reason, blocked := ProxyRoleRejection("hermes"); blocked {
		t.Fatalf("hermes must be allowed on the proxy role after the 2026-08-27 L2 gate, still blocked: %q", reason)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Config)
	}{
		{
			name: "shared proxy template",
			mutate: func(cfg *Config) {
				proxy := cfg.Agents[DefaultProxyAgentName]
				proxy.Type = "hermes"
				cfg.Agents[DefaultProxyAgentName] = proxy
			},
		},
		{
			name: "per-subscription proxy type override",
			mutate: func(cfg *Config) {
				cfg.Subscriptions = []SubscriptionConfig{{
					ID:         "sub-override",
					Platform:   "dingtalkdws",
					Source:     SourceConfig{Type: "group", Target: "cid-1"},
					Mode:       ModeTranslatePrivate,
					SendPolicy: SendPolicyApproval,
					Proxy:      AgentConfig{Type: "hermes"},
				}}
			},
		},
		{
			name: "named proxy_agent template",
			mutate: func(cfg *Config) {
				cfg.Agents["hermes_proxy"] = AgentConfig{Type: "hermes", WorkDir: "."}
				cfg.Subscriptions = []SubscriptionConfig{{
					ID:         "sub-named",
					Platform:   "dingtalkdws",
					Source:     SourceConfig{Type: "group", Target: "cid-1"},
					Mode:       ModeTranslatePrivate,
					SendPolicy: SendPolicyApproval,
					ProxyAgent: "hermes_proxy",
				}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tc.mutate(cfg)
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate() = %v, want hermes accepted on the proxy role after the L2 gate", err)
			}
		})
	}
}
