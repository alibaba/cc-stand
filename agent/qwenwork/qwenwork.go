package qwenwork

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/alibaba/cc-stand/agent/runtime"
)

type Agent struct {
	mu                                                 sync.Mutex
	bin, workDir, configDir, model, mode, systemPrompt string
	env                                                []string
	auth                                               *AuthManager
	sessions                                           map[*session]struct{}
	stopped                                            bool
}

func New(opts map[string]any) (agentruntime.Agent, error) {
	for _, key := range []string{"token", "access_token", "refresh_token", "refreshToken", "job_token", "gateway", "endpoint"} {
		if _, ok := opts[key]; ok {
			return nil, fmt.Errorf("qwenwork: 不支持 %s 配置；请使用独立登录", key)
		}
	}
	bin, err := resolveBinary(option(opts, "qoderclicn_bin", ""))
	if err != nil {
		return nil, err
	}
	authDir := expandPath(option(opts, "auth_dir", DefaultAuthDir()))
	authDir, err = filepath.Abs(authDir)
	if err != nil {
		return nil, errors.New("qwenwork: auth_dir 无法解析")
	}
	configDir := expandPath(option(opts, "config_dir", filepath.Join(authDir, "cli")))
	configDir, err = filepath.Abs(configDir)
	if err != nil {
		return nil, errors.New("qwenwork: config_dir 无法解析")
	}
	if samePath(authDir, option(opts, "work_dir", ".")) || samePath(configDir, option(opts, "work_dir", ".")) {
		return nil, errors.New("qwenwork: auth_dir/config_dir 必须独立于工作目录")
	}
	mode, err := normalizeMode(option(opts, "mode", "default"))
	if err != nil {
		return nil, err
	}
	return &Agent{bin: bin, workDir: option(opts, "work_dir", "."), configDir: configDir, model: option(opts, "model", ""), mode: mode, systemPrompt: option(opts, "system_prompt", ""), auth: NewAuthManager(authDir), sessions: make(map[*session]struct{})}, nil
}

func DefaultAuthDir() string {
	dataDir := os.Getenv("CC_STAND_DATA_DIR")
	if dataDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dataDir = filepath.Join(home, ".cc-stand")
		} else {
			dataDir = filepath.Join(os.TempDir(), "cc-stand")
		}
	}
	return filepath.Join(dataDir, "qwenwork")
}

func option(opts map[string]any, key, fallback string) string {
	if value, ok := opts[key].(string); ok && strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}
func samePath(a, b string) bool {
	x, _ := filepath.Abs(expandPath(a))
	y, _ := filepath.Abs(expandPath(b))
	return x == y
}

func resolveBinary(raw string) (string, error) {
	if raw != "" {
		path, err := exec.LookPath(expandPath(raw))
		if err != nil {
			return "", errors.New("qwenwork: qoderclicn_bin 不可执行")
		}
		return filepath.Abs(path)
	}
	if path, err := exec.LookPath("qoderclicn"); err == nil {
		return filepath.Abs(path)
	}
	if runtime.GOOS == "darwin" {
		candidates := []string{"/Applications/QwenWorkCN.app/Contents/Resources/bin/qoderclicn"}
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, filepath.Join(home, "Applications/QwenWorkCN.app/Contents/Resources/bin/qoderclicn"))
		}
		for _, candidate := range candidates {
			if path, err := exec.LookPath(candidate); err == nil {
				return path, nil
			}
		}
	}
	return "", errors.New("qwenwork: 找不到原生 qoderclicn，请安装千问办公 CN 或配置 options.qoderclicn_bin")
}

func normalizeMode(mode string) (string, error) {
	switch mode {
	case "default", "acceptEdits", "plan", "auto":
		return "default", nil
	case "yolo", "bypassPermissions":
		return "yolo", nil
	default:
		return "", fmt.Errorf("qwenwork: 不支持权限模式 %q", mode)
	}
}

func (a *Agent) Name() string            { return "qwenwork" }
func (a *Agent) CLIBinaryName() string   { return a.bin }
func (a *Agent) CLIDisplayName() string  { return "千问办公（原生 qoderclicn）" }
func (a *Agent) SessionEnvIsStartBound() {}
func (a *Agent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.env = append([]string(nil), env...)
}
func (a *Agent) SetWorkDir(dir string) { a.mu.Lock(); defer a.mu.Unlock(); a.workDir = dir }
func (a *Agent) GetWorkDir() string    { a.mu.Lock(); defer a.mu.Unlock(); return a.workDir }
func (a *Agent) SetModel(model string) { a.mu.Lock(); defer a.mu.Unlock(); a.model = model }
func (a *Agent) GetModel() string      { a.mu.Lock(); defer a.mu.Unlock(); return a.model }

