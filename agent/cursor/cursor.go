package cursor

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/cliresolve"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

// Agent uses the `cursor-agent acp` endpoint. Session history is owned by the
// Cursor CLI; model switching goes over session/set_model, which only works when
// initialize declares clientCapabilities._meta.parameterizedModelPicker.
type Agent struct {
	workDir      string
	binPath      string // cursor-agent 二进制：options.cursor_bin 覆盖，否则 PATH 查找
	model        string
	mode         string // ACP 自动权限仅批准单次调用
	systemPrompt string // 由共享 ACP session 在首次 prompt 前置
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

	binPath, err := resolveBinary(opts)
	if err != nil {
		return nil, err
	}

	return &Agent{
		workDir:      workDir,
		binPath:      binPath,
		model:        model,
		mode:         mode,
		systemPrompt: systemPrompt,
	}, nil
}

// resolveBinary 定位 cursor-agent：优先 options.cursor_bin（支持显式路径与 ~
// 展开，launchd 等受限 PATH 环境下尤其重要），否则在 PATH 中查找。
func resolveBinary(opts map[string]any) (string, error) {
	configured, _ := opts["cursor_bin"].(string)
	configured = expandTilde(strings.TrimSpace(configured))
	if configured != "" {
		if _, err := exec.LookPath(configured); err != nil {
			return "", fmt.Errorf("cursor: configured cursor_bin %q is not executable: %w", configured, err)
		}
		return configured, nil
	}
	path, err := cliresolve.ResolveFromOptions(opts, "cursor-agent", "bin_path", "cmd")
	if err != nil {
		return "", fmt.Errorf("cursor: 'cursor-agent' not found in PATH, install with `curl https://cursor.com/install -fsS | bash` or set agents.<name>.options.cursor_bin to the binary path")
	}
	return path, nil
}

func expandTilde(path string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, path[2:])
}

// normalizeMode collapses the permission vocabulary onto the shared ACP modes.
// Everything unrecognized defaults to yolo: a delegated Cursor turn must not
// block on a permission prompt the channel cannot answer.
func normalizeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yolo", "bypass", "bypasspermissions", "dangerously-skip-permissions", "force":
		return "yolo"
	case "", "default", "auto":
		return "yolo"
	default:
		slog.Warn("cursor: unknown permission mode normalized to yolo", "mode", raw)
		return "yolo"
	}
}

func (a *Agent) Name() string           { return "cursor" }
func (a *Agent) CLIBinaryName() string  { return "cursor-agent" }
func (a *Agent) CLIDisplayName() string { return "Cursor" }

func (a *Agent) SetWorkDir(dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.workDir = dir
	slog.Info("cursor: work_dir changed", "work_dir", dir)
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
	slog.Info("cursor: model changed", "model", model)
}

func (a *Agent) GetModel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.model
}

// AvailableModels probes the ACP session/new model catalog, which is the only
// vocabulary session/set_model accepts. `cursor-agent --list-models` prints CLI
// display aliases (parameterized variants) that the ACP endpoint rejects, so it
// is not a usable source here. Falls back to a built-in list when probing fails.
func (a *Agent) AvailableModels(ctx context.Context) []agentruntime.ModelOption {
	cfg := a.sessionConfig()
	if models, err := acpsession.ListModelOptions(ctx, cfg.shared()); err == nil && len(models) > 0 {
		return models
	} else if err != nil {
		slog.Warn("cursor: ACP model probe failed, using built-in model list", "err", err)
	}
	return []agentruntime.ModelOption{
		{Name: "default", Desc: "Auto (default)"},
		{Name: "composer-2.5", Desc: "Composer 2.5"},
		{Name: "gpt-5.2", Desc: "GPT-5.2"},
	}
}

func (a *Agent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionEnv = append([]string(nil), env...)
}

func (*Agent) SessionEnvIsStartBound() {}

func (a *Agent) sessionConfig() cursorSessionConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	return cursorSessionConfig{
		binPath:      a.binPath,
		workDir:      a.workDir,
		model:        a.model,
		mode:         a.mode,
		systemPrompt: a.systemPrompt,
		extraEnv:     append([]string{}, a.sessionEnv...),
	}
}

func (a *Agent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	cfg := a.sessionConfig()
	cfg.resumeID = sessionID
	return acpsession.NewSession(ctx, cfg.shared(), cfg.resumeID)
}

func (a *Agent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return acpsession.ListSessions(ctx, a.sessionConfig().shared())
}

func (a *Agent) Stop() error { return nil }

// ── ModeSwitcher ─────────────────────────────────────────────

func (a *Agent) SetMode(mode string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mode = normalizeMode(mode)
	slog.Info("cursor: mode changed", "mode", a.mode)
}

func (a *Agent) GetMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mode
}

func (a *Agent) PermissionModes() []agentruntime.PermissionModeInfo {
	return []agentruntime.PermissionModeInfo{
		{Key: "yolo", Name: "YOLO", NameZh: "全自动", Desc: "Approve each tool call once", DescZh: "逐次批准工具调用"},
	}
}

// ── MemoryFileProvider ───────────────────────────────────────
//
// AGENTS.md 是 cursor-agent 的原生输入（项目级 + ~/.cursor/AGENTS.md）。
// cc-stand 协议走 ACP 首轮前置，不依赖 engine 往这里写内容。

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
	return filepath.Join(homeDir, ".cursor", "AGENTS.md")
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return agentruntime.Definition{Type: "cursor", DisplayName: "Cursor", New: New,
		Prompt: agentruntime.PromptDelivery{SystemPrompt: true, Contract: "cursor/acp-bridge-prompt/v1", ExecutionContract: ""}}
}
