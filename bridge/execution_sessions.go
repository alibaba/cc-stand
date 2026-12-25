package bridge

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

const (
	executionRegistryFile = ".cc-stand-execution.json"
	executionSummaryLimit = 1200
)

type ExecutionStartMode string

const (
	ExecutionStartAuto      ExecutionStartMode = "auto"
	ExecutionStartNew       ExecutionStartMode = "new"
	ExecutionStartExisting  ExecutionStartMode = "existing"
	ExecutionStartFork      ExecutionStartMode = "fork"
	ExecutionStartEphemeral ExecutionStartMode = "ephemeral"
	ExecutionStartExternal  ExecutionStartMode = "external"
)

type ExecutionStartOptions struct {
	Mode             ExecutionStartMode `json:"mode,omitempty"`
	ExpectedRevision int64              `json:"revision,omitempty"`
	TurnCapability   string             `json:"-"`
	// ImplicitTurn means ExpectedRevision came from the active Proxy Turn
	// Context, not from model-authored input.
	ImplicitTurn  bool   `json:"-"`
	SessionID     string `json:"session_id,omitempty"`
	Agent         string `json:"agent,omitempty"`
	Name          string `json:"name,omitempty"`
	ForkSessionID string `json:"fork_session_id,omitempty"`
	Ephemeral     bool   `json:"ephemeral,omitempty"`
	// ExternalSessionID is a provider-native session selected from the
	// read-only Execution catalog. externalSession is the bridge-resolved
	// descriptor; callers cannot supply or trust it over HTTP.
	ExternalSessionID string                `json:"external_session_id,omitempty"`
	externalSession   *ExecutionSessionInfo `json:"-"`
}

type ExternalExecuteCompleteOptions struct {
	TokenUsage             *agentruntime.TokenUsageSnapshot `json:"-"`
	usageAgentName         string
	Workspace              string `json:"workspace,omitempty"`
	SessionID              string `json:"session_id,omitempty"`
	Name                   string `json:"name,omitempty"`
	AgentWorkDir           string `json:"agent_work_dir,omitempty"`
	Ephemeral              bool   `json:"ephemeral,omitempty"`
	AgentSessionID         string `json:"agent_session_id,omitempty"`
	ExecID                 string `json:"exec_id,omitempty"`
	PromptDeliveryContract string `json:"prompt_delivery_contract,omitempty"`
}

type ExecutionRegistry struct {
	Version   int                                `json:"version"`
	Workspace string                             `json:"workspace"`
	Sessions  map[string]*ExecutionSessionRecord `json:"sessions"`
}

type ExecutionSessionRecord struct {
	ID                     string         `json:"id"`
	Name                   string         `json:"name"`
	Workspace              string         `json:"workspace"`
	WorkDir                string         `json:"work_dir"`
	AgentWorkDir           string         `json:"agent_work_dir,omitempty"`
	AgentType              string         `json:"agent_type,omitempty"`
	AgentConfigName        string         `json:"agent_config_name,omitempty"`
	AgentSessionID         string         `json:"agent_session_id,omitempty"`
	ProviderSource         string         `json:"provider_source,omitempty"`
	ProviderTransport      string         `json:"provider_transport,omitempty"`
	PromptDeliveryContract string         `json:"prompt_delivery_contract,omitempty"`
	Status                 string         `json:"status"`
	CurrentTask            string         `json:"current_task,omitempty"`
	Summary                string         `json:"summary,omitempty"`
	LastResultSummary      string         `json:"last_result_summary,omitempty"`
	OriginSubscriptionID   string         `json:"origin_subscription_id,omitempty"`
	OriginItemID           string         `json:"origin_item_id,omitempty"`
	LastUsedSubscriptionID string         `json:"last_used_subscription_id,omitempty"`
	LastUsedItemID         string         `json:"last_used_item_id,omitempty"`
	ForkedFrom             string         `json:"forked_from,omitempty"`
	CreatedAt              time.Time      `json:"created_at"`
	UpdatedAt              time.Time      `json:"updated_at"`
	Runs                   []ExecutionRun `json:"runs,omitempty"`
}

type ExecutionRun struct {
	ID             string    `json:"id"`
	ExecID         string    `json:"exec_id"`
	ItemID         string    `json:"item_id"`
	SubscriptionID string    `json:"subscription_id"`
	Task           string    `json:"task"`
	Status         string    `json:"status"`
	StartedAt      time.Time `json:"started_at"`
	DeadlineAt     time.Time `json:"deadline_at,omitempty"`
	FinishedAt     time.Time `json:"finished_at,omitempty"`
	ResultSummary  string    `json:"result_summary,omitempty"`
	Error          string    `json:"error,omitempty"`
}

type ExecutionSessionView struct {
	ID                     string `json:"id"`
	Name                   string `json:"name"`
	Workspace              string `json:"workspace"`
	WorkDir                string `json:"work_dir"`
	AgentWorkDir           string `json:"agent_work_dir,omitempty"`
	AgentType              string `json:"agent_type,omitempty"`
	AgentConfigName        string `json:"agent_config_name,omitempty"`
	AgentSessionID         string `json:"agent_session_id,omitempty"`
	ProviderSource         string `json:"provider_source,omitempty"`
	ProviderTransport      string `json:"provider_transport,omitempty"`
	Status                 string `json:"status"`
	CurrentTask            string `json:"current_task,omitempty"`
	Summary                string `json:"summary,omitempty"`
	LastResultSummary      string `json:"last_result_summary,omitempty"`
	OriginSubscriptionID   string `json:"origin_subscription_id,omitempty"`
	LastUsedSubscriptionID string `json:"last_used_subscription_id,omitempty"`
	LastUsedItemID         string `json:"last_used_item_id,omitempty"`
	UpdatedAt              string `json:"updated_at"`
	RecentRunCount         int    `json:"recent_run_count"`
}

type ExecutionSessionInterrupt struct {
	SessionID string `json:"session_id"`
	ExecID    string `json:"exec_id"`
	ItemID    string `json:"item_id"`
	Status    string `json:"status"`
}

func defaultExecutionWorkspace(dataDir string, now time.Time) string {
	return filepath.Join(dataDir, "execution-workspaces", now.Format("2006-01-02"))
}