// Native CN tier names are version-specific; do not advertise Qoder tiers as
// verified QwenWork models. A configured ID is passed to the original CLI.
func (a *Agent) AvailableModels(context.Context) []agentruntime.ModelOption {
	return []agentruntime.ModelOption{{Name: "auto", Desc: "千问办公默认模型"}}
}
func (a *Agent) SetMode(mode string) {
	value, err := normalizeMode(mode)
	if err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mode = value
}
func (a *Agent) GetMode() string { a.mu.Lock(); defer a.mu.Unlock(); return a.mode }
func (a *Agent) PermissionModes() []agentruntime.PermissionModeInfo {
	return []agentruntime.PermissionModeInfo{{Key: "default", Name: "Default", NameZh: "默认", DescZh: "工具执行按权限策略确认"}, {Key: "yolo", Name: "YOLO", NameZh: "自动执行", DescZh: "允许执行工具，外发仍由 bridge 审批"}}
}

// config is called with a.mu held. Each session snapshots its launch contract.
func (a *Agent) config() nativeConfig {
	return nativeConfig{Command: a.bin, WorkDir: expandPath(a.workDir), ConfigDir: a.configDir,
		Model: a.model, Mode: a.mode, SystemPrompt: a.systemPrompt,
		Env: agentruntime.MergeEnv(os.Environ(), a.env)}
}

func authenticatedConfig(ctx context.Context, manager *AuthManager, cfg nativeConfig, configDir string) (nativeConfig, error) {
	token, err := manager.AccessToken(ctx)
	if err != nil {
		return cfg, err
	}
	if err := privateDir(configDir); err != nil {
		return cfg, err
	}
	credentialJSON, _ := json.Marshal(map[string]string{"token": token})
	// Drop inherited refresh/alternate credential settings before installing the
	// fixed CN identity. Secrets only enter the child's environment.
	var env []string
	for _, item := range cfg.Env {
		key, _, _ := strings.Cut(item, "=")
		if strings.HasPrefix(key, "QODERCN_") || strings.HasPrefix(key, "QODER_") {
			continue
		}
		env = append(env, item)
	}
	cfg.Env = agentruntime.MergeEnv(env, []string{
		"QODERCN_JOB_TOKEN=" + string(credentialJSON), "QODERCN_SCENE=qwork", "QODERCN_SERVER_ENDPOINT=" + gateway,
		"QODERCN_DEBUG_LOG_FILE=" + os.DevNull, "QODERCN_CONFIG_DIR=" + configDir, "QODERCN_ENABLE_AGENT_SESSIONS=0", "QODER_WORK_INTEGRATION_MODE=1", "QODER_WORK_INTEGRATION_PRODUCT=qwenworkcn",
	})
	return cfg, nil
}

func (a *Agent) StartSession(ctx context.Context, id string) (agentruntime.AgentSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return nil, errors.New("qwenwork: agent 已停止")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := newSession(ctx, a.config(), a.auth, a.configDir, id)
	a.sessions[s] = struct{}{}
	s.onClose = func() { a.mu.Lock(); delete(a.sessions, s); a.mu.Unlock() }
	s.onCleanupFailure = func() { a.mu.Lock(); a.stopped = true; a.mu.Unlock() }
	go func() { <-s.ctx.Done(); _ = s.Close() }()
	return s, nil
}

// App/native session discovery is deliberately not enabled. cc-stand retains
// the IDs of sessions it owns and resumes those through StartSession.
func (a *Agent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}

func (a *Agent) Stop() error {
	a.mu.Lock()
	a.stopped = true
	var sessions []*session
	for s := range a.sessions {
		sessions = append(sessions, s)
	}
	a.mu.Unlock()
	var errs []error
	for _, s := range sessions {
		errs = append(errs, s.Close())
	}
	return errors.Join(errs...)
}

func init() {
	agentruntime.DefaultRegistry.MustRegister(agentruntime.Definition{Type: "qwenwork", DisplayName: "千问办公", New: New,
		Prompt: agentruntime.PromptDelivery{SystemPrompt: true, Contract: "qwenwork/native-device-token/v1", ExecutionContract: "qwenwork/native-device-token/v1"}})
}
