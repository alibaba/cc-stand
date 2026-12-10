package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

const codexDefaultModel = "gpt-5.5"
const codexSessionNameMaxRunes = 120

func normalizeCodexSessionName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	runes := []rune(name)
	if len(runes) > codexSessionNameMaxRunes {
		runes = runes[:codexSessionNameMaxRunes]
	}
	return string(runes)
}

// Agent drives Codex App Server over stdio. Output-only sessions use an isolated exec runner.
//
// Modes map to App Server approval/sandbox settings and output-only exec flags:
//   - "suggest":   default, no special flags (safe commands only)
//   - "auto-edit": --full-auto (sandbox-protected auto execution)
//   - "full-auto": --full-auto (sandbox-protected auto execution)
//   - "yolo":      --dangerously-bypass-approvals-and-sandbox
type Agent struct {
	workDir          string
	model            string
	reasoningEffort  string
	mode             string // "suggest" | "auto-edit" | "full-auto" | "yolo"
	appServerURL     string
	codexHome        string
	systemPrompt     string
	cliBin           string   // CLI binary name, default "codex"
	cliExtraArgs     []string // extra args parsed from cli_path after the binary
	providers        []agentruntime.ProviderConfig
	activeIdx        int // -1 = no provider set
	exposeInCodexApp bool
	configEnv        []string // env vars from [projects.agent.options.env] — persists across SetSessionEnv calls
	sessionEnv       []string
	mu               sync.RWMutex
}

func New(opts map[string]any) (agentruntime.Agent, error) {
	workDir, _ := opts["work_dir"].(string)
	if workDir == "" {
		workDir = "."
	}
	model, _ := opts["model"].(string)
	reasoningEffort, _ := opts["reasoning_effort"].(string)
	mode, _ := opts["mode"].(string)
	appServerURL, _ := opts["app_server_url"].(string)
	codexHome, _ := opts["codex_home"].(string)
	systemPrompt, _ := opts["system_prompt"].(string)
	exposeInCodexApp := true
	if expose, ok := opts["expose_in_codex_app"].(bool); ok {
		exposeInCodexApp = expose
	}
	mode = normalizeMode(mode)
	appServerURL = normalizeAppServerURL(appServerURL)

	// cli_path allows overriding the binary, e.g. "omx" or "omx --flag val"
	cliBin := "codex"
	var cliExtraArgs []string
	if cliPath, _ := opts["cli_path"].(string); strings.TrimSpace(cliPath) != "" {
		parts := strings.Fields(cliPath)
		cliBin = parts[0]
		if len(parts) > 1 {
			cliExtraArgs = parts[1:]
		}
	}

	if _, err := exec.LookPath(cliBin); err != nil {
		return nil, fmt.Errorf("codex: %q CLI not found in PATH, install with: npm install -g @openai/codex", cliBin)
	}

	// Parse project-level env from opts["env"] (set via [projects.agent.options.env] in config.toml).
	// Stored separately from runtime sessionEnv so SetSessionEnv calls cannot overwrite it.
	// MergeEnv semantics ensure these override any same-named keys inherited from os.Environ()
	// when the codex subprocess is spawned (e.g. user-scoped HTTPS_PROXY leaking into the agent).
	var configEnv []string
	if envMap, ok := opts["env"].(map[string]string); ok {
		for k, v := range envMap {
			configEnv = append(configEnv, k+"="+v)
		}
	} else if envMap, ok := opts["env"].(map[string]any); ok {
		for k, v := range envMap {
			if s, ok := v.(string); ok {
				configEnv = append(configEnv, k+"="+s)
			}
		}
	}

	return &Agent{
		workDir:          workDir,
		model:            normalizeCodexModel(model),
		reasoningEffort:  normalizeReasoningEffort(reasoningEffort),
		mode:             mode,
		appServerURL:     appServerURL,
		codexHome:        strings.TrimSpace(codexHome),
		systemPrompt:     strings.TrimSpace(systemPrompt),
		cliBin:           cliBin,
		cliExtraArgs:     cliExtraArgs,
		exposeInCodexApp: exposeInCodexApp,
		configEnv:        configEnv,
		activeIdx:        -1,
	}, nil
}