func executionWorkspaceForSubscription(dataDir string, sub dingconfig.SubscriptionConfig) string {
	if agentWorkDir := strings.TrimSpace(sub.Execution.WorkDir); agentWorkDir != "" {
		return filepath.Join(dataDir, "execution-workspaces", executionWorkspaceNameForAgentWorkDir(agentWorkDir))
	}
	return defaultExecutionWorkspace(dataDir, time.Now())
}

func executionWorkspaceForAgentWorkDir(dataDir, agentWorkDir string) string {
	if cwd := canonicalExecutionCWD(agentWorkDir); cwd != "" {
		return filepath.Join(dataDir, "execution-workspaces", executionWorkspaceNameForAgentWorkDir(cwd))
	}
	return defaultExecutionWorkspace(dataDir, time.Now())
}

// selectExecutionAgentConfig resolves a new-task selector or the original type
// of an existing session. Historical records only require agent_type; they do
// not depend on a saved copy of an older YAML configuration.
func (e *Engine) selectExecutionAgentConfig(sub dingconfig.SubscriptionConfig, selector, sourceType, sourceCWD, sourceName string) (dingconfig.AgentConfig, error) {
	return e.selectExecutionAgentConfigFrom(e.Config(), sub, selector, sourceType, sourceCWD, sourceName)
}

func (e *Engine) selectExecutionAgentConfigFrom(config *dingconfig.Config, sub dingconfig.SubscriptionConfig, selector, sourceType, sourceCWD, sourceName string) (dingconfig.AgentConfig, error) {
	selector = strings.TrimSpace(selector)
	sourceType = strings.TrimSpace(sourceType)
	configured := config.Agents
	if configured[selector].Type == dingconfig.APIOnly || selector == dingconfig.APIOnly || (selector == "" && sourceType == dingconfig.APIOnly) {
		return dingconfig.AgentConfig{}, fmt.Errorf("仅 API 配置不能用于任务执行")
	}
	if selector != "" {
		if named, ok := configured[selector]; ok {
			return named, nil
		}
		sourceType = selector
	}
	defaultCfg, defaultErr := agentConfigFrom(config, sub, "execution", e.agents())
	if selector == "" && sourceType == "" {
		return defaultCfg, defaultErr
	}
	if sourceName != "" {
		if named, ok := configured[sourceName]; ok && named.Type == sourceType {
			return named, nil
		}
	}
	matching := make([]string, 0)
	for name, candidate := range configured {
		// A default matcher snapshot must not turn a unique CLI type into
		// an ambiguous execution selector. Explicit names are handled above.
		if candidate.Type == sourceType && name != dingconfig.SemanticMatcherProfile {
			matching = append(matching, name)
		}
	}
	sort.Strings(matching)
	if selector != "" && len(matching) > 1 {
		return dingconfig.AgentConfig{}, fmt.Errorf("agent type %q has multiple configurations (%s); select a configured agent name", sourceType, strings.Join(matching, ", "))
	}
	if len(matching) == 1 {
		return configured[matching[0]], nil
	}
	if len(matching) > 1 && sourceCWD != "" {
		cwd := canonicalExecutionCWD(sourceCWD)
		var matched *dingconfig.AgentConfig
		for _, name := range matching {
			candidate := configured[name]
			if canonicalExecutionCWD(candidate.WorkDir) != cwd {
				continue
			}
			if matched != nil {
				return dingconfig.AgentConfig{Type: sourceType, WorkDir: sourceCWD}, nil
			}
			matched = &candidate
		}
		if matched != nil {
			return *matched, nil
		}
	}
	if len(matching) > 1 {
		return dingconfig.AgentConfig{Type: sourceType, WorkDir: sourceCWD}, nil
	}
	if defaultErr == nil && defaultCfg.Type == sourceType {
		return defaultCfg, nil
	}
	if selector != "" {
		return dingconfig.AgentConfig{}, fmt.Errorf("agent config or type %q not found", selector)
	}
	// Legacy managed sessions can outlive a named configuration. Keep their
	// original adapter identity, without carrying another provider's model or
	// provider-specific options into it.
	return dingconfig.AgentConfig{Type: sourceType, WorkDir: sourceCWD}, nil
}

func configuredExecutionAgentName(configured map[string]dingconfig.AgentConfig, agentType, cwd string) string {
	var exact, inherited []string
	for candidateName, candidate := range configured {
		if candidate.Type != agentType || candidateName == dingconfig.SemanticMatcherProfile || candidate.Type == dingconfig.APIOnly {
			continue
		}
		if strings.TrimSpace(candidate.WorkDir) == "" {
			inherited = append(inherited, candidateName)
		} else if cwd == "" || canonicalExecutionCWD(candidate.WorkDir) == canonicalExecutionCWD(cwd) {
			exact = append(exact, candidateName)
		}
	}
	if len(exact) == 1 {
		return exact[0]
	}
	if len(exact) == 0 && len(inherited) == 1 {
		return inherited[0]
	}
	return ""
}

// ExecutionWorkDir returns the default execution workspace for backwards-compatible
// tests and callers. New execution runs use ExecutionSessionWorkDir(workspace, id).
func ExecutionWorkDir(dataDir, subID string) string {
	return defaultExecutionWorkspace(dataDir, time.Now())
}

func ExecutionSessionWorkDir(workspace, sessionID string) string {
	return filepath.Join(workspace, sessionID)
}

func loadExecutionRegistry(workspace string) (*ExecutionRegistry, error) {
	path := filepath.Join(workspace, executionRegistryFile)
	reg := &ExecutionRegistry{
		Version:   1,
		Workspace: workspace,
		Sessions:  map[string]*ExecutionSessionRecord{},
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return reg, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, reg); err != nil {
		return nil, err
	}
	if reg.Version == 0 {
		reg.Version = 1
	}
	if reg.Workspace == "" {
		reg.Workspace = workspace
	}
	if reg.Sessions == nil {
		reg.Sessions = map[string]*ExecutionSessionRecord{}
	}
	return reg, nil
}

