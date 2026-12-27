package bridge

import (
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestTimerManagementPrompt(t *testing.T) {
	for _, tc := range []struct {
		name, scope, kind, cc, lane string
		timer, global, wantHelp     bool
	}{
		{name: "群接管", scope: "group-1", kind: "group", cc: "main", wantHelp: true},
		{name: "单聊额外CC", scope: "direct-1", kind: "user", cc: "extra", lane: "extra", wantHelp: true},
		{name: "全局群", scope: "group-2", kind: "group", cc: "main", global: true, wantHelp: true},
		{name: "定时轮次", scope: "group-1", kind: "group", cc: "timer", lane: "timer", timer: true},
		{name: "独立对话", scope: standChatScopeID("dev"), kind: "user", cc: "chat"},
		{name: "无CC", scope: "legacy", kind: "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sub := dingconfig.SubscriptionConfig{ID: tc.scope, CCID: tc.cc, Lane: tc.lane, Source: dingconfig.SourceConfig{Type: tc.kind}}
			if tc.global {
				sub.AgentRole = dingconfig.AgentRoleGlobal
			}
			prompt := buildTurnSystemMessage(sub, t.TempDir(), "", proxySystemMessageContext{TimerCC: tc.timer})
			if strings.Contains(prompt, " timer --help") != tc.wantHelp {
				t.Fatalf("timer --help visible, want %t", tc.wantHelp)
			}
			if !tc.wantHelp {
				return
			}
			for _, want := range []string{
				"稍后继续当前事项", " continuation wake ", "本人本轮明确要求", "独立任务", "成功回执后才能说已创建", "下次执行时间",
				"临时监测", "只读脚本草稿", "timer create --script-language", "--summary", "命中后要做的事", "按交办和定时 CC 的权限执行",
				"CC_STAND_BASELINE", "不要预读文件或写死指纹", "何时恢复原监听、何时结束", "每次有变化都提醒", "命中也要返回本次的 baseline",
				"默认只向本人汇报", "仅本人明确要求外发", "--send", "调度器自动重试", "检查报错只提醒本人", "不能声称已开始监测", "查不到就明确说未建成",
			} {
				if !strings.Contains(prompt, want) {
					t.Errorf("missing timer guidance %q", want)
				}
			}
			if tc.global && !strings.Contains(prompt, "明确指定旧订阅定时任务") {
				t.Error("global schedule usage must be distinct from new timer CCs")
			}
		})
	}
}
