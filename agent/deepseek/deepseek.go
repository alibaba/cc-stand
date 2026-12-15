package deepseek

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
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

type Agent struct {
	mu           sync.Mutex
	binPath      string
	workDir      string
	model        string
	mode         string
	systemPrompt string
	dshHome      string
	sessionEnv   []string
}

func New(opts map[string]any) (agentruntime.Agent, error) {
	configured, _ := opts["dsh_bin"].(string)
	configured, err := expandTilde(strings.TrimSpace(configured))
	if err != nil {
		return nil, fmt.Errorf("deepseek: cannot expand dsh_bin; set an absolute executable path")
	}
	if configured == "" {
		configured = "dsh"
	}
	binPath, err := exec.LookPath(configured)
	if err != nil {
		return nil, fmt.Errorf("deepseek: dsh executable unavailable; install DeepSeek Harness or set agents.<name>.options.dsh_bin to its executable path")
	}
	binPath, err = filepath.Abs(binPath)
	if err != nil {
		return nil, fmt.Errorf("deepseek: cannot resolve dsh_bin; set an absolute executable path")
	}
	workDir, _ := opts["work_dir"].(string)
	if workDir == "" {
		workDir = "."
	}
	model, _ := opts["model"].(string)
	mode, _ := opts["mode"].(string)
	systemPrompt, _ := opts["system_prompt"].(string)
	dshHome, _ := opts["dsh_home"].(string)
	dshHome, err = expandTilde(strings.TrimSpace(dshHome))
	if err != nil {
		return nil, fmt.Errorf("deepseek: cannot expand dsh_home; set an absolute directory path")
	}
	if dshHome != "" {
		dshHome, err = filepath.Abs(dshHome)
		if err != nil {
			return nil, fmt.Errorf("deepseek: cannot resolve dsh_home; set an absolute directory path")
		}
		dshHome = filepath.Clean(dshHome)
	}
	return &Agent{
		binPath: binPath, workDir: workDir, model: model, mode: normalizeMode(mode),
		systemPrompt: systemPrompt, dshHome: dshHome,
	}, nil
}

func expandTilde(path string) (string, error) {
	if !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, path[2:]), nil
}

func normalizeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yolo", "bypass", "bypasspermissions", "dangerously-skip-permissions", "force":
		return "yolo"
	default:
		return "default"
	}
}

func (*Agent) Name() string           { return "deepseek" }
func (*Agent) CLIBinaryName() string  { return "dsh" }
func (*Agent) CLIDisplayName() string { return "DeepSeek Harness" }

func (a *Agent) SetWorkDir(dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.workDir = dir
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
}

func (a *Agent) GetModel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.model
}

func (a *Agent) AvailableModels(ctx context.Context) []agentruntime.ModelOption {
	models, err := acpsession.ListModelOptions(ctx, a.sessionConfig())
	if err != nil {
		slog.Warn("deepseek: ACP model discovery failed", "error", acpsession.PublicModelDiscoveryError(err))
		return nil
	}
	return models
}

func (a *Agent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionEnv = append([]string(nil), env...)
}

func (*Agent) SessionEnvIsStartBound() {}

func Definition() agentruntime.Definition {
	return agentruntime.Definition{
		Type: "deepseek", DisplayName: "DeepSeek Harness", New: New,
		Prompt: agentruntime.PromptDelivery{SystemPrompt: true, Contract: "deepseek/acp-bridge-prompt/v1", ExecutionContract: ""},
	}
}
