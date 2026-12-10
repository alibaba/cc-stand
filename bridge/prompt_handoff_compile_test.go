package bridge

import (
	"github.com/alibaba/cc-stand/dingconfig"
	"strings"
	"testing"
)

// Verify the actual compiled profile: a handoff task must be visible to Proxy
// and must not require an Execution rule to gain access to the peer CLI.
func TestHandoffRoleCompilesDirectCLIForProxy(t *testing.T) {
	for _, mode := range []string{"required", "auto", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			cfg := dingconfig.DefaultConfig()
			cfg.PromptProfile.Role = dingconfig.PromptRoleHandoff
			sub := effectivePromptSubscription(cfg, dingconfig.SubscriptionConfig{ID: "sub-handoff", ExecutionPolicy: mode})
			proxy := buildSystemMessage(sub, t.TempDir(), "订阅者")
			for _, want := range []string{"cc-stand handoff-id", "task-intake work-item admit", "--source-tenant", "--request-id", "只回复一次受理结果", "结果不明", "同一任务重试必须保留", "已保存，但尚未配置处理规则"} {
				if !strings.Contains(proxy, want) {
					t.Errorf("Proxy missing %q", want)
				}
			}
			for _, old := range []string{"用 execute --detach 委派", "CC_STAND_EXEC_HANDOFF_IDENTITY", "语义信封五项"} {
				if strings.Contains(proxy, old) {
					t.Errorf("obsolete handoff instruction %q", old)
				}
			}
			execution := buildExecutionSystemMessage(sub, t.TempDir(), t.TempDir(), "")
			if strings.Contains(execution, "work-item admit") || strings.Contains(execution, "handoff-id") {
				t.Fatal("handoff instructions leaked into Execution")
			}
		})
	}
}

func TestHandoffRoleLayersWithEngineeringAndRisk(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.PromptProfile.Role = dingconfig.PromptRoleEngineering
	sub := effectivePromptSubscription(cfg, dingconfig.SubscriptionConfig{
		ID: "sub-handoff", PromptProfile: dingconfig.PromptProfileConfig{Role: dingconfig.PromptRoleHandoff, Risk: dingconfig.PromptRiskPermissive},
	})
	prompt := buildSystemMessage(sub, t.TempDir(), "订阅者")
	for _, want := range []string{"task-intake work-item admit", "工程任务", "风险偏好 · 放行", "不转交 Execution 自行处理"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("compiled prompt missing %q", want)
		}
	}
}
