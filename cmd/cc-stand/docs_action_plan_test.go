package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocsDescribeUnifiedActionPlanTodoContract(t *testing.T) {
	t.Parallel()
	requireDocsText(t, "action-plan-todo-design.md",
		"## 背景",
		"## 核心不变量",
		"## 状态归属与包边界",
		"## 设计取舍",
		"## 恢复与失败模式",
		"L1、L2 和 L3 均已执行",
		"`continue_turn` 是 Action Plan 请求与持久化返回共用的顶层字段",
	)
	requireDocsText(t, "send-policy-design.md",
		"reply、recall、attachment、手动 react、react-text",
		"trigger reaction 是唯一例外",
		"整组审批",
	)
	requireDocsText(t, "message-recall-design.md",
		"openTaskId",
		"openMessageId",
		"recall list",
		"unknown",
		"L3",
	)
	requireDocsText(t, "response-plan-design.md",
		"Response Plan 退役",
		"TurnCommit",
		"普通 `reply` 和 `act`",
		"`executed=true|false`",
		"`reply --continue` 是",
		"`continue_turn=true`",
	)
	requireUserGuideText(t, "architecture.md",
		"Action Plan",
		"`attachment`",
		"DWS 待办",
		"action_attempts",
	)
	requireUserGuideText(t, "configuration.md",
		"默认提前 30 分钟提醒",
		"daily / weekly / monthly",
		"message_sender",
		"`continue_turn=true`",
	)
	requireUserGuideText(t, "troubleshooting.md",
		"结果待核对",
		"已核对并继续",
		"确认未执行后重试",
	)
}

func requireDocsText(t *testing.T, name string, wants ...string) {
	t.Helper()
	requireFileText(t, filepath.Join("..", "..", "docs", name), wants...)
}

func requireUserGuideText(t *testing.T, name string, wants ...string) {
	t.Helper()
	requireFileText(t, filepath.Join("..", "..", "docs", "user-guide", name), wants...)
}

func requireFileText(t *testing.T, path string, wants ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range wants {
		if !strings.Contains(string(data), want) {
			t.Errorf("%s missing %q", path, want)
		}
	}
}
