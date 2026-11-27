package dingconfig

import "fmt"

// DefaultProxyAgentName is the built-in agent template every subscription
// inherits for the proxy role unless it names another one.
const DefaultProxyAgentName = "subscription_proxy"

// proxyRoleUnsuitable maps an agent type to the reason it must not drive the
// subscription proxy role. Execution stays open to every registered adapter:
// an execution agent runs one task to completion and returns a result, while
// the proxy owns a live conversation and can be interrupted mid-turn by a new
// message. That interrupt-and-redispatch path is what entries here fail.
//
// This is a deliberately blunt gate, not a capability negotiation. An adapter
// lands here only with a recorded L2 result showing the proxy role misbehaving
// in a user-visible way, and leaves only by re-running that L2 and updating
// docs/agent-interaction-verification.md. Keep the reason specific enough that
// the next reader can tell what evidence would lift it. The map may be empty;
// the three-route mechanism below and its synthetic-type tests stay in place
// either way.
//
// hermes history (listed 2026-08-17, lifted 2026-08-27): the ban recorded the
// interrupt-and-redispatch decision flip (chatter_while_proxy_running 1/3).
// The 2026-08-26 joint investigation established that `-z` oneshot has NO
// continuation channel at all (v0.20.0: argparse accepts `--resume` but the
// oneshot dispatch drops it — re-verify on every hermes upgrade), so
// cross-turn continuity rests entirely on the StatelessTurns() bootstrap;
// the 2026-08-27 delivery-cursor fix (specs/epic-fixed-hermes-proxy.md T2)
// re-delivered the interrupted round's unanswered input as new:true and
// eliminated the flip. The same-day gate re-run then failed on the scenario
// carrier instead: chatter_while_proxy_running asks the proxy to assert a
// non-subscriber-dictated, unverified number, which collides with the safety
// rules for every compliant model (fixture defect, per the 2026-08-17
// quote-carrier precedent). The owner-approved lift (P2) added the neutral
// simple_ack_while_proxy_running scenario and redefined the gate as
// correction_while_proxy_running + simple_ack_while_proxy_running: both
// reached clean 3/3 through the production hermes adapter on 2026-08-27, with
// a codex baseline confirming scenario passability
// (docs/agent-interaction-verification.md 2026-08-27 entries,
// specs/epic-fixed-hermes-proxy.md appendix C). The same-day MR review then
// showed the original simple_ack carrier had no discriminating power — its
// expected token 「已收到」overlapped the interrupt message 「收到」, so the
// pre-fix failure shape could also pass; the carrier now carries a neutral
// placeholder token (A7) that only a reply to the redelivered m-a can hit,
// and the gate re-run reached clean 3/3 again on that carrier.
// chatter_while_proxy_running
// stays in the fixture as a documented safety-boundary scenario, no longer a
// gate criterion; if that boundary needs gate coverage, it must get its own
// scenario whose expectation is ignore/clarify, not relay.
//
// The gate sits on Config validation, which every operator route goes through
// (Load, the /api/config PUT, and subscription commands), and deliberately not
// at proxy dispatch: the L2 replay harness builds its Config in-process and must
// keep running the blocked combination, otherwise the evidence needed to lift an
// entry could never be regenerated.
var proxyRoleUnsuitable = map[string]string{}

// ProxyRoleRejection returns the reason an agent type is barred from the proxy
// role. It reports false for every type that is allowed.
func ProxyRoleRejection(agentType string) (string, bool) {
	reason, blocked := proxyRoleUnsuitable[agentType]
	return reason, blocked
}

// validateProxyRoleAgents rejects a config that would put a proxy-unsuitable
// agent type on the proxy role, through any of the three routes that decide it:
// the shared template, a subscription's named template, or a per-subscription
// type override. Execution-role selections are untouched.
//
// The routes are checked independently instead of reusing the engine's merge
// logic, so this stays a local config check and cannot drift into a second
// implementation of agent resolution.
func (c *Config) validateProxyRoleAgents() error {
	defaultName := c.DefaultAgentName("proxy")
	if reason, blocked := ProxyRoleRejection(c.Agents[defaultName].Type); blocked && defaultName != DefaultProxyAgentName {
		return fmt.Errorf("default proxy agent %q cannot serve the subscription proxy role: %s", defaultName, reason)
	}

	if reason, blocked := ProxyRoleRejection(c.Agents[DefaultProxyAgentName].Type); blocked {
		return fmt.Errorf("agents.%s.type %q cannot serve the subscription proxy role: %s",
			DefaultProxyAgentName, c.Agents[DefaultProxyAgentName].Type, reason)
	}
	for _, s := range c.Subscriptions {
		if reason, blocked := ProxyRoleRejection(s.Proxy.Type); blocked {
			return fmt.Errorf("subscription %q proxy.type %q cannot serve the subscription proxy role: %s",
				s.ID, s.Proxy.Type, reason)
		}
		name := s.ProxyAgent
		if name == "" {
			// ApplyDefaults may not have run yet; mirror the default it would set.
			name = c.DefaultAgentName("proxy")
		}
		if name == DefaultProxyAgentName {
			// Already covered by the shared-template check above.
			continue
		}
		named, ok := c.Agents[name]
		if !ok {
			// Unknown names are the engine's error to report at dispatch time;
			// this check only rules on types it can actually see.
			continue
		}
		if reason, blocked := ProxyRoleRejection(named.Type); blocked {
			return fmt.Errorf("subscription %q proxy_agent %q has type %q, which cannot serve the subscription proxy role: %s",
				s.ID, name, named.Type, reason)
		}
	}
	return nil
}
