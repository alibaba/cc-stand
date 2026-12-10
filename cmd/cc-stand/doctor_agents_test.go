package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cc-stand/dingconfig"
)

func findAgentCheck(t *testing.T, checks []agentCheck, name string) agentCheck {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no agent check named %q in %+v", name, checks)
	return agentCheck{}
}

// TestCheckConfiguredAgentsReportsMissingCLI is the regression for doctor
// reporting `claude: ok` while the configured agents were hermes: the report
// must name the agents actually configured and surface the adapter's own
// actionable install hint.
func TestCheckConfiguredAgentsReportsMissingCLI(t *testing.T) {
	cfg := &dingconfig.Config{
		Agents: map[string]dingconfig.AgentConfig{
			"execution": {
				Type:    "hermes",
				Options: map[string]any{"hermes_bin": "/nonexistent/hermes-binary"},
			},
		},
	}

	checks := checkConfiguredAgents(cfg)
	got := findAgentCheck(t, checks, "execution")
	if got.OK {
		t.Fatalf("expected execution agent check to fail, got %+v", got)
	}
	if got.Type != "hermes" {
		t.Errorf("Type = %q, want hermes", got.Type)
	}
	if !strings.Contains(got.Detail, "hermes_bin") {
		t.Errorf("Detail = %q, want the adapter's actionable hermes_bin hint", got.Detail)
	}
}

// TestCheckConfiguredAgentsAcceptsBinaryOutsidePath guards against the obvious
// wrong implementation: probing with LookPath(CLIBinaryName()) would report
// "missing" for a perfectly working hermes pinned via options.hermes_bin.
func TestCheckConfiguredAgentsAcceptsBinaryOutsidePath(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "hermes")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Nothing named "hermes" is reachable through PATH.
	t.Setenv("PATH", filepath.Join(dir, "empty-path"))

	cfg := &dingconfig.Config{
		Agents: map[string]dingconfig.AgentConfig{
			"execution": {Type: "hermes", Options: map[string]any{"hermes_bin": bin}},
		},
	}

	got := findAgentCheck(t, checkConfiguredAgents(cfg), "execution")
	if !got.OK {
		t.Fatalf("explicit hermes_bin outside PATH must still pass, got %+v", got)
	}
}

// TestCheckConfiguredAgentsCoversSubscriptionOverrides pins that a
// subscription-level proxy/execution override is probed too: those bypass the
// named templates entirely, so a template-only sweep would miss the agent the
// subscription actually runs.
func TestCheckConfiguredAgentsCoversSubscriptionOverrides(t *testing.T) {
	cfg := &dingconfig.Config{
		Agents: map[string]dingconfig.AgentConfig{
			"execution": {Type: "loopat"},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:        "sub_a",
			Proxy:     dingconfig.AgentConfig{Type: "hermes", Options: map[string]any{"hermes_bin": "/nonexistent/hermes-binary"}},
			Execution: dingconfig.AgentConfig{Type: "loopat"},
		}},
	}

	checks := checkConfiguredAgents(cfg)
	proxy := findAgentCheck(t, checks, "subscription sub_a proxy")
	if proxy.OK {
		t.Errorf("subscription proxy override with missing binary must fail, got %+v", proxy)
	}
	if exec := findAgentCheck(t, checks, "subscription sub_a execution"); !exec.OK {
		t.Errorf("subscription execution override should pass, got %+v", exec)
	}
}

func TestCheckAntigravityCLIOverride(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	cfg := &dingconfig.Config{Agents: map[string]dingconfig.AgentConfig{
		"subscription_proxy": {Type: "antigravity", Options: map[string]any{"agy_bin": bin}},
		"execution":          {Type: "antigravity"},
	}}
	checks := checkConfiguredAgents(cfg)
	if got := findAgentCheck(t, checks, "subscription_proxy"); !got.OK {
		t.Fatalf("explicit agy_bin failed: %+v", got)
	}
	if got := findAgentCheck(t, checks, "execution"); got.OK || !strings.Contains(got.Detail, "agy_bin") {
		t.Fatalf("missing CLI did not report agy_bin: %+v", got)
	}
}

