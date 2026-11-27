package qoder

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"cc-stand/agent/acpsession"
	"cc-stand/agent/runtime"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

// Agent drives Qoder CLI exclusively through its ACP stdio server.
type Agent struct {
	workDir      string
	model        string
	mode         string // "default" | "yolo"
	systemPrompt string // 通过 --append-system-prompt 注入，承载 cc-stand 协议/身份/工具说明
	sessionEnv   []string
	mu           sync.Mutex
}

func New(opts map[string]any) (agentruntime.Agent, error) {
	workDir, _ := opts["work_dir"].(string)
	if workDir == "" {
		workDir = "."
	}
	model, _ := opts["model"].(string)
	mode, _ := opts["mode"].(string)
	mode = normalizeMode(mode)
	systemPrompt, _ := opts["system_prompt"].(string)

	if _, err := exec.LookPath("qodercli"); err != nil {
		return nil, fmt.Errorf("qoder: 'qodercli' not found in PATH, install with: curl -fsSL https://qoder.com/install | bash")
	}

	return &Agent{
		workDir:      workDir,
		model:        model,
		mode:         mode,
		systemPrompt: systemPrompt,
	}, nil
}

func normalizeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	// "bypassPermissions" 是 cc-stand 配置里的标准值，必须识别——
	// 否则 qoder 退回 default 模式，Bash 工具在 -q 非交互下被拒，agent 无法
	// 执行 cc-stand reply/execute/ignore。
	case "yolo", "bypass", "bypasspermissions", "dangerously-skip-permissions":
		return "yolo"
	default:
		return "default"
	}
}

func canonicalQoderWorkDir(raw string) (string, error) {
	return acpsession.CanonicalWorkDir(raw)
}

func (a *Agent) Name() string           { return "qoder" }
func (a *Agent) CLIBinaryName() string  { return "qodercli" }
func (a *Agent) CLIDisplayName() string { return "Qoder" }

func (*Agent) ExternalSessionDiscoveryEnabled() {}

var _ agentruntime.ExternalSessionDiscoverer = (*Agent)(nil)

func (a *Agent) SetWorkDir(dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.workDir = dir
	slog.Info("qoder: work_dir changed", "work_dir", dir)
}

func (a *Agent) GetWorkDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.workDir
}

func (a *Agent) SetModel(model string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.model = model
	slog.Info("qoder: model changed", "model", model)
}

func (a *Agent) GetModel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.model
}

func (a *Agent) AvailableModels(_ context.Context) []agentruntime.ModelOption {
	return []agentruntime.ModelOption{
		{Name: "auto", Desc: "Auto (recommended)"},
		{Name: "ultimate", Desc: "Ultimate (most capable)"},
		{Name: "performance", Desc: "Performance (balanced)"},
		{Name: "efficient", Desc: "Efficient (fast)"},
		{Name: "lite", Desc: "Lite (lightweight)"},
	}
}

func (a *Agent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionEnv = env
}

func (*Agent) SessionEnvIsStartBound() {}

func (a *Agent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	a.mu.Lock()
	mode := a.mode
	model := a.model
	workDir := a.workDir
	systemPrompt := a.systemPrompt
	extraEnv := append([]string{}, a.sessionEnv...)
	a.mu.Unlock()

	return newQoderSession(ctx, workDir, model, mode, sessionID, systemPrompt, extraEnv)
}

func (a *Agent) ForkSession(ctx context.Context, sourceID string) (agentruntime.AgentSession, error) {
	a.mu.Lock()
	cfg := qoderACPConfig{
		workDir: a.workDir, model: a.model, mode: a.mode,
		systemPrompt: a.systemPrompt, extraEnv: append([]string(nil), a.sessionEnv...),
	}
	a.mu.Unlock()
	session, err := acpsession.NewForkSession(ctx, cfg.shared(false), sourceID)
	if err != nil {
		return nil, err
	}
	return &qoderSession{Session: session}, nil
}

func (a *Agent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	a.mu.Lock()
	cfg := qoderACPConfig{
		workDir: a.workDir, model: a.model, mode: a.mode,
		systemPrompt: a.systemPrompt, extraEnv: append([]string(nil), a.sessionEnv...),
	}
	a.mu.Unlock()
	return listQoderACPSessions(ctx, cfg)
}

func (a *Agent) Stop() error { return nil }

// ── ModeSwitcher ─────────────────────────────────────────────

func (a *Agent) SetMode(mode string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mode = normalizeMode(mode)
	slog.Info("qoder: mode changed", "mode", a.mode)
}

func (a *Agent) GetMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mode
}

func (a *Agent) PermissionModes() []agentruntime.PermissionModeInfo {
	return []agentruntime.PermissionModeInfo{
		{Key: "default", Name: "Default", NameZh: "默认", Desc: "Standard permissions", DescZh: "标准权限模式"},
		{Key: "yolo", Name: "YOLO", NameZh: "全自动", Desc: "Skip all permission checks", DescZh: "跳过所有权限检查"},
	}
}

// ── SkillProvider ────────────────────────────────────────────

func (a *Agent) SkillDirs() []string {
	workDir := a.GetWorkDir()
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		absDir = workDir
	}
	dirs := []string{filepath.Join(absDir, ".claude", "skills")}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".claude", "skills"))
	}
	return dirs
}

// ── ContextCompressor ────────────────────────────────────────

func (a *Agent) CompressCommand() string { return "/compact" }

// ── MemoryFileProvider ───────────────────────────────────────

func (a *Agent) ProjectMemoryFile() string {
	workDir := a.GetWorkDir()
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		absDir = workDir
	}
	return filepath.Join(absDir, "AGENTS.md")
}

func (a *Agent) GlobalMemoryFile() string {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(homeDir, ".qoder", "AGENTS.md")
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return agentruntime.Definition{Type: "qoder", DisplayName: "Qoder", New: New,
		Prompt: agentruntime.PromptDelivery{SystemPrompt: true, Contract: "", ExecutionContract: ""}}
}
