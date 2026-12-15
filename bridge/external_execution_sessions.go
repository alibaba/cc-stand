package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

const (
	externalSessionDiscoveryTimeout      = 8 * time.Second
	qoderExternalSessionDiscoveryTimeout = 15 * time.Second
	externalSessionDiscoveryConcurrency  = 4
)

type executionDiscoverySpec struct {
	agentType     string
	workDir       string
	configHash    string
	options       map[string]any
	subscriptions []string
}

type executionDiscoveryResult struct {
	spec     executionDiscoverySpec
	sessions []agentruntime.AgentSessionInfo
	err      error
}

// ListExecutionSessionCatalog combines authoritative Managed Execution rows
// with read-only provider sessions discovered in the same configured cwd.
// Provider failures are isolated: callers always retain the managed registry.
func (e *Engine) ListExecutionSessionCatalog(ctx context.Context) []ExecutionSessionInfo {
	managed := e.ListExecutionSessions()
	specs := e.executionDiscoverySpecs()
	for i := range managed {
		managed[i].Subscriptions = mergeEligibleExecutionSubscriptions(managed[i], specs)
	}
	if len(specs) == 0 {
		return managed
	}

	managedProviderIDs := make(map[string]bool, len(managed))
	for _, session := range managed {
		if session.AgentSessionID == "" || session.AgentType == "" || session.AgentWorkDir == "" {
			continue
		}
		managedProviderIDs[executionProviderIdentity(session.AgentType, session.AgentWorkDir, session.AgentSessionID)] = true
	}
	proxyProviderIDs := e.proxyProviderSessionIDs()
	historicalProxyProviderIDs := e.store.ProxyProviderSessionIDs()

	results := e.discoverExternalExecutionSessions(ctx, specs)
	externalByIdentity := map[string]ExecutionSessionInfo{}
	for _, result := range results {
		if result.err != nil {
			slog.Debug("execution session discovery failed", "agent", result.spec.agentType, "work_dir", result.spec.workDir, "error", result.err)
			continue
		}
		for _, provider := range result.sessions {
			providerID := strings.TrimSpace(provider.ID)
			providerCWD := canonicalExecutionCWD(provider.CWD)
			if providerID == "" || providerCWD != result.spec.workDir {
				continue
			}
			if isInternalProxyProviderSession(provider) {
				continue
			}
			if proxyProviderIDs[result.spec.agentType+"\x00"+providerID] || historicalProxyProviderIDs[providerID] {
				continue
			}
			identity := executionProviderIdentity(result.spec.agentType, providerCWD, providerID)
			if managedProviderIDs[identity] {
				continue
			}
			candidate := externalExecutionSessionInfo(result.spec, provider, providerCWD)
			if previous, exists := externalByIdentity[identity]; exists {
				candidate.Subscriptions = appendUniqueStrings(previous.Subscriptions, candidate.Subscriptions...)
				ownerConflict := previous.BlockedReason == "configured discovery paths disagree about provider ownership"
				if previous.ProviderTransport != "" {
					if candidate.ProviderTransport != "" && candidate.ProviderTransport != previous.ProviderTransport {
						ownerConflict = true
					} else {
						candidate.ProviderTransport = previous.ProviderTransport
					}
				}
				if previous.Status == agentruntime.AgentSessionStatusRunning || candidate.Status == agentruntime.AgentSessionStatusRunning {
					candidate.Status = agentruntime.AgentSessionStatusRunning
					candidate.CanContinue = false
					candidate.BlockedReason = "provider reports an active turn; finish or cancel it in the original client before continuing"
				}
				if ownerConflict {
					candidate.CanContinue = false
					candidate.BlockedReason = "configured discovery paths disagree about provider ownership"
				}
				if previous.LastEventAt > candidate.LastEventAt {
					candidate.LastEventAt = previous.LastEventAt
				}
				if previous.Name != "" && candidate.Name == "" {
					candidate.Name = previous.Name
				}
			}
			externalByIdentity[identity] = candidate
		}
	}
	for _, external := range externalByIdentity {
		managed = append(managed, external)
	}
	sort.Slice(managed, func(i, j int) bool {
		if managed[i].LastEventAt != managed[j].LastEventAt {
			return managed[i].LastEventAt > managed[j].LastEventAt
		}
		if managed[i].Kind != managed[j].Kind {
			return managed[i].Kind == "managed"
		}
		return managed[i].Key < managed[j].Key
	})
	return managed
}

func isInternalProxyProviderSession(provider agentruntime.AgentSessionInfo) bool {
	if strings.TrimSpace(provider.Source) == "cc-stand-proxy" {
		return true
	}
	// Some providers use the complete first prompt as their title. Keep this
	// strict protocol parse as a fallback when an adapter cannot recover durable
	// provenance metadata; arbitrary lookalike titles remain visible.
	for _, text := range []string{provider.Title, provider.Summary} {
		if _, err := parseProxyTurnInput(strings.TrimSpace(text)); err == nil {
			return true
		}
	}
	return false
}

