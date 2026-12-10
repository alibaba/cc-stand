package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// Export through the production builder so the review copy cannot drift from
// the actual role/policy branches. Only synthetic subscription context is used.
func TestCoordinationPromptCapabilitiesAndReviewExport(t *testing.T) {
	for _, role := range []string{"standard-off", "standard-on", "global"} {
		for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyApproval, dingconfig.SendPolicyAlways} {
			t.Run(role+"-"+policy, func(t *testing.T) {
				e, sub, _, _, origin := newMissionFlowTestEngine(t)
				on := role == "standard-on"
				sub.AllowCrossSubscriptionCoordination = &on
				sub.SendPolicy = policy
				sub.SetAllowExtendedSend(true)
				if role == "global" {
					sub.AgentRole = dingconfig.AgentRoleGlobal
				}
				e.cfg.Subscriptions[0] = sub
				effective := e.effectiveProxyPromptSubscription(sub)
				prompt := buildSystemMessage(effective, "/example/subscription/proxy", "")
				want := role != "standard-off"
				var input proxyTurnInput
				if err := json.Unmarshal([]byte(buildIncomingUserMessage(effective, e.store.ItemSnapshot(origin))), &input); err != nil {
					t.Fatal(err)
				}
				if input.BridgeState.AllowCrossSubscriptionCoordination != want {
					t.Fatal("wrong effective initiation capability")
				}
				if !want && !strings.Contains(buildIncomingUserMessage(effective, e.store.ItemSnapshot(origin)), `"allow_cross_subscription_coordination": false`) {
					t.Fatal("disabled capability omitted")
				}
				for _, obsolete := range []string{"不受双方跨订阅开关限制", "需要双方协作权限", "收到管理员请求后，即使自己的开关关闭"} {
					if strings.Contains(prompt, obsolete) {
						t.Fatalf("obsolete permission contract %q", obsolete)
					}
				}
				if !strings.Contains(prompt, "提交后的关联回传只在当前 Agent 调用退出前有效") || !strings.Contains(prompt, "不要等用户说出 Mission") {
					t.Fatal("completion/selection contract missing")
				}
				if out := os.Getenv("CC_STAND_PROMPT_REVIEW_OUT"); out != "" {
					if err := os.MkdirAll(out, 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(out, role+"-"+policy+".md"), []byte(prompt), 0644); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}
