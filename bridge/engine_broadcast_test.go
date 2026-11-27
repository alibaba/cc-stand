package bridge

import (
	"sync"
	"testing"
)

// TestEngineBroadcastConcurrentSetAndEmit 是 issue #698025 的回归测试：
// SetBroadcast（server 装配时写入）与 emit（轮询/事件路径读取）并发时
// 必须无数据竞态。-race 下未加同步的版本会直接报 DATA RACE。
func TestEngineBroadcastConcurrentSetAndEmit(t *testing.T) {
	var e Engine
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				e.emit("tick", nil)
			}
		}
	}()
	for i := 0; i < 1000; i++ {
		if i%2 == 0 {
			e.SetBroadcast(func(string, any) {})
		} else {
			e.SetBroadcast(nil)
		}
	}
	close(stop)
	wg.Wait()
	if fn := e.broadcastFunc(); fn != nil {
		t.Fatal("broadcast must be nil after SetBroadcast(nil)")
	}
}
