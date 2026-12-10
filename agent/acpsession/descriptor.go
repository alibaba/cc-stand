package acpsession

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/cliresolve"
)

// ModelDeliveryMode controls whether model selection is passed on the CLI
// command line or sent over ACP after opening a session.
type ModelDeliveryMode string

const (
	ModelViaSessionRPC ModelDeliveryMode = "session_rpc"
	ModelViaCLI        ModelDeliveryMode = "cli"
)

// SessionLaunchParams carries the normalized per-session parameters passed to
// Descriptor.BuildArgs.
type SessionLaunchParams struct {
	WorkDir      string
	Model        string
	Mode         string
	SystemPrompt string
	Name         string
}

// Descriptor declaratively defines an ACP-backed CLI agent on top of acpsession,
// eliminating per-CLI boilerplate for new stdio ACP runtimes.
type Descriptor struct {
	ID               string
	DisplayName      string
	DefaultBinary    string
	BinOptionKeys    []string
	InstallHint      string
	Contract         string
	ModelDelivery    ModelDeliveryMode
	ModelConfigID    string
	ProbeACPModels   bool
	Models           []agentruntime.ModelOption
	ProjectSkillsDir string
	UserSkillsDir    string
	ProjectMemoryRel string
	GlobalMemoryRel  string
	CompressCmd      string
	ClientMeta       map[string]any
	BuildArgs        func(params SessionLaunchParams) []string
}

// NormalizeMode maps cc-stand permission mode strings onto ACP session modes.
func NormalizeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yolo", "bypass", "bypasspermissions", "dangerously-skip-permissions", "auto", "force":
		return "yolo"
	default:
		return "default"
	}
}

// DescriptorAgent implements agentruntime.Agent for a declarative ACP Descriptor.
type DescriptorAgent struct {
	desc         Descriptor
	binPath      string
	workDir      string
	model        string
	mode         string
	systemPrompt string
	sessionEnv   []string
	mu           sync.Mutex
}

// NewDescriptorAgent constructs a DescriptorAgent after resolving its CLI executable.
func NewDescriptorAgent(desc Descriptor, opts map[string]any) (*DescriptorAgent, error) {
	workDir := "."
	if opts != nil {
		if raw, _ := opts["work_dir"].(string); strings.TrimSpace(raw) != "" {
			workDir = raw
		}
	}
	var model, rawMode, systemPrompt string
	if opts != nil {
		model, _ = opts["model"].(string)
		rawMode, _ = opts["mode"].(string)
		systemPrompt, _ = opts["system_prompt"].(string)
	}
	keys := append([]string(nil), desc.BinOptionKeys...)
	keys = append(keys, desc.ID+"_bin", "bin_path", "cmd")
	binPath, err := cliresolve.ResolveFromOptions(opts, desc.DefaultBinary, keys...)
	if err != nil {
		if desc.InstallHint != "" {
			return nil, fmt.Errorf("%s: %w (%s)", desc.ID, err, desc.InstallHint)
		}
		return nil, fmt.Errorf("%s: %w", desc.ID, err)
	}
	return &DescriptorAgent{
		desc:         desc,
		binPath:      binPath,
		workDir:      workDir,
		model:        model,
		mode:         NormalizeMode(rawMode),
		systemPrompt: systemPrompt,
	}, nil
}

// Definition builds an agentruntime.Definition from a declarative ACP Descriptor.
func Definition(desc Descriptor) agentruntime.Definition {
	contract := desc.Contract
	if contract == "" {
		contract = desc.ID + "/acp-bridge-prompt/v1"
	}
	return agentruntime.Definition{
		Type:        desc.ID,
		DisplayName: desc.DisplayName,
		New: func(opts map[string]any) (agentruntime.Agent, error) {
			return NewDescriptorAgent(desc, opts)
		},
		Prompt: agentruntime.PromptDelivery{
			SystemPrompt: true,
			Contract:     contract,
		},
	}
}

func (a *DescriptorAgent) Name() string           { return a.desc.ID }
func (a *DescriptorAgent) CLIBinaryName() string  { return a.desc.DefaultBinary }
func (a *DescriptorAgent) CLIDisplayName() string { return a.desc.DisplayName }
func (a *DescriptorAgent) ResolvedBinary() string { return a.binPath }
func (*DescriptorAgent) SessionEnvIsStartBound()  {}

func (a *DescriptorAgent) SetWorkDir(dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.workDir = dir
	slog.Info("acp agent: work_dir changed", "agent", a.desc.ID, "work_dir", dir)
}

func (a *DescriptorAgent) GetWorkDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.workDir
}

