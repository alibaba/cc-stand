package bridge

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// cleanup 失败不再永久锁死：调度一次自愈后 runtime 被移除，下一条消息会新建。
func TestBlockedRuntimeRecoveryRemovesRuntime(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	key := engine.runtimeKey(sub, "proxy")
	rt := &agentRuntime{subID: sub.ID, role: "proxy"}
	rt.cleanupBlocked.Store(true)
	engine.mu.Lock()
	engine.runtimes[key] = rt
	engine.mu.Unlock()

	engine.scheduleBlockedRuntimeRecovery(sub, "proxy", rt)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		engine.mu.Lock()
		_, ok := engine.runtimes[key]
		engine.mu.Unlock()
		if !ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("blocked runtime was not removed by recovery")
}

// 端到端：cleanupBlocked 的 runtime 走真实 turn 入口，应返回 recovery scheduled
// 并最终被移除（覆盖 runAgentTurnOnce 的接线，防止调用点被重构丢掉）。
func TestCleanupBlockedTurnSchedulesRecovery(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	key := engine.runtimeKey(sub, "proxy")
	rt := &agentRuntime{subID: sub.ID, role: "proxy"}
	rt.cleanupBlocked.Store(true)
	engine.mu.Lock()
	engine.runtimes[key] = rt
	engine.mu.Unlock()

	_, err := engine.runAgentTurnOnce(context.Background(), sub, "item-cleanup", "proxy", "prompt", nil, false, rt, nil)
	if err == nil || !strings.Contains(err.Error(), "recovery scheduled") {
		t.Fatalf("want recovery scheduled error, got %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		engine.mu.Lock()
		_, ok := engine.runtimes[key]
		engine.mu.Unlock()
		if !ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("blocked runtime was not removed after turn")
}

// cooldown 闸：冷却期内重复调度不应再起恢复 goroutine。
func TestBlockedRuntimeRecoveryCooldownGate(t *testing.T) {
	engine, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	key := engine.runtimeKey(sub, "proxy")
	rt := &agentRuntime{subID: sub.ID, role: "proxy"}
	rt.cleanupBlocked.Store(true)
	engine.mu.Lock()
	engine.runtimes[key] = rt
	engine.mu.Unlock()

	rt.cleanupRecoveryAt.Store(time.Now().Unix())
	engine.scheduleBlockedRuntimeRecovery(sub, "proxy", rt)
	time.Sleep(150 * time.Millisecond)
	engine.mu.Lock()
	_, ok := engine.runtimes[key]
	engine.mu.Unlock()
	if !ok {
		t.Fatal("cooldown 期内不应调度恢复")
	}

	rt.cleanupRecoveryAt.Store(time.Now().Unix() - 60)
	engine.scheduleBlockedRuntimeRecovery(sub, "proxy", rt)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		engine.mu.Lock()
		_, ok := engine.runtimes[key]
		engine.mu.Unlock()
		if !ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("cooldown 过后应调度恢复并移除 runtime")
}
