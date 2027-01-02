package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type catalogDiscoveryAgent struct {
	sessions []agentruntime.AgentSessionInfo
	err      error
	entered  chan<- struct{}
	release  <-chan struct{}
}

func (*catalogDiscoveryAgent) Name() string { return "catalog-discovery-test" }
func (*catalogDiscoveryAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	return nil, errors.New("not implemented")
}
func (a *catalogDiscoveryAgent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	if a.entered != nil {
		select {
		case a.entered <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if a.release != nil {
		select {
		case <-a.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return append([]agentruntime.AgentSessionInfo(nil), a.sessions...), a.err
}
func (*catalogDiscoveryAgent) Stop() error                      { return nil }
func (*catalogDiscoveryAgent) ExternalSessionDiscoveryEnabled() {}

func TestExecutionCatalogDiscoversConfiguredAgentOutsideSubscriptionDefault(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	cwd := t.TempDir()
	typeName := "catalog-global-config-test"
	registerTestAgent(t, typeName, func(map[string]any) (agentruntime.Agent, error) {
		return &catalogDiscoveryAgent{sessions: []agentruntime.AgentSessionInfo{{
			ID: "other-client-session", CWD: cwd, Status: agentruntime.AgentSessionStatusUnknown, Resumable: true,
		}}}, nil
	})
	engine.pollMu.Lock()
	engine.cfg.Agents["alternate"] = dingconfig.AgentConfig{Type: typeName, WorkDir: cwd}
	engine.pollMu.Unlock()
	catalog := engine.ListExecutionSessionCatalog(context.Background())
	for _, session := range catalog {
		if session.AgentSessionID == "other-client-session" {
			if session.AgentType != typeName || session.Kind != "external" || !executionContainsSubscription(session.Subscriptions, sub.ID) {
				t.Fatalf("global configured session = %#v", session)
			}
			return
		}
	}
	t.Fatalf("configured alternate agent session absent: %#v", catalog)
}

func TestExecutionSelectionIgnoresImplicitSemanticMatcher(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	cfg := engine.Config()
	cfg.Agents["named"] = dingconfig.AgentConfig{Type: "unique-worker", Model: "execution"}
	cfg.Agents[dingconfig.SemanticMatcherProfile] = dingconfig.AgentConfig{Type: "unique-worker", Model: "routing"}
	got, err := engine.selectExecutionAgentConfigFrom(cfg, sub, "unique-worker", "", "", "")
	if err != nil || got.Model != "execution" {
		t.Fatalf("execution by type: got %q, %v", got.Model, err)
	}
	if name := configuredExecutionAgentName(cfg.Agents, "unique-worker", ""); name != "named" {
		t.Fatalf("execution name %q", name)
	}
	got, err = engine.selectExecutionAgentConfigFrom(cfg, sub, dingconfig.SemanticMatcherProfile, "", "", "")
	if err != nil || got.Model != "routing" {
		t.Fatalf("explicit selection: got %q, %v", got.Model, err)
	}
}

func TestLegacySessionWithAmbiguousSameTypeDoesNotInheritDefaultModel(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.pollMu.Lock()
	defaultCfg := engine.cfg.Agents["execution"]
	defaultCfg.Model = "default-model"
	engine.cfg.Agents["execution"] = defaultCfg
	engine.cfg.Agents["alternate"] = dingconfig.AgentConfig{Type: defaultCfg.Type, Model: "alternate-model"}
	engine.pollMu.Unlock()
	chosen, err := engine.selectExecutionAgentConfig(sub, "", defaultCfg.Type, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if chosen.Type != defaultCfg.Type || chosen.Model != "" || chosen.Options != nil {
		t.Fatalf("ambiguous legacy config copied another profile: %#v", chosen)
	}
}

func TestExecutionCatalogBlocksConflictingOwnerTransports(t *testing.T) {
	engine, _, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	cwd := t.TempDir()
	typeName := "catalog-conflicting-owner-test"
	registerTestAgent(t, typeName, func(options map[string]any) (agentruntime.Agent, error) {
		transport, _ := options["model"].(string)
		return &catalogDiscoveryAgent{sessions: []agentruntime.AgentSessionInfo{{
			ID: "same-provider-id", CWD: cwd, Status: agentruntime.AgentSessionStatusIdle,
			Resumable: true, Transport: transport,
		}}}, nil
	})
	engine.pollMu.Lock()
	engine.cfg.Agents["one"] = dingconfig.AgentConfig{Type: typeName, WorkDir: cwd, Model: "owner-one"}
	engine.cfg.Agents["two"] = dingconfig.AgentConfig{Type: typeName, WorkDir: cwd, Model: "owner-two"}
	engine.pollMu.Unlock()
	var found []ExecutionSessionInfo
	for _, session := range engine.ListExecutionSessionCatalog(context.Background()) {
		if session.AgentSessionID == "same-provider-id" {
			found = append(found, session)
		}
	}
	if len(found) != 1 || found[0].CanContinue || !strings.Contains(found[0].BlockedReason, "ownership") {
		t.Fatalf("conflicting owner catalog rows = %#v", found)
	}
}

func TestNewNamedAgentAndForkRetainSourceConfigAndCWD(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	cwd := t.TempDir()
	engine.pollMu.Lock()
	engine.cfg.Agents["alternate"] = dingconfig.AgentConfig{Type: "catalog-named-source", WorkDir: cwd, Model: "source-model"}
	engine.pollMu.Unlock()
	source, err := engine.BeginExternalExecute(itemID, "建立上下文", ExecutionStartOptions{
		Mode: ExecutionStartNew, Agent: "alternate", Name: "来源",
	})
	if err != nil {
		t.Fatal(err)
	}
	if source.Agent.Type != "catalog-named-source" || source.Agent.Model != "source-model" || canonicalExecutionCWD(source.AgentWorkDir) != canonicalExecutionCWD(cwd) {
		t.Fatalf("named start = %#v", source)
	}
	if err := engine.recordExecutionAgentSessionID(source.Workspace, source.SessionID, source.ExecID, source.PromptDeliveryContract, "source-provider-id"); err != nil {
		t.Fatal(err)
	}
	engine.pollMu.Lock()
	defaultCfg := engine.cfg.Agents["execution"]
	defaultCfg.Model = "wrong-default-model"
	engine.cfg.Agents["execution"] = defaultCfg
	engine.pollMu.Unlock()
	forked, err := engine.BeginExternalExecute(itemID, "另一条路径", ExecutionStartOptions{
		Mode: ExecutionStartFork, ForkSessionID: source.SessionID, Name: "分叉",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !forked.ForkSession || forked.ResumeID != "source-provider-id" || forked.Agent.Type != source.Agent.Type || forked.Agent.Model != source.Agent.Model || forked.AgentWorkDir != source.AgentWorkDir {
		t.Fatalf("fork source identity or cwd changed: %#v", forked)
	}
	rec, err := engine.ExecutionSessionStatus(forked.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.AgentConfigName != "alternate" || rec.ForkedFrom != source.SessionID {
		t.Fatalf("fork source config binding = %#v", rec)
	}
}

func TestForkExternalCatalogKeyRevalidatesAndKeepsProviderSource(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	cwd := t.TempDir()
	typeName := "catalog-external-fork-test"
	registerTestAgent(t, typeName, func(map[string]any) (agentruntime.Agent, error) {
		return &catalogDiscoveryAgent{sessions: []agentruntime.AgentSessionInfo{{
			ID: "external-source", CWD: cwd, Status: agentruntime.AgentSessionStatusIdle, Resumable: true,
		}}}, nil
	})
	engine.pollMu.Lock()
	engine.cfg.Agents["alternate"] = dingconfig.AgentConfig{Type: typeName, WorkDir: cwd}
	engine.pollMu.Unlock()
	key := externalExecutionCatalogKey(typeName, cwd, "external-source")
	start, err := engine.BeginExternalExecuteContext(context.Background(), itemID, "验证另一个方向", ExecutionStartOptions{
		Mode: ExecutionStartFork, ForkSessionID: key, Name: "外部分叉",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !start.ForkSession || start.ResumeID != "external-source" || start.Agent.Type != typeName || canonicalExecutionCWD(start.AgentWorkDir) != canonicalExecutionCWD(cwd) {
		t.Fatalf("external fork start = %#v", start)
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ForkedFrom != key || rec.AgentSessionID != "" {
		t.Fatalf("external fork registry = %#v", rec)
	}
}

func TestExecutionSessionCatalogExcludesProxyAndManagedProviderSessions(t *testing.T) {
	dataDir := t.TempDir()
	providerCWD := filepath.Join(t.TempDir(), "repo")
	otherCWD := filepath.Join(t.TempDir(), "other")
	agentType := "catalog-discovery-exclusion-test"
	now := time.Now().UTC().Truncate(time.Second)
	providerSessions := []agentruntime.AgentSessionInfo{
		{ID: "proxy-provider", Title: "Proxy", CWD: providerCWD, Status: agentruntime.AgentSessionStatusIdle, Resumable: true},
		{ID: "historical-proxy-provider", Title: "Empty conversation", CWD: providerCWD, Status: agentruntime.AgentSessionStatusUnknown, Resumable: true, Source: "cc-stand-proxy"},
		{ID: "prompt-title-proxy-provider", Title: mustRenderProxyTurnInput(proxyTurnInput{BridgeState: proxyTurnBridgeState{CommandMode: "turn_context"}}), CWD: providerCWD, Status: agentruntime.AgentSessionStatusUnknown, Resumable: true, Source: "acp"},
		{ID: "archived-event-proxy-provider", Title: "Empty conversation", CWD: providerCWD, Status: agentruntime.AgentSessionStatusUnknown, Resumable: true, Source: "acp"},
		{ID: "managed-provider", Title: "Already managed", CWD: providerCWD, Status: agentruntime.AgentSessionStatusIdle, Resumable: true},
		{ID: "external-idle", Title: "CLI task", Summary: "waiting for a follow-up", ModifiedAt: now.Add(2 * time.Minute), CWD: providerCWD, Status: agentruntime.AgentSessionStatusIdle, Resumable: true, Source: "cli"},
		{ID: "external-active", Title: "App task", Summary: "editing files", ModifiedAt: now.Add(time.Minute), CWD: providerCWD, Status: agentruntime.AgentSessionStatusRunning, Resumable: true, Source: "appServer"},
		{ID: "external-unknown", Title: "ACP task", Summary: "provider cannot prove live status", ModifiedAt: now, CWD: providerCWD, Status: agentruntime.AgentSessionStatusUnknown, Resumable: true, Source: "acp"},
		{ID: "archived-event-execution-provider", Title: "Execution history is not Proxy", CWD: providerCWD, Status: agentruntime.AgentSessionStatusUnknown, Resumable: true, Source: "acp"},
		{ID: "missing-cwd", Title: "Unsafe match", Status: agentruntime.AgentSessionStatusIdle, Resumable: true},
		{ID: "other-cwd", Title: "Other repository", CWD: otherCWD, Status: agentruntime.AgentSessionStatusIdle, Resumable: true},
	}
	var createCalls atomic.Int32
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) {
		createCalls.Add(1)
		return &catalogDiscoveryAgent{sessions: providerSessions}, nil
	})

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dataDir
	executionAgent := cfg.Agents["execution"]
	executionAgent.Type = agentType
	executionAgent.WorkDir = providerCWD
	cfg.Agents["execution"] = executionAgent
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "sub-a", Name: "A", ExecutionAgent: "execution"},
		{ID: "sub-b", Name: "B", ExecutionAgent: "execution"},
	}
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	archivedAt := now.Add(-30 * 24 * time.Hour)
	if err := store.UpsertItem(&InboxItem{
		ID: "archived-provider-events", SubscriptionID: "sub-a", Status: StatusSent,
		CreatedAt: archivedAt, UpdatedAt: archivedAt, Revision: 1,
		Events: []EventRecord{
			{At: archivedAt, Role: "proxy", Type: agentruntime.EventResult, SessionID: "archived-event-proxy-provider"},
			{At: archivedAt, Role: "execution", Type: agentruntime.EventResult, SessionID: "archived-event-execution-provider"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if ids := store.ProxyProviderSessionIDs(); !ids["archived-event-proxy-provider"] || ids["archived-event-execution-provider"] {
		t.Fatalf("incremental Proxy provider-id projection = %v", ids)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(dataDir, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if item := store.Snapshot().Inbox["archived-provider-events"]; item != nil {
		t.Fatal("historical Proxy fixture must be summary-only after narrowed startup load")
	}
	if ids := store.ProxyProviderSessionIDs(); !ids["archived-event-proxy-provider"] || ids["archived-event-execution-provider"] {
		t.Fatalf("reloaded Proxy provider-id projection = %v", ids)
	}
	if err := store.SetSessionWithHashAndAgent("subscription:sub-a:proxy", "proxy-provider", "", agentType); err != nil {
		t.Fatal(err)
	}

	workspace := executionWorkspaceForSubscription(dataDir, cfg.Subscriptions[0])
	managed := &ExecutionSessionRecord{
		ID:                     "managed-local",
		Name:                   "Managed task",
		Workspace:              workspace,
		WorkDir:                ExecutionSessionWorkDir(workspace, "managed-local"),
		AgentWorkDir:           providerCWD,
		AgentType:              agentType,
		AgentSessionID:         "managed-provider",
		Status:                 "idle",
		OriginSubscriptionID:   "sub-a",
		LastUsedSubscriptionID: "sub-a",
		CreatedAt:              now,
		UpdatedAt:              now,
	}
	if err := saveExecutionRegistry(&ExecutionRegistry{
		Version: 1, Workspace: workspace, Sessions: map[string]*ExecutionSessionRecord{managed.ID: managed},
	}); err != nil {
		t.Fatal(err)
	}

	engine := NewEngine(cfg, store)
	catalog := engine.ListExecutionSessionCatalog(context.Background())
	if got := createCalls.Load(); got != 1 {
		t.Fatalf("provider discovery created %d agents, want one for identical subscription configs", got)
	}
	if len(catalog) != 5 {
		t.Fatalf("catalog has %d rows, want managed + four external: %#v", len(catalog), catalog)
	}

	byProvider := make(map[string]ExecutionSessionInfo, len(catalog))
	for _, session := range catalog {
		byProvider[session.AgentSessionID] = session
		if session.AgentSessionID == "proxy-provider" || session.AgentSessionID == "historical-proxy-provider" || session.AgentSessionID == "prompt-title-proxy-provider" || session.AgentSessionID == "archived-event-proxy-provider" {
			t.Fatal("Proxy provider session leaked into the Execution catalog")
		}
		if session.AgentSessionID == "missing-cwd" || session.AgentSessionID == "other-cwd" {
			t.Fatalf("session outside the exact provider cwd leaked into catalog: %#v", session)
		}
	}
	if got := byProvider["managed-provider"]; got.Kind != "managed" {
		t.Fatalf("managed provider identity was duplicated or lost: %#v", got)
	} else if strings.Join(got.Subscriptions, ",") != "sub-a,sub-b" {
		t.Fatalf("managed eligible subscriptions = %v, want both", got.Subscriptions)
	}
	if got := byProvider["external-idle"]; got.Kind != "external" || !got.CanContinue || got.Status != "idle" {
		t.Fatalf("idle external row = %#v", got)
	} else if strings.Join(got.Subscriptions, ",") != "sub-a,sub-b" {
		t.Fatalf("external eligible subscriptions = %v, want both", got.Subscriptions)
	}
	if got := byProvider["external-active"]; got.CanContinue || got.Status != "running" || got.BlockedReason == "" {
		t.Fatalf("active external row must be visibly blocked: %#v", got)
	}
	if got := byProvider["external-unknown"]; !got.CanContinue || got.Status != "unknown" || got.StatusSource != "provider" {
		t.Fatalf("unknown resumable external row = %#v", got)
	}
	if got := byProvider["archived-event-execution-provider"]; got.Kind != "external" || !got.CanContinue {
		t.Fatalf("Execution-role provider history was incorrectly filtered: %#v", got)
	}
}

func TestExecutionSessionCatalogKeepsManagedRowsWhenDiscoveryFails(t *testing.T) {
	dataDir := t.TempDir()
	agentType := "catalog-discovery-failure-test"
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &catalogDiscoveryAgent{err: errors.New("provider unavailable")}, nil
	})
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dataDir
	executionAgent := cfg.Agents["execution"]
	executionAgent.Type = agentType
	executionAgent.WorkDir = t.TempDir()
	cfg.Agents["execution"] = executionAgent
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{ID: "sub-a", Name: "A", ExecutionAgent: "execution"}}
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	workspace := executionWorkspaceForSubscription(dataDir, cfg.Subscriptions[0])
	rec := &ExecutionSessionRecord{
		ID: "managed-local", Name: "Managed task", Workspace: workspace,
		WorkDir: ExecutionSessionWorkDir(workspace, "managed-local"), AgentWorkDir: executionAgent.WorkDir,
		AgentType: agentType, Status: "idle", CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := saveExecutionRegistry(&ExecutionRegistry{Version: 1, Workspace: workspace, Sessions: map[string]*ExecutionSessionRecord{rec.ID: rec}}); err != nil {
		t.Fatal(err)
	}

	catalog := NewEngine(cfg, store).ListExecutionSessionCatalog(context.Background())
	if len(catalog) != 1 || catalog[0].Kind != "managed" || catalog[0].SessionID != rec.ID {
		t.Fatalf("managed fallback catalog = %#v", catalog)
	}
}

func TestCanonicalExecutionCWDResolvesExistingSymlink(t *testing.T) {
	realCWD := t.TempDir()
	linkedCWD := filepath.Join(t.TempDir(), "repo-link")
	if err := os.Symlink(realCWD, linkedCWD); err != nil {
		t.Skipf("cannot create cwd symlink: %v", err)
	}
	if got, want := canonicalExecutionCWD(linkedCWD), canonicalExecutionCWD(realCWD); got != want {
		t.Fatalf("canonical symlink cwd = %q, want %q", got, want)
	}
}

func TestExternalExecutionDiscoveryTimeoutAllowsQoderColdStart(t *testing.T) {
	if got := externalExecutionDiscoveryTimeout("qoder"); got != 15*time.Second {
		t.Fatalf("Qoder discovery timeout = %s", got)
	}
	if got := externalExecutionDiscoveryTimeout("codex"); got != externalSessionDiscoveryTimeout {
		t.Fatalf("Codex discovery timeout = %s", got)
	}
}

func TestExternalExecutionSessionCommandRoutesThroughProxyWithoutAdoptingEarly(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.skipProactiveProcessingForTest = true
	providerCWD := t.TempDir()
	providerID := "provider/session-from-codex-app"
	agentType := "catalog-external-command-test"
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &catalogDiscoveryAgent{sessions: []agentruntime.AgentSessionInfo{{
			ID: providerID, Title: "App task", Summary: "继续统一 session 列表",
			ModifiedAt: time.Now(), CWD: providerCWD, Status: agentruntime.AgentSessionStatusIdle,
			Resumable: true, Source: "appServer",
		}}}, nil
	})
	engine.pollMu.Lock()
	executionAgent := engine.cfg.Agents["execution"]
	executionAgent.Type = agentType
	executionAgent.WorkDir = providerCWD
	engine.cfg.Agents["execution"] = executionAgent
	engine.pollMu.Unlock()

	catalog := engine.ListExecutionSessionCatalog(context.Background())
	if len(catalog) != 1 || catalog[0].Kind != "external" {
		t.Fatalf("external catalog = %#v", catalog)
	}
	server := mustNewServer(t, "", engine.cfg, engine)
	body := fmt.Sprintf(`{"content":%q,"subscription_id":%q}`, "继续补完 UI", sub.ID)
	request := httptest.NewRequest(http.MethodPost,
		"/api/execution-sessions/"+url.PathEscape(catalog[0].Key)+"/command",
		strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("external command status = %d, body = %s", response.Code, response.Body.String())
	}
	var result struct {
		ItemID string `json:"item_id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	item := engine.Store().Item(result.ItemID)
	if item == nil || !item.ConsoleOrigin || len(item.Instructions) != 1 {
		t.Fatalf("external continuation Proxy item = %#v", item)
	}
	instruction := item.Instructions[0].Content
	if !strings.Contains(instruction, "--external "+quoteExecutionCommandArg(externalExecutionCatalogKey(agentType, providerCWD, providerID))) || !strings.Contains(instruction, "继续补完 UI") {
		t.Fatalf("external continuation instruction = %q", instruction)
	}
	if managed := engine.ListExecutionSessions(); len(managed) != 0 {
		t.Fatalf("API command adopted external session before Proxy execution: %#v", managed)
	}
}

func TestBeginExternalExecuteAtomicallyAdoptsProviderSession(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	providerCWD := t.TempDir()
	providerID := "provider-session-to-adopt"
	providerTransport := "owner-aware-test-transport"
	agentType := "catalog-adoption-test"
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &catalogDiscoveryAgent{sessions: []agentruntime.AgentSessionInfo{{
			ID: providerID, Title: "Existing CLI task", Summary: "half-finished refactor",
			ModifiedAt: time.Now(), CWD: providerCWD, Status: agentruntime.AgentSessionStatusIdle,
			Resumable: true, Source: "cli", Transport: providerTransport,
		}}}, nil
	})
	engine.pollMu.Lock()
	executionAgent := engine.cfg.Agents["execution"]
	executionAgent.Type = agentType
	executionAgent.WorkDir = providerCWD
	engine.cfg.Agents["execution"] = executionAgent
	engine.pollMu.Unlock()

	start, err := engine.BeginExternalExecuteContext(context.Background(), itemID, "继续完成重构", ExecutionStartOptions{
		Mode: ExecutionStartExternal, ExternalSessionID: providerID,
	})
	if err != nil {
		t.Fatalf("BeginExternalExecuteContext external: %v", err)
	}
	if start.ResumeID != providerID || start.SessionID == "" || start.SessionID == providerID || start.ProviderTransport != providerTransport {
		t.Fatalf("adopted start identity = %#v", start)
	}
	if start.Agent.Type != agentType || canonicalExecutionCWD(start.AgentWorkDir) != canonicalExecutionCWD(providerCWD) {
		t.Fatalf("adopted agent binding = %#v", start)
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "running" || rec.AgentSessionID != providerID || rec.AgentType != agentType || rec.ProviderSource != "cli" || rec.ProviderTransport != providerTransport {
		t.Fatalf("adopted managed record = %#v", rec)
	}

	catalog := engine.ListExecutionSessionCatalog(context.Background())
	providerRows := 0
	for _, session := range catalog {
		if session.AgentSessionID == providerID {
			providerRows++
			if session.Kind != "managed" || session.SessionID != start.SessionID || session.ProviderTransport != providerTransport {
				t.Fatalf("adopted provider row = %#v", session)
			}
		}
	}
	if providerRows != 1 {
		t.Fatalf("provider identity appears %d times after adoption: %#v", providerRows, catalog)
	}

	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "重构完成", "", ExternalExecuteCompleteOptions{
		Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name,
		AgentWorkDir: start.AgentWorkDir, AgentSessionID: providerID,
		PromptDeliveryContract: start.PromptDeliveryContract,
	}); err != nil {
		t.Fatalf("CompleteExternalExecute adopted session: %v", err)
	}
	if got := countExecutionResults(engine, start.ExecID); got != 1 {
		t.Fatalf("completion created %d Proxy result rounds, want one", got)
	}
	rec, err = engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != "idle" || rec.LastResultSummary != "重构完成" {
		t.Fatalf("completed adopted record = %#v", rec)
	}

	next := newRoundItem(sub, []platformapi.Message{testMessage("m-adopt-next", "再检查一遍")}, nil)
	if err := engine.store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}
	resumed, err := engine.BeginExternalExecute(next.ID, "再检查一遍", ExecutionStartOptions{
		Mode: ExecutionStartExisting, SessionID: start.SessionID,
	})
	if err != nil {
		t.Fatalf("continue adopted session by managed id: %v", err)
	}
	if resumed.ResumeID != providerID || resumed.SessionID != start.SessionID || resumed.ProviderTransport != providerTransport {
		t.Fatalf("managed continuation after adoption = %#v", resumed)
	}
	if err := engine.CompleteExternalExecute(next.ID, resumed.ExecID, "复查完成", "", ExternalExecuteCompleteOptions{
		Workspace: resumed.Workspace, SessionID: resumed.SessionID, Name: resumed.Name,
		AgentWorkDir: resumed.AgentWorkDir, AgentSessionID: providerID,
		PromptDeliveryContract: resumed.PromptDeliveryContract,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBeginExternalExecuteRejectsProviderActiveTurn(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	providerCWD := t.TempDir()
	agentType := "catalog-adoption-running-test"
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &catalogDiscoveryAgent{sessions: []agentruntime.AgentSessionInfo{{
			ID: "active-provider-session", CWD: providerCWD,
			Status: agentruntime.AgentSessionStatusRunning, Resumable: true,
		}}}, nil
	})
	engine.pollMu.Lock()
	executionAgent := engine.cfg.Agents["execution"]
	executionAgent.Type = agentType
	executionAgent.WorkDir = providerCWD
	engine.cfg.Agents["execution"] = executionAgent
	engine.pollMu.Unlock()

	_, err := engine.BeginExternalExecuteContext(context.Background(), itemID, "不要抢占", ExecutionStartOptions{
		Mode: ExecutionStartExternal, ExternalSessionID: "active-provider-session",
	})
	if err == nil || !strings.Contains(err.Error(), "active turn") {
		t.Fatalf("active provider adoption error = %v", err)
	}
	if sessions := engine.ListExecutionSessions(); len(sessions) != 0 {
		t.Fatalf("rejected adoption created managed rows: %#v", sessions)
	}
}

func TestConcurrentExternalAdoptionCreatesOneManagedRun(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	providerCWD := t.TempDir()
	providerID := "provider-session-concurrent-adoption"
	agentType := "catalog-adoption-concurrent-test"
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	providerSessions := []agentruntime.AgentSessionInfo{{
		ID: providerID, Title: "Concurrent task", CWD: providerCWD,
		Status: agentruntime.AgentSessionStatusIdle, Resumable: true, Source: "cli",
	}}
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) {
		return &catalogDiscoveryAgent{sessions: providerSessions, entered: entered, release: release}, nil
	})
	engine.pollMu.Lock()
	executionAgent := engine.cfg.Agents["execution"]
	executionAgent.Type = agentType
	executionAgent.WorkDir = providerCWD
	engine.cfg.Agents["execution"] = executionAgent
	engine.pollMu.Unlock()

	type adoptionResult struct {
		start *ExternalExecuteStart
		err   error
	}
	results := make(chan adoptionResult, 2)
	for range 2 {
		go func() {
			start, err := engine.BeginExternalExecuteContext(context.Background(), itemID, "继续并发任务", ExecutionStartOptions{
				Mode: ExecutionStartExternal, ExternalSessionID: providerID,
			})
			results <- adoptionResult{start: start, err: err}
		}()
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent adoption did not reach provider discovery")
		}
	}
	close(release)

	var succeeded *ExternalExecuteStart
	failures := 0
	for range 2 {
		result := <-results
		if result.err != nil {
			failures++
			continue
		}
		if succeeded != nil {
			t.Fatalf("both concurrent adoptions succeeded: %#v and %#v", succeeded, result.start)
		}
		succeeded = result.start
	}
	if succeeded == nil || failures != 1 {
		t.Fatalf("concurrent adoption result: success=%#v failures=%d", succeeded, failures)
	}
	catalog := engine.ListExecutionSessionCatalog(context.Background())
	providerRows := 0
	for _, session := range catalog {
		if session.AgentSessionID == providerID {
			providerRows++
			if session.Kind != "managed" || session.SessionID != succeeded.SessionID || session.Status != "running" {
				t.Fatalf("concurrently adopted provider row = %#v", session)
			}
		}
	}
	if providerRows != 1 {
		t.Fatalf("provider identity appears %d times after concurrent adoption: %#v", providerRows, catalog)
	}
	if err := engine.CompleteExternalExecute(itemID, succeeded.ExecID, "并发接管完成", "", ExternalExecuteCompleteOptions{
		Workspace: succeeded.Workspace, SessionID: succeeded.SessionID, Name: succeeded.Name,
		AgentWorkDir: succeeded.AgentWorkDir, AgentSessionID: providerID,
		PromptDeliveryContract: succeeded.PromptDeliveryContract,
	}); err != nil {
		t.Fatal(err)
	}
}