func normalizeAppServerURL(raw string) string {
	url := strings.TrimSpace(raw)
	if url == "" {
		return "stdio://"
	}
	if strings.EqualFold(url, "stdio") {
		return "stdio://"
	}
	return url
}

func normalizeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto-edit", "autoedit", "auto_edit", "edit":
		return "auto-edit"
	case "full-auto", "fullauto", "full_auto", "auto":
		return "full-auto"
	case "yolo", "bypass", "bypasspermissions", "dangerously-bypass":
		return "yolo"
	default:
		return "suggest"
	}
}

func normalizeReasoningEffort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ""
	case "low":
		return "low"
	case "medium", "med":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "x-high", "very-high":
		return "xhigh"
	default:
		return ""
	}
}

func normalizeCodexModel(raw string) string {
	model := strings.TrimSpace(raw)
	if model == "" {
		return ""
	}
	if strings.EqualFold(model, "default") {
		return codexDefaultModel
	}
	return model
}

func (a *Agent) Name() string { return "codex" }

func (*Agent) ExternalSessionDiscoveryEnabled() {}

var _ agentruntime.ExternalSessionDiscoverer = (*Agent)(nil)

func (a *Agent) SetWorkDir(dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.workDir = dir
	slog.Info("codex: work_dir changed", "work_dir", dir)
}

func (a *Agent) GetWorkDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.workDir
}

func (a *Agent) SetModel(model string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.model = normalizeCodexModel(model)
	slog.Info("codex: model changed", "model", model)
}

func (a *Agent) GetModel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return normalizeCodexModel(agentruntime.GetProviderModel(a.providers, a.activeIdx, a.model))
}

func (a *Agent) SetReasoningEffort(effort string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reasoningEffort = normalizeReasoningEffort(effort)
	slog.Info("codex: reasoning effort changed", "reasoning_effort", a.reasoningEffort)
}

func (a *Agent) GetReasoningEffort() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reasoningEffort
}

func (a *Agent) AvailableReasoningEfforts() []string {
	return []string{"low", "medium", "high", "xhigh"}
}

func (a *Agent) configuredModels() []agentruntime.ModelOption {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return agentruntime.GetProviderModels(a.providers, a.activeIdx)
}

func (a *Agent) AvailableModels(ctx context.Context) []agentruntime.ModelOption {
	if models := a.configuredModels(); len(models) > 0 {
		return models
	}
	if models := a.fetchModelsFromAPI(ctx); len(models) > 0 {
		return models
	}
	if models := readCodexCachedModels(); len(models) > 0 {
		return models
	}
	return []agentruntime.ModelOption{
		{Name: codexDefaultModel, Desc: "GPT-5.5"},
		{Name: "gpt-5.4", Desc: "GPT-5.4"},
		{Name: "gpt-5.4-mini", Desc: "GPT-5.4 Mini"},
		{Name: "gpt-5.3-codex-spark", Desc: "GPT-5.3 Codex Spark"},
		{Name: "o4-mini", Desc: "O4 Mini (fast reasoning)"},
		{Name: "o3", Desc: "O3 (most capable reasoning)"},
	}
}

var openaiChatModels = map[string]bool{
	"gpt-5.5": true, "gpt-5.4": true, "gpt-5.4-mini": true, "gpt-5.3-codex-spark": true,
	"o4-mini": true, "o3": true, "o3-mini": true, "o1": true, "o1-mini": true,
	"gpt-4.1": true, "gpt-4.1-mini": true, "gpt-4.1-nano": true,
	"gpt-4o": true, "gpt-4o-mini": true,
	"codex-mini-latest": true,
}

