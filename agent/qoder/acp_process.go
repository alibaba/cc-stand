package qoder

import (
	"os"
	"strings"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
)

type qoderACPConfig struct {
	binPath      string
	workDir      string
	model        string
	mode         string
	systemPrompt string
	name         string
	extraEnv     []string
}

func qoderACPArgs(cfg qoderACPConfig) []string {
	args := []string{"--acp", "--cwd", cfg.workDir}
	if model := strings.TrimSpace(cfg.model); model != "" && model != "auto" {
		args = append(args, "--model", model)
	}
	if prompt := strings.TrimSpace(cfg.systemPrompt); prompt != "" {
		args = append(args, "--append-system-prompt", prompt)
	}
	if name := strings.TrimSpace(cfg.name); name != "" {
		args = append(args, "--name", name)
	}
	if cfg.mode == "yolo" && !isRootUser() {
		args = append(args, "--dangerously-skip-permissions")
	}
	return args
}

func (cfg qoderACPConfig) shared(discovery bool) acpsession.Config {
	if discovery {
		cfg.model, cfg.systemPrompt, cfg.name, cfg.mode = "", "", "", "default"
	}
	cmd := cfg.binPath
	if cmd == "" {
		cmd = "qodercli"
	}
	return acpsession.Config{
		Command: cmd, WorkDir: cfg.workDir, Mode: cfg.mode,
		Env: agentruntime.MergeEnv(os.Environ(), cfg.extraEnv),
		Args: func(cwd, name string) []string {
			launch := cfg
			launch.workDir, launch.name = cwd, name
			return qoderACPArgs(launch)
		},
	}
}
