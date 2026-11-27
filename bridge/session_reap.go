package bridge

import (
	"context"
	"log/slog"
	"time"
)

// 空闲 session 回收（SVIP-3）。agent 子进程（claude ~150MB+）在 turn 之间
// 常驻，多订阅积累后 6GB 无 swap 主机被打爆（8 进程 1.2GB 直至 OOM）。
// 超龄未活动的 session 进程在这里被回收；持久化的 resume id 不动，下条消息
// 到来时 runAgentTurnOnce 走既有 StartSession(resumeID) 路径重建会话，
// resume 失败时由既有 missing-resume 守卫清 id 并新建。

// reapIdleSessions 回收空闲超过 runtime.session_idle_retention 的 session
// 进程。daemon 独立 worker 每分钟调用；扫描只做 TryLock + 时间比较，不阻塞
// 正在运行的 turn。retention <= 0 时关闭回收。
func (e *Engine) reapIdleSessions(now time.Time) {
	e.reapIdleSessionsContext(context.Background(), now)
}

func (e *Engine) reapIdleSessionsContext(ctx context.Context, now time.Time) {
	retention := e.runtimeConfigSnapshot().SessionIdleRetention
	if retention <= 0 {
		return
	}
	type victim struct {
		key string
		rt  *agentRuntime
	}
	var victims []victim
	e.mu.Lock()
	for key, rt := range e.runtimes {
		// turn 全程持有 rt.mu；拿不到锁说明有 turn 在跑，直接跳过。
		if !rt.mu.TryLock() {
			continue
		}
		last := rt.lastActiveUnix.Load()
		idle := rt.session != nil && last > 0 && now.Sub(time.UnixMilli(last)) >= retention
		rt.mu.Unlock()
		if idle {
			victims = append(victims, victim{key: key, rt: rt})
		}
	}
	e.mu.Unlock()
	for _, v := range victims {
		if ctx.Err() != nil {
			return
		}
		e.reapIdleRuntime(v.key, v.rt, now, retention)
	}
}

// reapIdleRuntime 回收单个超龄 runtime 的 live session。锁模式与
// ResetProxySession 一致（lifecycle 锁 + rt.mu），并在锁内复核空闲条件，
// 避免与扫描后新开始的 turn 竞争。只关进程不清持久化 resume id。
func (e *Engine) reapIdleRuntime(key string, rt *agentRuntime, now time.Time, retention time.Duration) {
	if !e.runtimeLifecycleMu.TryRLock() {
		return
	}
	defer e.runtimeLifecycleMu.RUnlock()
	lifecycle := e.runtimeLifecycleLock(key)
	if !lifecycle.TryLock() {
		return
	}
	defer lifecycle.Unlock()

	if !rt.mu.TryLock() {
		return
	}
	defer rt.mu.Unlock()
	if !e.runtimeIsCurrent(key, rt) || rt.session == nil {
		return
	}
	last := rt.lastActiveUnix.Load()
	if last == 0 || now.Sub(time.UnixMilli(last)) < retention {
		return
	}
	idleFor := now.Sub(time.UnixMilli(last))
	if err := e.closeRuntimeSession(rt.subID, rt.role, rt); err != nil {
		slog.Warn("reap idle agent session failed", "runtime", key, "error", err)
		return
	}
	slog.Info("reaped idle agent session; next message resumes it",
		"runtime", key, "idle_for", idleFor.String())
}

// One daemon-owned worker, joined before its daemon generation exits. No goroutine per
// victim, and every acquisition skips busy runtimes instead of queuing behind
// a live turn. Existing bounded Close contracts limit teardown duration.
func (e *Engine) runSessionReaper(ctx context.Context) {
	if err := e.reaperGate.LockContext(ctx); err != nil {
		return
	}
	defer e.reaperGate.Unlock()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		e.reapIdleSessionsContext(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
