package cursor

import (
	"os"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
)

type cursorSessionConfig struct {
	binPath, workDir, model, mode, resumeID, systemPrompt string
	extraEnv                                              []string
}

// shared maps adapter options onto the transport Config. ClientMeta declares
// parameterizedModelPicker: Cursor's session/set_model silently rejects every
// model id unless the client advertised it at initialize time.
func (cfg cursorSessionConfig) shared() acpsession.Config {
	return acpsession.Config{
		Command: cfg.binPath, Args: func(_, _ string) []string { return []string{"acp"} },
		WorkDir: cfg.workDir, Env: cfg.childEnv(), Mode: cfg.mode,
		Model: cfg.model, SystemPrompt: cfg.systemPrompt,
		ClientMeta: map[string]any{"parameterizedModelPicker": true},
	}
}

// childEnv 继承宿主环境并叠加 session env（bridge 的 CC_STAND_* 能力值）。
// 无 session env 时返回 nil，让子进程隐式继承 os.Environ()。
func (cfg *cursorSessionConfig) childEnv() []string {
	if len(cfg.extraEnv) == 0 {
		return nil
	}
	return agentruntime.MergeEnv(os.Environ(), cfg.extraEnv)
}
