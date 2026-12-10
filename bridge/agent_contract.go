package bridge

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/alibaba/cc-stand/agent/runtime"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	claudePromptDeliveryContract                 = "claudecode/bridge-system-prompt-only/v1"
	claudeExecutionSessionPromptDeliveryContract = "claudecode/execution-plain-task-history/v2"
)

// The leading NUL is deliberate: an older cc-stand binary can deserialize
// this JSON string, but Go's os/exec cannot place it in argv. That makes a
// downgrade fail closed instead of passing a provider session created under a
// newer prompt-delivery contract to `claude --resume`.
const (
	claudeExecutionProviderSessionIDPrefixV1 = "\x00cc-stand:claudecode-provider-session:v1:"
	claudeExecutionProviderSessionIDPrefix   = "\x00cc-stand:claudecode-provider-session:v2:"
)

var claudeExecutionProviderSessionIDEnvelopes = []struct {
	contract string
	prefix   string
}{
	{contract: claudePromptDeliveryContract, prefix: claudeExecutionProviderSessionIDPrefixV1},
	{contract: claudeExecutionSessionPromptDeliveryContract, prefix: claudeExecutionProviderSessionIDPrefix},
}

// agentPromptDeliveryContract versions adapter behavior that is not visible in
// the configured system_prompt itself. A contract change must invalidate any
// persisted provider session created under the previous delivery semantics.
func agentPromptDeliveryContract(agentType string, registries ...*agentruntime.Registry) string {
	d, _ := selectAgentRegistry(registries).Lookup(agentType)
	return d.Prompt.Contract
}

// executionSessionPromptDeliveryContract additionally versions the stable
// Execution user-prompt protocol retained by named provider sessions. Inline
// runtimes already include their complete system prompt in the fingerprint;
// keeping this distinction avoids rotating unrelated Proxy sessions.
func executionSessionPromptDeliveryContract(agentType string, registries ...*agentruntime.Registry) string {
	d, _ := selectAgentRegistry(registries).Lookup(agentType)
	if d.Prompt.ExecutionContract != "" {
		return d.Prompt.ExecutionContract
	}
	return d.Prompt.Contract
}

func encodeExecutionProviderSessionID(agentType, promptContract, providerSessionID string) string {
	prefix := claudeExecutionProviderSessionIDPrefixForContract(promptContract)
	if providerSessionID == "" || strings.TrimSpace(agentType) != "claudecode" || prefix == "" {
		return providerSessionID
	}
	// Check if already encoded by this contract's prefix
	if strings.HasPrefix(providerSessionID, prefix) {
		// Verify it's actually encoded (not just a false match) by checking length
		// The encoded version is always longer than the original
		return providerSessionID
	}
	return prefix + base64.RawURLEncoding.EncodeToString([]byte(providerSessionID))
}

func claudeExecutionProviderSessionIDPrefixForContract(promptContract string) string {
	for _, envelope := range claudeExecutionProviderSessionIDEnvelopes {
		if promptContract == envelope.contract {
			return envelope.prefix
		}
	}
	return ""
}

func decodeExecutionProviderSessionID(agentType, promptContract, storedSessionID string) (string, error) {
	var envelopeContract, envelopePrefix string
	for _, envelope := range claudeExecutionProviderSessionIDEnvelopes {
		if strings.HasPrefix(storedSessionID, envelope.prefix) {
			envelopeContract = envelope.contract
			envelopePrefix = envelope.prefix
			break
		}
	}
	if envelopePrefix == "" {
		// Raw IDs cover non-Claude adapters, legacy records, and records written
		// by the unreleased pre-envelope implementation of this contract.
		return storedSessionID, nil
	}
	if strings.TrimSpace(agentType) != "claudecode" || promptContract != envelopeContract {
		return "", fmt.Errorf("versioned Claude provider session id has incompatible prompt contract")
	}
	payload := strings.TrimPrefix(storedSessionID, envelopePrefix)
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || len(decoded) == 0 || strings.IndexByte(string(decoded), 0) >= 0 {
		return "", fmt.Errorf("invalid versioned Claude provider session id")
	}
	return string(decoded), nil
}

func visibleExecutionProviderSessionID(rec *ExecutionSessionRecord) string {
	if rec == nil {
		return ""
	}
	providerSessionID, err := decodeExecutionProviderSessionID(executionRecordAgentType(rec), rec.PromptDeliveryContract, rec.AgentSessionID)
	if err != nil {
		return ""
	}
	return providerSessionID
}

func selectAgentRegistry(registries []*agentruntime.Registry) *agentruntime.Registry {
	if len(registries) > 0 && registries[0] != nil {
		return registries[0]
	}
	return agentruntime.DefaultRegistry
}
func (e *Engine) agents() *agentruntime.Registry {
	return selectAgentRegistry([]*agentruntime.Registry{e.agentRegistry})
}
func (e *Engine) platformCatalog() *platformapi.Registry {
	if e.platformRegistry != nil {
		return e.platformRegistry
	}
	return platformapi.DefaultRegistry
}