func (a *Agent) fetchModelsFromAPI(ctx context.Context) []agentruntime.ModelOption {
	a.mu.Lock()
	apiKey := ""
	baseURL := ""
	if a.activeIdx >= 0 && a.activeIdx < len(a.providers) {
		apiKey = a.providers[a.activeIdx].APIKey
		baseURL = a.providers[a.activeIdx].BaseURL
	}
	a.mu.Unlock()

	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
	}
	if apiKey == "" {
		return nil
	}
	if baseURL == "" {
		baseURL = os.Getenv("OPENAI_BASE_URL")
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com"
	}
	baseURL = strings.TrimRight(baseURL, "/")

	req, err := http.NewRequestWithContext(ctx, "GET", baseURL+"/v1/models", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		slog.Debug("codex: failed to fetch models", "error", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}

	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil
	}

	var models []agentruntime.ModelOption
	for _, m := range result.Data {
		if openaiChatModels[m.ID] {
			models = append(models, agentruntime.ModelOption{Name: m.ID})
		}
	}
	sort.Slice(models, func(i, j int) bool { return models[i].Name < models[j].Name })
	return models
}

func readCodexCachedModels() []agentruntime.ModelOption {
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		codexHome = filepath.Join(home, ".codex")
	}
	path := filepath.Join(codexHome, "models_cache.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var payload struct {
		Models []struct {
			Slug           string `json:"slug"`
			DisplayName    string `json:"display_name"`
			Description    string `json:"description"`
			Visibility     string `json:"visibility"`
			SupportedInAPI bool   `json:"supported_in_api"`
		} `json:"models"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		return nil
	}

	var models []agentruntime.ModelOption
	seen := make(map[string]struct{}, len(payload.Models))
	for _, m := range payload.Models {
		name := strings.TrimSpace(m.Slug)
		if name == "" {
			name = strings.TrimSpace(m.DisplayName)
		}
		if name == "" {
			continue
		}
		if m.Visibility != "" && m.Visibility != "list" {
			continue
		}
		if !m.SupportedInAPI {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		models = append(models, agentruntime.ModelOption{
			Name: name,
			Desc: strings.TrimSpace(m.Description),
		})
	}
	return models
}

func (a *Agent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionEnv = env
}

func (*Agent) SessionEnvIsStartBound() {}

type sessionStartConfig struct {
	mode, model, reasoningEffort, appServerURL         string
	codexHome, systemPrompt, cliBin, workDir           string
	cliExtraArgs, extraEnv                             []string
	baseURL, providerName, providerAPIKey, providerAPI string
	providerHeaders                                    map[string]string
	exposeInCodexApp                                   bool
}

func (a *Agent) sessionStartConfig() sessionStartConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg := sessionStartConfig{
		mode:             a.mode,
		model:            a.model,
		reasoningEffort:  a.reasoningEffort,
		appServerURL:     a.appServerURL,
		codexHome:        a.codexHome,
		systemPrompt:     a.systemPrompt,
		cliBin:           a.cliBin,
		cliExtraArgs:     append([]string(nil), a.cliExtraArgs...),
		workDir:          a.workDir,
		exposeInCodexApp: a.exposeInCodexApp,
	}
	// Order matters for MergeEnv override semantics (later wins):
	//   1. configEnv — static env from [projects.agent.options.env]
	//   2. providerEnv — per-provider keys (OPENAI_API_KEY etc.)
	//   3. sessionEnv — runtime overrides from /env or admin actions
	cfg.extraEnv = append([]string(nil), a.configEnv...)
	cfg.extraEnv = append(cfg.extraEnv, a.providerEnvLocked()...)
	cfg.extraEnv = append(cfg.extraEnv, a.sessionEnv...)
	if a.activeIdx >= 0 && a.activeIdx < len(a.providers) {
		if m := a.providers[a.activeIdx].Model; m != "" {
			cfg.model = m
		}
		cfg.baseURL = a.providers[a.activeIdx].BaseURL
	}
	cfg.model = normalizeCodexModel(cfg.model)
	cfg.providerName, cfg.providerAPIKey, cfg.providerAPI, cfg.providerHeaders = a.activeProviderCodexConfig()
	return cfg
}

func prepareSessionProvider(cfg sessionStartConfig) {
	if cfg.providerName != "" {
		if err := ensureCodexProviderConfig(cfg.codexHome, cfg.providerName, cfg.baseURL, cfg.providerAPI, cfg.providerHeaders); err != nil {
			slog.Warn("codex: failed to write provider config", "provider", cfg.providerName, "error", err)
		}
		if err := ensureCodexAuth(cfg.codexHome, cfg.providerAPIKey); err != nil {
			slog.Warn("codex: failed to write auth.json", "provider", cfg.providerName, "error", err)
		}
	}
}

func (a *Agent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	cfg := a.sessionStartConfig()
	prepareSessionProvider(cfg)

	// Legacy options.backend is intentionally ignored: ordinary sessions have
	// one transport. Do not silently replay failed app-server turns through exec.
	session, err := newAppServerSession(ctx, cfg.appServerURL, cfg.cliBin, cfg.cliExtraArgs, cfg.workDir, cfg.model, cfg.reasoningEffort, cfg.mode, sessionID, cfg.baseURL, cfg.providerName, cfg.systemPrompt, cfg.extraEnv, cfg.codexHome)
	if err != nil {
		return nil, err
	}
	session.suppressSessionName = !cfg.exposeInCodexApp
	return session, nil
}

func (a *Agent) ForkSession(ctx context.Context, sourceID string) (agentruntime.AgentSession, error) {
	if strings.TrimSpace(sourceID) == "" {
		return nil, fmt.Errorf("codex: fork source thread id is required")
	}
	cfg := a.sessionStartConfig()
	prepareSessionProvider(cfg)
	session, err := newAppServerSession(ctx, cfg.appServerURL, cfg.cliBin, cfg.cliExtraArgs, cfg.workDir, cfg.model, cfg.reasoningEffort, cfg.mode, "", cfg.baseURL, cfg.providerName, cfg.systemPrompt, cfg.extraEnv, cfg.codexHome, sourceID)
	if err != nil {
		return nil, err
	}
	session.suppressSessionName = !cfg.exposeInCodexApp
	return session, nil
}

// StartExternalSession continues a provider session through the owner-aware
// transport returned by ListSessions. In particular, a Desktop-owned thread
// must go through Desktop IPC instead of opening a competing App Server writer.
func (a *Agent) StartExternalSession(ctx context.Context, sessionID, transport string) (agentruntime.AgentSession, error) {
	if strings.TrimSpace(transport) != codexDesktopIPCTransport {
		return nil, fmt.Errorf("codex: unsupported external session transport %q", transport)
	}
	cfg := a.sessionStartConfig()
	session, ipcErr := newCodexDesktopIPCSession(ctx, cfg.workDir, sessionID, cfg.codexHome)
	if ipcErr == nil {
		return session, nil
	}

	// A Desktop-owned thread can outlive Desktop ownership in cc-stand's
	// registry. Falling back is safe only after the provider's actual OS writer
	// lock has been released; otherwise a normal resume would create a competing
	// writer. This also lets an adopted Desktop task continue after Desktop exits
	// without rewriting adapter-owned transport metadata in bridge.
	held, lockErr := codexThreadWriterLockHeld(cfg.codexHome, sessionID)
	if lockErr != nil {
		return nil, fmt.Errorf("codex: Desktop IPC continuation failed (%v) and writer ownership could not be verified: %w", ipcErr, lockErr)
	}
	if held {
		return nil, fmt.Errorf("codex: Desktop IPC continuation failed while the thread writer is still active: %w", ipcErr)
	}
	slog.Debug("codex: Desktop owner released thread; using default resume transport", "session_id", sessionID, "error", ipcErr)
	return a.StartSession(ctx, sessionID)
}

var _ agentruntime.ExternalSessionStarter = (*Agent)(nil)

const codexOutputOnlySchema = `{
  "type": "object",
  "properties": {
    "files": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "path": {"type": "string"},
          "content": {"type": "string"}
        },
        "required": ["path", "content"],
        "additionalProperties": false
      }
    },
    "report": {"type": "string", "minLength": 1}
  },
  "required": ["files", "report"],
  "additionalProperties": false
}`

// StartToollessSession creates an isolated, ephemeral Codex exec session. The
// adapter disables every built-in tool surface exposed by the bundled CLI,
// disables web search and inherited shell environment, and requires structured
// output. The memory caller separately rejects any observed tool-use event.
func (a *Agent) StartToollessSession(ctx context.Context) (agentruntime.AgentSession, error) {
	return a.StartToollessSessionWithSchema(ctx, codexOutputOnlySchema)
}

// StartToollessSessionWithSchema keeps Codex output-only while allowing the
// caller to bind its own typed protocol (for example Mission proposals rather
// than the memory files/report envelope).
func (a *Agent) StartToollessSessionWithSchema(ctx context.Context, schema string) (agentruntime.AgentSession, error) {
	if strings.TrimSpace(schema) == "" {
		return nil, errors.New("codex: output-only schema is required")
	}
	workDir, err := os.MkdirTemp("", "cc-stand-codex-output-only-")
	if err != nil {
		return nil, fmt.Errorf("codex: create output-only work dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(workDir) }
	schemaPath := filepath.Join(workDir, "output-schema.json")
	if err := os.WriteFile(schemaPath, []byte(schema), 0o600); err != nil {
		cleanup()
		return nil, fmt.Errorf("codex: write output schema: %w", err)
	}

	cfg := a.sessionStartConfig()
	prepareSessionProvider(cfg)
	if cfg.codexHome != "" {
		cfg.extraEnv = append(cfg.extraEnv, "CODEX_HOME="+cfg.codexHome)
	}
	sess, err := newCodexSession(ctx, cfg.cliBin, cfg.cliExtraArgs, workDir, cfg.model, cfg.reasoningEffort, cfg.mode, "", cfg.baseURL, cfg.extraEnv, cfg.providerName)
	if err != nil {
		cleanup()
		return nil, err
	}
	cs := sess
	cs.developerInstructions = cfg.systemPrompt
	cs.workDir = workDir
	cs.outputOnly = true
	cs.outputSchemaPath = schemaPath
	cs.cleanupDir = workDir
	return cs, nil
}

var _ agentruntime.ToollessSessionStarter = (*Agent)(nil)
var _ agentruntime.StructuredToollessSessionStarter = (*Agent)(nil)

func (a *Agent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	cfg := a.sessionStartConfig()
	base, err := listCodexAppServerSessions(ctx, cfg)
	if err != nil {
		slog.Debug("codex: app-server thread/list unavailable; falling back to transcript scan", "error", err)
		// Transcript scanning is deliberately read-only. It cannot prove live
		// status, so every fallback row remains status=unknown. The writer-lock
		// guard still prevents an unknown live TUI/Desktop owner from becoming
		// resumable merely because App Server discovery failed.
		base, err = listCodexSessions(cfg.workDir, cfg.codexHome, false)
		if err != nil {
			return nil, err
		}
		guardCodexSessionWriterOwnership(base, cfg.codexHome)
	}
	desktopCtx, cancelDesktop := context.WithTimeout(ctx, 6*time.Second)
	desktop, desktopErr := listCodexDesktopSessions(desktopCtx, cfg.workDir, cfg.codexHome, base)
	cancelDesktop()
	if desktopErr != nil {
		slog.Debug("codex: Desktop IPC session overlay unavailable", "error", desktopErr)
		return base, nil
	}
	return mergeCodexDesktopSessions(base, desktop), nil
}

func (a *Agent) GetSessionHistory(_ context.Context, sessionID string, limit int) ([]agentruntime.HistoryEntry, error) {
	a.mu.RLock()
	codexHome := a.codexHome
	a.mu.RUnlock()
	return getSessionHistory(sessionID, codexHome, limit)
}

func (a *Agent) DeleteSession(_ context.Context, sessionID string) error {
	a.mu.RLock()
	codexHome := a.codexHome
	a.mu.RUnlock()
	path := findSessionFile(sessionID, codexHome)
	if path == "" {
		return fmt.Errorf("session file not found: %s", sessionID)
	}
	return os.Remove(path)
}

func (a *Agent) Stop() error { return nil }

// SetMode changes the approval mode for future sessions.
func (a *Agent) SetMode(mode string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mode = normalizeMode(mode)
	slog.Info("codex: approval mode changed", "mode", a.mode)
}

func (a *Agent) GetMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mode
}

// ── SkillProvider implementation ──────────────────────────────

func (a *Agent) SkillDirs() []string {
	a.mu.RLock()
	workDir := a.workDir
	codexHome := a.codexHome
	a.mu.RUnlock()
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		absDir = workDir
	}
	return codexSkillDirs(absDir, codexHome)
}

// ── ContextCompressor implementation ──────────────────────────

// CompressCommand returns "" because Codex native slash commands (/compact, /clear)
// are not reliably executed in exec/resume mode — they may be treated as plain text.
// See: https://cc-stand/issues/378
func (a *Agent) CompressCommand() string { return "" }

// ── SessionRotatable implementation ──────────────────────────

// RotateOnContextPressure opts codex into harness-side session rotation.
// Because Codex has no reliable native /compact in exec/resume mode (see
// CompressCommand above), the accumulating thread will eventually exceed the
// model's context window; harnesses (e.g. cc-stand's bridge.Engine) need
// permission to Close the current session and start a fresh thread when the
// reported input tokens approach the window. This is deliberately a separate
// opt-in from ContextCompressor so that any future change to CompressCommand
// does not implicitly disable rotation in downstream harnesses.
func (a *Agent) RotateOnContextPressure() bool { return true }

// RotateThresholdPct recommends 75 %. Empirically derived: cc-stand
// observed a long-running Codex proxy session under exec/resume drift up
// to InputTokens ≈ 115 % of the reported ContextWindow before every
// subsequent turn started failing upstream with InvalidParameter. Rotating
// at 75 % leaves 25 % head-room for (a) codex's own token-count lag versus
// actual OpenAI payload size (~10–15 pp), (b) the current turn's incoming
// user prompt, and (c) the agent's own reasoning + tool output before it
// gets appended to the thread. If a future harness has different tolerance
// or knows better, it can override via its own default when this method
// returns 0.
func (a *Agent) RotateThresholdPct() int { return 75 }

func codexSkillDirs(workDir, explicitCodexHome string) []string {
	homeDir, _ := os.UserHomeDir()
	codexHome := strings.TrimSpace(explicitCodexHome)
	if codexHome == "" {
		codexHome = strings.TrimSpace(os.Getenv("CODEX_HOME"))
	}
	if codexHome == "" && homeDir != "" {
		codexHome = filepath.Join(homeDir, ".codex")
	}

	projectDirs := walkUpCodexProjectSkillDirs(workDir, homeDir)
	userDirs := make([]string, 0, 2)
	if codexHome != "" {
		userDirs = append(userDirs, filepath.Join(codexHome, "skills"))
	}
	if homeDir != "" {
		userDirs = append(userDirs, filepath.Join(homeDir, ".agents", "skills"))
	}
	return uniqueCodexSkillDirs(append(projectDirs, userDirs...))
}

func walkUpCodexProjectSkillDirs(workDir, homeDir string) []string {
	current := filepath.Clean(workDir)
	homeDir = filepath.Clean(homeDir)
	stopAt := findCodexProjectRoot(current)

	var dirs []string
	for {
		if homeDir != "" && sameCodexPath(current, homeDir) {
			break
		}
		dirs = append(dirs,
			filepath.Join(current, ".agents", "skills"),
			filepath.Join(current, ".codex", "skills"),
		)
		if stopAt != "" && sameCodexPath(current, stopAt) {
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return uniqueCodexSkillDirs(dirs)
}

func findCodexProjectRoot(start string) string {
	current := filepath.Clean(start)
	for {
		for _, marker := range []string{".git", ".jj"} {
			if _, err := os.Stat(filepath.Join(current, marker)); err == nil {
				return current
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			return ""
		}
		current = parent
	}
}

func sameCodexPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func uniqueCodexSkillDirs(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		clean := filepath.Clean(path)
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

// ── MemoryFileProvider implementation ─────────────────────────

func (a *Agent) ProjectMemoryFile() string {
	absDir, err := filepath.Abs(a.workDir)
	if err != nil {
		absDir = a.workDir
	}
	return filepath.Join(absDir, "AGENTS.md")
}

func (a *Agent) GlobalMemoryFile() string {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(homeDir, ".codex")
	}
	return filepath.Join(codexHome, "AGENTS.md")
}

// ── ProviderSwitcher implementation ──────────────────────────

func (a *Agent) SetProviders(providers []agentruntime.ProviderConfig) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.providers = providers
}

func (a *Agent) SetActiveProvider(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if name == "" {
		a.activeIdx = -1
		slog.Info("codex: provider cleared")
		return true
	}
	for i, p := range a.providers {
		if p.Name == name {
			a.activeIdx = i
			slog.Info("codex: provider switched", "provider", name)
			return true
		}
	}
	return false
}

func (a *Agent) GetActiveProvider() *agentruntime.ProviderConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activeIdx < 0 || a.activeIdx >= len(a.providers) {
		return nil
	}
	p := a.providers[a.activeIdx]
	return &p
}

func (a *Agent) ListProviders() []agentruntime.ProviderConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	result := make([]agentruntime.ProviderConfig, len(a.providers))
	copy(result, a.providers)
	return result
}

func (a *Agent) providerEnvLocked() []string {
	if a.activeIdx < 0 || a.activeIdx >= len(a.providers) {
		return nil
	}
	p := a.providers[a.activeIdx]
	var env []string
	if p.APIKey != "" {
		env = append(env, "OPENAI_API_KEY="+p.APIKey)
	}
	if p.BaseURL != "" {
		env = append(env, "OPENAI_BASE_URL="+p.BaseURL)
	}
	for k, v := range p.Env {
		env = append(env, k+"="+v)
	}
	return env
}

// activeProviderCodexConfig returns Codex-specific config for the active provider.
// Returns non-empty name when the provider has codex config (wire_api, headers)
// OR when it has a BaseURL (third-party provider needing auth.json).
func (a *Agent) activeProviderCodexConfig() (name string, apiKey string, wireAPI string, headers map[string]string) {
	if a.activeIdx < 0 || a.activeIdx >= len(a.providers) {
		return
	}
	p := a.providers[a.activeIdx]
	hasCodexConfig := p.CodexWireAPI != "" || len(p.CodexHTTPHeaders) > 0
	isThirdParty := p.BaseURL != "" && p.APIKey != ""
	if !hasCodexConfig && !isThirdParty {
		return
	}
	return p.Name, p.APIKey, p.CodexWireAPI, p.CodexHTTPHeaders
}

func (a *Agent) PermissionModes() []agentruntime.PermissionModeInfo {
	return []agentruntime.PermissionModeInfo{
		{Key: "suggest", Name: "Suggest", NameZh: "建议", Desc: "Ask permission for every tool call", DescZh: "每次工具调用都需确认"},
		{Key: "auto-edit", Name: "Auto Edit", NameZh: "自动编辑", Desc: "Auto-approve file edits, ask for shell commands", DescZh: "自动允许文件编辑，Shell 命令需确认"},
		{Key: "full-auto", Name: "Full Auto", NameZh: "全自动", Desc: "Auto-approve with workspace sandbox", DescZh: "自动通过（工作区沙箱）"},
		{Key: "yolo", Name: "YOLO", NameZh: "YOLO 模式", Desc: "Bypass all approvals and sandbox", DescZh: "跳过所有审批和沙箱"},
	}
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return agentruntime.Definition{Type: "codex", DisplayName: "Codex", New: New,
		Prompt: agentruntime.PromptDelivery{SystemPrompt: true, Contract: "", ExecutionContract: ""}}
}
