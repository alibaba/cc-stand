package antigravity

import (
	"github.com/alibaba/cc-stand/agent/acpsession"
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

// agy acp uses the process and ACP session cwd as its workspace. Its
// session/set_model accepts both picker IDs and existing CLI model/effort IDs.
var descriptor = acpsession.Descriptor{
	ID:               "antigravity",
	DisplayName:      "Antigravity",
	DefaultBinary:    "agy",
	BinOptionKeys:    []string{"antigravity_bin", "agy_bin"},
	InstallHint:      "请安装支持 agy acp 的 Antigravity CLI，或设置 agents.<name>.options.agy_bin",
	ModelDelivery:    acpsession.ModelViaSessionRPC,
	ProbeACPModels:   true,
	ProjectSkillsDir: ".agents/skills",
	UserSkillsDir:    ".gemini/antigravity/skills",
	ProjectMemoryRel: "AGENTS.md",
	GlobalMemoryRel:  ".gemini/AGENTS.md",
}

// New constructs an Antigravity CLI ACP agent instance.
func New(opts map[string]any) (agentruntime.Agent, error) {
	return acpsession.NewDescriptorAgent(descriptor, opts)
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition { return acpsession.Definition(descriptor) }
