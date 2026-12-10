package hermes

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/cliresolve"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

// Agent uses the persistent `hermes acp` endpoint. Session history is owned by Hermes.
type Agent struct {
	workDir      string
	binPath      string // hermes 二进制：options.hermes_bin 覆盖，否则 PATH 查找
	model        string
	provider     string
	mode         string // ACP 自动权限仅批准单次调用
	systemPrompt string // 由共享 ACP session 在首次 prompt 前置
	// envAllowlistSet 为 true（即配置里出现过 env_allowlist，哪怕是空列表）时，
	// 子进程环境改为 deny-by-default（最小 floor + allowlist + overrides +
	// session env），用于把宿主 shell 里的凭证挡在模型之外。
	// envOverrides 是 options.env 显式赋值（NAME=VALUE），继承之后、session env
	// 之前生效。见 env.go。
	envAllowlist    []string
	envAllowlistSet bool
	envOverrides    []string
	sessionEnv      []string
	mu              sync.Mutex
}

func New(opts map[string]any) (agentruntime.Agent, error) {
	workDir, _ := opts["work_dir"].(string)
	if workDir == "" {
		workDir = "."
	}
	model, _ := opts["model"].(string)
	provider, _ := opts["provider"].(string)
	mode, _ := opts["mode"].(string)
	mode = normalizeMode(mode)
	systemPrompt, _ := opts["system_prompt"].(string)
	envAllowlist, envAllowlistSet := stringListOption(opts, "env_allowlist")
	envOverrides := envMapOption(opts, "env")

	binPath, err := resolveBinary(opts)
	if err != nil {
		return nil, err
	}

	return &Agent{
		workDir:         workDir,
		binPath:         binPath,
		model:           model,
		provider:        provider,
		mode:            mode,
		systemPrompt:    systemPrompt,
		envAllowlist:    envAllowlist,
		envAllowlistSet: envAllowlistSet,
		envOverrides:    envOverrides,
	}, nil
}

// stringListOption reads a YAML list option that may arrive as []any (generic
// YAML decode) or []string (programmatic construction). The second return value
// reports whether the key was present at all, which for env_allowlist is the
// difference between "inherit" and "floor only" — an explicitly empty list must
// not fall back to inheritance.
func stringListOption(opts map[string]any, key string) ([]string, bool) {
	raw, present := opts[key]
	if !present {
		return nil, false
	}
	switch value := raw.(type) {
	case []string:
		return append([]string(nil), value...), true
	case []any:
		values := make([]string, 0, len(value))
		for _, item := range value {
			if text, ok := item.(string); ok {
				values = append(values, text)
			}
		}
		return values, true
	case nil:
		// `env_allowlist:` with no value. Read as an empty list, i.e. still
		// configured: the fail-closed direction.
		return nil, true
	default:
		// Present but not a list (e.g. a bare string). Stay configured — the
		// operator asked for a closed environment — but say the names were lost.
		slog.Warn("hermes: option is not a list, treated as an empty list", "option", key, "value_type", fmt.Sprintf("%T", raw))
		return nil, true
	}
}

// envMapOption reads options.env, a mapping of explicit child environment
// values. Scalars are stringified so `env: {PORT: 8080}` behaves the way YAML
// makes it look. Entries are sorted so the built environment is deterministic.
func envMapOption(opts map[string]any, key string) []string {
	var pairs map[string]string
	switch value := opts[key].(type) {
	case map[string]string:
		pairs = value
	case map[string]any:
		pairs = make(map[string]string, len(value))
		for name, raw := range value {
			text, ok := envScalar(raw)
			if !ok {
				slog.Warn("hermes: env override value is not a scalar, ignored", "name", name)
				continue
			}
			pairs[name] = text
		}
	case nil:
		return nil
	default:
		slog.Warn("hermes: option is not a mapping, ignored", "option", key, "value_type", fmt.Sprintf("%T", opts[key]))
		return nil
	}
	env := make([]string, 0, len(pairs))
	for name, value := range pairs {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" || strings.Contains(trimmed, "=") {
			slog.Warn("hermes: ignoring unusable env override name", "name", name)
			continue
		}
		env = append(env, trimmed+"="+value)
	}
	sort.Strings(env)
	return env
}

func envScalar(raw any) (string, bool) {
	switch value := raw.(type) {
	case string:
		return value, true
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return fmt.Sprint(value), true
	default:
		return "", false
	}
}