func saveExecutionRegistry(reg *ExecutionRegistry) error {
	if reg == nil {
		return nil
	}
	if err := os.MkdirAll(reg.Workspace, 0o755); err != nil {
		return err
	}
	path := filepath.Join(reg.Workspace, executionRegistryFile)
	data, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func executionSessionView(rec *ExecutionSessionRecord) ExecutionSessionView {
	if rec == nil {
		return ExecutionSessionView{}
	}
	agentType := executionRecordAgentType(rec)
	return ExecutionSessionView{
		ID:                     rec.ID,
		Name:                   rec.Name,
		Workspace:              rec.Workspace,
		WorkDir:                rec.WorkDir,
		AgentWorkDir:           rec.AgentWorkDir,
		AgentType:              agentType,
		AgentConfigName:        rec.AgentConfigName,
		AgentSessionID:         visibleExecutionProviderSessionID(rec),
		ProviderSource:         rec.ProviderSource,
		ProviderTransport:      rec.ProviderTransport,
		Status:                 rec.Status,
		CurrentTask:            rec.CurrentTask,
		Summary:                rec.Summary,
		LastResultSummary:      rec.LastResultSummary,
		OriginSubscriptionID:   rec.OriginSubscriptionID,
		LastUsedSubscriptionID: rec.LastUsedSubscriptionID,
		LastUsedItemID:         rec.LastUsedItemID,
		UpdatedAt:              rec.UpdatedAt.Format(time.RFC3339),
		RecentRunCount:         len(rec.Runs),
	}
}

func executionRecordAgentType(rec *ExecutionSessionRecord) string {
	if rec == nil {
		return ""
	}
	if rec.AgentType != "" {
		return rec.AgentType
	}
	if rec.AgentSessionID != "" {
		return legacySessionAgentType(rec.AgentSessionID)
	}
	return ""
}

func executionWorkspaceNameForAgentWorkDir(workDir string) string {
	expanded := filepath.Clean(dingconfig.ExpandPath(strings.TrimSpace(workDir)))
	base := slugExecutionName(filepath.Base(expanded))
	sum := sha256.Sum256([]byte(expanded))
	return base + "-" + hex.EncodeToString(sum[:4])
}

func validExecutionSessionID(id string) bool {
	if id == "" || len(id) > 80 {
		return false
	}
	for i, r := range id {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			if i == 0 && (r == '-' || r == '_' || r == '.') {
				return false
			}
			continue
		}
		return false
	}
	return true
}

var executionSlugSep = regexp.MustCompile(`[-_.]+`)

func generateExecutionSessionID(name string, exists func(string) bool) (string, error) {
	base := slugExecutionName(name)
	for i := 0; i < 10; i++ {
		suffix, err := randomHex(3)
		if err != nil {
			return "", err
		}
		id := base + "-" + suffix
		if !exists(id) {
			return id, nil
		}
	}
	return "", fmt.Errorf("generate execution session id: too many collisions")
}

func slugExecutionName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	lastSep := false
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastSep = false
		case unicode.IsSpace(r) || r == '-' || r == '_' || r == '.':
			if !lastSep && b.Len() > 0 {
				b.WriteByte('-')
				lastSep = true
			}
		}
		if b.Len() >= 48 {
			break
		}
	}
	slug := strings.Trim(executionSlugSep.ReplaceAllString(b.String(), "-"), "-_.")
	if slug == "" {
		slug = "task"
	}
	return slug
}

func randomHex(bytesLen int) (string, error) {
	buf := make([]byte, bytesLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func autoExecutionName(task string) string {
	task = strings.TrimSpace(task)
	if task == "" {
		return "执行任务"
	}
	runes := []rune(strings.Join(strings.Fields(task), " "))
	if len(runes) > 32 {
		runes = runes[:32]
	}
	return string(runes)
}

func truncateExecutionSummary(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= executionSummaryLimit {
		return s
	}
	return string(runes[:executionSummaryLimit]) + "..."
}

func sortExecutionViews(views []ExecutionSessionView) {
	sort.Slice(views, func(i, j int) bool {
		return views[i].UpdatedAt > views[j].UpdatedAt
	})
}

func (e *Engine) listExecutionSessionViews() []ExecutionSessionView {
	workspaces := e.knownExecutionWorkspaces()
	views := []ExecutionSessionView{}
	for _, workspace := range workspaces {
		reg, err := loadExecutionRegistry(workspace)
		if err != nil {
			continue
		}
		for _, rec := range reg.Sessions {
			views = append(views, executionSessionView(rec))
		}
	}
	sortExecutionViews(views)
	return views
}

func (e *Engine) knownExecutionWorkspaces() []string {
	return executionWorkspacesFrom(e.Config())
}

func executionWorkspacesFrom(cfg *dingconfig.Config) []string {
	seen := map[string]bool{}
	add := func(path string) {
		path = filepath.Clean(strings.TrimSpace(path))
		if path == "." || path == "" {
			return
		}
		seen[path] = true
	}
	add(defaultExecutionWorkspace(cfg.Runtime.DataDir, time.Now()))
	root := filepath.Join(cfg.Runtime.DataDir, "execution-workspaces")
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				add(filepath.Join(root, entry.Name()))
			}
		}
	}
	for _, sub := range cfg.Subscriptions {
		add(executionWorkspaceForSubscription(cfg.Runtime.DataDir, sub))
	}
	workspaces := make([]string, 0, len(seen))
	for workspace := range seen {
		workspaces = append(workspaces, workspace)
	}
	sort.Strings(workspaces)
	return workspaces
}

func (e *Engine) findExecutionSession(sessionID string) (string, *ExecutionSessionRecord, error) {
	return e.findExecutionSessionFrom(e.Config(), sessionID)
}

func (e *Engine) findExecutionSessionFrom(cfg *dingconfig.Config, sessionID string) (string, *ExecutionSessionRecord, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", nil, fmt.Errorf("execution session id is required")
	}
	if !validExecutionSessionID(sessionID) {
		return "", nil, fmt.Errorf("invalid execution session id %q", sessionID)
	}
	for _, workspace := range executionWorkspacesFrom(cfg) {
		reg, err := loadExecutionRegistry(workspace)
		if err != nil {
			continue
		}
		if rec := reg.Sessions[sessionID]; rec != nil {
			return workspace, rec, nil
		}
	}
	return "", nil, fmt.Errorf("execution session %q not found. Use `cc-stand execution list` to choose an existing session, or `cc-stand execute --new --name \"...\" \"task\"` to create one.", sessionID)
}

func (e *Engine) findExecutionSessionReference(reference string) (string, *ExecutionSessionRecord, error) {
	return e.findExecutionSessionReferenceFrom(e.Config(), reference)
}

