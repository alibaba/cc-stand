package kimi

import (
	"github.com/alibaba/cc-stand/agent/acpsession"
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

var descriptor = acpsession.Descriptor{
	ID:               "kimi",
	DisplayName:      "Kimi CLI",
	DefaultBinary:    "kimi",
	BinOptionKeys:    []string{"kimi_bin"},
	InstallHint:      "install Kimi Code CLI from https://moonshotai.github.io/kimi-code/ or set agents.<name>.options.kimi_bin",
	ModelDelivery:    acpsession.ModelViaCLI,
	ProjectSkillsDir: ".kimi/skills",
	UserSkillsDir:    ".kimi/skills",
	ProjectMemoryRel: "AGENTS.md",
	GlobalMemoryRel:  ".kimi/AGENTS.md",
	Models: []agentruntime.ModelOption{
		{Name: "kimi-for-coding", Desc: "Kimi for Coding (default)"},
		{Name: "kimi-k2.5", Desc: "Kimi K2.5"},
	},
	BuildArgs: buildKimiArgs,
}

func buildKimiArgs(params acpsession.SessionLaunchParams) []string {
	// `kimi` parses `-m/--model` on the root parser ahead of the `acp` subcommand;
	// yolo permission handling is enforced in acpsession's RequestPermission handler.
	var args []string
	if m := params.Model; m != "" && m != "auto" {
		args = append(args, "-m", m)
	}
	args = append(args, "acp")
	return args
}

// New constructs a Kimi CLI ACP agent instance.
func New(opts map[string]any) (agentruntime.Agent, error) {
	return acpsession.NewDescriptorAgent(descriptor, opts)
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return acpsession.Definition(descriptor)
}
