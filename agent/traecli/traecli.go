package traecli

import (
	"github.com/alibaba/cc-stand/agent/acpsession"
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

var descriptor = acpsession.Descriptor{
	ID:               "traecli",
	DisplayName:      "Trae CLI",
	DefaultBinary:    "traecli",
	BinOptionKeys:    []string{"traecli_bin"},
	InstallHint:      "install TRAE CLI from https://docs.trae.cn/cli or set agents.<name>.options.traecli_bin",
	ModelDelivery:    acpsession.ModelViaSessionRPC,
	ProbeACPModels:   true,
	ProjectSkillsDir: ".traecli/skills",
	UserSkillsDir:    ".traecli/skills",
	ProjectMemoryRel: "AGENTS.md",
	GlobalMemoryRel:  ".traecli/AGENTS.md",
	BuildArgs:        buildTraeArgs,
}

func buildTraeArgs(params acpsession.SessionLaunchParams) []string {
	args := []string{"acp", "serve"}
	if params.Mode == "yolo" {
		args = append(args,
			"--yolo",
			"--disallowed-tool", "EnterPlanMode",
			"--disallowed-tool", "ExitPlanMode",
		)
	}
	return args
}

// New constructs a TRAE CLI ACP agent instance.
func New(opts map[string]any) (agentruntime.Agent, error) {
	return acpsession.NewDescriptorAgent(descriptor, opts)
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return acpsession.Definition(descriptor)
}
