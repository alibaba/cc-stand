// Package antigravity runs the official Antigravity CLI over ACP stdio.
package antigravity

import (
	"context"
	"errors"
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

func Definition() agentruntime.Definition {
	return agentruntime.Definition{
		Type: "antigravity", DisplayName: "Antigravity", New: New,
		Prompt: agentruntime.PromptDelivery{SystemPrompt: true, Contract: "antigravity/acp-bridge-prompt/v1"},
	}
}

type Agent struct {
	mu         sync.Mutex
	cfg        acpsession.Config
	sessionEnv []string
}

func New(opts map[string]any) (agentruntime.Agent, error) {
	bin, ok := opts["agy_bin"].(string)
	if !ok && opts["agy_bin"] != nil {
		return nil, errors.New("antigravity: agy_bin must be an executable path")
	}
	bin = strings.TrimSpace(bin)
	if bin == "" {
		bin = "agy"
	} else if strings.HasPrefix(bin, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, errors.New("antigravity: cannot expand agy_bin, use an absolute path")
		}
		bin = filepath.Join(home, bin[2:])
	}
	bin, err := exec.LookPath(bin)
	if err != nil {
		return nil, errors.New("antigravity: install the Antigravity CLI or set agents.<name>.options.agy_bin to its executable path")
	}
	// Resolve before switching to the subscription's working directory.
	bin, err = filepath.Abs(bin)
	if err != nil {
		return nil, errors.New("antigravity: cannot resolve agy_bin, use an absolute path")
	}
	dir, _ := opts["work_dir"].(string)
	if dir == "" {
		dir = "."
	}
	model, _ := opts["model"].(string)
	prompt, _ := opts["system_prompt"].(string)
	mode, _ := opts["mode"].(string)
	permission := "default"
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "bypasspermissions", "yolo":
		// Only select allow_once in the ACP client. Keep CLI safeguards enabled.
		permission = "yolo"
	}
	return &Agent{cfg: acpsession.Config{
		Command: bin, Args: func(_, _ string) []string { return []string{"acp"} },
		WorkDir: dir, SystemPrompt: prompt, Mode: permission, Model: model, ModelConfigID: "model",
	}}, nil
}

func (*Agent) Name() string           { return "antigravity" }
func (*Agent) CLIBinaryName() string  { return "agy" }
func (*Agent) CLIDisplayName() string { return "Antigravity" }
func (*Agent) Stop() error            { return nil }

// Each child inherits the current turn's bridge capabilities at launch.
func (*Agent) SessionEnvIsStartBound() {}

func (a *Agent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionEnv = append([]string(nil), env...)
}

// Discovery has no business turn and must not inherit injected turn credentials.
func (a *Agent) config() acpsession.Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg
}

func (a *Agent) StartSession(ctx context.Context, id string) (agentruntime.AgentSession, error) {
	a.mu.Lock()
	cfg, env := a.cfg, a.sessionEnv
	a.mu.Unlock()
	cfg.Env = agentruntime.MergeEnv(os.Environ(), env)
	return acpsession.NewSession(ctx, cfg, id)
}

func (a *Agent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return acpsession.ListSessions(ctx, a.config())
}

func (a *Agent) GetModel() string {
	return a.config().Model
}

func (a *Agent) SetModel(model string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg.Model = model
}

func (a *Agent) AvailableModels(ctx context.Context) []agentruntime.ModelOption {
	models, err := acpsession.ListModelOptions(ctx, a.config())
	if err != nil {
		slog.Warn("antigravity: ACP model discovery failed", "error", acpsession.PublicModelDiscoveryError(err))
		return nil
	}
	return models
}