func (e *Engine) findExecutionSessionReferenceFrom(cfg *dingconfig.Config, reference string) (string, *ExecutionSessionRecord, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return "", nil, fmt.Errorf("execution session id is required")
	}
	for _, workspace := range executionWorkspacesFrom(cfg) {
		reg, err := loadExecutionRegistry(workspace)
		if err != nil {
			continue
		}
		for _, rec := range reg.Sessions {
			if rec.ID == reference || visibleExecutionProviderSessionID(rec) == reference {
				return workspace, rec, nil
			}
		}
	}
	return "", nil, fmt.Errorf("execution session %q not found. Use `cc-stand execution list` to choose an existing session", reference)
}

// findManagedExecutionProviderSessionFrom locates an adopted provider session by
// its complete identity. Provider IDs alone are not globally unique across
// adapters or repositories, so both agent type and provider-recorded cwd are
// part of the match. The caller owns executionRegistryMu.
func (e *Engine) findManagedExecutionProviderSessionFrom(cfg *dingconfig.Config, agentType, cwd, providerID string) (string, string) {
	wantIdentity := executionProviderIdentity(agentType, cwd, providerID)
	if strings.TrimSpace(providerID) == "" || canonicalExecutionCWD(cwd) == "" {
		return "", ""
	}
	for _, workspace := range executionWorkspacesFrom(cfg) {
		reg, err := loadExecutionRegistry(workspace)
		if err != nil {
			continue
		}
		for _, rec := range reg.Sessions {
			identity := executionProviderIdentity(executionRecordAgentType(rec), rec.AgentWorkDir, visibleExecutionProviderSessionID(rec))
			if identity == wantIdentity {
				return workspace, rec.ID
			}
		}
	}
	return "", ""
}

func (e *Engine) ExecutionSessionStatus(sessionID string) (*ExecutionSessionRecord, error) {
	_, rec, err := e.findExecutionSession(sessionID)
	if err != nil {
		return nil, err
	}
	cp := *rec
	cp.AgentSessionID = visibleExecutionProviderSessionID(rec)
	cp.Runs = append([]ExecutionRun(nil), rec.Runs...)
	return &cp, nil
}

// InterruptExecutionSession stops only the active run owned by sessionID. It
// deliberately does not interrupt the origin inbox item or its Proxy turn:
// one item may own multiple independent execution sessions.
func (e *Engine) InterruptExecutionSession(sessionID string) (*ExecutionSessionInterrupt, error) {
	cfg := e.Config()
	e.executionRegistryMu.Lock()
	workspace, rec, err := e.findExecutionSessionReferenceFrom(cfg, sessionID)
	if err != nil {
		e.executionRegistryMu.Unlock()
		return nil, err
	}
	var run *ExecutionRun
	for i := len(rec.Runs) - 1; i >= 0; i-- {
		if rec.Runs[i].Status == "running" {
			runCopy := rec.Runs[i]
			run = &runCopy
			break
		}
	}
	if rec.Status != "running" || run == nil {
		e.executionRegistryMu.Unlock()
		return nil, fmt.Errorf("execution session %q is not running", sessionID)
	}
	complete := ExternalExecuteCompleteOptions{
		Workspace: workspace, SessionID: rec.ID, Name: rec.Name,
		AgentWorkDir: rec.AgentWorkDir,
	}
	e.executionRegistryMu.Unlock()

	proc, claimed := e.claimExternalExecuteCompletion(run.ExecID)
	if !claimed {
		return &ExecutionSessionInterrupt{
			SessionID: rec.ID, ExecID: run.ExecID, ItemID: run.ItemID, Status: "already_finished",
		}, nil
	}
	if proc != nil {
		if err := e.stopExternalExecuteProcessAndWait(proc, "execution session interrupted"); err != nil {
			e.releaseExternalExecuteCompletion(run.ExecID, proc)
			return nil, err
		}
		complete = proc.Complete
	}
	if err := e.completeExternalExecuteClaimed(run.ItemID, run.ExecID, "", "execution session interrupted", complete); err != nil {
		e.releaseExternalExecuteCompletion(run.ExecID, proc)
		return nil, err
	}
	return &ExecutionSessionInterrupt{
		SessionID: rec.ID, ExecID: run.ExecID, ItemID: run.ItemID, Status: "interrupted",
	}, nil
}

func (e *Engine) prepareExecutionSessionStart(sub dingconfig.SubscriptionConfig, item *InboxItem, task string, opt ExecutionStartOptions) (*ExternalExecuteStart, error) {
	return e.prepareExecutionSessionStartFrom(e.Config(), sub, item, task, opt)
}

