package bridge

import (
	"strings"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/dingconfig"
)

// 处理键与通道（见 bridge/dispatch/keys.go）。
//
// 每个处理键一个 subWorker：同键的轮次串行，不同键并行，全局并发仍由并发闸约束。
//   - 对话自己的通道：处理键就是对话的 id。接管 CC 的轮次、控制台对这个对话下的指令、主动发起都在这条上。
//   - 叠加 CC 的通道：处理键是「对话 id + 这条 CC」。它的轮次不等对话自己的轮次，也不等别的叠加 CC。
//   - 和一个 Stand 的对话：范围是 standChatScopeID，对话只有一条通道。
//   - 插件触发：借用 Stand 对话的范围，但和叠加 CC 一样各走各的通道，不和本人的对话互相等待。
//
// Proxy 会话的绑定值（CC_STAND_PROXY_SUBSCRIPTION_ID、tool-context 文件里的 proxy_subscription_id）
// 就是处理键：CLI 原样带回，服务端据此找到发起调用的那一条通道上的活动轮次。同一个对话上有几条
// 通道同时在跑时，只按对话 id 找会有歧义；按处理键找没有。

// processingKey 是一份配置对应的处理键。
func processingKey(sub dingconfig.SubscriptionConfig) string {
	return dispatch.ProcessingKey(sub.ID, sub.Lane)
}

// proxyBindingScope 从 CLI 带回的绑定值里取出范围键（对话的 id）。
// 凡是把绑定值当对话 id 用的地方（读配置、记账、按对话存取数据）都先过这一步。
func proxyBindingScope(binding string) string {
	scope, _ := dispatch.SplitProcessingKey(strings.TrimSpace(binding))
	return scope
}

// itemLane 是一个轮次所在的通道：叠加 CC 的轮次在它那条 CC 的通道上，其余在范围自己的通道上。
// 本人和 Stand 的对话（带 ChatSession）虽然也标着 CCStacked，但留在范围自己的通道上。
func itemLane(item *InboxItem) string {
	if item == nil || !item.CCStacked || item.ChatSession != "" || item.CCID == "" {
		return ""
	}
	return dispatch.CCLane(item.CCID)
}

// workerForItem 返回某个轮次所在通道的 worker：sub 是它的配置，通道以轮次自己为准。
func (e *Engine) workerForItem(sub dingconfig.SubscriptionConfig, itemID string) *subWorker {
	if e.store != nil {
		sub.Lane = itemLane(e.store.ItemSnapshot(itemID))
	}
	return e.workerFor(sub)
}

// workersOfScope 返回一个范围上现有的全部 worker（各通道各一个）。
func (e *Engine) workersOfScope(scopeID string) []*subWorker {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []*subWorker
	for _, w := range e.workers {
		if w.subID == scopeID {
			out = append(out, w)
		}
	}
	return out
}

// proxyContextFileName 是一条通道的 tool-context 文件名：范围自己的通道沿用原来的名字，
// 叠加 CC 的通道各用各的，同时在跑的两条通道不会互相覆盖绑定。
func proxyContextFileName(lane string) string {
	ccID := dispatch.LaneCC(lane)
	if ccID == "" {
		return "tool-context.json"
	}
	var b strings.Builder
	for _, r := range ccID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return "tool-context." + b.String() + ".json"
}
