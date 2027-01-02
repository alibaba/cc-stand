package bridge

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestNamedClaudeExecutionSessionPersistsAndResumesCurrentPromptContract(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	setExecutionAgentTypeForPromptContractTest(engine, "claudecode")

	start, err := engine.BeginExternalExecute(itemID, "建立上下文", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "Claude 当前契约",
	})
	if err != nil {
		t.Fatalf("create named execution session: %v", err)
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.PromptDeliveryContract != claudeExecutionSessionPromptDeliveryContract {
		t.Fatalf("stored prompt contract = %q, want %q", rec.PromptDeliveryContract, claudeExecutionSessionPromptDeliveryContract)
	}

	const providerSessionID = "claude-current-contract-session"
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "done", "", ExternalExecuteCompleteOptions{
		Workspace:              start.Workspace,
		SessionID:              start.SessionID,
		Name:                   start.Name,
		AgentSessionID:         providerSessionID,
		PromptDeliveryContract: start.PromptDeliveryContract,
	}); err != nil {
		t.Fatalf("complete named execution session: %v", err)
	}

	rawRegistry, err := loadExecutionRegistry(start.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	storedProviderID := rawRegistry.Sessions[start.SessionID].AgentSessionID
	if storedProviderID == providerSessionID || !strings.ContainsRune(storedProviderID, '\x00') {
		t.Fatalf("stored provider session id = %q, want a NUL-fenced versioned envelope", storedProviderID)
	}
	data, err := os.ReadFile(filepath.Join(start.Workspace, executionRegistryFile))
	if err != nil {
		t.Fatal(err)
	}
	var legacyReader struct {
		Sessions map[string]struct {
			AgentSessionID string `json:"agent_session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(data, &legacyReader); err != nil {
		t.Fatal(err)
	}
	legacyProviderID := legacyReader.Sessions[start.SessionID].AgentSessionID
	if legacyProviderID != storedProviderID || !strings.ContainsRune(legacyProviderID, '\x00') {
		t.Fatalf("legacy reader provider id = %q, want non-argv-compatible envelope %q", legacyProviderID, storedProviderID)
	}
	legacyResume := exec.Command(os.Args[0], "--resume", legacyProviderID)
	if err := legacyResume.Start(); err == nil {
		_ = legacyResume.Process.Kill()
		_ = legacyResume.Wait()
		t.Fatal("legacy reader unexpectedly launched a process with the fenced provider session id")
	}
	status, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if status.AgentSessionID != providerSessionID {
		t.Fatalf("API status provider session id = %q, want %q", status.AgentSessionID, providerSessionID)
	}
	subscriptionStatus := engine.ExecutionSessionForSubscription(sub.ID)
	if subscriptionStatus == nil || subscriptionStatus.AgentSessionID != providerSessionID {
		t.Fatalf("subscription execution status = %+v, want decoded provider id %q", subscriptionStatus, providerSessionID)
	}
	_, foundByProviderID, err := engine.findExecutionSessionReference(providerSessionID)
	if err != nil || foundByProviderID == nil || foundByProviderID.ID != start.SessionID {
		t.Fatalf("lookup by decoded provider session id = (%+v, %v), want %q", foundByProviderID, err, start.SessionID)
	}

	next := newRoundItem(sub, []platformapi.Message{testMessage("m-contract-next", "继续")}, nil)
	if err := engine.store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}
	resumed, err := engine.BeginExternalExecute(next.ID, "继续", ExecutionStartOptions{
		Mode:      ExecutionStartExisting,
		SessionID: start.SessionID,
	})
	if err != nil {
		t.Fatalf("resume matching named execution session: %v", err)
	}
	if resumed.ResumeID != providerSessionID {
		t.Fatalf("resume id = %q, want %q", resumed.ResumeID, providerSessionID)
	}
}

func TestNamedClaudeExecutionSessionStartsFreshOnLegacyPromptContract(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	setExecutionAgentTypeForPromptContractTest(engine, "claudecode")

	start, err := engine.BeginExternalExecute(itemID, "建立旧上下文", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "Claude 旧契约",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "done", "", ExternalExecuteCompleteOptions{
		Workspace:              start.Workspace,
		SessionID:              start.SessionID,
		Name:                   start.Name,
		AgentSessionID:         "claude-legacy-contract-session",
		PromptDeliveryContract: start.PromptDeliveryContract,
	}); err != nil {
		t.Fatal(err)
	}
	legacyProviderID := encodeExecutionProviderSessionID("claudecode", claudePromptDeliveryContract, "claude-legacy-contract-session")
	setExecutionSessionContractStateForTest(t, engine, start.Workspace, start.SessionID, claudePromptDeliveryContract, legacyProviderID)

	next := newRoundItem(sub, []platformapi.Message{testMessage("m-legacy-next", "按新契约继续")}, nil)
	if err := engine.store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}
	resumed, err := engine.BeginExternalExecute(next.ID, "按新契约继续", ExecutionStartOptions{
		Mode:      ExecutionStartExisting,
		SessionID: start.SessionID,
	})
	if err != nil {
		t.Fatalf("start legacy named session fresh: %v", err)
	}
	if resumed.ResumeID != "" {
		t.Fatalf("legacy provider session was resumed: %q", resumed.ResumeID)
	}
	rec, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.AgentSessionID != "" {
		t.Fatalf("legacy provider session id remains stored: %q", rec.AgentSessionID)
	}
	if rec.PromptDeliveryContract != claudeExecutionSessionPromptDeliveryContract {
		t.Fatalf("stored prompt contract = %q, want %q", rec.PromptDeliveryContract, claudeExecutionSessionPromptDeliveryContract)
	}
}

func TestNamedACPExecutionCutsOverLegacyTransport(t *testing.T) {
	for agentType, previousContract := range map[string]string{
		"hermes": "", "opencode": "", "openclaw": "",
		"antigravity": "antigravity/oneshot-stream-json/v1",
	} {
		t.Run(agentType, func(t *testing.T) {
			engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			blockProgressWorker(t, engine, sub)
			setExecutionAgentTypeForPromptContractTest(engine, agentType)
			start, err := engine.BeginExternalExecute(itemID, "synthetic task", ExecutionStartOptions{Mode: ExecutionStartNew, Name: "旧上下文"})
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.CompleteExternalExecute(itemID, start.ExecID, "done", "", ExternalExecuteCompleteOptions{Workspace: start.Workspace, SessionID: start.SessionID, Name: start.Name, AgentSessionID: "old-provider-id", PromptDeliveryContract: start.PromptDeliveryContract}); err != nil {
				t.Fatal(err)
			}
			setExecutionSessionContractStateForTest(t, engine, start.Workspace, start.SessionID, previousContract, "old-provider-id")
			next := newRoundItem(sub, []platformapi.Message{testMessage("acp-next", "继续")}, nil)
			if err := engine.store.UpsertItem(next); err != nil {
				t.Fatal(err)
			}
			resumed, err := engine.BeginExternalExecute(next.ID, "继续", ExecutionStartOptions{Mode: ExecutionStartExisting, SessionID: start.SessionID})
			if err != nil {
				t.Fatal(err)
			}
			if resumed.ResumeID != "" || resumed.SessionID != start.SessionID || resumed.PromptDeliveryContract != executionSessionPromptDeliveryContract(agentType) {
				t.Fatalf("unsafe cutover: %#v", resumed)
			}
		})
	}
}

func TestForkClaudeExecutionSessionFailsClosedOnLegacyPromptContract(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	setExecutionAgentTypeForPromptContractTest(engine, "claudecode")

	source, err := engine.BeginExternalExecute(itemID, "建立旧上下文", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "Claude 分叉源",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.CompleteExternalExecute(itemID, source.ExecID, "done", "", ExternalExecuteCompleteOptions{
		Workspace:              source.Workspace,
		SessionID:              source.SessionID,
		Name:                   source.Name,
		AgentSessionID:         "claude-legacy-fork-session",
		PromptDeliveryContract: source.PromptDeliveryContract,
	}); err != nil {
		t.Fatal(err)
	}
	setExecutionSessionContractStateForTest(t, engine, source.Workspace, source.SessionID, "", "claude-legacy-fork-session")

	before, err := loadExecutionRegistry(source.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	beforeEntries := executionWorkspaceEntriesForPromptContractTest(t, source.Workspace)
	next := newRoundItem(sub, []platformapi.Message{testMessage("m-legacy-fork", "从旧契约分叉")}, nil)
	if err := engine.store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}
	_, err = engine.BeginExternalExecute(next.ID, "从旧契约分叉", ExecutionStartOptions{
		Mode:          ExecutionStartFork,
		ForkSessionID: source.SessionID,
		Name:          "不兼容分叉",
	})
	if err == nil || !strings.Contains(err.Error(), "incompatible agent prompt contract") || !strings.Contains(err.Error(), "--new") {
		t.Fatalf("fork mismatch error = %v, want incompatible contract with --new guidance", err)
	}
	after, err := loadExecutionRegistry(source.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Sessions) != len(before.Sessions) {
		t.Fatalf("failed fork persisted a target session: before=%d after=%d", len(before.Sessions), len(after.Sessions))
	}
	afterEntries := executionWorkspaceEntriesForPromptContractTest(t, source.Workspace)
	if !reflect.DeepEqual(afterEntries, beforeEntries) {
		t.Fatalf("failed fork left workspace artifacts: before=%v after=%v", beforeEntries, afterEntries)
	}
	sourceRec := after.Sessions[source.SessionID]
	if sourceRec == nil || sourceRec.Status != "idle" || sourceRec.AgentSessionID != "claude-legacy-fork-session" {
		t.Fatalf("failed fork mutated source session: %+v", sourceRec)
	}
}

func TestLateExecutionEventCannotRestoreLegacyProviderSessionAfterContractCutover(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	setExecutionAgentTypeForPromptContractTest(engine, "claudecode")

	legacy, err := engine.BeginExternalExecute(itemID, "建立旧上下文", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "Claude 迟到事件",
	})
	if err != nil {
		t.Fatal(err)
	}
	const legacyProviderID = "claude-legacy-late-event-session"
	if err := engine.CompleteExternalExecute(itemID, legacy.ExecID, "done", "", ExternalExecuteCompleteOptions{
		Workspace:              legacy.Workspace,
		SessionID:              legacy.SessionID,
		Name:                   legacy.Name,
		AgentSessionID:         legacyProviderID,
		PromptDeliveryContract: legacy.PromptDeliveryContract,
	}); err != nil {
		t.Fatal(err)
	}
	setExecutionSessionContractStateForTest(t, engine, legacy.Workspace, legacy.SessionID, "", legacyProviderID)

	next := newRoundItem(sub, []platformapi.Message{testMessage("m-late-contract", "按新契约继续")}, nil)
	if err := engine.store.UpsertItem(next); err != nil {
		t.Fatal(err)
	}
	current, err := engine.BeginExternalExecute(next.ID, "按新契约继续", ExecutionStartOptions{
		Mode:      ExecutionStartExisting,
		SessionID: legacy.SessionID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if current.ResumeID != "" {
		t.Fatalf("contract cutover resumed legacy provider id %q", current.ResumeID)
	}

	if err := engine.RecordExternalExecuteEvent(next.ID, agentruntime.Event{
		Type:      agentruntime.EventText,
		Content:   "late legacy event",
		SessionID: legacyProviderID,
	}, ExternalExecuteCompleteOptions{
		Workspace:              legacy.Workspace,
		SessionID:              legacy.SessionID,
		ExecID:                 legacy.ExecID,
		PromptDeliveryContract: "",
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := loadExecutionRegistry(legacy.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if got := raw.Sessions[legacy.SessionID].AgentSessionID; got != "" {
		t.Fatalf("late legacy event restored provider session id %q", got)
	}

	const currentProviderID = "claude-current-event-session"
	if err := engine.RecordExternalExecuteEvent(next.ID, agentruntime.Event{
		Type:      agentruntime.EventText,
		Content:   "current event",
		SessionID: currentProviderID,
	}, ExternalExecuteCompleteOptions{
		Workspace:              current.Workspace,
		SessionID:              current.SessionID,
		ExecID:                 current.ExecID,
		PromptDeliveryContract: current.PromptDeliveryContract,
	}); err != nil {
		t.Fatal(err)
	}
	status, err := engine.ExecutionSessionStatus(current.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if status.AgentSessionID != currentProviderID {
		t.Fatalf("current event provider session id = %q, want %q", status.AgentSessionID, currentProviderID)
	}
}

func TestLegacyExecutionTerminalCompletesWithoutRestoringProviderSessionAfterContractCutover(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	setExecutionAgentTypeForPromptContractTest(engine, "claudecode")

	start, err := engine.BeginExternalExecute(itemID, "按当前契约执行", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "Claude 迟到终态",
	})
	if err != nil {
		t.Fatal(err)
	}
	if start.PromptDeliveryContract == "" {
		t.Fatal("current Claude execution returned an empty prompt contract")
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "legacy done", "", ExternalExecuteCompleteOptions{
		Workspace:              start.Workspace,
		SessionID:              start.SessionID,
		Name:                   start.Name,
		AgentSessionID:         "claude-legacy-terminal-session",
		PromptDeliveryContract: "",
	}); err != nil {
		t.Fatal(err)
	}
	status, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "idle" {
		t.Fatalf("terminal callback did not close the run: %+v", status)
	}
	if status.AgentSessionID != "" {
		t.Fatalf("legacy terminal callback restored provider session id %q", status.AgentSessionID)
	}
}

func TestLegacyExecutionPauseWaitsWithoutRestoringProviderSessionAfterContractCutover(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	setExecutionAgentTypeForPromptContractTest(engine, "claudecode")
	blockProgressWorker(t, engine, sub)

	start, err := engine.BeginExternalExecute(itemID, "等待用户确认", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "Claude 迟到等待输入",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.RecordExternalExecuteProgress(ExternalExecuteProgressRequest{
		ItemID: itemID, ExecID: start.ExecID, SessionID: start.SessionID,
		Sequence: 1, Kind: ExecutionProgressInputRequired, Summary: "请确认目标环境",
	}); err != nil {
		t.Fatal(err)
	}
	if err := engine.CompleteExternalExecute(itemID, start.ExecID, "waiting", "", ExternalExecuteCompleteOptions{
		Workspace:              start.Workspace,
		SessionID:              start.SessionID,
		Name:                   start.Name,
		AgentSessionID:         "claude-legacy-pause-session",
		PromptDeliveryContract: "",
	}); err != nil {
		t.Fatal(err)
	}
	status, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "waiting_input" {
		t.Fatalf("pause callback did not preserve waiting_input: %+v", status)
	}
	if status.AgentSessionID != "" {
		t.Fatalf("legacy pause callback restored provider session id %q", status.AgentSessionID)
	}
}

func TestExecuteResultEndpointCarriesCurrentPromptContract(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	setExecutionAgentTypeForPromptContractTest(engine, "claudecode")

	start, err := engine.BeginExternalExecute(itemID, "记录当前 provider session", ExecutionStartOptions{
		Mode: ExecutionStartNew,
		Name: "Claude 终态契约",
	})
	if err != nil {
		t.Fatal(err)
	}
	const providerSessionID = "claude-current-terminal-session"
	payload, err := json.Marshal(map[string]any{
		"item_id":                  itemID,
		"exec_id":                  start.ExecID,
		"result":                   "done",
		"workspace":                start.Workspace,
		"session_id":               start.SessionID,
		"name":                     start.Name,
		"agent_work_dir":           start.AgentWorkDir,
		"ephemeral":                start.Ephemeral,
		"agent_session_id":         providerSessionID,
		"prompt_delivery_contract": start.PromptDeliveryContract,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{engine: engine}
	request := httptest.NewRequest(http.MethodPost, "/api/internal/execute/result", bytes.NewReader(payload))
	if _, err := server.handleInternalExecuteResult(httptest.NewRecorder(), request); err != nil {
		t.Fatal(err)
	}
	status, err := engine.ExecutionSessionStatus(start.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if status.AgentSessionID != providerSessionID {
		t.Fatalf("result endpoint provider session id = %q, want %q", status.AgentSessionID, providerSessionID)
	}
}

func setExecutionAgentTypeForPromptContractTest(engine *Engine, agentType string) {
	engine.pollMu.Lock()
	defer engine.pollMu.Unlock()
	cfg := engine.cfg.Agents["execution"]
	cfg.Type = agentType
	engine.cfg.Agents["execution"] = cfg
}

func setExecutionSessionContractStateForTest(t *testing.T, engine *Engine, workspace, sessionID, contract, providerSessionID string) {
	t.Helper()
	engine.executionRegistryMu.Lock()
	defer engine.executionRegistryMu.Unlock()
	reg, err := loadExecutionRegistry(workspace)
	if err != nil {
		t.Fatal(err)
	}
	rec := reg.Sessions[sessionID]
	if rec == nil {
		t.Fatalf("execution session %q not found", sessionID)
	}
	rec.PromptDeliveryContract = contract
	rec.AgentSessionID = providerSessionID
	if err := saveExecutionRegistry(reg); err != nil {
		t.Fatal(err)
	}
}

func executionWorkspaceEntriesForPromptContractTest(t *testing.T, workspace string) []string {
	t.Helper()
	entries, err := os.ReadDir(workspace)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