// The caller may hold pollMu. All preparation uses this one snapshot, with no
// recursive configuration read and no provider/Agent network operation.
func (e *Engine) prepareExecutionSessionStartFrom(cfg *dingconfig.Config, sub dingconfig.SubscriptionConfig, item *InboxItem, task string, opt ExecutionStartOptions) (*ExternalExecuteStart, error) {
	recentMessages := e.store.LoadMessages(sub.ID, 0, 0, executionRecentMessageLimit)
	e.executionRegistryMu.Lock()
	defer e.executionRegistryMu.Unlock()
	sub = effectivePromptSubscription(cfg, sub)

	mode := normalizeExecutionStartMode(opt)
	if strings.TrimSpace(opt.Agent) != "" && mode != ExecutionStartNew && mode != ExecutionStartAuto {
		return nil, fmt.Errorf("--agent is only valid when creating a new execution session")
	}
	workspace := executionWorkspaceForSubscription(cfg.Runtime.DataDir, sub)
	var selectedAgent *dingconfig.AgentConfig
	if strings.TrimSpace(opt.Agent) != "" {
		chosen, err := e.selectExecutionAgentConfigFrom(cfg, sub, opt.Agent, "", "", "")
		if err != nil {
			return nil, err
		}
		selectedAgent = &chosen
		workspace = executionWorkspaceForAgentWorkDir(cfg.Runtime.DataDir, chosen.WorkDir)
	}
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		return nil, err
	}
	execID := generateExecID()
	now := time.Now()

	var (
		reg                          *ExecutionRegistry
		err                          error
		sessionID                    string
		name                         string
		workDir                      string
		resumeID                     string
		resumePromptDeliveryContract string
		providerSource               string
		providerTransport            string
		sourceCWD                    string
		sourceConfigName             string
		rec                          *ExecutionSessionRecord
		agentType                    string
		fork                         bool
		ephemeral                    bool
	)

	if mode == ExecutionStartEphemeral {
		suffix, err := randomHex(3)
		if err != nil {
			return nil, err
		}
		sessionID = "ephemeral-" + suffix
		name = autoExecutionName(task)
		workDir = filepath.Join(workspace, ".ephemeral", sessionID)
		ephemeral = true
	} else {
		reg, err = loadExecutionRegistry(workspace)
		if err != nil {
			return nil, err
		}
		switch mode {
		case ExecutionStartExisting:
			sessionID = strings.TrimSpace(opt.SessionID)
			if !validExecutionSessionID(sessionID) {
				return nil, fmt.Errorf("invalid execution session id %q", sessionID)
			}
			foundWorkspace, _, err := e.findExecutionSessionFrom(cfg, sessionID)
			if err != nil {
				return nil, err
			}
			if filepath.Clean(foundWorkspace) != filepath.Clean(workspace) {
				workspace = foundWorkspace
				reg, err = loadExecutionRegistry(workspace)
				if err != nil {
					return nil, err
				}
			}
			// findExecutionSession loads a separate registry snapshot. Always mutate
			// the record owned by reg, otherwise saveExecutionRegistry would persist
			// the untouched snapshot and allow a second concurrent start.
			rec = reg.Sessions[sessionID]
			if rec == nil {
				return nil, fmt.Errorf("execution session %q disappeared while starting", sessionID)
			}
			if rec.Status == "running" {
				return nil, fmt.Errorf("execution session %q is running: %s. Wait for it to finish, fork it with `cc-stand execute --fork %s --name \"...\" \"task\"`, or create a separate session with `cc-stand execute --new --name \"...\" \"task\"`.", sessionID, rec.CurrentTask, sessionID)
			}
			name = rec.Name
			workDir = rec.WorkDir
			resumeID = rec.AgentSessionID
			resumePromptDeliveryContract = rec.PromptDeliveryContract
			providerSource = rec.ProviderSource
			providerTransport = rec.ProviderTransport
			sourceCWD = rec.AgentWorkDir
			sourceConfigName = rec.AgentConfigName
			agentType = rec.AgentType
			if agentType == "" && resumeID != "" {
				agentType = legacySessionAgentType(resumeID)
			}
			rec.Status = "running"
			rec.CurrentTask = task
			rec.LastUsedSubscriptionID = sub.ID
			rec.LastUsedItemID = item.ID
			rec.UpdatedAt = now
			rec.Runs = append(rec.Runs, newExecutionRun(execID, item.ID, sub.ID, task, now))
		case ExecutionStartExternal:
			external := opt.externalSession
			if external == nil || external.Kind != "external" {
				return nil, fmt.Errorf("external provider session was not resolved by bridge")
			}
			providerID := strings.TrimSpace(external.AgentSessionID)
			providerCWD := canonicalExecutionCWD(external.AgentWorkDir)
			sourceCWD = providerCWD
			agentType = strings.TrimSpace(external.AgentType)
			if providerID == "" || providerCWD == "" || agentType == "" {
				return nil, fmt.Errorf("external provider session %q has incomplete identity", providerID)
			}
			managedWorkspace, managedSessionID := e.findManagedExecutionProviderSessionFrom(cfg, agentType, providerCWD, providerID)
			if managedSessionID != "" {
				workspace = managedWorkspace
				reg, err = loadExecutionRegistry(workspace)
				if err != nil {
					return nil, err
				}
				rec = reg.Sessions[managedSessionID]
				if rec == nil {
					return nil, fmt.Errorf("managed execution session %q disappeared while adopting provider session", managedSessionID)
				}
				if rec.Status == "running" {
					return nil, fmt.Errorf("execution session %q is already running: %s", rec.ID, rec.CurrentTask)
				}
				sessionID = rec.ID
				name = rec.Name
				workDir = rec.WorkDir
				resumeID = rec.AgentSessionID
				resumePromptDeliveryContract = rec.PromptDeliveryContract
				providerSource = rec.ProviderSource
				providerTransport = rec.ProviderTransport
				sourceConfigName = rec.AgentConfigName
				rec.Status = "running"
				rec.CurrentTask = task
				rec.LastUsedSubscriptionID = sub.ID
				rec.LastUsedItemID = item.ID
				rec.UpdatedAt = now
				rec.Runs = append(rec.Runs, newExecutionRun(execID, item.ID, sub.ID, task, now))
			} else {
				name = strings.TrimSpace(external.Name)
				if name == "" {
					name = strings.TrimSpace(external.Summary)
				}
				if name == "" {
					name = "External " + providerID
				}
				sessionID, err = generateExecutionSessionID(name, func(id string) bool { return reg.Sessions[id] != nil })
				if err != nil {
					return nil, err
				}
				workDir = ExecutionSessionWorkDir(workspace, sessionID)
				resumeID = providerID
				providerSource = strings.TrimSpace(external.ProviderSource)
				providerTransport = strings.TrimSpace(external.ProviderTransport)
				resumePromptDeliveryContract = executionSessionPromptDeliveryContract(agentType, e.agents())
				rec = newExecutionSessionRecord(sessionID, name, workspace, workDir, sub.ID, item.ID, "", execID, task, now)
				rec.AgentWorkDir = providerCWD
				rec.AgentType = agentType
				rec.AgentSessionID = providerID
				rec.ProviderSource = providerSource
				rec.ProviderTransport = providerTransport
				rec.PromptDeliveryContract = resumePromptDeliveryContract
				reg.Sessions[sessionID] = rec
			}
		case ExecutionStartFork:
			sourceID := strings.TrimSpace(opt.ForkSessionID)
			var source *ExecutionSessionRecord
			var sourceWorkspace string
			if opt.externalSession != nil {
				external := opt.externalSession
				sourceWorkspace = executionWorkspaceForAgentWorkDir(cfg.Runtime.DataDir, external.AgentWorkDir)
				source = &ExecutionSessionRecord{
					AgentType: external.AgentType, AgentWorkDir: external.AgentWorkDir,
					AgentSessionID: external.AgentSessionID, ProviderTransport: external.ProviderTransport,
					PromptDeliveryContract: executionSessionPromptDeliveryContract(external.AgentType, e.agents()),
				}
			} else {
				var err error
				sourceWorkspace, source, err = e.findExecutionSessionFrom(cfg, sourceID)
				if err != nil {
					return nil, err
				}
			}
			if filepath.Clean(sourceWorkspace) != filepath.Clean(workspace) {
				workspace = sourceWorkspace
				reg, err = loadExecutionRegistry(workspace)
				if err != nil {
					return nil, err
				}
				if opt.externalSession == nil {
					source = reg.Sessions[sourceID]
				}
			}
			if source == nil {
				return nil, fmt.Errorf("execution session %q disappeared while forking", sourceID)
			}
			if strings.TrimSpace(source.AgentSessionID) == "" {
				return nil, fmt.Errorf("execution session %q has no resumable agent session yet; wait for its first run to start and report a session id", sourceID)
			}
			if strings.TrimSpace(source.ProviderTransport) != "" && (source.AgentType != "codex" || source.Status == "running") {
				return nil, fmt.Errorf("execution session %q uses provider transport %q and cannot be forked while this source is active or has no native fork route", sourceID, source.ProviderTransport)
			}
			name = strings.TrimSpace(opt.Name)
			if name == "" {
				return nil, fmt.Errorf("--name is required when forking an execution session")
			}
			resumePromptDeliveryContract = source.PromptDeliveryContract
			sourceCWD = source.AgentWorkDir
			sourceConfigName = source.AgentConfigName
			agentType = source.AgentType
			if agentType == "" {
				agentType = legacySessionAgentType(source.AgentSessionID)
			}
			currentSourcePromptContract := executionSessionPromptDeliveryContract(agentType, e.agents())
			if resumePromptDeliveryContract != currentSourcePromptContract {
				return nil, incompatibleExecutionPromptContractError(sourceID)
			}
			resumeID, err = decodeExecutionProviderSessionID(agentType, resumePromptDeliveryContract, source.AgentSessionID)
			if err != nil {
				return nil, fmt.Errorf("execution session %q provider session id: %w", sourceID, err)
			}
			sessionID, err = generateExecutionSessionID(name, func(id string) bool { return reg.Sessions[id] != nil })
			if err != nil {
				return nil, err
			}
			workDir = ExecutionSessionWorkDir(workspace, sessionID)
			fork = true
			rec = newExecutionSessionRecord(sessionID, name, workspace, workDir, sub.ID, item.ID, sourceID, execID, task, now)
			reg.Sessions[sessionID] = rec
		case ExecutionStartNew, ExecutionStartAuto:
			name = strings.TrimSpace(opt.Name)
			if name == "" {
				if mode == ExecutionStartNew {
					return nil, fmt.Errorf("--name is required when creating an execution session")
				}
				name = autoExecutionName(task)
			}
			var err error
			sessionID, err = generateExecutionSessionID(name, func(id string) bool { return reg.Sessions[id] != nil })
			if err != nil {
				return nil, err
			}
			workDir = ExecutionSessionWorkDir(workspace, sessionID)
			rec = newExecutionSessionRecord(sessionID, name, workspace, workDir, sub.ID, item.ID, "", execID, task, now)
			reg.Sessions[sessionID] = rec
		default:
			return nil, fmt.Errorf("unsupported execution start mode %q", mode)
		}
	}

	if selectedAgent == nil && agentType != "" {
		chosen, err := e.selectExecutionAgentConfigFrom(cfg, sub, "", agentType, sourceCWD, sourceConfigName)
		if err != nil {
			return nil, err
		}
		selectedAgent = &chosen
	}
	if selectedAgent != nil {
		if sourceCWD != "" {
			selectedAgent.WorkDir = sourceCWD
		}
	}
	var agentCfg dingconfig.AgentConfig
	var agentWorkDir string
	if selectedAgent == nil {
		chosen, configErr := agentConfigFrom(cfg, sub, "execution", e.agents())
		if configErr != nil {
			return nil, configErr
		}
		selectedAgent = &chosen
	}
	agentCfg, agentWorkDir, err = e.executionAgentConfigForSessionWorkDir(sub, workDir, agentType, *selectedAgent)
	if err != nil {
		return nil, err
	}
	if mode == ExecutionStartExternal {
		providerCWD := canonicalExecutionCWD(opt.externalSession.AgentWorkDir)
		if canonicalExecutionCWD(agentWorkDir) != providerCWD {
			return nil, fmt.Errorf("external provider session cwd changed from %q to %q before adoption", providerCWD, agentWorkDir)
		}
	}
	currentPromptDeliveryContract := executionSessionPromptDeliveryContract(agentCfg.Type, e.agents())
	if resumeID != "" && resumePromptDeliveryContract != currentPromptDeliveryContract {
		if fork {
			return nil, incompatibleExecutionPromptContractError(opt.ForkSessionID)
		}
		// Resuming an existing named session should remain usable after an
		// prompt contract change, but its provider-side context is unsafe to
		// reuse. Start this run fresh and atomically cut the registry over to the
		// current contract before launching the process.
		resumeID = ""
		if rec != nil {
			rec.AgentSessionID = ""
			rec.ProviderSource = ""
			rec.ProviderTransport = ""
		}
		providerSource = ""
		providerTransport = ""
	} else if resumeID != "" && !fork {
		resumeID, err = decodeExecutionProviderSessionID(agentCfg.Type, currentPromptDeliveryContract, resumeID)
		if err != nil {
			return nil, fmt.Errorf("execution session %q provider session id: %w", sessionID, err)
		}
	}
	// Ordinary tasks have no wall-clock deadline; liveness is lease-based.
	deadlineAt := time.Time{}
	if rec != nil {
		rec.AgentWorkDir = agentWorkDir
		rec.AgentType = agentCfg.Type
		if rec.AgentConfigName == "" {
			if _, ok := cfg.Agents[opt.Agent]; ok && opt.Agent != "" {
				rec.AgentConfigName = opt.Agent
			} else if opt.Agent == "" && agentType == "" {
				if candidate, ok := cfg.Agents[sub.ExecutionAgent]; ok && candidate.Type == agentCfg.Type {
					rec.AgentConfigName = sub.ExecutionAgent
				}
			} else {
				rec.AgentConfigName = sourceConfigName
			}
			if rec.AgentConfigName == "" {
				rec.AgentConfigName = configuredExecutionAgentName(cfg.Agents, agentCfg.Type, agentWorkDir)
			}
		}
		rec.ProviderSource = providerSource
		rec.ProviderTransport = providerTransport
		rec.PromptDeliveryContract = currentPromptDeliveryContract
		for i := len(rec.Runs) - 1; i >= 0; i-- {
			if rec.Runs[i].ExecID == execID {
				rec.Runs[i].DeadlineAt = deadlineAt
				break
			}
		}
	}
	if reg != nil {
		if err := saveExecutionRegistry(reg); err != nil {
			return nil, err
		}
	}
	prompt := executionPromptForAgent(sub, item, task, agentWorkDir, workDir, agentCfg.Type, recentMessages, e.agents())
	prompt = e.executionInvocationHint(sessionID) + "\n\n" + prompt
	usageName := usageAgentName(cfg, sub, "execution")
	if opt.Agent != "" {
		usageName = opt.Agent
	}
	if rec != nil {
		usageName = rec.AgentConfigName
	}
	return &ExternalExecuteStart{
		usageAgentName: usageName, usageSubName: sub.Name,
		ItemID:                 item.ID,
		ExecID:                 execID,
		RunID:                  execID,
		SessionID:              sessionID,
		Name:                   name,
		Workspace:              workspace,
		AgentWorkDir:           agentWorkDir,
		Ephemeral:              ephemeral,
		Status:                 "started",
		Prompt:                 prompt,
		Agent:                  agentCfg,
		ResumeID:               resumeID,
		ProviderTransport:      providerTransport,
		ForkSession:            fork,
		PromptDeliveryContract: currentPromptDeliveryContract,
		DeadlineAt:             deadlineAt,
		SubscriptionID:         sub.ID,
		SourceType:             strings.TrimSpace(sub.Source.Type),
		SenderRef:              e.executionSenderRef(sub.ID, item),
	}, nil
}

