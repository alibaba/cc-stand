package dispatch

import "strings"

// 处理键 = 范围键 × 通道。同一处理键上的轮次串行，不同处理键并行；Agent 会话也按它绑定。
//
// 范围键是事件「关于哪件事」（一个对话、和一个 Stand 的对话）；通道是这个范围上由哪条规则处理：
// 空通道是范围自己的那一条（对话的接管 CC），叠加在上面的每条 CC 各有一条。
// 所以「同一条 CC 在同一范围上」恰好落在一个处理键上。

// laneMarker 分隔范围键和通道；范围键和通道里都不会出现这个序列。
const laneMarker = "~cc:"

// CCLane 是一条叠加 CC 的通道名。
func CCLane(ccID string) string {
	if ccID == "" {
		return ""
	}
	return "cc:" + ccID
}

// LaneCC 取出通道对应的 CC；空通道或不是 CC 通道时返回空。
func LaneCC(lane string) string {
	ccID, ok := strings.CutPrefix(lane, "cc:")
	if !ok {
		return ""
	}
	return ccID
}

// ProcessingKey 拼出处理键；空通道的处理键就是范围键本身。
func ProcessingKey(scope, lane string) string {
	if lane == "" {
		return scope
	}
	return scope + "~" + lane
}

// SplitProcessingKey 把处理键拆回范围键和通道。
func SplitProcessingKey(key string) (scope, lane string) {
	i := strings.LastIndex(key, laneMarker)
	if i < 0 {
		return key, ""
	}
	return key[:i], key[i+1:]
}
