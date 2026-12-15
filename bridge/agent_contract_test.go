package bridge

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestClaudePromptDeliveryContractFingerprintsProxyAndExecution(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(filepath.Join(dataDir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: "claudecode"},
			"execution":          {Type: "claudecode"},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID:             "sub_claude_contract",
			Name:           "Claude contract",
			Platform:       "dingtalkdws",
			Source:         dingconfig.SourceConfig{Type: "user", Target: "u1"},
			ProxyAgent:     "subscription_proxy",
			ExecutionAgent: "execution",
		}},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)

	for _, role := range []string{"proxy", "execution"} {
		t.Run(role, func(t *testing.T) {
			spec, err := engine.agentRuntimeSpec(cfg.Subscriptions[0], role)
			if err != nil {
				t.Fatal(err)
			}
			if spec.promptDeliveryContract != claudePromptDeliveryContract {
				t.Fatalf("prompt delivery contract = %q, want %q", spec.promptDeliveryContract, claudePromptDeliveryContract)
			}
			if spec.fingerprint.PromptDeliveryContract != claudePromptDeliveryContract {
				t.Fatalf("fingerprinted contract = %q, want %q", spec.fingerprint.PromptDeliveryContract, claudePromptDeliveryContract)
			}

			legacy := spec.fingerprint
			legacy.PromptDeliveryContract = ""
			legacyHash, err := hashAgentRuntimeFingerprint(legacy)
			if err != nil {
				t.Fatal(err)
			}
			if legacyHash == spec.configHash {
				t.Fatalf("legacy runtime hash %q unexpectedly matches current contract hash", legacyHash)
			}
		})
	}
}

func TestPiRuntimeSpecPassesProxyAndExecutionRoles(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(filepath.Join(dataDir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {Type: "pi"},
			"execution":          {Type: "pi"},
		},
		Subscriptions: []dingconfig.SubscriptionConfig{{
			ID: "sub_pi_role", Name: "Pi role", Platform: "dingtalkdws",
			Source:     dingconfig.SourceConfig{Type: "user", Target: "u1"},
			ProxyAgent: "subscription_proxy", ExecutionAgent: "execution",
		}},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	for _, role := range []string{"proxy", "execution"} {
		spec, err := engine.agentRuntimeSpec(cfg.Subscriptions[0], role)
		if err != nil {
			t.Fatal(err)
		}
		if got := spec.options["role"]; got != role {
			t.Fatalf("%s option role = %v, want %q", role, got, role)
		}
	}
}

func TestPromptDeliveryContractIsClaudeSpecific(t *testing.T) {
	if got := agentPromptDeliveryContract("codex"); got != "" {
		t.Fatalf("codex prompt delivery contract = %q, want empty", got)
	}
	if got := agentPromptDeliveryContract("claudecode"); got != claudePromptDeliveryContract {
		t.Fatalf("Claude prompt delivery contract = %q, want %q", got, claudePromptDeliveryContract)
	}
	if got := executionSessionPromptDeliveryContract("codex"); got != "" {
		t.Fatalf("Codex execution session prompt contract = %q, want empty", got)
	}
	if got := executionSessionPromptDeliveryContract("claudecode"); got != claudeExecutionSessionPromptDeliveryContract {
		t.Fatalf("Claude execution session prompt contract = %q, want %q", got, claudeExecutionSessionPromptDeliveryContract)
	}
}

func TestClaudeProviderSessionEnvelopeRetainsPreviousContractVisibility(t *testing.T) {
	const providerSessionID = "claude-v1-provider-session"
	stored := encodeExecutionProviderSessionID("claudecode", claudePromptDeliveryContract, providerSessionID)
	if !strings.HasPrefix(stored, claudeExecutionProviderSessionIDPrefixV1) {
		t.Fatalf("encoded previous provider session id = %q, want v1 envelope", stored)
	}
	got, err := decodeExecutionProviderSessionID("claudecode", claudePromptDeliveryContract, stored)
	if err != nil {
		t.Fatalf("decode previous Claude provider session envelope: %v", err)
	}
	if got != providerSessionID {
		t.Fatalf("decoded previous provider session id = %q, want %q", got, providerSessionID)
	}
	if _, err := decodeExecutionProviderSessionID("claudecode", claudeExecutionSessionPromptDeliveryContract, stored); err == nil {
		t.Fatal("previous Claude provider session envelope was accepted under the current prompt contract")
	}
}