func incompatibleExecutionPromptContractError(sessionID string) error {
	return fmt.Errorf("execution session %q uses an incompatible agent prompt contract; create a fresh session with `cc-stand execute --new --name \"...\" \"task\"`", strings.TrimSpace(sessionID))
}

func normalizeExecutionStartMode(opt ExecutionStartOptions) ExecutionStartMode {
	if opt.Ephemeral {
		return ExecutionStartEphemeral
	}
	if strings.TrimSpace(opt.ExternalSessionID) != "" {
		return ExecutionStartExternal
	}
	if opt.Mode != "" {
		return opt.Mode
	}
	if strings.TrimSpace(opt.ForkSessionID) != "" {
		return ExecutionStartFork
	}
	if strings.TrimSpace(opt.SessionID) != "" {
		return ExecutionStartExisting
	}
	return ExecutionStartAuto
}

func newExecutionSessionRecord(id, name, workspace, workDir, subID, itemID, forkedFrom, execID, task string, now time.Time) *ExecutionSessionRecord {
	return &ExecutionSessionRecord{
		ID:                     id,
		Name:                   name,
		Workspace:              workspace,
		WorkDir:                workDir,
		Status:                 "running",
		CurrentTask:            task,
		OriginSubscriptionID:   subID,
		OriginItemID:           itemID,
		LastUsedSubscriptionID: subID,
		LastUsedItemID:         itemID,
		ForkedFrom:             forkedFrom,
		CreatedAt:              now,
		UpdatedAt:              now,
		Runs:                   []ExecutionRun{newExecutionRun(execID, itemID, subID, task, now)},
	}
}

