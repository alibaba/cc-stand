package bridge

import (
	"github.com/alibaba/cc-stand/agent/runtime"
	"testing"
)

func registerTestAgent(t *testing.T, name string, factory agentruntime.AgentFactory) {
	t.Helper()
	if err := agentruntime.DefaultRegistry.Register(agentruntime.Definition{Type: name, New: factory}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { agentruntime.DefaultRegistry.Unregister(name) })
}
