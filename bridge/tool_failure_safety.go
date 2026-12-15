package bridge

import (
	"strings"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const implicitTurnDeliveryUnknownFailure = "implicit_turn_delivery_unknown"

func currentProxyRoundHasDeliveryUnknown(item *InboxItem) bool {
	if item == nil {
		return false
	}
	start := min(max(item.RoundEventOffset, 0), len(item.Events))
	for idx := len(item.Events) - 1; idx >= start; idx-- {
		event := item.Events[idx]
		if event.Role != "proxy" || event.Type != agentruntime.EventToolResult {
			continue
		}
		failed := strings.TrimSpace(event.Error) != "" || isFailedToolStatus(event.ToolStatus)
		if !failed {
			continue
		}
		if implicitTurnFailureCategoryMatches(event.Error, implicitTurnDeliveryUnknownFailure) ||
			implicitTurnFailureCategoryMatches(event.ToolResult, implicitTurnDeliveryUnknownFailure) {
			return true
		}
	}
	return false
}

func implicitTurnFailureCategoryMatches(value, category string) bool {
	line := strings.TrimSpace(value)
	if index := strings.IndexByte(line, '\n'); index >= 0 {
		line = strings.TrimSpace(line[:index])
	}
	return line == category || strings.HasPrefix(line, category+":")
}