// resolveExternalExecutionSession revalidates a provider-native session at
// the moment a user asks to continue it. Discovery rows are hints rather than
// durable authority: the bridge checks the current provider status, exact cwd,
// resumability, and subscription eligibility again before adoption.
func (e *Engine) resolveExternalExecutionSession(ctx context.Context, subscriptionID, providerID string) (*ExecutionSessionInfo, error) {
	subscriptionID = strings.TrimSpace(subscriptionID)
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return nil, fmt.Errorf("external provider session id is required")
	}
	var matched *ExecutionSessionInfo
	for _, session := range e.ListExecutionSessionCatalog(ctx) {
		if session.Kind != "external" || (session.AgentSessionID != providerID && session.Key != providerID) || !executionContainsSubscription(session.Subscriptions, subscriptionID) {
			continue
		}
		if matched != nil {
			return nil, fmt.Errorf("external provider session %q is ambiguous for subscription %q", providerID, subscriptionID)
		}
		copy := session
		matched = &copy
	}
	if matched == nil {
		return nil, fmt.Errorf("external provider session %q is not currently discoverable for subscription %q; refresh `cc-stand execution list`", providerID, subscriptionID)
	}
	if !matched.CanContinue {
		reason := strings.TrimSpace(matched.BlockedReason)
		if reason == "" {
			reason = "provider session cannot be continued"
		}
		return nil, fmt.Errorf("external provider session %q cannot be continued: %s", providerID, reason)
	}
	return matched, nil
}

func (e *Engine) executionDiscoverySpecs() []executionDiscoverySpec {
	cfg := e.Config()
	byKey := map[string]*executionDiscoverySpec{}
	eligibleSubscriptions := make([]string, 0, len(cfg.Subscriptions))
	for _, sub := range cfg.Subscriptions {
		if !sub.IsEnabled() || ensureExecutionEnabled(sub) != nil {
			continue
		}
		eligibleSubscriptions = append(eligibleSubscriptions, sub.ID)
	}
	sort.Strings(eligibleSubscriptions)
	addConfig := func(agentCfg dingconfig.AgentConfig) {
		if strings.TrimSpace(agentCfg.Type) == "" || strings.TrimSpace(agentCfg.WorkDir) == "" {
			return
		}
		if _, registered := e.agents().Lookup(agentCfg.Type); !registered {
			return
		}
		workDir := canonicalExecutionCWD(agentCfg.WorkDir)
		if workDir == "" {
			return
		}
		agentCfg.WorkDir = workDir
		options := agentCfg.ToOptions(cfg.Runtime.DataDir)
		options["work_dir"] = workDir
		delete(options, "system_prompt")
		delete(options, "title")
		applyCodexAppExposureDefault(agentCfg.Type, "execution", options)
		fingerprint, err := hashAgentRuntimeFingerprint(agentRuntimeFingerprint{
			AgentType: agentCfg.Type,
			Role:      "external-session-discovery",
			Options:   options,
		})
		if err != nil {
			return
		}
		key := agentCfg.Type + "\x00" + workDir + "\x00" + fingerprint
		spec := byKey[key]
		if spec == nil {
			spec = &executionDiscoverySpec{
				agentType:  agentCfg.Type,
				workDir:    workDir,
				configHash: fingerprint,
				options:    options,
			}
			byKey[key] = spec
		}
		spec.subscriptions = appendUniqueStrings(spec.subscriptions, eligibleSubscriptions...)
	}
	for _, agentCfg := range cfg.Agents {
		addConfig(agentCfg)
	}
	for _, sub := range cfg.Subscriptions {
		if !sub.IsEnabled() || ensureExecutionEnabled(sub) != nil {
			continue
		}
		agentCfg, err := e.agentConfig(sub, "execution")
		if err == nil {
			addConfig(agentCfg)
		}
	}
	out := make([]executionDiscoverySpec, 0, len(byKey))
	for _, spec := range byKey {
		sort.Strings(spec.subscriptions)
		out = append(out, *spec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].agentType != out[j].agentType {
			return out[i].agentType < out[j].agentType
		}
		if out[i].workDir != out[j].workDir {
			return out[i].workDir < out[j].workDir
		}
		return out[i].configHash < out[j].configHash
	})
	return out
}