func TestCheckConfiguredDeepSeekBinary(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dsh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(dir, "empty-path"))
	for _, tc := range []struct {
		name string
		bin  string
		ok   bool
	}{
		{"explicit binary outside PATH", bin, true},
		{"missing binary", filepath.Join(dir, "missing"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &dingconfig.Config{
				Agents: map[string]dingconfig.AgentConfig{
					"execution": {Type: "deepseek", Options: map[string]any{"dsh_bin": tc.bin}},
				},
			}
			got := findAgentCheck(t, checkConfiguredAgents(cfg), "execution")
			if got.OK != tc.ok || got.Type != "deepseek" {
				t.Fatalf("DeepSeek doctor check = %+v", got)
			}
			if !tc.ok && !strings.Contains(got.Detail, "dsh_bin") {
				t.Fatalf("missing binary hint = %q", got.Detail)
			}
		})
	}
}

func TestCheckConfiguredAgentsSkipsCLICheckForCLIlessAgent(t *testing.T) {
	cfg := &dingconfig.Config{
		Agents: map[string]dingconfig.AgentConfig{"execution": {Type: "loopat"}},
	}
	got := findAgentCheck(t, checkConfiguredAgents(cfg), "execution")
	if !got.OK {
		t.Fatalf("loopat has no CLI dependency and must pass, got %+v", got)
	}
	if !strings.Contains(got.Detail, "no CLI dependency") {
		t.Errorf("Detail = %q, want it to state there is no CLI dependency", got.Detail)
	}
}

// TestCheckConfiguredAgentsReportsRunAsUserUnverified is the regression for
// doctor claiming `claude: ok` under run_as_user: the adapter deliberately
// skips its own LookPath there because the target user's PATH is what matters,
// so constructor success proves nothing about the CLI and doctor must not turn
// it into a health verdict.
func TestCheckConfiguredAgentsReportsRunAsUserUnverified(t *testing.T) {
	dir := t.TempDir()
	// A claude binary reachable from THIS user's PATH is exactly the trap: the
	// old probe would have reported ok on the strength of the supervisor's PATH.
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	cfg := &dingconfig.Config{
		Agents: map[string]dingconfig.AgentConfig{
			"execution": {Type: "claudecode", Options: map[string]any{"run_as_user": "partseeker-coder"}},
		},
	}

	got := findAgentCheck(t, checkConfiguredAgents(cfg), "execution")
	if got.OK {
		t.Fatalf("run_as_user probe must not report a health conclusion, got %+v", got)
	}
	if !got.Unverified {
		t.Fatalf("run_as_user probe must be reported as unverified, got %+v", got)
	}
	if !strings.Contains(got.Detail, "partseeker-coder") {
		t.Errorf("Detail = %q, want the target user named", got.Detail)
	}
}

// TestCheckConfiguredAgentsVerifiesWithoutRunAsUser keeps the unverified branch
// from swallowing the normal case: no run_as_user means the supervisor's PATH
// IS the runtime PATH, so a resolvable CLI is a real ok.
func TestCheckConfiguredAgentsVerifiesWithoutRunAsUser(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	cfg := &dingconfig.Config{
		Agents: map[string]dingconfig.AgentConfig{"execution": {Type: "claudecode"}},
	}

	got := findAgentCheck(t, checkConfiguredAgents(cfg), "execution")
	if !got.OK || got.Unverified {
		t.Fatalf("a PATH-resolvable claude without run_as_user must pass, got %+v", got)
	}
}

func TestCheckConfiguredAgentsSkipsUntypedAndReportsUnknown(t *testing.T) {
	cfg := &dingconfig.Config{
		Agents: map[string]dingconfig.AgentConfig{
			"blank":   {Type: ""},
			"unknown": {Type: "not-an-agent"},
		},
	}
	checks := checkConfiguredAgents(cfg)
	for _, c := range checks {
		if c.Name == "blank" {
			t.Errorf("agent template with no type should be skipped, got %+v", c)
		}
	}
	if got := findAgentCheck(t, checks, "unknown"); got.OK {
		t.Errorf("unregistered agent type must be reported as missing, got %+v", got)
	}
}