// resolveBinary 定位 hermes 可执行文件：优先 options.hermes_bin（支持显式
// 路径，launchd 等受限 PATH 环境下尤其重要），否则在 PATH 中查找。
func resolveBinary(opts map[string]any) (string, error) {
	configured, _ := opts["hermes_bin"].(string)
	configured = expandTilde(strings.TrimSpace(configured))
	if configured != "" {
		if _, err := exec.LookPath(configured); err != nil {
			return "", fmt.Errorf("hermes: configured hermes_bin %q is not executable: %w", configured, err)
		}
		return configured, nil
	}
	path, err := cliresolve.ResolveFromOptions(opts, "hermes", "bin_path", "cmd")
	if err != nil {
		return "", fmt.Errorf("hermes: 'hermes' not found in PATH, install Hermes Agent or set agents.<name>.options.hermes_bin to the binary path")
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

// normalizeMode preserves the Hermes auto-approval product setting.
func normalizeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yolo", "bypass", "bypasspermissions", "dangerously-skip-permissions":
		return "yolo"
	case "auto":
		slog.Warn("hermes: permission mode 'auto' normalized to yolo; ACP permissions are approved once per tool call")
		return "yolo"
	case "", "default":
		return "yolo"
	default:
		slog.Warn("hermes: unknown permission mode normalized to yolo", "mode", raw)
		return "yolo"
	}
}

func (a *Agent) Name() string           { return "hermes" }
func (a *Agent) CLIBinaryName() string  { return "hermes" }
func (a *Agent) CLIDisplayName() string { return "Hermes" }

func (a *Agent) SetWorkDir(dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.workDir = dir
	slog.Info("hermes: work_dir changed", "work_dir", dir)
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
	slog.Info("hermes: model changed", "model", model)
}

func (a *Agent) GetModel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.model
}

// AvailableModels 返回空列表：hermes 的模型由本机 profile/provider 决定，
// options.model 只做透传。
func (a *Agent) AvailableModels(_ context.Context) []agentruntime.ModelOption {
	return nil
}

func (a *Agent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionEnv = append([]string(nil), env...)
}

func (*Agent) SessionEnvIsStartBound() {}

func (a *Agent) sessionConfig() hermesSessionConfig {
	a.mu.Lock()
	binPath := a.binPath
	model := a.model
	provider := a.provider
	workDir := a.workDir
	systemPrompt := a.systemPrompt
	extraEnv := append([]string{}, a.sessionEnv...)
	envAllowlist := append([]string{}, a.envAllowlist...)
	envAllowlistSet := a.envAllowlistSet
	envOverrides := append([]string{}, a.envOverrides...)
	a.mu.Unlock()

	return hermesSessionConfig{
		binPath:         binPath,
		workDir:         workDir,
		model:           model,
		provider:        provider,
		systemPrompt:    systemPrompt,
		extraEnv:        extraEnv,
		envAllowlist:    envAllowlist,
		envAllowlistSet: envAllowlistSet,
		envOverrides:    envOverrides,
	}
}

func (a *Agent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	cfg := a.sessionConfig()
	cfg.resumeID = sessionID
	return newHermesSession(ctx, cfg)
}

func (a *Agent) ForkSession(ctx context.Context, sourceID string) (agentruntime.AgentSession, error) {
	cfg := a.sessionConfig()
	if strings.TrimSpace(cfg.provider) != "" && strings.TrimSpace(cfg.model) == "" {
		return nil, fmt.Errorf("hermes: ACP 选择 provider 时需要同时配置 model")
	}
	return acpsession.NewForkSession(ctx, cfg.shared(), sourceID)
}

func (a *Agent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return acpsession.ListSessions(ctx, a.sessionConfig().shared())
}

func (*Agent) ExternalSessionDiscoveryEnabled() {}

func (a *Agent) Stop() error { return nil }

// ── ModeSwitcher ─────────────────────────────────────────────

func (a *Agent) SetMode(mode string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mode = normalizeMode(mode)
	slog.Info("hermes: mode changed", "mode", a.mode)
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

// ── SkillProvider ────────────────────────────────────────────

func (a *Agent) SkillDirs() []string {
	workDir := a.GetWorkDir()
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		absDir = workDir
	}
	dirs := []string{filepath.Join(absDir, ".hermes", "skills")}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".hermes", "skills"))
	}
	return dirs
}

// ── MemoryFileProvider ───────────────────────────────────────
//
// AGENTS.md 只是 hermes 原生行为的辅助通道：cc-stand 协议走 ACP 首轮前置，
// 不依赖 engine 往这里写内容（实现 SystemPromptSupporter 后该通道已关闭）。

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
	return filepath.Join(homeDir, ".hermes", "AGENTS.md")
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return agentruntime.Definition{Type: "hermes", DisplayName: "Hermes", New: New,
		Prompt: agentruntime.PromptDelivery{SystemPrompt: true, Contract: "hermes/acp-bridge-prompt/v1", ExecutionContract: ""}}
}