func newExecutionRun(execID, itemID, subID, task string, now time.Time) ExecutionRun {
	return ExecutionRun{
		ID:             execID,
		ExecID:         execID,
		ItemID:         itemID,
		SubscriptionID: subID,
		Task:           task,
		Status:         "running",
		StartedAt:      now,
	}
}

func (e *Engine) recordExecutionAgentSessionID(workspace, sessionID, execID, expectedPromptContract, agentSessionID string) error {
	if workspace == "" || sessionID == "" || execID == "" || agentSessionID == "" {
		return nil
	}
	e.executionRegistryMu.Lock()
	defer e.executionRegistryMu.Unlock()
	reg, err := loadExecutionRegistry(workspace)
	if err != nil {
		return err
	}
	rec := reg.Sessions[sessionID]
	if rec == nil {
		return nil
	}
	if rec.Status != "running" || rec.PromptDeliveryContract != expectedPromptContract {
		return nil
	}
	currentRun := false
	for i := len(rec.Runs) - 1; i >= 0; i-- {
		if rec.Runs[i].Status != "running" {
			continue
		}
		currentRun = rec.Runs[i].ExecID == execID
		break
	}
	if !currentRun {
		return nil
	}
	rec.AgentSessionID = encodeExecutionProviderSessionID(executionRecordAgentType(rec), rec.PromptDeliveryContract, agentSessionID)
	rec.UpdatedAt = time.Now()
	return saveExecutionRegistry(reg)
}

func (e *Engine) completeExecutionSessionRun(opts ExternalExecuteCompleteOptions, execID, result, errorMessage string) error {
	if opts.Ephemeral || opts.Workspace == "" || opts.SessionID == "" {
		return nil
	}
	e.executionRegistryMu.Lock()
	defer e.executionRegistryMu.Unlock()
	reg, err := loadExecutionRegistry(opts.Workspace)
	if err != nil {
		return err
	}
	rec := reg.Sessions[opts.SessionID]
	if rec == nil {
		return nil
	}
	runIndex := -1
	for i := range rec.Runs {
		if rec.Runs[i].ExecID == execID {
			runIndex = i
			break
		}
	}
	if runIndex < 0 || rec.Runs[runIndex].Status != "running" {
		return nil
	}
	// A delayed callback from an older run must not release a newer run's lease.
	// The active run is the most recently appended running entry.
	for i := len(rec.Runs) - 1; i >= 0; i-- {
		if rec.Runs[i].Status == "running" && rec.Runs[i].ExecID != execID {
			return nil
		}
		if rec.Runs[i].ExecID == execID {
			break
		}
	}
	now := time.Now()
	status := "idle"
	if errorMessage != "" {
		status = "failed"
	}
	summary := truncateExecutionSummary(result)
	if errorMessage != "" {
		summary = truncateExecutionSummary(errorMessage)
	}
	rec.Status = status
	rec.CurrentTask = ""
	if opts.AgentWorkDir != "" {
		rec.AgentWorkDir = opts.AgentWorkDir
	}
	rec.LastResultSummary = summary
	rec.Summary = "最近任务：" + latestExecutionTask(rec, execID) + "\n结果：" + summary
	rec.UpdatedAt = now
	if opts.AgentSessionID != "" && opts.PromptDeliveryContract == rec.PromptDeliveryContract {
		rec.AgentSessionID = encodeExecutionProviderSessionID(executionRecordAgentType(rec), rec.PromptDeliveryContract, opts.AgentSessionID)
	}
	rec.Runs[runIndex].Status = status
	rec.Runs[runIndex].FinishedAt = now
	rec.Runs[runIndex].ResultSummary = summary
	rec.Runs[runIndex].Error = errorMessage
	return saveExecutionRegistry(reg)
}

