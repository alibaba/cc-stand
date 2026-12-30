package bridge

import (
	"context"

	"github.com/alibaba/cc-stand/bridge/heartbeat"
)

// newEngineHeartbeat 创建各来源共用的调度内核。限流分组在这里统一登记，来源不能自己加。
func newEngineHeartbeat() *heartbeat.Scheduler {
	return heartbeat.New(map[string]int{triggerGroupScript: maxConcurrentScripts})
}

// startHeartbeat 为这一次 daemon 运行新建调度内核并开始计时，返回的函数停止它并等它退出。
// 内核停止后不能再用，所以每次启动都换新的。调用方要持有 daemonMu：放到 daemon 的协程里做，
// 迟到的旧协程会盖掉新的内核。
//
// 来源从 e.heartbeat 取用，各用一个 owner 登记自己的条目，不另建内核。取到之后先看自己的 ctx，
// 已经取消就不要再碰它：那可能是下一次运行的内核。
func (e *Engine) startHeartbeat(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	h := newEngineHeartbeat()
	e.heartbeat.Store(h)
	e.startTimerCCs(ctx)
	done := make(chan struct{})
	go func() { defer close(done); h.Run(ctx) }()
	return func() {
		cancel()
		<-done // 它自己有时限
		// 上一次运行停得慢时，新的内核可能已经换上，不能清掉它。
		e.heartbeat.CompareAndSwap(h, nil)
	}
}
