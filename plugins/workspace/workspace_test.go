package workspace

import (
	"strings"
	"testing"

	pluginruntime "github.com/alibaba/cc-stand/plugins/runtime"
)

func TestWorkspacePluginRegistered(t *testing.T) {
	def, ok := pluginruntime.DefaultRegistry.Lookup("workspace")
	if !ok {
		t.Fatal("workspace plugin was not registered")
	}
	if def.Order != 30 {
		t.Fatalf("Order = %d, want 30", def.Order)
	}
	if def.Triggers != nil || len(def.Actions) != 0 || len(def.Queries) != 0 {
		t.Fatalf("workspace should be a pure page plugin, got triggers=%v actions=%d queries=%d", def.Triggers != nil, len(def.Actions), len(def.Queries))
	}
	if !strings.Contains(def.Recipe, "工作区") {
		t.Fatalf("unexpected recipe: %q", def.Recipe)
	}
}