func (e *Engine) pauseExecutionSessionRun(opts ExternalExecuteCompleteOptions, execID, question string) error {
	if opts.Ephemeral || opts.Workspace == "" || opts.SessionID == "" {
		return nil
	}
	e.executionRegistryMu.Lock()
	defer e.executionRegistryMu.Unlock()
	reg, err := loadExecutionRegistry(opts.Workspace)
	if err != nil {
		return err
	}
	rec := reg.Sessions[opts.SessionID]
	if rec == nil {
		return nil
	}
	runIndex := -1
	for i := range rec.Runs {
		if rec.Runs[i].ExecID == execID {
			runIndex = i
			break
		}
	}
	if runIndex < 0 {
		return nil
	}
	if rec.Runs[runIndex].Status == "waiting_input" {
		return nil
	}
	if rec.Runs[runIndex].Status != "running" {
		return nil
	}
	for i := len(rec.Runs) - 1; i >= 0; i-- {
		if rec.Runs[i].Status == "running" && rec.Runs[i].ExecID != execID {
			return nil
		}
		if rec.Runs[i].ExecID == execID {
			break
		}
	}
	now := time.Now()
	summary := truncateExecutionSummary(question)
	rec.Status = "waiting_input"
	rec.LastResultSummary = summary
	rec.Summary = "最近任务：" + latestExecutionTask(rec, execID) + "\n等待输入：" + summary
	rec.UpdatedAt = now
	if opts.AgentWorkDir != "" {
		rec.AgentWorkDir = opts.AgentWorkDir
	}
	if opts.AgentSessionID != "" && opts.PromptDeliveryContract == rec.PromptDeliveryContract {
		rec.AgentSessionID = encodeExecutionProviderSessionID(executionRecordAgentType(rec), rec.PromptDeliveryContract, opts.AgentSessionID)
	}
	rec.Runs[runIndex].Status = "waiting_input"
	rec.Runs[runIndex].FinishedAt = now
	rec.Runs[runIndex].ResultSummary = summary
	rec.Runs[runIndex].Error = ""
	return saveExecutionRegistry(reg)
}

func (e *Engine) recoverInterruptedExecutionRuns(itemID, errorMessage string) ([]ExecResultEvent, error) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return nil, nil
	}
	workspaces := e.knownExecutionWorkspaces()
	e.executionRegistryMu.Lock()
	defer e.executionRegistryMu.Unlock()

	var recovered []ExecResultEvent
	for _, workspace := range workspaces {
		reg, err := loadExecutionRegistry(workspace)
		if err != nil {
			return nil, err
		}
		changed := false
		for _, rec := range reg.Sessions {
			for i := range rec.Runs {
				run := &rec.Runs[i]
				if run.ItemID != itemID || run.Status != "running" {
					continue
				}
				now := time.Now()
				run.Status = "failed"
				run.FinishedAt = now
				run.Error = errorMessage
				run.ResultSummary = truncateExecutionSummary(errorMessage)
				rec.Status = "failed"
				rec.CurrentTask = ""
				rec.LastResultSummary = run.ResultSummary
				rec.Summary = "最近任务：" + run.Task + "\n结果：" + run.ResultSummary
				rec.UpdatedAt = now
				changed = true
				recovered = append(recovered, ExecResultEvent{
					ExecID: run.ExecID, ItemID: itemID, SessionID: rec.ID,
					Name: rec.Name, Workspace: workspace, Error: errorMessage,
				})
			}
		}
		if changed {
			if err := saveExecutionRegistry(reg); err != nil {
				return nil, err
			}
		}
	}
	return recovered, nil
}

func (e *Engine) recoverWaitingInputExecutionRun(itemID, execID, question string) error {
	itemID = strings.TrimSpace(itemID)
	execID = strings.TrimSpace(execID)
	if itemID == "" || execID == "" {
		return nil
	}
	workspaces := e.knownExecutionWorkspaces()
	e.executionRegistryMu.Lock()
	defer e.executionRegistryMu.Unlock()
	for _, workspace := range workspaces {
		reg, err := loadExecutionRegistry(workspace)
		if err != nil {
			return err
		}
		changed := false
		for _, rec := range reg.Sessions {
			for i := range rec.Runs {
				run := &rec.Runs[i]
				if run.ItemID != itemID || run.ExecID != execID || run.Status != "running" {
					continue
				}
				now := time.Now()
				summary := truncateExecutionSummary(question)
				run.Status = "waiting_input"
				run.FinishedAt = now
				run.ResultSummary = summary
				run.Error = ""
				rec.Status = "waiting_input"
				rec.LastResultSummary = summary
				rec.Summary = "最近任务：" + run.Task + "\n等待输入：" + summary
				rec.UpdatedAt = now
				changed = true
			}
		}
		if changed {
			if err := saveExecutionRegistry(reg); err != nil {
				return err
			}
		}
	}
	return nil
}

func latestExecutionTask(rec *ExecutionSessionRecord, execID string) string {
	if rec == nil {
		return ""
	}
	for i := range rec.Runs {
		if rec.Runs[i].ExecID == execID {
			return rec.Runs[i].Task
		}
	}
	if rec.CurrentTask != "" {
		return rec.CurrentTask
	}
	if len(rec.Runs) > 0 {
		return rec.Runs[len(rec.Runs)-1].Task
	}
	return ""
}
