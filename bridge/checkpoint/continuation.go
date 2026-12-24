package checkpoint

// ContinuationFacts 全部由服务端从本机工作区、轮次凭证和存储的原委托取得。
// 同工作区授权仅用于内部协作，不授权代替发起方向平台写入。
type ContinuationFacts struct {
	LocalEndpoints    bool
	CrossConversation bool
	CanCoordinate     bool
	Reply             bool
	ReplyBound        bool
	Wake              bool
	ScheduleEnabled   bool
}

func CheckContinuation(f ContinuationFacts) Decision {
	switch {
	case !f.LocalEndpoints:
		return deny("continuation/unavailable", "接力目标不在当前工作区或已失效")
	case f.Wake:
		if !f.ScheduleEnabled {
			return deny("continuation/schedule-disabled", "定时任务已关闭")
		}
		return allow("continuation/self")
	case f.Reply:
		if !f.ReplyBound {
			return deny("continuation/reply-mismatch", "回传与原委托不匹配")
		}
		return allow("continuation/reply")
	case f.CrossConversation && !f.CanCoordinate:
		return deny("continuation/cross-disabled", "请先为发起方开启跨订阅协作")
	default:
		return allow("continuation/local")
	}
}
