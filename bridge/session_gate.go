package bridge

import (
	"context"
	"sync"
)

// sessionGate 是 agent turn 的全局并发闸（SVIP-3）。每个 turn 对应一个
// agent 子进程（claude ~150MB+），6GB 无 swap 主机上 8 个并发 session 即
// OOM；闸把同时运行的 turn 数限制在 runtime.max_concurrent_sessions，超限
// turn 按到达顺序 FIFO 排队，不丢弃。公平性由显式等待队列保证，不依赖
// channel 唤醒顺序。
type sessionGate struct {
	mu      sync.Mutex
	tokens  int
	waiters []chan struct{}
}

func newSessionGate(slots int) *sessionGate {
	if slots <= 0 {
		return nil
	}
	return &sessionGate{tokens: slots}
}

// acquire 拿一个并发槽；无可用槽时进入 FIFO 队列阻塞等待。ctx 取消时
// 退出队列并返回 ctx.Err()；若取消与授权竞争且授权已发出，则把槽归还。
func (g *sessionGate) acquire(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	if g.tokens > 0 {
		g.tokens--
		g.mu.Unlock()
		return nil
	}
	ch := make(chan struct{})
	g.waiters = append(g.waiters, ch)
	g.mu.Unlock()

	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		g.mu.Lock()
		for i, waiter := range g.waiters {
			if waiter == ch {
				g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
				g.mu.Unlock()
				return ctx.Err()
			}
		}
		g.mu.Unlock()
		// 授权在取消前已发出：消费授权并把槽归还给队列。
		<-ch
		g.release()
		return ctx.Err()
	}
}

// release 归还一个并发槽，优先唤醒队首等待者（FIFO）。
func (g *sessionGate) release() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.waiters) > 0 {
		next := g.waiters[0]
		g.waiters = g.waiters[1:]
		close(next)
		return
	}
	g.tokens++
}
