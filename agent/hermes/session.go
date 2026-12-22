package hermes

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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
		Model: model, SystemPrompt: cfg.systemPrompt, InlinePromptError: inlinePromptError,
	}
}

var providerHTTPStatus = regexp.MustCompile(`\bHTTP [1-5][0-9]{2}\b`)

// Hermes can end a failed upstream request with end_turn and a diagnostic in
// the reply. Keep the upstream body out of the runtime error.
func inlinePromptError(content string) error {
	header, detail, ok := strings.Cut(content, "Provider said:")
	if !ok || !strings.Contains(header, "didn't answer after ") {
		return nil
	}
	if status := providerHTTPStatus.FindString(detail); status != "" {
		return fmt.Errorf("hermes: model provider did not answer (%s)", status)
	}
	return errors.New("hermes: model provider did not answer")
}

func newHermesSession(ctx context.Context, cfg hermesSessionConfig) (*acpsession.Session, error) {
	if strings.TrimSpace(cfg.provider) != "" && strings.TrimSpace(cfg.model) == "" {
		return nil, fmt.Errorf("hermes: ACP 选择 provider 时需要同时配置 model")
	}
	return acpsession.NewSession(ctx, cfg.shared(), cfg.resumeID)
}