func (a *DescriptorAgent) SetModel(model string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.model = model
	slog.Info("acp agent: model changed", "agent", a.desc.ID, "model", model)
}

func (a *DescriptorAgent) GetModel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.model
}

func (a *DescriptorAgent) AvailableModels(ctx context.Context) []agentruntime.ModelOption {
	if a.desc.ProbeACPModels {
		if models, err := ListModelOptions(ctx, a.sessionConfig(true)); err == nil && len(models) > 0 {
			return models
		} else if err != nil {
			slog.Warn("acp agent: model probe failed", "agent", a.desc.ID, "error", PublicModelDiscoveryError(err))
		}
	}
	if len(a.desc.Models) == 0 {
		return nil
	}
	return append([]agentruntime.ModelOption(nil), a.desc.Models...)
}

func (a *DescriptorAgent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionEnv = append([]string(nil), env...)
}

func (a *DescriptorAgent) sessionConfig(discovery bool) Config {
	a.mu.Lock()
	binPath := a.binPath
	workDir := a.workDir
	model := strings.TrimSpace(a.model)
	mode := a.mode
	systemPrompt := a.systemPrompt
	extraEnv := append([]string(nil), a.sessionEnv...)
	a.mu.Unlock()

	if discovery {
		model, systemPrompt, mode = "", "", "default"
	}

	rpcModel := ""
	if a.desc.ModelDelivery != ModelViaCLI && model != "" && model != "auto" {
		rpcModel = model
	}

	return Config{
		Command:       binPath,
		WorkDir:       workDir,
		Env:           agentruntime.MergeEnv(os.Environ(), extraEnv),
		Mode:          mode,
		SystemPrompt:  systemPrompt,
		Model:         rpcModel,
		ModelConfigID: a.desc.ModelConfigID,
		ClientMeta:    maps.Clone(a.desc.ClientMeta),
		Args: func(cwd, name string) []string {
			if a.desc.BuildArgs == nil {
				return []string{"acp"}
			}
			return a.desc.BuildArgs(SessionLaunchParams{
				WorkDir:      cwd,
				Model:        model,
				Mode:         mode,
				SystemPrompt: systemPrompt,
				Name:         name,
			})
		},
	}
}

func (a *DescriptorAgent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	return NewSession(ctx, a.sessionConfig(false), sessionID)
}

func (a *DescriptorAgent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return ListSessions(ctx, a.sessionConfig(true))
}

func (*DescriptorAgent) Stop() error { return nil }

func (a *DescriptorAgent) SetMode(mode string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mode = NormalizeMode(mode)
	slog.Info("acp agent: mode changed", "agent", a.desc.ID, "mode", a.mode)
}

func (a *DescriptorAgent) GetMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mode
}

func (a *DescriptorAgent) PermissionModes() []agentruntime.PermissionModeInfo {
	return []agentruntime.PermissionModeInfo{
		{Key: "default", Name: "Default", NameZh: "默认", Desc: "Standard permissions", DescZh: "标准权限模式"},
		{Key: "yolo", Name: "YOLO", NameZh: "全自动", Desc: "Skip all permission checks", DescZh: "跳过所有权限检查"},
	}
}

func (a *DescriptorAgent) SkillDirs() []string {
	workDir := a.GetWorkDir()
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		absDir = workDir
	}
	projRel := a.desc.ProjectSkillsDir
	if projRel == "" {
		projRel = ".claude/skills"
	}
	dirs := []string{filepath.Join(absDir, filepath.FromSlash(projRel))}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		userRel := a.desc.UserSkillsDir
		if userRel == "" {
			userRel = projRel
		}
		dirs = append(dirs, filepath.Join(home, filepath.FromSlash(userRel)))
	}
	return dirs
}

func (a *DescriptorAgent) CompressCommand() string {
	return a.desc.CompressCmd
}

func (a *DescriptorAgent) ProjectMemoryFile() string {
	workDir := a.GetWorkDir()
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		absDir = workDir
	}
	rel := a.desc.ProjectMemoryRel
	if rel == "" {
		rel = "AGENTS.md"
	}
	return filepath.Join(absDir, filepath.FromSlash(rel))
}

func (a *DescriptorAgent) GlobalMemoryFile() string {
	if a.desc.GlobalMemoryRel == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, filepath.FromSlash(a.desc.GlobalMemoryRel))
}

func inlineProviderFailure(content string) bool {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return false
	}
	// Hermes ACP wraps fatal upstream HTTP errors (401/404/429/5xx) as an inline
	// diagnostic message with stopReason=end_turn instead of a JSON-RPC error.
	return strings.Contains(trimmed, "didn't answer after ") && strings.Contains(trimmed, "Provider said:")
}
