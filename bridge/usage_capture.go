package bridge

import (
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

// Observation never waits for the business Store lock or database I/O.
func (e *Engine) captureTokenUsage(itemID, subID, subName, role, agentName string, u *agentruntime.TokenUsageSnapshot, executionID ...string) *agentruntime.TokenCounts {
	if u == nil || e.store.usageWriter == nil {
		return nil
	}
	execID := ""
	if len(executionID) > 0 {
		execID = executionID[0]
	}
	return e.store.usageWriter.enqueue(itemID, subID, subName, role, agentName, execID, u)
}
func (e *Engine) finishCapturedTokenUsage(u *agentruntime.TokenUsageSnapshot) {
	if u != nil && u.Status == "running" && e.store.usageWriter != nil {
		e.store.usageWriter.finish(u)
	}
}

// Capture the configured name before consuming events, never reattribute history
// from today's configuration. Inline type overrides get a subscription-local name.
func usageAgentName(cfg *dingconfig.Config, sub dingconfig.SubscriptionConfig, role string) string {
	name := sub.ProxyAgent
	if role == "execution" {
		name = sub.ExecutionAgent
	}
	if name == "" {
		name = cfg.DefaultAgentName(role)
	}
	override := subscriptionAgentOverride(sub, role)
	if override.Type != "" && override.Type != cfg.Agents[name].Type {
		return "subscription:" + sub.ID + ":" + role
	}
	return name
}

// The lease owns this immutable attribution. No Store or registry I/O is
// allowed on the optional observation path. Missing leases remain unattributed.
func (e *Engine) externalUsageContext(itemID string, opts []ExternalExecuteCompleteOptions) (name, subID, subName string) {
	if len(opts) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	proc := e.executionProcesses[opts[0].ExecID]
	if proc == nil || proc.ItemID != itemID || proc.Complete.Workspace != opts[0].Workspace || proc.Complete.SessionID != opts[0].SessionID {
		return
	}
	return proc.usageAgentName, proc.usageSubID, proc.usageSubName
}