func (e *Engine) discoverExternalExecutionSessions(ctx context.Context, specs []executionDiscoverySpec) []executionDiscoveryResult {
	results := make(chan executionDiscoveryResult, len(specs))
	sem := make(chan struct{}, externalSessionDiscoveryConcurrency)
	var wg sync.WaitGroup
	for _, spec := range specs {
		spec := spec
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results <- executionDiscoveryResult{spec: spec, err: ctx.Err()}
				return
			}
			defer func() { <-sem }()
			discoveryCtx, cancel := context.WithTimeout(ctx, externalExecutionDiscoveryTimeout(spec.agentType))
			defer cancel()
			agent, err := e.agents().Create(spec.agentType, spec.options)
			if err != nil {
				results <- executionDiscoveryResult{spec: spec, err: err}
				return
			}
			defer agent.Stop()
			if _, ok := agent.(agentruntime.ExternalSessionDiscoverer); !ok {
				results <- executionDiscoveryResult{spec: spec}
				return
			}
			sessions, err := agent.ListSessions(discoveryCtx)
			results <- executionDiscoveryResult{spec: spec, sessions: sessions, err: err}
		}()
	}
	wg.Wait()
	close(results)
	out := make([]executionDiscoveryResult, 0, len(specs))
	for result := range results {
		out = append(out, result)
	}
	return out
}

func externalExecutionDiscoveryTimeout(agentType string) time.Duration {
	normalized := strings.ToLower(strings.TrimSpace(agentType))
	if normalized == "qoder" || normalized == "qoderclicn" {
		return qoderExternalSessionDiscoveryTimeout
	}
	return externalSessionDiscoveryTimeout
}

func externalExecutionSessionInfo(spec executionDiscoverySpec, provider agentruntime.AgentSessionInfo, cwd string) ExecutionSessionInfo {
	status := normalizeExternalExecutionStatus(provider.Status)
	canContinue := provider.Resumable && status != agentruntime.AgentSessionStatusRunning
	blockedReason := ""
	if status == agentruntime.AgentSessionStatusRunning {
		blockedReason = "provider reports an active turn; finish or cancel it in the original client before continuing"
	} else if !provider.Resumable {
		blockedReason = "provider session is not resumable"
	}
	name := strings.TrimSpace(provider.Title)
	if name == "" {
		name = strings.TrimSpace(provider.Summary)
	}
	if name == "" {
		name = provider.ID
	}
	lastEventAt := ""
	if !provider.ModifiedAt.IsZero() {
		lastEventAt = provider.ModifiedAt.Format(time.RFC3339)
	}
	providerID := strings.TrimSpace(provider.ID)
	return ExecutionSessionInfo{
		Key:               externalExecutionCatalogKey(spec.agentType, cwd, providerID),
		ID:                providerID,
		Kind:              "external",
		WorkDir:           cwd,
		AgentWorkDir:      cwd,
		AgentSessionID:    providerID,
		Name:              name,
		AgentType:         spec.agentType,
		Status:            status,
		StatusSource:      "provider",
		CanContinue:       canContinue,
		BlockedReason:     blockedReason,
		ProviderSource:    strings.TrimSpace(provider.Source),
		ProviderTransport: strings.TrimSpace(provider.Transport),
		CurrentTask:       strings.TrimSpace(provider.Summary),
		Summary:           strings.TrimSpace(provider.Summary),
		Subscriptions:     append([]string(nil), spec.subscriptions...),
		LastEventAt:       lastEventAt,
	}
}

func normalizeExternalExecutionStatus(status string) string {
	switch strings.TrimSpace(status) {
	case agentruntime.AgentSessionStatusIdle, agentruntime.AgentSessionStatusRunning, agentruntime.AgentSessionStatusFailed:
		return strings.TrimSpace(status)
	default:
		return agentruntime.AgentSessionStatusUnknown
	}
}

func canonicalExecutionCWD(raw string) string {
	raw = strings.TrimSpace(dingconfig.ExpandPath(raw))
	if raw == "" {
		return ""
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs)
}

func executionProviderIdentity(agentType, cwd, providerID string) string {
	return strings.TrimSpace(agentType) + "\x00" + canonicalExecutionCWD(cwd) + "\x00" + strings.TrimSpace(providerID)
}

func externalExecutionCatalogKey(agentType, cwd, providerID string) string {
	return fmt.Sprintf("external:%s:%s:%s", strings.TrimSpace(agentType), canonicalExecutionCWD(cwd), strings.TrimSpace(providerID))
}

func (e *Engine) proxyProviderSessionIDs() map[string]bool {
	snapshot := e.store.Snapshot()
	out := map[string]bool{}
	for key, providerID := range snapshot.Sessions {
		if !strings.HasPrefix(key, "subscription:") || !strings.HasSuffix(key, ":proxy") || strings.TrimSpace(providerID) == "" {
			continue
		}
		agentType := strings.TrimSpace(snapshot.SessionAgents[key])
		if agentType == "" {
			agentType = legacySessionAgentType(providerID)
		}
		out[agentType+"\x00"+strings.TrimSpace(providerID)] = true
	}
	return out
}

func mergeEligibleExecutionSubscriptions(session ExecutionSessionInfo, specs []executionDiscoverySpec) []string {
	out := append([]string(nil), session.Subscriptions...)
	wantCWD := canonicalExecutionCWD(session.AgentWorkDir)
	for _, spec := range specs {
		if spec.agentType == session.AgentType && spec.workDir == wantCWD {
			out = appendUniqueStrings(out, spec.subscriptions...)
		}
	}
	sort.Strings(out)
	return out
}
