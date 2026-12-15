package hermes

import (
	"context"
	"fmt"
	"strings"

	"github.com/alibaba/cc-stand/agent/acpsession"
)

type hermesSessionConfig struct {
	binPath, workDir, model, provider, resumeID, systemPrompt string
	extraEnv, envAllowlist, envOverrides                      []string
	envAllowlistSet                                           bool
}

func (cfg hermesSessionConfig) shared() acpsession.Config {
	model := strings.TrimSpace(cfg.model)
	if provider := strings.TrimSpace(cfg.provider); provider != "" && model != "" {
		model = strings.ToLower(provider) + ":" + model
	}
	return acpsession.Config{
		Command: cfg.binPath, Args: func(_, _ string) []string { return []string{"acp"} },
		WorkDir: cfg.workDir, Env: cfg.childEnv(), Mode: "yolo",
		Model: model, SystemPrompt: cfg.systemPrompt,
	}
}

func newHermesSession(ctx context.Context, cfg hermesSessionConfig) (*acpsession.Session, error) {
	if strings.TrimSpace(cfg.provider) != "" && strings.TrimSpace(cfg.model) == "" {
		return nil, fmt.Errorf("hermes: ACP 选择 provider 时需要同时配置 model")
	}
	return acpsession.NewSession(ctx, cfg.shared(), cfg.resumeID)
}
