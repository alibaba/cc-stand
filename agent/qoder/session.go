package qoder

import (
	"context"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/agent/acpsession"
)

type qoderSession struct {
	*acpsession.Session
	startupWarning string
}

func newQoderSessionWithBin(ctx context.Context, binPath, workDir, model, mode, resumeID, systemPrompt string, env []string) (*qoderSession, error) {
	warning := ""
	if mode == "yolo" && isRootUser() {
		mode = "default"
		warning = "⚠️ Running as root: Qoder bypass permission mode is disabled. The agent may pause for approval."
	}
	cfg := qoderACPConfig{binPath: binPath, workDir: workDir, model: model, mode: mode, systemPrompt: systemPrompt, extraEnv: env}
	session, err := acpsession.NewSession(ctx, cfg.shared(false), resumeID)
	if err != nil {
		return nil, err
	}
	return &qoderSession{Session: session, startupWarning: warning}, nil
}

func newQoderSession(ctx context.Context, workDir, model, mode, resumeID, systemPrompt string, env []string) (*qoderSession, error) {
	return newQoderSessionWithBin(ctx, "", workDir, model, mode, resumeID, systemPrompt, env)
}
func (s *qoderSession) SetSessionName(name string) error { return s.SetLaunchName(name) }

func (s *qoderSession) StartupWarning() string { return s.startupWarning }

func truncStr(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes]) + "..."
}
