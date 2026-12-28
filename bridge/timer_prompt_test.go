package bridge

import (
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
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
			system := buildTurnSystemMessage(sub, t.TempDir(), "", proxySystemMessageContext{TimerCC: tc.timer})
			if strings.Contains(system, "timer --help") || strings.Contains(system, "CC_STAND_BASELINE") {
				t.Error("timer management leaked into the system prompt")
			}
			if tc.global && !strings.Contains(system, "schedule add|list") {
				t.Error("missing legacy schedule guidance")
			}

			item := newRoundItem(sub, nil, []UserInstruction{{OwnerAuthored: true, Content: "每天汇总"}})
			if tc.timer {
				now := time.Now()
				item.TimerDueAt = &now
			}
			prompt := buildIncomingUserMessage(sub, item)
			if strings.Contains(prompt, "timer --help") != tc.wantHelp || strings.Contains(prompt, "CC_STAND_BASELINE") {
				t.Errorf("unexpected timer guidance, want help=%t", tc.wantHelp)
			}
		})
	}
}

func TestTimerHelpOnlyForNewOwnerInput(t *testing.T) {
	sub := ccTestSubscription("self", "我自己", "user")
	sub.CCID, sub.OwnerName = "main", "我"
	msg := agentSentSelfMessage("self-message", platformapi.AgentSentNo)
	msg.IsSelf, msg.Content = true, "帮我跟进"
	item := newRoundItem(sub, []platformapi.Message{msg}, nil)
	check := func(name string, want bool) {
		t.Helper()
		if got := strings.Contains(buildIncomingUserMessage(sub, item), "timer --help"); got != want {
			t.Errorf("%s: timer help visible=%t, want %t", name, got, want)
		}
	}
	check("background", false)
	item.TriggeredMessageIDs = []string{msg.ID}
	check("owner message", true)
	item.DeliveredMsgCount = 1
	item.Instructions = []UserInstruction{{Content: "补充背景"}}
	check("past owner message", false)
	item.Instructions = append(item.Instructions, UserInstruction{OwnerAuthored: true, Content: "每天检查"})
	check("owner steer", true)
	item.Continuation = &Continuation{ID: "internal"}
	check("continuation", false)
	item.Continuation = nil
	item.DeliveredInstrCount = len(item.Instructions)
	item.ExecutionResult = "处理完成"
	check("execution result", false)
}
