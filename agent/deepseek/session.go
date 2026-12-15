package deepseek

import (
	"context"
	"os"

	"github.com/alibaba/cc-stand/agent/acpsession"
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func (a *Agent) sessionConfig() acpsession.Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	env := os.Environ()
	if a.dshHome != "" {
		env = agentruntime.MergeEnv(env, []string{"DSH_HOME=" + a.dshHome})
	}
	env = agentruntime.MergeEnv(env, a.sessionEnv)
	return acpsession.Config{
		Command: a.binPath, Args: func(_, _ string) []string { return []string{"--profile", "acp"} },
		WorkDir: a.workDir, Env: env, Mode: a.mode, Model: a.model,
		ModelConfigID: "model", SystemPrompt: a.systemPrompt,
	}
}

func (a *Agent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	return acpsession.NewSession(ctx, a.sessionConfig(), sessionID)
}

func (a *Agent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return acpsession.ListSessions(ctx, a.sessionConfig())
}

func (*Agent) Stop() error { return nil }
